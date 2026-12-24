package ublk

import (
	"context"
	"crypto/sha256"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ublk.ehrlich.dev/go-ublk/internal/kmodel"
	"ublk.ehrlich.dev/go-ublk/internal/uapi"
)

const (
	loadWorkers  = 8   // four per queue, so both queues are kept full
	loadOps      = 250 // per worker
	loadHandOffs = 10
	loadBetween  = 60 // completions the stream must make between hand-offs
)

// loadStream is a fixed stream: each worker writes, reads and flushes its own
// region, one request at a time, so the result of every request is determined
// whatever the server does in between.
type loadStream struct {
	r                  *killRun
	outstanding, ended atomic.Int64
	reads              [loadWorkers][][]byte
	wg                 sync.WaitGroup

	mu     sync.Mutex
	failed []string
}

func (s *loadStream) start() {
	for w := range loadWorkers {
		s.wg.Add(1)
		go s.work(w)
	}
}

func (s *loadStream) work(w int) {
	defer s.wg.Done()
	region := uint64(w * regionSectors)
	for i := range loadOps {
		n := w*loadOps + i
		op, sector, flags := uint8(uapi.UBLK_IO_OP_READ), region, uint32(0)
		var data []byte
		switch i % 5 {
		case 0:
			op, data = uapi.UBLK_IO_OP_WRITE, fill(n, sector, 16)
		case 1:
			data = make([]byte, regionSectors*uapi.SectorSize)
		case 2:
			sector += 8
			op, flags, data = uapi.UBLK_IO_OP_WRITE, uint32(FlagFUA), fill(n, sector, 8)
		case 3:
			op = uapi.UBLK_IO_OP_FLUSH
		case 4:
			data = make([]byte, 16*uapi.SectorSize)
		}
		s.outstanding.Add(1)
		req := s.r.h.k.SubmitFlags(s.r.id, w%2, op, flags, sector, data)
		err := req.Wait(harnessWait)
		s.outstanding.Add(-1)
		if err != nil {
			s.mu.Lock()
			s.failed = append(s.failed, fmt.Sprintf("worker %d request %d: %v", w, i, err))
			s.mu.Unlock()
			return
		}
		if op == uapi.UBLK_IO_OP_READ {
			s.reads[w] = append(s.reads[w], data)
		}
		s.ended.Add(1)
	}
}

// checksum is over every read result, in the stream's order, and the disk file.
func (s *loadStream) checksum(t *testing.T) string {
	h := sha256.New()
	for _, worker := range s.reads {
		for _, data := range worker {
			h.Write(data)
		}
	}
	file := make([]byte, loadWorkers*regionSectors*uapi.SectorSize)
	if _, err := s.r.file.ReadAt(file, 0); err != nil {
		t.Fatal(err)
	}
	h.Write(file)
	return fmt.Sprintf("%x", h.Sum(nil))
}

