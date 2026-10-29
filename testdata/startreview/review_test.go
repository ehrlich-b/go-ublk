package ublk

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/ehrlich-b/go-ublk/internal/ctrl"
	"github.com/ehrlich-b/go-ublk/internal/queue"
	"github.com/ehrlich-b/go-ublk/internal/uapi"
	"github.com/ehrlich-b/go-ublk/internal/uring"
)

type reviewResult int32

func (r reviewResult) Value() int32     { return int32(r) }
func (r reviewResult) UserData() uint64 { return 0 }
func (r reviewResult) Error() error {
	if r < 0 {
		return syscall.Errno(-r)
	}
	return nil
}

type reviewLog struct {
	mu     sync.Mutex
	events []string
}

func (l *reviewLog) add(s string) { l.mu.Lock(); defer l.mu.Unlock(); l.events = append(l.events, s) }
func (l *reviewLog) count(s string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, e := range l.events {
		if e == s {
			n++
		}
	}
	return n
}
func (l *reviewLog) snapshot() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.events...)
}
func reviewOp(op uint32) string {
	switch op {
	case uapi.UBLK_U_CMD_START_DEV:
		return "START"
	case uapi.UBLK_U_CMD_STOP_DEV:
		return "STOP"
	case uapi.UBLK_U_CMD_TRY_STOP_DEV:
		return "TRY_STOP"
	case uapi.UBLK_U_CMD_DEL_DEV:
		return "DEL"
	case uapi.UBLK_U_CMD_GET_QUEUE_AFFINITY:
		return "AFFINITY"
	case uapi.UBLK_U_CMD_GET_DEV_INFO:
		return "INFO"
	}
	return fmt.Sprint(op)
}

type reviewRing struct {
	uring.Ring
	f *reviewFixture
}

func (r *reviewRing) SubmitCtrlCmd(op uint32, c *uapi.UblksrvCtrlCmd, _ uint64) (uring.Result, error) {
	return r.SubmitCtrlCmdContext(context.Background(), op, c, 0)
}
func (r *reviewRing) SubmitCtrlCmdContext(ctx context.Context, op uint32, _ *uapi.UblksrvCtrlCmd, _ uint64) (uring.Result, error) {
	f := r.f
	f.log.add(reviewOp(op))
	switch op {
	case uapi.UBLK_U_CMD_GET_DEV_INFO:
		if f.info != nil {
			return f.info(ctx)
		}
	case uapi.UBLK_U_CMD_GET_QUEUE_AFFINITY:
		if f.affinity != nil {
			return f.affinity(ctx)
		}
	case uapi.UBLK_U_CMD_START_DEV:
		if f.start != nil {
			return f.start(ctx)
		}
	case uapi.UBLK_U_CMD_STOP_DEV, uapi.UBLK_U_CMD_TRY_STOP_DEV:
		if ctx.Err() != nil {
			f.log.add("cleanup-cancelled")
		}
		if _, ok := ctx.Deadline(); !ok {
			f.log.add("cleanup-unbounded")
		}
		if f.stop != nil {
			return f.stop(ctx)
		}
		for _, q := range f.qs {
			q.finish()
		}
	}
	return reviewResult(0), nil
}
func (r *reviewRing) Close() error { r.f.log.add("ring-close"); return nil }

type reviewQueue struct {
	f                  *reviewFixture
	done               chan struct{}
	once               sync.Once
	startErr, closeErr error
}

func (q *reviewQueue) Start() error {
	q.f.log.add("FETCH")
	if q.f.queueStart != nil {
		q.f.queueStart()
	}
	return q.startErr
}
func (q *reviewQueue) finish()  { q.once.Do(func() { close(q.done) }) }
func (q *reviewQueue) Abandon() { q.f.log.add("ABANDON"); q.finish() }
func (q *reviewQueue) Wait(time.Duration) bool {
	select {
	case <-q.done:
		return true
	default:
		return false
	}
}
func (q *reviewQueue) Close() error          { q.f.log.add("FREE"); return q.closeErr }
func (q *reviewQueue) Done() <-chan struct{} { return q.done }
func (q *reviewQueue) Err() error            { return nil }

