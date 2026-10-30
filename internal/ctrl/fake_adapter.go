package ctrl

import (
	"github.com/ehrlich-b/go-ublk/internal/uring"
	"golang.org/x/sys/unix"
	"time"
)

// NewFakeController constructs a controller with an injected transport and
// real command-owned scratch pages. It is intended for device-free tests.
func NewFakeController(factory func() (uring.Ring, error), released func(), cleanupTimeout ...time.Duration) (*Controller, error) {
	c, err := newController(func() (*slot, error) {
		ring, err := factory()
		if err != nil {
			return nil, err
		}
		mem, err := unix.Mmap(-1, 0, scratchSize, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_PRIVATE|unix.MAP_ANONYMOUS)
		if err != nil {
			_ = ring.Close()
			return nil, err
		}
		return &slot{ring: ring, fd: -1, mem: mem, unmap: func(b []byte) error {
			err := unix.Munmap(b)
			if released != nil {
				released()
			}
			return err
		}}, nil
	})
	if err == nil && len(cleanupTimeout) > 0 {
		c.cleanupTimeout = cleanupTimeout[0]
	}
	return c, err
}
