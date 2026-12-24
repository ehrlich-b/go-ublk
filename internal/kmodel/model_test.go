package kmodel

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"ublk.ehrlich.dev/go-ublk/internal/uapi"
	"ublk.ehrlich.dev/go-ublk/internal/uring"
)

const (
	still   = 50 * time.Millisecond // how long a request that must stay pending is watched
	requeue = uapi.UBLK_F_USER_RECOVERY
	reissue = requeue | uapi.UBLK_F_USER_RECOVERY_REISSUE
	failIO  = requeue | uapi.UBLK_F_USER_RECOVERY_FAIL_IO
)

// rig drives one kernel in a scenario; the first failure sticks.
type rig struct {
	k     *Kernel
	ctl   Ctrl
	err   error
	stuck time.Duration // a command that has not returned by then never will
}

func newRig(v Version, drop string, hold bool) *rig {
	k := New(Config{Version: v, Drop: drop, Hold: hold})
	stuck := 10 * time.Second
	if drop != "" { // something is expected to hang
		stuck = time.Second
	}
	return &rig{k: k, ctl: Ctrl{Proc: k.Spawn()}, stuck: stuck}
}

func (r *rig) failf(format string, args ...any) {
	if r.err == nil {
		r.err = fmt.Errorf(format, args...)
	}
}

func (r *rig) do(what string, op uint32, data uint64, buf []byte, want int32) {
	if r.err != nil {
		return
	}
	res, err := r.ctl.Do(op, 0, data, buf, r.stuck)
	if err != nil {
		r.failf("%s: %v", what, err)
	} else if res != want {
		r.failf("%s = %d, want %d", what, res, want)
	}
}

// add creates device 0 with 2 queues of depth 2 and 64 KiB I/O.
func (r *rig) add(flags uint64) {
	info := uapi.UblksrvCtrlDevInfo{NrHwQueues: 2, QueueDepth: 2, MaxIOBufBytes: 65536, Flags: flags}
	r.do("ADD_DEV", uapi.UBLK_U_CMD_ADD_DEV, 0, uapi.Marshal(&info), 0)
	p := uapi.UblkParams{Basic: uapi.UblkParamBasic{LogicalBSShift: 9, PhysicalBSShift: 12, MaxSectors: 128, DevSectors: 2048}}
	p.SetBasic()
	r.do("SET_PARAMS", uapi.UBLK_U_CMD_SET_PARAMS, 0, uapi.Marshal(&p), 0)
}

func (r *rig) serve(keep bool) *Process {
	p := r.k.Spawn()
	if r.err == nil {
		if _, err := p.Serve(0, keep); err != nil {
			r.failf("serve: %v", err)
		}
	}
	return p
}

func (r *rig) start(keep bool) *Process {
	p := r.serve(keep)
	r.do("START_DEV", uapi.UBLK_U_CMD_START_DEV, uint64(p.PID), nil, 0)
	r.state("after START_DEV", uapi.UBLK_S_DEV_LIVE)
	return p
}

func (r *rig) info() uapi.UblksrvCtrlDevInfo {
	buf := make([]byte, 64)
	r.do("GET_DEV_INFO", uapi.UBLK_U_CMD_GET_DEV_INFO, 0, buf, 0)
	var info uapi.UblksrvCtrlDevInfo
	_ = uapi.Unmarshal(buf, &info)
	return info
}

func (r *rig) state(when string, want uint16) {
	if got := r.info().State; r.err == nil && got != want {
		r.failf("%s: state %s, want %s", when, StateName(got), StateName(want))
	}
}

func (r *rig) settle() {
	if r.err == nil && !r.k.Settle(r.stuck) {
		r.failf("deferred work still pending: %v", r.k.Pending())
	}
}

func (r *rig) io(what string, req *Request, want error) {
	timeout := r.stuck
	if want == ErrRequestPending {
		timeout = still
	}
	if r.err == nil {
		if err := req.Wait(timeout); !errors.Is(err, want) || (want == nil && err != nil) {
			r.failf("%s: %v, want %v", what, err, want)
		}
	}
}

