package ublk

import (
	"context"
	"fmt"
	"math/rand"
	"syscall"
	"testing"
)

// This finite transition graph is an independent oracle: it does not inspect
// Device's receipts or call its reconciliation helpers. Edge weights count
// submissions; state labels describe ownership, not implementation fields.
type lifecycleModelEdge struct {
	next           string
	stops, deletes int
	err            bool
}

var lifecycleModelEdges = map[string]map[string]lifecycleModelEdge{
	"start-ready": {
		"Start": {next: "live"},
		"Stop":  {next: "stopped", stops: 1},
		"Close": {next: "delete-wait", stops: 1, deletes: 1, err: true},
	},
	"start-bad": {
		"Start": {next: "start-failed", err: true},
		"Stop":  {next: "start-failed", err: true},
		"Close": {next: "delete-wait", deletes: 1, err: true},
	},
	"start-failed": {"Close": {next: "delete-wait", deletes: 1, err: true}},
	"live": {
		"Stop":  {next: "stopped", stops: 1},
		"Close": {next: "delete-wait", stops: 1, deletes: 1, err: true},
	},
	"stopped": {
		"Stop":  {next: "stopped"},
		"Close": {next: "delete-wait", deletes: 1, err: true},
	},
	"delete-ready": {"Close": {next: "closed"}},
	"delete-bad":   {"Close": {next: "delete-failed", err: true}},
	"closed":       {"Close": {next: "closed"}},
}

type lifecycleModel struct {
	phase                       string
	stops, deletes, leakedBytes int
	served                      bool
}

func (m *lifecycleModel) action(name string) bool {
	edge, ok := lifecycleModelEdges[m.phase][name]
	if !ok {
		return true
	} // missing lifecycle edges are refused, with no effect
	if m.phase == "start-ready" {
		m.served = true
	}
	m.phase = edge.next
	m.stops += edge.stops
	m.deletes += edge.deletes
	return edge.err
}
func (m *lifecycleModel) delivery(verdict int) bool {
	prefix := ""
	switch m.phase {
	case "start-wait":
		prefix = "start"
	case "delete-wait":
		prefix = "delete"
	default:
		return false
	}
	switch verdict {
	case 0:
		m.phase = prefix + "-ready"
	case 1, 2:
		m.phase = prefix + "-bad"
	case 3:
		m.phase = prefix + "-unknown"
		m.leakedBytes += 8192
	}
	return true
}
func (m *lifecycleModel) check(t *testing.T, d *Device, l *lifecycleLedger, step int) {
	t.Helper()
	owners := 0
	switch m.phase {
	case "start-wait", "start-ready", "start-bad", "start-unknown", "live":
		owners = 3
	}
	state := DeviceStateCreated
	if m.served {
		state = DeviceStateStopped
	}
	if m.phase == "live" {
		state = DeviceStateRunning
	}
	if m.phase == "closed" {
		state = DeviceStateClosed
	}
	if d.State() != state || l.starts != 1 || l.stops != m.stops || l.deletes != m.deletes || l.owners != owners || l.mappedBytes != owners*4096 || (d.charFd >= 0) != (owners > 0) {
		t.Fatalf("step %d phase %s: state=%s want=%s commands=%d/%d/%d want=1/%d/%d owners=%d want=%d bytes=%d fd=%d", step, m.phase, d.State(), state, l.starts, l.stops, l.deletes, m.stops, m.deletes, l.owners, owners, l.mappedBytes, d.charFd)
	}
	done := false
	select {
	case <-d.Done():
		done = true
	default:
	}
	if wantDone := m.phase == "closed" || m.served && m.phase != "live"; done != wantDone {
		t.Fatalf("step %d phase %s: Done=%v want=%v", step, m.phase, done, wantDone)
	}
	rings := 0
	if m.phase == "start-wait" || m.phase == "delete-wait" {
		rings = 1
	}
	l.checkControlStorage(t, rings, m.leakedBytes+rings*8192)
}
func TestLifecycleSeededStateSequences(t *testing.T) {
	// 96 cases, exactly 32 transitions per case; fixed seeds are reproducible.
	const cases, transitions = 96, 32
	for seed := int64(0); seed < cases; seed++ {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			d, l := newLifecycleFixture(t, true)
			l.deletePending = &lifecycleReply{op: "DEL_DEV", id: 7, done: make(chan struct{})}
			l.deleteReply = l.deletePending
			if err := d.Start(context.Background()); err == nil {
				t.Fatal("expected initial START receipt")
			}
			model := lifecycleModel{phase: "start-wait"}
			model.check(t, d, l, -1)
			rng := rand.New(rand.NewSource(seed + 20261011))
			for step := 0; step < transitions; step++ {
				operation := rng.Intn(4)
				// Guarantee all four START outcomes and all four DELETE outcomes
				// have a finite opportunity to resolve; later actions stay seeded.
				if step == 0 || step == 3 {
					operation = 3
				}
				if step == 1 || step == 2 {
					operation = 2
				}
				if operation == 3 {
					verdict := rng.Intn(4)
					if step == 0 {
						verdict = int(seed % 4)
					}
					if step == 3 {
						verdict = int(seed / 4 % 4)
					}
					pending := l.startPending
					if model.phase == "delete-wait" {
						pending = l.deletePending
					}
					if model.delivery(verdict) {
						var result error
						if verdict == 1 {
							result = syscall.EIO
						}
						if verdict == 2 {
							result = syscall.EINTR
						}
						if verdict == 3 {
							result = syscall.EIO
						}
						pending.finish(result, verdict != 3)
						pending.awaitRetirement(t)
					}
				} else {
					name := []string{"Start", "Stop", "Close"}[operation]
					wantError := model.action(name)
					var err error
					if operation == 0 {
						err = d.Start(context.Background())
					}
					if operation == 1 {
						err = d.Stop()
					}
					if operation == 2 {
						err = d.Close()
					}
					if (err != nil) != wantError {
						t.Fatalf("step %d %s: error=%v wantError=%v phase=%s", step, name, err, wantError, model.phase)
					}
				}
				model.check(t, d, l, step)
			}
		})
	}
	t.Logf("validated %d/%d bounded seeded transitions", cases*transitions, cases*transitions)
}