type reviewFixture struct {
	d                           *Device
	log                         *reviewLog
	qs                          []*reviewQueue
	affinity, start, stop, info func(context.Context) (uring.Result, error)
	queueStart                  func()
	queueErr, closeErr          error
}

func reviewNew(t *testing.T) *reviewFixture {
	t.Helper()
	f := &reviewFixture{log: &reviewLog{}}
	d := newDevice(707, DeviceParams{NumQueues: 1, QueueDepth: 2, LogicalBlockSize: 512, MaxIOSize: 4096}, &Options{StopTimeout: 20 * time.Millisecond}, 0)
	f.d = d
	file, err := os.CreateTemp(t.TempDir(), "ordinary-char")
	if err != nil {
		t.Fatal(err)
	}
	d.CharPath = file.Name()
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	newCtrl := func() *ctrl.Controller {
		return ctrl.ReviewController(&reviewRing{f: f}, func() { f.log.add("slot-free") })
	}
	d.startHooks = &startTestHooks{
		controller: func() (startController, error) { f.log.add("controller"); return newCtrl(), nil },
		affinity:   func() (affinityController, error) { return newCtrl(), nil },
		newQueue: func(cfg queue.QueueConfig) (deviceQueue, error) {
			f.log.add("ALLOC")
			if cfg.CharFd < 0 {
				t.Error("missing char fd")
			}
			q := &reviewQueue{f: f, done: make(chan struct{}), startErr: f.queueErr, closeErr: f.closeErr}
			f.qs = append(f.qs, q)
			return q, nil
		},
	}
	return f
}
func reviewWait(t *testing.T, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !fn() {
		if time.Now().After(deadline) {
			t.Fatal("barrier timed out")
		}
		time.Sleep(time.Millisecond)
	}
}
func reviewReceive(t *testing.T, ch <-chan error) error {
	t.Helper()
	select {
	case e := <-ch:
		return e
	case <-time.After(2 * time.Second):
		t.Fatal("Start did not return")
		return nil
	}
}
func reviewCounts(t *testing.T, f *reviewFixture, want map[string]int) {
	t.Helper()
	for e, n := range want {
		if got := f.log.count(e); got != n {
			t.Errorf("%s=%d want %d; ledger=%v", e, got, n, f.log.snapshot())
		}
	}
	t.Logf("ledger=%v", f.log.snapshot())
}
func reviewClose(t *testing.T, f *reviewFixture) {
	t.Helper()
	if e := f.d.Close(); e != nil {
		t.Fatal(e)
	}
	if e := f.d.Close(); e != nil {
		t.Fatal(e)
	}
}
func reviewNotRunning(t *testing.T, f *reviewFixture) {
	t.Helper()
	if f.d.IsRunning() {
		t.Fatal("cancelled startup reported running")
	}
}

