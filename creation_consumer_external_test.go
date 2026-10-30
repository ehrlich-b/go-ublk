package ublk_test

import (
	"context"
	"errors"
	"strings"
	"syscall"
	"testing"
	"time"

	ublk "github.com/ehrlich-b/go-ublk"
	consumer "github.com/ehrlich-b/go-ublk/examples/create-context"
)

func TestConsumerCreationReceipts(t *testing.T) {
	for _, tc := range []struct {
		name, message string
		state         ublk.CreationCleanupState
		dels          int
		cleanupCause  bool
	}{
		{"deleted", "device deleted", ublk.CreationCleanupDeleted, 1, false},
		{"no-device", "ADD created no device", ublk.CreationCleanupNoDevice, 0, true},
		{"retry", "device deleted", ublk.CreationCleanupDeleted, 2, true},
		{"failed", "cleanup failed", ublk.CreationCleanupFailed, 2, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := ublk.NewConsumerFixture(t, tc.name)
			var ce *ublk.CreationError
			if !errors.As(fixture.Err, &ce) || !errors.Is(fixture.Err, context.Canceled) {
				t.Fatalf("creation: %v", fixture.Err)
			}
			fixture.Release()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if _, err := ce.Cleanup.Wait(ctx); err != nil {
				t.Fatal(err)
			}
			got := consumer.CreationFailure(ctx, fixture.Err)
			if !errors.Is(got, context.Canceled) || !strings.Contains(got.Error(), tc.message) || (tc.cleanupCause && !errors.Is(got, syscall.EBUSY)) {
				t.Fatalf("reported: %v", got)
			}
			if r := ce.Cleanup.Result(); r.State != tc.state {
				t.Fatalf("receipt: %+v", r)
			}
			_, dels := fixture.Counts()
			if dels != tc.dels {
				t.Fatalf("deletions: %d, want %d", dels, tc.dels)
			}
		})
	}
	t.Run("pending", func(t *testing.T) {
		fixture := ublk.NewConsumerFixture(t, "pending")
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		got := consumer.CreationFailure(ctx, fixture.Err)
		var ce *ublk.CreationError
		if !errors.As(got, &ce) || !errors.Is(got, context.Canceled) || !errors.Is(got, context.DeadlineExceeded) || !strings.Contains(got.Error(), "cleanup pending") || ce.Cleanup.Result().State != ublk.CreationCleanupPending {
			t.Fatalf("pending: %v", got)
		}
		if _, d := fixture.Counts(); d != 0 {
			t.Fatalf("pending deletion: %d", d)
		}
		fixture.Release()
		wait, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		if r, err := ce.Cleanup.Wait(wait); err != nil || r.State != ublk.CreationCleanupDeleted {
			t.Fatalf("eventual result: %+v %v", r, err)
		}
	})
	t.Run("permanently unknown", func(t *testing.T) {
		fixture := ublk.NewConsumerFixture(t, "unknown")
		var ce *ublk.CreationError
		if !errors.As(fixture.Err, &ce) {
			t.Fatalf("creation: %v", fixture.Err)
		}
		initial := ce.Cleanup.Result()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		got := consumer.CreationFailure(ctx, fixture.Err)
		if initial.Err == nil || !errors.Is(got, initial.Err) || !errors.Is(got, context.DeadlineExceeded) || !strings.Contains(got.Error(), "cleanup pending") || ce.Cleanup.Result().State != ublk.CreationCleanupPending {
			t.Fatalf("unknown: %v", got)
		}
		if _, d := fixture.Counts(); d != 0 {
			t.Fatalf("unknown deletion: %d", d)
		}
	})
}
