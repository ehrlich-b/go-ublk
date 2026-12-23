package ublk

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"ublk.ehrlich.dev/go-ublk/internal/uapi"
)

// consumerWaitContext observes a pending receipt wait without sleeps. The fake
// SET stays blocked until the documented caller actually waits for cleanup.
type consumerWaitContext struct {
	context.Context
	once    sync.Once
	entered chan struct{}
}

func (c *consumerWaitContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.entered) })
	return c.Context.Done()
}

// CheckCreationFailure is a test-only bridge: an external consumer supplies its
// real caller, while the existing transport fake creates an actual public receipt.
func CheckCreationFailure(t *testing.T, report func(context.Context, error) error) {
	t.Helper()
	for _, retry := range []bool{false, true} {
		name := "cancelled after ownership"
		if retry {
			name = "cleanup failure retry"
		}
		t.Run(name, func(t *testing.T) {
			l := &cleanupLedger{blocked: uapi.UBLK_U_CMD_SET_PARAMS, entered: make(chan struct{}), release: make(chan struct{})}
			if retry {
				l.failDel = 1
			}
			l.setup(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			created := make(chan error, 1)
			go func() {
				_, err := CreateContext(ctx, DefaultParams(NewMockBackend(1<<20)), nil)
				created <- err
			}()
			awaitEvent(t, l.entered)
			cancel()
			var creationErr error
			select {
			case creationErr = <-created:
			case <-time.After(3 * time.Second):
				t.Fatal("cancelled creation did not return")
			}
			c := receipt(t, creationErr)
			var release sync.Once
			unblock := func() { release.Do(func() { close(l.release) }) }
			// Also clean up failed mutation fixtures; the assertions below must
			// observe the caller's ownership disposition before this fallback.
			t.Cleanup(func() {
				unblock()
				if awaitReceipt(t, c).State == CreationCleanupFailed {
					cleanupCtx, stop := context.WithTimeout(context.Background(), 3*time.Second)
					defer stop()
					if _, err := c.Retry(cleanupCtx); err != nil {
						t.Fatal(err)
					}
				}
				awaitReleased(t, l)
			})
			n, d, _, a, b := l.snapshot()
			if !errors.Is(creationErr, context.Canceled) || c.Result().State != CreationCleanupPending || n != 1 || d != 0 || a == b {
				t.Fatalf("before handoff: error=%v receipt=%+v devices=%d deletes=%d resources=%d/%d", creationErr, c.Result(), n, d, a, b)
			}
			cleanupCtx, stop := context.WithTimeout(context.Background(), 3*time.Second)
			defer stop()
			waitCtx := &consumerWaitContext{Context: cleanupCtx, entered: make(chan struct{})}
			reported := make(chan error, 1)
			go func() { reported <- report(waitCtx, fmt.Errorf("wrapped creation: %w", creationErr)) }()
			select {
			case <-waitCtx.entered:
			case got := <-reported:
				t.Fatalf("caller skipped pending receipt wait: error=%v devices=%d owners retained", got, n)
			case <-cleanupCtx.Done():
				t.Fatal("caller never waited for its receipt")
			}
			unblock()
			var got error
			select {
			case got = <-reported:
			case <-cleanupCtx.Done():
				t.Fatal("consumer cleanup did not finish")
			}
			wantDeletes := 1
			if retry {
				wantDeletes = 2
			}
			n, d, _, a, b = l.snapshot()
			if !errors.Is(got, context.Canceled) || !strings.Contains(fmt.Sprint(got), "cleanup complete; device deleted") || c.Result().State != CreationCleanupDeleted || n != 0 || d != wantDeletes || a != b || (retry && !errors.Is(got, syscall.EINTR)) {
				t.Fatalf("consumer handoff: error=%v receipt=%+v devices=%d deletes=%d resources=%d/%d", got, c.Result(), n, d, a, b)
			}
			t.Logf("expected/observed: real CreationError passed through CreationFailure, cancellation preserved, deletes=%d devices=0 owners=0 resources=%d/%d; error=%v", d, a, b, got)
		})
	}
}
