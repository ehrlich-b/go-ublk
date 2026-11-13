package consumer

import (
	"context"
	"errors"
	"strings"
	"testing"

	ublk "ublk.ehrlich.dev/go-ublk"
)

// These prevalidation paths never open a device.
func TestPreflight(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	valid := ublk.DefaultParams(ublk.NewMockBackend(1 << 20))
	dev, err := ublk.CreateContext(ctx, valid, nil)
	if dev != nil || !errors.Is(CreationFailure(context.Background(), err), context.Canceled) {
		t.Fatalf("cancelled: device=%v error=%v", dev, err)
	}
	dev, err = ublk.CreateContext(ctx, ublk.DefaultParams(nil), nil)
	if dev != nil || err == nil || errors.Is(err, context.Canceled) {
		t.Fatalf("invalid before cancellation: device=%v error=%v", dev, err)
	}
	dev, err = ublk.CreateAndServe(context.Background(), valid, &ublk.Options{Context: ctx})
	if dev != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("option precedence: device=%v error=%v", dev, err)
	}
}

func TestCancelledBeforeDispatch(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	dev, err := ublk.CreateContext(ctx, ublk.DefaultParams(ublk.NewMockBackend(1<<20)), nil)
	var creation *ublk.CreationError
	if dev != nil || !errors.Is(err, context.Canceled) || errors.As(err, &creation) {
		t.Fatalf("before dispatch: device=%v error=%v receipt=%v", dev, err, creation)
	}
	if got := CreationFailure(context.Background(), err); got == nil || !errors.Is(got, context.Canceled) {
		t.Fatalf("cancellation silently lost: %v", got)
	}
	t.Log("expected/observed: cancellation preserved, no device or cleanup owner before dispatch")
}

// receiptFake models only the consumer contract, not a controller. Failed and
// pending results retain the owner; only confirmed deletion releases it.
type receiptFake struct {
	t              *testing.T
	owners         int
	waits, retries int
	waitResult     ublk.CreationCleanupResult
	retryResult    ublk.CreationCleanupResult
	waitErr        error
}

func (f *receiptFake) checkContext(ctx context.Context) {
	f.t.Helper()
	if ctx == nil || ctx.Err() != nil || f.owners != 1 {
		f.t.Fatalf("cleanup needs a live independent context and one owner: ctx=%v owners=%d", ctx, f.owners)
	}
}

func (f *receiptFake) complete(result ublk.CreationCleanupResult) {
	if result.State == ublk.CreationCleanupDeleted {
		f.owners--
	}
}

func (f *receiptFake) Wait(ctx context.Context) (ublk.CreationCleanupResult, error) {
	f.checkContext(ctx)
	f.waits++
	f.complete(f.waitResult)
	return f.waitResult, f.waitErr
}

func (f *receiptFake) Retry(ctx context.Context) (ublk.CreationCleanupResult, error) {
	f.checkContext(ctx)
	if f.waits != 1 || f.waitErr != nil || f.waitResult.State != ublk.CreationCleanupFailed {
		f.t.Fatal("retry before a completed failed deletion")
	}
	f.retries++
	f.complete(f.retryResult)
	return f.retryResult, nil
}

func TestCancelledAfterOwnership(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	f := &receiptFake{t: t, owners: 1, waitResult: ublk.CreationCleanupResult{State: ublk.CreationCleanupDeleted}}
	cancel() // Cancellation arrives after the fake has acquired its owner.
	got := reportCreationFailure(context.Background(), ctx.Err(), f)
	if !errors.Is(got, context.Canceled) || !strings.Contains(got.Error(), "cleanup complete; device deleted") || f.waits != 1 || f.retries != 0 || f.owners != 0 {
		t.Fatalf("after ownership: error=%v waits=%d retries=%d owners=%d", got, f.waits, f.retries, f.owners)
	}
	t.Logf("expected/observed: cancellation preserved, waits=1 retries=0 owners=0; error=%v", got)
}

func TestCleanupFailureRetry(t *testing.T) {
	failed := errors.New("fake deletion failed")
	f := &receiptFake{t: t, owners: 1,
		waitResult:  ublk.CreationCleanupResult{State: ublk.CreationCleanupFailed, Err: failed},
		retryResult: ublk.CreationCleanupResult{State: ublk.CreationCleanupDeleted}}
	got := reportCreationFailure(context.Background(), context.Canceled, f)
	if !errors.Is(got, context.Canceled) || !errors.Is(got, failed) || !strings.Contains(got.Error(), "cleanup complete; device deleted") || f.waits != 1 || f.retries != 1 || f.owners != 0 {
		t.Fatalf("retry: error=%v waits=%d retries=%d owners=%d", got, f.waits, f.retries, f.owners)
	}
	t.Logf("expected/observed: original and deletion errors preserved, waits=1 retries=1 owners=0; error=%v", got)
}

func TestCleanupRetryStillFailed(t *testing.T) {
	first, second := errors.New("first deletion failed"), errors.New("retry deletion failed")
	f := &receiptFake{t: t, owners: 1,
		waitResult:  ublk.CreationCleanupResult{State: ublk.CreationCleanupFailed, Err: first},
		retryResult: ublk.CreationCleanupResult{State: ublk.CreationCleanupFailed, Err: second}}
	got := reportCreationFailure(context.Background(), context.Canceled, f)
	if !errors.Is(got, context.Canceled) || !errors.Is(got, first) || !errors.Is(got, second) || !strings.Contains(got.Error(), "retain receipt for a later retry") || f.waits != 1 || f.retries != 1 || f.owners != 1 {
		t.Fatalf("retained owner: error=%v waits=%d retries=%d owners=%d", got, f.waits, f.retries, f.owners)
	}
	// Retaining the receipt allows a later caller retry to release the owner.
	f.retryResult = ublk.CreationCleanupResult{State: ublk.CreationCleanupDeleted}
	result, err := f.Retry(context.Background())
	if err != nil || result.State != ublk.CreationCleanupDeleted || f.owners != 0 {
		t.Fatalf("later retry leaked owner: result=%+v error=%v owners=%d", result, err, f.owners)
	}
	t.Logf("expected/observed: both failures reported, owner retained then released by later retry; error=%v", got)
}

func TestCleanupWaitPending(t *testing.T) {
	f := &receiptFake{t: t, owners: 1,
		waitResult: ublk.CreationCleanupResult{State: ublk.CreationCleanupPending}, waitErr: context.DeadlineExceeded}
	got := reportCreationFailure(context.Background(), context.Canceled, f)
	if !errors.Is(got, context.Canceled) || !errors.Is(got, context.DeadlineExceeded) || !strings.Contains(got.Error(), "cleanup pending; device state remains uncertain") || f.waits != 1 || f.retries != 0 || f.owners != 1 {
		t.Fatalf("pending owner: error=%v waits=%d retries=%d owners=%d", got, f.waits, f.retries, f.owners)
	}
	// A wait timeout does not cancel the owned cleanup operation.
	f.waitErr = nil
	f.waitResult = ublk.CreationCleanupResult{State: ublk.CreationCleanupDeleted}
	result, err := f.Wait(context.Background())
	if err != nil || result.State != ublk.CreationCleanupDeleted || f.owners != 0 {
		t.Fatalf("later completion leaked owner: result=%+v error=%v owners=%d", result, err, f.owners)
	}
	t.Logf("expected/observed: pending reported without retry, owner retained until completion; error=%v", got)
}
