package uapi

import "testing"

func TestUnitCmdBufGeometry(t *testing.T) {
	for _, c := range []struct {
		name       string
		ioDescSize uint16
		pageSize   int
		wantStride int64
	}{
		{"default descriptor", 24, 4096, 98304},
		{"default descriptor on a 64 KiB page", 24, 65536, 131072},
		{"32-byte descriptor", 32, 4096, 131072},
		{"64-byte descriptor on a 64 KiB page", 64, 65536, 262144},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := CmdBufStride(c.ioDescSize, c.pageSize); got != c.wantStride {
				t.Fatalf("CmdBufStride(%d, %d) = %d, want %d", c.ioDescSize, c.pageSize, got, c.wantStride)
			}
			for _, qid := range []uint16{0, 1, 7, 4095} {
				want := UBLKSRV_CMD_BUF_OFFSET + int64(qid)*c.wantStride
				if got := CmdBufMmapOffset(qid, c.ioDescSize, c.pageSize); got != want {
					t.Errorf("CmdBufMmapOffset(%d, %d, %d) = %d, want %d", qid, c.ioDescSize, c.pageSize, got, want)
				}
			}
		})
	}
}

func TestUnitCmdBufSize(t *testing.T) {
	for _, c := range []struct {
		name       string
		depth      uint16
		ioDescSize uint16
		pageSize   int
		want       int64
	}{
		{"one descriptor", 1, 24, 4096, 4096},
		{"partial page", 100, 24, 4096, 4096},
		{"crosses a page", 171, 24, 4096, 8192},
		{"maximum depth", UBLK_MAX_QUEUE_DEPTH, 24, 4096, 98304},
		{"larger descriptor", 100, 64, 4096, 8192},
		{"64 KiB page", 1, 24, 65536, 65536},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := CmdBufSize(c.depth, c.ioDescSize, c.pageSize); got != c.want {
				t.Fatalf("CmdBufSize(%d, %d, %d) = %d, want %d", c.depth, c.ioDescSize, c.pageSize, got, c.want)
			}
		})
	}
}
