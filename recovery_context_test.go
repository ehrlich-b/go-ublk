package ublk

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"syscall"
	"testing"
	"time"

	"ublk.ehrlich.dev/go-ublk/internal/ctrl"
	"ublk.ehrlich.dev/go-ublk/internal/uapi"
	"ublk.ehrlich.dev/go-ublk/internal/uring"
)

type contextBackend struct{}

func (contextBackend) Size() int64                        { return 4096 }
func (contextBackend) ReadAt([]byte, int64) (int, error)  { panic("unexpected IO") }
func (contextBackend) WriteAt([]byte, int64) (int, error) { panic("unexpected IO") }
func (contextBackend) Flush() error                       { panic("unexpected IO") }
func (contextBackend) Close() error                       { panic("unexpected close") }

type recoveryLedger struct {
	mu        sync.Mutex
	events    []string
	infoFn    func(context.Context) error
	paramsFn  func(context.Context) error
	startFn   func(context.Context) error
	endFn     func(context.Context) error
	queueFn   func(*Device) error
	closed    chan struct{}
	abandoned chan struct{}
}

func (l *recoveryLedger) add(s string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, s)
}
func (l *recoveryLedger) snapshot() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.events...)
}
func (l *recoveryLedger) GetFeatures(context.Context) (uint64, error) {
	return uapi.UBLK_F_QUIESCE, nil
}
func (l *recoveryLedger) GetDevInfo(ctx context.Context, _ uint32) (*uapi.UblksrvCtrlDevInfo, error) {
	l.add("info")
	if l.infoFn != nil {
		if err := l.infoFn(ctx); err != nil {
			return nil, err
		}
	}
	return &uapi.UblksrvCtrlDevInfo{State: uapi.UBLK_S_DEV_QUIESCED, NrHwQueues: 1, QueueDepth: 8, MaxIOBufBytes: 4096, Flags: uapi.UBLK_F_USER_RECOVERY}, nil
}
func (l *recoveryLedger) GetParams(ctx context.Context, _ uint32) (*uapi.UblkParams, error) {
	l.add("params")
	if l.paramsFn != nil {
		if err := l.paramsFn(ctx); err != nil {
			return nil, err
		}
	}
	p := &uapi.UblkParams{}
	p.Basic.LogicalBSShift = 9
	p.Basic.DevSectors = 8
	return p, nil
}
func (l *recoveryLedger) StartUserRecovery(ctx context.Context, _ uint32) error {
	l.add("start")
	if l.startFn != nil {
		return l.startFn(ctx)
	}
	return nil
}
func (l *recoveryLedger) EndUserRecovery(ctx context.Context, _ uint32, _ int) error {
	l.add("end")
	if l.endFn != nil {
		return l.endFn(ctx)
	}
	return nil
}
func (l *recoveryLedger) Close() error { l.add("close"); close(l.closed); return nil }
func contextFixture(t *testing.T) *recoveryLedger {
	t.Helper()
	l := &recoveryLedger{closed: make(chan struct{}), abandoned: make(chan struct{})}
	oldOpen, oldStart, oldAbandon := openRecoveryController, startRecoveryQueues, abandonRecoveryQueues
	openRecoveryController = func() (recoveryController, error) { l.add("open"); return l, nil }
	startRecoveryQueues = func(d *Device) error {
		l.add("queues")
		if l.queueFn != nil {
			return l.queueFn(d)
		}
		return nil
	}
	abandonRecoveryQueues = func(*Device) error { l.add("abandon"); close(l.abandoned); return nil }
	t.Cleanup(func() {
		openRecoveryController, startRecoveryQueues, abandonRecoveryQueues = oldOpen, oldStart, oldAbandon
	})
	return l
}
func awaitRecovery(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for event")
	}
}
func expectLedger(t *testing.T, l *recoveryLedger, want ...string) {
	t.Helper()
	if got := l.snapshot(); !reflect.DeepEqual(got, want) {
		t.Fatalf("ledger %v, want %v", got, want)
	}
}
func recoverAsync(ctx context.Context, opts *Options) <-chan error {
	ch := make(chan error, 1)
	go func() { _, err := Recover(ctx, 42, DefaultParams(contextBackend{}), opts); ch <- err }()
	return ch
}
func awaitErr(t *testing.T, ch <-chan error) error {
	t.Helper()
	select {
	case err := <-ch:
		return err
	case <-time.After(2 * time.Second):
		t.Fatal("Recover did not return")
		return nil
	}
}

