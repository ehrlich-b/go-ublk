package kmodel

import (
	"context"
	"fmt"
	"os"
	"slices"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"ublk.ehrlich.dev/go-ublk/internal/uapi"
	"ublk.ehrlich.dev/go-ublk/internal/uring"
)

// cancelGrace is how long internal/uring waits for a cancelled command.
const cancelGrace = time.Second

// CtrlRing is an io_uring on /dev/ublk-control. It implements the part of
// uring.Ring the control plane uses.
type CtrlRing struct {
	uring.Ring
	proc *Process
}

// ControlRing opens a control ring for the process.
func (p *Process) ControlRing() (uring.Ring, error) {
	p.k.mu.Lock()
	defer p.k.mu.Unlock()
	if p.dead {
		return nil, ErrKilled
	}
	return &CtrlRing{proc: p}, nil
}

// Close releases the ring.
func (r *CtrlRing) Close() error { return nil }

type ctrlResult int32

func (r ctrlResult) Value() int32     { return int32(r) }
func (r ctrlResult) UserData() uint64 { return 0 }
func (r ctrlResult) Error() error {
	if r < 0 {
		return fmt.Errorf("operation failed with result: %d", int32(r))
	}
	return nil
}

// SubmitCtrlCmd is SubmitCtrlCmdContext without a context.
func (r *CtrlRing) SubmitCtrlCmd(op uint32, cmd *uapi.UblksrvCtrlCmd, ud uint64) (uring.Result, error) {
	return r.SubmitCtrlCmdContext(context.Background(), op, cmd, ud)
}

// SubmitCtrlCmdContext runs one control command. When ctx ends the command
// gets a signal, as IORING_OP_ASYNC_CANCEL gives it, and only a command
// sleeping interruptibly ends early.
func (r *CtrlRing) SubmitCtrlCmdContext(ctx context.Context, op uint32, cmd *uapi.UblksrvCtrlCmd, _ uint64) (uring.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	h := *cmd
	var user, buf []byte
	if h.Addr != 0 && h.Len != 0 {
		user = userMemory(h.Addr, int(h.Len))
		buf = slices.Clone(user) // the staging buffer internal/uring gives the kernel
	}
	k, c := r.proc.k, &call{proc: r.proc}
	if nr := op & 0xff; (nr == uapi.UBLK_CMD_START_DEV || nr == uapi.UBLK_CMD_END_USER_RECOVERY) && int(h.Data) == os.Getpid() {
		h.Data = uint64(r.proc.PID)
	}
	step := Step{Name: "ctl:" + ctlName(op) + ":before", Queue: -1, Tag: -1, Proc: r.proc}
	if op&0xff == uapi.UBLK_CMD_GET_QUEUE_AFFINITY {
		step.Queue = int(h.Data)
	}
	k.mu.Lock()
	if k.at(step) {
		k.mu.Unlock()
		return nil, ErrKilled
	}
	r.proc.calls[c] = true
	k.mu.Unlock()
	done := make(chan int32, 1)
	go func() {
		k.mu.Lock()
		res := k.control(c, op, h, buf)
		delete(r.proc.calls, c)
		step.Name = "ctl:" + ctlName(op) + ":after"
		k.at(step) // the command took effect; a kill here hides its result
		k.mu.Unlock()
		done <- res
	}()
	finish := func(res int32) uring.Result {
		copy(user, buf)
		return ctrlResult(res)
	}
	select {
	case res := <-done:
		if r.proc.Dead() {
			return nil, ErrKilled
		}
		return finish(res), nil
	case <-ctx.Done():
	}
	k.mu.Lock()
	c.interrupted = true
	k.cond.Broadcast()
	k.mu.Unlock()
	select {
	case res := <-done:
		if r.proc.Dead() {
			return nil, ErrKilled
		}
		return finish(res), fmt.Errorf("control command cancelled (%w): %w", ctx.Err(), uring.ErrCtrlCanceled)
	case <-time.After(cancelGrace):
		return nil, fmt.Errorf("control command still running %s after cancel (%w): %w", cancelGrace, ctx.Err(), uring.ErrCtrlTimeout)
	}
}

