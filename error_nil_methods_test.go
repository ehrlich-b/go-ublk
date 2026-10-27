package ublk

import (
	"errors"
	"fmt"
	"syscall"
	"testing"
)

func TestErrorNilMethods(t *testing.T) {
	var e *Error
	t.Run("Error", func(t *testing.T) {
		if got := e.Error(); got != "ublk: <nil>" {
			t.Errorf("Error() = %q, want %q", got, "ublk: <nil>")
		}
	})
	t.Run("Unwrap", func(t *testing.T) {
		if got := e.Unwrap(); got != nil {
			t.Errorf("Unwrap() = %v, want nil", got)
		}
	})
	t.Run("Is through typed nil", func(t *testing.T) {
		var chain error = &Error{Queue: NoQueue, Inner: e}
		if errors.Is(chain, ErrDeviceBusy) {
			t.Error("typed nil chain matched unrelated sentinel")
		}
	})
}

func TestErrorNonNilMethods(t *testing.T) {
	inner := fmt.Errorf("wrapped: %w", ErrDeviceBusy)
	e := &Error{Op: "READ", DevID: 7, Queue: 0, Errno: syscall.EIO, Msg: "bad", Inner: inner}
	if got, want := e.Error(), "ublk: bad (op=READ, dev=7, queue=0, errno=5)"; got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
	if got := e.Unwrap(); got != inner {
		t.Errorf("Unwrap() = %v, want original inner error", got)
	}
	if !errors.Is(e, ErrDeviceBusy) || errors.Is(e, ErrTimeout) {
		t.Error("wrapped sentinel matching changed")
	}
}
