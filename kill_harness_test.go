package ublk

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"ublk.ehrlich.dev/go-ublk/internal/ctrl"
	"ublk.ehrlich.dev/go-ublk/internal/kmodel"
	"ublk.ehrlich.dev/go-ublk/internal/queue"
	"ublk.ehrlich.dev/go-ublk/internal/testkernel"
	"ublk.ehrlich.dev/go-ublk/internal/uapi"
)

// The harness of TestKillAnywhere and TestHandoffUnderLoad.
//
// A "server process" here is a kmodel.Process inside this test binary, not an
// OS process: the modelled kernel lives in the test's memory. Each runs
// go-ublk's real control plane and queue engines against the model, with a real
// file as the disk. A kill happens at a named step of the model or of the
// backend, never after a sleep, so a point repeats. After it the process can
// reach neither the kernel nor the file; its goroutines are waited for, and a
// new process takes the device over with Recover.

const (
	streamWindows = 12
	windowSize    = 8 // two queues of depth 4: a window can fill every tag
	regionSectors = 32
	diskSectors   = 16 * regionSectors // the part of the disk the stream uses
	partBytes     = 4096
	harnessWait   = 30 * time.Second // longer than anything healthy takes
	// A request may sit in an fdatasync of the real file, which on a busy host
	// has taken more than harnessWait.
	requestWait = 3 * time.Minute
)

type ioKind int

const (
	ioWrite ioKind = iota
	ioFUA
	ioFlush
	ioRead
	ioParts // a read the server answers in three partial completions
)

func (k ioKind) String() string { return [...]string{"write", "fua", "flush", "read", "parts"}[k] }

func (k ioKind) writes() bool { return k == ioWrite || k == ioFUA }
func (k ioKind) reads() bool  { return k == ioRead || k == ioParts }

type ioSpec struct {
	n      int // request number in the stream
	kind   ioKind
	q      int
	sector uint64
	nsect  int
}

// streamWindow is window w of the stream: eight requests that run together and
// do not overlap (the block layer orders nothing between requests in flight, so
// overlapping ones would make a correct server look wrong). Writes of even
// windows go to regions 0..7 and of odd windows to 8..15; a window's reads are
// of what the window before it wrote. The kinds rotate over the two queues.
func streamWindow(w int) []ioSpec {
	layout := [windowSize]ioKind{ioWrite, ioFUA, ioFlush, ioRead, ioParts, ioWrite, ioRead, ioWrite}
	var specs []ioSpec
	prevWrites := []int{} // slots the previous window wrote
	for slot := range windowSize {
		if layout[(slot+w+windowSize-1)%windowSize].writes() {
			prevWrites = append(prevWrites, slot)
		}
	}
	reads := 0
	for slot := range windowSize {
		s := ioSpec{n: w*windowSize + slot, kind: layout[(slot+w)%windowSize], q: slot % 2}
		switch {
		case s.kind.writes():
			s.sector = uint64((8*(w%2) + slot) * regionSectors)
			s.nsect = 16
			if s.kind == ioFUA {
				s.nsect = 8
			}
		case s.kind.reads():
			from := prevWrites[(reads*2+w)%len(prevWrites)]
			reads++
			s.sector = uint64((8*((w+1)%2) + from) * regionSectors)
			s.nsect = 16
			if s.kind == ioParts {
				s.nsect = 3 * partBytes / uapi.SectorSize
			}
		}
		specs = append(specs, s)
	}
	return specs
}

// fill is the data write n puts on the disk: every sector names the write and
// itself, so a sector says whose it is.
func fill(n int, sector uint64, nsect int) []byte {
	b := make([]byte, nsect*uapi.SectorSize)
	for i := range nsect {
		s := b[i*uapi.SectorSize:]
		for off := 0; off < uapi.SectorSize; off += 8 {
			binary.LittleEndian.PutUint32(s[off:], uint32(n+1))
			binary.LittleEndian.PutUint32(s[off+4:], uint32(sector)+uint32(i))
		}
	}
	return b
}

// writerOf decodes a sector: 0 never written, n+1 write n, -1 anything else
// (torn or foreign data).
func writerOf(b []byte, sector uint64) int {
	id := binary.LittleEndian.Uint32(b)
	at := binary.LittleEndian.Uint32(b[4:])
	for off := 0; off < uapi.SectorSize; off += 8 {
		if binary.LittleEndian.Uint32(b[off:]) != id || binary.LittleEndian.Uint32(b[off+4:]) != at {
			return -1
		}
	}
	if id != 0 && at != uint32(sector) || id == 0 && at != 0 {
		return -1
	}
	return int(id)
}

// killAt is one SIGKILL: of server number gen (0 the first), the nth time it
// takes step, for request req (-1: any) on queue q (-1: any).
type killAt struct {
	gen  int
	step string
	req  int
	q    int
	nth  int
}