// IORing is a queue thread's io_uring: per-tag commands on /dev/ublkcN and the
// eventfd read the engine sleeps on. It implements internal/queue's ring.
type IORing struct {
	proc   *Process
	char   *char
	closed bool
	kick   chan struct{}
	sq     []uring.SQE
	sqLen  int
	cq     []uring.CQE
	cqStep []Step // what each entry of cq is about
	reaped bool   // the head of cq has had its "reap" step
	wakeFd int
	wakeUD uint64
	armed  bool
}

// NewIORing sets up a ring for the process's descriptor charFd.
func (p *Process) NewIORing(charFd int, entries uint32) (*IORing, error) {
	k := p.k
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.at(Step{Name: "ring-setup:before", Queue: -1, Tag: -1, Proc: p}) {
		return nil, ErrKilled
	}
	c := k.chars[charFd]
	if c == nil || c.proc != p {
		return nil, syscall.EBADF
	}
	r := &IORing{proc: p, char: c, kick: make(chan struct{}, 1), sq: make([]uring.SQE, entries)}
	p.rings = append(p.rings, r)
	return r, nil
}

func (r *IORing) wake() {
	select {
	case r.kick <- struct{}{}:
	default:
	}
}

func (r *IORing) post(userData uint64, res int32) {
	r.postStep(userData, res, Step{Queue: -1, Tag: -1})
}

func (r *IORing) postStep(userData uint64, res int32, about Step) {
	r.cq = append(r.cq, uring.CQE{UserData: userData, Res: res})
	r.cqStep = append(r.cqStep, about)
	r.wake()
}

// GetSQE returns a cleared submission entry, or nil if the queue is full.
func (r *IORing) GetSQE() *uring.SQE {
	if r.sqLen == len(r.sq) {
		return nil
	}
	sqe := &r.sq[r.sqLen]
	*sqe = uring.SQE{}
	r.sqLen++
	return sqe
}

// Submit issues the prepared entries.
func (r *IORing) Submit() (int, error) {
	r.proc.k.mu.Lock()
	defer r.proc.k.mu.Unlock()
	return r.submit()
}

func (r *IORing) submit() (int, error) {
	if r.proc.dead {
		return 0, ErrKilled
	}
	n := r.sqLen
	// A SIGKILL does not stop io_uring_enter halfway through submitting: a
	// process killed "before" issues none of the batch, "after" all of it.
	var steps []Step
	for i := range r.sq[:n] {
		if s, ok := r.stepOf(&r.sq[i]); ok {
			steps = append(steps, s)
		}
	}
	at := func(when string) bool {
		for _, s := range steps {
			s.Name += when
			if r.proc.k.at(s) {
				return true
			}
		}
		return false
	}
	if at(":before") {
		return 0, ErrKilled
	}
	r.sqLen = 0
	for i := range r.sq[:n] {
		r.issue(&r.sq[i])
	}
	if at(":after") {
		return n, ErrKilled
	}
	return n, nil
}

// stepOf describes a per-tag command about to be issued.
func (r *IORing) stepOf(sqe *uring.SQE) (Step, bool) {
	if sqe.Opcode != uring.IORING_OP_URING_CMD {
		return Step{}, false
	}
	cmd := (*uapi.UblksrvIOCmd)(unsafe.Pointer(sqe.Cmd()))
	name := map[uint32]string{uapi.UBLK_IO_FETCH_REQ: "fetch", uapi.UBLK_IO_COMMIT_AND_FETCH_REQ: "commit",
		uapi.UBLK_IO_NEED_GET_DATA: "get-data"}[sqe.CmdOp()&0xff]
	if name == "" {
		return Step{}, false
	}
	s := Step{Name: name, Queue: int(cmd.QID), Tag: int(cmd.Tag), Proc: r.proc}
	d := r.char.dev
	if s.Queue < len(d.queues) && s.Tag < len(d.queues[s.Queue].tags) {
		s.Req = d.queues[s.Queue].tags[s.Tag].req
	}
	return s, true
}