// runLoad runs the stream on a new device, handing it off handOffs times, and
// returns its checksum.
func runLoad(t *testing.T, pt killPoint, handOffs int) string {
	r := newKillRun(t, pt, honest, "")
	if !r.start() {
		t.Fatal(r.fails)
	}
	s := &loadStream{r: r}
	s.start()
	const total = loadWorkers * loadOps
	lateFailures, minInFlight := 0, int64(loadWorkers)
	var between []int64
	last := int64(0)
	// takeOver starts a new server process on the detached device.
	takeOver := func() *server {
		next := r.newServer()
		var dev *Device
		err, ok := r.call("Recover", func() (err error) {
			dev, err = Recover(context.Background(), r.id, r.params(next), nil)
			return err
		})
		if !ok || err != nil {
			t.Fatalf("Recover: %v %v", err, r.fails)
		}
		next.dev = dev
		return next
	}
	detach := func(old *server) {
		err, ok := r.call("Detach", old.dev.Detach)
		if !ok || err != nil {
			t.Fatalf("Detach: %v %v", err, r.fails)
		}
		if !r.bury(old) {
			t.Fatal(r.fails)
		}
	}
	// progressed waits for the stream to make loadBetween more completions.
	// A v6.12 driver's late quiesce_work can fail the server that just took
	// over; then, like serveUntil, it lets go and the next one takes over.
	progressed := func(target int64) {
		// A slow fdatasync of the real file holds its requests, so only
		// requestWait is a hang.
		slow := time.Now().Add(harnessWait)
		for end := time.Now().Add(requestWait); s.ended.Load() < target; time.Sleep(100 * time.Microsecond) {
			if !slow.IsZero() && time.Now().After(slow) {
				slow = time.Time{}
				t.Logf("slow: at %d of %d requests after %v, %d in flight, %d fdatasync calls in progress",
					s.ended.Load(), total, harnessWait, s.outstanding.Load(), r.syncing.Load())
			}
			cur := r.cur.Load()
			select {
			case <-cur.dev.Done():
				if pt.v != kmodel.V6_12 || cur.dev.Err() == nil {
					t.Fatalf("the server stopped serving: %v", cur.dev.Err())
				}
				lateFailures++
				detach(cur)
				takeOver()
			default:
			}
			s.mu.Lock()
			failed := slices.Clone(s.failed)
			s.mu.Unlock()
			if len(failed) > 0 || time.Now().After(end) {
				t.Fatalf("the stream stopped at %d of %d requests: %q", s.ended.Load(), total, failed)
			}
		}
	}
	for i := range handOffs {
		progressed(last + loadBetween)
		between = append(between, s.ended.Load()-last)
		if s.ended.Load() >= total-loadBetween {
			t.Fatalf("the stream was over before hand-off %d", i+1)
		}
		minInFlight = min(minInFlight, s.outstanding.Load())
		detach(r.cur.Load())
		takeOver()
		last = s.ended.Load()
	}
	if handOffs > 0 {
		progressed(last + loadBetween)
	}
	progressed(total)
	s.wg.Wait()
	sum := s.checksum(t)
	lost, doubled, refused := int(total-s.ended.Load()), r.h.k.Doubled(), r.h.k.Refused()
	r.stop()
	if len(r.fails) > 0 {
		t.Error(r.fails)
	}
	if v := r.h.k.Violations(); len(v) > 0 {
		t.Errorf("the driver was misused: %v", v)
	}
	if lost != 0 || doubled != 0 || refused != 0 {
		t.Errorf("%d requests lost or failed, %d answered twice, %d io commands refused", lost, doubled, refused)
	}
	if handOffs > 0 {
		if minInFlight < 1 {
			t.Error("a hand-off began with no request in flight")
		}
		t.Logf("HANDOFFS: %d, %d requests, %d lost, %d doubled, at least %d in flight and %d completed between; "+
			"%d late v6.12 failures handed on; checksum %s", handOffs, total, lost, doubled, minInFlight,
			slices.Min(between), lateFailures, sum[:16])
	}
	return sum
}

// TestHandoffUnderLoad hands a device from one server process to the next ten
// times during a steady stream of writes, FUA writes, reads and flushes, and
// requires that no request is lost, failed or answered twice and that every
// read and the disk end up as in a run with no hand-off. As in
// TestKillAnywhere, a server process is a kmodel.Process in this binary.
//
// RecoveryFailIO is not run: it fails requests that arrive between the two
// servers by design. RecoveryQueue is not run on v6.12, which has no
// QUIESCE_DEV, so requests the old server had not looked at fail by design.
func TestHandoffUnderLoad(t *testing.T) {
	for _, v := range kmodel.Versions {
		modes := []RecoveryMode{RecoveryReissue}
		if v != kmodel.V6_12 {
			modes = append(modes, RecoveryQueue)
		}
		for _, mode := range modes {
			hows := []string{"copy", "user-copy", "inline", "pool", "need-get-data"}
			if v != kmodel.V6_12 {
				hows = append(hows, "two-threads") // needs UBLK_F_PER_IO_DAEMON
			}
			for _, how := range hows {
				t.Run(v.String()+"/"+modeName(mode)+"/"+how, func(t *testing.T) {
					pt := killPoint{v: v, mode: mode, userCopy: how == "user-copy", inline: how == "inline",
						getData: how == "need-get-data", window: -1}
					switch how {
					case "pool":
						pt.dispatch = DispatchPool
					case "two-threads":
						pt.threads = 2
					}
					want := runLoad(t, pt, 0)
					if got := runLoad(t, pt, loadHandOffs); got != want {
						t.Errorf("checksum %s with %d hand-offs, %s without", got, loadHandOffs, want)
					}
				})
			}
		}
	}
}
