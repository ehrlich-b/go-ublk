package ublk

import (
	"sync"
	"testing"
)

func TestMetricsStopSequential(t *testing.T) {
	m := &Metrics{}
	m.StartTime.Store(100)
	m.StopTime.Store(200)
	before := m.Snapshot().UptimeNs
	for i := 0; i < 3; i++ {
		m.Stop()
		if got := m.StopTime.Load(); got != 200 {
			t.Fatalf("StopTime = %d, want first stop 200", got)
		}
		if got := m.Snapshot().UptimeNs; got != before || got != 100 {
			t.Fatalf("uptime = %d, want 100", got)
		}
	}
}

func TestMetricsStopConcurrent(t *testing.T) {
	m := &Metrics{}
	m.StartTime.Store(100)
	m.StopTime.Store(200)
	const callers = 64
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			m.Stop()
		}()
	}
	close(start)
	wg.Wait()
	if got := m.StopTime.Load(); got != 200 {
		t.Fatalf("StopTime = %d, want first stop 200", got)
	}
	if got := m.Snapshot().UptimeNs; got != 100 {
		t.Fatalf("uptime = %d, want 100", got)
	}
}

func TestMetricsStopReset(t *testing.T) {
	m := NewMetrics()
	m.StopTime.Store(1)
	m.Reset()
	if got := m.StopTime.Load(); got != 0 {
		t.Fatalf("StopTime after Reset = %d, want 0", got)
	}
	m.Stop()
	first := m.StopTime.Load()
	if first <= 1 {
		t.Fatalf("new stop = %d, want a new nonzero timestamp", first)
	}
	uptime := m.Snapshot().UptimeNs
	m.Stop()
	if got := m.StopTime.Load(); got != first {
		t.Fatalf("StopTime after repeated Stop = %d, want %d", got, first)
	}
	if got := m.Snapshot().UptimeNs; got != uptime {
		t.Fatalf("uptime after repeated Stop = %d, want %d", got, uptime)
	}
}
