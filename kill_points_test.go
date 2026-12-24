package ublk

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"ublk.ehrlich.dev/go-ublk/internal/kmodel"
)

// The committed list of kill points, so that it can be read without running
// anything. TestKillAnywhere fails if its table differs.
const killList = "testdata/kill-points.txt"

// phase is a moment of one request: the nth time the server takes step for it.
type phase struct {
	label, step string
	nth         int
}

func phases(k ioKind) []phase {
	p := []phase{{"arrive", "arrive", 1}, {"deliver", "deliver", 1}, {"reap", "reap", 1}}
	add := func(ps ...phase) { p = append(p, ps...) }
	one := func(steps ...string) {
		for _, s := range steps {
			add(phase{s, s, 1})
		}
	}
	switch k {
	case ioWrite:
		one("write:before", "write:torn", "write:after", "commit:before", "commit:after")
	case ioFUA:
		one("write:before", "write:torn", "fua:before-sync", "fua:after-sync", "commit:before", "commit:after")
	case ioFlush:
		one("flush:before", "flush:after", "commit:before", "commit:after")
	case ioRead:
		one("read:before", "read:after", "commit:before", "commit:after")
	case ioParts:
		one("read:before", "read:after")
		add(phase{"part:1-committing", "commit:before", 1}, phase{"part:1-committed", "commit:after", 1},
			phase{"part:2-delivered", "deliver", 2}, phase{"part:2-reaped", "reap", 2},
			phase{"part:2-reading", "read:before", 2}, phase{"part:2-committed", "commit:after", 2},
			phase{"part:3-delivered", "deliver", 3}, phase{"part:3-reading", "read:before", 3},
			phase{"commit:before", "commit:before", 3}, phase{"commit:after", "commit:after", 3})
	}
	return p
}

// target is the request of window w that has kind k (the second one, in the
// late window, when there are two).
func target(w int, k ioKind) ioSpec {
	var of []ioSpec
	for _, s := range streamWindow(w) {
		if s.kind == k {
			of = append(of, s)
		}
	}
	if w >= streamWindows/2 {
		return of[len(of)-1]
	}
	return of[0]
}

const (
	earlyWindow = 1
	lateWindow  = 10
)

