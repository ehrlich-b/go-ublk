//go:build linux && ublk_review

package ublk

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/ehrlich-b/go-ublk/internal/completion"
	"github.com/ehrlich-b/go-ublk/internal/ctrl"
	"github.com/ehrlich-b/go-ublk/internal/queue"
	"github.com/ehrlich-b/go-ublk/internal/uapi"
	"github.com/ehrlich-b/go-ublk/internal/uring"
)

type reviewResult int32

func (r reviewResult) Value() int32     { return int32(r) }
func (r reviewResult) UserData() uint64 { return 0 }
func (r reviewResult) Error() error {
	if r < 0 {
		return syscall.Errno(-r)
	}
	return nil
}

type reviewAuthority struct {
	mu                       sync.Mutex
	t                        *testing.T
	mode, operation          string
	entered, deliver         chan struct{}
	submitted                map[string]int
	live, unknown, removed   bool
	maps, unmaps, ringCloses int
	queues                   []*reviewOwner
	params                   []byte
}

func reviewBuffer(c *uapi.UblksrvCtrlCmd) []byte {
	if c.Addr == 0 {
		return nil
	}
	p := *(*unsafe.Pointer)(unsafe.Pointer(&c.Addr))
	return unsafe.Slice((*byte)(p), int(c.Len))
}
func (a *reviewAuthority) transport(ctx context.Context, op uint32, c *uapi.UblksrvCtrlCmd) (uring.Result, error) {
	name := ""
	switch op {
	case uapi.UBLK_U_CMD_START_DEV:
		name = "START"
	case uapi.UBLK_U_CMD_STOP_DEV, uapi.UBLK_U_CMD_TRY_STOP_DEV:
		name = "STOP"
	case uapi.UBLK_U_CMD_DEL_DEV:
		name = "DELETE"
	}
	if name == a.operation && a.mode != "normal" {
		close(a.entered)
		if a.mode == "presubmit" || a.mode == "precheck" || a.mode == "ringfull" {
			<-a.deliver
			// Calls the real production ring's context check, which sends no SQE.
			if a.mode == "ringfull" {
				return uring.ReviewFullTransport(ctx, op, c)
			}
			if a.mode == "precheck" {
				child, cancel := context.WithCancel(ctx)
				cancel()
				return uring.ReviewPreCancelledTransport(child, op, c)
			}
			return uring.ReviewPreCancelledTransport(ctx, op, c)
		}
		a.mu.Lock()
		a.submitted[name]++
		a.unknown = true
		a.mu.Unlock()
		<-a.deliver
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.mode == "unknown" {
			return nil, uring.ErrCtrlTimeout
		}
		a.unknown = false
		if a.mode == "fail" {
			return reviewResult(-int32(syscall.EIO)), nil
		}
		if a.mode == "cancel" {
			return reviewResult(-int32(syscall.EINTR)), errors.Join(uring.ErrCtrlCanceled, context.Canceled)
		}
		if name == "START" {
			a.live = true
		}
		if name == "DELETE" {
			a.removed = true
		}
		return reviewResult(0), nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	switch op {
	case uapi.UBLK_U_CMD_GET_FEATURES: // Feature negotiation uses a genuine payload.
		clear(reviewBuffer(c))
	case uapi.UBLK_U_CMD_ADD_DEV:
		var in uapi.UblksrvCtrlDevInfo
		_ = uapi.Unmarshal(reviewBuffer(c), &in)
		in.DevID = 7
		in.UblksrvPID = -1
		copy(reviewBuffer(c), uapi.Marshal(&in))
	case uapi.UBLK_U_CMD_GET_DEV_INFO, uapi.UBLK_U_CMD_GET_DEV_INFO2:
		if a.removed {
			return reviewResult(-int32(syscall.ENODEV)), nil
		}
		info := uapi.UblksrvCtrlDevInfo{DevID: 7, NrHwQueues: 3, QueueDepth: 4, MaxIOBufBytes: 4096}
		copy(reviewBuffer(c), uapi.Marshal(&info))
	case uapi.UBLK_U_CMD_SET_PARAMS:
		a.params = append([]byte(nil), reviewBuffer(c)...)
	case uapi.UBLK_U_CMD_GET_PARAMS:
		copy(reviewBuffer(c), a.params)
	}
	if name != "" {
		a.submitted[name]++
		if name == "START" {
			a.live = true
		}
		if name == "STOP" {
			a.live = false
			for _, q := range a.queues {
				q.exitLocked()
			}
		}
		if name == "DELETE" {
			if a.live || a.unknown {
				a.t.Errorf("DELETE with live/unknown ownership")
			}
			a.removed = true
		}
	}
	return reviewResult(0), nil
}
func (a *reviewAuthority) event(s string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	switch s {
	case "map":
		a.maps++
	case "unmap":
		a.unmaps++
	case "ring-close":
		a.ringCloses++
	}
}

type reviewOwner struct {
	a            *reviewAuthority
	done         chan struct{}
	mem          []byte
	closed, held bool
	startError   error
}

func (q *reviewOwner) Start() error { return q.startError }
func (q *reviewOwner) exitLocked() {
	if q.held {
		return
	}
	select {
	case <-q.done:
	default:
		close(q.done)
	}
}
func (q *reviewOwner) Abandon() {
	q.a.mu.Lock()
	defer q.a.mu.Unlock()
	if q.a.live || q.a.unknown {
		q.a.t.Errorf("premature Abandon while START/serving ownership exists")
	}
	q.exitLocked()
}
func (q *reviewOwner) Wait(time.Duration) bool {
	select {
	case <-q.done:
		return true
	default:
		return false
	}
}
func (q *reviewOwner) Close() error {
	q.a.mu.Lock()
	defer q.a.mu.Unlock()
	if q.closed {
		q.a.t.Errorf("duplicate queue Close")
		return nil
	}
	if q.held {
		return errors.New("callback still in flight")
	}
	select {
	case <-q.done:
	default:
		return errors.New("owner still running")
	}
	q.closed = true
	return unix.Munmap(q.mem)
}
func (q *reviewOwner) Done() <-chan struct{} { return q.done }
func (q *reviewOwner) Err() error            { return nil }
func (q *reviewOwner) SetCapacity(int64)     {}

type reviewBackend struct {
	mu               sync.Mutex
	entered, release chan struct{}
	closed           bool
}

func (b *reviewBackend) Size() int64 { return 1 << 20 }
func (b *reviewBackend) ReadAt(p []byte, _ int64) (int, error) {
	close(b.entered)
	<-b.release
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return 0, syscall.EBADF
	}
	return len(p), nil
}
func (b *reviewBackend) WriteAt(p []byte, _ int64) (int, error) { return len(p), nil }
func (b *reviewBackend) Flush() error                           { return nil }
func (b *reviewBackend) Close() error                           { b.mu.Lock(); defer b.mu.Unlock(); b.closed = true; return nil }
func newReview(t *testing.T, operation, mode string) (*Device, *reviewAuthority, *reviewBackend) {
	t.Helper()
	a := &reviewAuthority{t: t, operation: operation, mode: mode, entered: make(chan struct{}), deliver: make(chan struct{}), submitted: map[string]int{}}
	b := &reviewBackend{entered: make(chan struct{}), release: make(chan struct{})}
	p := DefaultParams(b)
	p.NumQueues = 3
	p.QueueDepth = 4
	p.MaxIOSize = 4096
	p.CPUAffinity = []int{0}
	oldC, oldL, oldO, oldQ := createController, createLifecycleController, openDeviceChar, createDeviceQueue
	createController = func() (*ctrl.Controller, error) { return ctrl.NewReviewController(a.transport, a.event) }
	createLifecycleController = func() (lifecycleController, error) { return createController() }
	openDeviceChar = func(string) (int, error) {
		f, err := os.OpenFile(t.TempDir()+"/char", os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			return -1, err
		}
		fd, err := syscall.Dup(int(f.Fd()))
		_ = f.Close()
		return fd, err
	}
	createDeviceQueue = func(queue.QueueConfig) (deviceQueue, error) {
		mem, err := unix.Mmap(-1, 0, 4096, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_PRIVATE|unix.MAP_ANONYMOUS)
		if err != nil {
			return nil, err
		}
		q := &reviewOwner{a: a, done: make(chan struct{}), mem: mem}
		a.mu.Lock()
		a.queues = append(a.queues, q)
		a.mu.Unlock()
		return q, nil
	}
	t.Cleanup(func() {
		createController, createLifecycleController, openDeviceChar, createDeviceQueue = oldC, oldL, oldO, oldQ
		a.mu.Lock()
		a.live, a.unknown = false, false
		for _, q := range a.queues {
			q.held = false
			q.exitLocked()
			if !q.closed {
				q.closed = true
				_ = unix.Munmap(q.mem)
			}
		}
		a.mu.Unlock()
	})
	return newDevice(7, p, &Options{StopTimeout: time.Millisecond * 100}, 0), a, b
}
func reviewAwait(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(time.Second * 2):
		t.Fatal("barrier did not arrive")
	}
}
func reviewStats(t *testing.T, a *reviewAuthority, d *Device) {
	t.Helper()
	state := d.State()
	a.mu.Lock()
	defer a.mu.Unlock()
	owners := 0
	for _, q := range a.queues {
		if !q.closed {
			owners++
		}
	}
	t.Logf("state=%s submissions=%v live_owners=%d fd=%d ctrl_maps=%d ctrl_unmaps=%d ring_closes=%d", state, a.submitted, owners, d.charFd, a.maps, a.unmaps, a.ringCloses)
}