func (r *IORing) issue(sqe *uring.SQE) {
	switch sqe.Opcode {
	case uring.IORING_OP_READ:
		r.wakeFd, r.wakeUD, r.armed = int(sqe.Fd), sqe.UserData, true
	case uring.IORING_OP_NOP:
		r.post(sqe.UserData, 0)
	case uring.IORING_OP_URING_CMD:
		cmd := *(*uapi.UblksrvIOCmd)(unsafe.Pointer(sqe.Cmd()))
		if res, queued := r.proc.k.ioCommand(r, sqe.CmdOp(), cmd, sqe.UserData); !queued {
			if res < 0 && res != uapi.UBLK_IO_RES_ABORT {
				r.proc.k.refused++
			}
			r.post(sqe.UserData, res)
		}
	default:
		r.proc.k.violate("%v: opcode %d", errNotModelled, sqe.Opcode)
		r.post(sqe.UserData, neg(syscall.EINVAL))
	}
}

// SubmitAndWait submits and waits for completions.
func (r *IORing) SubmitAndWait(minComplete uint32, timeout time.Duration) (int, error) {
	k := r.proc.k
	k.mu.Lock()
	n, err := r.submit()
	k.mu.Unlock()
	deadline := time.Now().Add(timeout)
	for err == nil {
		k.mu.Lock()
		if r.proc.dead {
			err = ErrKilled
		}
		r.pollWake()
		ready := len(r.cq)
		k.mu.Unlock()
		if err != nil || uint32(ready) >= minComplete {
			break
		}
		left := time.Until(deadline)
		if left <= 0 {
			return n, unix.ETIME
		}
		select {
		case <-r.kick:
		case <-time.After(min(left, 200*time.Microsecond)):
		}
	}
	return n, err
}

// pollWake completes the armed eventfd read once it is readable.
func (r *IORing) pollWake() {
	fds := []unix.PollFd{{Fd: int32(r.wakeFd), Events: unix.POLLIN}}
	if !r.armed {
		return
	}
	if n, _ := unix.Poll(fds, 0); n == 1 {
		var b [8]byte
		_, _ = unix.Read(r.wakeFd, b[:])
		r.armed = false
		r.post(r.wakeUD, 8)
	}
}

// PeekCQE returns the oldest completion, or nil.
func (r *IORing) PeekCQE() *uring.CQE {
	r.proc.k.mu.Lock()
	defer r.proc.k.mu.Unlock()
	if len(r.cq) == 0 || r.proc.dead {
		return nil
	}
	if !r.reaped {
		r.reaped = true
		s := r.cqStep[0]
		s.Name, s.Proc = "reap", r.proc
		if r.proc.k.at(s) {
			return nil
		}
	}
	c := r.cq[0]
	return &c
}

// CQReady returns the number of completions waiting.
func (r *IORing) CQReady() uint32 {
	r.proc.k.mu.Lock()
	defer r.proc.k.mu.Unlock()
	return uint32(len(r.cq))
}

// CQAdvance consumes n completions.
func (r *IORing) CQAdvance(n uint32) {
	r.proc.k.mu.Lock()
	defer r.proc.k.mu.Unlock()
	r.cq = r.cq[n:]
	r.cqStep = r.cqStep[n:]
	r.reaped = false
}

// Close tears the ring down: io_uring cancels the commands it still holds. A
// killed process's ring is torn down by its exit instead.
func (r *IORing) Close() error {
	k := r.proc.k
	k.mu.Lock()
	defer k.mu.Unlock()
	s := Step{Name: "ring-close:before", Queue: -1, Tag: -1, Proc: r.proc}
	if !r.closed && !k.at(s) {
		r.cancelAll()
		s.Name = "ring-close:after"
		k.at(s)
	}
	r.closed = true
	return nil
}

// cancelAll is io_uring_cancel_generic for this ring's ublk commands.
func (r *IORing) cancelAll() {
	d := r.char.dev
	for _, q := range d.queues {
		for i := range q.tags {
			if cmd := q.tags[i].cmd; cmd != nil && cmd.ring == r {
				d.k.cancelFn(d, q, i)
			}
		}
	}
}
