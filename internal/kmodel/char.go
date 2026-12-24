package kmodel

import (
	"slices"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"ublk.ehrlich.dev/go-ublk/internal/uapi"
)

// char is one open file of /dev/ublkcN.
type char struct {
	dev      *device
	proc     *Process
	closed   bool // the descriptor is closed
	cmds     int  // commands holding a reference on the file
	released bool
}

// tag is struct ublk_io.
type tag struct {
	flags   TagFlags
	fetched bool // counted in nr_io_ready
	cmd     *ioCmd
	owner   *IORing // the task that fetched it
	addr    uint64
	req     *Request
}

// ioCmd is an io command the driver holds.
type ioCmd struct {
	ring     *IORing
	char     *char
	userData uint64
	// What the completion is about, for the "reap" step; set by completeCmd.
	req        *Request
	queue, tag int
}

// complete is io_uring_cmd_done.
func (c *ioCmd) complete(res int32) {
	info := Step{Queue: -1, Tag: -1}
	if c.req != nil {
		info = Step{Req: c.req, Queue: c.queue, Tag: c.tag}
	}
	c.ring.postStep(c.userData, res, info)
	c.char.cmds--
	c.char.maybeRelease()
}

// OpenChar opens /dev/ublkcN and returns a descriptor whose mappings and
// user-copy offsets reach the modelled device.
func (p *Process) OpenChar(path string) (int, error) {
	k := p.k
	k.mu.Lock()
	defer k.mu.Unlock()
	open := Step{Name: "open:before", Queue: -1, Tag: -1, Proc: p}
	if k.at(open) {
		return -1, ErrKilled
	}
	digits, ok := strings.CutPrefix(path, "/dev/ublkc")
	id, err := strconv.ParseUint(digits, 10, 32)
	d := k.devs[uint32(id)]
	if !ok || err != nil || d == nil || d.unlinked {
		return -1, syscall.ENOENT
	}
	if d.open {
		return -1, syscall.EBUSY
	}
	fd, err := unix.FcntlInt(uintptr(d.mem), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	c := &char{dev: d, proc: p}
	if k.take("open", d) {
		d.open = true
	}
	d.get()
	d.tgid = p.PID
	d.char = c
	p.chars = append(p.chars, c)
	k.chars[fd] = c
	open.Name = "open:after"
	if k.at(open) { // the exit closes the file
		delete(k.chars, fd)
		_ = unix.Close(fd)
		return -1, ErrKilled
	}
	return fd, nil
}

// CloseChar closes a descriptor OpenChar returned, whichever process owns it.
func (k *Kernel) CloseChar(fd int) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	c := k.chars[fd]
	if c == nil {
		return syscall.EBADF
	}
	k.at(Step{Name: "char-close:before", Queue: -1, Tag: -1, Proc: c.proc})
	delete(k.chars, fd)
	if !c.proc.dead { // otherwise the exit closes it
		c.closed = true
		c.maybeRelease()
	}
	return unix.Close(fd)
}

// maybeRelease runs ublk_ch_release once nothing references the file.
func (c *char) maybeRelease() {
	if !c.closed || c.cmds > 0 || c.released {
		return
	}
	c.released = true
	d := c.dev
	k := d.k
	if !k.take("release", d) {
		return
	}
	d.char = nil
	if k.cfg.Version == V6_12 {
		d.open = false
		k.blkTimeout(d)
	} else {
		d.get()
		k.schedule(&work{name: "exit_work", dev: d, fn: func() { k.exitWork(d) }})
	}
	d.put()
	k.cond.Broadcast()
}

// blkTimeout is ublk_timeout (v6.12): with every command of a queue in flight
// no cancel can run, so the request timeout notices the dead server.
func (k *Kernel) blkTimeout(d *device) {
	for _, q := range d.queues {
		if d.disk == nil || slices.ContainsFunc(q.tags, func(t tag) bool { return t.flags&TagActive != 0 || t.req == nil }) {
			continue
		}
		k.schedule(&work{name: "timeout", dev: d, delay: k.cfg.RequestTimeout, fn: func() {
			for _, q := range d.queues {
				if !slices.ContainsFunc(q.tags, func(t tag) bool { return t.flags&TagActive != 0 || t.req == nil }) &&
					k.take("timeout", d) && k.abortRequests612(d, q) {
					k.scheduleNoServer612(d)
				}
			}
		}})
		return
	}
}

