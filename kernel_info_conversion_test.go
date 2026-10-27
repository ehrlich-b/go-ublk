package ublk

import (
	"github.com/ehrlich-b/go-ublk/internal/uapi"
	"testing"
)

func TestKernelDeviceInfoConversion(t *testing.T) {
	for _, tc := range []struct {
		state uint16
		want  KernelDeviceState
	}{
		{uapi.UBLK_S_DEV_DEAD, KernelStateDead},
		{uapi.UBLK_S_DEV_LIVE, KernelStateLive},
		{uapi.UBLK_S_DEV_QUIESCED, KernelStateQuiesced},
		{uapi.UBLK_S_DEV_FAIL_IO, KernelStateFailIO},
		{65535, KernelDeviceState("state-65535")},
	} {
		input := uapi.UblksrvCtrlDevInfo{DevID: 37, State: tc.state, NrHwQueues: 3, QueueDepth: 17, MaxIOBufBytes: 262144, UblksrvPID: 12345, OwnerUID: 1001, OwnerGID: 2002, Flags: uint64(1)<<63 | uapi.UBLK_F_USER_COPY, UblksrvFlags: 0xfedcba9876543210}
		before := input
		want := KernelDeviceInfo{ID: 37, State: tc.want, Features: Features(uint64(1)<<63 | uapi.UBLK_F_USER_COPY), NumQueues: 3, QueueDepth: 17, MaxIOSize: 262144, ServerPID: 12345, OwnerUID: 1001, OwnerGID: 2002, Tag: 0xfedcba9876543210}
		if got := kernelDeviceInfo(&input); got != want {
			t.Fatalf("state=%d got=%+v want=%+v", tc.state, got, want)
		}
		if input != before {
			t.Fatal("conversion mutated input")
		}
	}
}
