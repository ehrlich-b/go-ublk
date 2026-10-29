package ctrl

import (
	"context"
	"errors"
	"sync"
	"syscall"
	"testing"

	"github.com/ehrlich-b/go-ublk/internal/uapi"
	"github.com/ehrlich-b/go-ublk/internal/uring"
	"golang.org/x/sys/unix"
)

// Each case owns a real private fd and mmap but never opens a device or ring.
func TestSlotOwnership(t *testing.T) {
	for _, tc := range []struct {
		name     string
		result   uring.Result
		err      error
		retained bool
	}{
		{"unreaped", nil, errors.Join(syscall.EIO, uring.ErrCtrlTimeout), true},
		{"unsubmitted", nil, context.Canceled, false},
		{"reaped failure", controlTestResult(-int32(syscall.EIO)), nil, false},
		{"reaped cancel", controlTestResult(-int32(syscall.EINTR)), context.Canceled, false},
		{"success", controlTestResult(0), nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var fds [2]int
			if err := syscall.Pipe(fds[:]); err != nil {
				t.Fatal(err)
			}
			defer syscall.Close(fds[1])
			ring := &controlTestRing{submit: func(uint32, *uapi.UblksrvCtrlCmd) (uring.Result, error) { return tc.result, tc.err }}
			unmaps := 0
			c, err := newController(func() (*slot, error) {
				mem, e := unix.Mmap(-1, 0, scratchSize, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_PRIVATE|unix.MAP_ANONYMOUS)
				if e != nil {
					return nil, e
				}
				return &slot{ring: ring, fd: fds[0], mem: mem, unmap: func(b []byte) error { unmaps++; return unix.Munmap(b) }}, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			_, _ = c.GetFeatures(context.Background())
			var wg sync.WaitGroup
			for i := 0; i < 2; i++ {
				wg.Add(1)
				go func() { defer wg.Done(); _ = c.Close() }()
			}
			wg.Wait()
			_, fdErr := unix.FcntlInt(uintptr(fds[0]), unix.F_GETFD, 0)
			if tc.retained {
				if fdErr != nil || unmaps != 0 || ring.closeCount() != 0 {
					t.Fatalf("unknown: fd=%v unmaps=%d closes=%d", fdErr, unmaps, ring.closeCount())
				}
			} else if !errors.Is(fdErr, syscall.EBADF) || unmaps != 1 || ring.closeCount() != 1 {
				t.Fatalf("known: fd=%v unmaps=%d closes=%d", fdErr, unmaps, ring.closeCount())
			}
		})
	}
}
