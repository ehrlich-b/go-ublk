//go:build linux

package ublk

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/ehrlich-b/go-ublk/internal/queue"
)

// heldBackend counts actual callback entry/exit independently of Device state.
// Channels bound every schedule; no sleeps or device/ring syscalls are used.
type heldBackend struct {
	entered, release chan struct{}
	active, closes   atomic.Int32
}

func (b *heldBackend) ReadAt(p []byte, _ int64) (int, error) {
	b.active.Add(1)
	close(b.entered)
	<-b.release
	b.active.Add(-1)
	return len(p), nil
}
func (*heldBackend) WriteAt(p []byte, _ int64) (int, error) { return len(p), nil }
func (*heldBackend) Size() int64                            { return 4096 }
func (*heldBackend) Flush() error                           { return nil }
func (b *heldBackend) Close() error {
	if b.active.Load() != 0 {
		return errors.New("backend closed beneath an active callback")
	}
	if b.closes.Add(1) != 1 {
		return errors.New("backend closed more than once")
	}
	return nil
}

type heldCallQueue struct {
	*fixtureQueue
	backend                  *heldBackend
	abandoned, callbackEnded chan struct{}
	abandonOnce              sync.Once
	closeCalls               int
}

func (q *heldCallQueue) Start() error {
	go func() {
		_, _ = q.backend.ReadAt(make([]byte, 512), 0)
		close(q.callbackEnded)
		<-q.abandoned
		close(q.done)
	}()
	<-q.backend.entered
	return nil
}
func (q *heldCallQueue) Abandon() { q.abandonOnce.Do(func() { close(q.abandoned) }) }
func (q *heldCallQueue) Wait(time.Duration) bool {
	select {
	case <-q.done:
		return true
	default:
		return false
	}
}
func (q *heldCallQueue) Close() error {
	q.closeCalls++
	if q.backend.active.Load() != 0 {
		return errors.New("mapping released beneath active callback")
	}
	return q.fixtureQueue.Close()
}

func heldLifecycleFixture(t *testing.T, pending bool) (*Device, *lifecycleLedger, *heldCallQueue) {
	t.Helper()
	d, l := newLifecycleFixture(t, pending)
	b := &heldBackend{entered: make(chan struct{}), release: make(chan struct{})}
	d.Backend = b
	q := &heldCallQueue{backend: b, abandoned: make(chan struct{}), callbackEnded: make(chan struct{})}
	original := createDeviceQueue
	createDeviceQueue = func(config queue.QueueConfig) (deviceQueue, error) {
		owner, err := l.newQueue(int(config.QueueID))
		if config.QueueID != 0 || err != nil {
			return owner, err
		}
		q.fixtureQueue = owner.(*fixtureQueue)
		return q, nil
	}
	t.Cleanup(func() {
		createDeviceQueue = original
		select {
		case <-b.release:
		default:
			close(b.release)
		}
		if q.fixtureQueue != nil {
			q.Abandon()
			awaitLifecycleBarrier(t, q.done)
		}
	})
	return d, l, q
}

func awaitLifecycleBarrier(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(time.Second):
		t.Fatal("bounded lifecycle barrier did not arrive")
	}
}

func assertHeldCallback(t *testing.T, d *Device, l *lifecycleLedger, q *heldCallQueue, owners int) {
	t.Helper()
	if q.backend.active.Load() != 1 || q.backend.closes.Load() != 0 || q.closeCalls != 0 || l.owners != owners || l.mappedBytes != owners*4096 || d.charFd != l.fd || l.deletes != 0 {
		t.Fatalf("active callback ownership: active=%d backend closes=%d queue closes=%d owners=%d bytes=%d fd=%d deletes=%d", q.backend.active.Load(), q.backend.closes.Load(), q.closeCalls, l.owners, l.mappedBytes, d.charFd, l.deletes)
	}
	if err := syscall.Fstat(l.fd, &syscall.Stat_t{}); err != nil {
		t.Fatalf("active callback lost char handle: %v", err)
	}
}

func finishHeldCallback(t *testing.T, q *heldCallQueue) {
	t.Helper()
	close(q.backend.release)
	awaitLifecycleBarrier(t, q.callbackEnded)
	q.Abandon()
	awaitLifecycleBarrier(t, q.done)
}

