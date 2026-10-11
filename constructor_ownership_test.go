package ublk

import (
	"context"
	"errors"
	"fmt"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

// Use the lifecycle peer's real duplicated char fd to assert retention and
// release order. The pending receipt models START_DEV and END_USER_RECOVERY;
// native queue mappings/held-handler drain are separate Linux gates.
func TestFailedConstructorPendingActivationOwnsCleanup(t *testing.T) {
	for _, op := range []string{"START_DEV", "END_USER_RECOVERY"} {
		for _, outcome := range []string{"success", "failure", "unreaped"} {
			t.Run(op+"/"+outcome, func(t *testing.T) {
				d, l := pendingStopDevice(t, "success")
				d.state = DeviceStateCreated
				p := &pendingStopReply{done: make(chan struct{}), op: op}
				cause := d.activationFailedLocked(fmt.Errorf("%s: %w", op, p))
				owner, err := closeFailedConstructor(d, cause)
				if owner != d || !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("constructor lost cleanup owner: owner=%p want=%p error=%v", owner, d, err)
				}
				for _, call := range []func() error{
					d.Close, d.Stop, func() error { return d.Start(context.Background()) },
					func() error { return d.Resize(4096) }, d.Detach,
					func() error { _, err := d.RegisterSharedMemory([]byte{1}, false); return err },
					func() error { return d.UnregisterSharedMemory(0) },
				} {
					if err := call(); !errors.Is(err, context.DeadlineExceeded) {
						t.Fatalf("pending activation permitted mutation: %v", err)
					}
				}
				if d.charFd != l.fd || l.creates != 0 || l.stops != 0 || l.deletes != 0 {
					t.Fatalf("pending activation released resources: fd=%d ledger=%+v", d.charFd, l)
				}
				if _, err := unix.FcntlInt(uintptr(l.fd), unix.F_GETFD, 0); err != nil {
					t.Fatalf("pending activation closed char fd: %v", err)
				}
				p.reaped = outcome != "unreaped"
				if outcome != "success" {
					p.result = syscall.EIO
				}
				close(p.done)
				if outcome == "unreaped" {
					if err := d.Close(); err == nil || d.charFd != l.fd || l.creates != 0 {
						t.Fatal("uncertain transport return permitted cleanup")
					}
					return
				}
				if outcome == "failure" {
					if err := d.Close(); !errors.Is(err, syscall.EIO) || d.State() != DeviceStateClosed {
						t.Fatalf("lost final activation failure or cleanup: %v", err)
					}
				}
				if err := d.Close(); err != nil {
					t.Fatal(err)
				}
				wantStops := 0
				if outcome == "success" {
					wantStops = 1
				}
				if d.charFd != -1 || d.State() != DeviceStateClosed || l.stops != wantStops || l.deletes != 1 {
					t.Fatalf("final cleanup did not stop late success before delete: fd=%d state=%s ledger=%+v", d.charFd, d.State(), l)
				}
			})
		}
	}
}

func TestFailedConstructorFinalFailureClosesBeforeReturningNil(t *testing.T) {
	d, l := pendingStopDevice(t, "success")
	d.state = DeviceStateCreated
	cause := d.activationFailedLocked(syscall.EIO)
	owner, err := closeFailedConstructor(d, cause)
	if owner != nil || !errors.Is(err, syscall.EIO) || d.charFd != -1 || l.deletes != 1 || l.stops != 0 {
		t.Fatalf("final failure cleanup: owner=%p err=%v fd=%d ledger=%+v", owner, err, d.charFd, l)
	}
}

func TestFailedConstructorRetainsOwnerWhenCleanupControllerFails(t *testing.T) {
	d, _ := pendingStopDevice(t, "success")
	d.state = DeviceStateCreated
	createLifecycleController = func() (lifecycleController, error) { return nil, syscall.EACCES }
	owner, err := closeFailedConstructor(d, syscall.EIO)
	if owner != d || !errors.Is(err, syscall.EIO) || !errors.Is(err, syscall.EACCES) {
		t.Fatalf("failed cleanup lost owner or cause: owner=%p error=%v", owner, err)
	}
}