type fakeRecoveryPending struct {
	done   chan struct{}
	result error
}

func (p *fakeRecoveryPending) Error() string         { return "pending: " + context.Canceled.Error() }
func (p *fakeRecoveryPending) Unwrap() error         { return context.Canceled }
func (p *fakeRecoveryPending) Done() <-chan struct{} { return p.done }
func (p *fakeRecoveryPending) Result() error         { return p.result }

func TestRecoverContextBeforeOpenAndPrecedence(t *testing.T) {
	l := contextFixture(t)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := Recover(cancelled, 42, DefaultParams(contextBackend{}), nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if len(l.snapshot()) != 0 {
		t.Fatal(l.snapshot())
	}
	_, err = Recover(context.Background(), 42, DefaultParams(contextBackend{}), &Options{Context: cancelled})
	if !errors.Is(err, context.Canceled) || len(l.snapshot()) != 0 {
		t.Fatalf("%v %v", err, l.snapshot())
	}
	d, err := Recover(cancelled, 42, DefaultParams(contextBackend{}), &Options{Context: context.Background()})
	if err != nil {
		t.Fatal(err)
	}
	close(d.unwatch)
	expectLedger(t, l, "open", "info", "params", "start", "queues", "end", "close")
}
func TestRecoverContextMetadata(t *testing.T) {
	for _, phase := range []string{"info", "params"} {
		t.Run(phase, func(t *testing.T) {
			l := contextFixture(t)
			entered := make(chan struct{})
			fn := func(ctx context.Context) error { close(entered); <-ctx.Done(); return ctx.Err() }
			if phase == "info" {
				l.infoFn = fn
			} else {
				l.paramsFn = fn
			}
			ctx, cancel := context.WithCancel(context.Background())
			ch := recoverAsync(ctx, nil)
			awaitRecovery(t, entered)
			cancel()
			if err := awaitErr(t, ch); !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			if phase == "info" {
				expectLedger(t, l, "open", "info", "close")
			} else {
				expectLedger(t, l, "open", "info", "params", "close")
			}
		})
	}
}
func TestRecoverContextBusyAndPrimaryError(t *testing.T) {
	t.Run("busy", func(t *testing.T) {
		l := contextFixture(t)
		entered := make(chan struct{})
		l.startFn = func(context.Context) error { close(entered); return syscall.EBUSY }
		ctx, cancel := context.WithCancel(context.Background())
		ch := recoverAsync(ctx, nil)
		awaitRecovery(t, entered)
		cancel()
		if err := awaitErr(t, ch); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		expectLedger(t, l, "open", "info", "params", "start", "close")
	})
	t.Run("primary", func(t *testing.T) {
		l := contextFixture(t)
		ctx, cancel := context.WithCancel(context.Background())
		l.startFn = func(context.Context) error { cancel(); return syscall.EIO }
		_, err := Recover(ctx, 42, DefaultParams(contextBackend{}), nil)
		if !errors.Is(err, syscall.EIO) {
			t.Fatal(err)
		}
		expectLedger(t, l, "open", "info", "params", "start", "close")
	})
}
func TestRecoverContextQueueStartAndRace(t *testing.T) {
	t.Run("queue error", func(t *testing.T) {
		l := contextFixture(t)
		cause := errors.New("queue startup")
		l.queueFn = func(*Device) error { return cause }
		_, err := Recover(context.Background(), 42, DefaultParams(contextBackend{}), nil)
		if !errors.Is(err, cause) {
			t.Fatal(err)
		}
		expectLedger(t, l, "open", "info", "params", "start", "queues", "close")
	})
	t.Run("cancel during queue startup", func(t *testing.T) {
		l := contextFixture(t)
		ctx, cancel := context.WithCancel(context.Background())
		l.queueFn = func(*Device) error { cancel(); return nil }
		_, err := Recover(ctx, 42, DefaultParams(contextBackend{}), nil)
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		expectLedger(t, l, "open", "info", "params", "start", "queues", "abandon", "close")
	})
	t.Run("completed start after cancellation", func(t *testing.T) {
		l := contextFixture(t)
		ctx, cancel := context.WithCancel(context.Background())
		l.startFn = func(context.Context) error { cancel(); return nil }
		_, err := Recover(ctx, 42, DefaultParams(contextBackend{}), nil)
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		expectLedger(t, l, "open", "info", "params", "start", "close")
	})
}
func TestRecoverContextLateCommand(t *testing.T) {
	for _, phase := range []string{"start", "end"} {
		for _, result := range []error{nil, syscall.EIO} {
			t.Run(fmt.Sprintf("%s/%v", phase, result), func(t *testing.T) {
				l := contextFixture(t)
				entered := make(chan struct{})
				p := &fakeRecoveryPending{done: make(chan struct{}), result: result}
				fn := func(ctx context.Context) error { close(entered); <-ctx.Done(); return p }
				if phase == "start" {
					l.startFn = fn
				} else {
					l.endFn = fn
				}
				ctx, cancel := context.WithCancel(context.Background())
				ch := recoverAsync(ctx, nil)
				awaitRecovery(t, entered)
				cancel()
				err := awaitErr(t, ch)
				if !errors.Is(err, context.Canceled) || !errors.Is(err, ErrRecoveryOutcomeUnknown) {
					t.Fatal(err)
				}
				if phase == "start" {
					expectLedger(t, l, "open", "info", "params", "start")
				} else {
					expectLedger(t, l, "open", "info", "params", "start", "queues", "end")
				}
				close(p.done)
				awaitRecovery(t, l.closed)
				if phase == "start" {
					expectLedger(t, l, "open", "info", "params", "start", "close")
				} else {
					expectLedger(t, l, "open", "info", "params", "start", "queues", "end", "abandon", "close")
				}
			})
		}
	}
}

func TestRecoverContextCompletedTransitionAndWatch(t *testing.T) {
	l := contextFixture(t)
	enteredStop := make(chan struct{})
	oldCreate := createController
	createController = func() (*ctrl.Controller, error) { close(enteredStop); return nil, errors.New("fake stop") }
	t.Cleanup(func() { createController = oldCreate })
	ctx, cancel := context.WithCancel(context.Background())
	d, err := Recover(ctx, 42, DefaultParams(contextBackend{}), nil)
	if err != nil || d.state != DeviceStateRunning {
		t.Fatalf("Recover = %v, %v", d, err)
	}
	expectLedger(t, l, "open", "info", "params", "start", "queues", "end", "close")
	cancel()
	awaitRecovery(t, enteredStop)
	// Stop is deliberately refused by the fake factory; wait for its mutex before
	// closing the watch and restoring the hook.
	d.mu.Lock()
	close(d.unwatch)
	d.mu.Unlock()
}

func TestRecoverContextCompletedPendingResult(t *testing.T) {
	l := contextFixture(t)
	p := &fakeRecoveryPending{done: make(chan struct{})}
	close(p.done)
	l.endFn = func(context.Context) error { return p }
	d, err := Recover(context.Background(), 42, DefaultParams(contextBackend{}), nil)
	if err != nil || d.state != DeviceStateRunning {
		t.Fatalf("Recover = %v, %v", d, err)
	}
	close(d.unwatch)
	expectLedger(t, l, "open", "info", "params", "start", "queues", "end", "close")
}

func TestRecoverContextBusyRetrySucceeds(t *testing.T) {
	l := contextFixture(t)
	attempts := 0
	l.startFn = func(context.Context) error {
		attempts++
		if attempts == 1 {
			return syscall.EBUSY
		}
		return nil
	}
	d, err := Recover(context.Background(), 42, DefaultParams(contextBackend{}), nil)
	if err != nil {
		t.Fatal(err)
	}
	close(d.unwatch)
	expectLedger(t, l, "open", "info", "params", "start", "info", "start", "queues", "end", "close")
}

func TestRecoverContextCommandOutcomeClassification(t *testing.T) {
	for _, phase := range []string{"start", "end"} {
		t.Run(phase+" probe completed", func(t *testing.T) {
			l := contextFixture(t)
			p := &fakeRecoveryPending{done: make(chan struct{})}
			close(p.done)
			fn := func(context.Context) error { return &ctrl.Error{Err: &ctrl.ProbeError{Err: p}} }
			if phase == "start" {
				l.startFn = fn
			} else {
				l.endFn = fn
			}
			d, err := Recover(context.Background(), 42, DefaultParams(contextBackend{}), nil)
			if d != nil || !errors.Is(err, context.Canceled) || errors.Is(err, ErrRecoveryOutcomeUnknown) {
				t.Fatalf("Recover = %v, %v", d, err)
			}
			if phase == "start" {
				expectLedger(t, l, "open", "info", "params", "start", "close")
			} else {
				expectLedger(t, l, "open", "info", "params", "start", "queues", "end", "abandon", "close")
			}
		})
	}
	t.Run("unsubmitted end", func(t *testing.T) {
		l := contextFixture(t)
		l.endFn = func(context.Context) error { return &ctrl.Error{Op: "END_USER_RECOVERY", Err: context.Canceled} }
		d, err := Recover(context.Background(), 42, DefaultParams(contextBackend{}), nil)
		if d != nil || !errors.Is(err, context.Canceled) || errors.Is(err, ErrRecoveryOutcomeUnknown) {
			t.Fatalf("Recover = %v, %v", d, err)
		}
		expectLedger(t, l, "open", "info", "params", "start", "queues", "end", "abandon", "close")
	})
	for _, late := range []bool{false, true} {
		t.Run(fmt.Sprintf("unreaped end late=%v", late), func(t *testing.T) {
			l := contextFixture(t)
			unknown := &ctrl.Error{Op: "END_USER_RECOVERY", Err: fmt.Errorf("wait: %w (%w)", syscall.EIO, uring.ErrCtrlTimeout), Unreaped: true}
			if late {
				p := &fakeRecoveryPending{done: make(chan struct{}), result: unknown}
				l.endFn = func(context.Context) error { return p }
				_, err := Recover(context.Background(), 42, DefaultParams(contextBackend{}), nil)
				if !errors.Is(err, ErrRecoveryOutcomeUnknown) {
					t.Fatal(err)
				}
				close(p.done)
				deadline := time.After(2 * time.Second)
				for {
					recoveryUnknown.Lock()
					found := false
					for _, owner := range recoveryUnknown.owners {
						if owner.c == l {
							found = true
						}
					}
					recoveryUnknown.Unlock()
					if found {
						break
					}
					select {
					case <-deadline:
						t.Fatal("late unknown outcome not retained")
					default:
						time.Sleep(time.Millisecond)
					}
				}
			} else {
				l.endFn = func(context.Context) error { return unknown }
				_, err := Recover(context.Background(), 42, DefaultParams(contextBackend{}), nil)
				if !errors.Is(err, ErrRecoveryOutcomeUnknown) || !errors.Is(err, syscall.EIO) {
					t.Fatal(err)
				}
			}
			expectLedger(t, l, "open", "info", "params", "start", "queues", "end")
		})
	}
}