// killPoints is the table. limit holds the points the v6.19 driver makes
// unrecoverable whatever the server does (TestKillDriverLimit). unproven holds
// the points a pass on the model would say nothing about; they are not run.
func killPoints() (points, limit, unproven []killPoint) {
	kinds := []ioKind{ioWrite, ioFUA, ioFlush, ioRead, ioParts}

	// 1. Reissue mode: every phase of every kind of request.
	i := 0
	for _, v := range kmodel.Versions {
		for _, w := range []int{earlyWindow, lateWindow} {
			for _, kind := range kinds {
				for _, ph := range phases(kind) {
					for _, held := range []bool{false, true} {
						i++
						t := target(w, kind)
						points = append(points, killPoint{v: v, mode: RecoveryReissue, window: w, held: held,
							userCopy: i%2 == 0 && kind != ioParts,
							inline:   !held && i%4 >= 2,
							backend:  i%8 >= 4 && kind != ioParts,
							kills:    []killAt{{0, ph.step, t.n, -1, ph.nth}}})
					}
				}
			}
		}
	}

	// 2. The other two modes, where the kernel fails what the dead server
	// held, at the main phases.
	for _, v := range kmodel.Versions {
		for _, mode := range recoveryModes(v) {
			if mode == RecoveryReissue {
				continue
			}
			for _, c := range []struct {
				kind  ioKind
				steps []string
			}{
				{ioWrite, []string{"deliver", "write:torn", "commit:before", "commit:after"}},
				{ioFUA, []string{"arrive", "fua:before-sync"}},
				{ioFlush, []string{"flush:before", "commit:before"}},
				{ioRead, []string{"deliver", "commit:before"}},
			} {
				for _, step := range c.steps {
					for _, held := range []bool{false, true} {
						t := target(earlyWindow, c.kind)
						points = append(points, killPoint{v: v, mode: mode, window: earlyWindow, held: held,
							kills: []killAt{{0, step, t.n, -1, 1}}})
					}
				}
			}
		}
	}

	// 3. A planned hand-off, killed at each step of the old server's Detach
	// and of the new one's Recover.
	const hw = 5
	detach := []killAt{
		{0, "commit:before", -1, 0, 1}, {0, "commit:after", -1, 0, 1},
		{0, "commit:before", -1, 1, 1}, {0, "commit:after", -1, 1, 1},
		{0, "commit:before", -1, 0, 3}, {0, "commit:after", -1, 1, 3},
		{0, "ring-close:before", -1, -1, 1}, {0, "ring-close:after", -1, -1, 1},
		{0, "ring-close:before", -1, -1, 2}, {0, "ring-close:after", -1, -1, 2},
		{0, "char-close:before", -1, -1, 1},
	}
	var recovering []killAt
	for _, c := range []string{"GET_DEV_INFO", "GET_PARAMS", "START_USER_RECOVERY", "GET_FEATURES", "END_USER_RECOVERY"} {
		recovering = append(recovering, killAt{1, "ctl:" + c + ":before", -1, -1, 1},
			killAt{1, "ctl:" + c + ":after", -1, -1, 1})
	}
	for q := range 2 {
		recovering = append(recovering, killAt{1, "ctl:GET_QUEUE_AFFINITY:before", -1, q, 1},
			killAt{1, "ctl:GET_QUEUE_AFFINITY:after", -1, q, 1},
			killAt{1, "ring-setup:before", -1, -1, q + 1},
			killAt{1, "fetch:before", -1, q, 1}, killAt{1, "fetch:after", -1, q, 1})
	}
	recovering = append(recovering, killAt{1, "open:before", -1, -1, 1}, killAt{1, "open:after", -1, -1, 1})
	// The new server is also killed serving what it inherited.
	recovering = append(recovering, killAt{1, "deliver", -1, -1, 1}, killAt{1, "reap", -1, -1, 1},
		killAt{1, "commit:before", -1, -1, 1}, killAt{1, "commit:after", -1, -1, 1})

	// between reports the window v6.19 cannot survive: a recovering server
	// that dies with one queue fetched and the other not.
	between := func(v kmodel.Version, k killAt) bool {
		return v == kmodel.V6_19 && k.gen > 0 &&
			(k.step == "fetch:after" && k.q == 0 || k.step == "fetch:before" && k.q == 1)
	}
	// unmodelled marks a kill after a v6.12 server's first mmap and before its
	// first whole queue: a real v6.12 cannot recover from it (the driver
	// checks the mm in mmap), which the model leaves out.
	unmodelled := func(v kmodel.Version, k killAt) string {
		if v == kmodel.V6_12 && k.gen > 0 &&
			(k.step == "ring-setup:before" && k.nth == 1 || k.step == "fetch:before" && k.q == 0) {
			return "a real v6.12 cannot recover: the model lacks its mm check"
		}
		return ""
	}
	add := func(p killPoint) {
		for _, k := range p.kills {
			if between(p.v, k) {
				limit = append(limit, p)
				return
			}
			if note := unmodelled(p.v, k); note != "" {
				p.note = note
				unproven = append(unproven, p)
				return
			}
		}
		points = append(points, p)
	}
	for _, v := range kmodel.Versions {
		for _, k := range detach {
			for _, userCopy := range []bool{false, true} {
				add(killPoint{v: v, mode: RecoveryReissue, scenario: handOff, window: hw, userCopy: userCopy,
					kills: []killAt{k}})
			}
		}
		if v != kmodel.V6_12 {
			for _, step := range []string{"ctl:QUIESCE_DEV:before", "ctl:QUIESCE_DEV:after"} {
				for _, userCopy := range []bool{false, true} {
					add(killPoint{v: v, mode: RecoveryReissue, scenario: handOff, window: hw, userCopy: userCopy,
						kills: []killAt{{0, step, -1, -1, 1}}})
				}
			}
		}
		for n, k := range recovering {
			add(killPoint{v: v, mode: RecoveryReissue, scenario: handOff, window: hw, userCopy: n%2 == 1,
				kills: []killAt{k}})
		}
	}

	// 4. Two kills in a row: the first server mid-request, the next one while
	// it recovers, and a third takes over.
	for _, v := range kmodel.Versions {
		for _, first := range []struct {
			kind ioKind
			step string
		}{{ioWrite, "write:torn"}, {ioFUA, "fua:before-sync"}} {
			t := target(earlyWindow, first.kind)
			for n, k := range recovering {
				add(killPoint{v: v, mode: RecoveryReissue, window: earlyWindow, held: n%2 == 0,
					kills: []killAt{{0, first.step, t.n, -1, 1}, k}})
			}
		}
	}

	// 5. The final stop.
	stop := []killAt{
		{0, "ctl:STOP_DEV:before", -1, -1, 1}, {0, "ctl:STOP_DEV:after", -1, -1, 1},
		{0, "reap", -1, -1, 1},
		{0, "ring-close:before", -1, -1, 1}, {0, "ring-close:after", -1, -1, 1},
		{0, "ring-close:before", -1, -1, 2}, {0, "ring-close:after", -1, -1, 2},
		{0, "char-close:before", -1, -1, 1},
		{0, "ctl:DEL_DEV:before", -1, -1, 1}, {0, "ctl:DEL_DEV:after", -1, -1, 1},
	}
	for _, v := range kmodel.Versions {
		for _, k := range stop {
			add(killPoint{v: v, mode: RecoveryReissue, scenario: finalStop, window: -1, kills: []killAt{k}})
		}
	}
	// 6. A planned hand-off in the other two modes, on the drivers that can
	// drain: the kernel does not reissue, so what the old server drops is lost.
	for _, v := range kmodel.Versions {
		if v == kmodel.V6_12 {
			continue
		}
		for _, mode := range []RecoveryMode{RecoveryQueue, RecoveryFailIO} {
			for _, k := range detach {
				add(killPoint{v: v, mode: mode, scenario: handOff, window: hw, kills: []killAt{k}})
			}
			for _, step := range []string{"ctl:QUIESCE_DEV:before", "ctl:QUIESCE_DEV:after"} {
				add(killPoint{v: v, mode: mode, scenario: handOff, window: hw, kills: []killAt{{0, step, -1, -1, 1}}})
			}
			for _, k := range recovering[:10] { // the new server's control commands
				add(killPoint{v: v, mode: mode, scenario: handOff, window: hw, kills: []killAt{k}})
			}
		}
	}

	// 7. NEED_GET_DATA: a write is delivered twice, first to ask for a buffer.
	for _, v := range kmodel.Versions {
		for _, kind := range []ioKind{ioWrite, ioFUA} {
			t := target(earlyWindow, kind)
			for _, ph := range []phase{
				{"", "deliver", 1}, {"", "reap", 1}, {"", "get-data:before", 1}, {"", "get-data:after", 1},
				{"", "deliver", 2}, {"", "reap", 2}, {"", "write:torn", 1}, {"", "commit:before", 1},
			} {
				for _, held := range []bool{false, true} {
					add(killPoint{v: v, mode: RecoveryReissue, window: earlyWindow, held: held, getData: true,
						kills: []killAt{{0, ph.step, t.n, -1, ph.nth}}})
				}
			}
		}
	}
	// 8. The first server is killed while it creates the device.
	var creating []killAt
	for _, c := range []string{"GET_FEATURES", "ADD_DEV", "SET_PARAMS", "START_DEV"} {
		creating = append(creating, killAt{0, "ctl:" + c + ":before", -1, -1, 1},
			killAt{0, "ctl:" + c + ":after", -1, -1, 1})
	}
	for q := range 2 {
		creating = append(creating, killAt{0, "ctl:GET_QUEUE_AFFINITY:before", -1, q, 1},
			killAt{0, "ctl:GET_QUEUE_AFFINITY:after", -1, q, 1},
			killAt{0, "ring-setup:before", -1, -1, q + 1},
			killAt{0, "fetch:before", -1, q, 1}, killAt{0, "fetch:after", -1, q, 1})
	}
	creating = append(creating, killAt{0, "open:before", -1, -1, 1}, killAt{0, "open:after", -1, -1, 1})
	for _, v := range kmodel.Versions {
		for _, k := range creating {
			add(killPoint{v: v, mode: RecoveryReissue, scenario: firstStart, window: -1, kills: []killAt{k}})
		}
	}
	// 9. Hand-offs with inline dispatch: QUIESCE_DEV returns while requests
	// are delivered and unread, which Detach must still serve. In the modes
	// without reissue that is the only way they can succeed.
	for _, v := range kmodel.Versions {
		for _, mode := range recoveryModes(v) {
			if v == kmodel.V6_12 && mode != RecoveryReissue {
				continue // no QUIESCE_DEV: they fail by design
			}
			kills := slices.Clone(detach)
			if v != kmodel.V6_12 {
				kills = append(kills, killAt{0, "ctl:QUIESCE_DEV:before", -1, -1, 1},
					killAt{0, "ctl:QUIESCE_DEV:after", -1, -1, 1})
			}
			kills = append(kills, recovering[:10]...)
			for _, k := range kills {
				if (v == kmodel.V6_12 || mode == RecoveryReissue) && k.nth == 3 && strings.HasPrefix(k.step, "commit:") {
					continue // without a drain a thread commits only the request it was in
				}
				add(killPoint{v: v, mode: mode, scenario: handOff, window: hw, inline: true, kills: []killAt{k}})
			}
		}
	}
	return points, limit, unproven
}

