package ublk

import (
	"context"
	"testing"
	"time"

	"ublk.ehrlich.dev/go-ublk/internal/kmodel"
	"ublk.ehrlich.dev/go-ublk/internal/uapi"
)

// The TestKillRegress tests pin the failures the kill-point work found. They
// use only the model and test helpers, so they also compile on the revision
// before the fixes, where they fail.

// TestKillRegressDetachDrain: a planned hand-off (Detach, then Recover) on a
// kernel with QUIESCE_DEV failed requests the driver had already delivered to
// the old server, with RecoveryQueue and RecoveryFailIO. QUIESCE_DEV only stops
// new dispatch; the old server dropped what it had not looked at yet and the
// driver then ended it with EIO.
func TestKillRegressDetachDrain(t *testing.T) {
	for _, v := range []kmodel.Version{kmodel.V6_19, kmodel.V7_4} {
		for _, mode := range []RecoveryMode{RecoveryQueue, RecoveryFailIO} {
			t.Run(v.String()+"/"+modeName(mode), func(t *testing.T) {
				h := newModelHost(t, v)
				b := newGatedBackend()
				p := modelParams(b, mode)
				p.Inline = true
				d, err := CreateAndServe(context.Background(), p, nil)
				if err != nil {
					t.Fatal(err)
				}
				b.shut()
				first := h.write(d.ID, 0, make([]byte, 4096))
				for end := time.Now().Add(modelWait); b.held.Load() == 0; time.Sleep(time.Millisecond) {
					if time.Now().After(end) {
						t.Fatal("the server did not take the first write")
					}
				}
				reqs := []*kmodel.Request{first}
				for i := range 3 { // delivered, but the engine thread is in the handler
					reqs = append(reqs, h.k.Submit(d.ID, 0, uapi.UBLK_IO_OP_WRITE, uint64(8*(i+1)), make([]byte, 4096)))
				}
				opened := make(chan struct{})
				go func() {
					defer close(opened)
					for end := time.Now().Add(modelWait); !h.k.Took("quiesce") && time.Now().Before(end); {
						time.Sleep(time.Millisecond)
					}
					// Long enough for Detach to tell the engines to stop.
					time.Sleep(50 * time.Millisecond)
					b.open()
				}()
				h.within("Detach", d.Detach)
				<-opened
				h.become()
				d2, _ := h.recover(d.ID, newGatedBackend())
				for i, r := range reqs {
					if err := r.Wait(modelWait); err != nil {
						t.Errorf("request %d delivered before Detach: %v", i, err)
					}
				}
				h.within("Close", d2.Close)
				h.wantNoDevices()
			})
		}
	}
}