func TestReviewPreSubmissionCanceledPublicStart(t *testing.T) {
	d, a, _ := newReview(t, "START", "presubmit")
	ctx, cancel := context.WithCancel(context.Background())
	returned := make(chan error, 1)
	go func() { returned <- d.Start(ctx) }()
	reviewAwait(t, a.entered)
	cancel()
	err := <-returned
	close(a.deliver)
	// The controller returns before transport's cancellation check completes.
	// Receipt barrier proves every subsequent retry sees the settled result.
	if d.pendingStart != nil {
		reviewAwait(t, d.pendingStart.Done())
	}
	if !errors.Is(err, context.Canceled) || completion.ControlSubmitted(err, "START_DEV", d.ID) {
		t.Fatalf("pre-submission cancellation was not classified as definitely unsubmitted: %v", err)
	}
	for i := 0; i < 3; i++ {
		_ = d.Close()
	}
	reviewStats(t, a, d)
	a.mu.Lock()
	starts := a.submitted["START"]
	owners := 0
	for _, q := range a.queues {
		if !q.closed {
			owners++
		}
	}
	a.mu.Unlock()
	if starts != 0 {
		t.Fatal("schedule unexpectedly submitted START")
	}
	if owners != 0 || d.State() != DeviceStateClosed {
		t.Fatalf("known pre-submission cancellation stranded ownership: Start=%v owners=%d state=%s; want no queue owners and closed", err, owners, d.State())
	}
	if d.pendingStart != nil || d.pendingDelete != nil || d.charFd != -1 {
		t.Fatal("pre-submission cancellation retained pending ownership or char fd")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.submitted["STOP"] != 0 || a.submitted["DELETE"] != 1 || a.maps != a.unmaps {
		t.Fatalf("pre-submission cleanup counts: commands=%v control maps/unmaps=%d/%d", a.submitted, a.maps, a.unmaps)
	}
}

func TestReviewPreSubmissionCanceledPublicDelete(t *testing.T) {
	d, a, _ := newReview(t, "DELETE", "presubmit")
	returned := make(chan error, 1)
	go func() { returned <- d.Close() }()
	reviewAwait(t, a.entered)
	err := <-returned // Close's bounded context expires before transport submission.
	if d.pendingDelete == nil {
		t.Fatalf("missing provisional DELETE receipt: %v", err)
	}
	receipt := d.pendingDelete
	close(a.deliver)
	reviewAwait(t, receipt.Done())
	if receipt.Reaped() || completion.ControlSubmitted(err, "DEL_DEV", d.ID) {
		t.Fatal("unsubmitted DELETE reported a kernel result or retained submission")
	}
	a.mode = "normal"
	for i := 0; i < 3; i++ {
		_ = d.Close()
	}
	reviewStats(t, a, d)
	if d.pendingDelete != nil || d.deleteFailure != nil || d.State() != DeviceStateClosed {
		t.Fatalf("unsubmitted DELETE blocked identity cleanup: state=%s", d.State())
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.submitted["DELETE"] != 1 || a.maps != a.unmaps {
		t.Fatalf("DELETE cleanup counts: commands=%v control maps/unmaps=%d/%d", a.submitted, a.maps, a.unmaps)
	}
}
func TestReviewPublicLateStart(t *testing.T) {
	for _, mode := range []string{"success", "fail", "cancel", "unknown"} {
		t.Run(mode, func(t *testing.T) {
			d, a, _ := newReview(t, "START", mode)
			ctx, cancel := context.WithCancel(context.Background())
			returned := make(chan error, 1)
			go func() { returned <- d.Start(ctx) }()
			reviewAwait(t, a.entered)
			cancel()
			if err := <-returned; err == nil {
				t.Fatal("expected pending return")
			}
			if d.pendingStart == nil {
				t.Fatal("missing receipt")
			}
			if err := d.Close(); err == nil {
				t.Fatal("unresolved START must block Close")
			}
			close(a.deliver)
			reviewAwait(t, d.pendingStart.Done())
			_ = d.Close()
			reviewStats(t, a, d)
			a.mu.Lock()
			starts, stops, deletes := a.submitted["START"], a.submitted["STOP"], a.submitted["DELETE"]
			a.mu.Unlock()
			if starts != 1 {
				t.Fatal("duplicate START")
			}
			if mode == "unknown" {
				if d.charFd < 0 || deletes != 0 {
					t.Fatal("unreaped ownership released")
				}
			} else {
				if d.State() != DeviceStateClosed || deletes != 1 {
					t.Fatal("terminal outcome not closed")
				}
				if mode == "success" && stops != 1 {
					t.Fatal("late live START not stopped")
				}
			}
		})
	}
}
func TestReviewPublicLateDeleteReuse(t *testing.T) {
	for _, mode := range []string{"success", "fail", "cancel", "unknown"} {
		t.Run(mode, func(t *testing.T) {
			d, a, _ := newReview(t, "DELETE", mode)
			returned := make(chan error, 1)
			go func() { returned <- d.Close() }()
			reviewAwait(t, a.entered)
			if err := <-returned; err == nil {
				t.Fatal("expected bounded pending return")
			}
			if d.pendingDelete == nil {
				t.Fatal("missing DELETE receipt")
			}
			_ = d.Close()
			_ = d.Start(context.Background())
			_ = d.Stop()
			close(a.deliver)
			reviewAwait(t, d.pendingDelete.Done())
			for i := 0; i < 3; i++ {
				_ = d.Close()
				_ = d.Stop()
				_ = d.Start(context.Background())
			}
			reviewStats(t, a, d)
			a.mu.Lock()
			deletes, starts, stops := a.submitted["DELETE"], a.submitted["START"], a.submitted["STOP"]
			a.mu.Unlock()
			if deletes != 1 || starts != 0 || stops != 0 {
				t.Fatal("identity mutation repeated")
			}
			if mode == "success" && d.State() != DeviceStateClosed {
				t.Fatal("late DELETE not reconciled")
			}
			if mode == "fail" || mode == "cancel" {
				if !errors.Is(d.Close(), ErrDeleteOutcomeUnknown) {
					t.Fatal("negative DELETE not quarantined")
				}
			}
		})
	}
}
func TestReviewActualConstructorRetainsHandle(t *testing.T) {
	_, a, b := newReview(t, "START", "success")
	p := DefaultParams(b)
	p.NumQueues = 3
	p.QueueDepth = 4
	p.MaxIOSize = 4096
	p.CPUAffinity = []int{0}
	ctx, cancel := context.WithCancel(context.Background())
	type ret struct {
		d *Device
		e error
	}
	ch := make(chan ret, 1)
	go func() { d, e := CreateAndServe(ctx, p, nil); ch <- ret{d, e} }()
	reviewAwait(t, a.entered)
	cancel()
	r := <-ch
	if r.d == nil || r.e == nil {
		t.Fatalf("constructor discarded uncertain handle: %v %v", r.d, r.e)
	}
	close(a.deliver)
	reviewAwait(t, r.d.pendingStart.Done())
	_ = r.d.Close()
	reviewStats(t, a, r.d)
}
func TestReviewMixedOwnersAndConsumer(t *testing.T) {
	d, a, b := newReview(t, "", "normal")
	if e := d.Start(context.Background()); e != nil {
		t.Fatal(e)
	}
	a.mu.Lock()
	a.queues[1].held = true
	a.mu.Unlock()
	callback := make(chan error, 1)
	go func() { _, err := b.ReadAt(make([]byte, 512), 0); callback <- err }()
	reviewAwait(t, b.entered)
	err := d.Close()
	if err == nil {
		t.Fatal("Close must report callback owner held")
	}
	a.mu.Lock()
	deletes := a.submitted["DELETE"]
	closed := []bool{a.queues[0].closed, a.queues[1].closed, a.queues[2].closed}
	a.mu.Unlock()
	if deletes != 0 || closed[1] || !closed[0] || !closed[2] {
		t.Fatalf("release conservation wrong: %v DELETE=%d", closed, deletes)
	}
	// Model the shipped loop consumer returning after any Close result: deferred
	// backend.Close invalidates the in-flight callback. This is an observation,
	// not a claim that Close promises success or that kernel callbacks were run.
	_ = b.Close()
	close(b.release)
	if e := <-callback; !errors.Is(e, syscall.EBADF) {
		t.Fatalf("consumer consequence not reproduced: %v", e)
	}
	a.mu.Lock()
	a.queues[1].held = false
	a.queues[1].exitLocked()
	a.mu.Unlock()
	if e := d.Close(); e != nil {
		t.Fatal(e)
	}
	reviewStats(t, a, d)
	t.Log(fmt.Sprintf("external callback observed EBADF after Close returned %v; caller must retain backend until retained owner exits", err))
}
func TestReviewKnownPreSubmitTransportError(t *testing.T) {
	d, a, _ := newReview(t, "START", "precheck")
	returned := make(chan error, 1)
	go func() { returned <- d.Start(context.Background()) }()
	reviewAwait(t, a.entered)
	close(a.deliver)
	err := <-returned
	var receipt *ctrl.InFlightError
	if errors.As(err, &receipt) {
		reviewAwait(t, receipt.Done())
	}
	for i := 0; i < 3; i++ {
		_ = d.Close()
	}
	reviewStats(t, a, d)
	a.mu.Lock()
	starts := a.submitted["START"]
	owners := 0
	for _, q := range a.queues {
		if !q.closed {
			owners++
		}
	}
	a.mu.Unlock()
	if starts != 0 {
		t.Fatal("schedule unexpectedly submitted START")
	}
	if owners != 0 || d.State() != DeviceStateClosed {
		t.Fatalf("known pre-submission error stranded ownership: owners=%d state=%s; want no owners and closed", owners, d.State())
	}
}

func TestReviewRealTransportSQFull(t *testing.T) {
	for _, operation := range []string{"START", "DELETE"} {
		t.Run(operation, func(t *testing.T) {
			d, a, _ := newReview(t, operation, "ringfull")
			returned := make(chan error, 1)
			go func() {
				if operation == "START" {
					returned <- d.Start(context.Background())
				} else {
					returned <- d.Close()
				}
			}()
			reviewAwait(t, a.entered)
			close(a.deliver)
			err := <-returned
			if !errors.Is(err, uring.ErrRingFull) {
				t.Fatalf("did not exercise real full-SQ rejection: %v", err)
			}
			var receipt *ctrl.InFlightError
			if errors.As(err, &receipt) {
				reviewAwait(t, receipt.Done())
			}
			a.mode = "normal"
			for i := 0; i < 3; i++ {
				_ = d.Close()
			}
			reviewStats(t, a, d)
			if d.State() != DeviceStateClosed {
				t.Fatalf("zero submitted %s commands but retry cleanup impossible: state=%s error=%v", operation, d.State(), err)
			}
		})
	}
}

func TestReviewPublicAcquisitionBoundaries(t *testing.T) {
	for _, stage := range []string{"controller", "char", "queue-constructor", "queue-start", "constructor-controller", "constructor-held-owner"} {
		t.Run(stage, func(t *testing.T) {
			d, a, b := newReview(t, "", "normal")
			switch stage {
			case "controller":
				createLifecycleController = func() (lifecycleController, error) { return nil, syscall.EMFILE }
			case "char":
				openDeviceChar = func(string) (int, error) { return -1, syscall.EACCES }
			case "queue-constructor", "constructor-held-owner":
				factory := createDeviceQueue
				createDeviceQueue = func(c queue.QueueConfig) (deviceQueue, error) {
					if c.QueueID == 1 {
						return nil, syscall.ENOMEM
					}
					q, e := factory(c)
					if stage == "constructor-held-owner" && e == nil {
						q.(*reviewOwner).held = true
					}
					return q, e
				}
			case "queue-start":
				factory := createDeviceQueue
				createDeviceQueue = func(c queue.QueueConfig) (deviceQueue, error) {
					q, e := factory(c)
					if c.QueueID == 1 && e == nil {
						q.(*reviewOwner).startError = syscall.EIO
					}
					return q, e
				}
			case "constructor-controller":
				createController = func() (*ctrl.Controller, error) { return nil, syscall.EACCES }
			}
			if stage == "constructor-controller" || stage == "constructor-held-owner" {
				returned, e := CreateAndServe(context.Background(), d.params, nil)
				if e == nil {
					t.Fatal("constructor failure lost")
				}
				if stage == "constructor-controller" {
					if returned != nil {
						t.Fatal("unacquired constructor returned handle")
					}
					reviewStats(t, a, d)
					return
				}
				if returned == nil {
					t.Fatal("held constructor owner lost its handle")
				}
				d = returned
			} else {
				if e := d.Start(context.Background()); e == nil {
					t.Fatal("expected acquisition failure")
				}
			}
			if stage == "controller" {
				createLifecycleController = func() (lifecycleController, error) { return createController() }
			}
			a.mu.Lock()
			for _, q := range a.queues {
				q.held = false
				q.exitLocked()
			}
			a.mu.Unlock()
			if e := d.Close(); e != nil {
				t.Fatal(e)
			}
			if e := d.Close(); e != nil {
				t.Fatal(e)
			}
			reviewStats(t, a, d)
			a.mu.Lock()
			defer a.mu.Unlock()
			if a.submitted["START"] != 0 || a.submitted["DELETE"] != 1 {
				t.Fatal("failed acquisition sent unexpected mutation")
			}
			for _, q := range a.queues {
				if !q.closed {
					t.Fatal("releasable queue retained")
				}
			}
			if d.charFd != -1 {
				t.Fatal("char fd retained")
			}
			b.mu.Lock()
			closed := b.closed
			b.mu.Unlock()
			if closed {
				t.Fatal("library closed caller backend")
			}
		})
	}
}

func TestReviewConcurrentPublicReconciliation(t *testing.T) {
	d, a, _ := newReview(t, "START", "success")
	ctx, cancel := context.WithCancel(context.Background())
	returned := make(chan error, 1)
	go func() { returned <- d.Start(ctx) }()
	reviewAwait(t, a.entered)
	cancel()
	if <-returned == nil || d.pendingStart == nil {
		t.Fatal("missing pending START")
	}
	receipt := d.pendingStart
	begin := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(4)
	go func() { defer wg.Done(); <-begin; close(a.deliver) }()
	for _, op := range []string{"Start", "Stop", "Close"} {
		go func(op string) {
			defer wg.Done()
			<-begin
			for i := 0; i < 8; i++ {
				switch op {
				case "Start":
					_ = d.Start(context.Background())
				case "Stop":
					_ = d.Stop()
				case "Close":
					_ = d.Close()
				}
				_ = d.State()
				_ = d.Err()
			}
		}(op)
	}
	close(begin)
	wg.Wait()
	reviewAwait(t, receipt.Done())
	if e := d.Close(); e != nil {
		t.Fatal(e)
	}
	reviewStats(t, a, d)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.submitted["START"] != 1 || a.submitted["STOP"] != 1 || a.submitted["DELETE"] != 1 {
		t.Fatal("concurrent callers duplicated mutation")
	}
	for _, q := range a.queues {
		if !q.closed {
			t.Fatal("concurrent cleanup lost owner")
		}
	}
}
