package queue

import (
	"bytes"
	"fmt"
	"sync"
	"syscall"
	"testing"
	"unsafe"

	"github.com/ehrlich-b/go-ublk/internal/uapi"
)

type durableOracle struct {
	mu                                 sync.Mutex
	data, meta, stableData, stableMeta map[int64][]byte
	calls                              map[string]int
	count                              int
	err, metaErr                       error
}

func newDurableOracle() *durableOracle {
	return &durableOracle{data: map[int64][]byte{}, meta: map[int64][]byte{}, stableData: map[int64][]byte{}, stableMeta: map[int64][]byte{}, calls: map[string]int{}, count: -2}
}
func clone(b []byte) []byte { return append([]byte(nil), b...) }
func (b *durableOracle) ReadAt(p []byte, off int64) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls["read"]++
	copy(p, b.data[off])
	return len(p), nil
}
func (b *durableOracle) WriteAt(p []byte, off int64) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls["write"]++
	b.data[off] = clone(p)
	return len(p), nil
}
func (b *durableOracle) WriteAtFUA(p []byte, off int64) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls["fua"]++
	b.data[off] = clone(p)
	b.stableData[off] = clone(p)
	return len(p), nil
}
func (b *durableOracle) WriteIntegrity(p []byte, off int64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls["meta"]++
	if b.metaErr != nil {
		return b.metaErr
	}
	b.meta[off] = clone(p)
	return nil
}
func (b *durableOracle) ReadIntegrity(p []byte, off int64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls["readmeta"]++
	copy(p, b.meta[off])
	return nil
}
func (b *durableOracle) Flush() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls["flush"]++
	for k, v := range b.data {
		b.stableData[k] = clone(v)
	}
	for k, v := range b.meta {
		b.stableMeta[k] = clone(v)
	}
	return nil
}
func (*durableOracle) Size() int64  { return 1 << 20 }
func (*durableOracle) Close() error { return nil }
func (b *durableOracle) crash() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.data = map[int64][]byte{}
	b.meta = map[int64][]byte{}
	for k, v := range b.stableData {
		b.data[k] = clone(v)
	}
	for k, v := range b.stableMeta {
		b.meta[k] = clone(v)
	}
}

type pairOracle struct {
	*durableOracle
	entered, barrier chan struct{}
}

func (b *pairOracle) WriteAtFUAWithIntegrity(p, m []byte, off int64) (int, error) {
	b.mu.Lock()
	b.calls["pair"]++
	n := b.count
	err := b.err
	b.mu.Unlock()
	if b.entered != nil {
		b.entered <- struct{}{}
		<-b.barrier
	}
	if n == -2 {
		n = len(p)
	}
	if n == len(p) && err == nil {
		b.mu.Lock()
		b.data[off] = clone(p)
		b.stableData[off] = clone(p)
		if m != nil {
			b.meta[off] = clone(m)
			b.stableMeta[off] = clone(m)
		}
		b.mu.Unlock()
	}
	return n, err
}

type fuaObserver struct {
	mu     sync.Mutex
	writes []bool
}

func (*fuaObserver) ObserveRead(uint64, uint64, bool) {}
func (o *fuaObserver) ObserveWrite(_ uint64, _ uint64, ok bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.writes = append(o.writes, ok)
}
func (*fuaObserver) ObserveDiscard(uint64, uint64, bool) {}
func (*fuaObserver) ObserveFlush(uint64, bool)           {}
func (*fuaObserver) ObserveQueueDepth(uint32)            {}
func fuaRequest(op Op, flags RequestFlags, off int64, data, meta []byte) *Request {
	r := &Request{e: newEngine(engineConfig{}), Op: op, Flags: flags, Offset: off, Length: int64(len(data)), Data: data, Integrity: meta}
	r.state.Store(reqDispatching)
	return r
}

