package kmodel

import (
	"errors"
	"slices"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"ublk.ehrlich.dev/go-ublk/internal/uapi"
)

// Request is one block-layer request on /dev/ublkbN.
type Request struct {
	Op     uint8
	Sector uint64
	Nr     uint32 // sectors
	Data   []byte // payload of a write, or filled by a read
	Flags  uint32 // UBLK_IO_F_* bits of the descriptor, such as FUA
	pos    int    // bytes already transferred
	queue  int
	served int // times the driver handed it to a server
	ended  bool
	err    error
	done   chan struct{}
}

// ErrRequestPending is returned by Wait when the request has not completed.
var ErrRequestPending = errors.New("kmodel: request still pending")

// Wait blocks until the request completes and returns its error.
func (r *Request) Wait(timeout time.Duration) error {
	select { // a finished request is never pending, however short the timeout
	case <-r.done:
		return r.err
	default:
	}
	select {
	case <-r.done:
		return r.err
	case <-time.After(timeout):
		return ErrRequestPending
	}
}

// Served is how often the driver handed the request to a server. Read it only
// after Wait has returned.
func (r *Request) Served() int { return r.served }

// Sent is how many bytes of the request have completed, for one still going
// around after a partial completion. Call it from a step hook only.
func (r *Request) Sent() int { return r.pos }

func (r *Request) end(err error) {
	r.ended = true
	r.err = err
	close(r.done)
}

// Submit sends a request to hardware queue qid of a device's disk.
func (k *Kernel) Submit(id uint32, qid int, op uint8, sector uint64, data []byte) *Request {
	return k.SubmitFlags(id, qid, op, 0, sector, data)
}

// SubmitFlags is Submit with UBLK_IO_F_* bits for the request's descriptor.
func (k *Kernel) SubmitFlags(id uint32, qid int, op uint8, flags uint32, sector uint64, data []byte) *Request {
	k.mu.Lock()
	defer k.mu.Unlock()
	r := &Request{Op: op, Flags: flags, Sector: sector, Nr: uint32(len(data) / uapi.SectorSize), Data: data,
		queue: qid, done: make(chan struct{})}
	d := k.devs[id]
	if d == nil || d.disk == nil || d.disk.dead {
		r.end(syscall.ENXIO)
		return r
	}
	q := d.queues[qid]
	k.at(Step{Name: "arrive", Req: r, Queue: qid, Tag: -1, Proc: k.procs[d.tgid]})
	q.waiting = append(q.waiting, r)
	d.runQueue(q)
	return r
}

// OpenDisk opens /dev/ublkbN; the returned function closes it.
func (k *Kernel) OpenDisk(id uint32) (func(), error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	d := k.devs[id]
	if d == nil || d.disk == nil || d.disk.dead {
		return nil, syscall.ENXIO
	}
	disk := d.disk
	disk.refs++
	disk.openers++
	return func() {
		k.mu.Lock()
		defer k.mu.Unlock()
		disk.openers--
		d.putDisk(disk)
		k.cond.Broadcast()
	}, nil
}

// runQueue offers waiting requests to the driver while tags are free.
func (d *device) runQueue(q *hwQueue) {
	for !d.quiesced && len(q.waiting) > 0 {
		t := slices.IndexFunc(q.tags, func(t tag) bool { return t.req == nil })
		if t < 0 {
			return
		}
		r := q.waiting[0]
		q.waiting = q.waiting[1:]
		d.queueRq(q, t, r)
	}
}

// kickRequeue is blk_mq_kick_requeue_list.
func (d *device) kickRequeue() {
	for _, q := range d.queues {
		q.waiting = append(q.requeued, q.waiting...)
		q.requeued = nil
		d.runQueue(q)
	}
}

// queueRq is ublk_queue_rq.
func (d *device) queueRq(q *hwQueue, t int, r *Request) {
	if q.failIO || (d.queueIO() && q.forceAbort) {
		d.endRequest(r, syscall.EIO)
		return
	}
	if q.canceling {
		d.abortRq(q, r)
		return
	}
	d.dispatch(q, t, r)
}

// abortRq is __ublk_abort_rq: a request the driver cannot hand to a server.
func (d *device) abortRq(q *hwQueue, r *Request) {
	if d.queueIO() {
		if d.k.take("requeue-new", d) {
			q.requeued = append(q.requeued, r)
		} else {
			d.endRequest(r, syscall.EIO)
		}
		return
	}
	d.endRequest(r, syscall.EIO)
}

// failReq is __ublk_fail_req: a request the dead server had taken.
func (d *device) failReq(q *hwQueue, t *tag) {
	r := t.req
	t.req = nil
	if d.has(uapi.UBLK_F_USER_RECOVERY) && d.has(uapi.UBLK_F_USER_RECOVERY_REISSUE) {
		if d.k.take("reissue", d) {
			q.requeued = append(q.requeued, r)
			d.k.cond.Broadcast()
		} else {
			d.endRequest(r, syscall.EIO)
		}
		return
	}
	if d.k.take("fail-inflight", d) {
		d.endRequest(r, syscall.EIO)
	} else {
		t.req = r
	}
}

