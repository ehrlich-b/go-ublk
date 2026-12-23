package queue

import (
	"bytes"
	"io"
	"syscall"
	"testing"
	"unsafe"

	"ublk.ehrlich.dev/go-ublk/internal/uapi"
)

// A synchronous stepper calls the current engine API without a ring syscall,
// goroutine scheduling, wall-clock delays, device, or simulated completion loop.
func oracleEngine(t *testing.T, h Handler) (*engine, *fakeKernel) {
	t.Helper()
	k := newFakeKernel(t, 4, 512)
	e := newEngine(engineConfig{
		capacity: testCapacity, logicalBlockSize: 512, tagLo: 1, tagHi: 4, desc: unsafe.Pointer(&k.desc[0]),
		descStride: 24, bufs: unsafe.Pointer(&k.bufs[0]), bufSize: 512, handler: h, inline: true})
	e.ring = k
	return e, k
}

func oracleDescriptor(k *fakeKernel, tag int, sector uint64) {
	d := (*uapi.UblksrvIODesc)(unsafe.Pointer(&k.desc[tag*24]))
	d.OpFlags, d.NrSectors, d.StartSector = uint32(OpRead), 1, sector
}

type oracleShortBackend struct {
	count int
	err   error
}

func (b *oracleShortBackend) ReadAt(p []byte, _ int64) (int, error) {
	copy(p, []byte{7, 8})
	return b.count, b.err
}
func (b *oracleShortBackend) WriteAt([]byte, int64) (int, error) { return b.count, b.err }
func (*oracleShortBackend) Size() int64                          { return 512 }
func (*oracleShortBackend) Flush() error                         { return nil }
func (*oracleShortBackend) Close() error                         { return nil }

func TestOracleBackendShort(t *testing.T) {
	b := &oracleShortBackend{count: 2}
	e := newEngine(engineConfig{})
	for _, op := range []Op{OpRead, OpWrite} {
		r := &Request{e: e, Op: op, Length: 512, Data: bytes.Repeat([]byte{99}, 512)}
		r.state.Store(reqDispatching)
		BackendHandler(b, nil).HandleRequest(r)
		if r.result != -int32(syscall.EIO) || r.state.Load() != reqDone {
			t.Fatalf("oracle: backend short %v result=%d state=%d", op, r.result, r.state.Load())
		}
		if op == OpRead && !bytes.Equal(r.Data[:4], []byte{7, 8, 99, 99}) {
			t.Fatal("oracle: short payload changed")
		}
	}
	b.count, b.err = 512, io.EOF
	r := &Request{e: e, Op: OpRead, Length: 512, Data: make([]byte, 512)}
	r.state.Store(reqDispatching)
	BackendHandler(b, nil).HandleRequest(r)
	if r.result != 512 {
		t.Fatalf("oracle: full EOF result=%d", r.result)
	}
}

func TestOracleCompletionCounts(t *testing.T) {
	for mode := 0; mode < 3; mode++ {
		e := newEngine(engineConfig{})
		if mode == 1 {
			e.cfg.userCopy = true
		}
		if mode == 2 {
			e.cfg.zeroCopy = &zeroCopyConfig{}
		}
		for _, op := range []Op{OpRead, OpWrite} {
			for _, n := range []int{-1, 0, 1, 511, 512, 513} {
				r := &Request{e: e, Op: op, Length: 512, Flags: FlagSharedMemory, Data: make([]byte, 512)}
				r.state.Store(reqDispatching)
				r.CompleteN(n, nil)
				want := -int32(syscall.EIO)
				if n == 512 || (mode == 0 && op == OpRead && (n == 1 || n == 511)) {
					want = int32(n)
				}
				if r.result != want || r.state.Load() != reqDone {
					t.Fatalf("oracle: mode=%d op=%v n=%d result=%d want=%d state=%d", mode, op, n, r.result, want, r.state.Load())
				}
			}
		}
	}
}

