//go:build ublk_review_model

package ublk

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/ehrlich-b/go-ublk/internal/completion"
)

// Original finite oracle: it derives safety from issued commands and external
// verdicts, never from Device receipts, reconciliation helpers or test tables.
type DeviceState string

const (
	DeviceStateCreated  DeviceState = "created"
	DeviceStateRunning  DeviceState = "running"
	DeviceStateStopped  DeviceState = "stopped"
	DeviceStateClosed   DeviceState = "closed"
	DeviceStateDetached DeviceState = "detached"
)

var (
	ErrInvalidParameters = errors.New("invalid")
	ErrDeviceBusy        = errors.New("busy")
)

const startTimeout = time.Second

type Device struct {
	ID                                       uint32
	Path                                     string
	mu                                       sync.Mutex
	state                                    DeviceState
	queues, charFd                           int
	runners                                  []deviceQueue
	unwatch                                  chan struct{}
	leaving                                  atomic.Bool
	pendingStop, pendingStart, pendingDelete completion.ControlResult
	deleteFailure, startFailure              error
	startContext                             context.Context
	doneOnce                                 sync.Once
	done                                     chan struct{}
	err                                      error
	params                                   DeviceParams
	options                                  *Options
	metrics                                  *Metrics
	oracle                                   *enumOracle
}
type DeviceParams struct{ SafeStop bool }
type Options struct {
	StopTimeout time.Duration
	Logger      interface{ Printf(string, ...any) }
}
type Metrics struct{}

func (*Metrics) Stop()                  {}
func (d *Device) State() DeviceState    { d.mu.Lock(); defer d.mu.Unlock(); return d.state }
func (d *Device) Done() <-chan struct{} { return d.done }
func (d *Device) Err() error {
	select {
	case <-d.done:
		return d.err
	default:
		return nil
	}
}
func (d *Device) startQueues() error {
	// This is the only acquisition adapter; transitions/teardown are production.
	d.charFd = d.oracle.fd
	for i := 0; i < 3; i++ {
		q := &enumQueue{o: d.oracle, done: make(chan struct{})}
		d.oracle.owners = append(d.oracle.owners, q)
		d.runners = append(d.runners, q)
	}
	return nil
}

var enumCurrent *enumOracle

func createController() (*enumPeer, error) { return &enumPeer{o: enumCurrent}, nil }

type enumReceipt struct {
	op     string
	id     uint32
	done   chan struct{}
	result error
	reaped bool
}

func (r *enumReceipt) Error() string         { return "unknown " + r.op }
func (r *enumReceipt) Done() <-chan struct{} { return r.done }
func (r *enumReceipt) Result() error         { return r.result }
func (r *enumReceipt) Reaped() bool          { return r.reaped }
func (r *enumReceipt) Operation() string     { return r.op }
func (r *enumReceipt) DeviceID() uint32      { return r.id }
func (r *enumReceipt) Submitted() bool       { return true }

type enumError struct {
	op   string
	sent bool
}

func (e *enumError) Error() string     { return "injected " + e.op }
func (e *enumError) Operation() string { return e.op }
func (e *enumError) DeviceID() uint32  { return 7 }
func (e *enumError) Submitted() bool   { return e.sent }

type enumOracle struct {
	fault              [3]int
	live, reused, held bool
	flight             *enumReceipt
	issued             [3]int
	owners             []*enumQueue
	fd                 int
	bad                []string
}

func (o *enumOracle) violate(s string) { o.bad = append(o.bad, s) }
func (o *enumOracle) terminal(op string, ok bool) {
	if !ok {
		return
	}
	switch op {
	case "START_DEV":
		o.live = true
	case "STOP_DEV", "TRY_STOP_DEV":
		o.live = false
		for _, q := range o.owners {
			q.exit()
		}
	case "DEL_DEV":
		o.reused = true
	}
}
func (o *enumOracle) delivery(kind int) {
	if o.flight == nil {
		return
	}
	r := o.flight
	select {
	case <-r.done:
		return
	default:
	}
	r.reaped = kind != 2
	if kind == 0 {
		o.terminal(r.op, true)
	} else {
		r.result = syscall.EINTR
	}
	close(r.done)
	if r.reaped {
		o.flight = nil
	}
}

