package ublk

import (
	"context"
	"encoding/binary"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"ublk.ehrlich.dev/go-ublk/internal/ctrl"
	"ublk.ehrlich.dev/go-ublk/internal/kmodel"
	"ublk.ehrlich.dev/go-ublk/internal/logging"
	"ublk.ehrlich.dev/go-ublk/internal/uapi"
	"ublk.ehrlich.dev/go-ublk/internal/uring"
)

type cleanupResult int32

func (r cleanupResult) Value() int32     { return int32(r) }
func (r cleanupResult) UserData() uint64 { return 0 }
func (r cleanupResult) Error() error {
	if r < 0 {
		return syscall.Errno(-r)
	}
	return nil
}

//go:nocheckptr
func cleanupBuffer(cmd *uapi.UblksrvCtrlCmd) []byte {
	return unsafe.Slice((*byte)(*(*unsafe.Pointer)(unsafe.Pointer(&cmd.Addr))), int(cmd.Len))
}

type cleanupLedger struct {
	mu                                     sync.Mutex
	devices, dels, sets, created, released int
	unknown                                uint32
	blocked                                uint32
	entered, release                       chan struct{}
	failAdd                                bool
	failSet                                bool
	failDel                                int
	params                                 []byte
	probeEntered, probeRelease             chan struct{}
	probeCount                             atomic.Int32
	cleanupTimeout                         time.Duration
	probeAbandoned                         chan struct{}
	model                                  *kmodel.Process // GOUBLK_KMODEL=1
}
type cleanupRing struct {
	uring.Ring
	ledger *cleanupLedger
}

