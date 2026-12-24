package queue

import (
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"ublk.ehrlich.dev/go-ublk/internal/uapi"
)

// A read-only engine refuses every operation that changes the disk, in every
// data mode, without calling the handler or touching the backing file.
func TestReadOnlyEngineRefusesDiskChanges(t *testing.T) {
	ops := []struct {
		name  string
		op    uint32
		zoned bool
		want  int32
	}{
		{"write", uapi.UBLK_IO_OP_WRITE, false, -int32(syscall.EROFS)},
		{"discard", uapi.UBLK_IO_OP_DISCARD, false, -int32(syscall.EROFS)},
		{"write-zeroes", uapi.UBLK_IO_OP_WRITE_ZEROES, false, -int32(syscall.EROFS)},
		{"zone-open", uapi.UBLK_IO_OP_ZONE_OPEN, true, -int32(syscall.EROFS)},
		{"zone-close", uapi.UBLK_IO_OP_ZONE_CLOSE, true, -int32(syscall.EROFS)},
		{"zone-finish", uapi.UBLK_IO_OP_ZONE_FINISH, true, -int32(syscall.EROFS)},
		{"zone-append", uapi.UBLK_IO_OP_ZONE_APPEND, true, -int32(syscall.EROFS)},
		{"zone-reset", uapi.UBLK_IO_OP_ZONE_RESET, true, -int32(syscall.EROFS)},
		{"zone-reset-all", uapi.UBLK_IO_OP_ZONE_RESET_ALL, true, -int32(syscall.EROFS)},
		// Not an operation this device has: it stays the handler's to refuse.
		{"unzoned-zone-reset", uapi.UBLK_IO_OP_ZONE_RESET, false, -int32(syscall.EOPNOTSUPP)},
		{"write-same", uapi.UBLK_IO_OP_WRITE_SAME, false, -int32(syscall.EOPNOTSUPP)},
	}
	forEachDispatch(t, func(t *testing.T, dispatch dispatchCase) {
		for _, mode := range []string{
			"copy", "user-copy", "batch-copy", "batch-user-copy", "shared-memory",
			"zero-copy-manual", "zero-copy-auto", "batch-zero-copy-manual", "batch-zero-copy-auto",
		} {
			t.Run(mode, func(t *testing.T) {
				for _, tc := range ops {
					t.Run(tc.name, func(t *testing.T) {
						if tc.want != -int32(syscall.EROFS) && (strings.Contains(mode, "zero-copy") || mode == "shared-memory") {
							t.Skip("refused before the handler for another reason in this mode")
						}
						checkReadOnlyOp(t, dispatch, mode, tc.op, tc.zoned, tc.want)
					})
				}
			})
		}
	})
}

func checkReadOnlyOp(t *testing.T, dispatch dispatchCase, mode string, op uint32, zoned bool, want int32) {
	k := newFakeKernel(t, 1, testBufSize)
	k.userCopy = strings.Contains(mode, "user-copy")
	k.zcAuto = strings.HasSuffix(mode, "auto")
	if k.userCopy {
		fd, err := unix.MemfdCreate("ublkc", unix.MFD_CLOEXEC)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = unix.Close(fd) })
		k.ufile = fd
	}
	var flags uint32
	var called bool
	handler := HandlerFunc(func(r *Request) {
		called = r.Op != OpWriteSame && r.Op != OpZoneReset
		r.Complete(syscall.EOPNOTSUPP)
	})
	e := startEngineConfig(t, k, handler, dispatch, func(cfg *engineConfig) {
		cfg.readOnly, cfg.zoned = true, zoned
		cfg.userCopy = k.userCopy
		cfg.batch = strings.HasPrefix(mode, "batch")
		if mode == "shared-memory" {
			flags = uint32(FlagSharedMemory)
		}
		if strings.Contains(mode, "zero-copy") {
			cfg.zeroCopy = &zeroCopyConfig{fd: 77, auto: k.zcAuto}
			if !k.zcAuto {
				flags = uint32(FlagNeedRegBuf)
			}
		}
		cfg.desc = unsafe.Pointer(&k.desc[0])
	})
	k.inject(0, fkReq{op: uint8(op), nr: 1, flags: flags, id: 1})
	commits := k.waitCommits(1, 5*time.Second)
	if commits[0].result != want {
		t.Errorf("result %d, want %d", commits[0].result, want)
	}
	k.stop()
	waitDone(t, e)
	if e.err != nil {
		t.Fatalf("engine: %v", e.err)
	}
	if called {
		t.Error("the handler saw a request that changes a read-only disk")
	}
	if len(k.fileOps) != 0 || len(k.registered) != 0 {
		t.Errorf("zero copy touched the file: ops=%+v registered=%v", k.fileOps, k.registered)
	}
}