func (r *rig) roundTrip() {
	if r.err != nil {
		return
	}
	data := bytes.Repeat([]byte{0xa5, 3}, 2048)
	r.io("write", r.k.Submit(0, 0, uapi.UBLK_IO_OP_WRITE, 8, data), nil)
	got := make([]byte, len(data))
	r.io("read", r.k.Submit(0, 0, uapi.UBLK_IO_OP_READ, 8, got), nil)
	if r.err == nil && !bytes.Equal(got, data) {
		r.failf("read back different data")
	}
}

func (r *rig) del() {
	r.do("DEL_DEV", uapi.UBLK_U_CMD_DEL_DEV, 0, nil, 0)
	if r.err == nil && len(r.k.DeviceIDs()) != 0 {
		r.failf("devices left after DEL_DEV: %v", r.k.DeviceIDs())
	}
	if r.err == nil && len(r.k.Violations()) > 0 {
		r.failf("violations: %v", r.k.Violations())
	}
}

func scenarioLifecycle(v Version, drop string) error {
	r := newRig(v, drop, false)
	flags := uint64(uapi.UBLK_F_NEED_GET_DATA)
	r.add(flags)
	r.do("START_DEV by no process", uapi.UBLK_U_CMD_START_DEV, 0, nil, neg(syscall.EINVAL))
	p := r.start(false)
	r.do("second START_DEV", uapi.UBLK_U_CMD_START_DEV, uint64(p.PID), nil, neg(syscall.EEXIST))
	r.do("SET_PARAMS while live", uapi.UBLK_U_CMD_SET_PARAMS, 0, uapi.Marshal(&uapi.UblkParams{Types: 1}), neg(syscall.EACCES))
	if _, err := r.k.Spawn().OpenChar("/dev/ublkc0"); r.err == nil && err != syscall.EBUSY {
		r.failf("second open: %v, want EBUSY", err)
	}
	r.roundTrip()
	if v >= V6_19 {
		r.do("UPDATE_SIZE", uapi.UBLK_U_CMD_UPDATE_SIZE, 4096, nil, 0)
		buf := make([]byte, 152)
		buf[0] = 152
		r.do("GET_PARAMS", uapi.UBLK_U_CMD_GET_PARAMS, 0, buf, 0)
		if r.err == nil && buf[25] != 4096>>8 {
			r.failf("capacity not updated")
		}
	}
	r.do("STOP_DEV", uapi.UBLK_U_CMD_STOP_DEV, 0, nil, 0)
	r.state("after STOP_DEV", uapi.UBLK_S_DEV_DEAD)
	r.del()
	return r.err
}

// scenarioCrash kills a server holding a request, looks at the device in the
// window before the exit work, and deletes it at the end.
func scenarioCrash(v Version, drop string, flags uint64, final uint16) error {
	r := newRig(v, drop, true)
	r.add(flags)
	p := r.start(true)
	if r.err != nil {
		return r.err
	}
	held := r.k.Submit(0, 0, uapi.UBLK_IO_OP_WRITE, 0, make([]byte, 4096))
	p.Kill()
	info := r.info()
	if info.State != uapi.UBLK_S_DEV_LIVE {
		r.failf("state %s right after the kill, want LIVE", StateName(info.State))
	}
	if gone := info.UblksrvPID == -1; r.err == nil && gone != (v != V6_12) {
		r.failf("GET_DEV_INFO pid %d right after the kill", info.UblksrvPID)
	}
	if final != uapi.UBLK_S_DEV_DEAD {
		r.do("early START_USER_RECOVERY", uapi.UBLK_U_CMD_START_USER_RECOVERY, 0, nil, neg(syscall.EBUSY))
	}
	r.k.Resume()
	r.settle()
	r.state("after the exit", final)
	if flags == reissue {
		r.io("held request", held, ErrRequestPending)
	} else {
		r.io("held request", held, syscall.EIO)
	}
	r.del()
	return r.err
}

