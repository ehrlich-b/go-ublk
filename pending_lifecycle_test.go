package ublk

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/ehrlich-b/go-ublk/internal/completion"
)

// lifecycleLedger counts independent control submissions and modeled queue
// mappings. The char descriptor is real; no ublk device or io_uring is opened.
type lifecycleLedger struct {
	mu                                         sync.Mutex
	starts, stops, deletes, controllers, rings int
	owners, mappedBytes, controlBytes          int
	fd                                         int
	startReply, stopReply, deleteReply         error
	startPending, stopPending, deletePending   *lifecycleReply
	failQueue, failCreateQueue, holdQueue      int
	failOpen                                   bool
	queues                                     []*fixtureQueue
}

type lifecycleReply struct {
	op      string
	id      uint32
	done    chan struct{}
	result  error
	cause   error
	reaped  bool
	retired chan struct{}
}

func (p *lifecycleReply) Submitted() bool   { return true }
func (p *lifecycleReply) Operation() string { return p.op }
func (p *lifecycleReply) DeviceID() uint32  { return p.id }
func (p *lifecycleReply) Error() string     { return p.op + " pending" }
func (p *lifecycleReply) Unwrap() error {
	if p.cause != nil {
		return p.cause
	}
	return context.DeadlineExceeded
}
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
	l.controlBytes += 8192
	return &lifecyclePeer{l: l}, nil
}
func (p *lifecyclePeer) StartDev(context.Context, uint32, int) error {
	if completion.ControlSubmitted(p.l.startReply, "START_DEV", 7) {
		p.l.starts++
	}
	p.pending = p.l.startPending
	return p.l.startReply
}
func (p *lifecyclePeer) StopDev(context.Context, uint32) error {
	p.l.stops++
	p.pending = p.l.stopPending
	return p.l.stopReply
}
func (p *lifecyclePeer) TryStopDev(ctx context.Context, id uint32) error { return p.StopDev(ctx, id) }
func (p *lifecyclePeer) DelDev(context.Context, uint32) error {
	if completion.ControlSubmitted(p.l.deleteReply, "DEL_DEV", 7) {
		p.l.deletes++
	}
	p.pending = p.l.deletePending
	return p.l.deleteReply
}
func (p *lifecyclePeer) Close() error {
	if p.pending == nil {
		p.l.mu.Lock()
		p.l.rings--
		p.l.controlBytes -= 8192
		p.l.mu.Unlock()
	} else {
		p.pending.retired = make(chan struct{})
		go func() {
			<-p.pending.Done()
			p.l.mu.Lock()
			p.l.rings--
			if p.pending.Reaped() {
				p.l.controlBytes -= 8192
			}
			p.l.mu.Unlock()
			close(p.pending.retired)
		}()
	}
	return nil
}

type fixtureQueue struct {
	l        *lifecycleLedger
	done     chan struct{}
	closed   bool
	startErr error
	hold     bool
}