// ioCommand is ublk_ch_uring_cmd for the per-tag commands. queued reports that
// the driver kept the command; otherwise res is its result.
func (k *Kernel) ioCommand(r *IORing, op uint32, cmd uapi.UblksrvIOCmd, userData uint64) (res int32, queued bool) {
	d := r.char.dev
	if t := op >> 8 & 0xff; t != 'u' && t != 0 {
		return neg(syscall.EOPNOTSUPP), false
	}
	if int(cmd.QID) >= len(d.queues) || int(cmd.Tag) >= int(d.info.QueueDepth) {
		return neg(syscall.EINVAL), false
	}
	q := d.queues[cmd.QID]
	t := &q.tags[cmd.Tag]
	rules := TagRules{Version: k.cfg.Version, Flags: d.info.Flags}
	nr := op & 0xff
	if nr != uapi.UBLK_IO_FETCH_REQ && t.owner != r {
		return neg(syscall.EINVAL), false
	}
	hold := func() {
		t.cmd = &ioCmd{ring: r, char: r.char, userData: userData}
		t.flags = t.flags&^TagOwned | TagActive
		t.addr = cmd.Addr
		r.char.cmds++
	}
	switch nr {
	case uapi.UBLK_IO_FETCH_REQ:
		ready := d.ready()
		if k.cfg.Version == V6_12 {
			ready = q.ready()
		}
		if res := rules.Fetch(t.flags, ready, d.stopping, cmd.Addr); res != 0 {
			return res, false
		}
		if !k.count("fetch") {
			return 0, true
		}
		hold()
		t.owner = r
		t.fetched = true
		k.markReady(d, q, t)
	case uapi.UBLK_IO_COMMIT_AND_FETCH_REQ:
		op := uint8(0)
		if t.req != nil {
			op = t.req.Op
		}
		if res := rules.Commit(t.flags, op, cmd.Addr); res != 0 {
			return res, false
		}
		if !k.count("commit") {
			return 0, true
		}
		hold()
		if t.req != nil { // nil: v6.12 failed it under a server that lives on
			d.commit(q, int(cmd.Tag), cmd.Result, cmd.Addr)
		}
	case uapi.UBLK_IO_NEED_GET_DATA:
		if res := rules.GetData(t.flags); res != 0 {
			return res, false
		}
		if !k.count("get-data") {
			return 0, true
		}
		hold()
		t.flags &^= TagNeedGetData
		if t.req != nil {
			d.start(q, int(cmd.Tag))
		}
	default:
		return neg(syscall.EINVAL), false
	}
	return 0, true
}

// markReady is ublk_mark_io_ready.
func (k *Kernel) markReady(d *device, q *hwQueue, t *tag) {
	if k.cfg.Version == V7_4 {
		t.flags &^= TagCanceled
		if q.ready() {
			if !d.canceling {
				q.canceling = false
			}
			q.failIO, q.forceAbort = false, false
		}
	}
	if d.ready() && k.take("ready", d) {
		if k.cfg.Version == V6_19 {
			for _, q := range d.queues {
				for i := range q.tags {
					q.tags[i].flags &^= TagCanceled
				}
				q.failIO = false
			}
			d.setCanceling(false)
		}
		d.completed = true
	}
	k.cond.Broadcast()
}

// devReady is what START_DEV and END_USER_RECOVERY wait for.
func (d *device) devReady() bool {
	if d.k.cfg.Version == V7_4 {
		return d.k.cfg.Drop != "ready" && d.ready() || d.stopping
	}
	return d.completed
}

// cancelFn is ublk_uring_cmd_cancel_fn: io_uring gives back a command because
// its ring or task is going away.
func (k *Kernel) cancelFn(d *device, q *hwQueue, i int) {
	schedule := false
	switch k.cfg.Version {
	case V6_12:
		schedule = k.abortRequests612(d, q)
	case V6_19:
		if d.disk != nil && !d.canceling && k.take("cancel", d) {
			d.setCanceling(true)
		}
	case V7_4:
		if !d.canceling && k.take("cancel", d) {
			d.setCanceling(true)
		}
	}
	d.cancelCmd(q, i)
	if schedule {
		k.scheduleNoServer612(d)
	}
	k.cond.Broadcast()
}

// cancelCmd is ublk_cancel_cmd.
func (d *device) cancelCmd(q *hwQueue, i int) {
	t := &q.tags[i]
	if t.flags&TagActive == 0 || t.flags&TagCanceled != 0 || !d.k.count("abort-cmd") {
		return
	}
	t.flags |= TagCanceled
	if cmd := t.cmd; cmd != nil {
		t.cmd = nil
		cmd.complete(uapi.UBLK_IO_RES_ABORT)
	}
}

// cancelDev is ublk_cancel_dev.
func (d *device) cancelDev() {
	for _, q := range d.queues {
		for i := range q.tags {
			d.cancelCmd(q, i)
		}
	}
}

// abortQueue is ublk_abort_queue.
func (d *device) abortQueue(q *hwQueue) {
	for i := range q.tags {
		t := &q.tags[i]
		if t.req != nil && t.flags&TagActive == 0 {
			d.failReq(q, t)
		}
	}
}

// abortRequests612 is v6.12's ublk_abort_requests.
func (k *Kernel) abortRequests612(d *device, q *hwQueue) bool {
	if q.canceling || !k.take("cancel", d) {
		return false
	}
	q.canceling = true
	if d.disk == nil {
		return false
	}
	d.abortQueue(q)
	return true
}

