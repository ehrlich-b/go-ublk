package queue_test

import (
	"syscall"
	"testing"

	ublk "github.com/ehrlich-b/go-ublk"
	"github.com/ehrlich-b/go-ublk/internal/queue"
)

type zeroBackend struct{ err error }

func (*zeroBackend) ReadAt(p []byte, _ int64) (int, error)  { return len(p), nil }
func (*zeroBackend) WriteAt(p []byte, _ int64) (int, error) { return len(p), nil }
func (*zeroBackend) Size() int64                            { return 4096 }
func (*zeroBackend) Close() error                           { return nil }
func (*zeroBackend) Flush() error                           { return nil }
func (b *zeroBackend) WriteZeroes(_, _ int64) error         { return b.err }

type legacyObserver struct {
	bytes   uint64
	calls   int
	success bool
}

func (*legacyObserver) ObserveRead(uint64, uint64, bool)    {}
func (o *legacyObserver) ObserveWrite(n, _ uint64, ok bool) { o.calls++; o.bytes = n; o.success = ok }
func (*legacyObserver) ObserveDiscard(uint64, uint64, bool) {}
func (*legacyObserver) ObserveFlush(uint64, bool)           {}
func (*legacyObserver) ObserveQueueDepth(uint32)            {}

func TestBackendWriteZeroesMetrics(t *testing.T) {
	b := &zeroBackend{}
	m := ublk.NewMetrics()
	h := queue.BackendHandler(b, ublk.NewMetricsObserver(m))
	h.HandleRequest(queue.RequestForAdapterTest(queue.OpWrite, 7, make([]byte, 7)))
	h.HandleRequest(queue.RequestForAdapterTest(queue.OpWriteZeroes, 1024, nil))
	b.err = syscall.EIO
	h.HandleRequest(queue.RequestForAdapterTest(queue.OpWriteZeroes, 2048, nil))
	s := m.Snapshot()
	if s.WriteOps != 1 || s.WriteBytes != 7 || s.WriteErrors != 0 || s.WriteZeroesOps != 2 || s.WriteZeroesBytes != 1024 || s.WriteZeroesErrors != 1 {
		t.Fatalf("unexpected counters: %+v", s)
	}
	if s.TotalOps != 3 || s.TotalBytes != 1031 || s.ErrorRate < 33 || s.ErrorRate > 34 || m.OpCount.Load() != 3 || s.LatencyHistogram[len(s.LatencyHistogram)-1] != 3 || s.AvgLatencyNs != m.TotalLatencyNs.Load()/3 {
		t.Fatalf("unexpected totals or latency: %+v", s)
	}
	m.Reset()
	if s = m.Snapshot(); s.WriteZeroesOps != 0 || s.WriteZeroesBytes != 0 || s.WriteZeroesErrors != 0 {
		t.Fatalf("reset: %+v", s)
	}
}

func TestBackendWriteZeroesLegacyObserver(t *testing.T) {
	o := &legacyObserver{}
	var _ ublk.Observer = o
	h := queue.BackendHandler(&zeroBackend{}, o)
	h.HandleRequest(queue.RequestForAdapterTest(queue.OpWriteZeroes, 1024, nil))
	if o.calls != 1 || o.bytes != 1024 || !o.success {
		t.Fatalf("legacy observer: %+v", o)
	}
}

// embeddedObserver represents existing observers that override only the events they need.
type embeddedObserver struct {
	ublk.NoOpObserver
	writes []struct {
		bytes   uint64
		success bool
	}
}

func (o *embeddedObserver) ObserveWrite(n, _ uint64, ok bool) {
	o.writes = append(o.writes, struct {
		bytes   uint64
		success bool
	}{n, ok})
}

func TestBackendWriteZeroesEmbeddedObserver(t *testing.T) {
	o := &embeddedObserver{}
	var _ ublk.Observer = o
	b := &zeroBackend{}
	h := queue.BackendHandler(b, o)
	h.HandleRequest(queue.RequestForAdapterTest(queue.OpWrite, 7, make([]byte, 7)))
	h.HandleRequest(queue.RequestForAdapterTest(queue.OpWriteZeroes, 1024, nil))
	b.err = syscall.EIO
	h.HandleRequest(queue.RequestForAdapterTest(queue.OpWriteZeroes, 2048, nil))
	if len(o.writes) != 3 || o.writes[0].bytes != 7 || !o.writes[0].success ||
		o.writes[1].bytes != 1024 || !o.writes[1].success ||
		o.writes[2].bytes != 2048 || o.writes[2].success {
		t.Fatalf("write callbacks: %+v", o.writes)
	}
}