func (q *fixtureQueue) Start() error { return q.startErr }
func (q *fixtureQueue) Abandon() {
	if q.hold {
		return
	}
	select {
	case <-q.done:
	default:
		close(q.done)
	}
}
func (q *fixtureQueue) Wait(time.Duration) bool { return !q.hold }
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
	l := &lifecycleLedger{fd: fd, failQueue: -1, failCreateQueue: -1, holdQueue: -1}
	d := &Device{ID: 7, state: DeviceStateCreated, charFd: -1, queues: 3, done: make(chan struct{}), options: &Options{StopTimeout: time.Millisecond}}
	if pendingStart {
		l.startPending = &lifecycleReply{op: "START_DEV", id: 7, done: make(chan struct{})}
		l.startReply = l.startPending
	}
	orig := createLifecycleController
	origStart := fixtureStartQueues
	createLifecycleController = l.controller
	fixtureStartQueues = func(d *Device) error {
		if l.failOpen {
			return syscall.EACCES
		}
		d.charFd = l.fd
		return d.startQueueOwners(l.newQueue)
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
		for _, p := range []*lifecycleReply{l.startPending, l.stopPending, l.deletePending} {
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
func (l *lifecycleLedger) newQueue(i int) (deviceQueue, error) {
	if i == l.failCreateQueue {
		return nil, syscall.ENOMEM
	}
	q := &fixtureQueue{l: l, done: make(chan struct{}), hold: i == l.holdQueue}
	if i == l.failQueue {
		q.startErr = syscall.ENOMEM
	}
	l.owners++
	l.mappedBytes += 4096
	l.queues = append(l.queues, q)
	return q, nil
}

func (p *lifecycleReply) awaitRetirement(t *testing.T) {
	t.Helper()
	if p.retired == nil {
		return
	}
	select {
	case <-p.retired:
	case <-time.After(time.Second):
		t.Fatal("fake control storage did not retire")
	}
}

func (l *lifecycleLedger) checkControlStorage(t *testing.T, rings, bytes int) {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.rings != rings || l.controlBytes != bytes {
		t.Fatalf("control storage rings/bytes=%d/%d; want %d/%d", l.rings, l.controlBytes, rings, bytes)
	}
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

type beforeSubmissionReply struct {
	op    string
	cause error
}

func (p *beforeSubmissionReply) Error() string     { return p.cause.Error() }
func (p *beforeSubmissionReply) Unwrap() error     { return p.cause }
func (p *beforeSubmissionReply) Submitted() bool   { return false }
func (p *beforeSubmissionReply) Operation() string { return p.op }
func (p *beforeSubmissionReply) DeviceID() uint32  { return 7 }

func TestLifecyclePartialQueueSetupCountsEveryOwner(t *testing.T) {
	for _, creation := range []bool{false, true} {
		for index := 0; index < 3; index++ {
			t.Run(fmt.Sprintf("create=%v/queue=%d", creation, index), func(t *testing.T) {
				d, l := newLifecycleFixture(t, false)
				if creation {
					l.failCreateQueue = index
				} else {
					l.failQueue = index
				}
				if err := d.Start(context.Background()); !errors.Is(err, syscall.ENOMEM) {
					t.Fatal(err)
				}
				acquired := index + 1
				if creation {
					acquired = index
				}
				if len(l.queues) != acquired || l.owners != 0 || l.mappedBytes != 0 || l.starts != 0 || d.charFd != -1 {
					t.Fatalf("partial setup ledger: acquired=%d expected=%d owners=%d bytes=%d starts=%d fd=%d", len(l.queues), acquired, l.owners, l.mappedBytes, l.starts, d.charFd)
				}
				l.checkControlStorage(t, 0, 0)
				if err := d.Close(); err != nil || l.deletes != 1 {
					t.Fatalf("partial setup cleanup: %v", err)
				}
			})
		}
	}
}
func TestLifecycleHeldQueuePreventsDeleteAndDuplicateRelease(t *testing.T) {
	d, l := newLifecycleFixture(t, false)
	l.holdQueue, l.failQueue = 0, 1
	if err := d.Start(context.Background()); !errors.Is(err, syscall.ENOMEM) {
		t.Fatal(err)
	}
	if l.owners != 1 || l.mappedBytes != 4096 || len(d.runners) != 1 || d.charFd != l.fd {
		t.Fatal("lost held queue ownership")
	}
	if err := d.Close(); err == nil || l.deletes != 0 || l.owners != 1 {
		t.Fatal("DELETE while queue owner still active")
	}
	l.queues[0].hold = false
	if err := d.Close(); err != nil || l.owners != 0 || l.mappedBytes != 0 || l.deletes != 1 || d.charFd != -1 {
		t.Fatalf("retained owner cleanup: %v", err)
	}
}
func TestLifecycleErrorsBeforeSubmissionReleaseResources(t *testing.T) {
	for _, mode := range []string{"controller", "open", "probe"} {
		t.Run(mode, func(t *testing.T) {
			d, l := newLifecycleFixture(t, false)
			switch mode {
			case "controller":
				createLifecycleController = func() (lifecycleController, error) { return nil, syscall.EACCES }
			case "open":
				l.failOpen = true
			case "probe":
				l.startReply = &beforeSubmissionReply{op: "START_DEV", cause: syscall.EACCES}
			}
			if err := d.Start(context.Background()); !errors.Is(err, syscall.EACCES) {
				t.Fatal(err)
			}
			if l.starts != 0 || l.owners != 0 || l.mappedBytes != 0 || d.charFd != -1 {
				t.Fatal("pre-submission error acquired pending START ownership")
			}
			l.checkControlStorage(t, 0, 0)
		})
	}
}
func TestLifecycleDeleteBeforeSubmissionAllowsRetry(t *testing.T) {
	d, l := newLifecycleFixture(t, false)
	l.deleteReply = &beforeSubmissionReply{op: "DEL_DEV", cause: syscall.EACCES}
	if err := d.Close(); !errors.Is(err, syscall.EACCES) || errors.Is(err, ErrDeleteOutcomeUnknown) {
		t.Fatal(err)
	}
	l.deleteReply = nil
	if err := d.Close(); err != nil || l.deletes != 1 {
		t.Fatalf("DELETE pre-submission retry: %v count=%d", err, l.deletes)
	}
	l.checkControlStorage(t, 0, 0)
}
func TestLifecycleSubmittedDeleteFailureDoesNotRetry(t *testing.T) {
	d, l := newLifecycleFixture(t, false)
	l.deleteReply = errors.Join(syscall.EINTR, context.DeadlineExceeded)
	for _, call := range []func() error{d.Close, d.Close, d.Stop} {
		if err := call(); !errors.Is(err, ErrDeleteOutcomeUnknown) || !errors.Is(err, syscall.EINTR) || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
	}
	if l.deletes != 1 {
		t.Fatal("reaped DELETE cancellation was resubmitted")
	}
}
func TestLifecycleSafeStopAfterLateStartKeepsBusyDevice(t *testing.T) {
	d, l := newLifecycleFixture(t, true)
	d.params.SafeStop = true
	_ = d.Start(context.Background())
	l.startPending.finish(nil, true)
	l.stopReply = syscall.EBUSY
	if err := d.Close(); !errors.Is(err, ErrDeviceBusy) {
		t.Fatal(err)
	}
	if d.State() != DeviceStateRunning || l.owners != 3 || l.mappedBytes != 12288 || d.charFd != l.fd || l.deletes != 0 {
		t.Fatal("busy late-start device released")
	}
	l.stopReply = nil
	if err := d.Close(); err != nil || l.starts != 1 || l.stops != 2 || l.deletes != 1 {
		t.Fatalf("safe stop retry: %v", err)
	}
}
func TestLifecycleControlTeardownRetainsSubmittedStorage(t *testing.T) {
	for _, reaped := range []bool{false, true} {
		t.Run(fmt.Sprintf("reaped=%v", reaped), func(t *testing.T) {
			d, l := newLifecycleFixture(t, true)
			_ = d.Start(context.Background())
			l.checkControlStorage(t, 1, 8192)
			l.startPending.finish(nil, reaped)
			l.startPending.awaitRetirement(t)
			bytes := 8192
			if reaped {
				bytes = 0
			}
			l.checkControlStorage(t, 0, bytes)
			if reaped {
				if err := d.Close(); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := d.Close(); err == nil {
					t.Fatal("unknown START cleaned up")
				}
				assertStartOwned(t, d, l)
			}
		})
	}
}

func TestLifecyclePendingProbeDoesNotOwnStartResources(t *testing.T) {
	d, l := newLifecycleFixture(t, true)
	l.startPending.op = "GET_DEV_INFO"
	if err := d.Start(context.Background()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if l.starts != 0 || l.owners != 0 || l.mappedBytes != 0 || d.charFd != -1 {
		t.Fatal("permission probe was treated as submitted START")
	}
	l.startPending.finish(nil, true)
	l.startPending.awaitRetirement(t)
	l.checkControlStorage(t, 0, 0)
	if err := d.Close(); err != nil || l.deletes != 1 {
		t.Fatal(err)
	}
}
func TestLifecycleRepeatedStopPreservesStartFailure(t *testing.T) {
	d, l := newLifecycleFixture(t, true)
	_ = d.Start(context.Background())
	l.startPending.finish(syscall.EIO, true)
	for i := 0; i < 3; i++ {
		if err := d.Stop(); !errors.Is(err, syscall.EIO) {
			t.Fatal(err)
		}
	}
	if l.stops != 0 {
		t.Fatal("STOP after failed START")
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
}
func TestLifecycleLateSafeStopBusyPreservesTypedError(t *testing.T) {
	d, l := newLifecycleFixture(t, false)
	d.params.SafeStop = true
	if err := d.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	l.stopPending = &lifecycleReply{op: "TRY_STOP_DEV", id: 7, done: make(chan struct{})}
	l.stopReply = l.stopPending
	if err := d.Stop(); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	l.stopPending.finish(syscall.EBUSY, true)
	if err := d.Close(); !errors.Is(err, ErrDeviceBusy) || !errors.Is(err, syscall.EBUSY) {
		t.Fatalf("late busy error: %v", err)
	}
	if l.stops != 1 || l.deletes != 0 || l.owners != 3 || d.charFd != l.fd {
		t.Fatal("late refusal freed live device")
	}
	l.stopPending, l.stopReply = nil, nil
	if err := d.Close(); err != nil || l.stops != 2 || l.deletes != 1 {
		t.Fatalf("late refusal retry: %v", err)
	}
}

func TestLifecycleLateStartFailureKeepsHeldOwner(t *testing.T) {
	d, l := newLifecycleFixture(t, true)
	l.holdQueue = 1
	_ = d.Start(context.Background())
	l.startPending.finish(syscall.EIO, true)
	if err := d.Close(); !errors.Is(err, syscall.EIO) {
		t.Fatal(err)
	}
	if l.owners != 1 || l.mappedBytes != 4096 || d.charFd != l.fd || l.deletes != 0 {
		t.Fatal("late START failure released a held owner")
	}
	l.queues[1].hold = false
	if err := d.Close(); err != nil || l.starts != 1 || l.stops != 0 || l.deletes != 1 || l.owners != 0 || d.charFd != -1 {
		t.Fatalf("held late-failure cleanup: %v", err)
	}
}
func TestLifecycleLateStartFlowsThroughPendingStop(t *testing.T) {
	d, l := newLifecycleFixture(t, true)
	_ = d.Start(context.Background())
	l.startPending.finish(nil, true)
	l.stopPending = &lifecycleReply{op: "STOP_DEV", id: 7, done: make(chan struct{})}
	l.stopReply = l.stopPending
	for i := 0; i < 3; i++ {
		if err := d.Close(); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
		if l.starts != 1 || l.stops != 1 || l.deletes != 0 || l.owners != 3 || l.mappedBytes != 12288 || d.charFd != l.fd {
			t.Fatal("late START did not preserve pending STOP ownership")
		}
	}
	l.stopPending.finish(nil, true)
	if err := d.Close(); err != nil || l.starts != 1 || l.stops != 1 || l.deletes != 1 || l.owners != 0 {
		t.Fatalf("late START/STOP cleanup: %v", err)
	}
}
func TestLifecyclePendingStartAndDeleteGuardOtherMutations(t *testing.T) {
	for _, operation := range []string{"START_DEV", "DEL_DEV"} {
		t.Run(operation, func(t *testing.T) {
			d, l := newLifecycleFixture(t, operation == "START_DEV")
			if operation == "START_DEV" {
				_ = d.Start(context.Background())
			} else {
				l.deletePending = &lifecycleReply{op: operation, id: 7, done: make(chan struct{})}
				l.deleteReply = l.deletePending
				_ = d.Close()
			}
			controllers := l.controllers
			for _, call := range []func() error{
				func() error { return d.Resize(4096) }, d.Detach,
				func() error { _, err := d.RegisterSharedMemory([]byte{1}, false); return err },
				func() error { return d.UnregisterSharedMemory(0) },
			} {
				if err := call(); !errors.Is(err, context.DeadlineExceeded) {
					t.Fatal(err)
				}
			}
			if l.controllers != controllers {
				t.Fatal("pending outcome opened a conflicting controller")
			}
		})
	}
}

func TestLifecycleSafeStopUnknownBusyIsPending(t *testing.T) {
	d, l := newLifecycleFixture(t, false)
	d.params.SafeStop = true
	if err := d.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	l.stopPending = &lifecycleReply{op: "TRY_STOP_DEV", id: 7, done: make(chan struct{}), cause: syscall.EBUSY}
	l.stopReply = l.stopPending
	if err := d.Stop(); !errors.Is(err, syscall.EBUSY) || errors.Is(err, ErrDeviceBusy) {
		t.Fatalf("unreaped transport EBUSY was treated as confirmed busy: %v", err)
	}
	for i := 0; i < 3; i++ {
		if err := d.Close(); !errors.Is(err, syscall.EBUSY) {
			t.Fatal(err)
		}
		if l.stops != 1 || l.deletes != 0 || l.owners != 3 || d.charFd != l.fd {
			t.Fatal("unknown safe STOP lost its receipt")
		}
	}
	l.stopPending.finish(nil, true)
	if err := d.Close(); err != nil || l.stops != 1 || l.deletes != 1 {
		t.Fatalf("unknown safe STOP late success: %v", err)
	}
}
