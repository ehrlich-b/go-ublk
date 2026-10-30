package ublk

import (
	"context"
	"github.com/ehrlich-b/go-ublk/internal/ctrl"
)

// CreationCleanupState describes the disposition of a device after creation fails.
type CreationCleanupState = ctrl.CleanupState

const (
	CreationCleanupPending  = ctrl.CleanupPending
	CreationCleanupNoDevice = ctrl.CleanupNoDevice
	CreationCleanupDeleted  = ctrl.CleanupDeleted
	CreationCleanupFailed   = ctrl.CleanupFailed
)

// CreationCleanupResult is a snapshot of cleanup and its most recent cause.
type CreationCleanupResult = ctrl.CleanupResult

// CreationCleanup retains ownership until deletion succeeds or the outcome is
// known to have created no device. An unknown outcome can remain pending.
type CreationCleanup struct{ receipt *ctrl.AddCleanup }

func (c *CreationCleanup) Result() CreationCleanupResult { return c.receipt.Result() }
func (c *CreationCleanup) Wait(ctx context.Context) (CreationCleanupResult, error) {
	return c.receipt.Wait(ctx)
}
func (c *CreationCleanup) Retry(ctx context.Context) (CreationCleanupResult, error) {
	return c.receipt.Retry(ctx)
}

// CreationError preserves the original failure and provides a cleanup receipt.
// Use errors.As to obtain it and errors.Is to identify the original cause.
type CreationError struct {
	Err     error
	Cleanup *CreationCleanup
}

func (e *CreationError) Error() string { return e.Err.Error() }
func (e *CreationError) Unwrap() error { return e.Err }