type enumPeer struct{ o *enumOracle }

func (p *enumPeer) Close() error                                { return nil }
func (p *enumPeer) StartDev(context.Context, uint32, int) error { return p.send(0, "START_DEV") }
func (p *enumPeer) StopDev(context.Context, uint32) error       { return p.send(1, "STOP_DEV") }
func (p *enumPeer) TryStopDev(context.Context, uint32) error    { return p.send(1, "TRY_STOP_DEV") }
func (p *enumPeer) DelDev(context.Context, uint32) error        { return p.send(2, "DEL_DEV") }
func (p *enumPeer) send(i int, op string) error {
	o := p.o
	if o.fault[i] == 1 {
		return &enumError{op: op, sent: false}
	}
	if o.flight != nil {
		o.violate("conflicting " + op + " while " + o.flight.op + " unresolved")
	}
	if i == 2 {
		if o.live {
			o.violate("DELETE while kernel live")
		}
		if o.reused {
			o.violate("DELETE targets a reused ID")
		}
		for _, q := range o.owners {
			if !q.closed {
				o.violate("DELETE before all queue owners released")
				break
			}
		}
	}
	if o.fault[i] == 1 {
		return &enumError{op: op, sent: false}
	}
	o.issued[i]++
	switch o.fault[i] {
	case 2:
		return &enumError{op: op, sent: true}
	case 3:
		r := &enumReceipt{op: op, id: 7, done: make(chan struct{})}
		o.flight = r
		return r
	}
	o.terminal(op, true)
	return nil
}

type enumQueue struct {
	o      *enumOracle
	done   chan struct{}
	closed bool
}

