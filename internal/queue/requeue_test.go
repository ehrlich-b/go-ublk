package queue

import (
	"bytes"
	"syscall"
	"testing"
	"unsafe"

	"ublk.ehrlich.dev/go-ublk/internal/uapi"
)

// Reap only the deliveries already posted by the fake driver, and submit
// their completions without starting a background engine.
func submitDelivered(t *testing.T, e *engine, k *fakeKernel) []fkCommit {
	t.Helper()
	e.drainCQEs()
	e.drainCompletions()
	if e.cfg.batch {
		e.flushBatchCommits()
	}
	if _, err := k.Submit(); err != nil {
		t.Fatal(err)
	}
	commits, violations := k.snapshot()
	if len(violations) != 0 || e.err != nil {
		t.Fatalf("protocol violations %v, engine error %v", violations, e.err)
	}
	return commits
}

func TestCopyReadPartial4Kn(t *testing.T) {
	for _, mode := range []string{"single", "batch"} {
		t.Run(mode, func(t *testing.T) {
			data := pattern(8192, 23)
			e, k := scheduledEngineMode(t, 2, HandlerFunc(func(r *Request) {
				copy(r.Data, data[r.Offset:])
				if r.Offset == 0 {
					r.CompleteN(512, nil)
					return
				}
				r.Complete(nil)
			}), mode == "batch", dispatchCase{inline: true})
			e.cfg.logicalBlockSize = 4096
			e.cfg.capacity = func() int64 { return int64(len(data)) }
			k.inject(0, fkReq{op: uapi.UBLK_IO_OP_READ, nr: 16})
			c := submitDelivered(t, e, k)
			if len(c) != 1 || c[0].result != 512 {
				t.Fatalf("expected a 512-byte prefix, got %v", c)
			}
			// The block layer advances by sectors and may use another tag.
			done := uint32(c[0].result / uapi.SectorSize)
			k.inject(1, fkReq{op: uapi.UBLK_IO_OP_READ, sector: uint64(done), nr: 16 - done})
			c = submitDelivered(t, e, k)
			if len(c) != 2 || c[1].result != 7680 {
				t.Fatalf("expected the entire requeued tail, got %d commits, last result %d", len(c), c[len(c)-1].result)
			}
			if !bytes.Equal(append(c[0].data, c[1].data...), data) {
				t.Fatal("partial read changed the contents")
			}
		})
	}
}

func TestPartialReadAlignmentGuard(t *testing.T) {
	for _, tc := range []struct {
		name        string
		op          Op
		start       uint64
		n           uint32
		size        int64
		user, fixed bool
	}{
		{"write", OpWrite, 1, 7, 4096, false, false},
		{"discard", OpDiscard, 1, 7, 4096, false, false},
		{"zero-copy", OpRead, 1, 7, 4096, false, true},
		{"user-copy", OpRead, 1, 7, 4096, true, false},
		{"unaligned-end", OpRead, 1, 6, 4096, false, false},
		{"beyond-end", OpRead, 9, 7, 4096, false, false},
		{"oversized", OpRead, 1, 15, 8192, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := uapi.UblksrvIODesc{OpFlags: uint32(tc.op), StartSector: tc.start, NrSectors: tc.n}
			cfg := engineConfig{
				tagHi: 1, desc: unsafe.Pointer(&d), descStride: 24, inline: true,
				logicalBlockSize: 4096, bufSize: 4096, userCopy: tc.user,
				capacity: func() int64 { return tc.size },
				handler:  HandlerFunc(func(*Request) { t.Error("unexpected handler call") }),
			}
			if tc.fixed {
				cfg.zeroCopy = &zeroCopyConfig{fd: 77}
			}
			e := newEngine(cfg)
			e.ring = newFakeKernel(t, 1, 4096)
			e.dispatch(0)
			if r := e.head.Load(); r == nil || r.result != -int32(syscall.EIO) {
				t.Fatal("invalid request escaped the range check")
			}
		})
	}
}

// A FETCH already owned by the kernel may have a completion waiting in
// the ring when UPDATE_SIZE returns. The next FETCH must use the new size.
func TestShrinkPendingDelivery(t *testing.T) {
	for _, tc := range []struct {
		name        string
		batch, grow bool
	}{
		{"single", false, false}, {"batch", true, false},
		{"grow-shrink", false, true}, {"batch-grow-shrink", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const small, large = 4096, 8192
			q := &Queue{}
			if tc.grow {
				q.SetCapacity(small)
			} else {
				q.SetCapacity(large)
			}
			h := HandlerFunc(func(r *Request) {
				if r.Offset != small || len(r.Data) != 512 {
					t.Errorf("unexpected delivery at %d length %d", r.Offset, len(r.Data))
				}
				r.Complete(nil)
			})
			k := newFakeKernel(t, 2, 4096)
			e := newEngine(engineConfig{
				capacity: q.capacity.Load, logicalBlockSize: 512, handler: h, inline: true,
				tagHi: 2, batch: tc.batch, charFd: -1, descStride: 24, desc: unsafe.Pointer(&k.desc[0]),
				bufSize: 4096, bufs: unsafe.Pointer(&k.bufs[0]),
				newRing: func(uint32) (ring, error) { return k, nil },
			})
			q.engines = []*engine{e}
			t.Cleanup(e.teardown)
			if err := e.setup(); err != nil {
				t.Fatal(err)
			}
			e.drainCQEs()
			q.SetCapacity(large)
			r := fkReq{op: uapi.UBLK_IO_OP_READ, sector: small / 512, nr: 1}
			k.inject(0, r)
			if k.CQReady() == 0 {
				t.Fatal("expected an outstanding delivery")
			}
			q.SetCapacity(small)
			if tc.grow {
				// A second shrink must not overwrite the first delivery.
				q.SetCapacity(small / 2)
			}
			c := submitDelivered(t, e, k)
			if len(c) != 1 || c[0].result != 512 {
				t.Fatalf("pending read at byte 4096 after shrink: %+v", c)
			}
			// The consumed tag and an idle tag both obey the new limit.
			k.inject(0, r)
			k.inject(1, r)
			c = submitDelivered(t, e, k)
			if len(c) != 3 || c[1].result != -int32(syscall.EIO) || c[2].result != -int32(syscall.EIO) {
				t.Fatalf("out-of-range read after shrink: %+v", c)
			}
		})
	}
}