func (d *device) endRequest(r *Request, err error) {
	if r.ended {
		d.k.doubled++
		d.k.violate("device %d: a request was ended twice", d.info.DevID)
		return
	}
	r.end(err)
	d.k.cond.Broadcast()
}

// dispatch is ublk_dispatch_req, which runs in the server's task.
func (d *device) dispatch(q *hwQueue, i int, r *Request) {
	t := &q.tags[i]
	if t.flags&TagActive == 0 || t.cmd == nil {
		d.k.violate("queue %d tag %d: request dispatched without an active command (flags %v)", q.id, i, t.flags)
		d.endRequest(r, syscall.EIO)
		return
	}
	if t.cmd.ring.proc.dead {
		d.abortRq(q, r)
		return
	}
	t.req = r
	d.writeDesc(q, i)
	if d.has(uapi.UBLK_F_NEED_GET_DATA) && r.Op == uapi.UBLK_IO_OP_WRITE {
		if d.k.count("ask-data") {
			t.flags |= TagNeedGetData
			d.completeCmd(q, i, uapi.UBLK_IO_RES_NEED_GET_DATA)
		}
		return
	}
	d.start(q, i)
}

// start hands the request's data and the command back to the server.
func (d *device) start(q *hwQueue, i int) {
	if !d.k.count("dispatch") {
		return
	}
	t := &q.tags[i]
	t.req.served++
	d.writeDesc(q, i)
	if r := t.req; r.Op == uapi.UBLK_IO_OP_WRITE {
		if d.has(uapi.UBLK_F_USER_COPY) {
			pos, _ := uapi.UserCopyOffset(q.id, uint16(i), 0)
			_, _ = unix.Pwrite(d.mem, r.Data[r.pos:], pos)
		} else if t.addr != 0 {
			copy(userMemory(t.addr, len(r.Data)-r.pos), r.Data[r.pos:])
		}
	}
	d.completeCmd(q, i, uapi.UBLK_IO_RES_OK)
}

// completeCmd is ublk_complete_io_cmd: the tag now belongs to the server.
func (d *device) completeCmd(q *hwQueue, i int, res int32) {
	t := &q.tags[i]
	t.flags = t.flags&^TagActive | TagOwned
	cmd := t.cmd
	t.cmd = nil
	// Read before complete, which may release the file and with it the tags.
	r, proc := t.req, cmd.ring.proc
	cmd.req, cmd.queue, cmd.tag = r, int(q.id), i
	cmd.complete(res)
	if !proc.dead {
		d.k.at(Step{Name: "deliver", Req: r, Queue: int(q.id), Tag: i, Proc: proc})
	}
}

func (d *device) writeDesc(q *hwQueue, i int) {
	t := &q.tags[i]
	r := t.req
	stride := 24
	if d.has(uapi.UBLK_F_IO_DESC_SIZE) {
		stride = int(d.info.IODescSize)
	}
	iod := (*uapi.UblksrvIODesc)(unsafe.Pointer(&q.desc[i*stride]))
	*iod = uapi.UblksrvIODesc{OpFlags: uint32(r.Op) | r.Flags, NrSectors: r.Nr - uint32(r.pos/uapi.SectorSize),
		StartSector: r.Sector + uint64(r.pos/uapi.SectorSize), Addr: t.addr}
}

// commit is __ublk_complete_rq for a server's result.
func (d *device) commit(q *hwQueue, i int, result int32, addr uint64) {
	t := &q.tags[i]
	r := t.req
	t.req = nil
	want := len(r.Data) - r.pos
	if r.Op == uapi.UBLK_IO_OP_READ && result > 0 {
		n := min(int(result), want)
		if d.has(uapi.UBLK_F_USER_COPY) {
			pos, _ := uapi.UserCopyOffset(q.id, uint16(i), 0)
			_, _ = unix.Pread(d.mem, r.Data[r.pos:r.pos+n], pos)
		} else if addr != 0 {
			copy(r.Data[r.pos:r.pos+n], userMemory(addr, n))
		}
	}
	readWrite := r.Op == uapi.UBLK_IO_OP_READ || r.Op == uapi.UBLK_IO_OP_WRITE
	switch {
	case result < 0:
		d.endRequest(r, syscall.Errno(-result))
	case result == 0 && r.Op == uapi.UBLK_IO_OP_READ:
		d.endRequest(r, syscall.EIO)
	case !readWrite || int(result) >= want:
		d.endRequest(r, nil)
	default: // partial: the rest goes around again
		r.pos += int(result)
		q.waiting = append(q.waiting, r)
	}
	d.k.cond.Broadcast()
	d.runQueue(q)
}

// userMemory is copy_to_user/copy_from_user on the server's buffers, which
// live in this test process.
//
//go:nocheckptr
func userMemory(addr uint64, n int) []byte {
	if n == 0 {
		return nil
	}
	p := *(*unsafe.Pointer)(unsafe.Pointer(&addr))
	return unsafe.Slice((*byte)(p), n)
}