func TestIntegrityFUADurablePair(t *testing.T) {
	data, meta := []byte{1, 2, 3, 4}, []byte{9, 8}
	old := newDurableOracle()
	// Negative control reproduces the pinned old adapter's two calls and completion.
	r := fuaRequest(OpWrite, FlagFUA, 7, data, meta)
	n, e := old.WriteAtFUA(r.Data, r.Offset)
	if e == nil && n == len(data) {
		e = old.WriteIntegrity(r.Integrity, r.Offset)
	}
	r.Complete(e)
	old.crash()
	if r.result != 4 || !bytes.Equal(old.data[7], data) || bytes.Equal(old.meta[7], meta) {
		t.Fatal("old dispatch did not reproduce lost metadata")
	}
	// The same legacy backend must reject before mutating anything.
	old = newDurableOracle()
	obs := &fuaObserver{}
	r = fuaRequest(OpWrite, FlagFUA, 7, data, meta)
	BackendHandler(old, obs).HandleRequest(r)
	if r.result != -int32(syscall.EOPNOTSUPP) || len(old.calls) != 0 || len(obs.writes) != 1 || obs.writes[0] {
		t.Fatalf("legacy request result=%d calls=%v observer=%v", r.result, old.calls, obs.writes)
	}
	b := &pairOracle{durableOracle: newDurableOracle(), entered: make(chan struct{}, 1), barrier: make(chan struct{})}
	obs = &fuaObserver{}
	r = fuaRequest(OpWrite, FlagFUA, 7, data, meta)
	done := make(chan struct{})
	go func() { BackendHandler(b, obs).HandleRequest(r); close(done) }()
	<-b.entered
	if r.state.Load() != reqDispatching {
		t.Fatal("completed before durability barrier")
	}
	close(b.barrier)
	<-done
	b.crash()
	if r.result != 4 || r.state.Load() != reqDone || !bytes.Equal(b.data[7], data) || !bytes.Equal(b.meta[7], meta) || b.calls["pair"] != 1 || len(b.calls) != 1 || len(obs.writes) != 1 || !obs.writes[0] {
		t.Fatalf("pair result=%d calls=%v observer=%v", r.result, b.calls, obs.writes)
	}
}
func TestIntegrityFUAErrorsAndOrdinary(t *testing.T) {
	for _, tc := range []struct {
		n    int
		err  error
		want int32
	}{{-1, nil, -int32(syscall.EIO)}, {0, nil, -int32(syscall.EIO)}, {3, nil, -int32(syscall.EIO)}, {5, nil, -int32(syscall.EIO)}, {4, fmt.Errorf("wrapped: %w", syscall.ENOSPC), -int32(syscall.ENOSPC)}} {
		t.Run(fmt.Sprint(tc.n, tc.err), func(t *testing.T) {
			b := &pairOracle{durableOracle: newDurableOracle()}
			b.count, b.err = tc.n, tc.err
			o := &fuaObserver{}
			r := fuaRequest(OpWrite, FlagFUA, 2, []byte{1, 2, 3, 4}, []byte{8})
			BackendHandler(b, o).HandleRequest(r)
			if r.result != tc.want || r.state.Load() != reqDone || len(o.writes) != 1 || o.writes[0] {
				t.Fatalf("result=%d observer=%v", r.result, o.writes)
			}
		})
	}
	b := newDurableOracle()
	o := &fuaObserver{}
	h := BackendHandler(b, o)
	data, meta := []byte{1, 2, 3, 4}, []byte{7, 8}
	r := fuaRequest(OpWrite, 0, 4, data, meta)
	h.HandleRequest(r)
	if r.result != 4 {
		t.Fatal(r.result)
	}
	read := fuaRequest(OpRead, 0, 4, make([]byte, 4), make([]byte, 2))
	h.HandleRequest(read)
	if read.result != 4 || !bytes.Equal(read.Data, data) || !bytes.Equal(read.Integrity, meta) {
		t.Fatal("ordinary read")
	}
	flush := fuaRequest(OpFlush, 0, 0, nil, nil)
	h.HandleRequest(flush)
	b.crash()
	if flush.result != 0 || !bytes.Equal(b.meta[4], meta) {
		t.Fatal("ordinary flush")
	}
	b.metaErr = syscall.ENOSPC
	r = fuaRequest(OpWrite, 0, 8, data, meta)
	h.HandleRequest(r)
	if r.result != -int32(syscall.ENOSPC) || o.writes[len(o.writes)-1] {
		t.Fatal("metadata error acknowledged")
	}
}
func TestIntegrityFUAConcurrent(t *testing.T) {
	b := &pairOracle{durableOracle: newDurableOracle()}
	h := BackendHandler(b, nil)
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			r := fuaRequest(OpWrite, FlagFUA, int64(i), []byte{byte(i), 1}, []byte{byte(i), 2})
			h.HandleRequest(r)
			if r.result != 2 {
				t.Errorf("result %d", r.result)
			}
		}(i)
	}
	wg.Wait()
	b.crash()
	for i := 0; i < 32; i++ {
		if !bytes.Equal(b.data[int64(i)], []byte{byte(i), 1}) || !bytes.Equal(b.meta[int64(i)], []byte{byte(i), 2}) {
			t.Fatalf("offset %d", i)
		}
	}
}
func TestIntegrityFUATransportTrace(t *testing.T) {
	b := newDurableOracle()
	e, k := oracleEngine(t, BackendHandler(b, nil))
	tag := 1
	d := (*uapi.UblksrvIODesc)(unsafe.Pointer(&k.desc[tag*24]))
	d.OpFlags = uint32(OpWrite) | uint32(FlagFUA)
	d.NrSectors = 1
	d.StartSector = 3
	copy(k.bufs[512:1024], bytes.Repeat([]byte{5}, 512))
	e.dispatch(tag - 1)
	cmd := (*uapi.UblksrvIOCmd)(unsafe.Pointer(k.sq[0].Cmd()))
	if k.sqLen != 1 || cmd.Tag != 1 || cmd.Result != 512 || b.calls["fua"] != 1 || !bytes.Equal(b.stableData[1536], bytes.Repeat([]byte{5}, 512)) {
		t.Fatalf("trace: %+v calls=%v", cmd, b.calls)
	}
}

