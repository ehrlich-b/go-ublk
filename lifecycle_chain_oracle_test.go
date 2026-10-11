package ublk

import (
	"context"
	"errors"
	"fmt"
	"syscall"
	"testing"
)

// chainOracle is a small obligation ledger independent of Device internals.
// It consumes public calls and delivered peer outcomes; it never reads a
// pending receipt field or invokes a production transition helper.
type chainOracle struct {
	phase                   string
	owners, stops, deletes  int
	rings, quarantineBytes  int
	live, served, drained   bool
	activationFailed, ended bool
}

func (m *chainOracle) closeCall() bool {
	switch m.phase {
	case "activation-success":
		m.live, m.served = true, true
		m.stops++
		m.rings++
		m.phase = "drain-wait"
	case "activation-failure":
		m.activationFailed = true
		m.owners = 0
		m.deletes++
		m.rings++
		m.phase = "delete-wait"
	case "drain-success":
		m.live, m.drained = false, true
		m.owners = 0
		m.deletes++
		m.rings++
		m.phase = "delete-wait"
	case "drain-failure":
		m.phase = "live-retry"
	case "live-retry":
		// A proven final STOP failure allows a new STOP, whose peer outcome
		// is immediate success on this edge. DELETE remains a retained command.
		m.stops++
		m.live, m.drained = false, true
		m.owners = 0
		m.deletes++
		m.rings++
		m.phase = "delete-wait"
	case "delete-success":
		m.phase, m.ended = "closed", true
		return false
	case "delete-failure":
		m.phase = "identity-quarantined"
	case "closed":
		return false
	}
	return true
}

func (m *chainOracle) deliver(stage string, outcome int) {
	m.rings--
	if outcome == 3 {
		m.quarantineBytes += 8192
		m.phase = stage + "-unknown"
	} else if outcome == 0 {
		m.phase = stage + "-success"
	} else {
		m.phase = stage + "-failure"
	}
}

func (m *chainOracle) check(t *testing.T, d *Device, l *lifecycleLedger, step int) {
	t.Helper()
	state := DeviceStateCreated
	if m.served {
		state = DeviceStateRunning
	}
	if m.drained {
		state = DeviceStateStopped
	}
	if m.ended {
		state = DeviceStateClosed
	}
	if d.State() != state || l.starts != 1 || l.stops != m.stops || l.deletes != m.deletes || l.owners != m.owners || l.mappedBytes != m.owners*4096 || (d.charFd >= 0) != (m.owners > 0) {
		t.Fatalf("step=%d oracle=%+v actual state=%s commands=%d/%d/%d owners/bytes=%d/%d fd=%d", step, m, d.State(), l.starts, l.stops, l.deletes, l.owners, l.mappedBytes, d.charFd)
	}
	done := false
	select {
	case <-d.Done():
		done = true
	default:
	}
	if done != (m.drained || m.ended) {
		t.Fatalf("step=%d oracle phase=%s Done=%v", step, m.phase, done)
	}
	if m.owners > 0 {
		if err := syscall.Fstat(l.fd, &syscall.Stat_t{}); err != nil {
			t.Fatal("oracle retained char fd was closed", err)
		}
	}
	l.checkControlStorage(t, m.rings, m.rings*8192+m.quarantineBytes)
}

func TestLifecycleChainOracle(t *testing.T) {
	cases, steps := 0, 0
	// Exhaust the four START outcomes, five STOP outcomes (including confirmed
	// safe-stop EBUSY), four DELETE outcomes and two bounded retry schedules.
	// Other model-only tests cover concurrent publication; this oracle uses
	// explicit delivery barriers to compare resources after every transition.
	for start := 0; start < 4; start++ {
		for stop := 0; stop < 5; stop++ {
			for deletion := 0; deletion < 4; deletion++ {
				for retries := 1; retries <= 2; retries++ {
					t.Run(fmt.Sprintf("start=%d/stop=%d/delete=%d/retries=%d", start, stop, deletion, retries), func(t *testing.T) {
						cases++
						d, l := newLifecycleFixture(t, true)
						d.params.SafeStop = stop == 4
						op := "STOP_DEV"
						if d.params.SafeStop {
							op = "TRY_STOP_DEV"
						}
						l.stopPending = &lifecycleReply{op: op, id: 7, done: make(chan struct{})}
						l.stopReply = l.stopPending
						l.deletePending = &lifecycleReply{op: "DEL_DEV", id: 7, done: make(chan struct{})}
						l.deleteReply = l.deletePending
						if err := d.Start(context.Background()); !errors.Is(err, context.DeadlineExceeded) {
							t.Fatal("missing initial activation obligation", err)
						}
						m := chainOracle{phase: "activation-wait", owners: 3, rings: 1}
						check := func() { steps++; m.check(t, d, l, steps) }
						check()
						closeOwner := func() {
							wantError := m.closeCall()
							err := d.Close()
							if (err != nil) != wantError {
								t.Fatalf("oracle phase=%s error=%v wantError=%v", m.phase, err, wantError)
							}
							if m.phase == "identity-quarantined" && !errors.Is(err, ErrDeleteOutcomeUnknown) {
								t.Fatal("submitted DELETE failure lost quarantine", err)
							}
							check()
						}
						publish := func(stage string, reply *lifecycleReply, outcome int) {
							var result error
							switch outcome {
							case 1, 3:
								result = syscall.EIO
							case 2:
								result = errors.Join(syscall.EINTR, context.DeadlineExceeded)
							case 4:
								result = syscall.EBUSY
							}
							reply.finish(result, outcome != 3)
							reply.awaitRetirement(t)
							m.deliver(stage, outcome)
							check()
						}
						for i := 0; i < retries; i++ {
							closeOwner()
						}
						publish("activation", l.startPending, start)
						closeOwner()
						if m.phase == "drain-wait" {
							for i := 0; i < retries; i++ {
								closeOwner()
							}
							publish("drain", l.stopPending, stop)
							closeOwner()
							if m.phase == "live-retry" {
								l.stopReply, l.stopPending = nil, nil
								closeOwner()
							}
						}
						if m.phase == "delete-wait" {
							for i := 0; i < retries; i++ {
								closeOwner()
							}
							publish("delete", l.deletePending, deletion)
							closeOwner()
						}
						for i := 0; i < 3; i++ {
							closeOwner()
						}
					})
				}
			}
		}
	}
	t.Logf("independent pending START/STOP/DELETE oracle: %d schedules, %d checked transitions", cases, steps)
}
