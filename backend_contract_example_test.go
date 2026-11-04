package ublk_test

import (
	"syscall"

	ublk "ublk.ehrlich.dev/go-ublk"
)

// ExampleBackend_contract shows a handler which forwards transfer results.
func ExampleBackend_contract() {
	backend := ublk.NewMockBackend(4096)
	var handler ublk.Handler = ublk.HandlerFunc(func(r *ublk.Request) {
		switch r.Op {
		case ublk.OpRead:
			n, err := backend.ReadAt(r.Data, r.Offset)
			r.CompleteN(n, err)
		case ublk.OpWrite:
			n, err := backend.WriteAt(r.Data, r.Offset)
			r.CompleteN(n, err)
		default:
			r.Complete(syscall.EOPNOTSUPP)
		}
	})
	_ = handler
}