// combinedOnly deliberately does not implement the separate FUABackend.
type combinedOnly struct{ pair *pairOracle }

func (b combinedOnly) ReadAt(p []byte, off int64) (int, error)  { return b.pair.ReadAt(p, off) }
func (b combinedOnly) WriteAt(p []byte, off int64) (int, error) { return b.pair.WriteAt(p, off) }
func (b combinedOnly) ReadIntegrity(p []byte, off int64) error  { return b.pair.ReadIntegrity(p, off) }
func (b combinedOnly) WriteIntegrity(p []byte, off int64) error { return b.pair.WriteIntegrity(p, off) }
func (b combinedOnly) WriteAtFUAWithIntegrity(p, m []byte, off int64) (int, error) {
	return b.pair.WriteAtFUAWithIntegrity(p, m, off)
}
func (b combinedOnly) Flush() error { return b.pair.Flush() }
func (b combinedOnly) Size() int64  { return b.pair.Size() }
func (b combinedOnly) Close() error { return b.pair.Close() }

func TestIntegrityFUAPayloadOnlyCombinedTransport(t *testing.T) {
	pair := &pairOracle{durableOracle: newDurableOracle()}
	pair.stableMeta[1536] = []byte{7, 8}
	obs := &fuaObserver{}
	e, k := oracleEngine(t, BackendHandler(combinedOnly{pair}, obs))
	tag := 1
	d := (*uapi.UblksrvIODesc)(unsafe.Pointer(&k.desc[tag*24]))
	d.OpFlags = uint32(OpWrite) | uint32(FlagFUA)
	d.NrSectors = 1
	d.StartSector = 3
	payload := bytes.Repeat([]byte{5}, 512)
	copy(k.bufs[512:1024], payload)
	e.dispatch(tag - 1)
	cmd := (*uapi.UblksrvIOCmd)(unsafe.Pointer(k.sq[0].Cmd()))
	pair.crash()
	if k.sqLen != 1 || cmd.Tag != 1 || cmd.Result != 512 || len(obs.writes) != 1 || !obs.writes[0] ||
		pair.calls["pair"] != 1 || len(pair.calls) != 1 || !bytes.Equal(pair.data[1536], payload) || !bytes.Equal(pair.meta[1536], []byte{7, 8}) {
		t.Fatalf("trace: %+v calls=%v observer=%v", cmd, pair.calls, obs.writes)
	}
}

func TestIntegrityFUAPayloadOnlyCombinedError(t *testing.T) {
	pair := &pairOracle{durableOracle: newDurableOracle()}
	pair.err = fmt.Errorf("durability: %w", syscall.ENOSPC)
	obs := &fuaObserver{}
	r := fuaRequest(OpWrite, FlagFUA, 4, []byte{1, 2, 3, 4}, nil)
	BackendHandler(combinedOnly{pair}, obs).HandleRequest(r)
	if r.result != -int32(syscall.ENOSPC) || r.state.Load() != reqDone || len(obs.writes) != 1 || obs.writes[0] || pair.calls["pair"] != 1 || len(pair.calls) != 1 {
		t.Fatalf("result=%d calls=%v observer=%v", r.result, pair.calls, obs.writes)
	}
}