func killListText(points, limit, unproven []killPoint) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Kill points of TestKillAnywhere (%d), one per line.\n"+
		"# Regenerate: GOUBLK_KILL_UPDATE=1 go test -run 'TestKillList' .\n", len(points))
	for i, p := range points {
		fmt.Fprintf(&b, "%04d %s\n", i+1, p)
	}
	fmt.Fprintf(&b, "\n# Not in the %d: the v6.19.14 driver cannot recover from these (TestKillDriverLimit).\n", len(points))
	for i, p := range limit {
		fmt.Fprintf(&b, "L%02d %s\n", i+1, p)
	}
	fmt.Fprintf(&b, "\n# Not in the %d either, and not run: a pass on the model would prove nothing.\n", len(points))
	for i, p := range unproven {
		fmt.Fprintf(&b, "U%02d %s\n", i+1, p)
	}
	return b.String()
}

func TestKillList(t *testing.T) {
	points, limit, unproven := killPoints()
	want := killListText(points, limit, unproven)
	if os.Getenv("GOUBLK_KILL_UPDATE") == "1" {
		if err := os.WriteFile(killList, []byte(want), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(killList)
	if err != nil || string(got) != want {
		t.Errorf("%s does not match the table (%v); regenerate it with GOUBLK_KILL_UPDATE=1", killList, err)
	}
	if len(points) < 500 {
		t.Errorf("%d kill points, want at least 500", len(points))
	}
	seen := map[string]bool{}
	for _, p := range points {
		if seen[p.String()] {
			t.Errorf("kill point listed twice: %s", p)
		}
		seen[p.String()] = true
	}
}

// TestKillAnywhere kills the server at every point of the table while it serves
// reads, writes, flushes and FUA writes on a file, recovers the device in a new
// server process, and checks that every acknowledged write reads back (and was
// durable where promised), that no request was answered twice and that no
// device is left after the final stop.
//
// With GOUBLK_KMODEL=1 it runs every point; without, every 20th, so that a
// plain "go test ./..." stays short.
func TestKillAnywhere(t *testing.T) {
	points, _, _ := killPoints()
	stride := 1
	if !kmodel.Enabled() {
		stride = 20
		t.Logf("sampling every %dth point; GOUBLK_KMODEL=1 runs all %d", stride, len(points))
	}
	var ran, passed, served int
	cells := map[string]int{}
	began := time.Now()
	for i := 0; i < len(points); i += stride {
		p := points[i]
		started := false // t.Run also succeeds for a point -run filtered out
		ok := t.Run(fmt.Sprintf("%04d", i+1), func(t *testing.T) {
			started = true
			r := newKillRun(t, p, honest, "")
			fails := r.run()
			served += r.reissue
			for _, f := range fails {
				t.Error(f)
			}
			if len(fails) > 0 {
				t.Log("point: ", p)
			}
		})
		if !started {
			continue
		}
		ran++
		if ok {
			passed++
			if p.scenario == midStream {
				kind := streamWindow(p.window)[p.kills[0].req%windowSize].kind
				label := p.kills[0].step
				for _, ph := range phases(kind) {
					if ph.step == p.kills[0].step && ph.nth == p.kills[0].nth {
						label = ph.label
					}
				}
				cells[kind.String()+" "+label]++
			} else {
				cells[p.scenario.String()+" "+p.kills[0].step]++
			}
		}
	}
	names := make([]string, 0, len(cells))
	for c := range cells {
		names = append(names, c)
	}
	slices.Sort(names)
	var list strings.Builder
	for _, c := range names {
		fmt.Fprintf(&list, "\n  %4d  %s", cells[c], c)
	}
	t.Logf("points passed by request kind and phase, or scenario and step:%s", list.String())
	t.Logf("KILL POINTS: %d of %d passed (table of %d, list in %s); %d requests served more than once; %v",
		passed, ran, len(points), killList, served, time.Since(began).Round(time.Second))
	if ran == len(points) && ran == passed {
		for _, k := range []ioKind{ioWrite, ioFUA, ioFlush, ioRead, ioParts} {
			for _, ph := range phases(k) {
				if cells[k.String()+" "+ph.label] == 0 {
					t.Errorf("no point covers %s at %s", k, ph.label)
				}
			}
		}
	}
}

// TestKillAnywhereCanFail breaks the kernel or the server and requires the
// checks TestKillAnywhere makes to notice.
func TestKillAnywhereCanFail(t *testing.T) {
	at := func(kind ioKind, step string) killPoint {
		return killPoint{v: kmodel.V7_4, mode: RecoveryReissue, window: earlyWindow,
			kills: []killAt{{0, step, target(earlyWindow, kind).n, -1, 1}}}
	}
	for _, c := range []struct {
		name, drop, want string
		sab              sabotage
		pt               killPoint
	}{
		{"kernel-does-not-reissue", "reissue", "LOST", honest, at(ioWrite, "write:torn")},
		{"writes-kept-in-memory", "", "LOST", forgetfulCache, at(ioRead, "read:before")},
		{"flush-does-nothing", "", "UNSYNCED", idleFlush, at(ioFlush, "commit:before")},
		{"kill-point-never-reached", "", "NOT REACHED", honest, at(ioRead, "flush:before")},
	} {
		t.Run(c.name, func(t *testing.T) {
			fails := newKillRun(t, c.pt, c.sab, c.drop).run()
			if !slices.ContainsFunc(fails, func(f string) bool { return strings.HasPrefix(f, c.want) }) {
				t.Errorf("failures %q, want one starting %q", fails, c.want)
			}
		})
	}
}

// TestKillDriverLimit pins the window go-ublk cannot close: on v6.19.14, a
// recovering server killed after one queue's fetches and before the next
// queue's leaves the device stuck. UBLK_IO_FLAG_CANCELED, set on each tag when
// the previous server left, survives START_USER_RECOVERY and is cleared only
// once every tag of the device is fetched (v6.19.14 ublk_reset_io_flags), and
// ublk_cancel_cmd skips tags that have it, so the second server's commands are
// never returned and /dev/ublkcN is never released. v7.4 clears the flag on
// each fetch and recovers from the same points. The points are L01 to L06 of
// the committed list; this covers their two steps.
func TestKillDriverLimit(t *testing.T) {
	for _, v := range []kmodel.Version{kmodel.V6_19, kmodel.V7_4} {
		for _, at := range []struct {
			step string
			q    int
		}{{"fetch:after", 0}, {"fetch:before", 1}} {
			t.Run(fmt.Sprintf("%s/%s-queue-%d", v, at.step, at.q), func(t *testing.T) {
				h := newModelHost(t, v)
				b := newGatedBackend()
				d, server := h.serve(b, RecoveryReissue)
				h.kill(server, d, b)
				h.settle()
				waiting := h.write(d.ID, 0, make([]byte, 4096))

				recovering := h.become()
				h.k.OnStep(func(s kmodel.Step) bool {
					return s.Proc == recovering && s.Name == at.step && s.Queue == at.q
				})
				if _, err := Recover(context.Background(), d.ID, modelParams(newGatedBackend(), RecoveryNone), nil); err == nil {
					t.Fatal("the interrupted Recover succeeded")
				}
				h.k.OnStep(nil)
				if !recovering.Dead() {
					t.Fatal("the kill never happened")
				}
				h.become()
				h.settle()

				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				d2, err := Recover(ctx, d.ID, modelParams(newGatedBackend(), RecoveryNone), nil)
				if v == kmodel.V6_19 {
					if !errors.Is(err, context.DeadlineExceeded) {
						t.Fatalf("Recover = %v; the driver limit is gone, so these points belong in TestKillAnywhere", err)
					}
					s, ok := h.k.Device(d.ID)
					if !ok || !s.Open || waiting.Wait(0) == nil {
						t.Fatalf("device %+v (there: %v); want it held open with the request still waiting", s, ok)
					}
					return // nothing can release the device
				}
				if err != nil {
					t.Fatalf("Recover: %v", err)
				}
				if err := waiting.Wait(modelWait); err != nil {
					t.Errorf("request sent with no server: %v", err)
				}
				h.within("Close", d2.Close)
				h.wantNoDevices()
			})
		}
	}
}
