package consumer

import (
	"context"
	"errors"
	"testing"

	"github.com/ehrlich-b/go-ublk"
)

type backend struct{}

func (*backend) ReadAt(p []byte, _ int64) (int, error)  { clear(p); return len(p), nil }
func (*backend) WriteAt(p []byte, _ int64) (int, error) { return len(p), nil }
func (*backend) Size() int64                            { return 4096 }
func (*backend) Flush() error                           { return nil }
func (*backend) Close() error                           { return nil }
func (*backend) WriteZeroes(int64, int64) error         { return nil }
func (*backend) WriteZeroesNoUnmap(int64, int64) error  { return nil }

func TestCheckedHandlerAndDefaultDispatch(t *testing.T) {
	b := &backend{}
	var _ ublk.WriteZeroesNoUnmapBackend = b
	p := ublk.DefaultParams(b)
	if p.Dispatch != ublk.DispatchGoroutine || p.Inline {
		t.Fatal("goroutine dispatch default changed")
	}
	p.Backend, p.Size, p.Dispatch = nil, 4096, ublk.DispatchAuto
	p.Handler = ublk.RequestHandlerFunc(func(h ublk.RequestHandle) {
		err := h.WithBuffers(func(data, integrity, descriptorExtra []byte) error {
			if h.Op == ublk.OpRead {
				clear(data)
			}
			return nil
		})
		_ = h.Complete(err) // completion happens after scoped access returns
	})
	if p.Handler == nil {
		t.Fatal("generation-bound handler cannot be assigned to public params")
	}
}

func TestZeroHandleRejectsAccessAndCompletion(t *testing.T) {
	var h ublk.RequestHandle
	called := false
	err := h.WithBuffers(func(_, _, _ []byte) error { called = true; return nil })
	if called || !errors.Is(err, ublk.ErrStaleRequest) || !errors.Is(h.Complete(nil), ublk.ErrStaleRequest) {
		t.Fatal("zero handle exposed buffers or accepted completion")
	}
}

// Compile the migration ownership recipe without invoking a constructor.
func createWithCleanupOwner(ctx context.Context, p ublk.DeviceParams, retain func(*ublk.Device, ublk.Backend)) error {
	d, err := ublk.CreateAndServe(ctx, p, nil)
	if err != nil {
		if d != nil {
			retain(d, p.Backend)
		} else {
			_ = p.Backend.Close()
		}
		return err
	}
	retain(d, p.Backend)
	return nil
}

// Quiescence and backend grow/shrink ordering remain the caller's obligation.
// This signature check supplies no live UPDATE_SIZE evidence.
var resizeWhileCallerQuiesced func(*ublk.Device, int64) error = (*ublk.Device).Resize
