package queue

import (
	"syscall"
	"testing"
)

func TestCompletionModeMatrixContract(t *testing.T) {
	for _, mode := range []string{"copy", "user", "zero"} {
		for _, op := range []Op{OpRead, OpWrite, OpZoneAppend} {
			for _, n := range []int{-1, 0, 1, 511, 512, 513} {
				t.Run("matrix", func(t *testing.T) {
					e := &engine{}
					if mode == "user" {
						e.cfg.userCopy = true
					}
					if mode == "zero" {
						e.cfg.zeroCopy = &zeroCopyConfig{}
					}
					// Suppress data copies in the user-copy case; the mode still forbids partial results.
					r := &Request{e: e, Op: op, Length: 512, Flags: FlagSharedMemory}
					r.state.Store(reqDispatching)
					r.CompleteN(n, nil)
					want := -int32(syscall.EIO)
					if n == 512 || (mode == "copy" && op == OpRead && n > 0 && n < 512) {
						want = int32(n)
					}
					if r.result != want || r.state.Load() != reqDone {
						t.Fatalf("%s %s n=%d got=%d want=%d state=%d", mode, op, n, r.result, want, r.state.Load())
					}
				})
			}
		}
	}
	for _, op := range []Op{OpRead, OpWrite, OpFlush, OpDiscard} {
		r := &Request{e: &engine{}, Op: op, Length: 512}
		r.state.Store(reqDispatching)
		r.CompleteN(-1, syscall.ENOSPC)
		if r.result != -int32(syscall.ENOSPC) {
			t.Fatal("error precedence")
		}
	}
	r := &Request{e: &engine{}, Op: OpFlush, Length: 0}
	r.state.Store(reqDispatching)
	r.CompleteN(0, nil)
	if r.result != 0 {
		t.Fatal("no-data result")
	}
}
