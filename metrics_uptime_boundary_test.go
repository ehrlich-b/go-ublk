package ublk

import (
	"math"
	"testing"
	"time"
)

func TestMetricsUptimeBoundary(t *testing.T) {
	tests := []struct {
		name        string
		start, stop int64
		want        uint64
	}{
		{"unset start", 0, 2_000_000_000, 0},
		{"negative start", -1, 2_000_000_000, 0},
		{"future running start", math.MaxInt64, 0, 0},
		{"reversed stopped", 3_000_000_000, 2_000_000_000, 0},
		{"equal stopped", 2_000_000_000, 2_000_000_000, 0},
		{"signed overflow boundary", math.MinInt64, math.MaxInt64, 0},
		{"one second", 1_000_000_000, 2_000_000_000, 1_000_000_000},
		{"two seconds", 1, 2_000_000_001, 2_000_000_000},
		{"large positive interval", 1, math.MaxInt64, math.MaxInt64 - 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := &Metrics{}
			m.StartTime.Store(tt.start)
			m.StopTime.Store(tt.stop)
			m.RecordRead(100, 1000, true)
			m.RecordWrite(200, 1000, true)
			m.RecordDiscard(50, 1000, false)
			m.RecordFlush(1000, false)
			m.RecordQueueDepth(4)
			s := m.Snapshot()
			if s.UptimeNs != tt.want {
				t.Errorf("uptime = %d, want %d", s.UptimeNs, tt.want)
			}
			var readIOPS, writeIOPS, readBandwidth, writeBandwidth float64
			if tt.want > 0 {
				seconds := float64(tt.want) / 1e9
				readIOPS, writeIOPS = 1/seconds, 1/seconds
				readBandwidth, writeBandwidth = 100/seconds, 200/seconds
			}
			if s.ReadIOPS != readIOPS || s.WriteIOPS != writeIOPS || s.ReadBandwidth != readBandwidth || s.WriteBandwidth != writeBandwidth {
				t.Errorf("rates = %g %g %g %g, want %g %g %g %g", s.ReadIOPS, s.WriteIOPS, s.ReadBandwidth, s.WriteBandwidth, readIOPS, writeIOPS, readBandwidth, writeBandwidth)
			}
			if s.ReadOps != 1 || s.WriteOps != 1 || s.DiscardOps != 1 || s.FlushOps != 1 || s.ReadBytes != 100 || s.WriteBytes != 200 || s.DiscardBytes != 0 || s.DiscardErrors != 1 || s.FlushErrors != 1 || s.TotalOps != 4 || s.TotalBytes != 300 || s.ErrorRate != 50 || s.AvgQueueDepth != 4 || s.MaxQueueDepth != 4 || s.AvgLatencyNs != 1000 || s.LatencyHistogram[0] != 4 {
				t.Errorf("counters changed: %+v", s)
			}
		})
	}
}

func TestMetricsUptimeRunningResetStop(t *testing.T) {
	m := NewMetrics()
	m.RecordRead(100, 1, true)
	m.Reset()
	if m.StopTime.Load() != 0 || m.StartTime.Load() <= 0 || m.Snapshot().ReadOps != 0 {
		t.Fatal("Reset did not reset lifecycle and counters")
	}
	m.StartTime.Store(time.Now().UnixNano() - int64(time.Second))
	s := m.Snapshot()
	if s.UptimeNs < uint64(time.Second) {
		t.Fatalf("running uptime = %d", s.UptimeNs)
	}
	m.Stop()
	stopped := m.Snapshot()
	if stopped.UptimeNs < uint64(time.Second) || m.Snapshot().UptimeNs != stopped.UptimeNs {
		t.Fatalf("stopped uptime = %d", stopped.UptimeNs)
	}
}
