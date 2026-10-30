package ublk

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/ehrlich-b/go-ublk/internal/ctrl"
	"github.com/ehrlich-b/go-ublk/internal/uapi"
	"github.com/ehrlich-b/go-ublk/internal/uring"
)

type independentRing struct {
	uring.Ring
	mu        sync.Mutex
	events    []string
	infos     int
	closes    int
	abandoned int
	queues    int
	start     func(context.Context) (uring.Result, error)
	end       func(context.Context) (uring.Result, error)
	info      func(context.Context, int) (uring.Result, error)
}

func (r *independentRing) add(s string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, s)
}
func (r *independentRing) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, "ring.close")
	r.closes++
	return nil
}
func (r *independentRing) snapshot() (int, int, int, []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.closes, r.queues, r.abandoned, append([]string(nil), r.events...)
}
func (r *independentRing) SubmitCtrlCmd(op uint32, cmd *uapi.UblksrvCtrlCmd, ud uint64) (uring.Result, error) {
	return r.SubmitCtrlCmdContext(context.Background(), op, cmd, ud)
}

// The only unsafe boundary models the driver's copy_to_user into mmap memory.
func independentBuffer(cmd *uapi.UblksrvCtrlCmd) []byte {
	addr := *(*unsafe.Pointer)(unsafe.Pointer(&cmd.Addr))
	return unsafe.Slice((*byte)(addr), int(cmd.Len))[int(cmd.DevPathLen):]
}
func (r *independentRing) SubmitCtrlCmdContext(ctx context.Context, op uint32, cmd *uapi.UblksrvCtrlCmd, _ uint64) (uring.Result, error) {
	switch op {
	case uapi.UBLK_U_CMD_GET_DEV_INFO:
		r.mu.Lock()
		r.infos++
		n := r.infos
		r.events = append(r.events, fmt.Sprintf("info.%d", n))
		r.mu.Unlock()
		if r.info != nil {
			if res, err := r.info(ctx, n); err != nil {
				return res, err
			}
		}
		copy(independentBuffer(cmd), uapi.Marshal(&uapi.UblksrvCtrlDevInfo{NrHwQueues: 1, QueueDepth: 8, MaxIOBufBytes: 4096, DevID: 42, Flags: uapi.UBLK_F_USER_RECOVERY}))
	case uapi.UBLK_U_CMD_GET_PARAMS:
		r.add("params")
		p := &uapi.UblkParams{Len: uapi.UblkParamsSize, Types: uapi.UBLK_PARAM_TYPE_BASIC}
		p.Basic.LogicalBSShift = 9
		p.Basic.DevSectors = 8
		copy(independentBuffer(cmd), uapi.Marshal(p))
	case uapi.UBLK_U_CMD_START_USER_RECOVERY:
		r.add("start")
		if r.start != nil {
			return r.start(ctx)
		}
	case uapi.UBLK_U_CMD_END_USER_RECOVERY:
		r.add("end")
		if r.end != nil {
			return r.end(ctx)
		}
	case uapi.UBLK_U_CMD_STOP_DEV:
		r.add("stop")
	default:
		panic(fmt.Sprintf("unexpected command: %#x", op))
	}
	return independentResult(0), nil
}

type independentResult int32

func (r independentResult) Value() int32     { return int32(r) }
func (r independentResult) UserData() uint64 { return 0 }
func (r independentResult) Error() error     { return nil }

type independentEndProxy struct {
	*ctrl.Controller
	endCall func(context.Context, uint32, int) error
}

func (p independentEndProxy) EndUserRecovery(ctx context.Context, id uint32, pid int) error {
	return p.endCall(ctx, id, pid)
}

func independentFixture(t *testing.T, r *independentRing) *ctrl.Controller {
	t.Helper()
	c, err := ctrl.IndependentReviewController(r, r.add)
	if err != nil {
		t.Fatal(err)
	}
	oldOpen, oldStart, oldAbandon := openRecoveryController, startRecoveryQueues, abandonRecoveryQueues
	openRecoveryController = func() (recoveryController, error) { r.add("control.open"); return c, nil }
	startRecoveryQueues = func(*Device) error {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.events = append(r.events, "queues.open")
		r.queues++
		return nil
	}
	abandonRecoveryQueues = func(*Device) error {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.events = append(r.events, "queues.abandon")
		r.abandoned++
		return nil
	}
	t.Cleanup(func() {
		openRecoveryController, startRecoveryQueues, abandonRecoveryQueues = oldOpen, oldStart, oldAbandon
	})
	return c
}
func independentAwait(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(time.Second):
		t.Fatal("event barrier timed out")
	}
}
func independentError(t *testing.T, ch <-chan error) error {
	t.Helper()
	select {
	case err := <-ch:
		return err
	case <-time.After(time.Second):
		t.Fatal("Recover exceeded return bound")
		return nil
	}
}
func independentRetained(t *testing.T, c *ctrl.Controller) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		recoveryUnknown.Lock()
		found := false
		for _, owner := range recoveryUnknown.owners {
			if owner.c == c {
				found = true
			}
		}
		recoveryUnknown.Unlock()
		if found {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("unknown controller was not retained")
}

