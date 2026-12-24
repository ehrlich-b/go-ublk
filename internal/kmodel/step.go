package kmodel

import (
	"fmt"

	"ublk.ehrlich.dev/go-ublk/internal/uapi"
)

// Step is one contact a server process has with the world outside it: a
// control command, an open or close, a ring submission, a completion it reaps,
// or a backend call. A process affects the disk and the kernel only through
// these, so killing it at each of them covers a kill at any moment. Steps are
// not driver transitions.
//
// Names are "ctl:<COMMAND>:before|after", "open:before|after",
// "fetch:before|after", "commit:before|after", "get-data:before|after",
// "reap", "ring-setup:before", "ring-close:before|after", "char-close:before", "arrive" (a request
// reaches the disk), "deliver" (the driver hands it to the server), and
// whatever a test passes to Process.Step.
type Step struct {
	Name  string
	Req   *Request // nil: the step concerns no block request
	Queue int      // -1: the step concerns no queue
	Tag   int      // -1: the step concerns no tag
	Proc  *Process // nil at "arrive" with no server
}

// OnStep calls f at every step from now on; true kills the step's process
// there. f runs with the kernel locked: it must not call the kernel.
func (k *Kernel) OnStep(f func(Step) bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.hook = f
}

// at takes a step and reports that its process is dead. Caller holds k.mu.
func (k *Kernel) at(s Step) (dead bool) {
	if s.Proc != nil && s.Proc.dead {
		return true
	}
	if k.hook != nil && k.hook(s) && s.Proc != nil {
		s.Proc.killLocked()
		return true
	}
	return false
}

// Step takes a step the model cannot see, such as a backend's system call.
// true means the process is dead, before or because of this step, and must not
// go on to affect anything.
func (p *Process) Step(name string, req *Request) (dead bool) {
	p.k.mu.Lock()
	defer p.k.mu.Unlock()
	s := Step{Name: name, Req: req, Queue: -1, Tag: -1, Proc: p}
	if req != nil {
		s.Queue = req.queue
	}
	return p.k.at(s)
}

// Dead reports whether the process has been killed.
func (p *Process) Dead() bool {
	p.k.mu.Lock()
	defer p.k.mu.Unlock()
	return p.dead
}

// RequestAt returns the request the driver has on a tag, or nil.
func (k *Kernel) RequestAt(id uint32, q, tag int) *Request {
	k.mu.Lock()
	defer k.mu.Unlock()
	d := k.devs[id]
	if d == nil || q >= len(d.queues) || tag >= len(d.queues[q].tags) {
		return nil
	}
	return d.queues[q].tags[tag].req
}

// Count is how often the driver has taken a transition.
func (k *Kernel) Count(transition string) int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.taken[transition]
}

// Refused counts the io commands the driver refused with an error, and
// Doubled the block requests something tried to end a second time.
func (k *Kernel) Refused() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.refused
}

// Doubled counts second completions of block requests.
func (k *Kernel) Doubled() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.doubled
}

func ctlName(op uint32) string {
	name, ok := map[uint32]string{
		uapi.UBLK_CMD_GET_QUEUE_AFFINITY: "GET_QUEUE_AFFINITY", uapi.UBLK_CMD_GET_DEV_INFO: "GET_DEV_INFO",
		uapi.UBLK_CMD_ADD_DEV: "ADD_DEV", uapi.UBLK_CMD_DEL_DEV: "DEL_DEV", uapi.UBLK_CMD_START_DEV: "START_DEV",
		uapi.UBLK_CMD_STOP_DEV: "STOP_DEV", uapi.UBLK_CMD_SET_PARAMS: "SET_PARAMS",
		uapi.UBLK_CMD_GET_PARAMS: "GET_PARAMS", uapi.UBLK_CMD_START_USER_RECOVERY: "START_USER_RECOVERY",
		uapi.UBLK_CMD_END_USER_RECOVERY: "END_USER_RECOVERY", uapi.UBLK_CMD_GET_DEV_INFO2: "GET_DEV_INFO2",
		uapi.UBLK_CMD_GET_FEATURES: "GET_FEATURES", uapi.UBLK_CMD_DEL_DEV_ASYNC: "DEL_DEV_ASYNC",
		uapi.UBLK_CMD_UPDATE_SIZE: "UPDATE_SIZE", uapi.UBLK_CMD_QUIESCE_DEV: "QUIESCE_DEV",
		uapi.UBLK_CMD_TRY_STOP_DEV: "TRY_STOP_DEV", uapi.UBLK_CMD_REG_BUF: "REG_BUF",
		uapi.UBLK_CMD_UNREG_BUF: "UNREG_BUF",
	}[op&0xff]
	if !ok {
		return fmt.Sprintf("%#x", op&0xff)
	}
	return name
}
