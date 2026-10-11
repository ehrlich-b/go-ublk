package ctrl

import (
	"context"
	"errors"
	"syscall"
	"testing"
	"time"

	"github.com/ehrlich-b/go-ublk/internal/completion"
	"github.com/ehrlich-b/go-ublk/internal/uapi"
	"github.com/ehrlich-b/go-ublk/internal/uring"
)

func TestPendingControlReportsFinalCQEAndRetainedStorage(t *testing.T) {
	for _, command := range []struct {
		name string
		call func(*Controller, context.Context, uint32) error
	}{
		{"STOP_DEV", (*Controller).StopDev},
		{"START_DEV", func(c *Controller, ctx context.Context, id uint32) error { return c.StartDev(ctx, id, 1) }},
		{"DEL_DEV", (*Controller).DelDev},
	} {
		t.Run(command.name, func(t *testing.T) {
			for _, tc := range []struct {
				name      string
				res       uring.Result
				transport error
				reaped    bool
			}{
				{"late success", controlTestResult(0), nil, true},
				{"reaped cancellation", controlTestResult(-int32(syscall.EINTR)), errors.Join(uring.ErrCtrlCanceled, context.DeadlineExceeded), true},
				{"unreaped wait failure", nil, uring.ErrCtrlTimeout, false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					release := make(chan struct{})
					ring := &controlTestRing{submit: func(op uint32, _ *uapi.UblksrvCtrlCmd) (uring.Result, error) {
						if op == uapi.UBLK_U_CMD_GET_DEV_INFO {
							return controlTestResult(0), nil
						}
						<-release
						return tc.res, tc.transport
					}}
					c, slots := newTestControllerSlots(t, ring)
					ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
					defer cancel()
					err := command.call(c, ctx, 7)
					var pending *InFlightError
					if !errors.As(err, &pending) {
						close(release)
						t.Fatalf("command timeout did not retain its receipt: %v", err)
					}
					if pending.Operation() != command.name || pending.DeviceID() != 7 {
						t.Fatalf("wrong pending identity: %s/%d", pending.Operation(), pending.DeviceID())
					}
					if pending.Reaped() {
						t.Fatal("uncompleted command reported a reaped result")
					}
					if err := c.Close(); err != nil {
						t.Fatal(err)
					}
					if created, unmapped := slots.counts(); created != 1 || unmapped != 0 || ring.closeCount() != 0 {
						t.Fatalf("storage freed while command still pending: slots=%d unmaps=%d ring closes=%d", created, unmapped, ring.closeCount())
					}
					close(release)
					select {
					case <-pending.Done():
					case <-time.After(time.Second):
						t.Fatal("late outcome was not published")
					}
					if pending.Reaped() != tc.reaped {
						t.Fatalf("Reaped=%v; want %v", pending.Reaped(), tc.reaped)
					}
					wantUnmaps := 0
					if tc.reaped {
						wantUnmaps = 1
					}
					if _, unmapped := slots.counts(); unmapped != wantUnmaps || ring.closeCount() != 1 {
						t.Fatalf("final storage ownership: unmaps=%d ring closes=%d; want unmaps=%d", unmapped, ring.closeCount(), wantUnmaps)
					}
					if tc.name == "reaped cancellation" && !errors.Is(pending.Result(), syscall.EINTR) {
						t.Fatalf("lost final cancellation outcome: %v", pending.Result())
					}
				})
			}
		})
	}
}

func TestPendingControlImmediateUnreapedReturnRetainsIdentity(t *testing.T) {
	for _, withContext := range []bool{false, true} {
		for _, op := range []uint32{uapi.UBLK_U_CMD_START_DEV, uapi.UBLK_U_CMD_DEL_DEV} {
			ring := &controlTestRing{submit: func(command uint32, _ *uapi.UblksrvCtrlCmd) (uring.Result, error) {
				if command == uapi.UBLK_U_CMD_GET_DEV_INFO {
					return controlTestResult(0), nil
				}
				return nil, uring.ErrCtrlTimeout
			}}
			c, slots := newTestControllerSlots(t, ring)
			ctx := context.Background()
			cancel := func() {}
			if withContext {
				ctx, cancel = context.WithCancel(ctx)
			}
			var err error
			name := "START_DEV"
			if op == uapi.UBLK_U_CMD_START_DEV {
				err = c.StartDev(ctx, 7, 1)
			} else {
				name = "DEL_DEV"
				err = c.DelDev(ctx, 7)
			}
			cancel()
			pending := completion.PendingControl(err, name, 7)
			if pending == nil || pending.Reaped() || !errors.Is(err, uring.ErrCtrlTimeout) {
				t.Fatalf("%s discarded unknown transport outcome: %v", name, err)
			}
			if resolved, _ := completion.ReconcileControl(pending); resolved {
				t.Fatal("unreaped outcome treated as final")
			}
			_ = c.Close()
			if created, unmapped := slots.counts(); created != 1 || unmapped != 0 || ring.closeCount() != 1 {
				t.Fatalf("unknown transport storage released: %d/%d/%d", created, unmapped, ring.closeCount())
			}
		}
	}
}

func TestPendingControlProbeFailureDidNotSubmitMutation(t *testing.T) {
	for _, call := range []struct {
		name string
		fn   func(*Controller) error
	}{
		{"START_DEV", func(c *Controller) error { return c.StartDev(context.Background(), 7, 1) }},
		{"DEL_DEV", func(c *Controller) error { return c.DelDev(context.Background(), 7) }},
	} {
		ring := &controlTestRing{submit: func(op uint32, _ *uapi.UblksrvCtrlCmd) (uring.Result, error) {
			if op != uapi.UBLK_U_CMD_GET_DEV_INFO {
				t.Errorf("submitted mutation %d after failed probe", op)
			}
			return controlTestResult(-int32(syscall.EACCES)), nil
		}}
		c, slots := newTestControllerSlots(t, ring)
		err := call.fn(c)
		if !errors.Is(err, syscall.EACCES) || completion.ControlSubmitted(err, call.name, 7) || completion.PendingControl(err, call.name, 7) != nil {
			t.Fatalf("probe failure claimed mutation: %v", err)
		}
		_ = c.Close()
		if created, unmapped := slots.counts(); created != 1 || unmapped != 1 {
			t.Fatalf("probe resources leaked: %d/%d", created, unmapped)
		}
	}
}