func TestLifecycleConstructorPendingActivationThenLateSuccessBarrier(t *testing.T) {
	for _, operation := range []string{"START_DEV", "END_USER_RECOVERY"} {
		t.Run(operation, func(t *testing.T) {
			d, l, q := heldLifecycleFixture(t, true)
			var owner *Device
			var err error
			if operation == "START_DEV" {
				owner, err = startCreatedDevice(context.Background(), d)
			} else {
				if err := d.startQueues(); err != nil {
					t.Fatal(err)
				}
				l.startPending.op = operation
				cause := d.activationFailedContextLocked(context.Background(), fmt.Errorf("recovery: %w", l.startPending))
				owner, err = closeFailedConstructor(d, cause)
			}
			if owner != d || !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("lost constructor owner/cause: %p %v", owner, err)
			}
			assertHeldCallback(t, d, l, q, 3)
			l.startPending.finish(nil, true)
			if err := owner.Close(); err == nil {
				t.Fatal("cleanup succeeded before callback exit")
			}
			assertHeldCallback(t, d, l, q, 1)
			finishHeldCallback(t, q)
			if err := owner.Close(); err != nil {
				t.Fatal(err)
			}
			if err := q.backend.Close(); err != nil {
				t.Fatal(err)
			}
			if l.stops != 1 || l.deletes != 1 || q.closeCalls != 1 || l.owners != 0 || l.mappedBytes != 0 || d.charFd != -1 {
				t.Fatalf("activation cleanup counts: stops=%d deletes=%d queue closes=%d", l.stops, l.deletes, q.closeCalls)
			}
		})
	}
}

func TestLifecycleCloseOverlapsLateSuccessBarrier(t *testing.T) {
	d, l, q := heldLifecycleFixture(t, true)
	if err := d.Start(context.Background()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	// Both Close calls are admitted before receipt publication but acquire the
	// device lock after it. They must share the single STOP owner.
	d.mu.Lock()
	arrived := make(chan struct{}, 2)
	results := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() { arrived <- struct{}{}; results <- d.Close() }()
	}
	<-arrived
	<-arrived
	l.startPending.finish(nil, true)
	d.mu.Unlock()
	for i := 0; i < 2; i++ {
		if err := <-results; err == nil {
			t.Fatal("Close released an active callback")
		}
	}
	assertHeldCallback(t, d, l, q, 1)
	if l.starts != 1 || l.stops != 1 {
		t.Fatal("concurrent Close duplicated activation or STOP")
	}
	finishHeldCallback(t, q)
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if err := q.backend.Close(); err != nil {
		t.Fatal(err)
	}
	if q.closeCalls != 1 || l.deletes != 1 || l.owners != 0 || d.charFd != -1 {
		t.Fatal("concurrent cleanup lost or released an owner twice")
	}
}

func TestLifecyclePendingStopThenDeleteFailureBarrier(t *testing.T) {
	d, l, q := heldLifecycleFixture(t, false)
	if err := d.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	l.stopPending = &lifecycleReply{op: "STOP_DEV", id: 7, done: make(chan struct{})}
	l.stopReply = l.stopPending
	if err := d.Stop(); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	assertHeldCallback(t, d, l, q, 3)
	l.stopPending.finish(nil, true)
	if err := d.Close(); err == nil {
		t.Fatal("DELETE passed active callback")
	}
	assertHeldCallback(t, d, l, q, 1)
	finishHeldCallback(t, q)
	l.deletePending = &lifecycleReply{op: "DEL_DEV", id: 7, done: make(chan struct{})}
	l.deleteReply = l.deletePending
	if err := d.Close(); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	l.deletePending.finish(errors.Join(syscall.EINTR, context.DeadlineExceeded), true)
	for i := 0; i < 4; i++ {
		if err := d.Close(); !errors.Is(err, ErrDeleteOutcomeUnknown) || !errors.Is(err, syscall.EINTR) {
			t.Fatalf("lost DELETE identity/cause: %v", err)
		}
	}
	if l.starts != 1 || l.stops != 1 || l.deletes != 1 || l.owners != 0 || l.mappedBytes != 0 || q.closeCalls != 1 || q.backend.active.Load() != 0 || q.backend.closes.Load() != 0 {
		t.Fatal("STOP/DELETE failure duplicated a command or guessed cleanup success")
	}
}

func TestLifecycleRepeatedCleanupWithActiveBackendBarrier(t *testing.T) {
	d, l, q := heldLifecycleFixture(t, false)
	l.failQueue = 1
	owner, err := startCreatedDevice(context.Background(), d)
	if owner != d || !errors.Is(err, syscall.ENOMEM) {
		t.Fatalf("partial constructor lost owner: %p %v", owner, err)
	}
	for i := 0; i < 4; i++ {
		if err := d.Close(); err == nil {
			t.Fatal("cleanup guessed success under active callback")
		}
		assertHeldCallback(t, d, l, q, 1)
	}
	finishHeldCallback(t, q)
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if err := q.backend.Close(); err != nil {
		t.Fatal(err)
	}
	if l.starts != 0 || l.stops != 0 || l.deletes != 1 || q.closeCalls != 1 || l.owners != 0 || l.mappedBytes != 0 || d.charFd != -1 {
		t.Fatal("partial startup retry released an owner twice or lost cleanup")
	}
}
