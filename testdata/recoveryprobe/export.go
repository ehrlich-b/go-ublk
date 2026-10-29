package ctrl

import (
	"fmt"
	"github.com/ehrlich-b/go-ublk/internal/uring"
	"golang.org/x/sys/unix"
	"syscall"
)

// IndependentReviewController replaces only slot allocation, leaving all command,
// completion, release and controller behavior under review intact.
func IndependentReviewController(r uring.Ring, event func(string)) (*Controller, error) {
	return newController(func() (*slot, error) {
		mem, err := unix.Mmap(-1, 0, scratchSize, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_PRIVATE|unix.MAP_ANONYMOUS)
		if err != nil {
			return nil, err
		}
		var fds [2]int
		if err := syscall.Pipe(fds[:]); err != nil {
			_ = unix.Munmap(mem)
			return nil, err
		}
		_ = syscall.Close(fds[1])
		event(fmt.Sprintf("slot.fd.%d", fds[0]))
		return &slot{ring: r, fd: fds[0], mem: mem, unmap: func(b []byte) error { event("slot.unmap"); return unix.Munmap(b) }}, nil
	})
}
