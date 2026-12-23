package ublk

import (
	"context"
	"fmt"
	"syscall"
	"testing"
	"time"

	"ublk.ehrlich.dev/go-ublk/internal/ctrl"
)

type lateStopQueue struct {
	done chan struct{}
	err  error
}

func (q *lateStopQueue) Start() error            { return nil }
func (q *lateStopQueue) Done() <-chan struct{}   { return q.done }
func (q *lateStopQueue) Err() error              { return q.err }
func (q *lateStopQueue) Abandon()                {}
func (q *lateStopQueue) Wait(time.Duration) bool { return true }
func (q *lateStopQueue) Close() error            { return nil }

// lateStopReceipt stands in for ctrl.InFlightError.
type lateStopReceipt struct {
	done   chan struct{}
	result error
}

func (r *lateStopReceipt) Error() string         { return "STOP_DEV still running" }
func (r *lateStopReceipt) Unwrap() error         { return context.DeadlineExceeded }
func (r *lateStopReceipt) Done() <-chan struct{} { return r.done }
func (r *lateStopReceipt) Result() error         { return r.result }

type lateStopControl struct {
	startController
	err error
}

func (c lateStopControl) StopDev(ctx context.Context, _ uint32) error {
	<-ctx.Done()
	return fmt.Errorf("stop: %w", c.err)
}
func (lateStopControl) Close() error { return nil }

func timedOutStop(t *testing.T, stopErr error) (*Device, *lateStopQueue) {
	t.Helper()
	q := &lateStopQueue{done: make(chan struct{})}
	d := &Device{ID: 7, state: DeviceStateRunning, charFd: -1, done: make(chan struct{}),
		options: &Options{StopTimeout: time.Millisecond}, runners: []deviceQueue{q},
		startHooks: &startTestHooks{controller: func() (startController, error) {
			return lateStopControl{err: stopErr}, nil
		}}}
	d.watch(context.Background())
	if err := d.Stop(); err == nil {
		t.Fatal("Stop did not report the timeout")
	}
	return d, q
}

func waitLateStop(t *testing.T, d *Device) {
	t.Helper()
	select {
	case <-d.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("Done never closed")
	}
}

func stoppedOrderly(t *testing.T, d *Device) {
	t.Helper()
	waitLateStop(t, d)
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.Err() != nil || d.state != DeviceStateStopped || d.runners != nil {
		t.Fatalf("err=%v state=%s runners=%v", d.Err(), d.state, d.runners)
	}
}

// A requested STOP that outlives StopTimeout and is then finished by the
// kernel is an orderly stop, not a device failure.
func TestStopFinishedAfterTimeout(t *testing.T) {
	t.Run("queues exit", func(t *testing.T) {
		d, q := timedOutStop(t, context.DeadlineExceeded)
		close(q.done)
		stoppedOrderly(t, d)
	})
	t.Run("command result after the queues", func(t *testing.T) {
		r := &lateStopReceipt{done: make(chan struct{})}
		d, q := timedOutStop(t, r)
		close(q.done)
		time.Sleep(10 * time.Millisecond)
		close(r.done)
		stoppedOrderly(t, d)
	})
	t.Run("command result before the queues", func(t *testing.T) {
		r := &lateStopReceipt{done: make(chan struct{})}
		d, q := timedOutStop(t, r)
		close(r.done)
		close(q.done)
		stoppedOrderly(t, d)
	})
}

// A STOP that turns out not to have happened leaves a later queue exit, or one
// already seen, reported as the failure it is.
func TestStopFailedAfterTimeout(t *testing.T) {
	failed := &ctrl.Error{Op: "STOP_DEV", DevID: 7, Err: syscall.EINTR}
	for _, queueFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("queue first %v", queueFirst), func(t *testing.T) {
			r := &lateStopReceipt{done: make(chan struct{}), result: failed}
			d, q := timedOutStop(t, r)
			if queueFirst {
				close(q.done)
				time.Sleep(10 * time.Millisecond)
				close(r.done)
			} else {
				close(r.done)
				time.Sleep(10 * time.Millisecond)
				close(q.done)
			}
			waitLateStop(t, d)
			if d.Err() == nil {
				t.Fatal("unrequested queue exit reported as an orderly stop")
			}
		})
	}
	t.Run("queue error while pending", func(t *testing.T) {
		d, q := timedOutStop(t, context.DeadlineExceeded)
		q.err = syscall.ENODEV
		close(q.done)
		waitLateStop(t, d)
		if d.Err() == nil {
			t.Fatal("queue error was lost")
		}
	})
}
