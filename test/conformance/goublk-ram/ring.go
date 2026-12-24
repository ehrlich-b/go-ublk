//go:build conformance

package main

/*
#include <stdint.h>
int32_t goublk_desc_map(uint16_t id, uint64_t *offset, uint64_t *length);
int32_t goublk_queue_open(uint16_t id, void **out);
int32_t goublk_queue_fd(void *q);
int32_t goublk_queue_submit(void *q, uint32_t op, const void *cmd);
int32_t goublk_queue_next(void *q, void *desc, uint16_t *tag, int32_t *result);
void goublk_queue_close(void *q);
*/
import "C"

import (
	"fmt"
	"os"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"ublk.ehrlich.dev/go-ublk/internal/queue"
	"ublk.ehrlich.dev/go-ublk/internal/uapi"
	"ublk.ehrlich.dev/go-ublk/internal/uring"
)

// ioRing is one queue's io_uring as the engine sees it: per-tag commands go to
// the fake's queue, and the engine's eventfd read is completed from here.
type ioRing struct {
	q      unsafe.Pointer
	fd     int // readable when the fake has something for us
	desc   []byte
	ud     []uint64 // user data of each tag's outstanding command
	sq     []uring.SQE
	n      int
	cq     []uring.CQE
	wakeFd int
	wakeUD uint64
	armed  bool
}

func newIORing(cfg queue.QueueConfig, entries uint32) (*ioRing, error) {
	fake.Lock()
	defer fake.Unlock()
	id := C.uint16_t(cfg.QueueID)
	var off, n C.uint64_t
	if rc := C.goublk_desc_map(id, &off, &n); rc != 0 {
		return nil, syscall.Errno(-rc)
	}
	desc, err := unix.Mmap(cfg.CharFd, int64(off), int(n), unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	if err != nil {
		return nil, err
	}
	r := &ioRing{desc: desc, ud: make([]uint64, cfg.Depth), sq: make([]uring.SQE, entries)}
	if rc := C.goublk_queue_open(id, &r.q); rc != 0 {
		_ = unix.Munmap(desc)
		return nil, syscall.Errno(-rc)
	}
	r.fd = int(C.goublk_queue_fd(r.q))
	return r, nil
}

func (r *ioRing) GetSQE() *uring.SQE {
	if r.n == len(r.sq) {
		return nil
	}
	r.n++
	r.sq[r.n-1] = uring.SQE{}
	return &r.sq[r.n-1]
}

func (r *ioRing) Submit() (int, error) {
	n := r.n
	r.n = 0
	for i := range r.sq[:n] {
		sqe := &r.sq[i]
		switch sqe.Opcode {
		case uring.IORING_OP_READ:
			r.wakeFd, r.wakeUD, r.armed = int(sqe.Fd), sqe.UserData, true
		case uring.IORING_OP_URING_CMD:
			r.command(sqe)
		default:
			return 0, fmt.Errorf("unexpected io_uring opcode %d", sqe.Opcode)
		}
	}
	return n, r.poll()
}

// command hands one FETCH or COMMIT_AND_FETCH to the fake, whole.
func (r *ioRing) command(sqe *uring.SQE) {
	if trace {
		fmt.Fprintf(os.Stderr, "IO %#x % x\n", sqe.CmdOp(), sqe.Cmd()[:8])
	}
	if tag := (*uapi.UblksrvIOCmd)(unsafe.Pointer(sqe.Cmd())).Tag; int(tag) < len(r.ud) {
		r.ud[tag] = sqe.UserData
	}
	if rc := C.goublk_queue_submit(r.q, C.uint32_t(sqe.CmdOp()), unsafe.Pointer(sqe.Cmd())); rc != 0 {
		r.cq = append(r.cq, uring.CQE{UserData: sqe.UserData, Res: int32(rc)})
	}
}

// poll collects whatever has completed without blocking.
func (r *ioRing) poll() error {
	if r.armed {
		fds := []unix.PollFd{{Fd: int32(r.wakeFd), Events: unix.POLLIN}}
		if n, _ := unix.Poll(fds, 0); n == 1 {
			var b [8]byte
			_, _ = unix.Read(r.wakeFd, b[:])
			r.armed = false
			r.cq = append(r.cq, uring.CQE{UserData: r.wakeUD, Res: 8})
		}
	}
	for {
		var tag C.uint16_t
		var res C.int32_t
		switch rc := C.goublk_queue_next(r.q, unsafe.Pointer(&r.desc[0]), &tag, &res); {
		case rc == 0:
			return nil
		case rc < 0:
			return syscall.Errno(-rc)
		}
		r.cq = append(r.cq, uring.CQE{UserData: r.ud[tag], Res: int32(res)})
	}
}

func (r *ioRing) SubmitAndWait(minComplete uint32, timeout time.Duration) (int, error) {
	n, err := r.Submit()
	deadline := time.Now().Add(timeout)
	for err == nil && uint32(len(r.cq)) < minComplete {
		left := time.Until(deadline)
		if left <= 0 {
			return n, unix.ETIME
		}
		fds := []unix.PollFd{{Fd: int32(r.fd), Events: unix.POLLIN}}
		if r.armed {
			fds = append(fds, unix.PollFd{Fd: int32(r.wakeFd), Events: unix.POLLIN})
		}
		_, _ = unix.Poll(fds, int(left.Milliseconds())+1)
		err = r.poll()
	}
	return n, err
}

func (r *ioRing) PeekCQE() *uring.CQE {
	if len(r.cq) == 0 {
		return nil
	}
	return &r.cq[0]
}

func (r *ioRing) CQReady() uint32 { return uint32(len(r.cq)) }

func (r *ioRing) CQAdvance(n uint32) { r.cq = r.cq[n:] }

func (r *ioRing) Close() error {
	fake.Lock()
	defer fake.Unlock()
	C.goublk_queue_close(r.q)
	return unix.Munmap(r.desc)
}
