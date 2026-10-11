package completion

import (
	"context"
	"errors"
	"fmt"
	"syscall"
	"testing"
)

type controlReply struct {
	done   chan struct{}
	err    error
	reaped bool
}

func (p *controlReply) Operation() string     { return "STOP_DEV" }
func (p *controlReply) DeviceID() uint32      { return 7 }
func (p *controlReply) Error() string         { return "pending STOP" }
func (p *controlReply) Done() <-chan struct{} { return p.done }
func (p *controlReply) Result() error         { return p.err }
func (p *controlReply) Reaped() bool          { return p.reaped }

func TestControlCompletionRequiresFinalKernelResult(t *testing.T) {
	for _, tc := range []struct {
		name   string
		reaped bool
		result error
	}{
		{"late success", true, nil},
		{"reaped cancellation", true, errors.Join(syscall.EINTR, context.DeadlineExceeded)},
		{"unreaped transport failure", false, errors.New("wait failed with kernel command still pending")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// A premature reaped flag cannot substitute for publication of Done.
			p := &controlReply{done: make(chan struct{}), reaped: true}
			if resolved, err := ReconcileControl(p); resolved || err != p {
				t.Fatal("timeout was treated as cancellation")
			}
			p.reaped, p.err = tc.reaped, tc.result
			close(p.done)
			resolved, err := ReconcileControl(p)
			if resolved != tc.reaped {
				t.Fatalf("resolved=%v for reaped=%v", resolved, tc.reaped)
			}
			if tc.reaped && err != tc.result || !tc.reaped && err != p {
				t.Fatalf("wrong final outcome: %v", err)
			}
		})
	}
}

func TestPendingControlRequiresExactOperationAndDevice(t *testing.T) {
	p := &controlReply{done: make(chan struct{})}
	for _, tc := range []struct {
		op   string
		id   uint32
		want bool
	}{
		{"STOP_DEV", 7, true}, {"START_DEV", 7, false}, {"DEL_DEV", 7, false}, {"STOP_DEV", 8, false},
	} {
		if got := PendingControl(fmt.Errorf("wrapped: %w", p), tc.op, tc.id); (got != nil) != tc.want {
			t.Fatalf("%s/%d: got %v", tc.op, tc.id, got)
		}
	}
}

type submittedReply struct {
	controlReply
	submitted bool
}

func (p *submittedReply) Submitted() bool { return p.submitted }
func TestControlSubmittedRequiresEvidenceForRetry(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		op   string
		id   uint32
		want bool
	}{
		{"submitted", &submittedReply{submitted: true}, "STOP_DEV", 7, true},
		{"before submission", &submittedReply{}, "STOP_DEV", 7, false},
		{"probe", &submittedReply{submitted: true}, "START_DEV", 7, false},
		{"other device", &submittedReply{submitted: true}, "STOP_DEV", 8, false},
		{"unclassified", syscall.EIO, "DEL_DEV", 7, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ControlSubmitted(tc.err, tc.op, tc.id); got != tc.want {
				t.Fatalf("submitted=%v want %v", got, tc.want)
			}
		})
	}
}