func (k killAt) String() string {
	s := fmt.Sprintf("server%d@%s", k.gen, k.step)
	if k.req >= 0 {
		s += fmt.Sprintf(" req=%d", k.req)
	}
	if k.q >= 0 {
		s += fmt.Sprintf(" queue=%d", k.q)
	}
	if k.nth > 1 {
		s += fmt.Sprintf(" nth=%d", k.nth)
	}
	return s
}

type scenario int

const (
	midStream  scenario = iota // kill while serving the stream
	handOff                    // Detach and Recover in the middle of the stream
	finalStop                  // kill while the last server removes the device
	firstStart                 // kill while the first server creates the device
	anywhere                   // kill at whatever the server\'s nth step is
)

func (s scenario) String() string {
	return [...]string{"mid-stream", "hand-off", "final-stop", "first-start", "anywhere"}[s]
}

type killPoint struct {
	v        kmodel.Version
	mode     RecoveryMode
	scenario scenario
	window   int  // the window the kill or hand-off falls in
	held     bool // mid-stream: the window's other requests are in the backend
	userCopy bool
	inline   bool
	backend  bool // serve DeviceParams.Backend, not a Handler
	getData  bool // NeedGetData: the server is asked for a write's buffer first
	kills    []killAt
	note     string

	// Set only by TestHandoffUnderLoad.
	threads  int
	dispatch DispatchMode
}

func (p killPoint) String() string {
	data := "copy"
	if p.userCopy {
		data = "user-copy"
	}
	how := "goroutine"
	if p.inline {
		how = "inline"
	}
	path := "handler"
	if p.backend {
		path = "backend"
	}
	s := fmt.Sprintf("%s %s %s %s %s %s window=%d", p.v, modeName(p.mode), p.scenario, data, how, path, p.window)
	if p.scenario == midStream && len(p.kills) > 0 {
		kind := streamWindow(p.window)[p.kills[0].req%windowSize].kind
		others := "others-done"
		if p.held {
			others = "others-held"
		}
		s += fmt.Sprintf(" %s %s", kind, others)
	}
	for _, k := range p.kills {
		s += " " + k.String()
	}
	if p.getData {
		s += " need-get-data"
	}
	if p.note != "" {
		s += " [" + p.note + "]"
	}
	return s
}

// sabotage breaks the server on purpose, to show the checks notice.
type sabotage int

const (
	honest         sabotage = iota
	forgetfulCache          // acknowledges writes it only holds in its memory
	idleFlush               // acknowledges a flush without fdatasync
)

type ioState struct {
	spec      ioSpec
	req       *kmodel.Request
	sent, ack int64
	err       error
	done      chan struct{}
	gap       bool // sent during a hand-off, when a fail-io device refuses I/O
}

type span struct {
	n          int // request, or -1
	start, end int64
}

type server struct {
	proc    *kmodel.Process
	dev     *Device
	running atomic.Int32 // backend calls in progress
}

// killRun is one run of the stream. Its failures are collected rather than
// reported, so that a test can require them.
type killRun struct {
	h     *modelHost
	pt    killPoint
	sab   sabotage
	file  *os.File
	id    uint32
	cur   atomic.Pointer[server]
	gen   int
	seq   atomic.Int64
	fails []string
	stuck bool // a harness timeout: nothing more can be done

	mu        sync.Mutex
	armed     bool
	next      int // kills done
	count     int
	live      map[opKey]*ioState // requests in flight, by what identifies them
	reqs      []*ioState
	killed    []landed // where each kill landed
	writes    []span   // complete pwrites
	syncs     []span   // complete fdatasyncs
	syncing   atomic.Int32
	delivered map[int][]*kmodel.Process
	gate      chan struct{}
	hold      map[int]bool
	held      int // requests that reached the gate

	disk    [diskSectors][]int // the writes a sector may hold (0: none)
	reissue int                // requests served more than once
	allowed int                // requests failed, as the mode allows
}

type opKey struct {
	op     uint8
	sector uint64
}

func opOf(k ioKind) uint8 {
	switch {
	case k.writes():
		return uapi.UBLK_IO_OP_WRITE
	case k == ioFlush:
		return uapi.UBLK_IO_OP_FLUSH
	}
	return uapi.UBLK_IO_OP_READ
}

func (r *killRun) failf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.fails) < 12 {
		r.fails = append(r.fails, fmt.Sprintf(format, args...))
	}
}

func (r *killRun) timeout(what string) {
	r.stuck = true
	r.failf("TIMEOUT (harness): %s after %v; kills done %d of %d", what, harnessWait, r.killsDone(), len(r.pt.kills))
}

func (r *killRun) killsDone() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.next
}

