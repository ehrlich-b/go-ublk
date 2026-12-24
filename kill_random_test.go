package ublk

import (
	"fmt"
	"math/rand/v2"
	"os"
	"strconv"
	"strings"
	"testing"

	"ublk.ehrlich.dev/go-ublk/internal/kmodel"
)

// TestKillRandom complements the table: the server dies at its nth step,
// whatever that is, with a whole window of requests in flight in whatever
// state the scheduler left them, and in half the runs the next server dies too.
// The seed of a run picks everything about the kill, though not the scheduling.
// GOUBLK_KILL_RANDOM=N runs N seeds from GOUBLK_KILL_SEED.
func TestKillRandom(t *testing.T) {
	runs, _ := strconv.Atoi(os.Getenv("GOUBLK_KILL_RANDOM"))
	if runs == 0 {
		t.Skip("set GOUBLK_KILL_RANDOM to a number of runs")
	}
	first, _ := strconv.Atoi(os.Getenv("GOUBLK_KILL_SEED"))
	passed, excluded := 0, 0
	for seed := first; seed < first+runs; seed++ {
		rng := rand.New(rand.NewPCG(uint64(seed), 0))
		v := kmodel.Versions[rng.IntN(len(kmodel.Versions))]
		modes := recoveryModes(v)
		pt := killPoint{v: v, mode: modes[rng.IntN(len(modes))], scenario: anywhere, window: -1,
			userCopy: rng.IntN(2) == 0, inline: rng.IntN(3) == 0, backend: rng.IntN(2) == 0,
			kills: []killAt{{0, "*", -1, -1, 1 + rng.IntN(900)}}}
		if rng.IntN(2) == 0 {
			pt.kills = append(pt.kills, killAt{1, "*", -1, -1, 1 + rng.IntN([]int{40, 400}[rng.IntN(2)])})
		}
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			r := newKillRun(t, pt, honest, "")
			r.armed = true
			fails := r.run()
			// A run is shorter than its nth step now and then.
			var real []string
			for _, f := range fails {
				if !strings.HasPrefix(f, "NOT REACHED") {
					real = append(real, f)
				}
			}
			// The v6.19 window of TestKillDriverLimit.
			for i, k := range r.killed {
				if i > 0 && v == kmodel.V6_19 && strings.HasPrefix(k.name, "fetch:") && len(real) > 0 {
					excluded++
					t.Skipf("killed between fetches: %v", r.killed)
				}
			}
			for _, f := range real {
				t.Error(f)
			}
			if len(real) > 0 {
				t.Log("point: ", pt, " landed: ", r.killed)
			} else {
				passed++
			}
		})
	}
	t.Logf("RANDOM KILLS: %d of %d seeds passed from seed %d, %d in the v6.19 window", passed, runs, first, excluded)
}