func (k *Kernel) scheduleNoServer612(d *device) {
	if d.has(uapi.UBLK_F_USER_RECOVERY) {
		k.schedule(&work{name: "quiesce_work", dev: d, fn: func() {
			d.lock()
			if d.info.State == uapi.UBLK_S_DEV_LIVE {
				k.quiesceQueue(d)
				k.setState("exit-quiesce", d, uapi.UBLK_S_DEV_QUIESCED)
			}
			d.unlock()
			d.cancelDev()
		}})
		return
	}
	k.schedule(&work{name: "stop_work", dev: d, fn: func() { k.stopDev612(d, "exit-stop") }})
}

// quiesceQueue stops dispatch and waits until the server holds no request.
func (k *Kernel) quiesceQueue(d *device) {
	d.quiesced = true
	k.waitFor(func() bool { return d.started() == 0 })
}

// stopDev612 is v6.12's ublk_stop_dev.
func (k *Kernel) stopDev612(d *device, transition string) {
	d.lock()
	if d.info.State != uapi.UBLK_S_DEV_DEAD {
		if d.has(uapi.UBLK_F_USER_RECOVERY) {
			if d.info.State == uapi.UBLK_S_DEV_LIVE {
				k.quiesceQueue(d)
			}
			for _, q := range d.queues {
				q.forceAbort = true
			}
			d.quiesced = false
			d.kickRequeue()
		}
		k.delGendisk(d, transition)
	}
	d.unlock()
	d.cancelDev()
}

// delGendisk is del_gendisk followed by ublk_detach_disk. It returns only when
// every request has completed. Caller holds ub->mutex.
func (k *Kernel) delGendisk(d *device, transition string) {
	if d.disk == nil {
		// v6.x: ADD_DEV kept a caller-supplied state other than DEAD.
		k.violate("device %d: stop in state %s without a disk", d.info.DevID, StateName(d.info.State))
		return
	}
	if !k.allows(transition) {
		return
	}
	d.disk.dead = true
	k.waitFor(func() bool {
		for _, q := range d.queues {
			if len(q.waiting) > 0 || len(q.requeued) > 0 {
				return false
			}
		}
		return d.started() == 0
	})
	disk := d.disk
	d.info.State = uapi.UBLK_S_DEV_DEAD
	d.info.UblksrvPID = -1
	k.record(transition, d)
	d.disk = nil
	d.putDisk(disk)
	k.cond.Broadcast()
}

// stopUnlocked is ublk_stop_dev_unlocked (v6.19, v7.4). Caller holds ub->mutex.
func (k *Kernel) stopUnlocked(d *device, transition string) {
	if d.info.State == uapi.UBLK_S_DEV_DEAD {
		return
	}
	if d.queueIO() {
		if d.info.State == uapi.UBLK_S_DEV_LIVE { // ublk_force_abort_dev
			k.quiesceQueue(d)
		}
		for _, q := range d.queues {
			q.forceAbort = true
		}
		d.quiesced = false
		d.kickRequeue()
	}
	k.delGendisk(d, transition)
}

// exitWork is ublk_ch_release_work_fn: the server has let go of /dev/ublkcN
// and io_uring has given back every command. Until this runs, the device
// says LIVE though it has no server.
func (k *Kernel) exitWork(d *device) {
	disk := d.disk
	if disk == nil && k.cfg.Version == V6_19 {
		if k.take("reopen", d) {
			d.open = false
		}
		d.put()
		k.cond.Broadcast()
		return
	}
	if disk != nil {
		disk.refs++
		d.setCanceling(true)
		for _, q := range d.queues {
			d.abortQueue(q)
		}
		d.kickRequeue()
	}
	d.lock()
	if d.disk != nil {
		switch {
		case !d.has(uapi.UBLK_F_USER_RECOVERY):
			for _, q := range d.queues {
				q.forceAbort = true
			}
			k.stopUnlocked(d, "exit-stop")
		case d.queueIO():
			k.setState("exit-quiesce", d, uapi.UBLK_S_DEV_QUIESCED)
		default:
			if k.setState("exit-fail-io", d, uapi.UBLK_S_DEV_FAIL_IO) {
				for _, q := range d.queues {
					q.failIO = true
				}
			}
		}
	}
	d.resetChar()
	d.stopping = false
	if k.cfg.Version == V7_4 {
		d.canceling = false
	}
	d.unlock()
	if disk != nil {
		d.putDisk(disk)
	}
	if k.take("reopen", d) {
		d.open = false
	}
	d.put()
	k.cond.Broadcast()
}

// resetChar is ublk_reset_ch_dev: forget the old server's commands.
func (d *device) resetChar() {
	for _, q := range d.queues {
		for i := range q.tags {
			t := &q.tags[i]
			t.flags &= TagCanceled
			t.cmd, t.owner, t.addr, t.fetched = nil, nil, 0, false
		}
	}
	d.tgid = -1
}