// hook is the model's step hook: it records deliveries and decides kills.
func (r *killRun) hook(s kmodel.Step) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	name, n := s.Name, -1
	if base, num, ok := strings.Cut(name, "#"); ok { // a backend step
		name = base
		n, _ = strconv.Atoi(num)
	} else if s.Req != nil {
		if st := r.live[opKey{s.Req.Op, s.Req.Sector}]; st != nil {
			n = st.spec.n
		}
	}
	if name == "deliver" && n >= 0 {
		r.delivered[n] = append(r.delivered[n], s.Proc)
	}
	cur := r.cur.Load()
	if !r.armed || r.next >= len(r.pt.kills) || cur == nil || s.Proc != cur.proc {
		return false
	}
	k := r.pt.kills[r.next]
	if k.gen != r.gen || k.step != name && k.step != "*" || k.req >= 0 && k.req != n || k.q >= 0 && k.q != s.Queue {
		return false
	}
	if r.count++; r.count < k.nth {
		return false
	}
	r.next, r.count = r.next+1, 0
	r.killed = append(r.killed, landed{name, s.Queue})
	return true
}

// landed is where a kill landed.
type landed struct {
	name  string
	queue int
}

// killBackend is one server's view of the disk file. Every system call on the
// file is preceded by a step, and a dead process makes none.
type killBackend struct {
	r     *killRun
	s     *server
	cache map[int64][]byte // only for forgetfulCache
	mu    sync.Mutex
}

var errDead = fmt.Errorf("the server is dead: %w", syscall.EIO)

func (b *killBackend) Size() int64  { return 1 << 20 }
func (b *killBackend) Close() error { return nil }

func (b *killBackend) lookup(op uint8, off int64) *ioState {
	b.r.mu.Lock()
	defer b.r.mu.Unlock()
	for _, st := range b.r.live {
		sp := st.spec
		lo := int64(sp.sector) * uapi.SectorSize
		if opOf(sp.kind) == op && (op == uapi.UBLK_IO_OP_FLUSH || off >= lo && off < lo+int64(sp.nsect)*uapi.SectorSize) {
			return st
		}
	}
	return nil
}

func (b *killBackend) step(name string, st *ioState) bool {
	if st != nil {
		name += "#" + strconv.Itoa(st.spec.n)
	}
	return b.s.proc.Step(name, nil)
}

// enter parks a request the point wants held until the kill has happened.
func (b *killBackend) enter(st *ioState) {
	if st == nil {
		return
	}
	b.r.mu.Lock()
	gate := b.r.gate
	if gate == nil || !b.r.hold[st.spec.n] || b.r.cur.Load() != b.s {
		b.r.mu.Unlock()
		return
	}
	b.r.held++
	b.r.mu.Unlock()
	<-gate
}

func (b *killBackend) ReadAt(p []byte, off int64) (int, error) {
	b.s.running.Add(1)
	defer b.s.running.Add(-1)
	st := b.lookup(uapi.UBLK_IO_OP_READ, off)
	b.enter(st)
	if b.step("read:before", st) {
		return 0, errDead
	}
	n, err := b.r.file.ReadAt(p, off)
	b.mu.Lock()
	if data, ok := b.cache[off]; ok {
		copy(p, data)
	}
	b.mu.Unlock()
	if b.step("read:after", st) {
		return 0, errDead
	}
	return n, err
}

func (b *killBackend) WriteAt(p []byte, off int64) (int, error)    { return b.write(p, off, false) }
func (b *killBackend) WriteAtFUA(p []byte, off int64) (int, error) { return b.write(p, off, true) }

func (b *killBackend) write(p []byte, off int64, fua bool) (int, error) {
	b.s.running.Add(1)
	defer b.s.running.Add(-1)
	st := b.lookup(uapi.UBLK_IO_OP_WRITE, off)
	b.enter(st)
	if b.step("write:before", st) {
		return 0, errDead
	}
	n := -1
	if st != nil {
		n = st.spec.n
	}
	if b.r.sab == forgetfulCache {
		b.mu.Lock()
		if b.cache == nil {
			b.cache = map[int64][]byte{}
		}
		b.cache[off] = slices.Clone(p)
		b.mu.Unlock()
	} else {
		start := b.r.seq.Add(1)
		half := len(p) / 2
		if _, err := b.r.file.WriteAt(p[:half], off); err != nil {
			return 0, err
		}
		if b.step("write:torn", st) {
			return 0, errDead
		}
		if _, err := b.r.file.WriteAt(p[half:], off+int64(half)); err != nil {
			return 0, err
		}
		b.r.mu.Lock()
		b.r.writes = append(b.r.writes, span{n, start, b.r.seq.Add(1)})
		b.r.mu.Unlock()
	}
	if !fua {
		if b.step("write:after", st) {
			return 0, errDead
		}
		return len(p), nil
	}
	if b.step("fua:before-sync", st) {
		return 0, errDead
	}
	if err := b.sync(); err != nil {
		return 0, err
	}
	if b.step("fua:after-sync", st) {
		return 0, errDead
	}
	return len(p), nil
}