func (r *cleanupRing) Close() error { return nil }
func (r *cleanupRing) SubmitCtrlCmdContext(_ context.Context, op uint32, cmd *uapi.UblksrvCtrlCmd, data uint64) (uring.Result, error) {
	return r.SubmitCtrlCmd(op, cmd, data)
}
func (r *cleanupRing) SubmitCtrlCmd(op uint32, cmd *uapi.UblksrvCtrlCmd, _ uint64) (uring.Result, error) {
	l := r.ledger
	if op == uapi.UBLK_U_CMD_GET_DEV_INFO && l.probeEntered != nil && l.probeCount.Add(1) == 1 {
		close(l.probeEntered)
		<-l.probeRelease
		return nil, uring.ErrCtrlTimeout
	}
	if op == l.blocked {
		close(l.entered)
		<-l.release
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if op == l.unknown {
		return nil, uring.ErrCtrlTimeout
	}
	if kmodel.Enabled() {
		return l.fromModel(op, cmd)
	}
	switch op {
	case uapi.UBLK_U_CMD_GET_FEATURES:
		binary.LittleEndian.PutUint64(cleanupBuffer(cmd), ^uint64(0))
	case uapi.UBLK_U_CMD_ADD_DEV:
		if l.failAdd {
			return cleanupResult(-int32(l.fault(op))), nil
		}
		buf := cleanupBuffer(cmd)
		var info uapi.UblksrvCtrlDevInfo
		_ = uapi.Unmarshal(buf, &info)
		info.DevID = 42
		copy(buf, uapi.Marshal(&info))
		l.devices++
	case uapi.UBLK_U_CMD_SET_PARAMS:
		l.sets++
		if l.failSet {
			return cleanupResult(-int32(l.fault(op))), nil
		}
		l.params = append([]byte(nil), cleanupBuffer(cmd)...)
	case uapi.UBLK_U_CMD_GET_PARAMS:
		copy(cleanupBuffer(cmd), l.params)
	case uapi.UBLK_U_CMD_DEL_DEV:
		l.dels++
		if l.failDel > 0 {
			l.failDel--
			return cleanupResult(-int32(l.fault(op))), nil
		}
		l.devices--
	}
	return cleanupResult(0), nil
}

// fromModel answers a command from the kernel model and keeps the counts the
// tests read. The injected faults still come first.
func (l *cleanupLedger) fromModel(op uint32, cmd *uapi.UblksrvCtrlCmd) (uring.Result, error) {
	if l.model == nil {
		l.model = kmodel.New(kmodel.Config{Version: kmodel.V7_4}).Spawn()
	}
	fault := syscall.Errno(0)
	switch op {
	case uapi.UBLK_U_CMD_ADD_DEV:
		if l.failAdd {
			fault = l.fault(op)
		}
	case uapi.UBLK_U_CMD_SET_PARAMS:
		l.sets++
		if l.failSet {
			fault = l.fault(op)
		}
	case uapi.UBLK_U_CMD_DEL_DEV:
		l.dels++
		if l.failDel > 0 {
			l.failDel--
			fault = l.fault(op)
		}
	}
	if fault != 0 {
		return cleanupResult(-int32(fault)), nil
	}
	ring, err := l.model.ControlRing()
	if err != nil {
		return nil, err
	}
	res, err := ring.SubmitCtrlCmd(op, cmd, 0)
	l.devices = len(l.model.Kernel().DeviceIDs())
	return res, err
}

// fault is the errno an injected failure of op carries, one the driver returns.
func (l *cleanupLedger) fault(op uint32) syscall.Errno {
	if op == uapi.UBLK_U_CMD_SET_PARAMS {
		return syscall.EACCES
	}
	return syscall.EINTR // ADD_DEV and DEL_DEV sleep killably
}

func (l *cleanupLedger) snapshot() (int, int, int, int, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.devices, l.dels, l.sets, l.created, l.released
}

type probeLogBarrier struct {
	ch   chan struct{}
	once sync.Once
}

func (b *probeLogBarrier) Write(p []byte) (int, error) {
	if strings.Contains(string(p), "control command abandoned by context") && strings.Contains(string(p), "op=GET_DEV_INFO") {
		b.once.Do(func() { close(b.ch) })
	}
	return len(p), nil
}

func (l *cleanupLedger) setup(t *testing.T) {
	t.Helper()
	old := createCreationController
	createCreationController = func() (creationController, error) {
		timeout := l.cleanupTimeout
		if timeout == 0 {
			timeout = 30 * time.Second
		}
		c, err := ctrl.NewFakeController(func() (uring.Ring, error) {
			l.mu.Lock()
			l.created++
			l.mu.Unlock()
			return &cleanupRing{ledger: l}, nil
		}, func() { l.mu.Lock(); l.released++; l.mu.Unlock() }, timeout)
		if err == nil && l.probeAbandoned != nil {
			c.SetLogger(logging.NewLogger(&logging.Config{Level: logging.LevelWarn, Output: &probeLogBarrier{ch: l.probeAbandoned}}))
		}
		return c, err
	}
	t.Cleanup(func() { createCreationController = old })
}
func awaitEvent(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(3 * time.Second):
		t.Fatal("timeout")
	}
}
func receipt(t *testing.T, err error) *CreationCleanup {
	t.Helper()
	var e *CreationError
	if !errors.As(err, &e) || e.Cleanup == nil {
		t.Fatalf("missing cleanup: %v", err)
	}
	return e.Cleanup
}
func awaitReceipt(t *testing.T, c *CreationCleanup) CreationCleanupResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	r, err := c.Wait(ctx)
	if err != nil {
		t.Fatalf("wait: %+v %v", r, err)
	}
	return r
}
func awaitReleased(t *testing.T, l *cleanupLedger) {
	t.Helper()
	until := time.Now().Add(3 * time.Second)
	for time.Now().Before(until) {
		_, _, _, a, b := l.snapshot()
		if a == b {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("resources: %+v", l)
}
func TestCreateCleanupPublicController(t *testing.T) {
	for _, tc := range []struct {
		name                      string
		op                        uint32
		failAdd, failSet, failDel bool
	}{
		{"late ADD success", uapi.UBLK_U_CMD_ADD_DEV, false, false, false}, {"late ADD failure", uapi.UBLK_U_CMD_ADD_DEV, true, false, false}, {"late SET success", uapi.UBLK_U_CMD_SET_PARAMS, false, false, false}, {"late SET failure", uapi.UBLK_U_CMD_SET_PARAMS, false, true, false}, {"DEL retry", uapi.UBLK_U_CMD_SET_PARAMS, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := &cleanupLedger{blocked: tc.op, entered: make(chan struct{}), release: make(chan struct{}), failAdd: tc.failAdd, failSet: tc.failSet}
			if tc.failDel {
				l.failDel = 1
			}
			l.setup(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			result := make(chan error, 1)
			go func() { _, err := CreateContext(ctx, DefaultParams(NewMockBackend(1<<20)), nil); result <- err }()
			awaitEvent(t, l.entered)
			cancel()
			err := <-result
			if !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			c := receipt(t, err)
			if r := c.Result(); r.State != CreationCleanupPending {
				t.Fatalf("early %+v", r)
			}
			n, d, _, a, b := l.snapshot()
			if d != 0 || a == b || (tc.op == uapi.UBLK_U_CMD_ADD_DEV && n != 0) || (tc.op == uapi.UBLK_U_CMD_SET_PARAMS && n != 1) {
				t.Fatalf("pending ledger: %d %d resources %d/%d", n, d, a, b)
			}
			waitCtx, stop := context.WithTimeout(context.Background(), time.Millisecond)
			defer stop()
			if r, e := c.Wait(waitCtx); !errors.Is(e, context.DeadlineExceeded) || r.State != CreationCleanupPending {
				t.Fatalf("pending wait %+v %v", r, e)
			}
			close(l.release)
			r := awaitReceipt(t, c)
			if tc.failAdd {
				if r.State != CreationCleanupNoDevice || !errors.Is(r.Err, syscall.EINTR) {
					t.Fatalf("ADD %+v", r)
				}
			} else if tc.failDel {
				if r.State != CreationCleanupFailed || !errors.Is(r.Err, syscall.EINTR) {
					t.Fatalf("DEL %+v", r)
				}
				n, d, _, _, _ = l.snapshot()
				if n != 1 || d != 1 {
					t.Fatalf("retry ledger %d %d", n, d)
				}
				cctx, stop := context.WithTimeout(context.Background(), 3*time.Second)
				defer stop()
				r, err = c.Retry(cctx)
				if err != nil || r.State != CreationCleanupDeleted {
					t.Fatalf("retry %+v %v", r, err)
				}
			} else if r.State != CreationCleanupDeleted {
				t.Fatalf("cleanup %+v", r)
			}
			awaitReleased(t, l)
			n, d, _, a, b = l.snapshot()
			want := 1
			if tc.failAdd {
				want = 0
			}
			if tc.failDel {
				want = 2
			}
			if n != 0 || d != want || a != b {
				t.Fatalf("final ledger %d DEL %d resources %d/%d", n, d, a, b)
			}
		})
	}
	t.Run("validation and success", func(t *testing.T) {
		l := &cleanupLedger{}
		l.setup(t)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := CreateContext(ctx, DefaultParams(NewMockBackend(1<<20)), nil)
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		n, d, _, a, _ := l.snapshot()
		if n != 0 || d != 0 || a != 0 {
			t.Fatal("opened before validation")
		}
		dev, err := CreateContext(context.Background(), DefaultParams(NewMockBackend(1<<20)), nil)
		if err != nil || dev == nil {
			t.Fatalf("%v %v", dev, err)
		}
		awaitReleased(t, l)
		n, d, s, _, _ := l.snapshot()
		if n != 1 || d != 0 || s != 1 {
			t.Fatalf("success %d %d %d", n, d, s)
		}
	})
}

func TestCreateCleanupConcurrentCompletion(t *testing.T) {
	for i := 0; i < 30; i++ {
		l := &cleanupLedger{blocked: uapi.UBLK_U_CMD_ADD_DEV, entered: make(chan struct{}), release: make(chan struct{})}
		l.setup(t)
		ctx, cancel := context.WithCancel(context.Background())
		result := make(chan struct {
			d   *Device
			err error
		}, 1)
		go func() {
			d, err := CreateContext(ctx, DefaultParams(NewMockBackend(1<<20)), nil)
			result <- struct {
				d   *Device
				err error
			}{d, err}
		}()
		awaitEvent(t, l.entered)
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); <-start; cancel() }()
		go func() { defer wg.Done(); <-start; close(l.release) }()
		close(start)
		wg.Wait()
		got := <-result
		if got.err != nil {
			if !errors.Is(got.err, context.Canceled) {
				t.Fatal(got.err)
			}
			var ce *CreationError
			if errors.As(got.err, &ce) {
				r := awaitReceipt(t, ce.Cleanup)
				if r.State != CreationCleanupDeleted {
					t.Fatal(r)
				}
			}
		}
		awaitReleased(t, l)
		n, d, _, a, b := l.snapshot()
		if a != b || d > 1 || (got.err != nil && n != 0) || (got.err == nil && (got.d == nil || n != 1 || d != 0)) {
			t.Fatalf("iteration %d: dev=%v err=%v ledger=%d/%d resources=%d/%d", i, got.d, got.err, n, d, a, b)
		}
	}
}

