package ctrl

import (
	"context"
	"errors"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/ehrlich-b/go-ublk/internal/uapi"
	"github.com/ehrlich-b/go-ublk/internal/uring"
)

func awaitCleanup(t *testing.T, a *AddCleanup) CleanupResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	r, err := a.Wait(ctx)
	if err != nil {
		t.Fatalf("cleanup wait: %v (%+v)", err, r)
	}
	return r
}
func ledger(k *fakeKernel) (int, int) {
	k.mu.Lock()
	defer k.mu.Unlock()
	n := 0
	for _, op := range k.ops {
		if op == uapi.UBLK_U_CMD_DEL_DEV {
			n++
		}
	}
	return len(k.devs), n
}
func startAbandonedAdd(t *testing.T, c *Controller, entered <-chan struct{}) *InFlightError {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		_, err := c.AddDev(ctx, AddDevOptions{DevID: AnyDevID, NrHwQueues: 1, QueueDepth: 8, MaxIOBufBytes: 1 << 20})
		result <- err
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("ADD was not submitted")
	}
	cancel()
	err := <-result
	var f *InFlightError
	if !errors.As(err, &f) || !errors.Is(err, context.Canceled) || f.Cleanup() == nil {
		t.Fatalf("missing receipt: %v", err)
	}
	return f
}

func TestAddCleanupCloseAndCompletion(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "success", true: "failure"}[fail], func(t *testing.T) {
			k := newFakeKernel()
			entered, release := make(chan struct{}), make(chan struct{})
			ring := k.ring()
			inner := ring.submit
			ring.submit = func(op uint32, cmd *uapi.UblksrvCtrlCmd) (uring.Result, error) {
				if op == uapi.UBLK_U_CMD_ADD_DEV {
					close(entered)
					<-release
					if fail {
						return controlTestResult(neg(syscall.EBUSY)), nil
					}
				}
				return inner(op, cmd)
			}
			c, slots := newTestControllerSlots(t, ring)
			f := startAbandonedAdd(t, c, entered)
			if err := c.Close(); err != nil {
				t.Fatal(err)
			}
			if _, unmaps := slots.counts(); unmaps != 0 || ring.closeCount() != 0 {
				t.Fatal("pending ADD released")
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
			defer cancel()
			if r, e := f.Cleanup().Wait(ctx); !errors.Is(e, context.DeadlineExceeded) || r.State != CleanupPending {
				t.Fatalf("pending: %+v %v", r, e)
			}
			close(release)
			<-f.Done()
			r := awaitCleanup(t, f.Cleanup())
			n, d := ledger(k)
			if fail {
				if r.State != CleanupNoDevice || !errors.Is(r.Err, syscall.EBUSY) || !errors.Is(f.Result(), syscall.EBUSY) || n != 0 || d != 0 {
					t.Fatalf("failure %+v result=%v ledger=%d,%d", r, f.Result(), n, d)
				}
			} else if r.State != CleanupDeleted || r.Err != nil || n != 0 || d != 1 {
				t.Fatalf("success %+v ledger=%d,%d", r, n, d)
			}
		})
	}
}

