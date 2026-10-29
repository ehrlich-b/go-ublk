package ctrl

import "github.com/ehrlich-b/go-ublk/internal/uring"

// ReviewController uses the production controller and slot lifetime code with
// an in-memory transport. It opens no control fd and creates no real ring.
func ReviewController(ring uring.Ring, freed func()) *Controller {
	c, err := newController(func() (*slot, error) {
		return &slot{ring: ring, fd: -1, mem: make([]byte, scratchSize), unmap: func([]byte) error { freed(); return nil }}, nil
	})
	if err != nil {
		panic(err)
	}
	return c
}
