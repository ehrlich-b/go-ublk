// Package testkernel lets tests of other packages, such as the examples, run
// go-ublk's public API against something other than the running kernel. Being
// internal, it cannot be reached from outside this module, and nothing but
// tests and the conformance server (test/conformance, built only with
// -tags conformance) calls it.
package testkernel

import (
	"ublk.ehrlich.dev/go-ublk/internal/ctrl"
	"ublk.ehrlich.dev/go-ublk/internal/queue"
)

// Kernel is every contact the ublk package has with the kernel.
type Kernel struct {
	Controller func() (*ctrl.Controller, error)
	Queue      func(queue.QueueConfig) (*queue.Queue, error)
	OpenChar   func(path string) (int, error)
	CloseChar  func(fd int) error
}

// Install makes the ublk package use k until restore is called. The ublk
// package sets it when it is imported.
var Install func(k Kernel) (restore func())
