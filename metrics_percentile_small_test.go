package ublk

import "testing"

// The rank is max(1, floor(p*n)), bounded by n. These expected values
// are calculated from the cumulative counts and bucket endpoints by hand.
func TestPercentileSmallSamples(t *testing.T) {
	cases := []struct {
		name      string
		latencies []uint64
		want      [3]uint64
	}{
		{"empty", nil, [3]uint64{0, 0, 0}},
		// Rank 1 in (10_000, 100_000]: interpolation reaches 100_000.
		{"one", []uint64{50_000}, [3]uint64{100_000, 100_000, 100_000}},
		// Rank 1 of 2 in the same bucket: 10_000 + 90_000/2.
		{"two", []uint64{50_000, 60_000}, [3]uint64{55_000, 55_000, 55_000}},
		// Rank 1 for P50, rank 2 for P99/P999: thirds of 90_000.
		{"three", []uint64{50_000, 60_000, 70_000}, [3]uint64{40_000, 70_000, 70_000}},
		// Ranks 1 and 2 fall at the upper edges of separate buckets.
		{"mixed", []uint64{5_000, 50_000, 500_000}, [3]uint64{10_000, 100_000, 100_000}},
		{"overflow", []uint64{20_000_000_000}, [3]uint64{10_000_000_000, 10_000_000_000, 10_000_000_000}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := &Metrics{}
			for _, latency := range tc.latencies {
				m.recordLatency(latency)
			}
			s := m.Snapshot()
			got := [3]uint64{s.LatencyP50Ns, s.LatencyP99Ns, s.LatencyP999Ns}
			if got != tc.want {
				t.Errorf("percentiles = %v, want %v", got, tc.want)
			}
		})
	}
}

// Positive ranks and the upper endpoint cannot select a rank past OpCount.
func TestPercentileSmallBounds(t *testing.T) {
	m := &Metrics{}
	m.recordLatency(50_000)
	for _, p := range []float64{0.5, 1, 2} {
		if got := m.calculatePercentile(p); got != 100_000 {
			t.Errorf("percentile %v = %d, want 100000", p, got)
		}
	}
}

// A zero percentile retains its original result even when the first bucket
// is empty; tiny positive percentiles select the first observation instead.
func TestPercentileSmallZeroAndTiny(t *testing.T) {
	m := &Metrics{}
	m.recordLatency(50_000)
	for _, tc := range []struct {
		p    float64
		want uint64
	}{
		{0, 1_000}, {0.000001, 100_000}, {0.5, 100_000},
	} {
		if got := m.calculatePercentile(tc.p); got != tc.want {
			t.Errorf("percentile %v = %d, want %d", tc.p, got, tc.want)
		}
	}
	first := &Metrics{}
	first.recordLatency(500)
	if got := first.calculatePercentile(0); got != 0 {
		t.Errorf("percentile 0 with populated first bucket = %d, want 0", got)
	}
}
