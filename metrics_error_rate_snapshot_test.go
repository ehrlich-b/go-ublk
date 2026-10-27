package ublk

import (
	"math"
	"sync"
	"sync/atomic"
	"testing"
)

// The counts are constructed independently of the calculation under test:
// they represent values that separate atomic loads can observe across records
// or Reset, including errors observed after their operation count was loaded.
func TestMetricsErrorRateSnapshotFixtures(t *testing.T) {
	max := uint64(math.MaxUint64)
	cases := []struct {
		name        string
		ops, errors [4]uint64
		want        float64
	}{
		{"interleaved records", [4]uint64{1, 2, 0, 1}, [4]uint64{3, 1, 2, 1}, 75},
		{"interleaved reset", [4]uint64{0, 3, 1, 0}, [4]uint64{2, 1, 4, 1}, 50},
		{"zero operations", [4]uint64{}, [4]uint64{1, 2, 3, 4}, 0},
		{"sequential", [4]uint64{4, 3, 2, 1}, [4]uint64{2, 1, 0, 1}, 40},
		{"large totals", [4]uint64{max, max, 0, 0}, [4]uint64{max, 0, 0, 0}, 50},
		{"large errors", [4]uint64{max, max, max, max}, [4]uint64{max, max, max, max}, 100},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := NewMetrics()
			ops := []*atomic.Uint64{&m.ReadOps, &m.WriteOps, &m.DiscardOps, &m.FlushOps}
			errors := []*atomic.Uint64{&m.ReadErrors, &m.WriteErrors, &m.DiscardErrors, &m.FlushErrors}
			for i := range ops {
				ops[i].Store(tc.ops[i])
				errors[i].Store(tc.errors[i])
			}
			s := m.Snapshot()
			if got := [4]uint64{s.ReadOps, s.WriteOps, s.DiscardOps, s.FlushOps}; got != tc.ops {
				t.Fatalf("raw ops = %v, want %v", got, tc.ops)
			}
			if got := [4]uint64{s.ReadErrors, s.WriteErrors, s.DiscardErrors, s.FlushErrors}; got != tc.errors {
				t.Fatalf("raw errors = %v, want %v", got, tc.errors)
			}
			if s.ErrorRate != tc.want {
				t.Errorf("ErrorRate = %v, want %v", s.ErrorRate, tc.want)
			}
		})
	}
}

func TestMetricsErrorRateResetAndRecords(t *testing.T) {
	m := NewMetrics()
	m.RecordRead(1, 100, false)
	m.RecordWrite(1, 100, true)
	m.RecordDiscard(1, 100, false)
	m.RecordFlush(100, true)
	if got := m.Snapshot().ErrorRate; got != 50 {
		t.Fatalf("rate before reset = %v", got)
	}
	m.Reset()
	s := m.Snapshot()
	if s.TotalOps != 0 || s.ErrorRate != 0 || s.ReadErrors != 0 || s.DiscardErrors != 0 {
		t.Fatalf("after reset: %+v", s)
	}
	m.RecordFlush(100, false)
	if got := m.Snapshot().ErrorRate; got != 100 {
		t.Fatalf("rate after reset = %v", got)
	}
}

func TestMetricsErrorRateConcurrentReset(t *testing.T) {
	m := NewMetrics()
	start := make(chan struct{})
	var wg sync.WaitGroup
	for _, record := range []func(){
		func() { m.RecordRead(1, 100, false) },
		func() { m.RecordWrite(1, 100, false) },
		func() { m.RecordDiscard(1, 100, false) },
		func() { m.RecordFlush(100, false) },
		func() { m.Reset() },
	} {
		wg.Add(1)
		go func(record func()) {
			defer wg.Done()
			<-start
			for i := 0; i < 5000; i++ {
				record()
			}
		}(record)
	}
	close(start)
	for i := 0; i < 5000; i++ {
		rate := m.Snapshot().ErrorRate
		if math.IsNaN(rate) || rate < 0 || rate > 100 {
			t.Errorf("rate out of bounds: %v", rate)
			break
		}
	}
	wg.Wait()
}
