package ublk

import (
	"context"
	"errors"
	"fmt"
	"syscall"
	"time"
)

// deviceQueue is the queue owner used by lifecycle cleanup and supervision.
// Production queues implement it; fixtures count resource ownership explicitly.
type deviceQueue interface {
	Start() error
	Abandon()
	Wait(time.Duration) bool
	Close() error
	Done() <-chan struct{}
	Err() error
	SetCapacity(int64)
}

// abandonQueues tears down the queues of a device that never went live, or
// whose server is leaving without stopping it. Engines exit after handing
// back what their handlers hold; their memory is freed only if they exited.
func (d *Device) abandonQueues() error {
	for _, q := range d.runners {
		q.Abandon()
	}
	return d.releaseQueues(10 * time.Second)
}

// releaseQueues waits for every queue to finish and frees what it safely can.
// It reports an error if a queue did not exit; that queue's memory is leaked
// rather than freed under a live engine or handler (Critical Bug #19).
func (d *Device) releaseQueues(timeout time.Duration) error {
	var errs []error
	retained := d.runners[:0]
	deadline := time.Now().Add(timeout)
	for i, q := range d.runners {
		if !q.Wait(time.Until(deadline)) {
			q.Abandon()
			if !q.Wait(5 * time.Second) {
				errs = append(errs, fmt.Errorf("queue %d did not exit", i))
				retained = append(retained, q)
				continue
			}
		}
		if err := q.Close(); err != nil {
			errs = append(errs, fmt.Errorf("queue %d: %w", i, err))
			retained = append(retained, q)
		}
	}
	d.runners = retained
	if len(errs) == 0 {
		d.runners = nil
		if d.charFd >= 0 {
			// Every engine has closed its ring, so this is the last reference:
			// the kernel now releases the device.
			_ = syscall.Close(d.charFd)
			d.charFd = -1
		}
	}
	return errors.Join(errs...)
}

// watch supervises a live device: a queue that dies makes the device fail
// (Err, Done), and cancelling ctx stops it gracefully.
func (d *Device) watch(ctx context.Context) {
	d.unwatch = make(chan struct{})
	unwatch := d.unwatch
	for i, q := range d.runners {
		go func(i int, q deviceQueue) {
			select {
			case <-q.Done():
			case <-unwatch:
				return
			}
			select {
			case <-unwatch: // an orderly Stop or Detach is under way
			default:
				if d.leaving.Load() && q.Err() == nil {
					return
				}
				err := q.Err()
				if err == nil {
					err = fmt.Errorf("queue %d stopped unexpectedly", i)
				}
				d.finish(fmt.Errorf("ublk device %d failed: %w", d.ID, err))
			}
		}(i, q)
	}
	if ctx.Done() != nil {
		go func() {
			select {
			case <-ctx.Done():
				_ = d.Stop()
			case <-unwatch:
			}
		}()
	}
}

// finish records why serving ended and closes Done, once.
func (d *Device) finish(err error) {
	d.doneOnce.Do(func() {
		d.err = err
		close(d.done)
	})
}

func (d *Device) stopTimeout() time.Duration {
	if d.options != nil && d.options.StopTimeout > 0 {
		return d.options.StopTimeout
	}
	return time.Minute
}

// startQueueOwners retains every acquired queue, including one whose Start
// fails. Cleanup may release the char handle only after all owners exit.
func (d *Device) startQueueOwners(create func(int) (deviceQueue, error)) error {
	for i := 0; i < d.queues; i++ {
		q, err := create(i)
		if err == nil {
			d.runners = append(d.runners, q)
			err = q.Start()
		}
		if err != nil {
			cleanup := d.abandonQueues()
			return errors.Join(fmt.Errorf("failed to start queue %d: %w", i, err), cleanup)
		}
	}
	return nil
}