func TestOracleCancellation(t *testing.T) {
	calls := 0
	e, _ := oracleEngine(t, HandlerFunc(func(*Request) { calls++ }))
	e.handleIO(0, -int32(syscall.ECANCELED))
	if e.tags[0] != tagAborted || e.live != 2 || e.err != nil || calls != 0 {
		t.Fatalf("oracle: cancel state=%d live=%d err=%v calls=%d", e.tags[0], e.live, e.err, calls)
	}
	// A delayed duplicate cancellation cannot decrement the live count twice.
	e.handleIO(0, -int32(syscall.ECANCELED))
	if e.err == nil || e.live != 2 || e.tags[0] != tagAborted || calls != 0 {
		t.Fatalf("oracle: duplicate cancellation live=%d state=%d err=%v calls=%d", e.live, e.tags[0], e.err, calls)
	}
}

func TestOracleRequestOwnership(t *testing.T) {
	calls := 0
	e, k := oracleEngine(t, HandlerFunc(func(r *Request) {
		calls++
		if r.Offset != int64(r.Tag)*512 || r.Length != 512 {
			t.Fatalf("oracle: descriptor tag=%d offset=%d length=%d", r.Tag, r.Offset, r.Length)
		}
		for i := range r.Data {
			r.Data[i] = byte(30 + r.Tag)
		}
		r.Complete(nil)
	}))
	for _, tag := range []int{3, 1, 3} {
		oracleDescriptor(k, tag, uint64(tag))
		e.dispatch(tag - 1)
	}
	if calls != 3 || e.handlers.Load() != 0 {
		t.Fatalf("oracle: calls=%d owners=%d", calls, e.handlers.Load())
	}
	if !bytes.Equal(k.bufs[512:1024], bytes.Repeat([]byte{31}, 512)) ||
		!bytes.Equal(k.bufs[1536:2048], bytes.Repeat([]byte{33}, 512)) ||
		!bytes.Equal(k.bufs[:512], make([]byte, 512)) {
		t.Fatal("oracle: tag buffers alias")
	}
	for i, tag := range []uint16{3, 1, 3} {
		cmd := (*uapi.UblksrvIOCmd)(unsafe.Pointer(k.sq[i].Cmd()))
		if cmd.Tag != tag || cmd.Result != 512 {
			t.Fatalf("oracle: commit %d tag=%d result=%d", i, cmd.Tag, cmd.Result)
		}
	}
}

func TestOracleStaleCompletion(t *testing.T) {
	calls := 0
	var held *Request
	e, k := oracleEngine(t, HandlerFunc(func(r *Request) { calls++; held = r }))
	oracleDescriptor(k, 2, 5)
	e.dispatch(1) // Inline handler defers completion and owns this request.
	e.abandon()
	if e.finished() {
		t.Fatal("oracle: abandon released a held request")
	}
	e.handleIO(1, uapi.UBLK_IO_RES_OK) // A stale fetch cannot take the handler's tag.
	if e.err == nil || calls != 1 || e.handlers.Load() != 1 || held.state.Load() != reqAsync {
		t.Fatalf("oracle: stale CQE calls=%d owners=%d state=%d err=%v", calls, e.handlers.Load(), held.state.Load(), e.err)
	}
	held.Complete(syscall.ECANCELED)
	e.drainCompletions()
	if !e.finished() || e.handlers.Load() != 0 || held.state.Load() != reqIdle || k.sqLen != 1 {
		t.Fatalf("oracle: drain finished=%v owners=%d state=%d commits=%d", e.finished(), e.handlers.Load(), held.state.Load(), k.sqLen)
	}
	cmd := (*uapi.UblksrvIOCmd)(unsafe.Pointer(k.sq[0].Cmd()))
	if cmd.Tag != 2 || cmd.Result != -int32(syscall.ECANCELED) {
		t.Fatalf("oracle: delayed completion tag=%d result=%d", cmd.Tag, cmd.Result)
	}
}
