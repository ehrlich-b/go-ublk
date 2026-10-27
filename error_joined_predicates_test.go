package ublk

import (
	"errors"
	"fmt"
	"syscall"
	"testing"
)

func TestJoinedPredicates(t *testing.T) {
	first := &Error{Code: ErrCodeDeviceBusy, Errno: syscall.EBUSY}
	match := &Error{Code: ErrCodeTimeout, Errno: syscall.ETIMEDOUT}
	var nilError *Error
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"later match", errors.Join(first, match), true},
		{"first match", errors.Join(match, first), true},
		{"nested wrapper and join", fmt.Errorf("outer: %w", errors.Join(first, fmt.Errorf("inner: %w", errors.Join(syscall.EIO, match)))), true},
		{"typed nil branch", errors.Join(nilError, match), true},
		{"typed nil no match", errors.Join(nilError, first), false},
		{"no match", errors.Join(first, syscall.ETIMEDOUT), false},
		{"plain syscall", syscall.ETIMEDOUT, false},
		{"single wrapped", fmt.Errorf("wrapped: %w", match), true},
		{"nil", nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsCode(tt.err, ErrCodeTimeout); got != tt.want {
				t.Errorf("IsCode = %v, want %v", got, tt.want)
			}
			if got := IsErrno(tt.err, syscall.ETIMEDOUT); got != tt.want {
				t.Errorf("IsErrno = %v, want %v", got, tt.want)
			}
		})
	}
}

type predicateAsError struct {
	candidate *Error
	inner     error
}

func (e predicateAsError) Error() string { return "custom As" }
func (e predicateAsError) As(target any) bool {
	if p, ok := target.(**Error); ok {
		*p = e.candidate
		return true
	}
	return false
}
func (e predicateAsError) Unwrap() error { return e.inner }

func TestJoinedPredicatesCustomAsAndChain(t *testing.T) {
	match := &Error{Code: ErrCodeTimeout, Errno: syscall.ETIMEDOUT}
	first := &Error{Code: ErrCodeDeviceBusy, Errno: syscall.EBUSY, Inner: match}
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"custom As", predicateAsError{candidate: match}, true},
		{"custom As then child", predicateAsError{candidate: first, inner: match}, false},
		{"custom As nil then child", predicateAsError{inner: match}, false},
		{"structured chain", first, false},
		{"wrapped chain", fmt.Errorf("context: %w", first), false},
		{"structured wrapper", WrapError("AGAIN", first), false},
		{"chain in join with later match", errors.Join(first, match), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsCode(tt.err, ErrCodeTimeout); got != tt.want {
				t.Errorf("IsCode = %v, want %v", got, tt.want)
			}
			if got := IsErrno(tt.err, syscall.ETIMEDOUT); got != tt.want {
				t.Errorf("IsErrno = %v, want %v", got, tt.want)
			}
		})
	}
}
