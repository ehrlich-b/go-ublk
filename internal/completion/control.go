package completion

import "errors"

// ControlResult is an operation that outlived its caller's wait. Done alone
// means the transport returned; Reaped distinguishes a final kernel result
// from an uncertain transport failure. A timeout is not cancellation.
type ControlResult interface {
	error
	Done() <-chan struct{}
	Result() error
	Reaped() bool
	Operation() string
	DeviceID() uint32
}

// ReconcileControl is deliberately nonblocking. Only a reaped final result
// permits a lifecycle transition or a new conflicting command.
func ReconcileControl(p ControlResult) (resolved bool, result error) {
	select {
	case <-p.Done():
		if p.Reaped() {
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
	if errors.As(err, &pending) && pending.Operation() == operation && pending.DeviceID() == deviceID {
		return pending
	}
	return nil
}
