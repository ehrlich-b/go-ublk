// Package kmodel is a model of the kernel's side of ublk: the device states of
// drivers/block/ublk_drv.c, the control commands go-ublk sends, the per-tag
// command protocol, and what happens when a server dies. It exists so recovery
// and cleanup can be tested without a ublk device, a module or root.
//
// It was written from the driver's source, not from go-ublk's behaviour.
// docs/KERNEL-MODEL.md names the source and lists every transition with its
// line; Transitions carries the same lines in code. Only tests import this
// package.
package kmodel

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"ublk.ehrlich.dev/go-ublk/internal/uapi"
)

// Environment variables that steer the tests.
const (
	EnvEnable = "GOUBLK_KMODEL"      // 1: existing tests run against the model
	EnvDrop   = "GOUBLK_KMODEL_DROP" // name of one transition to remove from the model
)

// Version selects which driver source the model follows.
type Version int

// Driver versions the model was read from.
const (
	V6_12 Version = iota // v6.12
	V6_19                // v6.19.14, the newest 6.x tag
	V7_4                 // v7.4
)

// Versions is every modelled driver, oldest first.
var Versions = []Version{V6_12, V6_19, V7_4}

func (v Version) String() string { return [...]string{"v6.12", "v6.19.14", "v7.4"}[v] }

const (
	features612 = uapi.UBLK_F_SUPPORT_ZERO_COPY | uapi.UBLK_F_URING_CMD_COMP_IN_TASK | uapi.UBLK_F_NEED_GET_DATA |
		uapi.UBLK_F_USER_RECOVERY | uapi.UBLK_F_USER_RECOVERY_REISSUE | uapi.UBLK_F_UNPRIVILEGED_DEV |
		uapi.UBLK_F_CMD_IOCTL_ENCODE | uapi.UBLK_F_USER_COPY | uapi.UBLK_F_ZONED
	features619 = features612 | uapi.UBLK_F_USER_RECOVERY_FAIL_IO | uapi.UBLK_F_UPDATE_SIZE |
		uapi.UBLK_F_AUTO_BUF_REG | uapi.UBLK_F_QUIESCE | uapi.UBLK_F_PER_IO_DAEMON | uapi.UBLK_F_BUF_REG_OFF_DAEMON
	features74 = features619 | uapi.UBLK_F_INTEGRITY | uapi.UBLK_F_SAFE_STOP_DEV | uapi.UBLK_F_BATCH_IO |
		uapi.UBLK_F_NO_AUTO_PART_SCAN | uapi.UBLK_F_SHMEM_ZC | uapi.UBLK_F_IO_DESC_SIZE

	enotsupp = syscall.Errno(524) // kernel-internal ENOTSUPP, what v6.12 returns for an unknown command
)

// Features is UBLK_F_ALL of the version's driver.
func (v Version) Features() uint64 { return [...]uint64{features612, features619, features74}[v] }

// Config describes the kernel to model. Zero fields take the version's values.
type Config struct {
	Version       Version
	Features      uint64        // UBLK_F_ALL
	NrCPUs        int           // nr_cpu_ids; default 6
	ParamsSize    int           // sizeof(struct ublk_params)
	ParamTypes    uint32        // UBLK_PARAM_TYPE_ALL
	UnknownErrno  syscall.Errno // result for an unknown control command
	NoGetFeatures bool          // before v6.5
	Unprivileged  bool          // callers lack CAP_SYS_ADMIN
	// Hold keeps deferred kernel work (process exit, char device release,
	// workqueue items) pending until Step or Resume, so a test can look at
	// the device in between.
	Hold bool
	// RequestTimeout stands in for the block layer's request timeout, which
	// is what notices a dead v6.12 server that held every tag of a queue.
	RequestTimeout time.Duration
	// Drop names a transition the driver does not perform. Empty: take it
	// from GOUBLK_KMODEL_DROP when GOUBLK_KMODEL is 1.
	Drop string
}

// Enabled reports whether GOUBLK_KMODEL=1 is set.
func Enabled() bool { return os.Getenv(EnvEnable) == "1" }

// Kernel is one modelled kernel. Everything below mu is guarded by it; cond
// is broadcast on every change, so a kernel thread that sleeps in the driver
// sleeps on cond here.
type Kernel struct {
	cfg Config

	mu         sync.Mutex
	cond       *sync.Cond
	devs       map[uint32]*device // ublk_index_idr
	ctlLocked  bool               // ublk_ctl_mutex
	procs      map[int32]*Process // live thread group leaders
	nextPID    int32
	chars      map[int]*char // by file descriptor in this test process
	pending    []*work
	running    map[*work]bool
	events     []Event
	taken      map[string]int
	missed     map[string]int
	violations []string
	hook       func(Step) bool // see OnStep
	refused    int             // io commands answered with an error
	doubled    int             // second completions of block requests
}