func (b *killBackend) sync() error {
	start := b.r.seq.Add(1)
	b.r.syncing.Add(1)
	err := unix.Fdatasync(int(b.r.file.Fd()))
	b.r.syncing.Add(-1)
	if err != nil {
		return err
	}
	b.r.mu.Lock()
	b.r.syncs = append(b.r.syncs, span{-1, start, b.r.seq.Add(1)})
	b.r.mu.Unlock()
	return nil
}

func (b *killBackend) Flush() error {
	b.s.running.Add(1)
	defer b.s.running.Add(-1)
	st := b.lookup(uapi.UBLK_IO_OP_FLUSH, 0)
	b.enter(st)
	if b.step("flush:before", st) {
		return errDead
	}
	if b.r.sab != idleFlush {
		if err := b.sync(); err != nil {
			return err
		}
	}
	if b.step("flush:after", st) {
		return errDead
	}
	return nil
}

// params is what server s serves with.
func (r *killRun) params(s *server) DeviceParams {
	b := &killBackend{r: r, s: s}
	p := modelParams(b, r.pt.mode)
	p.VolatileCache, p.EnableFUA = true, true
	p.EnableUserCopy, p.Inline, p.NeedGetData = r.pt.userCopy, r.pt.inline, r.pt.getData
	p.ThreadsPerQueue, p.Dispatch = r.pt.threads, r.pt.dispatch
	if r.pt.backend {
		return p
	}
	plain := queue.BackendHandler(b, nil)
	p.Backend, p.Size = nil, b.Size()
	p.Handler = HandlerFunc(func(req *Request) {
		// A read the stream wants in parts: transfer 4 KiB at a time.
		if req.Op == OpRead && req.Length > partBytes && !r.pt.userCopy {
			if st := b.lookup(uapi.UBLK_IO_OP_READ, req.Offset); st != nil && st.spec.kind == ioParts {
				n, err := b.ReadAt(req.Data[:partBytes], req.Offset)
				req.CompleteN(n, err)
				return
			}
		}
		plain.HandleRequest(req)
	})
	return p
}

// newKillRun sets up a modelled machine. It reports nothing by itself: unlike
// newModelHost, so that TestKillAnywhereCanFail can expect failures.
func newKillRun(t *testing.T, pt killPoint, sab sabotage, drop string) *killRun {
	t.Helper()
	h := &modelHost{t: t, k: kmodel.New(kmodel.Config{Version: pt.v, Drop: drop})}
	restore := installTestKernel(testkernel.Kernel{
		Controller: func() (*ctrl.Controller, error) { return ctrl.NewFakeController(h.me.Load().ControlRing, nil) },
		Queue: func(cfg queue.QueueConfig) (*queue.Queue, error) {
			p := h.me.Load()
			return queue.NewFakeQueue(cfg, func(entries uint32) (queue.Ring, error) { return p.NewIORing(cfg.CharFd, entries) })
		},
		OpenChar:  func(path string) (int, error) { return h.me.Load().OpenChar(path) },
		CloseChar: h.k.CloseChar,
	})
	installSysfsReader(t, nil, os.ErrNotExist)
	t.Cleanup(restore)
	// A file in memory: pread, pwrite and fdatasync on it are real calls, and a
	// killed process loses nothing that a disk would have kept. A real disk
	// only adds stalls, long enough on a busy host to look like a hung server.
	fd, err := unix.MemfdCreate("disk", unix.MFD_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}
	file := os.NewFile(uintptr(fd), "disk")
	t.Cleanup(func() { _ = file.Close() })
	if err := file.Truncate(1 << 20); err != nil {
		t.Fatal(err)
	}
	r := &killRun{h: h, pt: pt, sab: sab, file: file, live: map[opKey]*ioState{}, delivered: map[int][]*kmodel.Process{}}
	for i := range r.disk {
		r.disk[i] = []int{0}
	}
	h.k.OnStep(r.hook)
	return r
}

// call runs f, giving up after harnessWait.
func (r *killRun) call(what string, f func() error) (error, bool) {
	done := make(chan error, 1)
	go func() { done <- f() }()
	select {
	case err := <-done:
		return err, true
	case <-time.After(harnessWait):
		r.timeout(what + " has not returned")
		return nil, false
	}
}

