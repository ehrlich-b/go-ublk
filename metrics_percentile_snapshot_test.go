package ublk

import (
	"sync"
	"testing"
)

func TestMetricsPercentileInconsistentObservations(t *testing.T) {
	// The selected count and the reloaded previous count are independent
	// observations of the original algorithm, straddling concurrent writes.
	target, selected, reloadedPrevious := uint64(4), uint64(6), uint64(5)
	fraction := float64(target-reloadedPrevious) / float64(selected-reloadedPrevious)
	legacy := uint64(1000) + uint64(fraction*9000)
	if legacy <= LatencyBuckets[numLatencyBuckets-1] {
		t.Fatalf("fixture did not reproduce wraparound: %d", legacy)
	}
	fixtures := [][numLatencyBuckets]uint64{
		{1, 6, 5, 12, 2, 20, 0, 9},
		{9, 0, 3, 1, 5, 2, 7, 4},
		{0, 0, 0, 0, 0, 0, 0, 0},
		{1, 3, 5, 7, 8, 9, 9, 10},
	}
	for _, raw := range fixtures {
		m := &Metrics{}
		m.OpCount.Store(10)
		for i, count := range raw {
			m.LatencyBuckets[i].Store(count)
		}
		snap := m.Snapshot()
		if snap.LatencyHistogram != raw {
			t.Fatalf("snapshot histogram changed: %v", snap.LatencyHistogram)
		}
		bounded := boundedLatencyHistogram(raw, 10)
		var last uint64
		for i := 0; i <= 1000; i++ {
			got := percentileFromHistogram(bounded, 10, float64(i)/1000)
			if got < last || got > LatencyBuckets[numLatencyBuckets-1] {
				t.Fatalf("histogram %v percentile %d: %d after %d", raw, i, got, last)
			}
			last = got
		}
		if snap.LatencyP50Ns != percentileFromHistogram(bounded, 10, .5) ||
			snap.LatencyP99Ns != percentileFromHistogram(bounded, 10, .99) ||
			snap.LatencyP999Ns != percentileFromHistogram(bounded, 10, .999) {
			t.Fatalf("snapshot percentiles do not use its histogram: %+v", snap)
		}
	}
}

func TestMetricsPercentileConcurrentReset(t *testing.T) {
	m := NewMetrics()
	var wg sync.WaitGroup
	for worker := 0; worker < 4; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 3000; i++ {
				switch worker {
				case 0:
					m.RecordRead(512, uint64(i)*10000, true)
				case 1:
					m.RecordWrite(512, uint64(i)*100000, true)
				case 2:
					m.Reset()
				case 3:
					s := m.Snapshot()
					if s.LatencyP50Ns > s.LatencyP99Ns || s.LatencyP99Ns > s.LatencyP999Ns || s.LatencyP999Ns > LatencyBuckets[numLatencyBuckets-1] {
						t.Errorf("invalid percentiles: %d %d %d", s.LatencyP50Ns, s.LatencyP99Ns, s.LatencyP999Ns)
						return
					}
				}
			}
		}(worker)
	}
	wg.Wait()
}
