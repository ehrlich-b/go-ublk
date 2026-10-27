package ublk

import (
	"math"
	"sync"
	"testing"
)

func TestMetricsQueueDepthSnapshotControlled(t *testing.T) {
	cases := []struct {
		name         string
		max          uint32
		total, count uint64
		want         float64
	}{
		{"interleaved", 3, 20, 2, 3},
		{"zero max", 0, 10, 1, 0},
		{"zero count", 9, 100, 0, 0},
		{"max uint32", math.MaxUint32, math.MaxUint64, 1, float64(uint32(math.MaxUint32))},
		{"large counters", math.MaxUint32, math.MaxUint64, math.MaxUint64, 1},
		{"fraction", 10, 11, 2, 5.5},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := NewMetrics()
			m.MaxQueueDepth.Store(tc.max)
			m.QueueDepthTotal.Store(tc.total)
			m.QueueDepthCount.Store(tc.count)
			s := m.Snapshot()
			if s.MaxQueueDepth != tc.max || s.AvgQueueDepth != tc.want {
				t.Errorf("snapshot max=%d avg=%v; want max=%d avg=%v", s.MaxQueueDepth, s.AvgQueueDepth, tc.max, tc.want)
			}
			if m.MaxQueueDepth.Load() != tc.max || m.QueueDepthTotal.Load() != tc.total || m.QueueDepthCount.Load() != tc.count {
				t.Error("snapshot changed raw counters")
			}
		})
	}
}

func TestMetricsQueueDepthSnapshotQuiescent(t *testing.T) {
	m := NewMetrics()
	for _, depth := range []uint32{0, 4, 7, 9} {
		m.RecordQueueDepth(depth)
	}
	s := m.Snapshot()
	if s.MaxQueueDepth != 9 || s.AvgQueueDepth != 5 {
		t.Fatalf("snapshot max=%d avg=%v; want 9 and 5", s.MaxQueueDepth, s.AvgQueueDepth)
	}
}

func TestMetricsQueueDepthSnapshotConcurrent(t *testing.T) {
	m := NewMetrics()
	const iterations = 10000
	start := make(chan struct{})
	var wg sync.WaitGroup
	for worker := 0; worker < 4; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			<-start
			for i := 0; i < iterations; i++ {
				m.RecordQueueDepth(uint32((i + worker) % 257))
			}
		}(worker)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		for i := 0; i < iterations; i++ {
			m.Reset()
		}
	}()
	close(start)
	for i := 0; i < iterations; i++ {
		s := m.Snapshot()
		if math.IsNaN(s.AvgQueueDepth) || math.IsInf(s.AvgQueueDepth, 0) || s.AvgQueueDepth < 0 || s.AvgQueueDepth > float64(s.MaxQueueDepth) {
			t.Errorf("snapshot max=%d avg=%v", s.MaxQueueDepth, s.AvgQueueDepth)
			break
		}
	}
	wg.Wait()
}