func independentOwnership(t *testing.T, events []string, retained bool) {
	t.Helper()
	fds, unmaps := []int{}, 0
	for _, event := range events {
		var fd int
		if n, _ := fmt.Sscanf(event, "slot.fd.%d", &fd); n == 1 {
			fds = append(fds, fd)
		}
		if event == "slot.unmap" {
			unmaps++
		}
	}
	if len(fds) != 1 {
		t.Fatalf("expected one slot: %v", events)
	}
	_, err := unix.FcntlInt(uintptr(fds[0]), unix.F_GETFD, 0)
	if retained && (err != nil || unmaps != 0) {
		t.Fatalf("slot not retained: fd=%v unmaps=%d events=%v", err, unmaps, events)
	}
	if !retained && (!errors.Is(err, syscall.EBADF) || unmaps != 1) {
		t.Fatalf("slot not released: fd=%v unmaps=%d events=%v", err, unmaps, events)
	}
}

func TestIndependentRecoveryTransportRetention(t *testing.T) {
	for _, phase := range []string{"start", "end"} {
		for _, late := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/late=%v", phase, late), func(t *testing.T) {
				r := &independentRing{}
				c := independentFixture(t, r)
				entered, release := make(chan struct{}), make(chan struct{})
				unknown := errors.Join(syscall.EIO, uring.ErrCtrlTimeout)
				fn := func(context.Context) (uring.Result, error) {
					close(entered)
					if late {
						<-release
					}
					return nil, unknown
				}
				if phase == "start" {
					r.start = fn
				} else {
					r.end = fn
				}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				result := make(chan error, 1)
				go func() { _, err := Recover(ctx, 42, DefaultParams(contextBackend{}), nil); result <- err }()
				independentAwait(t, entered)
				if late {
					cancel()
				}
				err := independentError(t, result)
				if !errors.Is(err, ErrRecoveryOutcomeUnknown) {
					t.Fatalf("missing explicit unknown result: %v", err)
				}
				if late {
					closes, _, abandoned, events := r.snapshot()
					if closes != 0 || abandoned != 0 {
						t.Fatalf("resources changed before pending result: %v", events)
					}
					close(release)
				} else if !errors.Is(err, syscall.EIO) {
					t.Fatalf("lost primary error: %v", err)
				}
				independentRetained(t, c)
				closes, queues, abandoned, events := r.snapshot()
				t.Logf("error=%v; ring_closes=%d queue_allocations=%d queue_abandons=%d; ledger=%v", err, closes, queues, abandoned, events)
				if closes != 0 {
					t.Errorf("exact control transport was closed while published %s outcome remains unknown", phase)
				}
				if abandoned != 0 {
					t.Errorf("queues abandoned while outcome unknown")
				}
				independentOwnership(t, events, true)
			})
		}
	}
}

func TestIndependentRecoveryProbeNotTransition(t *testing.T) {
	r := &independentRing{}
	c := independentFixture(t, r)
	entered, release := make(chan struct{}), make(chan struct{})
	r.info = func(_ context.Context, n int) (uring.Result, error) {
		if n == 4 {
			close(entered)
			<-release
		}
		return independentResult(0), nil
	}
	proxy := independentEndProxy{Controller: c}
	proxy.endCall = func(ctx context.Context, id uint32, pid int) error {
		err := c.EndUserRecovery(ctx, id, pid)
		var p interface {
			error
			Done() <-chan struct{}
			Result() error
		}
		if !errors.As(err, &p) {
			return err
		}
		close(release)
		independentAwait(t, p.Done())
		if p.Result() != nil {
			t.Errorf("probe did not finish successfully: %v", p.Result())
		}
		return err
	}
	openRecoveryController = func() (recoveryController, error) { return proxy, nil }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		d, err := Recover(ctx, 42, DefaultParams(contextBackend{}), nil)
		if d != nil {
			result <- fmt.Errorf("running device returned without END: %w", err)
			return
		}
		result <- err
	}()
	independentAwait(t, entered)
	cancel()
	err := independentError(t, result)
	closes, queues, abandoned, events := r.snapshot()
	t.Logf("error=%v; ledger=%v", err, events)
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrRecoveryOutcomeUnknown) || closes != 1 || queues != 1 || abandoned != 1 {
		t.Fatalf("probe treated as transition or cleanup missed: %v", events)
	}
	for _, e := range events {
		if e == "end" {
			t.Fatal("END was submitted despite failed prerequisite")
		}
	}
}

