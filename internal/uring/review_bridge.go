//go:build linux && ublk_review

package uring

import (
	"context"
	"errors"

	"github.com/ehrlich-b/go-ublk/internal/uapi"
)

// Executes the real pre-cancel branch. No ring core is allocated or entered;
// a non-cancelled context is rejected before calling production code.
func ReviewPreCancelledTransport(ctx context.Context, op uint32, c *uapi.UblksrvCtrlCmd) (Result, error) {
	if ctx.Err() == nil {
		panic("review adapter requires cancelled context")
	}
	return (&minimalRing{}).SubmitCtrlCmdContext(ctx, op, c, 0)
}

// Full synthetic SQ exercises the real production pre-submit ErrRingFull path.
// Its storage is ordinary in-memory ring metadata and it never enters a syscall.
func ReviewFullTransport(ctx context.Context, op uint32, c *uapi.UblksrvCtrlCmd) (Result, error) {
	head := uint32(0)
	r := &minimalRing{core: &IoUring{sqeShift: 1, sqEntries: 1, sqeTail: 1, sqHead: &head}}
	result, err := r.SubmitCtrlCmdContext(ctx, op, c, 0)
	if r.ctrlScratch != nil {
		err = errors.Join(err, FreeOffHeap(r.ctrlScratch))
	}
	return result, err
}
