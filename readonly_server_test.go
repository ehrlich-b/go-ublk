package ublk

import (
	"bytes"
	"context"
	"errors"
	"syscall"
	"testing"

	"ublk.ehrlich.dev/go-ublk/internal/kmodel"
	"ublk.ehrlich.dev/go-ublk/internal/uapi"
)

// The driver marks the disk read-only but passes on a write that gets past the
// block layer, whose bio_check_ro only warns. The server has to refuse it.
func TestReadOnlyDeviceRefusesWrites(t *testing.T) {
	for _, v := range kmodel.Versions {
		for _, recovered := range []bool{false, true} {
			name := v.String() + "/created"
			if recovered {
				name = v.String() + "/recovered"
			}
			t.Run(name, func(t *testing.T) {
				h := newModelHost(t, v)
				b := newGatedBackend()
				old := bytes.Repeat([]byte{0xa5}, 4096)
				if _, err := b.MockBackend.WriteAt(old, 0); err != nil {
					t.Fatal(err)
				}
				p := modelParams(b, RecoveryReissue)
				p.ReadOnly = true
				d, err := CreateAndServe(context.Background(), p, nil)
				if err != nil {
					t.Fatal(err)
				}
				if recovered {
					h.kill(h.me.Load(), d, b)
					h.settle()
					d, _ = h.recover(d.ID, b)
				}
				for _, op := range []uint8{uapi.UBLK_IO_OP_WRITE, uapi.UBLK_IO_OP_DISCARD, uapi.UBLK_IO_OP_WRITE_ZEROES} {
					if err := h.k.Submit(d.ID, 0, op, 0, make([]byte, 4096)).Wait(modelWait); !errors.Is(err, syscall.EROFS) {
						t.Errorf("op %d on a read-only device: %v, want EROFS", op, err)
					}
				}
				got := make([]byte, 4096)
				if err := h.k.Submit(d.ID, 0, uapi.UBLK_IO_OP_READ, 0, got).Wait(modelWait); err != nil || !bytes.Equal(got, old) {
					t.Errorf("read: %v, data unchanged %v", err, bytes.Equal(got, old))
				}
				if err := h.k.Submit(d.ID, 0, uapi.UBLK_IO_OP_FLUSH, 0, nil).Wait(modelWait); err != nil {
					t.Errorf("flush: %v", err)
				}
				if err := d.Close(); err != nil {
					t.Error(err)
				}
			})
		}
	}
}
