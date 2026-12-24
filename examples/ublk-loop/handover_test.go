package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"ublk.ehrlich.dev/go-ublk"
	"ublk.ehrlich.dev/go-ublk/internal/ctrl"
	"ublk.ehrlich.dev/go-ublk/internal/kmodel"
	"ublk.ehrlich.dev/go-ublk/internal/queue"
	"ublk.ehrlich.dev/go-ublk/internal/testkernel"
	"ublk.ehrlich.dev/go-ublk/internal/uapi"
)

const handoverWait = 10 * time.Second

// slowLoop sits on writes until gate is closed.
type slowLoop struct {
	*loopBackend
	gate chan struct{}
	held atomic.Int32
}

func (b *slowLoop) WriteAt(p []byte, off int64) (int, error) {
	b.held.Add(1)
	<-b.gate
	return b.loopBackend.WriteAt(p, off)
}

func waitUntil(t *testing.T, what string, f func() bool) {
	t.Helper()
	for end := time.Now().Add(handoverWait); !f(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("timed out waiting until %s", what)
		}
	}
}

// TestUpgradeSurvivesLateQuiesce upgrades ublk-loop -recovery on the kernel
// model of v6.12, whose driver runs a quiesce_work left over from the old
// server only after the new one has recovered the device (docs/KERNEL-MODEL.md).
// The new server fails. It must leave the device, and the next start must serve
// it again, with the write that was in flight all along.
func TestUpgradeSurvivesLateQuiesce(t *testing.T) {
	var k *kmodel.Kernel
	var me atomic.Pointer[kmodel.Process]
	restore := testkernel.Install(testkernel.Kernel{
		Controller: func() (*ctrl.Controller, error) { return ctrl.NewFakeController(me.Load().ControlRing, nil) },
		Queue: func(cfg queue.QueueConfig) (*queue.Queue, error) {
			p := me.Load()
			return queue.NewFakeQueue(cfg, func(n uint32) (queue.Ring, error) { return p.NewIORing(cfg.CharFd, n) })
		},
		OpenChar:  func(path string) (int, error) { return me.Load().OpenChar(path) },
		CloseChar: func(fd int) error { return k.CloseChar(fd) },
	})
	t.Cleanup(restore)
	t.Setenv("NOTIFY_SOCKET", "")

	file := filepath.Join(t.TempDir(), "backing.bin")
	data := bytes.Repeat([]byte{0xa5}, 4096)
	var held *kmodel.Request

	// The old server detaches with a write in flight. The driver schedules a
	// second quiesce_work only if it loses a race with the last ring's close,
	// so this takes a few tries.
	for try := 0; ; try++ {
		if try == 100 {
			t.Fatal("a second quiesce_work was never scheduled")
		}
		k = kmodel.New(kmodel.Config{Version: kmodel.V6_12})
		me.Store(k.Spawn())
		backing, err := openLoop(file, 1<<20, false, false)
		if err != nil {
			t.Fatal(err)
		}
		slow := &slowLoop{loopBackend: backing, gate: make(chan struct{})}
		params := ublk.DefaultParams(slow)
		params.DeviceID, params.NumQueues, params.QueueDepth = 0, 2, 4
		params.LogicalBlockSize, params.Recovery = loopBlockSize, ublk.RecoveryReissue
		old, err := ublk.CreateAndServe(context.Background(), params, nil)
		if err != nil {
			t.Fatal(err)
		}
		held = k.Submit(0, 0, uapi.UBLK_IO_OP_WRITE, 0, data)
		waitUntil(t, "the old server holds the write", func() bool { return slow.held.Load() == 1 })
		k.Hold()
		detached := make(chan error, 1)
		go func() { detached <- old.Detach() }()
		waitUntil(t, "Detach schedules quiesce_work", func() bool { return len(k.Pending()) > 0 })
		k.Step()
		close(slow.gate)
		if err := <-detached; err != nil {
			t.Fatal(err)
		}
		_ = backing.Close()
		me.Store(k.Spawn())
		waitUntil(t, "the device is quiesced", func() bool {
			info, err := getDeviceInfo(0)
			return err == nil && info.State == ublk.KernelStateQuiesced
		})
		if fmt.Sprint(k.Pending()) == "[quiesce_work]" {
			break
		}
	}

	// serve runs the real program from its command line on; up is called once
	// it is about to wait for a signal or a failure.
	serve := func(up func()) error {
		oldFlags, oldArgs, oldLifecycle := flag.CommandLine, os.Args, lifecycleFor
		defer func() { flag.CommandLine, os.Args, lifecycleFor = oldFlags, oldArgs, oldLifecycle }()
		flag.CommandLine = flag.NewFlagSet("ublk-loop", flag.ContinueOnError)
		os.Args = []string{"ublk-loop", "-id=0", "-file=" + file, "-size=1M", "-recovery"}
		lifecycleFor = func(d *ublk.Device) deviceLifecycle { up(); return d }
		ended := make(chan error, 1)
		go func() { ended <- run() }()
		select {
		case err := <-ended:
			return err
		case <-time.After(2 * handoverWait):
			t.Fatal("ublk-loop is still running")
			return nil
		}
	}

	err := serve(k.Resume)
	ids := k.DeviceIDs()
	if len(ids) != 1 {
		t.Fatalf("the new server ended with %v and the kernel has devices %v; the disk is gone", err, ids)
	}
	if err == nil || !strings.Contains(err.Error(), "is kept") {
		t.Errorf("the new server ended with %v, want it to say that the device is kept", err)
	}
	if !k.Settle(handoverWait) {
		t.Fatal("kernel work still pending")
	}

	me.Store(k.Spawn())
	err = serve(func() {
		if err := held.Wait(handoverWait); err != nil {
			t.Errorf("write in flight at the upgrade: %v", err)
		}
		got := make([]byte, len(data))
		if err := k.Submit(0, 1, uapi.UBLK_IO_OP_READ, 0, got).Wait(handoverWait); err != nil || !bytes.Equal(got, data) {
			t.Errorf("read back after the second start: %v, equal %v", err, bytes.Equal(got, data))
		}
		if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
			t.Error(err)
		}
	})
	if err != nil {
		t.Errorf("the next server ended with %v", err)
	}
	if ids := k.DeviceIDs(); len(ids) != 0 {
		t.Errorf("SIGTERM left devices %v", ids)
	}
	if v := k.Violations(); len(v) != 0 {
		t.Errorf("the driver was misused: %v", v)
	}
}
