package ublk

import (
	"context"
	"errors"
	"os"
	"sync"
	"syscall"
	"testing"
	"time"
)

// lifecycleLedger counts independent control submissions and modeled queue
// mappings. The char descriptor is real; no ublk device or io_uring is opened.
type lifecycleLedger struct {
	mu                                         sync.Mutex
	starts, stops, deletes, controllers, rings int
	owners, mappedBytes                        int
	fd                                         int
	startReply, deleteReply                    error
	startPending, deletePending                *lifecycleReply
	failQueue                                  int
	queues                                     []*fixtureQueue
}

type lifecycleReply struct {
	op     string
	id     uint32
	done   chan struct{}
	result error
	reaped bool
}

func (p *lifecycleReply) Submitted() bool       { return true }
func (p *lifecycleReply) Operation() string     { return p.op }
func (p *lifecycleReply) DeviceID() uint32      { return p.id }
func (p *lifecycleReply) Error() string         { return p.op + " pending" }
func (p *lifecycleReply) Unwrap() error         { return context.DeadlineExceeded }
func (p *lifecycleReply) Done() <-chan struct{} { return p.done }
func (p *lifecycleReply) Result() error {
	select {
	case <-p.done:
		return p.result
	default:
		return nil
	}
}
func (p *lifecycleReply) Reaped() bool {
	select {
	case <-p.done:
		return p.reaped
	default:
		return false
	}
}
func (p *lifecycleReply) finish(err error, reaped bool) {
	p.result, p.reaped = err, reaped
	close(p.done)
}

type lifecyclePeer struct {
	l       *lifecycleLedger
	pending *lifecycleReply
}

func (l *lifecycleLedger) controller() (lifecycleController, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.controllers++
	l.rings++
	return &lifecyclePeer{l: l}, nil
}
func (p *lifecyclePeer) StartDev(context.Context, uint32, int) error {
	p.l.starts++
	p.pending = p.l.startPending
	return p.l.startReply
}
func (p *lifecyclePeer) StopDev(context.Context, uint32) error           { p.l.stops++; return nil }
func (p *lifecyclePeer) TryStopDev(ctx context.Context, id uint32) error { return p.StopDev(ctx, id) }
func (p *lifecyclePeer) DelDev(context.Context, uint32) error {
	p.l.deletes++
	p.pending = p.l.deletePending
	return p.l.deleteReply
}
func (p *lifecyclePeer) Close() error {
	if p.pending == nil {
		p.l.mu.Lock()
		p.l.rings--
		p.l.mu.Unlock()
	} else {
		go func() { <-p.pending.Done(); p.l.mu.Lock(); p.l.rings--; p.l.mu.Unlock() }()
	}
	return nil
}

type fixtureQueue struct {
	l        *lifecycleLedger
	done     chan struct{}
	closed   bool
	startErr error
}

func (q *fixtureQueue) Start() error { return q.startErr }
func (q *fixtureQueue) Abandon() {
	select {
	case <-q.done:
	default:
		close(q.done)
	}
}
func (q *fixtureQueue) Wait(time.Duration) bool { return true }
func (q *fixtureQueue) Close() error {
	if q.closed {
		return errors.New("duplicate queue release")
	}
	q.closed = true
	q.l.owners--
	q.l.mappedBytes -= 4096
	return nil
}
func (q *fixtureQueue) Done() <-chan struct{} { return q.done }
func (q *fixtureQueue) Err() error            { return nil }
func (q *fixtureQueue) SetCapacity(int64)     {}

var fixtureStartQueues func(*Device) error

