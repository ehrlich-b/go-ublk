package ublk

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/ehrlich-b/go-ublk/internal/ctrl"
	"github.com/ehrlich-b/go-ublk/internal/queue"
	"github.com/ehrlich-b/go-ublk/internal/uring"
)

type startLedger struct {
	mu     sync.Mutex
	events []string
}

func (l *startLedger) add(s string) { l.mu.Lock(); defer l.mu.Unlock(); l.events = append(l.events, s) }
func (l *startLedger) snapshot() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.events...)
}
func (l *startLedger) count(s string) int {
	n := 0
	for _, e := range l.snapshot() {
		if e == s {
			n++
		}
	}
	return n
}

type fixtureQueue struct {
	l        *startLedger
	done     chan struct{}
	once     sync.Once
	closeErr error
}

func (q *fixtureQueue) Start() error { q.l.add("queue-start"); return nil }
func (q *fixtureQueue) Abandon()     { q.l.add("abandon"); q.once.Do(func() { close(q.done) }) }
func (q *fixtureQueue) Wait(t time.Duration) bool {
	select {
	case <-q.done:
		return true
	case <-time.After(t):
		return false
	}
}
func (q *fixtureQueue) Close() error          { q.l.add("queue-close"); return q.closeErr }
func (q *fixtureQueue) Done() <-chan struct{} { return q.done }
func (q *fixtureQueue) Err() error            { return nil }

type fixturePending struct {
	done   chan struct{}
	result error
	cause  error
}

func (p *fixturePending) Error() string         { return "pending: " + p.cause.Error() }
func (p *fixturePending) Unwrap() error         { return p.cause }
func (p *fixturePending) Done() <-chan struct{} { return p.done }
func (p *fixturePending) Result() error         { return p.result }
func (p *fixturePending) complete(err error)    { p.result = err; close(p.done) }

type fixtureControl struct {
	l     *startLedger
	q     *fixtureQueue
	start func(context.Context) error
	stop  func(context.Context) error
}

