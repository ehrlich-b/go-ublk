package ublk

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"ublk.ehrlich.dev/go-ublk/internal/ctrl"
	"ublk.ehrlich.dev/go-ublk/internal/kmodel"
	"ublk.ehrlich.dev/go-ublk/internal/queue"
	"ublk.ehrlich.dev/go-ublk/internal/testkernel"
	"ublk.ehrlich.dev/go-ublk/internal/uapi"
	"ublk.ehrlich.dev/go-ublk/internal/uring"
)

// These tests run whole devices, with the real control plane and engine,
// against the kernel model: no device, module or root is involved.

// modelWait bounds anything that should happen promptly.
const modelWait = 10 * time.Second

// modelHost is a machine running the modelled kernel. The test binary plays
// one of its processes at a time.
type modelHost struct {
	t  *testing.T
	k  *kmodel.Kernel
	me atomic.Pointer[kmodel.Process]
}

func newModelHost(t *testing.T, v kmodel.Version) *modelHost {
	t.Helper()
	return newModelHostConfig(t, kmodel.Config{Version: v})
}

func newModelHostConfig(t *testing.T, cfg kmodel.Config) *modelHost {
	t.Helper()
	h := &modelHost{t: t, k: kmodel.New(cfg)}
	h.become()
	restore := installTestKernel(testkernel.Kernel{
		Controller: func() (*ctrl.Controller, error) { return ctrl.NewFakeController(h.me.Load().ControlRing, nil) },
		Queue: func(cfg queue.QueueConfig) (*queue.Queue, error) {
			p := h.me.Load()
			return queue.NewFakeQueue(cfg, func(entries uint32) (queue.Ring, error) { return p.NewIORing(cfg.CharFd, entries) })
		},
		OpenChar:  func(path string) (int, error) { return h.me.Load().OpenChar(path) },
		CloseChar: h.k.CloseChar,
	})
	installSysfsReader(t, nil, os.ErrNotExist)
	t.Cleanup(func() {
		if why := h.k.Missing(); why != "" {
			t.Errorf("kernel model: %s", why)
		}
		if v := h.k.Violations(); len(v) > 0 {
			t.Errorf("the driver was misused: %v", v)
		}
		restore()
	})
	return h
}

// become makes the calls that follow come from a new process.
func (h *modelHost) become() *kmodel.Process {
	p := h.k.Spawn()
	h.me.Store(p)
	return p
}

// kill is SIGKILL for the server p, after which the test plays a fresh
// process. The dead server's goroutines are waited for: they still run in
// this binary, though nothing they do reaches the kernel.
func (h *modelHost) kill(p *kmodel.Process, d *Device, b *gatedBackend) {
	p.Kill()
	h.become()
	h.t.Cleanup(func() {
		b.open()
		select {
		case <-d.Done():
		case <-time.After(modelWait):
			h.t.Error("the killed server's engine is still running")
		}
	})
}

func (h *modelHost) info(id uint32) KernelDeviceInfo {
	h.t.Helper()
	info, err := GetDeviceInfo(id)
	if err != nil {
		h.t.Fatalf("GetDeviceInfo: %v", err)
	}
	return info
}

func (h *modelHost) wantState(id uint32, when string, want KernelDeviceState) {
	h.t.Helper()
	if got := h.info(id).State; got != want {
		h.t.Fatalf("%s the device is %s, want %s", when, got, want)
	}
}

func (h *modelHost) settle() {
	h.t.Helper()
	if !h.k.Settle(modelWait) {
		h.t.Fatalf("kernel work still pending: %v", h.k.Pending())
	}
}

// within runs f and fails if it does not return in time.
func (h *modelHost) within(what string, f func() error) {
	h.t.Helper()
	done := make(chan error, 1)
	go func() { done <- f() }()
	select {
	case err := <-done:
		if err != nil {
			h.t.Fatalf("%s: %v", what, err)
		}
	case <-time.After(modelWait):
		h.t.Fatalf("%s has not returned after %v", what, modelWait)
	}
}