func TestReviewPreCancelled(t *testing.T) {
	f := reviewNew(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if e := f.d.Start(ctx); !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
	reviewCounts(t, f, map[string]int{"controller": 0, "ALLOC": 0, "START": 0, "FREE": 0})
	reviewClose(t, f)
}
func TestReviewAffinityCancellation(t *testing.T) {
	for _, lateSuccess := range []bool{false, true} {
		t.Run(fmt.Sprint(lateSuccess), func(t *testing.T) {
			f := reviewNew(t)
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			defer once.Do(func() { close(release) })
			f.affinity = func(ctx context.Context) (uring.Result, error) {
				close(entered)
				if ctx.Done() == nil {
					f.log.add("uncancellable-affinity")
				}
				<-release
				if lateSuccess {
					return reviewResult(0), nil
				}
				return reviewResult(-int32(syscall.EINTR)), ctx.Err()
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			out := make(chan error, 1)
			go func() { out <- f.d.Start(ctx) }()
			<-entered
			cancel()
			// The real controller returns an InFlightError while the fake lower command
			// remains unresolved. Queue allocation must not follow that abandoned lookup.
			var e error
			returned := false
			select {
			case e = <-out:
				returned = true
			case <-time.After(200 * time.Millisecond):
			}
			once.Do(func() { close(release) })
			if !returned {
				e = reviewReceive(t, out)
				t.Error("affinity cancellation waited for artificial completion")
			}
			if !errors.Is(e, context.Canceled) {
				t.Error(e)
			}
			reviewCounts(t, f, map[string]int{"uncancellable-affinity": 0, "ALLOC": 0, "START": 0, "FREE": 0})
			reviewClose(t, f)
		})
	}
}
func TestReviewBeforeStart(t *testing.T) {
	f := reviewNew(t)
	ctx, cancel := context.WithCancel(context.Background())
	f.queueStart = cancel
	if e := f.d.Start(ctx); !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
	reviewNotRunning(t, f)
	reviewClose(t, f)
	reviewCounts(t, f, map[string]int{"ALLOC": 1, "FETCH": 1, "START": 0, "STOP": 0, "ABANDON": 1, "FREE": 1, "DEL": 1})
}
func TestReviewPendingStart(t *testing.T) {
	for _, result := range []int32{0, -int32(syscall.EINTR)} {
		t.Run(fmt.Sprint(result), func(t *testing.T) {
			f := reviewNew(t)
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			defer once.Do(func() { close(release) })
			f.start = func(context.Context) (uring.Result, error) {
				close(entered)
				<-release
				return reviewResult(result), nil
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			out := make(chan error, 1)
			go func() { out <- f.d.Start(ctx) }()
			<-entered
			cancel()
			e := reviewReceive(t, out)
			if !errors.Is(e, context.Canceled) {
				t.Fatal(e)
			}
			reviewNotRunning(t, f)
			if e := f.d.Close(); e == nil {
				t.Fatal("pending START Close succeeded")
			}
			reviewCounts(t, f, map[string]int{"START": 1, "STOP": 0, "ABANDON": 0, "FREE": 0, "DEL": 0})
			// Reject a second Start while the original command still owns the queues.
			if e := f.d.Start(context.Background()); e == nil {
				t.Fatal("pending START retried")
			}
			once.Do(func() { close(release) })
			reviewWait(t, func() bool { return f.log.count("FREE") == 1 })
			reviewClose(t, f)
			stops := 0
			if result == 0 {
				stops = 1
			}
			reviewCounts(t, f, map[string]int{"START": 1, "STOP": stops, "FREE": 1, "DEL": 1, "cleanup-cancelled": 0, "cleanup-unbounded": 0})
		})
	}
}
func TestReviewConcurrentSuccess(t *testing.T) {
	f := reviewNew(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.start = func(context.Context) (uring.Result, error) { cancel(); return reviewResult(0), nil }
	if e := f.d.Start(ctx); !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
	reviewNotRunning(t, f)
	reviewWait(t, func() bool { return f.log.count("FREE") == 1 })
	reviewClose(t, f)
	reviewCounts(t, f, map[string]int{"START": 1, "STOP": 1, "FREE": 1, "DEL": 1, "cleanup-cancelled": 0, "cleanup-unbounded": 0})
}
func TestReviewSafeStopBusy(t *testing.T) {
	f := reviewNew(t)
	f.d.params.SafeStop = true
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.start = func(context.Context) (uring.Result, error) { cancel(); return reviewResult(0), nil }
	// Return EBUSY; the opcode ledger makes an unsafe STOP visible.
	f.stop = func(context.Context) (uring.Result, error) { return reviewResult(-int32(syscall.EBUSY)), nil }
	e := f.d.Start(ctx)
	if !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
	// A concurrent real-controller completion can put this through resolveStart.
	reviewWait(t, func() bool { return f.log.count("TRY_STOP")+f.log.count("STOP") >= 1 })
	if e := f.d.Close(); !errors.Is(e, ErrDeviceBusy) {
		t.Errorf("busy Close=%v", e)
	}
	reviewCounts(t, f, map[string]int{"START": 1, "STOP": 0, "TRY_STOP": 2, "FREE": 0, "DEL": 0})
	f.d.mu.Lock()
	f.stop = nil
	f.d.mu.Unlock()
	for i := 0; i < 2; i++ {
		if e := f.d.Close(); !errors.Is(e, context.Canceled) || !errors.Is(e, ErrDeviceBusy) {
			t.Fatal(e)
		}
	}
	reviewCounts(t, f, map[string]int{"START": 1, "STOP": 0, "TRY_STOP": 3, "FREE": 1, "DEL": 1})
}
func TestReviewPendingSafeStop(t *testing.T) {
	f := reviewNew(t)
	f.d.params.SafeStop = true
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.start = func(context.Context) (uring.Result, error) { cancel(); return reviewResult(0), nil }
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	defer once.Do(func() { close(release) })
	f.stop = func(context.Context) (uring.Result, error) {
		close(entered)
		<-release
		for _, q := range f.qs {
			q.finish()
		}
		return reviewResult(0), nil
	}
	e := f.d.Start(ctx)
	if !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
	<-entered
	// Wait for STOP's private cleanup deadline to expire and publish its hold.
	reviewWait(t, func() bool { f.d.mu.Lock(); defer f.d.mu.Unlock(); return f.d.startHold })
	if e := f.d.Close(); e == nil {
		t.Fatal("pending TRY_STOP Close succeeded")
	}
	reviewCounts(t, f, map[string]int{"TRY_STOP": 1, "STOP": 0, "FREE": 0, "DEL": 0})
	once.Do(func() { close(release) })
	reviewWait(t, func() bool { return f.log.count("FREE") == 1 })
	reviewClose(t, f)
	reviewCounts(t, f, map[string]int{"TRY_STOP": 1, "STOP": 0, "FREE": 1, "DEL": 1})
}
func TestReviewCleanupFailureRetry(t *testing.T) {
	f := reviewNew(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.start = func(context.Context) (uring.Result, error) { cancel(); return reviewResult(0), nil }
	f.stop = func(context.Context) (uring.Result, error) { return reviewResult(-int32(syscall.EIO)), nil }
	if e := f.d.Start(ctx); !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
	reviewWait(t, func() bool { return f.log.count("STOP") >= 1 })
	if e := f.d.Close(); !errors.Is(e, syscall.EIO) {
		t.Fatal(e)
	}
	reviewCounts(t, f, map[string]int{"START": 1, "STOP": 2, "FREE": 0, "DEL": 0})
	f.d.mu.Lock()
	f.stop = nil
	f.d.mu.Unlock()
	for i := 0; i < 2; i++ {
		if e := f.d.Close(); !errors.Is(e, context.Canceled) || !errors.Is(e, syscall.EIO) {
			t.Fatal(e)
		}
	}
	reviewCounts(t, f, map[string]int{"START": 1, "STOP": 3, "FREE": 1, "DEL": 1})
}
func TestReviewNormalWatch(t *testing.T) {
	f := reviewNew(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.start = func(ctx context.Context) (uring.Result, error) {
		dl, ok := ctx.Deadline()
		if !ok || time.Until(dl) < 29*time.Second {
			t.Error("default startup deadline missing")
		}
		return reviewResult(0), nil
	}
	if e := f.d.Start(ctx); e != nil {
		t.Fatal(e)
	}
	if !f.d.IsRunning() {
		t.Fatal("not running")
	}
	select {
	case <-f.d.Done():
		t.Fatal("watch ended before caller cancellation")
	case <-time.After(10 * time.Millisecond):
	}
	reviewCounts(t, f, map[string]int{"START": 1, "STOP": 0, "FREE": 0})
	cancel()
	select {
	case <-f.d.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("watch did not stop")
	}
	reviewClose(t, f)
	reviewCounts(t, f, map[string]int{"START": 1, "STOP": 1, "FREE": 1, "DEL": 1})
}
func TestReviewStartupDeadline(t *testing.T) {
	f := reviewNew(t)
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	defer once.Do(func() { close(release) })
	f.start = func(context.Context) (uring.Result, error) {
		close(entered)
		<-release
		return reviewResult(-int32(syscall.EINTR)), nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	e := f.d.Start(ctx)
	if !errors.Is(e, context.DeadlineExceeded) {
		t.Fatal(e)
	}
	reviewNotRunning(t, f)
	if e := f.d.Close(); e == nil {
		t.Fatal("deadline abandoned command freed")
	}
	reviewCounts(t, f, map[string]int{"START": 1, "STOP": 0, "FREE": 0, "DEL": 0})
	once.Do(func() { close(release) })
	reviewWait(t, func() bool { return f.log.count("FREE") == 1 })
	reviewClose(t, f)
}
func TestReviewUnknownCompletion(t *testing.T) {
	f := reviewNew(t)
	f.start = func(context.Context) (uring.Result, error) { return nil, uring.ErrCtrlTimeout }
	if e := f.d.Start(context.Background()); !errors.Is(e, uring.ErrCtrlTimeout) {
		t.Fatal(e)
	}
	if e := f.d.Close(); e == nil {
		t.Fatal("unknown completion Close succeeded")
	}
	reviewNotRunning(t, f)
	reviewCounts(t, f, map[string]int{"START": 1, "STOP": 0, "FREE": 0, "DEL": 0})
	// This intentionally unknown synthetic command has no real owner. Remove
	// only its test bookkeeping entry; never simulate a successful cleanup.
	startHolds.Lock()
	delete(startHolds.devices, f.d)
	startHolds.Unlock()
	syscall.Close(f.d.charFd)
}
func TestReviewQueueCleanupErrorVisible(t *testing.T) {
	f := reviewNew(t)
	primary := errors.New("injected FETCH failure")
	cleanup := errors.New("injected unmap failure")
	f.queueErr = primary
	f.closeErr = cleanup
	e := f.d.Start(context.Background())
	t.Logf("Start=%v; cleanup observable=%v", e, errors.Is(e, cleanup))
	if !errors.Is(e, primary) {
		t.Error("lost primary queue error")
	}
	if !errors.Is(e, cleanup) {
		t.Error("startup hides queue cleanup failure")
	}
	if e := f.d.Close(); !errors.Is(e, primary) || !errors.Is(e, cleanup) {
		t.Fatal(e)
	}
	reviewCounts(t, f, map[string]int{"START": 0, "FREE": 1, "DEL": 1})
}

func (l *reviewLog) Printf(format string, args ...interface{}) { l.add(fmt.Sprintf(format, args...)) }
func (l *reviewLog) contains(fragment string) bool {
	for _, e := range l.snapshot() {
		if strings.Contains(e, fragment) {
			return true
		}
	}
	return false
}
func TestReviewLateCleanupErrorVisible(t *testing.T) {
	for _, success := range []bool{false, true} {
		t.Run(fmt.Sprint(success), func(t *testing.T) {
			f := reviewNew(t)
			f.d.options.Logger = f.log
			cleanup := errors.New("injected late unmap failure")
			f.closeErr = cleanup
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			defer once.Do(func() { close(release) })
			f.start = func(context.Context) (uring.Result, error) {
				close(entered)
				<-release
				if success {
					return reviewResult(0), nil
				}
				return reviewResult(-int32(syscall.EINTR)), nil
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			out := make(chan error, 1)
			go func() { out <- f.d.Start(ctx) }()
			<-entered
			cancel()
			initial := reviewReceive(t, out)
			if !errors.Is(initial, context.Canceled) {
				t.Fatal(initial)
			}
			once.Do(func() { close(release) })
			reviewWait(t, func() bool { return f.log.count("FREE") == 1 })
			final := f.d.Close()
			t.Logf("Start=%v; Close=%v; late cleanup diagnostic=%v", initial, final, f.log.contains(cleanup.Error()))
			if !errors.Is(final, cleanup) && !f.log.contains(cleanup.Error()) {
				t.Error("late cleanup failure was neither returned nor logged")
			}
			reviewCounts(t, f, map[string]int{"START": 1, "FREE": 1, "DEL": 1})
		})
	}
}
func TestReviewQueueStillInUseRetry(t *testing.T) {
	f := reviewNew(t)
	ctx, cancel := context.WithCancel(context.Background())
	f.queueStart = cancel
	f.closeErr = queue.ErrStillInUse
	e := f.d.Start(ctx)
	if !errors.Is(e, context.Canceled) || !errors.Is(e, queue.ErrStillInUse) {
		t.Fatal(e)
	}
	if e := f.d.Close(); !errors.Is(e, queue.ErrStillInUse) {
		t.Fatal(e)
	}
	reviewCounts(t, f, map[string]int{"START": 0, "FREE": 2, "DEL": 0})
	f.d.mu.Lock()
	f.qs[0].closeErr = nil
	f.d.mu.Unlock()
	for i := 0; i < 2; i++ {
		if e := f.d.Close(); !errors.Is(e, context.Canceled) || !errors.Is(e, queue.ErrStillInUse) {
			t.Fatal(e)
		}
	}
	reviewCounts(t, f, map[string]int{"START": 0, "FREE": 3, "DEL": 1})
}
func TestReviewAffinityAfterQueue(t *testing.T) {
	f := reviewNew(t)
	f.d.queues = 2
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.affinity = func(context.Context) (uring.Result, error) {
		if f.log.count("ALLOC") == 1 {
			cancel()
		}
		return reviewResult(0), nil
	}
	if e := f.d.Start(ctx); !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
	reviewClose(t, f)
	reviewCounts(t, f, map[string]int{"AFFINITY": 2, "ALLOC": 1, "FETCH": 1, "ABANDON": 1, "START": 0, "FREE": 1, "DEL": 1})
}

func TestReviewPendingPrivilegeProbe(t *testing.T) {
	f := reviewNew(t)
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	defer once.Do(func() { close(release) })
	f.info = func(context.Context) (uring.Result, error) {
		if f.log.count("ALLOC") > 0 {
			close(entered)
			<-release
		}
		return reviewResult(0), nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := make(chan error, 1)
	go func() { out <- f.d.Start(ctx) }()
	<-entered
	cancel()
	if e := reviewReceive(t, out); !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
	reviewNotRunning(t, f)
	reviewCounts(t, f, map[string]int{"START": 0, "STOP": 0, "ABANDON": 1, "FREE": 1})
	f.d.mu.Lock()
	held := f.d.startHold
	f.d.mu.Unlock()
	if held {
		t.Error("pending privilege probe misclassified as submitted START")
	}
	once.Do(func() { close(release) })
	f.d.mu.Lock()
	f.info = nil
	f.d.mu.Unlock()
	reviewClose(t, f)
}

func (l *reviewLog) Debugf(format string, args ...interface{}) { l.Printf(format, args...) }

func TestReviewLateStopCleanupErrorVisible(t *testing.T) {
	f := reviewNew(t)
	f.d.options.Logger = f.log
	f.d.params.SafeStop = true
	cleanup := errors.New("injected late stop unmap failure")
	f.closeErr = cleanup
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.start = func(context.Context) (uring.Result, error) { cancel(); return reviewResult(0), nil }
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	defer once.Do(func() { close(release) })
	f.stop = func(context.Context) (uring.Result, error) {
		close(entered)
		<-release
		for _, q := range f.qs {
			q.finish()
		}
		return reviewResult(0), nil
	}
	initial := f.d.Start(ctx)
	if !errors.Is(initial, context.Canceled) {
		t.Fatal(initial)
	}
	<-entered
	reviewWait(t, func() bool { f.d.mu.Lock(); defer f.d.mu.Unlock(); return f.d.startHold })
	if e := f.d.Close(); e == nil {
		t.Fatal("pending TRY_STOP reported cleanup success")
	}
	once.Do(func() { close(release) })
	reviewWait(t, func() bool { return f.log.count("FREE") == 1 })
	final := f.d.Close()
	t.Logf("Start=%v; Close=%v; late stop cleanup diagnostic=%v", initial, final, f.log.contains(cleanup.Error()))
	if !errors.Is(final, cleanup) && !f.log.contains(cleanup.Error()) {
		t.Error("late STOP cleanup failure was neither returned nor logged")
	}
	reviewCounts(t, f, map[string]int{"START": 1, "STOP": 0, "TRY_STOP": 1, "FREE": 1, "DEL": 1})
}
