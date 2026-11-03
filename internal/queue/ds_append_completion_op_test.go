package queue

import (
	"fmt"
	"syscall"
	"testing"
)

// TestDsAppendCompletionOp checks that a zone-append completion is accepted
// only for an OpZoneAppend request: any other operation with a nil error must
// fail with EINVAL without publishing a sector, while a non-nil error and a
// valid append keep their usual results. Every case must complete exactly once.
func TestDsAppendCompletionOp(t *testing.T) {
	const sentinel = ^uint64(0) - 1 // a sector no valid append result below uses

	assertDoneOnce := func(t *testing.T, r *Request) {
		t.Helper()
		if got := r.state.Load(); got != reqDone {
			t.Fatalf("state = %d, want reqDone (%d)", got, reqDone)
		}
		// finish panics on a second completion, so this proves the request
		// reached reqDone through exactly one completion.
		func() {
			defer func() {
				if recover() == nil {
					t.Error("second completion succeeded; want exactly one completion")
				}
			}()
			r.finish(0)
		}()
	}

	for _, op := range []Op{OpRead, OpWrite, OpFlush, OpReportZones} {
		t.Run("wrong op "+op.String(), func(t *testing.T) {
			r := &Request{e: &engine{}, Op: op, Length: 4096, lba: sentinel}
			r.state.Store(reqDispatching)

			r.CompleteZoneAppend(^uint64(0), nil)

			if want := -int32(syscall.EINVAL); r.result != want {
				t.Fatalf("result = %d, want %d (EINVAL)", r.result, want)
			}
			if r.lba != sentinel {
				t.Fatalf("lba = %#x, want unchanged %#x", r.lba, sentinel)
			}
			assertDoneOnce(t, r)
		})
	}

	t.Run("wrong op keeps error precedence", func(t *testing.T) {
		r := &Request{e: &engine{}, Op: OpRead, Length: 4096, lba: sentinel}
		r.state.Store(reqDispatching)

		r.CompleteZoneAppend(^uint64(0), syscall.EROFS)

		if want := -int32(syscall.EROFS); r.result != want {
			t.Fatalf("result = %d, want %d (EROFS)", r.result, want)
		}
		if r.lba != sentinel {
			t.Fatalf("lba = %#x, want unchanged %#x", r.lba, sentinel)
		}
		assertDoneOnce(t, r)
	})

	for _, sector := range []uint64{0, 1, 1 << 40, ^uint64(0)} {
		t.Run(fmt.Sprintf("valid append sector %#x", sector), func(t *testing.T) {
			r := &Request{e: &engine{}, Op: OpZoneAppend, Length: 4096, lba: sentinel}
			r.state.Store(reqDispatching)

			r.CompleteZoneAppend(sector, nil)

			if want := int32(r.Length); r.result != want {
				t.Fatalf("result = %d, want %d (the full length)", r.result, want)
			}
			if r.lba != sector {
				t.Fatalf("lba = %#x, want %#x", r.lba, sector)
			}
			assertDoneOnce(t, r)
		})
	}

	t.Run("valid append keeps error precedence", func(t *testing.T) {
		r := &Request{e: &engine{}, Op: OpZoneAppend, Length: 4096, lba: sentinel}
		r.state.Store(reqDispatching)

		r.CompleteZoneAppend(^uint64(0), syscall.EROFS)

		if want := -int32(syscall.EROFS); r.result != want {
			t.Fatalf("result = %d, want %d (EROFS)", r.result, want)
		}
		if r.lba != sentinel {
			t.Fatalf("lba = %#x, want unchanged %#x", r.lba, sentinel)
		}
		assertDoneOnce(t, r)
	})
}