func (h *modelHost) wantNoDevices() {
	h.t.Helper()
	ids, err := ListDevices()
	if err != nil || len(ids) != 0 {
		h.t.Fatalf("ListDevices = %v, %v; want none", ids, err)
	}
	if ids := h.k.DeviceIDs(); len(ids) != 0 {
		h.t.Fatalf("the kernel still has devices %v", ids)
	}
}

// gatedBackend can be told to sit on writes.
type gatedBackend struct {
	*MockBackend
	mu   sync.Mutex
	gate chan struct{}
	held atomic.Int32
}

func newGatedBackend() *gatedBackend { return &gatedBackend{MockBackend: NewMockBackend(1 << 20)} }

func (b *gatedBackend) shut() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.gate = make(chan struct{})
}

func (b *gatedBackend) open() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.gate != nil {
		close(b.gate)
		b.gate = nil
	}
}

func (b *gatedBackend) WriteAt(p []byte, off int64) (int, error) {
	b.mu.Lock()
	gate := b.gate
	b.mu.Unlock()
	if gate != nil {
		b.held.Add(1)
		<-gate
	}
	return b.MockBackend.WriteAt(p, off)
}

func modelParams(b Backend, mode RecoveryMode) DeviceParams {
	p := DefaultParams(b)
	p.NumQueues, p.QueueDepth, p.MaxIOSize = 2, 4, 64<<10
	p.Recovery = mode
	return p
}

// serve creates and starts a device as the current process.
func (h *modelHost) serve(b *gatedBackend, mode RecoveryMode) (*Device, *kmodel.Process) {
	h.t.Helper()
	d, err := CreateAndServe(context.Background(), modelParams(b, mode), nil)
	if err != nil {
		h.t.Fatalf("CreateAndServe: %v", err)
	}
	h.wantState(d.ID, "after CreateAndServe", KernelStateLive)
	return d, h.me.Load()
}

func (h *modelHost) recover(id uint32, b *gatedBackend) (*Device, *kmodel.Process) {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), modelWait)
	h.t.Cleanup(cancel)
	d, err := Recover(ctx, id, modelParams(b, RecoveryNone), &Options{Context: context.WithoutCancel(ctx)})
	if err != nil {
		h.t.Fatalf("Recover: %v (%s)", err, h.k.Missing())
	}
	h.wantState(id, "after Recover", KernelStateLive)
	return d, h.me.Load()
}

func (h *modelHost) write(id uint32, q int, data []byte) *kmodel.Request {
	return h.k.Submit(id, q, uapi.UBLK_IO_OP_WRITE, 0, data)
}

func (h *modelHost) roundTrip(id uint32) {
	h.t.Helper()
	data := bytes.Repeat([]byte("model"), 4096)[:8192]
	if err := h.write(id, 1, data).Wait(modelWait); err != nil {
		h.t.Fatalf("write: %v", err)
	}
	got := make([]byte, len(data))
	if err := h.k.Submit(id, 0, uapi.UBLK_IO_OP_READ, 0, got).Wait(modelWait); err != nil || !bytes.Equal(got, data) {
		h.t.Fatalf("read back: %v, equal %v", err, bytes.Equal(got, data))
	}
}

func recoveryModes(v kmodel.Version) []RecoveryMode {
	if v == kmodel.V6_12 {
		return []RecoveryMode{RecoveryReissue, RecoveryQueue}
	}
	return []RecoveryMode{RecoveryReissue, RecoveryQueue, RecoveryFailIO}
}

func modeName(m RecoveryMode) string {
	return map[RecoveryMode]string{RecoveryNone: "none", RecoveryReissue: "reissue", RecoveryQueue: "queue",
		RecoveryFailIO: "fail-io"}[m]
}