// scenarioRecover hands the device to a second server.
func scenarioRecover(v Version, drop string, flags uint64) error {
	r := newRig(v, drop, false)
	r.add(flags)
	p := r.start(false)
	r.roundTrip()
	p.Kill()
	r.settle()
	if r.err != nil {
		return r.err
	}
	late := r.k.Submit(0, 1, uapi.UBLK_IO_OP_WRITE, 0, make([]byte, 4096))
	if flags == failIO {
		r.io("request without a server", late, syscall.EIO)
	} else {
		r.io("request without a server", late, ErrRequestPending)
	}
	r.do("START_USER_RECOVERY", uapi.UBLK_U_CMD_START_USER_RECOVERY, 0, nil, 0)
	if res, err := r.ctl.Do(uapi.UBLK_U_CMD_END_USER_RECOVERY, 0, 1, nil, 20*time.Millisecond); r.err == nil && err == nil && v != V7_4 {
		r.failf("END_USER_RECOVERY = %d before the new server fetched", res)
	}
	q := r.serve(false)
	r.do("END_USER_RECOVERY", uapi.UBLK_U_CMD_END_USER_RECOVERY, uint64(q.PID), nil, 0)
	r.state("after END_USER_RECOVERY", uapi.UBLK_S_DEV_LIVE)
	if flags != failIO {
		r.io("queued request", late, nil)
	}
	r.roundTrip()
	r.del()
	return r.err
}

// scenarioAllInFlight kills a server that holds every tag.
func scenarioAllInFlight(v Version, drop string) error {
	r := newRig(v, drop, false)
	r.add(reissue)
	p := r.start(true)
	if r.err != nil {
		return r.err
	}
	for q := range 2 {
		for range 2 {
			r.k.Submit(0, q, uapi.UBLK_IO_OP_WRITE, 0, make([]byte, 4096))
		}
	}
	p.Kill()
	r.settle()
	r.state("after the exit", uapi.UBLK_S_DEV_QUIESCED)
	r.del()
	return r.err
}

// scenarioDeleteEarly kills a server that never started its device.
func scenarioDeleteEarly(v Version, drop string) error {
	r := newRig(v, drop, false)
	r.add(requeue)
	p := r.serve(false)
	p.Kill()
	r.settle()
	r.state("after the exit", uapi.UBLK_S_DEV_DEAD)
	r.do("START_USER_RECOVERY on a DEAD device", uapi.UBLK_U_CMD_START_USER_RECOVERY, 0, nil, neg(syscall.EBUSY))
	r.del()
	return r.err
}

// scenarioWindowIO sends a request after io_uring took the dead server's
// commands back and before the file is released.
func scenarioWindowIO(v Version, drop string) error {
	r := newRig(v, drop, true)
	r.add(requeue)
	p := r.start(false)
	if r.err != nil {
		return r.err
	}
	p.Kill()
	r.k.Step()
	req := r.k.Submit(0, 0, uapi.UBLK_IO_OP_WRITE, 0, make([]byte, 4096))
	r.io("request in the window", req, ErrRequestPending)
	r.k.Resume()
	r.settle()
	r.state("after the exit", uapi.UBLK_S_DEV_QUIESCED)
	r.del()
	return r.err
}

func scenarioQuiesce(v Version, drop string) error {
	if v == V6_12 {
		return nil
	}
	r := newRig(v, drop, false)
	r.add(requeue | uapi.UBLK_F_QUIESCE)
	r.start(false)
	r.do("QUIESCE_DEV", uapi.UBLK_U_CMD_QUIESCE_DEV, 100, nil, 0)
	if r.err == nil && !r.k.Settle(r.stuck) {
		r.failf("the server did not leave")
	}
	for end := time.Now().Add(r.stuck); r.err == nil && r.info().State == uapi.UBLK_S_DEV_LIVE && time.Now().Before(end); {
		time.Sleep(time.Millisecond)
	}
	r.state("after QUIESCE_DEV", uapi.UBLK_S_DEV_QUIESCED)
	if !r.k.Took("quiesce") {
		r.failf("QUIESCE_DEV did not mark the device canceling")
	}
	r.del()
	return r.err
}

