package main

import (
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"
)

// recordingBackend records the lifetime of the resource used by device I/O.
type recordingBackend struct {
	mu     sync.Mutex
	order  []string
	closed chan struct{}
	err    error
}

func (b *recordingBackend) record(event string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.order = append(b.order, event)
}

func (b *recordingBackend) Close() error {
	b.record("backend close")
	close(b.closed)
	return b.err
}

func (b *recordingBackend) checkOrder(t *testing.T, want ...string) {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	if !reflect.DeepEqual(b.order, want) {
		t.Fatalf("close order = %v, want %v", b.order, want)
	}
}

func waitCleanupEvent(t *testing.T, event <-chan struct{}) {
	t.Helper()
	select {
	case <-event:
	case <-time.After(5 * time.Second):
		t.Fatal("cleanup did not reach the expected event")
	}
}

func TestShutdownLoopClosesBackendAfterTeardown(t *testing.T) {
	for _, operation := range []string{"close", "detach"} {
		t.Run(operation, func(t *testing.T) {
			backend := &recordingBackend{closed: make(chan struct{})}
			err := shutdownLoop(func() error {
				backend.record("device " + operation)
				return nil
			}, backend, nil)
			if err != nil {
				t.Fatal(err)
			}
			backend.checkOrder(t, "device "+operation, "backend close")
		})
	}
}

func TestShutdownLoopTimeoutRetainsBackendUntilTeardownCompletes(t *testing.T) {
	backend := &recordingBackend{closed: make(chan struct{})}
	started, release := make(chan struct{}), make(chan struct{})
	// Always release the fake device, even if the regression makes us fail.
	releaseDevice := sync.OnceFunc(func() { close(release) })
	defer releaseDevice()
	timeout := make(chan time.Time)
	returned := make(chan error, 1)
	go func() {
		returned <- shutdownLoop(func() error {
			backend.record("device close started")
			close(started)
			<-release
			backend.record("device close finished")
			return nil
		}, backend, timeout)
	}()
	waitCleanupEvent(t, started)
	close(timeout) // Expire the backstop while device cleanup is still pending.
	select {
	case err := <-returned:
		if !errors.Is(err, errLoopCleanupTimeout) {
			t.Fatalf("shutdown error = %v, want timeout", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown did not return after timeout")
	}
	backend.checkOrder(t, "device close started")
	// Returning after a timeout must leave the backend usable by device I/O.
	select {
	case <-backend.closed:
		t.Fatal("backend closed while device teardown was pending")
	default:
	}
	releaseDevice()
	waitCleanupEvent(t, backend.closed)
	backend.checkOrder(t, "device close started", "device close finished", "backend close")
}

func TestShutdownLoopRetainsBackendOnTeardownError(t *testing.T) {
	backend := &recordingBackend{closed: make(chan struct{})}
	pending := errors.New("STOP outcome pending")
	err := shutdownLoop(func() error {
		backend.record("device close failed")
		return pending
	}, backend, nil)
	if !errors.Is(err, pending) {
		t.Fatalf("shutdown error = %v, want %v", err, pending)
	}
	backend.checkOrder(t, "device close failed")
}

func TestShutdownLoopReportsBackendCloseError(t *testing.T) {
	closeErr := errors.New("fsync failed")
	backend := &recordingBackend{closed: make(chan struct{}), err: closeErr}
	err := shutdownLoop(func() error { return nil }, backend, nil)
	if !errors.Is(err, closeErr) {
		t.Fatalf("shutdown error = %v, want %v", err, closeErr)
	}
}
