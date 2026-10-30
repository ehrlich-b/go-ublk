package ublk

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/ehrlich-b/go-ublk/internal/uapi"
)

type recoveryBackend struct {
	size  int64
	calls *[]string
}

func (b *recoveryBackend) Size() int64 { *b.calls = append(*b.calls, "size"); return b.size }
func (b *recoveryBackend) ReadAt([]byte, int64) (int, error) {
	*b.calls = append(*b.calls, "read")
	return 0, errors.New("unexpected read")
}
func (b *recoveryBackend) WriteAt([]byte, int64) (int, error) {
	*b.calls = append(*b.calls, "write")
	return 0, errors.New("unexpected write")
}
func (b *recoveryBackend) Flush() error {
	*b.calls = append(*b.calls, "flush")
	return errors.New("unexpected flush")
}
func (b *recoveryBackend) Close() error { *b.calls = append(*b.calls, "backend close"); return nil }

type recoveryControl struct {
	calls                      *[]string
	info                       uapi.UblksrvCtrlDevInfo
	params                     uapi.UblkParams
	startErr, endErr, closeErr error
}

func (c *recoveryControl) GetDevInfo(_ context.Context, id uint32) (*uapi.UblksrvCtrlDevInfo, error) {
	*c.calls = append(*c.calls, fmt.Sprintf("info:%d", id))
	return &c.info, nil
}
func (c *recoveryControl) GetParams(_ context.Context, id uint32) (*uapi.UblkParams, error) {
	*c.calls = append(*c.calls, fmt.Sprintf("params:%d", id))
	return &c.params, nil
}
func (c *recoveryControl) StartUserRecovery(_ context.Context, id uint32) error {
	*c.calls = append(*c.calls, fmt.Sprintf("start:%d", id))
	return c.startErr
}
func (c *recoveryControl) EndUserRecovery(_ context.Context, id uint32, pid int) error {
	*c.calls = append(*c.calls, fmt.Sprintf("end:%d", id))
	if pid <= 0 {
		panic("invalid pid")
	}
	return c.endErr
}
func (c *recoveryControl) Close() error {
	*c.calls = append(*c.calls, "control close")
	return c.closeErr
}

// These tests replace package hooks and must not run in parallel.
func recoveryFixture(t *testing.T, backendSize, deviceSize int64) (*recoveryBackend, *recoveryControl, *[]string, **Device) {
	t.Helper()
	calls := []string{}
	b := &recoveryBackend{size: backendSize, calls: &calls}
	c := &recoveryControl{calls: &calls, info: uapi.UblksrvCtrlDevInfo{NrHwQueues: 2, QueueDepth: 16, MaxIOBufBytes: 4096, Flags: uapi.UBLK_F_USER_RECOVERY, UblksrvFlags: 123}}
	c.params.Basic.LogicalBSShift = 9
	c.params.Basic.DevSectors = uint64(deviceSize / 512)
	var started *Device
	oldOpen, oldStart, oldAbandon := openRecoveryController, startRecoveryQueues, abandonRecoveryQueues
	openRecoveryController = func() (recoveryController, error) { calls = append(calls, "open"); return c, nil }
	startRecoveryQueues = func(d *Device) error { calls = append(calls, "queues start"); started = d; return nil }
	abandonRecoveryQueues = func(*Device) error { calls = append(calls, "queues abandon"); return errors.New("cleanup failure") }
	t.Cleanup(func() {
		openRecoveryController, startRecoveryQueues, abandonRecoveryQueues = oldOpen, oldStart, oldAbandon
	})
	return b, c, &calls, &started
}

func TestRecoverCapacityBoundary(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		backend, device, size int64
		want                  string
	}{
		{"default", 4096, 4096, 0, ""},
		{"prefix", 8192, 4096, 4096, ""},
		{"exact", 4096, 4096, 4096, ""},
		{"negative", 4096, 4096, -512, "must not be negative"},
		{"unaligned", 4096, 4096, 4095, "multiple of LogicalBlockSize"},
		{"one sector over", 4096, 4096, 4608, "exceeds Backend.Size"},
		{"default negative backend", -512, 4096, 0, "must be positive"},
		{"default unaligned backend", 4095, 4096, 0, "multiple of LogicalBlockSize"},
		{"default zero backend", 0, 4096, 0, "must be positive"},
		{"different device size", 8192, 4096, 0, "does not match device"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, _, calls, started := recoveryFixture(t, tc.backend, tc.device)
			p := DefaultParams(b)
			p.Size = tc.size
			p.Inline = true
			p.NumQueues = 9
			p.QueueDepth = 99
			p.Tag = 999
			d, err := Recover(context.Background(), 42, p, nil)
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) || d != nil {
					t.Fatalf("Recover = %v, %v; want %q", d, err, tc.want)
				}
				if *started != nil {
					t.Fatal("invalid capacity started queues")
				}
				filtered := withoutSizes(*calls)
				if !reflect.DeepEqual(filtered, []string{"open", "info:42", "params:42", "control close"}) {
					t.Fatalf("calls: %v", *calls)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if d != *started || d.ID != 42 || d.Backend != b || d.params.Size != tc.size || !d.params.Inline || d.queues != 2 || d.depth != 16 || d.blockSize != 512 || d.maxIO != 4096 || d.params.Tag != 123 || d.state != DeviceStateRunning {
				t.Fatalf("bad propagation: %+v / %+v", d, d.params)
			}
			if got := withoutSizes(*calls); !reflect.DeepEqual(got, []string{"open", "info:42", "params:42", "start:42", "queues start", "end:42", "control close"}) {
				t.Fatalf("calls: %v", *calls)
			}
			close(d.unwatch)
		})
	}
}
func withoutSizes(calls []string) []string {
	var out []string
	for _, call := range calls {
		if call != "size" {
			out = append(out, call)
		}
	}
	return out
}

func TestRecoverCleanupErrorPrecedence(t *testing.T) {
	b, c, calls, _ := recoveryFixture(t, 4096, 4096)
	cause := errors.New("end failure")
	c.endErr = cause
	c.closeErr = errors.New("close failure")
	d, err := Recover(context.Background(), 42, DefaultParams(b), nil)
	if d != nil || !errors.Is(err, cause) || strings.Contains(err.Error(), "cleanup failure") {
		t.Fatalf("Recover = %v, %v", d, err)
	}
	if got := withoutSizes(*calls); !reflect.DeepEqual(got, []string{"open", "info:42", "params:42", "start:42", "queues start", "end:42", "queues abandon", "control close"}) {
		t.Fatalf("calls: %v", *calls)
	}
}

func TestResizeCapacityPrecedence(t *testing.T) {
	b, _, calls, _ := recoveryFixture(t, 4096, 4096)
	d := &Device{params: DefaultParams(b), blockSize: 512, state: DeviceStateStopped}
	if err := d.Resize(4608); err == nil || !strings.Contains(err.Error(), "stopped") {
		t.Fatalf("stopped: %v", err)
	}
	d.state = DeviceStateRunning
	if err := d.Resize(4608); !errors.Is(err, ErrNotImplemented) {
		t.Fatalf("unsupported: %v", err)
	}
	if len(*calls) != 0 {
		t.Fatalf("unexpected calls: %v", *calls)
	}
}