func newLifecycleFixture(t *testing.T, pendingStart bool) (*Device, *lifecycleLedger) {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "char")
	if err != nil {
		t.Fatal(err)
	}
	fd, err := syscall.Dup(int(f.Fd()))
	_ = f.Close()
	if err != nil {
		t.Fatal(err)
	}
	l := &lifecycleLedger{fd: fd, failQueue: -1}
	d := &Device{ID: 7, state: DeviceStateCreated, charFd: -1, queues: 3, done: make(chan struct{}), options: &Options{StopTimeout: time.Millisecond}}
	if pendingStart {
		l.startPending = &lifecycleReply{op: "START_DEV", id: 7, done: make(chan struct{})}
		l.startReply = l.startPending
	}
	orig := createLifecycleController
	origStart := fixtureStartQueues
	createLifecycleController = l.controller
	fixtureStartQueues = func(d *Device) error {
		d.charFd = l.fd
		return d.startQueueOwners(func(i int) (deviceQueue, error) {
			q := &fixtureQueue{l: l, done: make(chan struct{})}
			if i == l.failQueue {
				q.startErr = syscall.ENOMEM
			}
			l.owners++
			l.mappedBytes += 4096
			l.queues = append(l.queues, q)
			return q, nil
		})
	}
	installLifecyclePlatformFixture(t, d, l)
	t.Cleanup(func() {
		createLifecycleController = orig
		fixtureStartQueues = origStart
		if d.charFd >= 0 {
			_ = syscall.Close(d.charFd)
		} else if len(l.queues) == 0 {
			_ = syscall.Close(l.fd)
		}
		for _, p := range []*lifecycleReply{l.startPending, l.deletePending} {
			if p != nil {
				select {
				case <-p.done:
				default:
					p.finish(syscall.EINTR, true)
				}
			}
		}
	})
	return d, l
}
func assertStartOwned(t *testing.T, d *Device, l *lifecycleLedger) {
	t.Helper()
	if d.charFd != l.fd || l.owners != 3 || l.mappedBytes != 12288 || l.starts != 1 || l.stops != 0 || l.deletes != 0 {
		t.Fatalf("START ownership lost: fd=%d owners=%d bytes=%d start/stop/delete=%d/%d/%d", d.charFd, l.owners, l.mappedBytes, l.starts, l.stops, l.deletes)
	}
	if err := syscall.Fstat(l.fd, &syscall.Stat_t{}); err != nil {
		t.Fatal(err)
	}
}
func TestLifecyclePendingStartRetainsQueueOwnership(t *testing.T) {
	d, l := newLifecycleFixture(t, true)
	if err := d.Start(context.Background()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	assertStartOwned(t, d, l)
}

func TestLifecyclePendingStartReconcilesWithoutDuplicate(t *testing.T) {
	for _, action := range []string{"Start", "Stop", "Close"} {
		t.Run(action, func(t *testing.T) {
			d, l := newLifecycleFixture(t, true)
			_ = d.Start(context.Background())
			for _, call := range []func() error{func() error { return d.Start(context.Background()) }, d.Stop, d.Close} {
				if err := call(); !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("lost pending START: %v", err)
				}
				assertStartOwned(t, d, l)
			}
			l.startPending.finish(nil, true)
			var err error
			switch action {
			case "Start":
				err = d.Start(context.Background())
			case "Stop":
				err = d.Stop()
			case "Close":
				err = d.Close()
			}
			if err != nil || l.starts != 1 {
				t.Fatalf("reconciliation %s: %v starts=%d", action, err, l.starts)
			}
			if action == "Start" && d.State() != DeviceStateRunning {
				t.Fatal("late START not adopted")
			}
			if err = d.Close(); err != nil {
				t.Fatal(err)
			}
			if err = d.Close(); err != nil || l.stops != 1 || l.deletes != 1 || l.owners != 0 || l.mappedBytes != 0 || d.charFd != -1 {
				t.Fatalf("cleanup: %v ledger=%+v", err, l)
			}
		})
	}
}
func TestLifecyclePendingStartFinalFailureAllowsCleanup(t *testing.T) {
	for _, result := range []error{syscall.EINVAL, errors.Join(syscall.EINTR, context.DeadlineExceeded)} {
		t.Run(result.Error(), func(t *testing.T) {
			d, l := newLifecycleFixture(t, true)
			_ = d.Start(context.Background())
			assertStartOwned(t, d, l)
			l.startPending.finish(result, true)
			if err := d.Start(context.Background()); !errors.Is(err, result) {
				t.Fatal(err)
			}
			if err := d.Start(context.Background()); !errors.Is(err, result) || l.starts != 1 {
				t.Fatalf("repeated failed START: %v", err)
			}
			if l.owners != 0 || l.mappedBytes != 0 || d.charFd != -1 {
				t.Fatal("failed START retained releasable owners")
			}
			if err := d.Close(); err != nil || l.stops != 0 || l.deletes != 1 {
				t.Fatalf("failed START cleanup: %v", err)
			}
		})
	}
}
func TestLifecyclePendingStartUnknownTransportRetainsOwners(t *testing.T) {
	d, l := newLifecycleFixture(t, true)
	_ = d.Start(context.Background())
	l.startPending.finish(syscall.EIO, false)
	for _, call := range []func() error{d.Stop, d.Close, func() error { return d.Start(context.Background()) }} {
		if err := call(); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
		assertStartOwned(t, d, l)
	}
}

