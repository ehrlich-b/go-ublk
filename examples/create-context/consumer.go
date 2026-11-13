// Package consumer demonstrates creation and cleanup using only the public API.
package consumer

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	ublk "ublk.ehrlich.dev/go-ublk"
)

// begin README creation example
func Serve(serveCtx context.Context, params ublk.DeviceParams) error {
	createCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	dev, err := ublk.CreateContext(createCtx, params, nil)
	cancel() // This deadline was for creation, not the serving lifetime.
	if err != nil {
		// Never wait using the cancelled creation context.
		cleanupCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		return CreationFailure(cleanupCtx, err)
	}
	// The caller owns dev even if Start fails. Report cleanup errors too.
	defer func() {
		if err := dev.Close(); err != nil {
			log.Printf("close device %d: %v", dev.ID, err)
		}
	}()
	if err := dev.Start(serveCtx); err != nil {
		return fmt.Errorf("start device %d: %w", dev.ID, err)
	}
	select {
	case <-dev.Done():
		return dev.Err()
	case <-serveCtx.Done():
		// The context watcher discards Stop errors, so attempt and check it here.
		if err := dev.Stop(); err != nil {
			return fmt.Errorf("stop device %d: %w", dev.ID, err)
		}
		return dev.Err()
	}
}

// CreationFailure preserves the creation error and reports receipt outcomes.
// cleanupCtx belongs to the caller and must be independent of creation.
func CreationFailure(cleanupCtx context.Context, err error) error {
	cause := fmt.Errorf("create: %w", err)
	var creation *ublk.CreationError
	if !errors.As(err, &creation) || creation.Cleanup == nil {
		return cause // No receipt: do not infer the stage from cancellation alone.
	}
	return reportCreationFailure(cleanupCtx, cause, creation.Cleanup)
}

// cleanupReceipt lets device-free examples model ownership using public results.
// The live path above always uses the receipt returned by CreateContext.
type cleanupReceipt interface {
	Wait(context.Context) (ublk.CreationCleanupResult, error)
	Retry(context.Context) (ublk.CreationCleanupResult, error)
}

func reportCreationFailure(cleanupCtx context.Context, cause error, cleanup cleanupReceipt) error {
	result, waitErr := cleanup.Wait(cleanupCtx)
	// Keep the failed attempt's cause even if the retry succeeds.
	cleanupErr := result.Err
	if waitErr == nil && result.State == ublk.CreationCleanupFailed {
		result, waitErr = cleanup.Retry(cleanupCtx)
		cleanupErr = errors.Join(cleanupErr, result.Err)
	}
	var disposition string
	switch result.State {
	case ublk.CreationCleanupPending:
		disposition = "cleanup pending; device state remains uncertain"
	case ublk.CreationCleanupNoDevice:
		disposition = "cleanup complete; ADD created no device"
	case ublk.CreationCleanupDeleted:
		disposition = "cleanup complete; device deleted"
	case ublk.CreationCleanupFailed:
		disposition = "cleanup failed; retain receipt for a later retry"
	default:
		disposition = "unknown cleanup state; retain receipt"
	}
	return errors.Join(cause, errors.New(disposition), cleanupErr, waitErr)
}

// end README creation example
