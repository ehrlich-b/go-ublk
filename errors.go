package ublk

import (
	"errors"
	"fmt"
	"strings"
	"syscall"
)

const (
	// NoQueue indicates that an error is not associated with a specific queue
	NoQueue = -1
)

// Error represents a structured ublk error with context and errno mapping
type Error struct {
	Op    string        // Operation that failed (e.g., "CREATE_DEV", "START_DEV")
	DevID uint32        // Device ID (0 if not applicable)
	Queue int           // Queue number (NoQueue if not applicable)
	Code  UblkErrorCode // High-level error category
	Errno syscall.Errno // Kernel errno (0 if not applicable)
	Msg   string        // Human-readable message
	Inner error         // Wrapped error
}

// Error implements the error interface. A nil receiver formats as "ublk: <nil>".
func (e *Error) Error() string {
	if e == nil {
		return "ublk: <nil>"
	}
	var parts []string

	if e.Op != "" {
		parts = append(parts, fmt.Sprintf("op=%s", e.Op))
	}

	if e.DevID != 0 {
		parts = append(parts, fmt.Sprintf("dev=%d", e.DevID))
	}

	if e.Queue >= 0 {
		parts = append(parts, fmt.Sprintf("queue=%d", e.Queue))
	}

	if e.Errno != 0 {
		parts = append(parts, fmt.Sprintf("errno=%d", e.Errno))
	}

	msg := e.Msg
	if msg == "" {
		msg = string(e.Code)
	}

	if len(parts) > 0 {
		return fmt.Sprintf("ublk: %s (%s)", msg, strings.Join(parts, ", "))
	}

	return fmt.Sprintf("ublk: %s", msg)
}

// Unwrap returns the wrapped error for errors.Is/As support
func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Inner
}

// Is provides errors.Is support by comparing error codes
func (e *Error) Is(target error) bool {
	if e == nil || target == nil {
		return false
	}

	// Support Error comparison by code
	if te, ok := target.(*Error); ok {
		return te != nil && e.Code == te.Code
	}

	return false
}

// UblkErrorCode represents high-level error categories
type UblkErrorCode string

const (
	ErrCodeNotImplemented     UblkErrorCode = "not implemented"
	ErrCodeDeviceNotFound     UblkErrorCode = "device not found"
	ErrCodeDeviceBusy         UblkErrorCode = "device busy"
	ErrCodeInvalidParameters  UblkErrorCode = "invalid parameters"
	ErrCodeKernelNotSupported UblkErrorCode = "kernel does not support ublk"
	ErrCodePermissionDenied   UblkErrorCode = "permission denied"
	ErrCodeInsufficientMemory UblkErrorCode = "insufficient memory"
	ErrCodeIOError            UblkErrorCode = "I/O error"
	ErrCodeTimeout            UblkErrorCode = "timeout"
	ErrCodeDeviceOffline      UblkErrorCode = "device offline"
)

// Sentinel errors for use with errors.Is()
var (
	ErrNotImplemented     = &Error{Code: ErrCodeNotImplemented, Msg: "not implemented", Queue: NoQueue}
	ErrDeviceNotFound     = &Error{Code: ErrCodeDeviceNotFound, Msg: "device not found", Queue: NoQueue}
	ErrDeviceBusy         = &Error{Code: ErrCodeDeviceBusy, Msg: "device busy", Queue: NoQueue}
	ErrInvalidParameters  = &Error{Code: ErrCodeInvalidParameters, Msg: "invalid parameters", Queue: NoQueue}
	ErrKernelNotSupported = &Error{Code: ErrCodeKernelNotSupported, Msg: "kernel does not support ublk", Queue: NoQueue}
	ErrPermissionDenied   = &Error{Code: ErrCodePermissionDenied, Msg: "permission denied", Queue: NoQueue}
	ErrInsufficientMemory = &Error{Code: ErrCodeInsufficientMemory, Msg: "insufficient memory", Queue: NoQueue}
	ErrIOError            = &Error{Code: ErrCodeIOError, Msg: "I/O error", Queue: NoQueue}
	ErrTimeout            = &Error{Code: ErrCodeTimeout, Msg: "timeout", Queue: NoQueue}
	ErrDeviceOffline      = &Error{Code: ErrCodeDeviceOffline, Msg: "device offline", Queue: NoQueue}
)

