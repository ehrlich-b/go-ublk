//go:build linux && ublk_review

package ctrl

import (
	"context"

	"golang.org/x/sys/unix"

	"github.com/ehrlich-b/go-ublk/internal/uapi"
	"github.com/ehrlich-b/go-ublk/internal/uring"
)

// Test-only acquisition adapter; enabled by the ublk_review build tag. exec, devRequest, finish and all commands
// are unchanged production code. These slots use real anonymous mappings.
func NewReviewController(submit func(context.Context, uint32, *uapi.UblksrvCtrlCmd) (uring.Result, error), event func(string)) (*Controller, error) {
	return newController(func() (*slot, error) {
		mem, err := unix.Mmap(-1, 0, scratchSize, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_PRIVATE|unix.MAP_ANONYMOUS)
		if err != nil {
			return nil, err
		}
		event("map")
		return &slot{ring: &reviewRing{submit: submit, event: event}, fd: -1, mem: mem, unmap: func(b []byte) error { event("unmap"); return unix.Munmap(b) }}, nil
	})
}

type reviewRing struct {
	uring.Ring
	submit func(context.Context, uint32, *uapi.UblksrvCtrlCmd) (uring.Result, error)
	event  func(string)
}

func (r *reviewRing) Close() error { r.event("ring-close"); return nil }
func (r *reviewRing) SubmitCtrlCmd(op uint32, c *uapi.UblksrvCtrlCmd, _ uint64) (uring.Result, error) {
	return r.submit(context.Background(), op, c)
}
func (r *reviewRing) SubmitCtrlCmdContext(ctx context.Context, op uint32, c *uapi.UblksrvCtrlCmd, _ uint64) (uring.Result, error) {
	return r.submit(ctx, op, c)
}
