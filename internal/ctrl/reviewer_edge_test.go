package ctrl

import (
	"context"
	"errors"
	"syscall"
	"testing"
	"time"

	"github.com/ehrlich-b/go-ublk/internal/uapi"
	"github.com/ehrlich-b/go-ublk/internal/uring"
)

// minimalRing.SubmitCtrlCmdContext checks ctx.Err before acquiring or publishing
// an SQE. Model that contract with barriers between exec's check and the ring's.
func TestReviewerUnsubmittedSetDoesNotBlockCleanup(t *testing.T) {
	k := newFakeKernel()
	addEntered, addRelease := make(chan struct{}), make(chan struct{})
	setEntered, setRelease := make(chan struct{}), make(chan struct{})
	ring := k.ring()
	inner := ring.submit
	ring.submitCtx = func(ctx context.Context, op uint32, cmd *uapi.UblksrvCtrlCmd) (uring.Result, error) {
		if op == uapi.UBLK_U_CMD_ADD_DEV {
			r, err := inner(op, cmd)
			close(addEntered)
			<-addRelease
			return r, err
		}
		if op == uapi.UBLK_U_CMD_SET_PARAMS {
			close(setEntered)
			<-setRelease
			return nil, ctx.Err() // known not submitted; no ErrCtrlTimeout
		}
		return inner(op, cmd)
	}
	c, slots := newTestControllerSlots(t, ring)
	f := reviewerAbandon(t, c, addEntered)
	ctx, cancel := context.WithCancel(context.Background())
	setResult := make(chan error, 1)
	go func() { setResult <- c.SetParams(ctx, 0, &uapi.UblkParams{Types: uapi.UBLK_PARAM_TYPE_BASIC}) }()
	reviewerAwait(t, setEntered)
	cancel()
	close(setRelease)
	var setErr error
	select {
	case setErr = <-setResult:
	case <-time.After(2 * time.Second):
		t.Fatal("SET did not return")
	}
	if !errors.Is(setErr, context.Canceled) {
		t.Fatalf("SET error=%v", setErr)
	}
	var sf *InFlightError
	if errors.As(setErr, &sf) {
		reviewerAwait(t, sf.Done())
	}
	_ = c.Close()
	close(addRelease)
	reviewerAwait(t, f.Done())
	waitCtx, stop := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer stop()
	result, err := f.Cleanup().Wait(waitCtx)
	n, d, s := reviewerLedger(k)
	c.mu.Lock()
	unresolved := c.sets[0]
	c.mu.Unlock()
	created, unmaps := slots.counts()
	t.Logf("state=%v err=%v devices=%d DEL=%d SET=%d retained_SET=%d resources=%d/%d", result.State, err, n, d, s, unresolved, created, unmaps)
	if err != nil || result.State != CleanupDeleted || n != 0 || d != 1 || s != 0 || created != unmaps {
		t.Fatal("known-unsubmitted SET stranded late ADD cleanup")
	}
}

// A second pre-submission failure must be retryable, not permanently pending.
func TestReviewerUnsubmittedDeleteCanRetry(t *testing.T) {
	k := newFakeKernel()
	entered, release := make(chan struct{}), make(chan struct{})
	ring := k.ring()
	inner := ring.submit
	failed := false
	ring.submit = func(op uint32, cmd *uapi.UblksrvCtrlCmd) (uring.Result, error) {
		if op == uapi.UBLK_U_CMD_ADD_DEV {
			close(entered)
			<-release
		}
		if op == uapi.UBLK_U_CMD_DEL_DEV && !failed {
			failed = true
			return nil, uring.ErrRingFull // documented pre-submission failure
		}
		return inner(op, cmd)
	}
	c, _ := newTestControllerSlots(t, ring)
	f := reviewerAbandon(t, c, entered)
	_ = c.Close()
	close(release)
	reviewerAwait(t, f.Done())
	waitCtx, stop := context.WithTimeout(context.Background(), 150*time.Millisecond)
	result, err := f.Cleanup().Wait(waitCtx)
	stop()
	t.Logf("first state=%v cause=%v wait=%v", result.State, result.Err, err)
	if err != nil || result.State != CleanupFailed || !errors.Is(result.Err, uring.ErrRingFull) {
		t.Fatal("known-unsubmitted DEL was classified as an unreconcilable pending mutation")
	}
	retryCtx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	result, err = f.Cleanup().Retry(retryCtx)
	if err != nil || result.State != CleanupDeleted {
		t.Fatalf("retry=%+v err=%v", result, err)
	}
	if n, d, _ := reviewerLedger(k); n != 0 || d != 1 {
		t.Fatalf("devices=%d DEL=%d", n, d)
	}
}

