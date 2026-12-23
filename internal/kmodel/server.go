package kmodel

import (
	"fmt"
	"slices"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"ublk.ehrlich.dev/go-ublk/internal/uapi"
	"ublk.ehrlich.dev/go-ublk/internal/uring"
)

// Server is a minimal correct ublk server, for tests of code that is not the
// data plane: it fetches every tag, serves reads and writes from memory, and
// lets go of the device when the driver aborts its commands.
type Server struct {
	mu    sync.Mutex
	disk  map[uint64]byte
	keep  bool
	ring  *IORing
	fd    int
	proc  *Process
	bufs  [][]byte
	depth int
	info  uapi.UblksrvCtrlDevInfo
	done  chan struct{}
}

// Serve starts a server for device id in process p. keep makes it hold every
// request it is given instead of completing it.
func (p *Process) Serve(id uint32, keep bool) (*Server, error) {
	fd, err := p.OpenChar(uapi.UblkDevicePath(id))
	if err != nil {
		return nil, err
	}
	p.k.mu.Lock()
	info := p.k.chars[fd].dev.info
	p.k.mu.Unlock()
	s := &Server{disk: map[uint64]byte{}, keep: keep, fd: fd, proc: p, depth: int(info.QueueDepth), info: info,
		done: make(chan struct{})}
	n := s.depth * int(info.NrHwQueues)
	if s.ring, err = p.NewIORing(fd, uint32(2*n)); err != nil {
		return nil, err
	}
	for i := range n {
		s.bufs = append(s.bufs, make([]byte, info.MaxIOBufBytes))
		s.command(uapi.UBLK_IO_FETCH_REQ, i, 0)
	}
	if _, err := s.ring.Submit(); err != nil {
		return nil, err
	}
	go s.loop(n)
	return s, nil
}

// Done is closed when the server has let go of the device.
func (s *Server) Done() <-chan struct{} { return s.done }

func (s *Server) command(nr uint32, i int, result int32) {
	sqe := s.ring.GetSQE()
	sqe.Opcode = uring.IORING_OP_URING_CMD
	sqe.UserData = uint64(i)
	sqe.SetCmdOp(uapi.UblkIOCmd(nr))
	cmd := (*uapi.UblksrvIOCmd)(unsafe.Pointer(sqe.Cmd()))
	*cmd = uapi.UblksrvIOCmd{QID: uint16(i / s.depth), Tag: uint16(i % s.depth), Result: result}
	rules := TagRules{Version: s.proc.k.cfg.Version, Flags: s.info.Flags}
	if rules.needMapIO() {
		cmd.Addr = uint64(uintptr(unsafe.Pointer(&s.bufs[i][0])))
	}
}

func (s *Server) loop(active int) {
	defer close(s.done)
	for active > 0 {
		if _, err := s.ring.SubmitAndWait(1, time.Second); err != nil && err != syscall.ETIME {
			break
		}
		for c := s.ring.PeekCQE(); c != nil; c = s.ring.PeekCQE() {
			s.ring.CQAdvance(1)
			i := int(c.UserData)
			switch {
			case c.Res == uapi.UBLK_IO_RES_NEED_GET_DATA:
				s.command(uapi.UBLK_IO_NEED_GET_DATA, i, 0)
			case c.Res < 0:
				active--
			case !s.keep:
				s.command(uapi.UBLK_IO_COMMIT_AND_FETCH_REQ, i, s.handle(i))
			}
		}
	}
	_ = s.ring.Close()
	_ = s.proc.k.CloseChar(s.fd)
}

// handle serves one request from memory and returns its result.
func (s *Server) handle(i int) int32 {
	k := s.proc.k
	k.mu.Lock()
	defer k.mu.Unlock()
	d := s.ring.char.dev
	if d.queues[i/s.depth].tags[i%s.depth].req == nil {
		return 0
	}
	stride := 24
	if d.has(uapi.UBLK_F_IO_DESC_SIZE) {
		stride = int(d.info.IODescSize)
	}
	iod := *(*uapi.UblksrvIODesc)(unsafe.Pointer(&d.queues[i/s.depth].desc[i%s.depth*stride]))
	n := int(iod.NrSectors) * uapi.SectorSize
	s.mu.Lock()
	defer s.mu.Unlock()
	for j := range n {
		at := iod.StartSector*uapi.SectorSize + uint64(j)
		switch iod.GetOp() {
		case uapi.UBLK_IO_OP_READ:
			s.bufs[i][j] = s.disk[at]
		case uapi.UBLK_IO_OP_WRITE:
			s.disk[at] = s.bufs[i][j]
		}
	}
	return int32(n)
}

// Ctrl is the control-plane shorthand tests of the model itself use.
type Ctrl struct {
	Proc *Process
}

// Do runs one control command with an optional buffer and returns its result,
// or an error if it is still running after timeout.
func (c Ctrl) Do(op uint32, id uint32, data uint64, buf []byte, timeout time.Duration) (int32, error) {
	h := uapi.UblksrvCtrlCmd{DevID: id, QueueID: 0xffff, Data: data, Len: uint16(len(buf))}
	k, cl := c.Proc.k, &call{proc: c.Proc}
	done := make(chan int32, 1)
	staged := slices.Clone(buf) // a command that outlives the wait keeps writing here
	go func() {
		k.mu.Lock()
		res := k.control(cl, op, h, staged)
		k.mu.Unlock()
		done <- res
	}()
	select {
	case res := <-done:
		copy(buf, staged)
		return res, nil
	case <-time.After(timeout):
		k.mu.Lock()
		cl.interrupted = true // give up as a user would, with a signal
		k.cond.Broadcast()
		k.mu.Unlock()
		select {
		case <-done:
		case <-time.After(cancelGrace):
		}
		return 0, fmt.Errorf("control command %#x on device %d still running after %v", op, id, timeout)
	}
}