func TestAddCleanupBusyRetry(t *testing.T) {
	k := newFakeKernel()
	entered, release := make(chan struct{}), make(chan struct{})
	ring := k.ring()
	inner := ring.submit
	var attempts atomic.Int32
	ring.submit = func(op uint32, cmd *uapi.UblksrvCtrlCmd) (uring.Result, error) {
		if op == uapi.UBLK_U_CMD_ADD_DEV {
			close(entered)
			<-release
		}
		if op == uapi.UBLK_U_CMD_DEL_DEV && attempts.Add(1) == 1 {
			k.mu.Lock()
			k.ops = append(k.ops, op)
			k.mu.Unlock()
			return controlTestResult(neg(syscall.EBUSY)), nil
		}
		return inner(op, cmd)
	}
	c, slots := newTestControllerSlots(t, ring)
	f := startAbandonedAdd(t, c, entered)
	_ = c.Close()
	close(release)
	r := awaitCleanup(t, f.Cleanup())
	if r.State != CleanupFailed || !errors.Is(r.Err, syscall.EBUSY) {
		t.Fatalf("busy: %+v", r)
	}
	if n, d := ledger(k); n != 1 || d != 1 {
		t.Fatalf("ledger %d %d", n, d)
	}
	if _, unmaps := slots.counts(); unmaps != 0 {
		t.Fatal("closed before retry")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	r, err := f.Cleanup().Retry(ctx)
	if err != nil || r.State != CleanupDeleted {
		t.Fatalf("retry %+v %v", r, err)
	}
	// Redelivery of the completion and retry after deletion are idempotent.
	f.Cleanup().addFinished(0, nil, false)
	r, err = f.Cleanup().Retry(ctx)
	if err != nil || r.State != CleanupDeleted {
		t.Fatalf("duplicate retry %+v %v", r, err)
	}
	if n, d := ledger(k); n != 0 || d != 2 {
		t.Fatalf("ledger %d %d", n, d)
	}
}

func TestAddCleanupTimedOutDeleteReapedBeforeRetry(t *testing.T) {
	k := newFakeKernel()
	entered, release, delEntered, delRelease := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	ring := k.ring()
	inner := ring.submit
	ring.submit = func(op uint32, cmd *uapi.UblksrvCtrlCmd) (uring.Result, error) {
		if op == uapi.UBLK_U_CMD_ADD_DEV {
			close(entered)
			<-release
		}
		if op == uapi.UBLK_U_CMD_DEL_DEV {
			close(delEntered)
			<-delRelease
		}
		return inner(op, cmd)
	}
	c, slots := newTestControllerSlots(t, ring)
	c.cleanupTimeout = 20 * time.Millisecond
	f := startAbandonedAdd(t, c, entered)
	_ = c.Close()
	close(release)
	<-delEntered
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	r, err := f.Cleanup().Retry(ctx)
	if !errors.Is(err, context.DeadlineExceeded) || r.State != CleanupPending {
		t.Fatalf("unresolved delete: %+v %v", r, err)
	}
	if _, unmaps := slots.counts(); unmaps != 0 {
		t.Fatal("freed while delete pending")
	}
	close(delRelease)
	r = awaitCleanup(t, f.Cleanup())
	if r.State != CleanupDeleted {
		t.Fatalf("late delete: %+v", r)
	}
	if n, d := ledger(k); n != 0 || d != 1 {
		t.Fatalf("ledger %d %d", n, d)
	}
}

func TestAddCleanupConcurrentCloseAndCompletion(t *testing.T) {
	for i := 0; i < 30; i++ {
		k := newFakeKernel()
		entered, release, start := make(chan struct{}), make(chan struct{}), make(chan struct{})
		ring := k.ring()
		inner := ring.submit
		ring.submit = func(op uint32, cmd *uapi.UblksrvCtrlCmd) (uring.Result, error) {
			if op == uapi.UBLK_U_CMD_ADD_DEV {
				close(entered)
				<-release
			}
			return inner(op, cmd)
		}
		c, slots := newTestControllerSlots(t, ring)
		f := startAbandonedAdd(t, c, entered)
		closed := make(chan struct{})
		go func() { <-start; _ = c.Close(); close(closed) }()
		go func() { <-start; close(release) }()
		close(start)
		<-closed
		r := awaitCleanup(t, f.Cleanup())
		if n, d := ledger(k); r.State != CleanupDeleted || n != 0 || d != 1 {
			t.Fatalf("iteration %d: %+v ledger %d,%d", i, r, n, d)
		}
		if created, unmaps := slots.counts(); created != unmaps || len(c.PendingAddCleanups()) != 0 {
			t.Fatalf("iteration %d: slots %d,%d", i, created, unmaps)
		}
	}
}

func TestAddCleanupUnknownAddIsRetained(t *testing.T) {
	k := newFakeKernel()
	ring := k.ring()
	inner := ring.submit
	sentinel := errors.Join(errors.New("lost transport completion"), uring.ErrCtrlTimeout)
	ring.submit = func(op uint32, cmd *uapi.UblksrvCtrlCmd) (uring.Result, error) {
		if op == uapi.UBLK_U_CMD_ADD_DEV {
			return nil, sentinel
		}
		return inner(op, cmd)
	}
	c, slots := newTestControllerSlots(t, ring)
	_, err := c.AddDev(context.Background(), AddDevOptions{DevID: AnyDevID, NrHwQueues: 1, QueueDepth: 8, MaxIOBufBytes: 1 << 20})
	var receipt *AddCleanupError
	if !errors.As(err, &receipt) || !errors.Is(err, sentinel) {
		t.Fatalf("missing unknown receipt: %v", err)
	}
	_ = c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancel()
	r, err := receipt.Cleanup.Retry(ctx)
	if !errors.Is(err, context.DeadlineExceeded) || r.State != CleanupPending || !errors.Is(r.Err, sentinel) {
		t.Fatalf("unknown: %+v %v", r, err)
	}
	if len(c.PendingAddCleanups()) != 1 {
		t.Fatal("lost unknown owner")
	}
	if _, unmaps := slots.counts(); unmaps != 0 {
		t.Fatal("unmapped unknown command storage")
	}
	if _, d := ledger(k); d != 0 {
		t.Fatalf("deleted despite unknown ADD: %d", d)
	}
}

func TestAddCleanupWaitsForUnresolvedSet(t *testing.T) {
	k := newFakeKernel()
	addEntered, addRelease := make(chan struct{}), make(chan struct{})
	setEntered, setRelease := make(chan struct{}), make(chan struct{})
	ring := k.ring()
	inner := ring.submit
	ring.submit = func(op uint32, cmd *uapi.UblksrvCtrlCmd) (uring.Result, error) {
		if op == uapi.UBLK_U_CMD_ADD_DEV {
			res, err := inner(op, cmd) // device exists, but ADD has not completed
			close(addEntered)
			<-addRelease
			return res, err
		}
		if op == uapi.UBLK_U_CMD_SET_PARAMS {
			close(setEntered)
			<-setRelease
		}
		return inner(op, cmd)
	}
	c, slots := newTestControllerSlots(t, ring)
	f := startAbandonedAdd(t, c, addEntered)
	setCtx, cancelSet := context.WithCancel(context.Background())
	setResult := make(chan error, 1)
	go func() { setResult <- c.SetParams(setCtx, 0, &uapi.UblkParams{Types: uapi.UBLK_PARAM_TYPE_BASIC}) }()
	select {
	case <-setEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("SET not submitted")
	}
	cancelSet()
	var setFlight *InFlightError
	if err := <-setResult; !errors.As(err, &setFlight) {
		t.Fatalf("SET not in flight: %v", err)
	}
	_ = c.Close()
	close(addRelease)
	<-f.Done()
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	r, err := f.Cleanup().Wait(ctx)
	if !errors.Is(err, context.DeadlineExceeded) || r.State != CleanupPending {
		t.Fatalf("SET still pending: %+v %v", r, err)
	}
	if n, d := ledger(k); n != 1 || d != 0 {
		t.Fatalf("delete raced SET: %d %d", n, d)
	}
	if _, unmaps := slots.counts(); unmaps != 0 {
		t.Fatal("freed resources with SET pending")
	}
	close(setRelease)
	<-setFlight.Done()
	r = awaitCleanup(t, f.Cleanup())
	if n, d := ledger(k); r.State != CleanupDeleted || n != 0 || d != 1 {
		t.Fatalf("cleanup %+v ledger %d %d", r, n, d)
	}
	if created, unmaps := slots.counts(); created != unmaps {
		t.Fatalf("resources %d %d", created, unmaps)
	}
}

func TestAddCleanupUnsubmittedAddReleasesOwner(t *testing.T) {
	k := newFakeKernel()
	ring := k.ring()
	inner := ring.submit
	ring.submit = func(op uint32, cmd *uapi.UblksrvCtrlCmd) (uring.Result, error) {
		if op == uapi.UBLK_U_CMD_ADD_DEV {
			return nil, uring.ErrRingFull
		}
		return inner(op, cmd)
	}
	c, slots := newTestControllerSlots(t, ring)
	_, err := c.AddDev(context.Background(), AddDevOptions{DevID: AnyDevID, NrHwQueues: 1, QueueDepth: 8, MaxIOBufBytes: 1 << 20})
	if !errors.Is(err, uring.ErrRingFull) || len(c.PendingAddCleanups()) != 0 {
		t.Fatalf("unsubmitted ADD: err=%v owners=%d", err, len(c.PendingAddCleanups()))
	}
	_ = c.Close()
	created, unmapped := slots.counts()
	if n, d := ledger(k); n != 0 || d != 0 || created != unmapped {
		t.Fatalf("devices=%d DEL=%d resources=%d/%d", n, d, created, unmapped)
	}
}

func TestAddCleanupTimeoutCauseTakesPrecedence(t *testing.T) {
	k := newFakeKernel()
	ring := k.ring()
	inner := ring.submit
	ring.submit = func(op uint32, cmd *uapi.UblksrvCtrlCmd) (uring.Result, error) {
		if op == uapi.UBLK_U_CMD_ADD_DEV {
			return nil, errors.Join(uring.ErrCtrlTimeout, uring.ErrRingFull)
		}
		return inner(op, cmd)
	}
	c, slots := newTestControllerSlots(t, ring)
	_, err := c.AddDev(context.Background(), AddDevOptions{DevID: AnyDevID, NrHwQueues: 1, QueueDepth: 8, MaxIOBufBytes: 1 << 20})
	var receipt *AddCleanupError
	if !errors.As(err, &receipt) || !errors.Is(err, uring.ErrRingFull) || receipt.Cleanup.Result().State != CleanupPending {
		t.Fatalf("unreaped ADD: %v", err)
	}
	_ = c.Close()
	if _, unmapped := slots.counts(); unmapped != 0 {
		t.Fatal("unreaped command storage unmapped")
	}
}

// A lost privilege probe is read-only; no DEL was submitted and retry is safe.
func TestAddCleanupDelayedUnknownProbeCanRetry(t *testing.T) {
	k := newFakeKernel()
	addEntered, addRelease := make(chan struct{}), make(chan struct{})
	probeEntered, probeRelease := make(chan struct{}), make(chan struct{})
	ring := k.ring()
	inner := ring.submit
	var probes atomic.Int32
	ring.submit = func(op uint32, cmd *uapi.UblksrvCtrlCmd) (uring.Result, error) {
		if op == uapi.UBLK_U_CMD_ADD_DEV {
			close(addEntered)
			<-addRelease
		}
		if op == uapi.UBLK_U_CMD_GET_DEV_INFO && probes.Add(1) == 1 {
			close(probeEntered)
			<-probeRelease
			return nil, uring.ErrCtrlTimeout
		}
		return inner(op, cmd)
	}
	c, _ := newTestControllerSlots(t, ring)
	c.cleanupTimeout = 20 * time.Millisecond
	f := startAbandonedAdd(t, c, addEntered)
	_ = c.Close()
	close(addRelease)
	<-probeEntered
	// The cleanup context must expire while the probe is still in flight.
	time.Sleep(50 * time.Millisecond)
	close(probeRelease)
	r := awaitCleanup(t, f.Cleanup())
	if r.State != CleanupFailed || !errors.Is(r.Err, context.DeadlineExceeded) {
		t.Fatalf("probe should be retryable: %+v", r)
	}
	if n, d := ledger(k); n != 1 || d != 0 {
		t.Fatalf("before retry: devices=%d DEL=%d", n, d)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	r, err := f.Cleanup().Retry(ctx)
	if err != nil || r.State != CleanupDeleted {
		t.Fatalf("retry: %+v %v", r, err)
	}
	if n, d := ledger(k); n != 0 || d != 1 {
		t.Fatalf("after retry: devices=%d DEL=%d", n, d)
	}
}