// TestKillLeavesNoDevice kills the server and deletes the device from another
// process, at every point of the kernel's own cleanup. The first points are
// the window in which the kernel reports the device live although it has no
// server.
func TestKillLeavesNoDevice(t *testing.T) {
	// How many held requests the server dies with, over both queues.
	loads := []struct {
		name string
		held int
	}{{"idle", 0}, {"in-flight", 1}, {"all-in-flight", 8}}
	for _, v := range kmodel.Versions {
		for _, mode := range append([]RecoveryMode{RecoveryNone}, recoveryModes(v)...) {
			for _, load := range loads {
				for steps := 0; steps <= 3; steps++ {
					t.Run(fmt.Sprintf("%s/%s/%s/after-%d-steps", v, modeName(mode), load.name, steps), func(t *testing.T) {
						h := newModelHost(t, v)
						b := newGatedBackend()
						d, server := h.serve(b, mode)
						if load.held > 0 {
							b.shut()
						}
						reqs := h.hold(d.ID, b, load.held)
						h.k.Hold()
						h.kill(server, d, b)
						if info := h.info(d.ID); info.State != KernelStateLive || (v != kmodel.V6_12) != (info.ServerPID == -1) {
							t.Fatalf("right after the kill: %+v; want live, and no owner from v6.19", info)
						}
						for range steps {
							h.k.Step()
						}
						h.deleteDuring(d.ID)
						for _, r := range reqs {
							if err := r.Wait(modelWait); err == nil || errors.Is(err, kmodel.ErrRequestPending) {
								t.Errorf("held request ended with %v, want an I/O error", err)
							}
						}
					})
				}
			}
		}
		t.Run(v.String()+"/never-started", func(t *testing.T) {
			for _, mode := range []RecoveryMode{RecoveryNone, RecoveryReissue} {
				h := newModelHost(t, v)
				server := h.me.Load()
				d, err := Create(modelParams(NewMockBackend(1<<20), mode), nil)
				if err != nil {
					t.Fatal(err)
				}
				server.Kill()
				h.become()
				h.settle()
				h.wantState(d.ID, "never started,", KernelStateDead)
				h.deleteDuring(d.ID)
			}
		})
		t.Run(v.String()+"/after-recovery", func(t *testing.T) {
			h := newModelHost(t, v)
			b := newGatedBackend()
			d, server := h.serve(b, RecoveryReissue)
			h.kill(server, d, b)
			h.settle()
			b2 := newGatedBackend()
			d2, server := h.recover(d.ID, b2)
			h.kill(server, d2, b2)
			h.deleteDuring(d.ID)
		})
	}
}

// hold sends n writes, over both queues, that the server will sit on.
func (h *modelHost) hold(id uint32, b *gatedBackend, n int) []*kmodel.Request {
	h.t.Helper()
	var reqs []*kmodel.Request
	for i := range n {
		reqs = append(reqs, h.write(id, i%2, make([]byte, 4096)))
	}
	for end := time.Now().Add(modelWait); int(b.held.Load()) < n; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			h.t.Fatalf("the server took %d of %d requests", b.held.Load(), n)
		}
	}
	return reqs
}

// deleteDuring finds the leftover device and deletes it while the kernel's own
// work is held as it stands, then lets that work go on.
func (h *modelHost) deleteDuring(id uint32) {
	h.t.Helper()
	ids, err := ListDevices()
	if err != nil || len(ids) != 1 || ids[0] != id {
		h.t.Fatalf("ListDevices = %v, %v; want the leftover device %d", ids, err, id)
	}
	h.within("DeleteDevice", func() error {
		done := make(chan error, 1)
		go func() { done <- DeleteDevice(id) }()
		select {
		case err := <-done:
			h.k.Resume()
			return err
		case <-time.After(10 * time.Millisecond): // it is waiting for the kernel
		}
		h.k.Resume()
		return <-done
	})
	h.settle()
	h.wantNoDevices()
}

// TestRecoverAfterKill hands the device to a new server with requests held by
// the old one and requests that arrived in between.
func TestRecoverAfterKill(t *testing.T) {
	for _, v := range kmodel.Versions {
		for _, mode := range recoveryModes(v) {
			for _, held := range []int{0, 1, 8} {
				t.Run(fmt.Sprintf("%s/%s/held-%d", v, modeName(mode), held), func(t *testing.T) {
					h := newModelHost(t, v)
					b := newGatedBackend()
					d, server := h.serve(b, mode)
					h.roundTrip(d.ID)
					if held > 0 {
						b.shut()
					}
					reqs := h.hold(d.ID, b, held)
					h.kill(server, d, b)
					h.settle()
					want := KernelStateQuiesced
					if mode == RecoveryFailIO {
						want = KernelStateFailIO
					}
					h.wantState(d.ID, "with its server gone", want)
					late := h.write(d.ID, 0, bytes.Repeat([]byte{7}, 4096))
					b2 := newGatedBackend()
					d2, _ := h.recover(d.ID, b2)
					for _, r := range reqs {
						if err := r.Wait(modelWait); (err == nil) != (mode == RecoveryReissue) {
							t.Errorf("request the old server held: %v", err)
						}
					}
					if err := late.Wait(modelWait); (err == nil) != (mode != RecoveryFailIO) {
						t.Errorf("request sent with no server: %v", err)
					}
					h.roundTrip(d.ID)
					h.within("Close", d2.Close)
					h.settle()
					h.wantNoDevices()
				})
			}
		}
	}
}