func (r *killRun) until(what string, ok func() bool) bool {
	for end := time.Now().Add(harnessWait); !ok(); time.Sleep(200 * time.Microsecond) {
		if time.Now().After(end) {
			r.timeout(what)
			return false
		}
	}
	return true
}

func (r *killRun) newServer() *server {
	s := &server{proc: r.h.become()}
	r.cur.Store(s)
	return s
}

func (r *killRun) start() bool {
	if r.pt.scenario == firstStart || r.pt.scenario == anywhere {
		return r.startKilled()
	}
	s := r.newServer()
	err, ok := r.call("CreateAndServe", func() (err error) {
		s.dev, err = CreateAndServe(context.Background(), r.params(s), nil)
		return err
	})
	if !ok || err != nil {
		r.failf("CreateAndServe: %v", err)
		return false
	}
	r.id = s.dev.ID
	return true
}

// startKilled kills the first server while it creates the device and starts
// the next one the way the deployment guide tells a service to (startServer):
// recover the device if it can be, else delete it and create it again. The
// device number is fixed, as it must be for that.
func (r *killRun) startKilled() bool {
	r.mu.Lock()
	r.armed = true
	r.mu.Unlock()
	params := func(s *server) DeviceParams {
		p := r.params(s)
		p.DeviceID = 0
		return p
	}
	s := r.newServer()
	err, ok := r.call("CreateAndServe", func() (err error) {
		s.dev, err = CreateAndServe(context.Background(), params(s), nil)
		return err
	})
	if !ok {
		return false
	}
	if !s.proc.Dead() {
		if r.pt.scenario == anywhere && err == nil { // the kill comes later
			r.id = s.dev.ID
			return true
		}
		r.failf("NOT REACHED: CreateAndServe survived (%v)", err)
		return false
	}
	// The next start may be killed too, and the one after it must cope.
	for {
		if !r.bury(s) {
			return false
		}
		r.mu.Lock()
		r.gen++
		r.mu.Unlock()
		s = r.newServer()
		err, ok = r.call("startServer", func() (err error) {
			s.dev, err = startServer(context.Background(), 0, params(s), nil)
			return err
		})
		if ok && s.proc.Dead() {
			continue
		}
		if !ok || err != nil {
			r.failf("the next start: %v", err)
			return false
		}
		r.id = s.dev.ID
		return true
	}
}

func (r *killRun) openGate() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.gate != nil {
		close(r.gate)
		r.gate = nil
	}
}

// bury waits until nothing of a server that has ended still runs, and frees
// what its Device held, as the process exit would have.
func (r *killRun) bury(s *server) bool {
	r.openGate()
	if s.dev != nil {
		select {
		case <-s.dev.Done():
		case <-time.After(harnessWait):
			r.timeout("the old server's queues are still running")
			return false
		}
	}
	if !r.until("the old server's backend calls have not returned", func() bool { return s.running.Load() == 0 }) {
		return false
	}
	if s.dev != nil {
		s.dev.mu.Lock()
		defer s.dev.mu.Unlock()
		// A dead engine commits nothing, so a queue that had requests in
		// handlers leaks its memory rather than freeing it. That is right.
		_ = s.dev.releaseQueues(time.Second)
	}
	return true
}

// recover starts new server processes until one has taken the device over and
// is alive.
func (r *killRun) recover() bool {
	if !r.bury(r.cur.Load()) {
		return false
	}
	for range len(r.pt.kills) + 1 {
		r.mu.Lock()
		r.gen++
		r.count = 0
		r.mu.Unlock()
		s := r.newServer()
		var dev *Device
		err, ok := r.call("Recover", func() (err error) {
			dev, err = Recover(context.Background(), r.id, r.params(s), nil)
			return err
		})
		if !ok {
			return false
		}
		s.dev = dev
		if err == nil && !s.proc.Dead() {
			return true
		}
		if !s.proc.Dead() {
			r.failf("Recover by server%d: %v", r.gen, err)
			r.stuck = true
			return false
		}
		if !r.bury(s) {
			return false
		}
	}
	r.failf("every new server was killed")
	return false
}

// submit sends request spec to the disk.
func (r *killRun) submit(spec ioSpec) *ioState {
	st := &ioState{spec: spec, done: make(chan struct{})}
	var data []byte
	switch {
	case spec.kind.writes():
		data = fill(spec.n, spec.sector, spec.nsect)
	case spec.kind.reads():
		data = make([]byte, spec.nsect*uapi.SectorSize)
	}
	var flags uint32
	if spec.kind == ioFUA {
		flags = uint32(FlagFUA)
	}
	r.mu.Lock()
	r.live[opKey{opOf(spec.kind), spec.sector}] = st
	r.reqs = append(r.reqs, st)
	st.sent = r.seq.Add(1)
	r.mu.Unlock()
	st.req = r.h.k.SubmitFlags(r.id, spec.q, opOf(spec.kind), flags, spec.sector, data)
	go func() {
		err := st.req.Wait(2 * requestWait)
		r.mu.Lock()
		st.err, st.ack = err, r.seq.Add(1)
		r.mu.Unlock()
		close(st.done)
	}()
	return st
}

