package completion

import "errors"

// ControlResult is an operation that outlived its caller's wait. Done alone
// means the transport returned; Reaped distinguishes a final kernel result
// from an uncertain transport failure. An explicit unsubmitted outcome can
// also resolve the receipt without a CQE. A timeout is not cancellation.
type ControlResult interface {
	error
	Done() <-chan struct{}
	Result() error
	Reaped() bool
	Operation() string
	DeviceID() uint32
}

// ReconcileControl is deliberately nonblocking. Only a reaped final result
// or a proven pre-submission rejection permits a lifecycle transition or a
// new conflicting command.
func ReconcileControl(p ControlResult) (resolved bool, result error) {
	select {
	case <-p.Done():
		if p.Reaped() || !ControlSubmitted(p, p.Operation(), p.DeviceID()) {
			return true, p.Result()
		}
	default:
	}
	return false, p
}

// PendingControl extracts only the receipt for the exact submitted mutation.
// A timed-out GET_DEV_INFO permission probe is not a submitted START/STOP/DEL.
func PendingControl(err error, operation string, deviceID uint32) ControlResult {
	var pending ControlResult
	if errors.As(err, &pending) && pending.Operation() == operation && pending.DeviceID() == deviceID &&
		ControlSubmitted(pending, operation, deviceID) {
		return pending
	}
	return nil
}

// submittedControl records whether a mutation may have reached the kernel.
// Explicit pre-submission failures permit cleanup or retry without a CQE.
type submittedControl interface {
	error
	Operation() string
	DeviceID() uint32
	Submitted() bool
}

// ControlSubmitted treats an unclassified error conservatively. Only explicit
// evidence that this mutation was not submitted permits a retry by device ID.
func ControlSubmitted(err error, operation string, deviceID uint32) bool {
	var receipt submittedControl
	if errors.As(err, &receipt) {
		return receipt.Submitted() && receipt.Operation() == operation && receipt.DeviceID() == deviceID
	}
	return true
}
