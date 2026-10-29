package ublk

import (
	"context"
	"errors"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/ehrlich-b/go-ublk/internal/ctrl"
	"github.com/ehrlich-b/go-ublk/internal/uapi"
)

type creationFake struct {
	mu     sync.Mutex
	events []string
	add    func(context.Context, *ctrl.DeviceParams) (*uapi.UblksrvCtrlDevInfo, error)
	set    func(context.Context) error
}

func (f *creationFake) event(s string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, s)
}
func (f *creationFake) snapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.events...)
}
func (f *creationFake) Features(ctx context.Context) (ctrl.FeatureSet, error) {
	f.event("features")
	return ctrl.FeatureSet{}, ctx.Err()
}
func (f *creationFake) AddDevice(ctx context.Context, p *ctrl.DeviceParams) (*uapi.UblksrvCtrlDevInfo, error) {
	f.event("add")
	if f.add != nil {
		return f.add(ctx, p)
	}
	return fakeInfo(p), nil
}
func fakeInfo(p *ctrl.DeviceParams) *uapi.UblksrvCtrlDevInfo {
	return &uapi.UblksrvCtrlDevInfo{DevID: 42, NrHwQueues: uint16(p.NumQueues), QueueDepth: uint16(p.QueueDepth), MaxIOBufBytes: uint32(p.MaxIOSize)}
}
func (f *creationFake) SetDeviceParams(ctx context.Context, _ uint32, _ *ctrl.DeviceParams) error {
	f.event("set")
	if f.set != nil {
		return f.set(ctx)
	}
	return ctx.Err()
}
func (f *creationFake) DelDev(ctx context.Context, id uint32) error {
	if id != 42 || ctx.Err() != nil {
		panic("invalid cleanup")
	}
	f.event("delete")
	return nil
}
func (f *creationFake) Close() error { f.event("close"); return nil }
func useCreationFake(t *testing.T, f *creationFake) {
	t.Helper()
	old := createCreationController
	createCreationController = func() (creationController, error) { f.event("open"); return f, nil }
	t.Cleanup(func() { createCreationController = old })
}
func expectEvents(t *testing.T, f *creationFake, want ...string) {
	t.Helper()
	got := f.snapshot()
	if len(got) != len(want) {
		t.Fatalf("events %v want %v", got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("events %v want %v", got, want)
		}
	}
}
func TestCreateContextProductionPath(t *testing.T) {
	params := DefaultParams(NewMockBackend(1 << 20))
	t.Run("success and nil context", func(t *testing.T) {
		f := &creationFake{}
		useCreationFake(t, f)
		d, err := CreateContext(nil, params, nil)
		if err != nil || d == nil || d.ID != 42 {
			t.Fatalf("device %v err %v", d, err)
		}
		expectEvents(t, f, "open", "features", "add", "set", "close")
	})
	t.Run("legacy ignores option context", func(t *testing.T) {
		f := &creationFake{}
		useCreationFake(t, f)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		d, err := Create(params, &Options{Context: ctx})
		if err != nil || d == nil {
			t.Fatalf("device %v err %v", d, err)
		}
		expectEvents(t, f, "open", "features", "add", "set", "close")
	})
	t.Run("option precedence", func(t *testing.T) {
		f := &creationFake{}
		useCreationFake(t, f)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		d, err := CreateContext(ctx, params, &Options{Context: context.Background()})
		if err != nil || d == nil {
			t.Fatalf("device %v err %v", d, err)
		}
		expectEvents(t, f, "open", "features", "add", "set", "close")
	})
	t.Run("option cancelled", func(t *testing.T) {
		f := &creationFake{}
		useCreationFake(t, f)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := CreateContext(context.Background(), params, &Options{Context: ctx})
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		expectEvents(t, f)
	})
	t.Run("validation cancelled", func(t *testing.T) {
		f := &creationFake{}
		useCreationFake(t, f)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		p := DefaultParams(&cancelOnSize{MockBackend: NewMockBackend(1 << 20), cancel: cancel})
		_, err := CreateContext(ctx, p, nil)
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		expectEvents(t, f)
	})
	t.Run("deadline before creation", func(t *testing.T) {
		f := &creationFake{}
		useCreationFake(t, f)
		ctx, cancel := context.WithDeadline(context.Background(), time.Time{})
		defer cancel()
		_, err := CreateContext(ctx, params, nil)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
		expectEvents(t, f)
	})
	t.Run("serve creates once before start failure", func(t *testing.T) {
		f := &creationFake{}
		useCreationFake(t, f)
		old := createController
		sentinel := errors.New("start controller failed")
		createController = func() (*ctrl.Controller, error) { return nil, sentinel }
		t.Cleanup(func() { createController = old })
		_, err := CreateAndServe(context.Background(), params, nil)
		if !errors.Is(err, sentinel) {
			t.Fatal(err)
		}
		expectEvents(t, f, "open", "features", "add", "set", "close")
	})
	t.Run("set failure cleanup", func(t *testing.T) {
		f := &creationFake{set: func(context.Context) error { return syscall.EIO }}
		useCreationFake(t, f)
		_, err := CreateContext(context.Background(), params, nil)
		if !errors.Is(err, syscall.EIO) {
			t.Fatal(err)
		}
		expectEvents(t, f, "open", "features", "add", "set", "delete", "close")
	})
	t.Run("invalid negotiation cleanup", func(t *testing.T) {
		f := &creationFake{add: func(context.Context, *ctrl.DeviceParams) (*uapi.UblksrvCtrlDevInfo, error) {
			return &uapi.UblksrvCtrlDevInfo{DevID: 42}, nil
		}}
		useCreationFake(t, f)
		_, err := CreateContext(context.Background(), params, nil)
		if err == nil {
			t.Fatal("expected error")
		}
		expectEvents(t, f, "open", "features", "add", "delete", "close")
	})
}