func TestIndependentRecoveryUnsubmittedCleanup(t *testing.T) {
	r := &independentRing{}
	c := independentFixture(t, r)
	openRecoveryController = func() (recoveryController, error) {
		return independentEndProxy{c, func(context.Context, uint32, int) error {
			return &ctrl.Error{Op: "END_USER_RECOVERY", Err: context.Canceled}
		}}, nil
	}
	d, err := Recover(context.Background(), 42, DefaultParams(contextBackend{}), nil)
	closes, queues, abandoned, events := r.snapshot()
	t.Logf("device=%v error=%v; ledger=%v", d != nil, err, events)
	if d != nil || !errors.Is(err, context.Canceled) || errors.Is(err, ErrRecoveryOutcomeUnknown) || closes != 1 || queues != 1 || abandoned != 1 {
		t.Fatal("unsubmitted END did not clean up")
	}
}

func TestIndependentRecoverySuccessfulWatchCancellation(t *testing.T) {
	r := &independentRing{}
	independentFixture(t, r)
	stopping := &independentRing{}
	oldCreate := createController
	createController = func() (*ctrl.Controller, error) { return ctrl.IndependentReviewController(stopping, stopping.add) }
	t.Cleanup(func() { createController = oldCreate })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d, err := Recover(ctx, 42, DefaultParams(contextBackend{}), nil)
	if err != nil || d == nil {
		t.Fatalf("Recover=%v, %v", d, err)
	}
	d.mu.Lock()
	state := d.state
	d.mu.Unlock()
	if state != DeviceStateRunning {
		t.Fatalf("recovered state=%v", state)
	}
	cancel()
	independentAwait(t, d.Done())
	d.mu.Lock()
	state = d.state
	d.mu.Unlock()
	closes, _, _, events := stopping.snapshot()
	t.Logf("watch cancellation: state=%v error=%v; ledger=%v", state, d.Err(), events)
	if state != DeviceStateStopped || d.Err() != nil || closes != 1 {
		t.Fatal("watch did not stop cleanly")
	}
	seen := false
	for _, e := range events {
		if e == "stop" {
			seen = true
		}
	}
	if !seen {
		t.Fatal("watch did not issue STOP through real controller")
	}
}

func TestIndependentRecoveryLateKnownCompletion(t *testing.T) {
	for _, phase := range []string{"start", "end"} {
		for _, result := range []independentResult{0, -independentResult(syscall.EIO)} {
			t.Run(fmt.Sprintf("%s/result=%d", phase, result), func(t *testing.T) {
				r := &independentRing{}
				c := independentFixture(t, r)
				entered, release := make(chan struct{}), make(chan struct{})
				fn := func(context.Context) (uring.Result, error) { close(entered); <-release; return result, nil }
				if phase == "start" {
					r.start = fn
				} else {
					r.end = fn
				}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				outcome := make(chan error, 1)
				go func() { _, err := Recover(ctx, 42, DefaultParams(contextBackend{}), nil); outcome <- err }()
				independentAwait(t, entered)
				cancel()
				err := independentError(t, outcome)
				if !errors.Is(err, ErrRecoveryOutcomeUnknown) {
					t.Fatalf("expected pending outcome: %v", err)
				}
				closes, _, abandons, events := r.snapshot()
				if closes != 0 || abandons != 0 {
					t.Fatalf("premature release: %v", events)
				}
				// Close races with the pending command; it cannot release its slot.
				if err := c.Close(); err != nil {
					t.Fatal(err)
				}
				closes, _, _, events = r.snapshot()
				if closes != 0 {
					t.Fatalf("Close released in-flight slot: %v", events)
				}
				close(release)
				deadline := time.Now().Add(time.Second)
				for time.Now().Before(deadline) {
					closes, _, abandons, events = r.snapshot()
					if closes == 1 && (phase == "start" || abandons == 1) {
						break
					}
					time.Sleep(time.Millisecond)
				}
				if closes != 1 || (phase == "end" && abandons != 1) || (phase == "start" && abandons != 0) {
					t.Fatalf("late release: %v", events)
				}
				independentOwnership(t, events, false)
				if err := c.Close(); err != nil {
					t.Fatal(err)
				}
				closes, _, _, events = r.snapshot()
				if closes != 1 {
					t.Fatalf("duplicate release: %v", events)
				}
			})
		}
	}
}

func TestIndependentRecoveryKnownFailureCleanup(t *testing.T) {
	for _, phase := range []string{"start", "end"} {
		t.Run(phase, func(t *testing.T) {
			r := &independentRing{}
			independentFixture(t, r)
			fail := func(context.Context) (uring.Result, error) { return independentResult(-int32(syscall.EIO)), nil }
			if phase == "start" {
				r.start = fail
			} else {
				r.end = fail
			}
			d, err := Recover(context.Background(), 42, DefaultParams(contextBackend{}), nil)
			if d != nil || !errors.Is(err, syscall.EIO) || errors.Is(err, ErrRecoveryOutcomeUnknown) {
				t.Fatalf("Recover: device=%v err=%v", d, err)
			}
			closes, queues, abandons, events := r.snapshot()
			wantQueues := 0
			if phase == "end" {
				wantQueues = 1
			}
			if closes != 1 || queues != wantQueues || abandons != wantQueues {
				t.Fatalf("known failure cleanup: %v", events)
			}
			independentOwnership(t, events, false)
		})
	}
}