func (c *fixtureControl) StartDev(ctx context.Context, _ uint32, _ int) error {
	c.l.add("start")
	return c.start(ctx)
}
func (c *fixtureControl) StopDev(ctx context.Context, _ uint32) error {
	c.l.add("stop")
	if c.stop != nil {
		if err := c.stop(ctx); err != nil {
			return err
		}
	}
	c.q.once.Do(func() { close(c.q.done) })
	return nil
}
func (c *fixtureControl) TryStopDev(ctx context.Context, _ uint32) error {
	c.l.add("try-stop")
	if c.stop != nil {
		if err := c.stop(ctx); err != nil {
			return err
		}
	}
	c.q.once.Do(func() { close(c.q.done) })
	return nil
}
func (c *fixtureControl) DelDev(context.Context, uint32) error { c.l.add("delete"); return nil }
func (c *fixtureControl) Close() error                         { c.l.add("controller-close"); return nil }
func fixture() (*Device, *fixtureControl, *fixtureQueue, *startLedger) {
	l := &startLedger{}
	q := &fixtureQueue{l: l, done: make(chan struct{})}
	c := &fixtureControl{l: l, q: q, start: func(context.Context) error { return nil }}
	d := newDevice(1, DeviceParams{NumQueues: 1}, &Options{StopTimeout: time.Second}, 0)
	d.startHooks = &startTestHooks{controller: func() (startController, error) { l.add("controller"); return c, nil }, queues: func(d *Device) error { l.add("allocate"); d.runners = append(d.runners, q); return q.Start() }}
	return d, c, q, l
}
func await(t *testing.T, f func() bool) {
	t.Helper()
	deadline := time.After(3 * time.Second)
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for !f() {
		select {
		case <-deadline:
			t.Fatal("event did not arrive")
		case <-ticker.C:
		}
	}
}
func assertCounts(t *testing.T, l *startLedger, counts map[string]int) {
	t.Helper()
	for s, n := range counts {
		if got := l.count(s); got != n {
			t.Fatalf("%s count %d, want %d; ledger %v", s, got, n, l.snapshot())
		}
	}
}
func TestStartContextPreCanceled(t *testing.T) {
	d, _, _, l := fixture()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := d.Start(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if got := l.snapshot(); len(got) != 0 {
		t.Fatal(got)
	}
}
func TestStartContextAfterAllocation(t *testing.T) {
	d, _, q, l := fixture()
	ctx, cancel := context.WithCancel(context.Background())
	d.startHooks.queues = func(d *Device) error { l.add("allocate"); d.runners = append(d.runners, q); cancel(); return nil }
	if err := d.Start(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	assertCounts(t, l, map[string]int{"start": 0, "stop": 0, "queue-close": 1, "delete": 1})
}
func TestStartContextPending(t *testing.T) {
	for _, late := range []struct {
		name   string
		result error
		stops  int
	}{{"success", nil, 1}, {"failure", syscall.EINTR, 0}} {
		t.Run(late.name, func(t *testing.T) {
			d, c, _, l := fixture()
			p := &fixturePending{done: make(chan struct{}), cause: context.Canceled}
			entered := make(chan struct{})
			c.start = func(ctx context.Context) error { close(entered); <-ctx.Done(); return p }
			ctx, cancel := context.WithCancel(context.Background())
			result := make(chan error, 1)
			go func() { result <- d.Start(ctx) }()
			<-entered
			cancel()
			if err := <-result; !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			if d.IsRunning() {
				t.Fatal("running")
			}
			if err := d.Close(); err == nil {
				t.Fatal("pending Close succeeded")
			}
			assertCounts(t, l, map[string]int{"start": 1, "stop": 0, "queue-close": 0, "delete": 0})
			p.complete(late.result)
			await(t, func() bool { return l.count("queue-close") == 1 })
			if err := d.Close(); err != nil {
				t.Fatal(err)
			}
			assertCounts(t, l, map[string]int{"start": 1, "stop": late.stops, "queue-close": 1, "delete": 1})
		})
	}
}
func TestStartContextConcurrentSuccess(t *testing.T) {
	d, c, _, l := fixture()
	ctx, cancel := context.WithCancel(context.Background())
	c.start = func(context.Context) error { cancel(); return nil }
	c.stop = func(ctx context.Context) error {
		if ctx.Err() != nil {
			t.Fatal("cleanup inherited cancellation")
		}
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("cleanup has no deadline")
		}
		return nil
	}
	if err := d.Start(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if d.IsRunning() {
		t.Fatal("running")
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	assertCounts(t, l, map[string]int{"start": 1, "stop": 1, "queue-close": 1, "delete": 1})
}
func TestStartContextWatch(t *testing.T) {
	d, _, _, l := fixture()
	ctx, cancel := context.WithCancel(context.Background())
	if err := d.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if !d.IsRunning() {
		t.Fatal("not running")
	}
	cancel()
	select {
	case <-d.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("watch did not stop")
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	assertCounts(t, l, map[string]int{"start": 1, "stop": 1, "queue-close": 1, "delete": 1})
}
func TestStartContextDeadline(t *testing.T) {
	d, c, _, l := fixture()
	c.start = func(ctx context.Context) error {
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("no startup deadline")
		}
		<-ctx.Done()
		return ctx.Err()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if err := d.Start(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	assertCounts(t, l, map[string]int{"start": 1, "stop": 0, "queue-close": 1, "delete": 1})
}
func TestStartContextCleanupFailure(t *testing.T) {
	d, c, _, l := fixture()
	ctx, cancel := context.WithCancel(context.Background())
	c.start = func(context.Context) error { cancel(); return nil }
	failure := errors.New("stop failed")
	c.stop = func(context.Context) error { return failure }
	if err := d.Start(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := d.Close(); !errors.Is(err, failure) {
		t.Fatal(err)
	}
	assertCounts(t, l, map[string]int{"start": 1, "stop": 2, "queue-close": 0, "delete": 0})
	c.stop = nil
	if err := d.Close(); !errors.Is(err, context.Canceled) || !errors.Is(err, failure) {
		t.Fatal(err)
	}
	assertCounts(t, l, map[string]int{"stop": 3, "queue-close": 1, "delete": 1})
}
func TestStartContextUnknownCompletionHold(t *testing.T) {
	d, c, _, l := fixture()
	p := &fixturePending{done: make(chan struct{}), cause: context.Canceled}
	c.start = func(context.Context) error { return p }
	if err := d.Start(context.Background()); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	p.complete(uring.ErrCtrlTimeout)
	await(t, func() bool {
		select {
		case <-p.done:
			return true
		default:
			return false
		}
	})
	if err := d.Close(); err == nil {
		t.Fatal("unknown completion must hold")
	}
	assertCounts(t, l, map[string]int{"start": 1, "stop": 0, "queue-close": 0, "delete": 0})
	d.releaseStart()
}
func TestStartContextQueueCloseFailureNoDoubleClose(t *testing.T) {
	d, _, q, l := fixture()
	q.closeErr = errors.New("unmap failed")
	ctx, cancel := context.WithCancel(context.Background())
	d.startHooks.queues = func(d *Device) error { d.runners = append(d.runners, q); cancel(); return nil }
	if err := d.Start(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := d.Close(); !errors.Is(err, context.Canceled) || !errors.Is(err, q.closeErr) {
		t.Fatal(err)
	}
	assertCounts(t, l, map[string]int{"queue-close": 1, "delete": 1})
}
func TestStartContextLedgerOrder(t *testing.T) {
	d, _, _, l := fixture()
	if err := d.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	got := l.snapshot()
	want := []string{"controller", "allocate", "queue-start", "start", "controller-close", "controller", "stop", "queue-close", "controller-close", "controller", "delete", "controller-close"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ledger %v, want %v", got, want)
	}
}

// ExampleDevice_Start shows that the same context governs startup and the
// lifetime of a successfully started device. Create itself is independent.
func ExampleDevice_Start() {
	var device *Device // obtained from Create
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := device.Start(ctx); err != nil {
		fmt.Println(err)
		return
	}
	defer device.Close()
	// Serve until cancel is called or another owner stops the device.
	<-device.Done()
}

func TestStartContextPendingCleanupStop(t *testing.T) {
	d, c, q, l := fixture()
	start := &fixturePending{done: make(chan struct{}), cause: context.Canceled}
	stop := &fixturePending{done: make(chan struct{}), cause: context.DeadlineExceeded}
	ctx, cancel := context.WithCancel(context.Background())
	c.start = func(context.Context) error { cancel(); return start }
	c.stop = func(ctx context.Context) error {
		if ctx.Err() != nil {
			t.Fatal("cleanup context canceled")
		}
		return stop
	}
	if err := d.Start(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	start.complete(nil)
	await(t, func() bool { return l.count("stop") == 1 })
	if err := d.Close(); err == nil {
		t.Fatal("pending stop released ownership")
	}
	assertCounts(t, l, map[string]int{"stop": 1, "queue-close": 0, "delete": 0})
	q.once.Do(func() { close(q.done) })
	stop.complete(nil)
	await(t, func() bool { return l.count("queue-close") == 1 })
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	assertCounts(t, l, map[string]int{"start": 1, "stop": 1, "queue-close": 1, "delete": 1})
}

func TestStartContextKeepsDefaultTimeout(t *testing.T) {
	d, c, _, _ := fixture()
	c.start = func(ctx context.Context) error {
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) < startTimeout-time.Second || time.Until(deadline) > startTimeout {
			t.Fatalf("deadline %v", deadline)
		}
		return syscall.EINVAL
	}
	if err := d.Start(context.Background()); !errors.Is(err, syscall.EINVAL) {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestStartContextAutoCloseLate(t *testing.T) {
	for _, result := range []error{nil, syscall.EINTR} {
		t.Run(fmt.Sprint(result), func(t *testing.T) {
			d, c, _, l := fixture()
			p := &fixturePending{done: make(chan struct{}), cause: context.Canceled}
			c.start = func(context.Context) error { return p }
			if err := d.Start(context.Background()); !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			if err := d.closeAfterFailedStart(); err == nil {
				t.Fatal("expected pending close")
			}
			p.complete(result)
			await(t, func() bool { return l.count("delete") == 1 })
			if err := d.Close(); err != nil {
				t.Fatal(err)
			}
			expectedStops := 0
			if result == nil {
				expectedStops = 1
			}
			assertCounts(t, l, map[string]int{"start": 1, "stop": expectedStops, "queue-close": 1, "delete": 1})
		})
	}
}

func TestStartContextLateStopFailureRetainedForClose(t *testing.T) {
	d, c, _, l := fixture()
	p := &fixturePending{done: make(chan struct{}), cause: context.Canceled}
	c.start = func(context.Context) error { return p }
	failure := errors.New("late stop failure")
	failed := make(chan struct{})
	var once sync.Once
	c.stop = func(context.Context) error { once.Do(func() { close(failed) }); return failure }
	if err := d.Start(context.Background()); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	p.complete(nil)
	<-failed
	if err := d.Close(); !errors.Is(err, failure) {
		t.Fatal(err)
	}
	assertCounts(t, l, map[string]int{"start": 1, "stop": 2, "queue-close": 0, "delete": 0})
	c.stop = nil
	if err := d.Close(); !errors.Is(err, context.Canceled) || !errors.Is(err, failure) {
		t.Fatal(err)
	}
	assertCounts(t, l, map[string]int{"start": 1, "stop": 3, "queue-close": 1, "delete": 1})
}

type fixtureAffinity struct {
	lookup func(context.Context) ([]int, error)
}

func (a *fixtureAffinity) GetQueueAffinity(ctx context.Context, _ uint32, _ uint16) ([]int, error) {
	return a.lookup(ctx)
}
func (a *fixtureAffinity) Close() error { return nil }

func TestStartContextAffinityCancellation(t *testing.T) {
	for _, returnSuccess := range []bool{false, true} {
		t.Run(fmt.Sprint(returnSuccess), func(t *testing.T) {
			d, _, _, l := fixture()
			f, err := os.CreateTemp(t.TempDir(), "char")
			if err != nil {
				t.Fatal(err)
			}
			d.CharPath = f.Name()
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
			d.startHooks.queues = nil
			entered := make(chan struct{})
			d.startHooks.affinity = func() (affinityController, error) {
				return &fixtureAffinity{lookup: func(ctx context.Context) ([]int, error) {
					close(entered)
					<-ctx.Done()
					if returnSuccess {
						return []int{0}, nil
					}
					return nil, ctx.Err()
				}}, nil
			}
			d.startHooks.newQueue = func(queue.QueueConfig) (deviceQueue, error) {
				l.add("allocate")
				return nil, errors.New("unexpected queue allocation")
			}
			ctx, cancel := context.WithCancel(context.Background())
			result := make(chan error, 1)
			go func() { result <- d.Start(ctx) }()
			<-entered
			cancel()
			select {
			case err := <-result:
				if !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("affinity lookup ignored cancellation")
			}
			if d.charFd != -1 {
				t.Fatal("character file still held")
			}
			if err := d.Close(); err != nil {
				t.Fatal(err)
			}
			assertCounts(t, l, map[string]int{"allocate": 0, "start": 0, "stop": 0, "try-stop": 0, "delete": 1})
		})
	}
}

func TestStartContextSafeStopBusy(t *testing.T) {
	for _, late := range []bool{false, true} {
		t.Run(fmt.Sprint(late), func(t *testing.T) {
			d, c, _, l := fixture()
			d.params.SafeStop = true
			ctx, cancel := context.WithCancel(context.Background())
			p := &fixturePending{done: make(chan struct{}), cause: context.Canceled}
			c.start = func(context.Context) error {
				cancel()
				if late {
					return p
				}
				return nil
			}
			c.stop = func(ctx context.Context) error {
				if ctx.Err() != nil {
					t.Error("cleanup inherited cancellation")
				}
				return syscall.EBUSY
			}
			err := d.Start(ctx)
			if !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			if !late && !errors.Is(err, ErrDeviceBusy) {
				t.Fatal(err)
			}
			if late {
				p.complete(nil)
				await(t, func() bool { return l.count("try-stop") == 1 })
			}
			if err := d.Close(); !errors.Is(err, ErrDeviceBusy) {
				t.Fatal(err)
			}
			assertCounts(t, l, map[string]int{"start": 1, "stop": 0, "try-stop": 2, "queue-close": 0, "delete": 0})
			c.stop = nil
			if err := d.Close(); !errors.Is(err, context.Canceled) || !errors.Is(err, ErrDeviceBusy) {
				t.Fatal(err)
			}
			assertCounts(t, l, map[string]int{"stop": 0, "try-stop": 3, "queue-close": 1, "delete": 1})
		})
	}
}

func TestStartContextSafeStopPending(t *testing.T) {
	d, c, q, l := fixture()
	d.params.SafeStop = true
	p := &fixturePending{done: make(chan struct{}), cause: context.DeadlineExceeded}
	ctx, cancel := context.WithCancel(context.Background())
	c.start = func(context.Context) error { cancel(); return nil }
	c.stop = func(context.Context) error { return p }
	if err := d.Start(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := d.Close(); err == nil {
		t.Fatal("pending safe stop released ownership")
	}
	assertCounts(t, l, map[string]int{"stop": 0, "try-stop": 1, "queue-close": 0, "delete": 0})
	q.once.Do(func() { close(q.done) })
	p.complete(nil)
	await(t, func() bool { return l.count("queue-close") == 1 })
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	assertCounts(t, l, map[string]int{"stop": 0, "try-stop": 1, "queue-close": 1, "delete": 1})
}

func TestStartContextAffinityAfterFirstQueue(t *testing.T) {
	d, _, q, l := fixture()
	f, err := os.CreateTemp(t.TempDir(), "char")
	if err != nil {
		t.Fatal(err)
	}
	d.CharPath = f.Name()
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	d.queues = 2
	d.startHooks.queues = nil
	ctx, cancel := context.WithCancel(context.Background())
	d.startHooks.affinity = func() (affinityController, error) {
		return &fixtureAffinity{lookup: func(ctx context.Context) ([]int, error) {
			if l.count("allocate") == 0 {
				return nil, syscall.EINVAL // An unavailable affinity remains optional.
			}
			cancel()
			return []int{0}, nil
		}}, nil
	}
	d.startHooks.newQueue = func(cfg queue.QueueConfig) (deviceQueue, error) {
		l.add("allocate")
		if len(cfg.CPUs) != 0 {
			t.Fatal("failed affinity should fall back to default placement")
		}
		return q, nil
	}
	if err := d.Start(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if d.charFd != -1 {
		t.Fatal("character file still held")
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	assertCounts(t, l, map[string]int{"allocate": 1, "queue-start": 1, "abandon": 1, "queue-close": 1, "start": 0, "stop": 0, "delete": 1})
}

type startCaptureLogger struct {
	mu    sync.Mutex
	lines []string
}

func (l *startCaptureLogger) Printf(format string, args ...interface{}) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}
func (l *startCaptureLogger) Debugf(format string, args ...interface{}) { l.Printf(format, args...) }
func (l *startCaptureLogger) contains(s string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, line := range l.lines {
		if strings.Contains(line, s) {
			return true
		}
	}
	return false
}

func TestStartContextLateCleanupTerminalResult(t *testing.T) {
	for _, success := range []bool{false, true} {
		t.Run(fmt.Sprint(success), func(t *testing.T) {
			d, c, q, l := fixture()
			logger := &startCaptureLogger{}
			d.options.Logger = logger
			failure := errors.New("unmap failure")
			q.closeErr = failure
			p := &fixturePending{done: make(chan struct{}), cause: context.Canceled}
			c.start = func(context.Context) error { return p }
			if err := d.Start(context.Background()); !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			var result error
			if !success {
				result = syscall.EIO
			}
			p.complete(result)
			await(t, func() bool { return l.count("queue-close") == 1 })
			var wg sync.WaitGroup
			for i := 0; i < 12; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					err := d.Close()
					if !errors.Is(err, context.Canceled) || !errors.Is(err, failure) {
						t.Errorf("Close: %v", err)
					}
					if !errors.Is(d.Err(), failure) || !errors.Is(d.Err(), context.Canceled) {
						t.Errorf("Err: %v", d.Err())
					}
				}()
			}
			wg.Wait()
			if !logger.contains(failure.Error()) {
				t.Fatal("logger lost cleanup failure")
			}
			assertCounts(t, l, map[string]int{"queue-close": 1, "delete": 1})
		})
	}
}

func TestStartContextLateCleanupMultipleErrors(t *testing.T) {
	d, c, q, l := fixture()
	first, second := errors.New("first unmap"), errors.New("second unmap")
	q.closeErr = first
	other := &fixtureQueue{l: l, done: make(chan struct{}), closeErr: second}
	d.startHooks.queues = func(d *Device) error { d.runners = append(d.runners, q, other); return nil }
	p := &fixturePending{done: make(chan struct{}), cause: context.Canceled}
	c.start = func(context.Context) error { return p }
	if err := d.Start(context.Background()); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	p.complete(syscall.EIO)
	await(t, func() bool { return l.count("queue-close") == 2 })
	err := d.Close()
	if !errors.Is(err, context.Canceled) || !errors.Is(err, first) || !errors.Is(err, second) {
		t.Fatal(err)
	}
	if !errors.Is(d.Err(), first) || !errors.Is(d.Err(), second) {
		t.Fatal(d.Err())
	}
	assertCounts(t, l, map[string]int{"queue-close": 2, "delete": 1})
}

func TestStartContextDuplicateCompletion(t *testing.T) {
	d, c, q, l := fixture()
	start := &fixturePending{done: make(chan struct{}), cause: context.Canceled}
	stop := &fixturePending{done: make(chan struct{}), cause: context.DeadlineExceeded}
	c.start = func(context.Context) error { return start }
	c.stop = func(context.Context) error { return stop }
	if err := d.Start(context.Background()); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	d.mu.Lock()
	startToken := d.startPending
	d.mu.Unlock()
	start.complete(nil)
	await(t, func() bool { d.mu.Lock(); defer d.mu.Unlock(); return d.stopPending != nil })
	d.mu.Lock()
	stopToken := d.stopPending
	d.mu.Unlock()
	// A duplicate START notification while STOP is pending must not issue another stop.
	d.resolveStart(start, startToken)
	assertCounts(t, l, map[string]int{"stop": 1, "queue-close": 0})
	q.once.Do(func() { close(q.done) })
	stop.complete(nil)
	await(t, func() bool { return l.count("queue-close") == 1 })
	d.resolveCleanupStop(stop, stopToken)
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	assertCounts(t, l, map[string]int{"stop": 1, "queue-close": 1, "delete": 1})
}

func TestStartContextAutoCloseLateReleaseFailure(t *testing.T) {
	d, c, q, l := fixture()
	logger := &startCaptureLogger{}
	d.options.Logger = logger
	failure := errors.New("auto close unmap failure")
	q.closeErr = failure
	p := &fixturePending{done: make(chan struct{}), cause: context.Canceled}
	c.start = func(context.Context) error { return p }
	if err := d.Start(context.Background()); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := d.closeAfterFailedStart(); err == nil {
		t.Fatal("expected pending close")
	}
	p.complete(syscall.EIO)
	await(t, func() bool { return l.count("delete") == 1 })
	if err := d.Close(); !errors.Is(err, failure) || !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if !errors.Is(d.Err(), failure) || !logger.contains(failure.Error()) {
		t.Fatal("cleanup failure lost")
	}
	assertCounts(t, l, map[string]int{"queue-close": 1, "delete": 1})
}

// A prerequisite probe is not the lifecycle mutation, even if its transport
// is unreaped or still in flight.
func TestStartContextProbeFailureDoesNotHoldMutation(t *testing.T) {
	for _, cause := range []error{uring.ErrCtrlTimeout, &fixturePending{done: make(chan struct{}), cause: context.DeadlineExceeded}} {
		t.Run(fmt.Sprintf("%T", cause), func(t *testing.T) {
			d, c, _, l := fixture()
			c.start = func(context.Context) error { return &ctrl.ProbeError{Err: cause} }
			if err := d.Start(context.Background()); !errors.Is(err, cause) {
				t.Fatalf("start: %v", err)
			}
			if d.startHold {
				t.Fatal("probe retained START ownership")
			}
			if err := d.Close(); err != nil {
				t.Fatalf("close: %v", err)
			}
			assertCounts(t, l, map[string]int{"queue-close": 1, "stop": 0, "delete": 1})
		})
	}
}

func TestStartContextStopProbeFailureCanRetry(t *testing.T) {
	for _, cause := range []error{uring.ErrCtrlTimeout, &fixturePending{done: make(chan struct{}), cause: context.DeadlineExceeded}} {
		t.Run(fmt.Sprintf("%T", cause), func(t *testing.T) {
			d, c, _, l := fixture()
			ctx, cancel := context.WithCancel(context.Background())
			c.start = func(context.Context) error { cancel(); return nil }
			c.stop = func(context.Context) error { return &ctrl.ProbeError{Err: cause} }
			if err := d.Start(ctx); !errors.Is(err, cause) {
				t.Fatalf("start cleanup: %v", err)
			}
			if d.startHold || !d.startNeedsStop {
				t.Fatal("probe retained STOP ownership or lost retry")
			}
			assertCounts(t, l, map[string]int{"stop": 1, "queue-close": 0, "delete": 0})
			c.stop = nil
			if err := d.Close(); !errors.Is(err, cause) {
				t.Fatalf("close must retain cleanup error: %v", err)
			}
			assertCounts(t, l, map[string]int{"stop": 2, "queue-close": 1, "delete": 1})
		})
	}
}