// TestRecoverDuringWindow starts the new server before the kernel has noticed
// that the old one is gone, as a supervisor restarting it does.
func TestRecoverDuringWindow(t *testing.T) {
	for _, v := range kmodel.Versions {
		t.Run(v.String(), func(t *testing.T) {
			h := newModelHost(t, v)
			b := newGatedBackend()
			d, server := h.serve(b, RecoveryReissue)
			h.k.Hold()
			h.kill(server, d, b)
			h.wantState(d.ID, "right after the kill", KernelStateLive)
			timer := time.AfterFunc(120*time.Millisecond, h.k.Resume)
			defer timer.Stop()
			d2, _ := h.recover(d.ID, newGatedBackend())
			h.roundTrip(d.ID)
			h.within("Close", d2.Close)
			h.wantNoDevices()
		})
	}
}

// TestRecoverOutlastsRequestTimeout: with every tag in flight at the crash, the
// v6.12 driver learns that the server is gone from ublk_timeout() alone (the
// model's "timeout" transition), so Recover may not give up before that. The
// timeout here is the block layer's real 30 seconds, as the driver sets none of
// its own, so the test takes that long.
func TestRecoverOutlastsRequestTimeout(t *testing.T) {
	const blockLayerDefault = 30 * time.Second
	h := newModelHostConfig(t, kmodel.Config{Version: kmodel.V6_12, RequestTimeout: blockLayerDefault})
	b := newGatedBackend()
	d, server := h.serve(b, RecoveryReissue)
	b.shut()
	held := h.hold(d.ID, b, 8)
	h.kill(server, d, b)
	start := time.Now()
	d2, err := Recover(context.Background(), d.ID, modelParams(newGatedBackend(), RecoveryNone), nil)
	took := time.Since(start)
	if err != nil {
		t.Fatalf("Recover gave up after %v: %v", took, err)
	}
	if took < blockLayerDefault-time.Second {
		t.Errorf("Recover took %v, so it did not wait for the request timeout", took)
	}
	for _, r := range held {
		if err := r.Wait(modelWait); err != nil {
			t.Errorf("request the old server held: %v", err)
		}
	}
	h.roundTrip(d.ID)
	h.within("Close", d2.Close)
	h.wantNoDevices()
}

// TestRecoverStoppedMeanwhile: another process stops or deletes the device
// while Recover waits for the old server to go. It can never be recovered then.
func TestRecoverStoppedMeanwhile(t *testing.T) {
	for _, v := range kmodel.Versions {
		for _, gone := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/deleted=%v", v, gone), func(t *testing.T) {
				h := newModelHost(t, v)
				b := newGatedBackend()
				d, server := h.serve(b, RecoveryReissue)
				h.k.Hold()
				h.kill(server, d, b)
				ended := make(chan error, 1)
				go func() {
					_, err := Recover(context.Background(), d.ID, modelParams(newGatedBackend(), RecoveryNone), nil)
					ended <- err
				}()
				select {
				case err := <-ended:
					t.Fatalf("Recover did not wait: %v", err)
				case <-time.After(120 * time.Millisecond):
				}
				want := "dead"
				if gone {
					want = "no such device"
					go func() { time.Sleep(20 * time.Millisecond); h.k.Resume() }()
					h.within("DeleteDevice", func() error { return DeleteDevice(d.ID) })
				} else {
					c, err := createController()
					if err != nil {
						t.Fatal(err)
					}
					defer func() { _ = c.Close() }()
					h.within("STOP_DEV", func() error { return c.StopDev(context.Background(), d.ID) })
				}
				select {
				case err := <-ended:
					if err == nil || !strings.Contains(err.Error(), want) && !(gone && strings.Contains(err.Error(), "dead")) {
						t.Errorf("Recover = %v, want it to say %q", err, want)
					}
				case <-time.After(modelWait):
					t.Fatal("Recover is still retrying a device that cannot be recovered")
				}
				h.k.Resume()
				h.settle()
				if !gone {
					h.deleteDuring(d.ID)
				}
				h.wantNoDevices()
			})
		}
	}
}