type pendingCreationError struct {
	done chan struct{}
	err  error
}

func (e *pendingCreationError) Error() string         { return e.err.Error() }
func (e *pendingCreationError) Unwrap() error         { return e.err }
func (e *pendingCreationError) Done() <-chan struct{} { return e.done }
func (e *pendingCreationError) Result() error         { return nil }
func TestCreateContextCancellationBarriers(t *testing.T) {
	for _, stage := range []string{"add", "set"} {
		t.Run(stage, func(t *testing.T) {
			entered := make(chan struct{})
			pending := &pendingCreationError{done: make(chan struct{}), err: context.Canceled}
			f := &creationFake{}
			if stage == "add" {
				f.add = func(ctx context.Context, p *ctrl.DeviceParams) (*uapi.UblksrvCtrlDevInfo, error) {
					close(entered)
					<-ctx.Done()
					return nil, pending
				}
			} else {
				f.set = func(ctx context.Context) error { close(entered); <-ctx.Done(); return pending }
			}
			useCreationFake(t, f)
			ctx, cancel := context.WithCancel(context.Background())
			result := make(chan error, 1)
			go func() { _, err := CreateContext(ctx, DefaultParams(NewMockBackend(1<<20)), nil); result <- err }()
			<-entered
			cancel()
			if err := <-result; !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			if stage == "add" {
				expectEvents(t, f, "open", "features", "add", "close")
				close(pending.done)
				return
			}
			expectEvents(t, f, "open", "features", "add", "set")
			close(pending.done)
			deadline := time.After(3 * time.Second)
			for {
				e := f.snapshot()
				if len(e) == 6 {
					break
				}
				select {
				case <-deadline:
					t.Fatalf("cleanup stalled: %v", e)
				default:
					time.Sleep(time.Millisecond)
				}
			}
			expectEvents(t, f, "open", "features", "add", "set", "delete", "close")
		})
	}
}
