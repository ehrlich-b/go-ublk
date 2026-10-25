package uapi

import "testing"

// TestCmdBufGeometry pins the /dev/ublkcN descriptor mapping arithmetic to the
// kernel's ublk_ch_mmap. The stride is keyed on UBLK_MAX_QUEUE_DEPTH, not the
// device's actual depth; using the latter aliased every queue onto queue 0
// (Critical Bug #1). CmdBufSize is the exact length the driver accepts for one
// queue.
func TestCmdBufGeometry(t *testing.T) {
	const page = 4096
	for _, tc := range []struct {
		name        string
		ioDescSize  uint16
		pageSize    int
		wantStride  int64
		wantQueue3  int64
		depth       uint16
		wantBufSize int64
	}{
		{"legacy 24-byte descriptor", 24, page, 98304, 3 * 98304, 256, 8192},
		{"32-byte descriptor", 32, page, 131072, 3 * 131072, 64, 4096},
		{"40-byte descriptor", 40, page, 163840, 3 * 163840, 4096, 163840},
		{"16 KiB pages", 24, 16384, 98304, 3 * 98304, 256, 16384},
		{"64 KiB pages", 24, 65536, 131072, 3 * 131072, 256, 65536},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := CmdBufStride(tc.ioDescSize, tc.pageSize); got != tc.wantStride {
				t.Errorf("CmdBufStride(%d, %d) = %d, want %d", tc.ioDescSize, tc.pageSize, got, tc.wantStride)
			}
			if got := CmdBufMmapOffset(3, tc.ioDescSize, tc.pageSize); got != tc.wantQueue3 {
				t.Errorf("CmdBufMmapOffset(3, %d, %d) = %d, want %d", tc.ioDescSize, tc.pageSize, got, tc.wantQueue3)
			}
			if got := CmdBufSize(tc.depth, tc.ioDescSize, tc.pageSize); got != tc.wantBufSize {
				t.Errorf("CmdBufSize(%d, %d, %d) = %d, want %d", tc.depth, tc.ioDescSize, tc.pageSize, got, tc.wantBufSize)
			}
		})
	}
}