// TestRecoverDeletedWhileOpening: the device is deleted after Recover has
// resumed it and before Recover opens it. TestRecoverStoppedMeanwhile lands
// there now and then on a loaded host; the error has to say the same.
func TestRecoverDeletedWhileOpening(t *testing.T) {
	for _, v := range kmodel.Versions {
		t.Run(v.String(), func(t *testing.T) {
			h := newModelHost(t, v)
			b := newGatedBackend()
			d, server := h.serve(b, RecoveryReissue)
			h.kill(server, d, b)
			start := startRecoveryQueues
			defer func() { startRecoveryQueues = start }()
			startRecoveryQueues = func(next *Device) error {
				h.within("DeleteDevice", func() error { return DeleteDevice(next.ID) })
				return start(next)
			}
			_, err := Recover(context.Background(), d.ID, modelParams(newGatedBackend(), RecoveryNone), nil)
			if !errors.Is(err, syscall.ENODEV) {
				t.Errorf("Recover = %v, want ENODEV", err)
			}
			h.wantNoDevices()
		})
	}
}

// TestRecoverDeadDevice asks for a device whose server died before starting it.
// The kernel answers EBUSY for as long as the device exists, so waiting for the
// old server to go is no use and Recover has to say so at once.
func TestRecoverDeadDevice(t *testing.T) {
	for _, v := range kmodel.Versions {
		t.Run(v.String(), func(t *testing.T) {
			h := newModelHost(t, v)
			server := h.me.Load()
			d, err := Create(modelParams(NewMockBackend(1<<20), RecoveryReissue), nil)
			if err != nil {
				t.Fatal(err)
			}
			server.Kill()
			h.become()
			h.settle()
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_, err = Recover(ctx, d.ID, modelParams(NewMockBackend(1<<20), RecoveryReissue), nil)
			if err == nil || errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "dead") {
				t.Errorf("Recover of a dead device = %v, want it refused as dead without waiting", err)
			}
			h.deleteDuring(d.ID)
		})
	}
}

// TestRecoverAfterDetach is a planned handover, with a request in flight.
func TestRecoverAfterDetach(t *testing.T) {
	for _, v := range kmodel.Versions {
		for _, mode := range recoveryModes(v) {
			t.Run(v.String()+"/"+modeName(mode), func(t *testing.T) {
				h := newModelHost(t, v)
				b := newGatedBackend()
				d, _ := h.serve(b, mode)
				b.shut()
				held := h.hold(d.ID, b, 1)[0]
				time.AfterFunc(20*time.Millisecond, b.open)
				h.within("Detach", d.Detach)
				h.become()
				d2, _ := h.recover(d.ID, newGatedBackend())
				if err := held.Wait(modelWait); err != nil {
					t.Errorf("request in flight at Detach: %v", err)
				}
				h.roundTrip(d.ID)
				h.within("Close", d2.Close)
				h.wantNoDevices()
			})
		}
	}
}

