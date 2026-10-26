package ublk

import (
	"sync"
	"testing"
)

func TestMetricsQueueDepthConcurrent(t *testing.T) {
	m := NewMetrics()
	start := make(chan struct{})
	var workers sync.WaitGroup
	for worker := 0; worker < 16; worker++ {
		workers.Add(1)
		go func(depth uint32) {
			defer workers.Done()
			<-start
			for i := 0; i < 64; i++ {
				m.RecordQueueDepth(depth)
			}
		}(uint32(worker + 1))
	}
	close(start)
	workers.Wait()

	if got := m.QueueDepthCount.Load(); got != 1024 {
		t.Errorf("count = %d, want 1024", got)
	}
	if got := m.QueueDepthTotal.Load(); got != 8704 {
		t.Errorf("total = %d, want 8704", got)
	}
	if got := m.MaxQueueDepth.Load(); got != 16 {
		t.Errorf("maximum = %d, want 16", got)
	}
	if got := m.Snapshot().AvgQueueDepth; got != 8.5 {
		t.Errorf("average = %v, want 8.5", got)
	}

	m.RecordQueueDepth(0)
	m.RecordQueueDepth(3)
	if got := m.QueueDepthCount.Load(); got != 1026 {
		t.Errorf("count after additional samples = %d, want 1026", got)
	}
	if got := m.QueueDepthTotal.Load(); got != 8707 {
		t.Errorf("total after additional samples = %d, want 8707", got)
	}
	if got := m.MaxQueueDepth.Load(); got != 16 {
		t.Errorf("maximum after additional samples = %d, want 16", got)
	}
}
