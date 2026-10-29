package ctrl

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ehrlich-b/go-ublk/internal/uapi"
	"github.com/ehrlich-b/go-ublk/internal/uring"
)

func reviewerAwait(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatal("event barrier timed out")
	}
}

func reviewerLedger(k *fakeKernel) (int, int, int) {
	k.mu.Lock()
	defer k.mu.Unlock()
	dels, sets := 0, 0
	for _, op := range k.ops {
		if op == uapi.UBLK_U_CMD_DEL_DEV {
			dels++
		}
		if op == uapi.UBLK_U_CMD_SET_PARAMS {
			sets++
		}
	}
	return len(k.devs), dels, sets
}

func reviewerAbandon(t *testing.T, c *Controller, entered <-chan struct{}) *InFlightError {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		_, err := c.AddDevice(ctx, &DeviceParams{DeviceID: -1, NumQueues: 1, QueueDepth: 8, MaxIOSize: 1 << 20})
		result <- err
	}()
	reviewerAwait(t, entered)
	cancel()
	var flight *InFlightError
	select {
	case err := <-result:
		if !errors.As(err, &flight) || !errors.Is(err, context.Canceled) {
			t.Fatalf("ADD error=%v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ADD did not return on cancellation")
	}
	return flight
}

// This test is deliberately compatible with BASE. It drives the production
// AddDevice -> AddDev -> exec -> finish -> orphan cleanup path.
func TestReviewerLateAddCloseLedger(t *testing.T) {
	k := newFakeKernel()
	entered, release := make(chan struct{}), make(chan struct{})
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
	flight := reviewerAbandon(t, c, entered)
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if _, unmaps := slots.counts(); unmaps != 0 {
		t.Fatal("unmapped outstanding ADD")
	}
	close(release)
	reviewerAwait(t, flight.Done())
	if err := flight.Result(); err != nil {
		t.Fatalf("ADD completion=%v", err)
	}
	deadline := time.Now().Add(250 * time.Millisecond)
	for time.Now().Before(deadline) {
		n, d, _ := reviewerLedger(k)
		created, unmaps := slots.counts()
		if n == 0 && d == 1 && created == unmaps {
			return
		}
		time.Sleep(time.Millisecond)
	}
	n, d, s := reviewerLedger(k)
	created, unmaps := slots.counts()
	t.Fatalf("late ADD after Close: devices=%d DEL=%d SET=%d resources=%d/%d; want devices=0 DEL=1 and all resources released", n, d, s, created, unmaps)
}
