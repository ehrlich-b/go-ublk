package ublk

import (
	"context"
	"errors"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"ublk.ehrlich.dev/go-ublk/internal/kmodel"
	"ublk.ehrlich.dev/go-ublk/internal/uapi"
)

// slowBackend takes a while over every write.
type slowBackend struct {
	*gatedBackend
	delay   time.Duration
	running atomic.Int32
}

func (b *slowBackend) WriteAt(p []byte, off int64) (int, error) {
	b.running.Add(1)
	defer b.running.Add(-1)
	time.Sleep(b.delay)
	return b.gatedBackend.WriteAt(p, off)
}

// TestDetachBacklog: Detach with inline dispatch and a slow backlog
// must not try to serve all of it. With RecoveryReissue it leaves the backlog
// to the next server; in the other modes it gives up after drainTimeout, and
// either way the old server has stopped when it returns.
func TestDetachBacklog(t *testing.T) {
	const writes, delay = 64, 100 * time.Millisecond // over 3 s for each queue
	for _, v := range []kmodel.Version{kmodel.V6_19, kmodel.V7_4} {
		for _, mode := range []RecoveryMode{RecoveryReissue, RecoveryQueue, RecoveryFailIO} {
			t.Run(v.String()+"/"+modeName(mode), func(t *testing.T) {
				defer func(old time.Duration) { drainTimeout = old }(drainTimeout)
				drainTimeout = 500 * time.Millisecond
				h := newModelHost(t, v)
				b := &slowBackend{gatedBackend: newGatedBackend(), delay: delay}
				p := modelParams(b, mode)
				p.Inline, p.QueueDepth = true, writes
				d, err := CreateAndServe(context.Background(), p, nil)
				if err != nil {
					t.Fatal(err)
				}
				var reqs []*kmodel.Request
				for i := range writes {
					reqs = append(reqs, h.k.Submit(d.ID, i%2, uapi.UBLK_IO_OP_WRITE, uint64(8*i), make([]byte, 4096)))
				}
				for end := time.Now().Add(modelWait); b.running.Load() == 0; time.Sleep(time.Millisecond) {
					if time.Now().After(end) {
						t.Fatal("the server did not take a write")
					}
				}
				began := time.Now()
				h.within("Detach", d.Detach)
				if took := time.Since(began); took > 2*time.Second {
					t.Errorf("Detach took %v", took)
				}
				if n := b.running.Load(); n != 0 {
					t.Errorf("%d writes still in the old backend after Detach", n)
				}
				h.become()
				d2, _ := h.recover(d.ID, newGatedBackend())
				failed := 0
				for i, r := range reqs {
					err := r.Wait(modelWait)
					switch {
					case err == nil:
					case mode != RecoveryReissue && errors.Is(err, syscall.EIO):
						failed++
					default:
						t.Errorf("write %d: %v", i, err)
					}
				}
				if mode != RecoveryReissue && failed == 0 {
					t.Error("the whole backlog was served, so the time limit was not what stopped the drain")
				}
				h.within("Close", d2.Close)
				h.wantNoDevices()
			})
		}
	}
}
