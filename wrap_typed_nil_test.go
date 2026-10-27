package ublk

import (
	"errors"
	"fmt"
	"syscall"
	"testing"
)

type nilAsError struct{ marker error }

func (e *nilAsError) Error() string { return "custom wrapper" }
func (e *nilAsError) As(target any) bool {
	if p, ok := target.(**Error); ok {
		*p = nil
		return true
	}
	return false
}
func (e *nilAsError) Unwrap() error { return e.marker }

func TestWrapErrorTypedNil(t *testing.T) {
	t.Run("direct", func(t *testing.T) {
		var typedNil *Error
		if got := WrapError("new", typedNil); got != nil {
			t.Fatalf("typed nil: got %#v, want nil", got)
		}
		if got := WrapError("new", nil); got != nil {
			t.Fatalf("nil: got %#v, want nil", got)
		}
	})

	t.Run("fmt wrapper", func(t *testing.T) {
		var typedNil *Error
		inner := fmt.Errorf("context: %w", typedNil)
		message := inner.Error()
		got := WrapError("new", inner)
		if got == nil || got.Op != "new" || got.Code != ErrCodeIOError || got.Errno != 0 || got.Queue != NoQueue || got.Msg != message || got.Inner != inner {
			t.Fatalf("unexpected wrapper: %#v", got)
		}
		if errors.Unwrap(got) != inner || !errors.Is(got, inner) || errors.Unwrap(inner) != typedNil {
			t.Fatal("wrapper chain was not preserved")
		}
		var matched *Error
		if !errors.As(inner, &matched) || matched != nil {
			t.Fatal("inner As should expose the typed nil")
		}
		if inner.Error() != message {
			t.Fatal("caller wrapper changed")
		}
	})

	t.Run("custom As", func(t *testing.T) {
		marker := errors.New("marker")
		inner := &nilAsError{marker: marker}
		got := WrapError("new", inner)
		if got == nil || got.Op != "new" || got.Code != ErrCodeIOError || got.Errno != 0 || got.Queue != NoQueue || got.Msg != inner.Error() || got.Inner != inner {
			t.Fatalf("unexpected wrapper: %#v", got)
		}
		if errors.Unwrap(got) != inner || !errors.Is(got, marker) || inner.marker != marker {
			t.Fatal("custom wrapper chain or caller changed")
		}
		var matched *nilAsError
		if !errors.As(got, &matched) || matched != inner {
			t.Fatal("custom wrapper As was not preserved")
		}
	})

	t.Run("structured", func(t *testing.T) {
		marker := errors.New("marker")
		inner := &Error{Op: "old", DevID: 42, Queue: 3, Code: ErrCodeDeviceBusy, Errno: syscall.EBUSY, Msg: "busy", Inner: marker}
		before := *inner
		got := WrapError("new", inner)
		if got == inner || got.Op != "new" || got.DevID != before.DevID || got.Queue != before.Queue || got.Code != before.Code || got.Errno != before.Errno || got.Msg != before.Msg || got.Inner != inner {
			t.Fatalf("unexpected structured wrapper: %#v", got)
		}
		if *inner != before || errors.Unwrap(got) != inner || !errors.Is(got, ErrDeviceBusy) || !errors.Is(got, marker) {
			t.Fatal("structured error or chain changed")
		}
		var matched *Error
		if !errors.As(got, &matched) || matched != got {
			t.Fatal("structured As was not preserved")
		}
	})

	t.Run("errno", func(t *testing.T) {
		inner := fmt.Errorf("context: %w", syscall.ENOENT)
		message := inner.Error()
		got := WrapError("new", inner)
		if got.Op != "new" || got.Code != ErrCodeDeviceNotFound || got.Errno != syscall.ENOENT || got.Queue != NoQueue || got.Msg != syscall.ENOENT.Error() || got.Inner != inner {
			t.Fatalf("unexpected errno wrapper: %#v", got)
		}
		var errno syscall.Errno
		if errors.Unwrap(got) != inner || !errors.Is(got, syscall.ENOENT) || !errors.As(got, &errno) || errno != syscall.ENOENT || inner.Error() != message {
			t.Fatal("errno chain or caller changed")
		}
	})
}
