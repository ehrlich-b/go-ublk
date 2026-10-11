package uring

import (
	"context"
	"errors"
	"testing"

	"github.com/ehrlich-b/go-ublk/internal/uapi"
)

func TestControlTransportPreSubmissionRejections(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	closed := &minimalRing{}
	closed.closing.Store(true)
	closed.active.Store(1) // Another owner prevents teardown of this synthetic core.
	head := uint32(0)
	full := &minimalRing{core: &IoUring{sqeShift: 1, sqEntries: 1, sqeTail: 1, sqHead: &head}}
	for _, tc := range []struct {
		name string
		ring *minimalRing
		ctx  context.Context
		want error
	}{
		{"cancelled context", &minimalRing{}, ctx, context.Canceled},
		{"closed ring", closed, context.Background(), ErrRingClosed},
		{"full SQ", full, context.Background(), ErrRingFull},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := tc.ring.SubmitCtrlCmdContext(tc.ctx, uapi.UBLK_U_CMD_START_DEV, &uapi.UblksrvCtrlCmd{}, 0)
			if result != nil || !errors.Is(err, ErrCtrlNotSubmitted) || !errors.Is(err, tc.want) ||
				errors.Is(err, ErrCtrlTimeout) || errors.Is(err, ErrCtrlCanceled) {
				t.Fatalf("pre-submission classification: result=%v error=%v", result, err)
			}
		})
	}
	if head != 0 || full.core.sqeTail != 1 || closed.active.Load() != 1 {
		t.Fatal("rejected command advanced a synthetic submission or owner")
	}
}
