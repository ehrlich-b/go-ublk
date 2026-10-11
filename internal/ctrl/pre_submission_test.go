package ctrl

import (
	"context"
	"errors"
	"fmt"
	"syscall"
	"testing"
	"time"

	"github.com/ehrlich-b/go-ublk/internal/completion"
	"github.com/ehrlich-b/go-ublk/internal/uapi"
	"github.com/ehrlich-b/go-ublk/internal/uring"
)

func TestPendingControlPreSubmissionRejection(t *testing.T) {
	for _, command := range []struct {
		name string
		call func(*Controller, context.Context, uint32) error
	}{
		{"START_DEV", func(c *Controller, ctx context.Context, id uint32) error { return c.StartDev(ctx, id, 1) }},
		{"STOP_DEV", (*Controller).StopDev},
		{"DEL_DEV", (*Controller).DelDev},
	} {
		for _, path := range []string{"synchronous", "immediate context", "abandoned context"} {
			t.Run(fmt.Sprintf("%s/%s", command.name, path), func(t *testing.T) {
				entered, release := make(chan struct{}), make(chan struct{})
				transport := errors.Join(uring.ErrCtrlNotSubmitted, context.Canceled)
				ring := &controlTestRing{submit: func(op uint32, _ *uapi.UblksrvCtrlCmd) (uring.Result, error) {
					if op == uapi.UBLK_U_CMD_GET_DEV_INFO {
						return controlTestResult(0), nil
					}
					if path == "abandoned context" {
						close(entered)
						<-release
					}
					return nil, transport
				}}
				controller, slots := newTestControllerSlots(t, ring)
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				var err error
				if path == "synchronous" {
					err = command.call(controller, context.Background(), 7)
				} else if path == "immediate context" {
					err = command.call(controller, ctx, 7)
				} else {
					returned := make(chan error, 1)
					go func() { returned <- command.call(controller, ctx, 7) }()
					select {
					case <-entered:
					case <-time.After(time.Second):
						t.Fatal("transport was not reached")
					}
					cancel()
					err = <-returned
					pending := completion.PendingControl(err, command.name, 7)
					if pending == nil || !completion.ControlSubmitted(err, command.name, 7) {
						close(release)
						t.Fatalf("unpublished transport verdict lost provisional ownership: %v", err)
					}
					if closeErr := controller.Close(); closeErr != nil {
						t.Fatal(closeErr)
					}
					close(release)
					select {
					case <-pending.Done():
					case <-time.After(time.Second):
						t.Fatal("pre-submission verdict was not published")
					}
					resolved, result := completion.ReconcileControl(pending)
					if !resolved || pending.Reaped() || !errors.Is(result, context.Canceled) ||
						completion.ControlSubmitted(result, command.name, 7) {
						t.Fatalf("unsubmitted receipt did not resolve without a CQE: resolved=%v result=%v", resolved, result)
					}
				}
				if !errors.Is(err, context.Canceled) || completion.ControlSubmitted(err, command.name, 7) ||
					completion.PendingControl(err, command.name, 7) != nil {
					t.Fatalf("rejected command retained pending submission: %v", err)
				}
				if closeErr := controller.Close(); closeErr != nil {
					t.Fatal(closeErr)
				}
				if created, unmapped := slots.counts(); created != 1 || unmapped != 1 || ring.closeCount() != 1 {
					t.Fatalf("unsubmitted command leaked control storage: slots/unmaps/closes=%d/%d/%d", created, unmapped, ring.closeCount())
				}
			})
		}
	}
}

func TestPendingControlUnclassifiedCancellationRemainsUncertain(t *testing.T) {
	ring := &controlTestRing{submit: func(op uint32, _ *uapi.UblksrvCtrlCmd) (uring.Result, error) {
		if op == uapi.UBLK_U_CMD_GET_DEV_INFO {
			return controlTestResult(0), nil
		}
		// Cancellation alone does not establish whether the kernel owns a command.
		return nil, context.Canceled
	}}
	controller, slots := newTestControllerSlots(t, ring)
	err := controller.StartDev(context.Background(), 7, 1)
	pending := completion.PendingControl(err, "START_DEV", 7)
	if pending == nil || !completion.ControlSubmitted(err, "START_DEV", 7) {
		t.Fatalf("unclassified cancellation guessed no submission: %v", err)
	}
	if resolved, _ := completion.ReconcileControl(pending); resolved {
		t.Fatal("unclassified cancellation permitted a conflicting mutation")
	}
	_ = controller.Close()
	if _, unmapped := slots.counts(); unmapped != 0 {
		t.Fatal("unclassified cancellation released possibly kernel-owned storage")
	}
	if !errors.Is(err, context.Canceled) || errors.Is(err, syscall.EINTR) {
		t.Fatalf("unclassified transport error invented a kernel verdict: %v", err)
	}
}