func scenarioV74(v Version, drop string) error {
	if v != V7_4 {
		return nil
	}
	r := newRig(v, drop, false)
	r.add(uapi.UBLK_F_SHMEM_ZC)
	reg := uapi.UblkShmemBufReg{Addr: 4096, Len: 4096}
	r.do("REG_BUF", uapi.UBLK_U_CMD_REG_BUF, 0, uapi.Marshal(&reg), 0)
	r.do("REG_BUF", uapi.UBLK_U_CMD_REG_BUF, 0, uapi.Marshal(&reg), 1)
	r.do("UNREG_BUF", uapi.UBLK_U_CMD_UNREG_BUF, 0, nil, 0)
	r.do("UNREG_BUF again", uapi.UBLK_U_CMD_UNREG_BUF, 0, nil, neg(syscall.ENOENT))
	r.do("TRY_STOP_DEV before start", uapi.UBLK_U_CMD_TRY_STOP_DEV, 0, nil, neg(syscall.ENODEV))
	r.start(false)
	if r.err != nil {
		return r.err
	}
	closeDisk, err := r.k.OpenDisk(0)
	if err != nil {
		return err
	}
	r.do("TRY_STOP_DEV while open", uapi.UBLK_U_CMD_TRY_STOP_DEV, 0, nil, neg(syscall.EBUSY))
	closeDisk()
	r.do("TRY_STOP_DEV", uapi.UBLK_U_CMD_TRY_STOP_DEV, 0, nil, 0)
	r.state("after TRY_STOP_DEV", uapi.UBLK_S_DEV_DEAD)
	r.del()
	return r.err
}

var scenarios = []struct {
	name string
	run  func(v Version, drop string) error
}{
	{"lifecycle", scenarioLifecycle},
	{"crash", func(v Version, drop string) error { return scenarioCrash(v, drop, 0, uapi.UBLK_S_DEV_DEAD) }},
	{"crash-recovery", func(v Version, drop string) error {
		return scenarioCrash(v, drop, requeue, uapi.UBLK_S_DEV_QUIESCED)
	}},
	{"crash-reissue", func(v Version, drop string) error {
		return scenarioCrash(v, drop, reissue, uapi.UBLK_S_DEV_QUIESCED)
	}},
	{"crash-fail-io", func(v Version, drop string) error {
		if v == V6_12 {
			return nil
		}
		return scenarioCrash(v, drop, failIO, uapi.UBLK_S_DEV_FAIL_IO)
	}},
	{"recover", func(v Version, drop string) error { return scenarioRecover(v, drop, requeue) }},
	{"recover-fail-io", func(v Version, drop string) error {
		if v == V6_12 {
			return nil
		}
		return scenarioRecover(v, drop, failIO)
	}},
	{"all-in-flight", scenarioAllInFlight},
	{"window-io", scenarioWindowIO},
	{"delete-early", scenarioDeleteEarly},
	{"quiesce", scenarioQuiesce},
	{"v7.4", scenarioV74},
}

