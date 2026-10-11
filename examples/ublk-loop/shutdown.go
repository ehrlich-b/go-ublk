package main

import (
	"errors"
	"fmt"
	"io"
	"time"
)

var errLoopCleanupTimeout = errors.New("loop cleanup timeout")

// shutdownLoop takes ownership of backend cleanup. Only successful device
// teardown (Close or Detach) permits closing the backend. An error can leave
// handlers or kernel I/O using it, so it stays open until process exit.
// A timeout only stops waiting; the cleanup goroutine retains ownership.
// A nil timeout waits for cleanup without a backstop.
func shutdownLoop(teardown func() error, backend io.Closer, timeout <-chan time.Time) error {
	done := make(chan error, 1)
	go func() {
		if err := teardown(); err != nil {
			done <- fmt.Errorf("device cleanup: %w", err)
			return
		}
		if err := backend.Close(); err != nil {
			done <- fmt.Errorf("close backend: %w", err)
			return
		}
		done <- nil
	}()
	select {
	case err := <-done:
		return err
	case <-timeout:
		return errLoopCleanupTimeout
	}
}
