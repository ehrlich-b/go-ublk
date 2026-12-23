package queue

import (
	"errors"
	"slices"
	"syscall"
	"testing"
	"time"

	"ublk.ehrlich.dev/go-ublk/internal/uapi"
)

// A fatal COMMIT_IO_CMDS error must not requeue the commit: finished() waits
// for pendingCommit to drain, so resending would keep the queue alive forever.
func TestFatalBatchCommitIsNotResent(t *testing.T) {
	e, k := scheduledEngineMode(t, 1, HandlerFunc(func(r *Request) { r.Complete(nil) }), true, dispatchCase{inline: true})
	k.inject(0, fkReq{op: uapi.UBLK_IO_OP_READ, nr: 8})
	e.drainCQEs()
	e.drainCompletions()
	e.flushBatchCommits()
	slot := -1
	for i := range e.commitSent {
		if e.commitSent[i] != nil {
			slot = i
		}
	}
	if slot < 0 {
		t.Fatal("no commit in flight")
	}
	e.committed(slot, -int32(syscall.ENODEV))
	if !errors.Is(e.err, syscall.ENODEV) || len(e.pendingCommit) != 0 || !e.finished() {
		t.Fatalf("err=%v pending=%d finished=%v", e.err, len(e.pendingCommit), e.finished())
	}
}

func TestBatchCommitErrorsInRunningLoop(t *testing.T) {
	complete := HandlerFunc(func(r *Request) { r.Complete(nil) })
	t.Run("fatal error stops the queue", func(t *testing.T) {
		// A dead device fails every commit. The count is bounded so that a
		// queue which resends ends and fails here instead of hanging.
		const failures = 1000
		k := newFakeKernel(t, 2, testBufSize)
		k.commitErrs = slices.Repeat([]syscall.Errno{syscall.ENODEV}, failures)
		e := startBatchEngine(t, k, complete, dispatchCase{inline: true})
		k.inject(0, fkReq{op: uapi.UBLK_IO_OP_READ, nr: 8})
		waitDone(t, e)
		k.mu.Lock()
		sent := failures - len(k.commitErrs)
		k.mu.Unlock()
		if !errors.Is(e.err, syscall.ENODEV) || sent != 1 {
			t.Fatalf("err=%v commits sent=%d, want 1", e.err, sent)
		}
	})
	t.Run("busy commit is sent again once", func(t *testing.T) {
		k := newFakeKernel(t, 2, testBufSize)
		k.commitErrs = []syscall.Errno{syscall.EBUSY}
		e := startBatchEngine(t, k, complete, dispatchCase{inline: true})
		k.inject(0, fkReq{op: uapi.UBLK_IO_OP_READ, nr: 8, id: 1})
		k.waitCommits(1, 5*time.Second)
		k.stop()
		waitDone(t, e)
		c, v := k.snapshot()
		if e.err != nil || len(v) != 0 || len(c) != 1 || c[0].id != 1 || c[0].result != 4096 {
			t.Fatalf("err=%v violations=%v commits=%+v", e.err, v, c)
		}
	})
}
