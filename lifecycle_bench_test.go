package ublk

import (
	"context"
	"testing"
	"time"
)

type benchmarkLifecyclePeer struct{}

func (benchmarkLifecyclePeer) StartDev(context.Context, uint32, int) error { return nil }
func (benchmarkLifecyclePeer) StopDev(context.Context, uint32) error       { return nil }
func (benchmarkLifecyclePeer) TryStopDev(context.Context, uint32) error    { return nil }
func (benchmarkLifecyclePeer) DelDev(context.Context, uint32) error        { return nil }
func (benchmarkLifecyclePeer) Close() error                                { return nil }

type benchmarkLifecycleQueue struct{ done chan struct{} }

func (*benchmarkLifecycleQueue) Start() error { return nil }
func (q *benchmarkLifecycleQueue) Abandon() {
	select {
	case <-q.done:
	default:
		close(q.done)
	}
}
func (*benchmarkLifecycleQueue) Wait(time.Duration) bool { return true }
func (*benchmarkLifecycleQueue) Close() error            { return nil }
func (q *benchmarkLifecycleQueue) Done() <-chan struct{} { return q.done }
func (*benchmarkLifecycleQueue) Err() error              { return nil }
func (*benchmarkLifecycleQueue) SetCapacity(int64)       {}

// BenchmarkLifecycleCompleted measures only the bounded, completed userspace
// lifecycle with fake queues/control. It says nothing about kernel throughput.
func BenchmarkLifecycleCompleted(b *testing.B) {
	original := createLifecycleController
	createLifecycleController = func() (lifecycleController, error) { return benchmarkLifecyclePeer{}, nil }
	b.Cleanup(func() { createLifecycleController = original })
	installLifecycleBenchmark(b)
	options := &Options{}
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		d := &Device{ID: 7, state: DeviceStateCreated, charFd: -1, queues: 3, done: make(chan struct{}), options: options, params: DeviceParams{CPUAffinity: []int{0}}}
		if err := d.Start(ctx); err != nil {
			b.Fatal(err)
		}
		if err := d.Close(); err != nil {
			b.Fatal(err)
		}
	}
}