// Ring implementations return a reaped DEL CQE with a joined context cause.
func TestReviewerDeleteTimeoutFailureCanRetry(t *testing.T) {
	k := newFakeKernel()
	entered, release := make(chan struct{}), make(chan struct{})
	ring := k.ring()
	inner := ring.submit
	failed := false
	ring.submitCtx = func(ctx context.Context, op uint32, cmd *uapi.UblksrvCtrlCmd) (uring.Result, error) {
		if op == uapi.UBLK_U_CMD_ADD_DEV {
			close(entered)
			<-release
		}
		if op == uapi.UBLK_U_CMD_DEL_DEV && !failed {
			failed = true
			<-ctx.Done()
			return controlTestResult(neg(syscall.EBUSY)), errors.Join(uring.ErrCtrlCanceled, ctx.Err())
		}
		return inner(op, cmd)
	}
	c, slots := newTestControllerSlots(t, ring)
	c.cleanupTimeout = 20 * time.Millisecond
	f := reviewerAbandon(t, c, entered)
	_ = c.Close()
	close(release)
	waitCtx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	r, err := f.Cleanup().Wait(waitCtx)
	if err != nil || r.State != CleanupFailed || !errors.Is(r.Err, syscall.EBUSY) || !errors.Is(r.Err, context.DeadlineExceeded) {
		t.Fatalf("reaped failure=%+v err=%v", r, err)
	}
	if _, unmaps := slots.counts(); unmaps != 0 {
		t.Fatal("closed before retry")
	}
	r, err = f.Cleanup().Retry(waitCtx)
	if err != nil || r.State != CleanupDeleted {
		t.Fatalf("retry=%+v err=%v", r, err)
	}
	t.Logf("retry state=%v", r.State)
}

func TestReviewerLastAddOwnerReleasesResources(t *testing.T) {
	k := newFakeKernel()
	firstEntered, firstRelease := make(chan struct{}), make(chan struct{})
	secondEntered, secondRelease := make(chan struct{}), make(chan struct{})
	ring := k.ring()
	inner := ring.submit
	addCount := 0 // ADD submissions are ordered by the entered barriers below.
	ring.submit = func(op uint32, cmd *uapi.UblksrvCtrlCmd) (uring.Result, error) {
		if op == uapi.UBLK_U_CMD_ADD_DEV {
			// Both calls may overlap: serialize only the sequence assignment.
			k.mu.Lock()
			addCount++
			ordinal := addCount
			k.mu.Unlock()
			if ordinal == 1 {
				close(firstEntered)
				<-firstRelease
			} else {
				close(secondEntered)
				<-secondRelease
				return controlTestResult(neg(syscall.EBUSY)), nil
			}
		}
		return inner(op, cmd)
	}
	c, slots := newTestControllerSlots(t, ring)
	first := reviewerAbandon(t, c, firstEntered)
	second := reviewerAbandon(t, c, secondEntered)
	_ = c.Close()
	if len(c.PendingAddCleanups()) != 2 {
		t.Fatal("lost pending ADD owner")
	}
	close(firstRelease)
	waitCtx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	r, err := first.Cleanup().Wait(waitCtx)
	if err != nil || r.State != CleanupDeleted {
		t.Fatalf("first cleanup=%+v err=%v", r, err)
	}
	if _, unmaps := slots.counts(); unmaps != 0 {
		t.Fatal("resources freed before last ADD owner completed")
	}
	if len(c.PendingAddCleanups()) != 1 {
		t.Fatal("last owner not retained")
	}
	close(secondRelease)
	r, err = second.Cleanup().Wait(waitCtx)
	if err != nil || r.State != CleanupNoDevice || !errors.Is(r.Err, syscall.EBUSY) {
		t.Fatalf("second cleanup=%+v err=%v", r, err)
	}
	created, unmaps := slots.counts()
	if n, d, _ := reviewerLedger(k); n != 0 || d != 1 || created != unmaps || len(c.PendingAddCleanups()) != 0 {
		t.Fatalf("devices=%d DEL=%d resources=%d/%d owners=%d", n, d, created, unmaps, len(c.PendingAddCleanups()))
	}
}

func TestReviewerMissingFeaturesRollbackReceipt(t *testing.T) {
	k := newFakeKernel()
	k.noGetFeatures = true
	k.features &^= uapi.UBLK_F_USER_COPY
	ring := k.ring()
	inner := ring.submit
	attempts := 0
	ring.submit = func(op uint32, cmd *uapi.UblksrvCtrlCmd) (uring.Result, error) {
		if op == uapi.UBLK_U_CMD_DEL_DEV {
			attempts++
			if attempts == 1 {
				k.mu.Lock()
				k.ops = append(k.ops, op)
				k.mu.Unlock()
				return controlTestResult(neg(syscall.EBUSY)), nil
			}
		}
		return inner(op, cmd)
	}
	c, slots := newTestControllerSlots(t, ring)
	_, err := c.AddDev(context.Background(), AddDevOptions{DevID: AnyDevID, NrHwQueues: 1, QueueDepth: 8, MaxIOBufBytes: 1 << 20, Flags: uapi.UBLK_F_USER_COPY})
	var receipt *AddCleanupError
	var missing *MissingFeaturesError
	if !errors.As(err, &receipt) || !errors.As(err, &missing) || !errors.Is(err, syscall.EBUSY) || !errors.Is(err, syscall.EOPNOTSUPP) {
		t.Fatalf("rollback lost receipt or causes: %v", err)
	}
	if r := receipt.Cleanup.Result(); r.State != CleanupFailed || !errors.Is(r.Err, syscall.EBUSY) {
		t.Fatalf("receipt=%+v", r)
	}
	_ = c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	r, err := receipt.Cleanup.Retry(ctx)
	if err != nil || r.State != CleanupDeleted {
		t.Fatalf("retry=%+v err=%v", r, err)
	}
	created, unmaps := slots.counts()
	if n, d, _ := reviewerLedger(k); n != 0 || d != 2 || created != unmaps {
		t.Fatalf("devices=%d DEL=%d resources=%d/%d", n, d, created, unmaps)
	}
}