// Event is one transition the model took.
type Event struct {
	Transition string
	DevID      uint32
	State      uint16 // dev_info.state afterwards
}

// New returns a kernel with no devices.
func New(cfg Config) *Kernel {
	def := func(v, d int) int {
		if v == 0 {
			return d
		}
		return v
	}
	if cfg.Features == 0 {
		cfg.Features = cfg.Version.Features()
	}
	cfg.NrCPUs = def(cfg.NrCPUs, 6)
	cfg.ParamsSize = def(cfg.ParamsSize, [...]int{112, 136, 152}[cfg.Version])
	cfg.ParamTypes = uint32(def(int(cfg.ParamTypes), [...]int{1<<4 - 1, 1<<6 - 1, 1<<7 - 1}[cfg.Version]))
	if cfg.UnknownErrno == 0 {
		cfg.UnknownErrno = [...]syscall.Errno{enotsupp, syscall.EOPNOTSUPP, syscall.EOPNOTSUPP}[cfg.Version]
	}
	if cfg.Drop == "" && Enabled() {
		cfg.Drop = os.Getenv(EnvDrop)
	}
	if cfg.Drop != "" && Lookup(cfg.Drop) == nil {
		panic(fmt.Sprintf("kmodel: no transition named %q; known: %s", cfg.Drop, strings.Join(Names(), " ")))
	}
	if cfg.RequestTimeout == 0 {
		cfg.RequestTimeout = 20 * time.Millisecond
	}
	k := &Kernel{cfg: cfg, devs: map[uint32]*device{}, procs: map[int32]*Process{}, nextPID: 1000,
		chars: map[int]*char{}, running: map[*work]bool{}, taken: map[string]int{}, missed: map[string]int{}}
	k.cond = sync.NewCond(&k.mu)
	return k
}

// Version reports the modelled driver.
func (k *Kernel) Version() Version { return k.cfg.Version }

// allows reports whether the model performs transition name. A dropped
// transition is as if its statement had been deleted from the driver.
func (k *Kernel) allows(name string) bool {
	if Lookup(name) == nil {
		panic("kmodel: unlisted transition " + name)
	}
	if k.cfg.Drop == name {
		k.missed[name]++
		return false
	}
	return true
}

// count is allows for the per-request steps, which are too many for Events.
func (k *Kernel) count(name string) bool {
	if !k.allows(name) {
		return false
	}
	k.taken[name]++
	return true
}

func (k *Kernel) record(name string, d *device) {
	k.taken[name]++
	k.events = append(k.events, Event{Transition: name, DevID: d.info.DevID, State: d.info.State})
}

// take is allows and record for a transition that leaves dev_info.state alone.
func (k *Kernel) take(name string, d *device) bool {
	if !k.allows(name) {
		return false
	}
	k.record(name, d)
	return true
}

// setState performs a transition to state.
func (k *Kernel) setState(name string, d *device, state uint16) bool {
	if !k.allows(name) {
		return false
	}
	d.info.State = state
	k.record(name, d)
	k.cond.Broadcast()
	return true
}

func (k *Kernel) violate(format string, args ...any) {
	k.violations = append(k.violations, fmt.Sprintf(format, args...))
}

// Violations lists uses of the driver it would answer with a WARN or worse.
func (k *Kernel) Violations() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.Clone(k.violations)
}

// Events lists the transitions of devices taken so far, without the
// per-request ones.
func (k *Kernel) Events() []Event {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.Clone(k.events)
}

// Took reports whether transition name has happened.
func (k *Kernel) Took(name string) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.taken[name] > 0
}

// Missing describes the dropped transition if the driver reached the point
// where it should have happened, with its source line; otherwise "".
func (k *Kernel) Missing() string {
	k.mu.Lock()
	defer k.mu.Unlock()
	for name, n := range k.missed {
		t := Lookup(name)
		return fmt.Sprintf("transition %q is missing from the model, needed %d time(s): %s -> %s on %s (%s)",
			name, n, t.From, t.To, t.Trigger, t.At(k.cfg.Version))
	}
	return ""
}

// DeviceState is what the driver knows about a device; unlike GET_DEV_INFO it
// is not filtered.
type DeviceState struct {
	State     uint16
	PID       int32 // dev_info.ublksrv_pid as stored
	Open      bool  // UB_STATE_OPEN: /dev/ublkcN is held
	Used      bool  // UB_STATE_USED: the disk exists
	Canceling bool
	Started   int // requests the server holds
	Queued    int // requests waiting for a server or requeued
}

