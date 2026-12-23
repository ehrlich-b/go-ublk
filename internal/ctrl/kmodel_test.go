package ctrl

import (
	"syscall"
	"testing"
	"time"

	"ublk.ehrlich.dev/go-ublk/internal/kmodel"
	"ublk.ehrlich.dev/go-ublk/internal/uapi"
)

// modelBackend answers a fakeKernel's commands from the kernel model instead
// of the fake's own dispatch, when GOUBLK_KMODEL=1. The control-plane tests
// issue START_DEV and END_USER_RECOVERY with no server behind them, which the
// driver would wait on for ever, so it brings one up under the pid they name.
type modelBackend struct {
	kernel *kmodel.Kernel
	caller *kmodel.Process
	server map[uint32]*kmodel.Server
}

func newModelBackend(k *fakeKernel) *modelBackend {
	kernel := kmodel.New(kmodel.Config{Version: kmodel.V7_4, Features: k.features, NrCPUs: k.nrCPUs,
		ParamsSize: k.paramsSize, ParamTypes: k.paramTypesAll, UnknownErrno: k.unknownOpErrno,
		NoGetFeatures: k.noGetFeatures, Unprivileged: k.callerUnpriv})
	return &modelBackend{kernel: kernel, caller: kernel.Spawn(), server: map[uint32]*kmodel.Server{}}
}

func (m *modelBackend) dispatch(op uint32, h *uapi.UblksrvCtrlCmd) int32 {
	nr := op & 0xff
	if (nr == uapi.UBLK_CMD_START_DEV || nr == uapi.UBLK_CMD_END_USER_RECOVERY) && int32(h.Data) > 0 {
		if dev, ok := m.kernel.Device(h.DevID); ok && !dev.Open {
			if s, err := m.kernel.SpawnPID(int32(h.Data)).Serve(h.DevID, false); err == nil {
				m.server[h.DevID] = s
			}
		}
	}
	ring, err := m.caller.ControlRing()
	if err != nil {
		return neg(syscall.EIO)
	}
	res, err := ring.SubmitCtrlCmd(op, h, 0)
	if err != nil {
		return neg(syscall.EIO)
	}
	switch nr {
	case uapi.UBLK_CMD_QUIESCE_DEV, uapi.UBLK_CMD_STOP_DEV, uapi.UBLK_CMD_TRY_STOP_DEV:
		if s := m.server[h.DevID]; s != nil && res.Value() == 0 {
			<-s.Done() // its commands came back with ABORT, so it leaves
			delete(m.server, h.DevID)
		}
	}
	m.kernel.Settle(5 * time.Second)
	return res.Value()
}

// sync mirrors the model's devices into the fake's table, which tests read.
func (m *modelBackend) sync(devs map[uint32]*fakeDev) {
	live := map[uint32]bool{}
	for _, id := range m.kernel.DeviceIDs() {
		live[id] = true
		if devs[id] == nil {
			devs[id] = &fakeDev{}
		}
	}
	for id := range devs {
		if !live[id] {
			delete(devs, id)
		}
	}
}

func TestFakeKernelUsesTheModelWhenAsked(t *testing.T) {
	t.Setenv(kmodel.EnvEnable, "1")
	t.Setenv(kmodel.EnvDrop, "")
	k := newFakeKernel()
	c := newTestController(k.ring())
	id := addTestDev(t, c, 0).DevID
	if k.model == nil || !k.model.kernel.Took("add") || len(k.devs) != 1 || k.devs[id] == nil {
		t.Fatal("ADD_DEV did not reach the model")
	}
}
