package ublk

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"ublk.ehrlich.dev/go-ublk/internal/kmodel"
	"ublk.ehrlich.dev/go-ublk/internal/queue"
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

// TestKillRegressRecoveryPreparing: on v6.19.14 a server killed while
// recovering, after one queue had fetched and before the next had, left a
// device nobody could recover or delete (UBLK_IO_FLAG_CANCELED survives from
// the previous server until every tag is fetched, so the driver never cancels
// the commands of the second one). go-ublk set up and fetched one queue at a
// time, so a kill anywhere in the setup of queue 1 hit that window. It now
// prepares every queue before the first fetch.
func TestKillRegressRecoveryPreparing(t *testing.T) {
	points := []struct {
		name, step string
		nth        int // which occurrence in the recovering server
	}{
		{"asking-queue-1-affinity", "ctl:GET_QUEUE_AFFINITY:before", 2},
		{"after-queue-1-affinity", "ctl:GET_QUEUE_AFFINITY:after", 2},
		{"setting-up-queue-1-ring", "ring-setup:before", 2},
	}
	for _, point := range points {
		t.Run("killed-"+point.name, func(t *testing.T) {
			h := newModelHost(t, kmodel.V6_19)
			b := newGatedBackend()
			d, server := h.serve(b, RecoveryReissue)
			h.kill(server, d, b)
			h.settle()
			waiting := h.write(d.ID, 0, make([]byte, 4096))

			recovering := h.become()
			var seen atomic.Int32
			h.k.OnStep(func(s kmodel.Step) bool {
				return s.Proc == recovering && s.Name == point.step && int(seen.Add(1)) == point.nth
			})
			if _, err := Recover(context.Background(), d.ID, modelParams(newGatedBackend(), RecoveryNone), nil); err == nil {
				t.Fatal("the interrupted Recover succeeded")
			}
			h.k.OnStep(nil)
			if int(seen.Load()) < point.nth {
				t.Fatalf("Recover reached %s %d times, want %d", point.step, seen.Load(), point.nth)
			}
			h.become()
			h.settle()

			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			d2, err := Recover(ctx, d.ID, modelParams(newGatedBackend(), RecoveryNone), nil)
			if err != nil {
				// Nothing can release such a device, so there is nothing to clean up.
				t.Fatalf("the next server could not recover the device: %v", err)
			}
			if err := waiting.Wait(modelWait); err != nil {
				t.Errorf("request sent with no server: %v", err)
			}
			h.within("Close", d2.Close)
			h.wantNoDevices()
		})
	}
}

// TestKillRegressRecoveryQueueFails is the same window reached by an error
// instead of a kill: queue 1 cannot be set up. Recover must leave the device
// for the next server, which on v6.19.14 it can only if queue 0 never fetched.
func TestKillRegressRecoveryQueueFails(t *testing.T) {
	h := newModelHost(t, kmodel.V6_19)
	b := newGatedBackend()
	d, server := h.serve(b, RecoveryReissue)
	h.kill(server, d, b)
	h.settle()
	waiting := h.write(d.ID, 0, make([]byte, 4096))

	h.become()
	refused := errors.New("no queue for you")
	start := startRecoveryQueues
	startRecoveryQueues = func(d *Device) error {
		d.startHooks = &startTestHooks{newQueue: func(cfg queue.QueueConfig) (deviceQueue, error) {
			if cfg.QueueID == 1 {
				return nil, refused
			}
			return newDeviceQueue(cfg)
		}}
		return start(d)
	}
	_, err := Recover(context.Background(), d.ID, modelParams(newGatedBackend(), RecoveryNone), nil)
	startRecoveryQueues = start
	if !errors.Is(err, refused) {
		t.Fatalf("Recover = %v", err)
	}
	h.become()
	h.settle()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	d2, err := Recover(ctx, d.ID, modelParams(newGatedBackend(), RecoveryNone), nil)
	if err != nil {
		t.Fatalf("the next server could not recover the device: %v", err)
	}
	if err := waiting.Wait(modelWait); err != nil {
		t.Errorf("request sent with no server: %v", err)
	}
	h.within("Close", d2.Close)
	h.wantNoDevices()
}

