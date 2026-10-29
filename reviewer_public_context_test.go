package ublk

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/ehrlich-b/go-ublk/internal/ctrl"
	"github.com/ehrlich-b/go-ublk/internal/uapi"
)

type reviewerControl struct {
	mu       sync.Mutex
	calls    []string
	target   string
	cancel   context.CancelFunc
	entered  chan struct{}
	release  <-chan struct{}
	closed   chan struct{}
	selected context.Context
}

func (f *reviewerControl) record(op string) {
	f.mu.Lock()
	f.calls = append(f.calls, op)
	f.mu.Unlock()
}
func (f *reviewerControl) sequence() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return fmt.Sprint(f.calls)
}
func (f *reviewerControl) checkContext(ctx context.Context) error {
	if ctx != f.selected {
		return fmt.Errorf("wrong selected context")
	}
	return nil
}
func (f *reviewerControl) Features(ctx context.Context) (ctrl.FeatureSet, error) {
	f.record("features")
	if err := f.checkContext(ctx); err != nil {
		return ctrl.FeatureSet{}, err
	}
	if f.target == "features" {
		close(f.entered)
		<-ctx.Done()
		return ctrl.FeatureSet{}, fmt.Errorf("discovery: %w", ctx.Err())
	}
	return ctrl.FeatureSet{}, nil
}
func (f *reviewerControl) AddDevice(ctx context.Context, p *ctrl.DeviceParams) (*uapi.UblksrvCtrlDevInfo, error) {
	f.record("add")
	if err := f.checkContext(ctx); err != nil {
		return nil, err
	}
	if f.target == "add" {
		close(f.entered)
		<-ctx.Done()
		return nil, fmt.Errorf("ADD: %w", ctx.Err())
	}
	return &uapi.UblksrvCtrlDevInfo{DevID: 73, NrHwQueues: 1, QueueDepth: uint16(p.QueueDepth), MaxIOBufBytes: uint32(p.MaxIOSize)}, nil
}
func (f *reviewerControl) SetDeviceParams(ctx context.Context, _ uint32, _ *ctrl.DeviceParams) error {
	f.record("set")
	if err := f.checkContext(ctx); err != nil {
		return err
	}
	switch f.target {
	case "set":
		close(f.entered)
		<-ctx.Done()
		return fmt.Errorf("SET: %w", ctx.Err())
	case "udev":
		close(f.entered)
		f.cancel()
		return syscall.EACCES
	}
	return nil
}
func (f *reviewerControl) DelDev(ctx context.Context, id uint32) error {
	if id != 73 || ctx.Err() != nil {
		panic("wrong cleanup ID or canceled cleanup context")
	}
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 31*time.Second {
		panic("cleanup is not bounded")
	}
	f.record("delete")
	return nil
}
func (f *reviewerControl) Close() error { f.record("close"); close(f.closed); return nil }

func TestReviewerIndependentContextEdges(t *testing.T) {
	for _, stage := range []string{"success", "features", "add", "set", "udev"} {
		t.Run(stage, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			f := &reviewerControl{target: stage, cancel: cancel, entered: make(chan struct{}), closed: make(chan struct{}), selected: ctx}
			saved := createCreationController
			createCreationController = func() (creationController, error) { f.record("open"); return f, nil }
			defer func() { createCreationController = saved }()
			p := DefaultParams(NewMockBackend(1 << 20))
			p.EnableUnprivileged = stage == "udev"
			result := make(chan error, 1)
			var device *Device
			go func() {
				var err error
				device, err = CreateContext(context.Background(), p, &Options{Context: ctx})
				result <- err
			}()
			if stage != "success" {
				select {
				case <-f.entered:
					cancel()
				case <-time.After(2 * time.Second):
					t.Fatal("control stage was not reached")
				}
			}
			select {
			case err := <-result:
				if stage == "success" {
					if err != nil || device == nil || device.ID != 73 {
						t.Fatalf("device=%v error=%v", device, err)
					}
				} else if device != nil || !errors.Is(err, context.Canceled) {
					t.Fatalf("device=%v error=%v", device, err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("creation did not return on cancellation")
			}
			want := map[string]string{
				"success":  "[open features add set close]",
				"features": "[open features close]",
				"add":      "[open features add close]",
				"set":      "[open features add set delete close]",
				"udev":     "[open features add set delete close]",
			}[stage]
			if got := f.sequence(); got != want {
				t.Fatalf("calls=%s want=%s", got, want)
			}
			t.Logf("%s: %s; context override, result, cleanup bounds verified", stage, f.sequence())
		})
	}
}