func TestLifecycleStartupKeepsHandleWhenCleanupPending(t *testing.T) {
	d, l := newLifecycleFixture(t, true)
	got, err := startCreatedDevice(context.Background(), d)
	if got != d || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("startup lost handle: device=%p error=%v", got, err)
	}
	assertStartOwned(t, d, l)
	l.startPending.finish(nil, true)
	if err := got.Close(); err != nil || l.starts != 1 || l.stops != 1 || l.deletes != 1 {
		t.Fatalf("startup cleanup retry: %v", err)
	}
}

func TestLifecyclePendingDeleteNeverResubmits(t *testing.T) {
	d, l := newLifecycleFixture(t, false)
	if err := d.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	l.deletePending = &lifecycleReply{op: "DEL_DEV", id: 7, done: make(chan struct{})}
	l.deleteReply = l.deletePending
	if err := d.Close(); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if err := d.Close(); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
		if l.deletes != 1 || d.State() == DeviceStateClosed {
			t.Fatalf("pending DELETE resubmitted or forgot identity: deletes=%d state=%s", l.deletes, d.State())
		}
	}
}

func TestLifecyclePendingDeleteLateSuccessClosesExactlyOnce(t *testing.T) {
	d, l := newLifecycleFixture(t, false)
	if err := d.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	l.deletePending = &lifecycleReply{op: "DEL_DEV", id: 7, done: make(chan struct{})}
	l.deleteReply = l.deletePending
	if err := d.Close(); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if l.owners != 0 || l.mappedBytes != 0 || d.charFd != -1 {
		t.Fatal("DELETE preceded queue cleanup")
	}
	l.deletePending.finish(nil, true)
	if err := d.Stop(); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Stop must direct DELETE reconciliation to Close: %v", err)
	}
	if err := d.Start(context.Background()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil || l.deletes != 1 || l.starts != 1 || l.stops != 1 || d.State() != DeviceStateClosed {
		t.Fatalf("DELETE repeated: %v", err)
	}
}
func TestLifecyclePendingDeleteFinalFailureQuarantinesIdentity(t *testing.T) {
	for _, result := range []error{syscall.EIO, errors.Join(syscall.EINTR, context.DeadlineExceeded)} {
		t.Run(result.Error(), func(t *testing.T) {
			d, l := newLifecycleFixture(t, false)
			l.deletePending = &lifecycleReply{op: "DEL_DEV", id: 7, done: make(chan struct{})}
			l.deleteReply = l.deletePending
			_ = d.Close()
			l.deletePending.finish(result, true)
			for _, call := range []func() error{d.Close, d.Close, d.Stop, func() error { return d.Start(context.Background()) }} {
				if err := call(); !errors.Is(err, ErrDeleteOutcomeUnknown) || !errors.Is(err, result) {
					t.Fatalf("lost DELETE final failure: %v", err)
				}
			}
			if l.deletes != 1 || l.starts != 0 || l.stops != 0 {
				t.Fatal("submitted a command against quarantined identity")
			}
		})
	}
}
func TestLifecyclePendingDeleteUnreapedFailureStaysPending(t *testing.T) {
	d, l := newLifecycleFixture(t, false)
	l.deletePending = &lifecycleReply{op: "DEL_DEV", id: 7, done: make(chan struct{})}
	l.deleteReply = l.deletePending
	_ = d.Close()
	l.deletePending.finish(syscall.EIO, false)
	for i := 0; i < 3; i++ {
		if err := d.Close(); !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrDeleteOutcomeUnknown) {
			t.Fatal(err)
		}
	}
	if l.deletes != 1 || d.State() == DeviceStateClosed {
		t.Fatal("unreaped DELETE was treated as complete")
	}
}