// await waits for the requests, replacing the server if it has been killed.
func (r *killRun) await(states []*ioState) bool {
	end := time.Now().Add(requestWait)
	for _, st := range states {
		for done := false; !done; {
			select {
			case <-st.done:
				done = true
			case <-time.After(200 * time.Microsecond):
				if r.cur.Load().proc.Dead() {
					if !r.recover() {
						return false
					}
					end = time.Now().Add(requestWait)
				}
				if time.Now().After(end) {
					r.stuck = true
					r.failf("TIMEOUT (harness): request %d (%s) never completed after %v; kills done %d of %d; fdatasync calls in progress: %d",
						st.spec.n, st.spec.kind, requestWait, r.killsDone(), len(r.pt.kills), r.syncing.Load())
					return false
				}
			}
		}
	}
	if r.cur.Load().proc.Dead() {
		return r.recover()
	}
	return true
}

// mayFail reports whether the recovery mode allows the request to have failed:
// only one a killed server had been given, and with fail-io one that was
// waiting while there was no server.
func (r *killRun) mayFail(st *ioState, dead []*kmodel.Process) bool {
	if r.pt.mode == RecoveryReissue || !errors.Is(st.err, syscall.EIO) {
		return false
	}
	// The hook takes r.mu with the kernel locked, so ask the kernel without it.
	r.mu.Lock()
	got := slices.Clone(r.delivered[st.spec.n])
	r.mu.Unlock()
	if slices.ContainsFunc(got, (*kmodel.Process).Dead) {
		return true
	}
	return r.pt.mode == RecoveryFailIO && (len(dead) > 0 || st.gap)
}

// settle judges a completed window and records what the disk may hold now.
func (r *killRun) settle(states []*ioState, killedIn []*kmodel.Process) {
	for _, st := range states {
		sp := st.spec
		if st.err != nil {
			if errors.Is(st.err, kmodel.ErrRequestPending) {
				r.failf("LOST: request %d (%s) was never answered", sp.n, sp.kind)
			} else if !r.mayFail(st, killedIn) {
				r.failf("LOST: request %d (%s) failed with %v", sp.n, sp.kind, st.err)
			} else {
				r.allowed++
			}
		}
		if st.req.Served() > 1 && !(sp.kind == ioParts && st.req.Served() <= 3) {
			r.reissue++
		}
		if sp.kind.reads() && st.err == nil {
			r.check(st.req.Data, sp.sector, fmt.Sprintf("read %d", sp.n))
		}
	}
	for _, st := range states {
		sp := st.spec
		if !sp.kind.writes() {
			continue
		}
		for s := sp.sector; s < sp.sector+uint64(sp.nsect); s++ {
			if st.err == nil {
				r.disk[s] = []int{sp.n + 1}
			} else {
				r.disk[s] = append(r.disk[s], sp.n+1)
			}
		}
	}
	r.mu.Lock()
	clear(r.live)
	r.mu.Unlock()
}

func (r *killRun) check(data []byte, sector uint64, who string) {
	for i := 0; i*uapi.SectorSize < len(data); i++ {
		s := sector + uint64(i)
		got := writerOf(data[i*uapi.SectorSize:(i+1)*uapi.SectorSize], s)
		if !slices.Contains(r.disk[s], got) {
			r.failf("LOST: %s: sector %d holds write %d, want one of %v (0: never written; write n is n+1)",
				who, s, got, r.disk[s])
			return
		}
	}
}

// readBack reads everything the stream has used through the device, and
// compares it with the file and with what was acknowledged.
func (r *killRun) readBack(when string) bool {
	if r.cur.Load().proc.Dead() && !r.recover() {
		return false
	}
	const chunk = 64
	before := r.cur.Load().proc
	var states []*ioState
	for i := range diskSectors / chunk {
		states = append(states, r.submit(ioSpec{n: -2 - i, kind: ioRead, q: i % 2, sector: uint64(i * chunk), nsect: chunk}))
	}
	if !r.await(states) {
		return false
	}
	if before.Dead() && r.pt.mode != RecoveryReissue {
		// The reads the dead server held have failed, as these modes say.
		r.mu.Lock()
		clear(r.live)
		r.reqs = r.reqs[:len(r.reqs)-len(states)]
		r.mu.Unlock()
		return r.readBack(when)
	}
	file := make([]byte, diskSectors*uapi.SectorSize)
	if _, err := r.file.ReadAt(file, 0); err != nil {
		r.failf("reading the file: %v", err)
	}
	var got []byte
	for _, st := range states {
		if st.err != nil {
			r.failf("LOST: read back %s: %v", when, st.err)
			continue
		}
		got = append(got, st.req.Data...)
		r.check(st.req.Data, st.spec.sector, "read back "+when)
	}
	if len(got) == len(file) && !slices.Equal(got, file) {
		r.failf("LOST: %s the device does not read what the file holds", when)
	}
	r.mu.Lock()
	clear(r.live)
	r.reqs = r.reqs[:len(r.reqs)-len(states)]
	r.mu.Unlock()
	return true
}