// killRegressions are the points of TestKillAnywhere's table that fail on the
// revision before the fixes (971fe3a), by name: 48 lose I/O across a hand-off
// without a drain, 7 leave a v6.19.14 device that cannot be recovered.
var killRegressions = []string{
	"v6.19.14 reissue hand-off user-copy goroutine handler window=5 server1@ctl:GET_QUEUE_AFFINITY:before queue=1",
	"v6.19.14 reissue hand-off copy goroutine handler window=5 server1@ctl:GET_QUEUE_AFFINITY:after queue=1",
	"v6.19.14 reissue hand-off user-copy goroutine handler window=5 server1@ring-setup:before nth=2",
	"v6.19.14 reissue mid-stream copy goroutine handler window=1 write others-done server0@write:torn req=12 server1@ctl:GET_QUEUE_AFFINITY:before queue=1",
	"v6.19.14 reissue mid-stream copy goroutine handler window=1 write others-done server0@write:torn req=12 server1@ring-setup:before nth=2",
	"v6.19.14 reissue mid-stream copy goroutine handler window=1 fua others-done server0@fua:before-sync req=8 server1@ctl:GET_QUEUE_AFFINITY:before queue=1",
	"v6.19.14 reissue mid-stream copy goroutine handler window=1 fua others-done server0@fua:before-sync req=8 server1@ring-setup:before nth=2",
	"v6.19.14 queue hand-off copy inline handler window=5 server0@commit:before queue=0 nth=3",
	"v6.19.14 queue hand-off copy inline handler window=5 server0@commit:after queue=1 nth=3",
	"v6.19.14 queue hand-off copy inline handler window=5 server1@ctl:GET_DEV_INFO:before",
	"v6.19.14 queue hand-off copy inline handler window=5 server1@ctl:GET_DEV_INFO:after",
	"v6.19.14 queue hand-off copy inline handler window=5 server1@ctl:GET_PARAMS:before",
	"v6.19.14 queue hand-off copy inline handler window=5 server1@ctl:GET_PARAMS:after",
	"v6.19.14 queue hand-off copy inline handler window=5 server1@ctl:START_USER_RECOVERY:before",
	"v6.19.14 queue hand-off copy inline handler window=5 server1@ctl:START_USER_RECOVERY:after",
	"v6.19.14 queue hand-off copy inline handler window=5 server1@ctl:GET_FEATURES:before",
	"v6.19.14 queue hand-off copy inline handler window=5 server1@ctl:GET_FEATURES:after",
	"v6.19.14 queue hand-off copy inline handler window=5 server1@ctl:END_USER_RECOVERY:before",
	"v6.19.14 queue hand-off copy inline handler window=5 server1@ctl:END_USER_RECOVERY:after",
	"v6.19.14 fail-io hand-off copy inline handler window=5 server0@commit:before queue=0 nth=3",
	"v6.19.14 fail-io hand-off copy inline handler window=5 server0@commit:after queue=1 nth=3",
	"v6.19.14 fail-io hand-off copy inline handler window=5 server1@ctl:GET_DEV_INFO:before",
	"v6.19.14 fail-io hand-off copy inline handler window=5 server1@ctl:GET_DEV_INFO:after",
	"v6.19.14 fail-io hand-off copy inline handler window=5 server1@ctl:GET_PARAMS:before",
	"v6.19.14 fail-io hand-off copy inline handler window=5 server1@ctl:GET_PARAMS:after",
	"v6.19.14 fail-io hand-off copy inline handler window=5 server1@ctl:START_USER_RECOVERY:before",
	"v6.19.14 fail-io hand-off copy inline handler window=5 server1@ctl:START_USER_RECOVERY:after",
	"v6.19.14 fail-io hand-off copy inline handler window=5 server1@ctl:GET_FEATURES:before",
	"v6.19.14 fail-io hand-off copy inline handler window=5 server1@ctl:GET_FEATURES:after",
	"v6.19.14 fail-io hand-off copy inline handler window=5 server1@ctl:END_USER_RECOVERY:before",
	"v6.19.14 fail-io hand-off copy inline handler window=5 server1@ctl:END_USER_RECOVERY:after",
	"v7.4 queue hand-off copy inline handler window=5 server0@commit:before queue=0 nth=3",
	"v7.4 queue hand-off copy inline handler window=5 server0@commit:after queue=1 nth=3",
	"v7.4 queue hand-off copy inline handler window=5 server1@ctl:GET_DEV_INFO:before",
	"v7.4 queue hand-off copy inline handler window=5 server1@ctl:GET_DEV_INFO:after",
	"v7.4 queue hand-off copy inline handler window=5 server1@ctl:GET_PARAMS:before",
	"v7.4 queue hand-off copy inline handler window=5 server1@ctl:GET_PARAMS:after",
	"v7.4 queue hand-off copy inline handler window=5 server1@ctl:START_USER_RECOVERY:before",
	"v7.4 queue hand-off copy inline handler window=5 server1@ctl:START_USER_RECOVERY:after",
	"v7.4 queue hand-off copy inline handler window=5 server1@ctl:GET_FEATURES:before",
	"v7.4 queue hand-off copy inline handler window=5 server1@ctl:GET_FEATURES:after",
	"v7.4 queue hand-off copy inline handler window=5 server1@ctl:END_USER_RECOVERY:before",
	"v7.4 queue hand-off copy inline handler window=5 server1@ctl:END_USER_RECOVERY:after",
	"v7.4 fail-io hand-off copy inline handler window=5 server0@commit:before queue=0 nth=3",
	"v7.4 fail-io hand-off copy inline handler window=5 server0@commit:after queue=1 nth=3",
	"v7.4 fail-io hand-off copy inline handler window=5 server1@ctl:GET_DEV_INFO:before",
	"v7.4 fail-io hand-off copy inline handler window=5 server1@ctl:GET_DEV_INFO:after",
	"v7.4 fail-io hand-off copy inline handler window=5 server1@ctl:GET_PARAMS:before",
	"v7.4 fail-io hand-off copy inline handler window=5 server1@ctl:GET_PARAMS:after",
	"v7.4 fail-io hand-off copy inline handler window=5 server1@ctl:START_USER_RECOVERY:before",
	"v7.4 fail-io hand-off copy inline handler window=5 server1@ctl:START_USER_RECOVERY:after",
	"v7.4 fail-io hand-off copy inline handler window=5 server1@ctl:GET_FEATURES:before",
	"v7.4 fail-io hand-off copy inline handler window=5 server1@ctl:GET_FEATURES:after",
	"v7.4 fail-io hand-off copy inline handler window=5 server1@ctl:END_USER_RECOVERY:before",
	"v7.4 fail-io hand-off copy inline handler window=5 server1@ctl:END_USER_RECOVERY:after",
}

// TestKillRegressPoints runs those points.
func TestKillRegressPoints(t *testing.T) {
	points, _, _ := killPoints()
	byName := map[string]killPoint{}
	for _, p := range points {
		byName[p.String()] = p
	}
	for i, name := range killRegressions {
		t.Run(fmt.Sprintf("%02d", i+1), func(t *testing.T) {
			p, ok := byName[name]
			if !ok {
				t.Fatalf("no such kill point: %s", name)
			}
			fails := newKillRun(t, p, honest, "").run()
			for _, f := range fails {
				t.Error(f)
			}
			if len(fails) > 0 {
				t.Log("point: ", p)
			}
		})
	}
}