// Error constructors

// NewError creates a new structured error
func NewError(op string, code UblkErrorCode, msg string) *Error {
	return &Error{
		Op:    op,
		Code:  code,
		Msg:   msg,
		Queue: NoQueue, // Default to NoQueue (-1) since no specific queue
	}
}

// WrapError wraps an existing error with ublk context
func WrapError(op string, inner error) *Error {
	if inner == nil {
		return nil
	}
	if ue, ok := inner.(*Error); ok && ue == nil {
		return nil
	}

	// If it's already a structured error, just update the operation
	var ue *Error
	if errors.As(inner, &ue) {
		if ue == nil {
			return &Error{Op: op, Code: ErrCodeIOError, Msg: inner.Error(), Inner: inner, Queue: NoQueue}
		}
		return &Error{
			Op:    op,
			DevID: ue.DevID,
			Queue: ue.Queue,
			Code:  ue.Code,
			Errno: ue.Errno,
			Msg:   ue.Msg,
			Inner: inner,
		}
	}

	// Map common syscall errors to ublk error codes
	code := ErrCodeIOError
	var errno syscall.Errno
	if errors.As(inner, &errno) {
		code = mapErrnoToCode(errno)
		return &Error{
			Op:    op,
			Code:  code,
			Errno: errno,
			Msg:   errno.Error(),
			Inner: inner,
			Queue: NoQueue,
		}
	}

	return &Error{
		Op:    op,
		Code:  code,
		Msg:   inner.Error(),
		Inner: inner,
		Queue: NoQueue,
	}
}

// mapErrnoToCode maps syscall errno to ublk error codes
func mapErrnoToCode(errno syscall.Errno) UblkErrorCode {
	switch errno {
	case syscall.ENOENT:
		return ErrCodeDeviceNotFound
	case syscall.EBUSY:
		return ErrCodeDeviceBusy
	case syscall.EINVAL, syscall.E2BIG:
		return ErrCodeInvalidParameters
	case syscall.ENOSYS, syscall.EOPNOTSUPP:
		return ErrCodeKernelNotSupported
	case syscall.EPERM, syscall.EACCES:
		return ErrCodePermissionDenied
	case syscall.ENOMEM, syscall.ENOSPC:
		return ErrCodeInsufficientMemory
	case syscall.ETIMEDOUT:
		return ErrCodeTimeout
	default:
		return ErrCodeIOError
	}
}

// IsCode checks the first structured error in each joined branch for the code.
func IsCode(err error, code UblkErrorCode) bool {
	return anyStructuredError(err, func(e *Error) bool { return e.Code == code })
}

// IsErrno checks the first structured error in each joined branch for the errno.
func IsErrno(err error, errno syscall.Errno) bool {
	return anyStructuredError(err, func(e *Error) bool { return e.Errno == errno })
}

// anyStructuredError follows errors.As within each chain, searching sibling
// branches when the first structured error in a branch does not match.
func anyStructuredError(err error, match func(*Error) bool) bool {
	for err != nil {
		var candidate *Error
		if e, ok := err.(*Error); ok {
			if e == nil {
				return false // Unwrap on a nil *Error would panic.
			}
			return match(e)
		} else if as, ok := err.(interface{ As(any) bool }); ok && as.As(&candidate) {
			return candidate != nil && match(candidate)
		}
		switch e := err.(type) {
		case interface{ Unwrap() error }:
			err = e.Unwrap()
		case interface{ Unwrap() []error }:
			for _, child := range e.Unwrap() {
				if anyStructuredError(child, match) {
					return true
				}
			}
			return false
		default:
			return false
		}
	}
	return false
}