func (r *killRun) window(w int) bool {
	specs := streamWindow(w)
	var states []*ioState
	if w != r.pt.window {
		before := r.cur.Load().proc
		for _, s := range specs {
			states = append(states, r.submit(s))
		}
		if !r.await(states) {
			return false
		}
		var dead []*kmodel.Process
		if before.Dead() {
			dead = append(dead, before)
		}
		r.settle(states, dead)
		return true
	}
	before := r.cur.Load().proc
	ok := false
	switch r.pt.scenario {
	case midStream:
		states, ok = r.killWindow(specs)
	case handOff:
		states, ok = r.handOffWindow(specs)
	}
	if !ok {
		return false
	}
	var dead []*kmodel.Process
	if before.Dead() {
		dead = append(dead, before)
	}
	r.settle(states, dead)
	if done := r.killsDone(); done != len(r.pt.kills) {
		r.failf("NOT REACHED: %d of %d kills happened", done, len(r.pt.kills))
	}
	// Every write acknowledged so far, read through the recovered device.
	return r.readBack("after the kill")
}

// killWindow runs the window the kill falls in. Its other requests are either
// complete before the target is sent, or all parked in the server's backend.
func (r *killRun) killWindow(specs []ioSpec) ([]*ioState, bool) {
	target := r.pt.kills[0].req % windowSize
	var states []*ioState
	r.mu.Lock()
	r.armed = true
	if r.pt.held {
		r.gate, r.hold, r.held = make(chan struct{}), map[int]bool{}, 0
		for i, s := range specs {
			if i != target {
				r.hold[s.n] = true
			}
		}
	}
	r.mu.Unlock()
	for i, s := range specs {
		if i != target {
			states = append(states, r.submit(s))
		}
	}
	if r.pt.held {
		if !r.until("the server did not take the other requests", func() bool {
			r.mu.Lock()
			defer r.mu.Unlock()
			return r.held == windowSize-1
		}) {
			return nil, false
		}
	} else if !r.await(states) {
		return nil, false
	}
	states = append(states, r.submit(specs[target]))
	if r.pt.held {
		// The target goes first: the others stay parked until the kill (the
		// recovery opens the gate) or, if it never comes, until it is done.
		end := time.Now().Add(harnessWait)
		for {
			select {
			case <-states[len(states)-1].done:
				r.openGate()
			case <-time.After(200 * time.Microsecond):
				if !r.cur.Load().proc.Dead() {
					if time.Now().Before(end) {
						continue
					}
					r.timeout("the kill never came")
					return nil, false
				}
			}
			break
		}
	}
	return states, r.await(states)
}

// handOffWindow detaches the server with requests in its hands and others
// arriving, and recovers the device in a new one. With goroutine dispatch the
// requests are in the backend; with inline dispatch each queue's thread is in
// its first one and the others are delivered but not looked at.
func (r *killRun) handOffWindow(specs []ioSpec) ([]*ioState, bool) {
	const parked = 6 // three per queue: each keeps an idle tag, so QUIESCE_DEV can finish
	old := r.cur.Load()
	r.mu.Lock()
	r.armed = true
	r.gate, r.hold, r.held = make(chan struct{}), map[int]bool{}, 0
	for _, s := range specs[:parked] {
		r.hold[s.n] = true
	}
	r.mu.Unlock()
	var states []*ioState
	for _, s := range specs[:parked] {
		states = append(states, r.submit(s))
	}
	taken := parked
	if r.pt.inline {
		taken = 2 // one per queue's thread
	}
	if !r.until("the server did not take the requests", func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.held == taken
	}) {
		return nil, false
	}
	detached := make(chan error, 1)
	quiesces := r.h.k.Count("quiesce")
	go func() { detached <- old.dev.Detach() }()
	// Let Detach get as far as it can with the requests still parked.
	if r.pt.v != kmodel.V6_12 {
		if !r.until("Detach did not quiesce", func() bool {
			return r.h.k.Count("quiesce") > quiesces || old.proc.Dead()
		}) {
			return nil, false
		}
	}
	if r.pt.inline {
		// Give Detach time to tell the engines to leave while their threads
		// are still in the handler. Either order is correct.
		time.Sleep(2 * time.Millisecond)
	}
	for _, s := range specs[parked:] {
		st := r.submit(s)
		st.gap = true
		states = append(states, st)
	}
	r.openGate()
	select {
	case err := <-detached:
		if err != nil && !old.proc.Dead() {
			r.failf("Detach: %v", err)
		}
	case <-time.After(harnessWait):
		r.timeout("Detach has not returned")
		return nil, false
	}
	if !r.recover() {
		return nil, false
	}
	return states, r.await(states)
}