// TestRecoverLateQuiesceWork is a handover on v6.12 whose driver still has a
// quiesce_work pending when it accepts the new server. Recover's pause absorbs
// it. If it is later than that the new server fails, and then the disk must
// survive: the server lets go of it with Detach and the next one takes over.
func TestRecoverLateQuiesceWork(t *testing.T) {
	try := func(t *testing.T) (*modelHost, uint32, *kmodel.Request) {
		h := newModelHost(t, kmodel.V6_12)
		b := newGatedBackend()
		d, _ := h.serve(b, RecoveryReissue)
		b.shut()
		held := h.hold(d.ID, b, 1)[0]
		h.k.Hold()
		detached := make(chan error, 1)
		go func() { detached <- d.Detach() }()
		for end := time.Now().Add(modelWait); len(h.k.Pending()) == 0; time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal("Detach scheduled no quiesce_work")
			}
		}
		h.k.Step() // the first one; it waits for the held request
		b.open()
		h.within("Detach", func() error { return <-detached })
		h.become()
		for end := time.Now().Add(modelWait); h.info(d.ID).State != KernelStateQuiesced; time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal("the device was not quiesced")
			}
		}
		return h, d.ID, held
	}
	// The driver schedules the second one only if the last ring closes before
	// the first one has cancelled that ring's commands, so it takes a few tries.
	handover := func(t *testing.T) (*modelHost, uint32, *kmodel.Request) {
		for range 100 {
			h, id, held := try(t)
			switch got := fmt.Sprint(h.k.Pending()); got {
			case "[quiesce_work]":
				return h, id, held
			case "[]":
				h.deleteDuring(id)
			default:
				t.Fatalf("pending work %s, want quiesce_work", got)
			}
		}
		t.Fatal("a second quiesce_work was never scheduled")
		return nil, 0, nil
	}
	finish := func(h *modelHost, d *Device, held *kmodel.Request) {
		h.t.Helper()
		if err := held.Wait(modelWait); err != nil {
			h.t.Errorf("request in flight at Detach: %v", err)
		}
		h.settle()
		h.wantState(d.ID, "with the late work done", KernelStateLive)
		h.roundTrip(d.ID)
		h.within("Close", d.Close)
		h.wantNoDevices()
	}
	t.Run("in the pause", func(t *testing.T) {
		h, id, held := handover(t)
		go func() {
			for !slices.ContainsFunc(h.k.Events(), func(e kmodel.Event) bool { return e.Transition == "recovery-start" }) {
				time.Sleep(time.Millisecond)
			}
			h.k.Resume()
		}()
		d, _ := h.recover(id, newGatedBackend())
		finish(h, d, held)
	})
	t.Run("after recovery", func(t *testing.T) {
		h, id, held := handover(t)
		d, _ := h.recover(id, newGatedBackend())
		h.k.Resume()
		select {
		case <-d.Done():
		case <-time.After(modelWait):
			t.Fatal("the late work did not reach the new server, so this tests nothing")
		}
		if d.Err() == nil || d.State() != DeviceStateFailed {
			t.Errorf("the new server is %s, error %v; want failed", d.State(), d.Err())
		}
		h.within("Detach of the failed device", d.Detach)
		h.within("Close after Detach", d.Close)
		h.settle()
		h.wantState(id, "after its new server failed", KernelStateQuiesced)
		h.become()
		d, _ = h.recover(id, newGatedBackend())
		finish(h, d, held)
	})
}

// TestRecoverAfterUnfinishedRecovery: a server ends while it is recovering a
// device, just after START_USER_RECOVERY or once it has fetched every tag, by
// SIGKILL or because its context is cancelled. The next one must get the
// device. On v6.12 the first case makes START_USER_RECOVERY fail from then on.
func TestRecoverAfterUnfinishedRecovery(t *testing.T) {
	for _, v := range kmodel.Versions {
		for _, mode := range recoveryModes(v) {
			for _, fetched := range []bool{false, true} {
				for _, kill := range []bool{false, true} {
					t.Run(fmt.Sprintf("%s/%s/fetched=%v/kill=%v", v, modeName(mode), fetched, kill), func(t *testing.T) {
						h := newModelHost(t, v)
						b := newGatedBackend()
						d, server := h.serve(b, mode)
						h.kill(server, d, b)
						h.settle()
						waiting := h.write(d.ID, 0, bytes.Repeat([]byte{7}, 4096))

						// Twice, as the second one has to resume and then leave
						// the device resumable too.
						for range 2 {
							recovering := h.become()
							ctx, cancel := context.WithCancel(context.Background())
							start := startRecoveryQueues
							startRecoveryQueues = func(d *Device) error {
								end := func() {
									if kill {
										recovering.Kill()
									}
									cancel()
								}
								if !fetched {
									end()
									return ctx.Err()
								}
								err := start(d)
								end()
								return err
							}
							_, err := Recover(ctx, d.ID, modelParams(newGatedBackend(), RecoveryNone), nil)
							startRecoveryQueues = start
							cancel()
							if err == nil {
								t.Fatal("the interrupted Recover succeeded")
							}
							h.become()
							h.settle()
						}

						d2, _ := h.recover(d.ID, newGatedBackend())
						if err := waiting.Wait(modelWait); (err == nil) != (mode != RecoveryFailIO) {
							t.Errorf("request sent with no server: %v", err)
						}
						h.roundTrip(d.ID)
						h.within("Close", d2.Close)
						h.wantNoDevices()
					})
				}
			}
		}
	}
}