// An unreaped mutation must never be followed by a speculative deletion.
func TestCreateCleanupUnknownOutcome(t *testing.T) {
	for _, op := range []uint32{uapi.UBLK_U_CMD_ADD_DEV, uapi.UBLK_U_CMD_SET_PARAMS} {
		t.Run(map[uint32]string{uapi.UBLK_U_CMD_ADD_DEV: "ADD", uapi.UBLK_U_CMD_SET_PARAMS: "SET"}[op], func(t *testing.T) {
			l := &cleanupLedger{unknown: op}
			l.setup(t)
			_, err := CreateContext(context.Background(), DefaultParams(NewMockBackend(1<<20)), nil)
			if !errors.Is(err, uring.ErrCtrlTimeout) {
				t.Fatal(err)
			}
			c := receipt(t, err)
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
			defer cancel()
			r, e := c.Retry(ctx)
			if !errors.Is(e, context.DeadlineExceeded) || r.State != CreationCleanupPending {
				t.Fatalf("unresolved %+v %v", r, e)
			}
			n, d, _, a, b := l.snapshot()
			want := 0
			if op == uapi.UBLK_U_CMD_SET_PARAMS {
				want = 1
			}
			if n != want || d != 0 || a <= b {
				t.Fatalf("unresolved ledger %d/%d resources %d/%d", n, d, a, b)
			}
		})
	}
}

