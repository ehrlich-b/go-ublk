package ublk

import (
	"fmt"
	"strings"
	"syscall"
	"testing"

	"github.com/ehrlich-b/go-ublk/internal/uapi"
)

// TestKernelDeviceInfo checks the kernel-state mapping and that every field of
// the kernel's device info reaches the public KernelDeviceInfo unchanged.
func TestKernelDeviceInfo(t *testing.T) {
	states := []struct {
		name  string
		state uint16
		want  KernelDeviceState
	}{
		{"dead", uapi.UBLK_S_DEV_DEAD, KernelStateDead},
		{"live", uapi.UBLK_S_DEV_LIVE, KernelStateLive},
		{"quiesced", uapi.UBLK_S_DEV_QUIESCED, KernelStateQuiesced},
		{"fail-io", uapi.UBLK_S_DEV_FAIL_IO, KernelStateFailIO},
		{"unknown", 99, KernelDeviceState("state-99")},
	}
	for _, tt := range states {
		t.Run(tt.name, func(t *testing.T) {
			info := &uapi.UblksrvCtrlDevInfo{State: tt.state}
			if got := kernelDeviceInfo(info).State; got != tt.want {
				t.Errorf("state %d mapped to %q, want %q", tt.state, got, tt.want)
			}
		})
	}

	info := &uapi.UblksrvCtrlDevInfo{
		NrHwQueues:    4,
		QueueDepth:    128,
		State:         uapi.UBLK_S_DEV_LIVE,
		MaxIOBufBytes: 1 << 20,
		DevID:         7,
		UblksrvPID:    4321,
		Flags:         uint64(FeatureSafeStop | FeatureQuiesce),
		UblksrvFlags:  0xfeedface,
		OwnerUID:      1000,
		OwnerGID:      1001,
	}
	want := KernelDeviceInfo{
		ID:         7,
		State:      KernelStateLive,
		Features:   FeatureSafeStop | FeatureQuiesce,
		NumQueues:  4,
		QueueDepth: 128,
		MaxIOSize:  1 << 20,
		ServerPID:  4321,
		OwnerUID:   1000,
		OwnerGID:   1001,
		Tag:        0xfeedface,
	}
	if got := kernelDeviceInfo(info); got != want {
		t.Errorf("kernelDeviceInfo() = %+v, want %+v", got, want)
	}
}

// TestExplainControlError: the io_uring-disabled hint must fire for EPERM from
// io_uring_setup even though syscall.EPERM also matches os.ErrPermission.
func TestExplainControlError(t *testing.T) {
	for _, c := range []struct {
		err  error
		want string
	}{
		{fmt.Errorf("failed to create io_uring: io_uring_setup entries=4 flags=0xc00: %w", syscall.EPERM), "io_uring_disabled"},
		{fmt.Errorf("failed to open /dev/ublk-control: %w", syscall.ENOENT), "modprobe ublk_drv"},
		{fmt.Errorf("failed to open /dev/ublk-control: %w", syscall.EACCES), "CAP_SYS_ADMIN"},
	} {
		got := explainControlError(c.err)
		if !strings.Contains(got.Error(), c.want) {
			t.Errorf("explain(%v) = %v, want a hint containing %q", c.err, got, c.want)
		}
		if !strings.Contains(got.Error(), c.err.Error()) {
			t.Errorf("explain dropped the original error: %v", got)
		}
	}
}

// TestKernelDeviceInfoMapsKernelFields pins the translation from the kernel's
// ublksrv_ctrl_dev_info to the public KernelDeviceInfo, including every state
// value and the fallback for one this version does not know. Tag must come
// from UblksrvFlags (the server-private field), not from Flags (UBLK_F_*).
func TestKernelDeviceInfoMapsKernelFields(t *testing.T) {
	const (
		flags = uapi.UBLK_F_USER_COPY | uapi.UBLK_F_USER_RECOVERY_REISSUE
		tag   = uint64(0x1122334455667788)
	)
	for _, tc := range []struct {
		name  string
		state uint16
		want  KernelDeviceState
	}{
		{"dead", uapi.UBLK_S_DEV_DEAD, KernelStateDead},
		{"live", uapi.UBLK_S_DEV_LIVE, KernelStateLive},
		{"quiesced", uapi.UBLK_S_DEV_QUIESCED, KernelStateQuiesced},
		{"fail-io", uapi.UBLK_S_DEV_FAIL_IO, KernelStateFailIO},
		{"unknown", 7, "state-7"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info := &uapi.UblksrvCtrlDevInfo{
				NrHwQueues:    4,
				QueueDepth:    128,
				State:         tc.state,
				MaxIOBufBytes: 1 << 20,
				DevID:         42,
				UblksrvPID:    1234,
				Flags:         flags,
				UblksrvFlags:  tag,
				OwnerUID:      1000,
				OwnerGID:      1001,
			}
			want := KernelDeviceInfo{
				ID:         42,
				State:      tc.want,
				Features:   Features(flags),
				NumQueues:  4,
				QueueDepth: 128,
				MaxIOSize:  1 << 20,
				ServerPID:  1234,
				OwnerUID:   1000,
				OwnerGID:   1001,
				Tag:        tag,
			}
			if got := kernelDeviceInfo(info); got != want {
				t.Errorf("kernelDeviceInfo() = %+v, want %+v", got, want)
			}
		})
	}
}