func TestModelScenarios(t *testing.T) {
	t.Setenv(EnvDrop, "") // the model's own tests choose what to drop
	for _, v := range Versions {
		for _, s := range scenarios {
			t.Run(v.String()+"/"+s.name, func(t *testing.T) {
				t.Parallel()
				if err := s.run(v, ""); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

// TestModelCanFail removes each transition in turn: some scenario must notice.
func TestModelCanFail(t *testing.T) {
	t.Setenv(EnvDrop, "")
	for _, v := range Versions {
		for _, tr := range Transitions {
			if tr.Src[v].Line == 0 {
				continue
			}
			t.Run(v.String()+"/"+tr.Name, func(t *testing.T) {
				t.Parallel()
				errs := make(chan error, len(scenarios))
				for _, s := range scenarios {
					go func() {
						err := s.run(v, tr.Name)
						if err != nil {
							err = fmt.Errorf("%s: %w", s.name, err)
						}
						errs <- err
					}()
				}
				noticed := 0
				for range scenarios {
					if err := <-errs; err != nil {
						noticed++
						t.Log(err)
					}
				}
				if noticed == 0 {
					t.Fatalf("no scenario notices that %q is gone", tr.Name)
				}
			})
		}
	}
}

// TestV612LateQuiesceWork is a race in the v6.12 driver, not in go-ublk. Each
// queue whose command is cancelled schedules quiesce_work, and nothing waits
// for a second run of it before START_USER_RECOVERY. A server that closes its
// queues' rings one after the other can leave one behind, which then quiesces
// the device under its new server and cancels that server's commands.
func TestV612LateQuiesceWork(t *testing.T) {
	r := newRig(V6_12, "", true)
	r.add(reissue)
	old := r.k.Spawn()
	fd, err := old.OpenChar("/dev/ublkc0")
	if err != nil {
		t.Fatal(err)
	}
	var rings [2]*IORing
	buf := make([]byte, 4*65536)
	for q := range rings {
		if rings[q], err = old.NewIORing(fd, 4); err != nil {
			t.Fatal(err)
		}
		for tag := range 2 {
			sqe := rings[q].GetSQE()
			sqe.Opcode = uring.IORING_OP_URING_CMD
			sqe.SetCmdOp(uapi.UblkIOCmd(uapi.UBLK_IO_FETCH_REQ))
			*(*uapi.UblksrvIOCmd)(unsafe.Pointer(sqe.Cmd())) = uapi.UblksrvIOCmd{
				QID: uint16(q), Tag: uint16(tag), Addr: uint64(uintptr(unsafe.Pointer(&buf[(2*q+tag)*65536]))),
			}
		}
		if _, err := rings[q].Submit(); err != nil {
			t.Fatal(err)
		}
	}
	r.do("START_DEV", uapi.UBLK_U_CMD_START_DEV, uint64(old.PID), nil, 0)
	held := r.k.Submit(0, 1, uapi.UBLK_IO_OP_WRITE, 0, make([]byte, 4096))
	_ = rings[0].Close()
	r.k.Step() // quiesce_work, which waits for the request queue 1 holds
	_ = rings[1].Close()
	_ = r.k.CloseChar(fd)
	for end := time.Now().Add(r.stuck); r.info().State != uapi.UBLK_S_DEV_QUIESCED && time.Now().Before(end); {
		time.Sleep(time.Millisecond)
	}
	if got := fmt.Sprint(r.k.Pending()); got != "[quiesce_work]" {
		t.Fatalf("pending work %s, want a second quiesce_work", got)
	}
	r.do("START_USER_RECOVERY", uapi.UBLK_U_CMD_START_USER_RECOVERY, 0, nil, 0)
	next := r.serve(false)
	r.do("END_USER_RECOVERY", uapi.UBLK_U_CMD_END_USER_RECOVERY, uint64(next.PID), nil, 0)
	r.io("request the old server held", held, nil)
	r.state("after recovery", uapi.UBLK_S_DEV_LIVE)
	r.k.Resume()
	r.settle()
	r.state("after the late quiesce_work", uapi.UBLK_S_DEV_QUIESCED)
	r.del()
	if r.err != nil {
		t.Fatal(r.err)
	}
}

func TestDropUnknownTransitionPanics(t *testing.T) {
	var got any
	func() {
		defer func() { got = recover() }()
		New(Config{Drop: "no-such-step"})
	}()
	if !strings.Contains(fmt.Sprint(got), "no transition named") {
		t.Fatalf("panic %v", got)
	}
}