// Device returns the driver's view of id, or false if the id is free.
func (k *Kernel) Device(id uint32) (DeviceState, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	d := k.devs[id]
	if d == nil {
		return DeviceState{}, false
	}
	s := DeviceState{State: d.info.State, PID: d.info.UblksrvPID, Open: d.open, Used: d.used, Canceling: d.canceling,
		Started: d.started()}
	for _, q := range d.queues {
		s.Queued += len(q.waiting) + len(q.requeued)
	}
	return s, true
}

// DeviceIDs lists the registered device numbers.
func (k *Kernel) DeviceIDs() []uint32 {
	k.mu.Lock()
	defer k.mu.Unlock()
	ids := []uint32{}
	for id := range k.devs {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// StateName is the UBLK_S_DEV_* name of a state.
func StateName(s uint16) string {
	switch s {
	case uapi.UBLK_S_DEV_DEAD:
		return "DEAD"
	case uapi.UBLK_S_DEV_LIVE:
		return "LIVE"
	case uapi.UBLK_S_DEV_QUIESCED:
		return "QUIESCED"
	case uapi.UBLK_S_DEV_FAIL_IO:
		return "FAIL_IO"
	}
	return fmt.Sprintf("state(%d)", s)
}

// call is one control command being executed on behalf of a process.
type call struct {
	proc        *Process
	interrupted bool
}

// waitFor sleeps uninterruptibly until pred holds. Caller holds k.mu.
func (k *Kernel) waitFor(pred func() bool) {
	for !pred() {
		k.cond.Wait()
	}
}

// waitInterruptible is waitFor that also ends, returning false, on a signal.
func (k *Kernel) waitInterruptible(c *call, pred func() bool) bool {
	for !pred() {
		if c.interrupted {
			return false
		}
		k.cond.Wait()
	}
	return true
}

// work is deferred kernel work.
type work struct {
	name  string
	delay time.Duration
	dev   *device
	fn    func()
	done  chan struct{}
}

// schedule queues w, or starts it unless work is held. Queueing work that is
// already pending does nothing, like schedule_work.
func (k *Kernel) schedule(w *work) {
	for _, p := range k.pending {
		if w.dev != nil && p.dev == w.dev && p.name == w.name {
			return
		}
	}
	w.done = make(chan struct{})
	if k.cfg.Hold {
		k.pending = append(k.pending, w)
		return
	}
	k.run(w)
}

func (k *Kernel) run(w *work) {
	k.running[w] = true
	go func() {
		time.Sleep(w.delay)
		k.mu.Lock()
		w.fn()
		delete(k.running, w)
		k.cond.Broadcast()
		k.mu.Unlock()
		close(w.done)
	}()
}

// cancelWorkSync removes pending work, or waits for it if it is running.
func (k *Kernel) cancelWorkSync(d *device, name string) {
	k.pending = slices.DeleteFunc(k.pending, func(w *work) bool { return w.dev == d && w.name == name })
	k.waitFor(func() bool {
		for w := range k.running {
			if w.dev == d && w.name == name {
				return false
			}
		}
		return true
	})
}

// Pending names the held work, in order.
func (k *Kernel) Pending() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	var names []string
	for _, w := range k.pending {
		names = append(names, w.name)
	}
	return names
}

// Step runs the oldest held work and waits for it to finish, or for a moment
// if it sleeps on something else. It returns the work's name, or "" if there
// was none.
func (k *Kernel) Step() string {
	k.mu.Lock()
	if len(k.pending) == 0 {
		k.mu.Unlock()
		return ""
	}
	w := k.pending[0]
	k.pending = k.pending[1:]
	k.run(w)
	k.mu.Unlock()
	select {
	case <-w.done:
	case <-time.After(200 * time.Millisecond):
	}
	return w.name
}

// Hold keeps deferred work scheduled from now on pending.
func (k *Kernel) Hold() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.cfg.Hold = true
}

// Resume runs all held work and stops holding.
func (k *Kernel) Resume() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.cfg.Hold = false
	pending := k.pending
	k.pending = nil
	for _, w := range pending {
		k.run(w)
	}
}

// Settle waits until no deferred work is pending or running.
func (k *Kernel) Settle(timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		k.mu.Lock()
		idle := len(k.pending) == 0 && len(k.running) == 0
		k.mu.Unlock()
		if idle || time.Now().After(deadline) {
			return idle
		}
		time.Sleep(200 * time.Microsecond)
	}
}

// ErrKilled is what a killed process's calls into the kernel return. The
// process is gone; its goroutines in the test binary merely have to unwind.
var ErrKilled = errors.New("kmodel: this process was killed")

// Process is a user process of the modelled kernel. Several can share the
// test binary: each names itself os.Getpid(), and the model translates that to
// PID, as if each ran in a pid namespace.
type Process struct {
	PID   int32
	k     *Kernel
	dead  bool
	rings []*IORing
	chars []*char
	calls map[*call]bool
}

// Spawn starts a process.
func (k *Kernel) Spawn() *Process {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.nextPID++
	return k.spawn(k.nextPID)
}