// TestRecoverCancelledInPause cancels Recover in its pause after
// START_USER_RECOVERY, as a SIGTERM may, and starts the service again.
func TestRecoverCancelledInPause(t *testing.T) {
	h := newModelHost(t, kmodel.V6_12)
	b := newGatedBackend()
	d, server := h.serve(b, RecoveryReissue)
	h.kill(server, d, b)
	h.settle()
	h.become()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		for !h.k.Took("recovery-start") {
			time.Sleep(time.Millisecond)
		}
		cancel()
	}()
	if _, err := Recover(ctx, d.ID, modelParams(newGatedBackend(), RecoveryNone), nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled Recover = %v", err)
	}
	h.become()
	d2, err := startServer(context.Background(), d.ID, modelParams(newGatedBackend(), RecoveryReissue), nil)
	if err != nil {
		t.Fatalf("the next start: %v", err)
	}
	h.roundTrip(d.ID)
	h.within("Close", d2.Close)
	h.wantNoDevices()
}

// TestDetachAfterOutsideQuiesce: QUIESCE_DEV from another process ends the
// server's fetches, which the server sees as a failure. The device is still
// good, so the server must be able to let go of it promptly, for the next one.
func TestDetachAfterOutsideQuiesce(t *testing.T) {
	for _, v := range kmodel.Versions {
		if v == kmodel.V6_12 {
			continue // no QUIESCE_DEV
		}
		t.Run(v.String(), func(t *testing.T) {
			h := newModelHost(t, v)
			d, server := h.serve(newGatedBackend(), RecoveryReissue)
			h.become()
			c, err := createController()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = c.Close() }()
			h.within("QUIESCE_DEV", func() error { return c.QuiesceDev(context.Background(), d.ID, time.Second) })
			h.me.Store(server)
			select {
			case <-d.Done():
			case <-time.After(modelWait):
				t.Fatal("the server did not notice QUIESCE_DEV")
			}
			if d.Err() == nil {
				t.Error("Err is nil although nobody asked this server to stop")
			}
			h.within("Detach", d.Detach)
			h.settle()
			h.wantState(d.ID, "after Detach", KernelStateQuiesced)
			h.become()
			d2, _ := h.recover(d.ID, newGatedBackend())
			h.roundTrip(d.ID)
			h.within("Close", d2.Close)
			h.wantNoDevices()
		})
	}
}

// TestModelledDeviceLifecycle runs a device from creation to deletion in each
// data mode the model has.
func TestModelledDeviceLifecycle(t *testing.T) {
	for _, v := range kmodel.Versions {
		for _, userCopy := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/user-copy=%v", v, userCopy), func(t *testing.T) {
				h := newModelHost(t, v)
				p := modelParams(newGatedBackend(), RecoveryNone)
				p.EnableUserCopy = userCopy
				d, err := CreateAndServe(context.Background(), p, nil)
				if err != nil {
					t.Fatal(err)
				}
				h.roundTrip(d.ID)
				if v != kmodel.V6_12 {
					if err := d.Resize(1 << 19); err != nil {
						t.Fatalf("Resize: %v", err)
					}
				}
				h.within("Stop", d.Stop)
				h.wantState(d.ID, "after Stop", KernelStateDead)
				if err := h.write(d.ID, 0, make([]byte, 512)).Wait(modelWait); !errors.Is(err, syscall.ENXIO) {
					t.Fatalf("write to a stopped device: %v", err)
				}
				h.within("Close", d.Close)
				h.wantNoDevices()
			})
		}
	}
}

var _ uring.Ring = (*kmodel.CtrlRing)(nil)
