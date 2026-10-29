package uapi

import "testing"

// TestUnitCmdBufStrideIsFixedByMaxDepth pins the descriptor-mmap stride to the
// kernel's ublk_ch_mmap formula: round_up(UBLK_MAX_QUEUE_DEPTH * ioDescSize,
// pageSize). The stride must use the maximum queue depth, never the device's
// actual depth. Getting this wrong aliased every queue onto queue 0 (Critical
// Bug #1), so the expected values are written out as explicit arithmetic.
func TestUnitCmdBufStrideIsFixedByMaxDepth(t *testing.T) {
	cases := []struct {
		name       string
		ioDescSize uint16
		pageSize   int
		want       int64
	}{
		// 4096 * 24 = 98304, already page aligned.
		{"standard-desc-4k-page", 24, 4096, 98304},
		// 4096 * 32 = 131072, already page aligned.
		{"io-desc-size-32", 32, 4096, 131072},
		// 4096 * 256 = 1048576, the largest descriptor the API accepts.
		{"io-desc-size-256", 256, 4096, 1048576},
		// 98304 rounds up to 2 * 65536.
		{"standard-desc-64k-page", 24, 65536, 131072},
	}
	for _, tc := range cases {
		if got := CmdBufStride(tc.ioDescSize, tc.pageSize); got != tc.want {
			t.Errorf("%s: CmdBufStride(%d, %d) = %d, want %d",
				tc.name, tc.ioDescSize, tc.pageSize, got, tc.want)
		}
	}
}

// TestUnitCmdBufMmapOffset pins queue q's mmap offset to q * stride. The
// regression this guards is the old bug of using the device's depth for the
// stride: with depth 64 the first queue would start at 4096 instead of 98304,
// and the kernel would map queue 0 again.
func TestUnitCmdBufMmapOffset(t *testing.T) {
	const (
		ioDescSize = 24
		pageSize   = 4096
		stride     = int64(UBLK_MAX_QUEUE_DEPTH) * ioDescSize // 98304
	)

	if got := CmdBufMmapOffset(0, ioDescSize, pageSize); got != UBLKSRV_CMD_BUF_OFFSET {
		t.Errorf("CmdBufMmapOffset(0) = %d, want UBLKSRV_CMD_BUF_OFFSET = %d", got, UBLKSRV_CMD_BUF_OFFSET)
	}
	for _, qid := range []uint16{1, 2, 4, 8} {
		want := int64(qid) * stride
		if got := CmdBufMmapOffset(qid, ioDescSize, pageSize); got != want {
			t.Errorf("CmdBufMmapOffset(%d) = %d, want %d (qid * fixed stride)", qid, got, want)
		}
	}

	// The length of a shallow queue's mapping is far smaller than the stride;
	// only the offset uses the fixed maximum-depth stride.
	shallowSize := CmdBufSize(64, ioDescSize, pageSize)
	if shallowSize != 4096 {
		t.Fatalf("CmdBufSize(64) = %d, want 4096", shallowSize)
	}
	if got := CmdBufMmapOffset(1, ioDescSize, pageSize); got == shallowSize {
		t.Errorf("queue 1 offset = %d equals a depth-64 mapping length; stride must not follow the device depth", got)
	}
}

// TestUnitCmdBufSizeUsesDeviceDepth pins the per-queue mmap length to
// round_up(depth * ioDescSize, pageSize), so it changes with the queue's own
// depth (unlike the fixed stride).
func TestUnitCmdBufSizeUsesDeviceDepth(t *testing.T) {
	cases := []struct {
		name       string
		depth      uint16
		ioDescSize uint16
		pageSize   int
		want       int64
	}{
		// 64 * 24 = 1536, rounds to one page.
		{"depth-64", 64, 24, 4096, 4096},
		// 170 * 24 = 4080, still one page; 171 * 24 = 4104 spills to two.
		{"depth-170", 170, 24, 4096, 4096},
		{"depth-171", 171, 24, 4096, 8192},
		// 129 * 32 = 4128 spills to two pages.
		{"depth-129-desc-32", 129, 32, 4096, 8192},
		// Maximum depth and descriptor size: 4096 * 24 = 98304.
		{"max-depth", 4096, 24, 4096, 98304},
		// A single small descriptor on a 64K page still gets a whole page.
		{"64k-page", 1, 24, 65536, 65536},
	}
	for _, tc := range cases {
		if got := CmdBufSize(tc.depth, tc.ioDescSize, tc.pageSize); got != tc.want {
			t.Errorf("%s: CmdBufSize(%d, %d, %d) = %d, want %d",
				tc.name, tc.depth, tc.ioDescSize, tc.pageSize, got, tc.want)
		}
	}
}