// A delayed, unreaped privilege probe must not strand the public receipt.
func TestCreateCleanupDelayedUnknownProbeCanRetry(t *testing.T) {
	l := &cleanupLedger{blocked: uapi.UBLK_U_CMD_ADD_DEV, entered: make(chan struct{}), release: make(chan struct{}), probeEntered: make(chan struct{}), probeRelease: make(chan struct{}), probeAbandoned: make(chan struct{}), cleanupTimeout: 20 * time.Millisecond}
	l.setup(t)
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { _, err := CreateContext(ctx, DefaultParams(NewMockBackend(1<<20)), nil); result <- err }()
	awaitEvent(t, l.entered)
	cancel()
	c := receipt(t, <-result)
	close(l.release)
	awaitEvent(t, l.probeEntered)
	awaitEvent(t, l.probeAbandoned)
	close(l.probeRelease)
	r := awaitReceipt(t, c)
	if r.State != CreationCleanupFailed || !errors.Is(r.Err, context.DeadlineExceeded) {
		t.Fatalf("probe: %+v", r)
	}
	if n, d, _, _, _ := l.snapshot(); n != 1 || d != 0 {
		t.Fatalf("before retry: devices=%d DEL=%d", n, d)
	}
	retryCtx, stop := context.WithTimeout(context.Background(), 3*time.Second)
	defer stop()
	r, err := c.Retry(retryCtx)
	if err != nil || r.State != CreationCleanupDeleted {
		t.Fatalf("retry: %+v %v", r, err)
	}
	if n, d, _, a, b := l.snapshot(); n != 0 || d != 1 || a != b+1 {
		t.Fatalf("after retry: devices=%d DEL=%d resources=%d/%d (one unreaped probe retained)", n, d, a, b)
	}
}
