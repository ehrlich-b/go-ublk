package ublk

import (
	"math"
	"math/big"
	"sync"
	"sync/atomic"
	"testing"
)

func TestMetricsSnapshotTotalFixtures(t *testing.T) {
	max := uint64(math.MaxUint64)
	cases := []struct {
		name               string
		ops                [4]uint64
		bytes              [3]uint64
		wantOps, wantBytes uint64
	}{
		{"zero", [4]uint64{}, [3]uint64{}, 0, 0},
		{"ordinary", [4]uint64{1, 2, 3, 4}, [3]uint64{10, 20, 30}, 10, 60},
		{"exact max", [4]uint64{max - 6, 1, 2, 3}, [3]uint64{max - 3, 1, 2}, max, max},
		{"overflow second", [4]uint64{max, 1, 0, 0}, [3]uint64{max, 1, 0}, max, max},
		{"overflow third", [4]uint64{max - 1, 1, 1, 0}, [3]uint64{max - 1, 1, 1}, max, max},
		{"overflow fourth", [4]uint64{max - 2, 1, 1, 1}, [3]uint64{0, 0, 0}, max, 0},
		{"all max", [4]uint64{max, max, max, max}, [3]uint64{max, max, max}, max, max},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := NewMetrics()
			ops := []*atomic.Uint64{&m.ReadOps, &m.WriteOps, &m.DiscardOps, &m.FlushOps}
			bytes := []*atomic.Uint64{&m.ReadBytes, &m.WriteBytes, &m.DiscardBytes}
			for i := range ops {
				ops[i].Store(tc.ops[i])
			}
			for i := range bytes {
				bytes[i].Store(tc.bytes[i])
			}
			s := m.Snapshot()
			if got := [4]uint64{s.ReadOps, s.WriteOps, s.DiscardOps, s.FlushOps}; got != tc.ops {
				t.Errorf("raw ops = %v, want %v", got, tc.ops)
			}
			if got := [3]uint64{s.ReadBytes, s.WriteBytes, s.DiscardBytes}; got != tc.bytes {
				t.Errorf("raw bytes = %v, want %v", got, tc.bytes)
			}
			if s.TotalOps != tc.wantOps || s.TotalBytes != tc.wantBytes {
				t.Errorf("totals = (%d, %d), want (%d, %d)", s.TotalOps, s.TotalBytes, tc.wantOps, tc.wantBytes)
			}
		})
	}
}

// Compute the mathematical sum independently from the implementation, using the
// raw values in each snapshot; those individual loads need not be simultaneous.
func snapshotTotalOracle(values ...uint64) uint64 {
	sum := new(big.Int)
	for _, v := range values {
		sum.Add(sum, new(big.Int).SetUint64(v))
	}
	if sum.BitLen() > 64 {
		return math.MaxUint64
	}
	return sum.Uint64()
}

func TestMetricsSnapshotTotalsConcurrentRecordReset(t *testing.T) {
	m := NewMetrics()
	start := make(chan struct{})
	var wg sync.WaitGroup
	for _, action := range []func(){
		func() { m.RecordRead(math.MaxUint64, 1, true) },
		func() { m.RecordWrite(math.MaxUint64, 1, true) },
		func() { m.RecordDiscard(math.MaxUint64, 1, true) },
		func() { m.RecordFlush(1, true) },
		func() { m.Reset() },
	} {
		wg.Add(1)
		go func(action func()) {
			defer wg.Done()
			<-start
			for i := 0; i < 5000; i++ {
				action()
			}
		}(action)
	}
	close(start)
	for i := 0; i < 5000; i++ {
		s := m.Snapshot()
		wantOps := snapshotTotalOracle(s.ReadOps, s.WriteOps, s.DiscardOps, s.FlushOps)
		wantBytes := snapshotTotalOracle(s.ReadBytes, s.WriteBytes, s.DiscardBytes)
		if s.TotalOps != wantOps || s.TotalBytes != wantBytes {
			t.Errorf("totals = (%d, %d), want (%d, %d); snapshot: %+v", s.TotalOps, s.TotalBytes, wantOps, wantBytes, s)
			break
		}
	}
	wg.Wait()
}