func (q *enumQueue) Start() error { return nil }
func (q *enumQueue) exit() {
	if q.o.held {
		return
	}
	select {
	case <-q.done:
	default:
		close(q.done)
	}
}
func (q *enumQueue) Abandon() {
	if q.o.live || q.o.flight != nil && (q.o.flight.op == "START_DEV" || q.o.flight.op == "STOP_DEV") {
		q.o.violate("abandon with live or unresolved kernel ownership")
	}
	q.exit()
}
func (q *enumQueue) Wait(time.Duration) bool {
	select {
	case <-q.done:
		return true
	default:
		return false
	}
}
func (q *enumQueue) Close() error {
	if q.closed {
		return nil
	}
	if q.o.live || q.o.flight != nil && (q.o.flight.op == "START_DEV" || q.o.flight.op == "STOP_DEV") {
		q.o.violate("unmap during possible kernel access")
	}
	if q.o.held {
		return errors.New("callback held")
	}
	select {
	case <-q.done:
		q.closed = true
		return nil
	default:
		q.o.violate("unmap owner before exit")
		return errors.New("active owner")
	}
}
func (q *enumQueue) Done() <-chan struct{} { return q.done }
func (q *enumQueue) Err() error            { return nil }
func (q *enumQueue) SetCapacity(int64)     {}
func (o *enumOracle) check(d *Device) {
	known := map[deviceQueue]bool{}
	for _, q := range d.runners {
		known[q] = true
	}
	for _, q := range o.owners {
		if !q.closed && !known[q] {
			o.violate("lost outstanding queue owner")
		}
	}
	if d.state == DeviceStateClosed && !o.reused {
		o.violate("closed result before identity released")
	}
}
func TestReviewExhaustiveHistories(t *testing.T) {
	actions := []string{"Start", "Stop", "Close", "OK", "NO", "LOST", "FREE"}
	histories, steps, mismatches := 0, 0, 0
	classes := map[string]int{}
	shortest := map[string]string{}
	// 4 fault choices per command, all histories of 1..4 events, and a held
	// callback boundary. Fixed enumeration order also gives minimal traces.
	for held := 0; held < 2; held++ {
		for a := 0; a < 4; a++ {
			for b := 0; b < 4; b++ {
				for c := 0; c < 4; c++ {
					for n := 1; n <= 4; n++ {
						count := 1
						for j := 0; j < n; j++ {
							count *= len(actions)
						}
						for serial := 0; serial < count; serial++ {
							f, err := os.CreateTemp("", "enum-char")
							if err != nil {
								t.Fatal(err)
							}
							fd, err := syscall.Dup(int(f.Fd()))
							name := f.Name()
							_ = f.Close()
							_ = os.Remove(name)
							if err != nil {
								t.Fatal(err)
							}
							o := &enumOracle{fault: [3]int{a, b, c}, held: held == 1, fd: fd}
							enumCurrent = o
							d := &Device{ID: 7, state: DeviceStateCreated, charFd: -1, done: make(chan struct{}), options: &Options{}, queues: 3, oracle: o}
							trace := []string{}
							v := serial
							for j := 0; j < n; j++ {
								k := v % len(actions)
								v /= len(actions)
								trace = append(trace, actions[k])
								switch k {
								case 0:
									_ = d.Start(context.Background())
								case 1:
									_ = d.Stop()
								case 2:
									_ = d.Close()
								case 3, 4, 5:
									o.delivery(k - 3)
								case 6:
									o.held = false
									if !o.live && o.flight == nil {
										for _, q := range o.owners {
											q.exit()
										}
									}
								}
								o.check(d)
								steps++
							}
							histories++
							if len(o.bad) > 0 {
								mismatches++
								seen := map[string]bool{}
								for _, msg := range o.bad {
									if seen[msg] {
										continue
									}
									seen[msg] = true
									classes[msg]++
									s := fmt.Sprintf("fault=%v held=%v trace=%s", o.fault, held == 1, strings.Join(trace, ","))
									old := shortest[msg]
									if old == "" || len(trace) < strings.Count(old, "trace=")+strings.Count(strings.Split(old, "trace=")[1], ",")+1 {
										shortest[msg] = s
									}
								}
							}
							if d.unwatch != nil {
								select {
								case <-d.unwatch:
								default:
									close(d.unwatch)
								}
							}
							o.held = false
							for _, q := range o.owners {
								q.exit()
							}
							_ = syscall.Close(fd)
						}
					}
				}
			}
		}
	}
	t.Logf("enumerated histories=%d transitions=%d mismatched_histories=%d classes=%v shortest=%v", histories, steps, mismatches, classes, shortest)
	if mismatches != 0 {
		t.Fatalf("resource oracle mismatch in %d/%d histories", mismatches, histories)
	}
}

func TestReviewMinimizedHistories(t *testing.T) {
	for _, tc := range []struct {
		name  string
		fault [3]int
		trace []string
	}{
		{"START ownership", [3]int{3, 0, 0}, []string{"Start"}},
		{"DELETE reused ID", [3]int{0, 0, 3}, []string{"Close", "OK", "Close"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := &enumOracle{fault: tc.fault, fd: -1}
			enumCurrent = o
			d := &Device{ID: 7, state: DeviceStateCreated, charFd: -1, done: make(chan struct{}), options: &Options{}, queues: 3, oracle: o}
			for _, action := range tc.trace {
				switch action {
				case "Start":
					_ = d.Start(context.Background())
				case "Close":
					_ = d.Close()
				case "OK":
					o.delivery(0)
				}
				o.check(d)
			}
			if d.unwatch != nil {
				select {
				case <-d.unwatch:
				default:
					close(d.unwatch)
				}
			}
			o.held = false
			for _, q := range o.owners {
				q.exit()
			}
			t.Logf("fixed fault=%v trace=%v violations=%v", tc.fault, tc.trace, o.bad)
			if len(o.bad) > 0 {
				t.Fatalf("resource oracle violations: %v", o.bad)
			}
		})
	}
}
