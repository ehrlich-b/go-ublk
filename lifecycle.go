package ublk

import (
	"context"
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"

	"github.com/ehrlich-b/go-ublk/internal/completion"
)

// ErrStopped is returned by Start for a device that has been stopped: the
// kernel cannot reliably restart a stopped ublk device (some kernels oops), so
// a stopped device must be closed and a new one created.
var ErrStopped = errors.New("ublk: device was stopped; close it and create a new one")

// ErrDeleteOutcomeUnknown means DELETE completed with an error after submission.
// It may already have removed the device. Close will not send another DELETE
// against a possibly reused ID; inspect kernel device ownership before reusing
// that number. The original control error remains wrapped.
var ErrDeleteOutcomeUnknown = errors.New("ublk: DELETE failed after submission; device identity requires inspection")

// Start begins serving I/O requests for a device created with Create().
// Cancelling ctx later stops the device gracefully, like Stop.
// Returns an error if the device is already started, stopped or closed.
// A timeout may leave START or END_USER_RECOVERY in flight. Keep the Device and retry Start, Stop or
// Close to reconcile it; those calls never resubmit the pending START. A retry
// of Start returns nil when it adopts a late success. The original ctx still
// governs serving, including if it was cancelled during the startup wait.
func (d *Device) Start(ctx context.Context) error {
	if d == nil {
		return ErrInvalidParameters
	}
	if ctx == nil {
		ctx = context.Background()
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.pendingStart != nil {
		return d.reconcileStartLocked()
	}
	if err := d.stopMutationGuardLocked(); err != nil {
		return err
	}
	if d.startFailure != nil {
		return fmt.Errorf("previous START_DEV failed; close the device: %w", d.startFailure)
	}
	switch d.state {
	case DeviceStateCreated:
	case DeviceStateRunning:
		return fmt.Errorf("device is already started")
	case DeviceStateStopped:
		return ErrStopped
	default:
		return fmt.Errorf("device is %s", d.state)
	}
	if d.runners != nil {
		return fmt.Errorf("a previous Start failed; close the device and create a new one")
	}

	if err := ctx.Err(); err != nil {
		return err
	}
	controller, err := createLifecycleController()
	if err != nil {
		return fmt.Errorf("failed to create controller for start: %w", err)
	}
	defer controller.Close()

	if err := d.startQueues(); err != nil {
		return err
	}
	sctx, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()
	if err := controller.StartDev(sctx, d.ID, os.Getpid()); err != nil {
		if pending := completion.PendingControl(err, "START_DEV", d.ID); pending != nil {
			d.pendingStart, d.startContext = pending, ctx
			return fmt.Errorf("START_DEV outcome pending; retry Start, Stop or Close: %w", err)
		}
		return errors.Join(fmt.Errorf("failed to START_DEV: %w", err), d.abandonQueues())
	}
	d.completeStartLocked(ctx)
	return nil
}

func (d *Device) completeStartLocked(ctx context.Context) {
	d.state = DeviceStateRunning
	d.watch(ctx)
	if d.options != nil && d.options.Logger != nil {
		d.options.Logger.Printf("Device %s started with %d queues", d.Path, d.queues)
	}
}

// reconcileStartLocked never waits and never resubmits START. Its original
// serving context is kept even if reconciliation is requested with a new one.
func (d *Device) reconcileStartLocked() error {
	operation := d.pendingStart.Operation()
	resolved, err := completion.ReconcileControl(d.pendingStart)
	if !resolved {
		return fmt.Errorf("%s outcome pending; retry Start, Stop or Close: %w", operation, err)
	}
	ctx := d.startContext
	d.pendingStart, d.startContext = nil, nil
	if err != nil {
		d.startFailure = err
		return errors.Join(fmt.Errorf("previous %s failed; close the device: %w", operation, err), d.abandonQueues())
	}
	d.completeStartLocked(ctx)
	return nil
}

// Stop stops the device: the kernel drains in-flight I/O through the still
// running queues, removes the block device, and the queues exit. The device
// stays registered until Close. A stopped device cannot be started again.
// If the kernel refuses to stop, the error is returned and the device keeps
// serving. A timeout may leave STOP in flight: resources are retained and
// Stop or Close must reconcile its final result before another mutation.
func (d *Device) Stop() error {
	if d == nil {
		return ErrInvalidParameters
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.stopLocked()
}

func (d *Device) stopLocked() error {
	if err := d.deleteMutationGuardLocked(); err != nil {
		return err
	}
	if d.pendingStart != nil {
		if err := d.reconcileStartLocked(); err != nil {
			return err
		}
	}
	if d.startFailure != nil && d.state == DeviceStateCreated {
		return fmt.Errorf("previous START_DEV failed; close the device: %w", d.startFailure)
	}
	switch d.state {
	case DeviceStateRunning:
	case DeviceStateStopped:
		return nil
	case DeviceStateClosed:
		return fmt.Errorf("device is closed")
	default:
		return fmt.Errorf("device is not started")
	}
	if d.pendingStop != nil {
		resolved, err := completion.ReconcileControl(d.pendingStop)
		if !resolved {
			return fmt.Errorf("stop outcome pending: %w", err)
		}
		d.pendingStop = nil
		if err != nil {
			d.leaving.Store(false)
			if d.params.SafeStop && errors.Is(err, syscall.EBUSY) {
				return errors.Join(ErrDeviceBusy, err)
			}
			return fmt.Errorf("previous stop failed: %w", err)
		}
		return d.completeStopLocked()
	}
	controller, err := createLifecycleController()
	if err != nil {
		return fmt.Errorf("failed to create controller for stop: %w", err)
	}
	defer controller.Close()

	// STOP_DEV before anything else: the kernel's stop path (del_gendisk)
	// waits for in-flight requests, which only the running queues can
	// complete (Critical Bug #8). If it fails, nothing has been torn down and
	// the device is still serving (Critical Bug #18).
	ctx, cancel := context.WithTimeout(context.Background(), d.stopTimeout())
	defer cancel()
	d.leaving.Store(true)
	if d.params.SafeStop {
		err = controller.TryStopDev(ctx, d.ID)
	} else {
		err = controller.StopDev(ctx, d.ID)
	}
	if err != nil {
		// A transport EBUSY without a reaped CQE is still uncertain.
		op := "STOP_DEV"
		if d.params.SafeStop {
			op = "TRY_STOP_DEV"
		}
		if pending := completion.PendingControl(err, op, d.ID); pending != nil {
			d.pendingStop = pending
		} else {
			d.leaving.Store(false)
			if d.params.SafeStop && errors.Is(err, syscall.EBUSY) {
				return fmt.Errorf("%w: %s is open", ErrDeviceBusy, d.Path)
			}
		}
		return fmt.Errorf("failed to stop device: %w", err)
	}
	return d.completeStopLocked()
}

func (d *Device) completeStopLocked() error {
	close(d.unwatch)
	if d.metrics != nil {
		d.metrics.Stop()
	}
	// STOP_DEV aborted every outstanding fetch, so the engines exit on their
	// own once they have committed what their handlers hold.
	relErr := d.releaseQueues(30 * time.Second)
	d.state = DeviceStateStopped
	d.finish(nil)
	if relErr != nil {
		return fmt.Errorf("device stopped, but %w", relErr)
	}
	if d.options != nil && d.options.Logger != nil {
		d.options.Logger.Printf("Device %s stopped", d.Path)
	}
	return nil
}

// Lifecycle mutations must wait until Start/Stop/Close reconcile the pending
// operation, including after a late success but before resources are released.
func (d *Device) stopMutationGuardLocked() error {
	if err := d.deleteMutationGuardLocked(); err != nil {
		return err
	}
	if d.pendingStart != nil {
		return fmt.Errorf("%s outcome pending; retry Start, Stop or Close: %w", d.pendingStart.Operation(), d.pendingStart)
	}
	if d.pendingStop != nil {
		return fmt.Errorf("STOP outcome pending; retry Stop or Close: %w", d.pendingStop)
	}
	return nil
}

// Only Close can reconcile DELETE. A final error is terminal for this handle:
// a cancelled DEL may have removed its target before the wait was interrupted.
func (d *Device) deleteMutationGuardLocked() error {
	if d.pendingDelete != nil {
		return fmt.Errorf("DEL_DEV outcome pending; retry Close before reusing the device ID: %w", d.pendingDelete)
	}
	if d.deleteFailure != nil {
		return errors.Join(ErrDeleteOutcomeUnknown, d.deleteFailure)
	}
	return nil
}

// Close performs full cleanup: stops the device if it is running, then deletes
// it. A pending DELETE is reconciled by retrying Close, without resubmission.
// A final DELETE error after submission returns ErrDeleteOutcomeUnknown and
// quarantines this handle, since the device ID could already be reused.
// After successful Close the device cannot be reused. Close on a detached device only
// releases this process's handle; the kernel device stays for Recover.
func (d *Device) Close() error {
	if d == nil {
		return ErrInvalidParameters
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.pendingDelete != nil {
		resolved, err := completion.ReconcileControl(d.pendingDelete)
		if !resolved {
			return d.deleteMutationGuardLocked()
		}
		d.pendingDelete = nil
		if err != nil {
			if completion.ControlSubmitted(err, "DEL_DEV", d.ID) {
				d.deleteFailure = err
				return d.deleteMutationGuardLocked()
			}
			return fmt.Errorf("failed to delete device: %w", err)
		}
		d.completeCloseLocked()
		return nil
	}
	if d.deleteFailure != nil {
		return d.deleteMutationGuardLocked()
	}
	var startErr error
	if d.pendingStart != nil {
		startErr = d.reconcileStartLocked()
		if d.pendingStart != nil {
			return startErr
		}
		// A final START failure permits cleanup; a late success must pass
		// through STOP while the queues can still drain kernel requests.
	}
	switch d.state {
	case DeviceStateClosed:
		return nil
	case DeviceStateDetached:
		d.state = DeviceStateClosed
		return nil
	case DeviceStateRunning:
		if err := d.stopLocked(); err != nil {
			return err
		}
	}
	if d.runners != nil || d.charFd >= 0 {
		// A Start that failed half way, or queues that did not exit.
		if err := d.abandonQueues(); err != nil {
			return errors.Join(startErr, fmt.Errorf("failed to delete device: %w; /dev/ublkc%d is still held", err, d.ID))
		}
	}

	controller, err := createLifecycleController()
	if err != nil {
		return errors.Join(startErr, fmt.Errorf("failed to create controller for close: %w", err))
	}
	defer controller.Close()
	// DEL_DEV waits until the last /dev/ublkcN reference is gone, which the
	// queue teardown above guarantees.
	ctx, cancel := context.WithTimeout(context.Background(), d.stopTimeout())
	defer cancel()
	if err := controller.DelDev(ctx, d.ID); err != nil {
		if pending := completion.PendingControl(err, "DEL_DEV", d.ID); pending != nil {
			d.pendingDelete = pending
		} else if completion.ControlSubmitted(err, "DEL_DEV", d.ID) {
			d.deleteFailure = err
		}
		if guarded := d.deleteMutationGuardLocked(); guarded != nil {
			return errors.Join(startErr, guarded)
		}
		return errors.Join(startErr, fmt.Errorf("failed to delete device: %w", err))
	}
	d.completeCloseLocked()
	return startErr
}

func (d *Device) completeCloseLocked() {
	d.state = DeviceStateClosed
	d.finish(nil)
	if d.options != nil && d.options.Logger != nil {
		d.options.Logger.Printf("Device %s closed", d.Path)
	}
}

// This private seam drives the high-level lifecycle through a fake control
// peer without opening /dev/ublk-control. Normal calls use the same factory
// as creation, so existing controller-acquisition error tests still apply.
type lifecycleController interface {
	StartDev(context.Context, uint32, int) error
	StopDev(context.Context, uint32) error
	TryStopDev(context.Context, uint32) error
	DelDev(context.Context, uint32) error
	Close() error
}

var createLifecycleController = func() (lifecycleController, error) { return createController() }

// startCreatedDevice returns the ownership handle when startup cleanup cannot
// finish. Dropping it would strand a pending command with no way to reconcile.
func startCreatedDevice(ctx context.Context, d *Device) (*Device, error) {
	if err := d.Start(ctx); err != nil {
		return closeFailedConstructor(d, err)
	}
	return d, nil
}

// activationFailedLocked keeps constructor-acquired resources until the exact
// START or END_USER_RECOVERY command has a reaped outcome.
func (d *Device) activationFailedLocked(cause error) error {
	return d.activationFailedContextLocked(context.Background(), cause)
}

func (d *Device) activationFailedContextLocked(ctx context.Context, cause error) error {
	for _, op := range []string{"START_DEV", "END_USER_RECOVERY"} {
		if pending := completion.PendingControl(cause, op, d.ID); pending != nil {
			d.pendingStart, d.startContext = pending, ctx
			return cause
		}
	}
	return errors.Join(cause, d.abandonQueues())
}

func closeFailedConstructor(d *Device, cause error) (*Device, error) {
	cleanup := d.Close()
	if d.State() != DeviceStateClosed {
		return d, errors.Join(cause, fmt.Errorf("cleanup incomplete; retain device and backend and retry Close: %w", cleanup))
	}
	return nil, errors.Join(cause, cleanup)
}
