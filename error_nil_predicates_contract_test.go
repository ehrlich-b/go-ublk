package ublk

import (
	"errors"
	"fmt"
	"syscall"
	"testing"
)

func TestErrorNilPredicatesContract(t *testing.T) {
	var nilStructured *Error
	for _, target := range []error{nil, nilStructured, ErrIOError, syscall.EIO} {
		t.Run("nil-receiver", func(t *testing.T) {
			defer func() {
				if p := recover(); p != nil {
					t.Fatalf("nil Is receiver panic: %v", p)
				}
			}()
			if nilStructured.Is(target) {
				t.Fatal("nil receiver matched")
			}
		})
	}
	t.Run("nil-target", func(t *testing.T) {
		defer func() {
			if p := recover(); p != nil {
				t.Fatalf("nil Is target panic: %v", p)
			}
		}()
		if ErrIOError.Is(nilStructured) {
			t.Fatal("typed nil target matched")
		}
	})
	for _, err := range []error{nil, nilStructured, fmt.Errorf("outer: %w", nilStructured), errors.New("plain"), syscall.EIO} {
		t.Run("queries", func(t *testing.T) {
			defer func() {
				if p := recover(); p != nil {
					t.Fatalf("typed nil predicate panic: %v", p)
				}
			}()
			if IsCode(err, ErrCodeIOError) || IsErrno(err, syscall.EIO) {
				t.Fatal("matched non-structured error")
			}
		})
	}
	e := &Error{Code: ErrCodeDeviceBusy, Errno: syscall.EBUSY, Queue: NoQueue}
	for _, err := range []error{e, fmt.Errorf("outer: %w", e), errors.Join(errors.New("first"), e)} {
		if !IsCode(err, ErrCodeDeviceBusy) || !IsErrno(err, syscall.EBUSY) || IsCode(err, ErrCodeIOError) || IsErrno(err, syscall.EIO) {
			t.Fatal("lost nonnil classification")
		}
	}
	if !e.Is(ErrDeviceBusy) || e.Is(ErrIOError) {
		t.Fatal("code equality changed")
	}
}