// stop removes the device for good. A kill on the way leaves the next start to
// finish the job, the way a supervised service would.
func (r *killRun) stop() {
	s := r.cur.Load()
	r.mu.Lock()
	r.armed = r.pt.scenario == finalStop
	r.mu.Unlock()
	err, ok := r.call("Close", s.dev.Close)
	if !ok {
		return
	}
	if s.proc.Dead() {
		if !r.bury(s) {
			return
		}
		r.mu.Lock()
		r.gen++
		r.mu.Unlock()
		next := r.newServer()
		info, err := GetDeviceInfo(r.id)
		switch {
		case errors.Is(err, syscall.ENODEV): // the deletion had happened
		case err != nil:
			r.failf("GetDeviceInfo after the kill: %v", err)
		case info.State == KernelStateDead:
			if err, ok := r.call("DeleteDevice", func() error { return DeleteDevice(r.id) }); ok && err != nil {
				r.failf("DEVICE LEFT: DeleteDevice: %v", err)
			}
		default:
			var dev *Device
			err, ok := r.call("Recover to remove", func() (err error) {
				dev, err = Recover(context.Background(), r.id, r.params(next), nil)
				return err
			})
			if !ok {
				return
			}
			if err != nil {
				r.failf("DEVICE LEFT: Recover: %v", err)
				return
			}
			if err, ok := r.call("Close", dev.Close); ok && err != nil {
				r.failf("DEVICE LEFT: Close: %v", err)
			}
		}
	} else if err != nil {
		r.failf("Close: %v", err)
	}
	if !r.h.k.Settle(harnessWait) {
		r.timeout("kernel work still pending")
		return
	}
	if ids := r.h.k.DeviceIDs(); len(ids) != 0 {
		r.failf("DEVICE LEFT: %v after the final stop", ids)
	}
}

// durability checks, from the journal, that what a flush or a FUA write
// promised was on the disk when it was acknowledged: each write acknowledged
// before the flush was sent (and each FUA write itself) has a complete pwrite
// followed by an fdatasync that ended before that acknowledgement.
func (r *killRun) durability() {
	r.mu.Lock()
	defer r.mu.Unlock()
	synced := func(n int, by int64) bool {
		for _, w := range r.writes {
			if w.n != n {
				continue
			}
			for _, s := range r.syncs {
				if s.start > w.end && s.end < by {
					return true
				}
			}
		}
		return false
	}
	seen := map[int]bool{}
	bad := func(format string, args ...any) {
		if len(r.fails) < 12 {
			r.fails = append(r.fails, fmt.Sprintf("UNSYNCED: "+format, args...))
		}
	}
	for _, st := range r.reqs {
		if st.err != nil {
			continue
		}
		switch st.spec.kind {
		case ioFUA:
			if !synced(st.spec.n, st.ack) {
				bad("FUA write %d was acknowledged before it was on the disk", st.spec.n)
			}
		case ioFlush:
			for _, w := range r.reqs {
				if w.spec.kind.writes() && w.err == nil && w.ack < st.sent && !seen[w.spec.n] && !synced(w.spec.n, st.ack) {
					seen[w.spec.n] = true
					bad("flush %d was acknowledged with write %d, done before it was sent, not on the disk",
						st.spec.n, w.spec.n)
				}
			}
		}
	}
}

// run runs the whole stream for the point and returns what went wrong.
func (r *killRun) run() []string {
	if !r.start() {
		return r.fails
	}
	for w := range streamWindows {
		if !r.window(w) || r.stuck {
			r.openGate()
			return r.fails
		}
	}
	if !r.readBack("at the end") {
		return r.fails
	}
	r.stop()
	if done := r.killsDone(); done != len(r.pt.kills) {
		r.failf("NOT REACHED: %d of %d kills happened", done, len(r.pt.kills))
	}
	r.durability()
	if n := r.h.k.Doubled(); n != 0 {
		r.failf("DOUBLED: %d requests were answered twice", n)
	}
	if n := r.h.k.Refused(); n != 0 {
		r.failf("DOUBLED: the driver refused %d io commands", n)
	}
	if v := r.h.k.Violations(); len(v) != 0 {
		r.failf("the driver was misused: %v", v)
	}
	return r.fails
}