// SpawnPID starts a process with a chosen pid.
func (k *Kernel) SpawnPID(pid int32) *Process {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.spawn(pid)
}

func (k *Kernel) spawn(pid int32) *Process {
	p := &Process{PID: pid, k: k, calls: map[*call]bool{}}
	k.procs[p.PID] = p
	return p
}

// Kernel returns the kernel the process runs on.
func (p *Process) Kernel() *Kernel { return p.k }

// Kill is SIGKILL. The pid is gone when it returns; what the exit then does to
// the ring and the open files is deferred work: "cancel" returns the active
// commands, "close" drops /dev/ublkcN, and the driver may queue its own.
func (p *Process) Kill() {
	p.k.mu.Lock()
	defer p.k.mu.Unlock()
	p.killLocked()
}

func (p *Process) killLocked() {
	k := p.k
	if p.dead {
		return
	}
	p.dead = true
	delete(k.procs, p.PID)
	for c := range p.calls {
		c.interrupted = true
	}
	for _, r := range p.rings {
		r.wake()
	}
	k.cond.Broadcast()
	k.schedule(&work{name: "cancel", fn: func() {
		for _, r := range p.rings {
			r.cancelAll()
		}
		k.schedule(&work{name: "close", fn: func() {
			for _, c := range p.chars {
				c.closed = true
				c.maybeRelease()
			}
		}})
	}})
}

// device is struct ublk_device.
type device struct {
	k         *Kernel
	info      uapi.UblksrvCtrlDevInfo // dev_info
	params    []byte                  // struct ublk_params
	refs      int                     // cdev_dev's reference count
	locked    bool                    // ub->mutex
	open      bool                    // UB_STATE_OPEN
	used      bool                    // UB_STATE_USED
	deleted   bool                    // UB_STATE_DELETED
	stopping  bool                    // UB_STATE_STOPPING (v7.4)
	canceling bool                    // ub->canceling
	unlinked  bool                    // cdev_device_del has run
	completed bool                    // ub->completion (before v7.4)
	tgid      int32                   // ub->ublksrv_tgid
	disk      *disk                   // ub->ub_disk
	quiesced  bool                    // the request queue is quiesced (v6.12)
	queues    []*hwQueue
	bufs      map[int32]bool // shared memory buffers
	mem       int            // memfd standing in for what /dev/ublkcN maps and copies
	char      *char          // ub->ch_file
}

type disk struct {
	refs    int
	openers int
	dead    bool // del_gendisk has begun
}

type hwQueue struct {
	id         uint16
	tags       []tag
	forceAbort bool
	failIO     bool
	canceling  bool
	waiting    []*Request
	requeued   []*Request
	desc       []byte // descriptor array, shared with the server
}

func (d *device) lock()   { d.k.waitFor(func() bool { return !d.locked }); d.locked = true }
func (d *device) unlock() { d.locked = false; d.k.cond.Broadcast() }

func (d *device) get() { d.refs++ }

// put drops a reference; the last one frees the device number.
func (d *device) put() {
	d.refs--
	if d.refs > 0 || !d.k.take("free", d) {
		return
	}
	delete(d.k.devs, d.info.DevID)
	for _, q := range d.queues {
		_ = unix.Munmap(q.desc)
	}
	_ = unix.Close(d.mem)
	d.k.cond.Broadcast()
}

func (d *device) putDisk(disk *disk) {
	disk.refs--
	if disk.refs == 0 { // ublk_free_disk
		d.used = false
		d.put()
	}
}

func (d *device) has(flag uint64) bool { return d.info.Flags&flag != 0 }

// queueIO is ublk_nosrv_dev_should_queue_io (v6.12: ublk_can_use_recovery).
func (d *device) queueIO() bool {
	return d.has(uapi.UBLK_F_USER_RECOVERY) && !d.has(uapi.UBLK_F_USER_RECOVERY_FAIL_IO)
}

func (d *device) recoverable() bool {
	return d.info.State == uapi.UBLK_S_DEV_QUIESCED || d.info.State == uapi.UBLK_S_DEV_FAIL_IO
}

// ready reports that every tag of every queue has been fetched.
func (d *device) ready() bool {
	for _, q := range d.queues {
		if !q.ready() {
			return false
		}
	}
	return true
}

func (q *hwQueue) ready() bool {
	for i := range q.tags {
		if !q.tags[i].fetched {
			return false
		}
	}
	return true
}

func (d *device) started() int {
	n := 0
	for _, q := range d.queues {
		for i := range q.tags {
			if q.tags[i].req != nil {
				n++
			}
		}
	}
	return n
}

func (d *device) setCanceling(v bool) {
	d.canceling = v
	for _, q := range d.queues {
		q.canceling = v
	}
}
