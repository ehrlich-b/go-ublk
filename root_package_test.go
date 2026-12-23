package ublk

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
	"testing"
	"unsafe"

	"ublk.ehrlich.dev/go-ublk/internal/ctrl"
	"ublk.ehrlich.dev/go-ublk/internal/kmodel"
	"ublk.ehrlich.dev/go-ublk/internal/uapi"
	"ublk.ehrlich.dev/go-ublk/internal/uring"
)

// rootFakeRing answers control commands without opening /dev/ublk-control.
// Tests provide the command handler; anything the handler does not recognize
// succeeds with result 0.
type rootFakeRing struct {
	uring.Ring
	t      testing.TB // set: scripted errors must be ones the driver can return
	handle func(op uint32, cmd *uapi.UblksrvCtrlCmd) (int32, error)
}

func (r *rootFakeRing) Close() error { return nil }

func (r *rootFakeRing) SubmitCtrlCmdContext(_ context.Context, op uint32, cmd *uapi.UblksrvCtrlCmd, data uint64) (uring.Result, error) {
	return r.SubmitCtrlCmd(op, cmd, data)
}

func (r *rootFakeRing) SubmitCtrlCmd(op uint32, cmd *uapi.UblksrvCtrlCmd, _ uint64) (uring.Result, error) {
	res, err := int32(0), error(nil)
	if r.handle != nil {
		res, err = r.handle(op, cmd)
	}
	if err != nil {
		return nil, err
	}
	if r.t != nil && kmodel.Enabled() && res < 0 && !kmodel.CanAnswer(op, syscall.Errno(-res)) {
		r.t.Errorf("scripted answer %v to control command %#x: no driver version returns it", syscall.Errno(-res), op)
	}
	return cleanupResult(res), nil
}

//go:nocheckptr
func rootCmdBuffer(cmd *uapi.UblksrvCtrlCmd) []byte {
	return unsafe.Slice((*byte)(*(*unsafe.Pointer)(unsafe.Pointer(&cmd.Addr))), int(cmd.Len))
}

func rootWriteDevInfo(cmd *uapi.UblksrvCtrlCmd, info uapi.UblksrvCtrlDevInfo) {
	copy(rootCmdBuffer(cmd), uapi.Marshal(&info))
}

// installRootController replaces the control factory with a fake ring and
// reports how many controllers were opened.
func installRootController(t *testing.T, handler func(op uint32, cmd *uapi.UblksrvCtrlCmd) (int32, error)) *int {
	t.Helper()
	old := createController
	opened := 0
	createController = func() (*ctrl.Controller, error) {
		opened++
		return ctrl.NewFakeController(func() (uring.Ring, error) {
			return &rootFakeRing{t: t, handle: handler}, nil
		}, nil)
	}
	t.Cleanup(func() { createController = old })
	return &opened
}

func installRootControllerError(t *testing.T, err error) *int {
	t.Helper()
	old := createController
	calls := 0
	createController = func() (*ctrl.Controller, error) {
		calls++
		return nil, err
	}
	t.Cleanup(func() { createController = old })
	return &calls
}

func TestProbe(t *testing.T) {
	t.Run("features", func(t *testing.T) {
		installRootController(t, func(op uint32, cmd *uapi.UblksrvCtrlCmd) (int32, error) {
			if op == uapi.UBLK_U_CMD_GET_FEATURES {
				binary.LittleEndian.PutUint64(rootCmdBuffer(cmd), uint64(FeatureUserCopy|FeatureZoned))
			}
			return 0, nil
		})
		got, err := Probe()
		if err != nil {
			t.Fatal(err)
		}
		if !got.Known || got.Features != FeatureUserCopy|FeatureZoned {
			t.Fatalf("Probe = %+v", got)
		}
	})
	t.Run("old kernel", func(t *testing.T) {
		installRootController(t, func(op uint32, _ *uapi.UblksrvCtrlCmd) (int32, error) {
			if op == uapi.UBLK_U_CMD_GET_FEATURES {
				return -int32(syscall.ENODEV), nil
			}
			return 0, nil
		})
		got, err := Probe()
		if err != nil {
			t.Fatal(err)
		}
		if got.Known || got.Features != Features(ctrl.BaseFeatures) {
			t.Fatalf("Probe = %+v", got)
		}
	})
	t.Run("command error", func(t *testing.T) {
		installRootController(t, func(op uint32, _ *uapi.UblksrvCtrlCmd) (int32, error) {
			if op == uapi.UBLK_U_CMD_GET_FEATURES {
				return -int32(syscall.EFAULT), nil
			}
			return 0, nil
		})
		if _, err := Probe(); !errors.Is(err, syscall.EFAULT) {
			t.Fatalf("Probe error = %v", err)
		}
	})
	t.Run("open error", func(t *testing.T) {
		sentinel := errors.New("no control plane")
		installRootControllerError(t, sentinel)
		if _, err := Probe(); !errors.Is(err, sentinel) {
			t.Fatalf("Probe error = %v", err)
		}
	})
}

func TestGetDeviceInfoAndKernelInfo(t *testing.T) {
	info := uapi.UblksrvCtrlDevInfo{
		DevID: 7, State: uapi.UBLK_S_DEV_LIVE, NrHwQueues: 2, QueueDepth: 64,
		MaxIOBufBytes: 1 << 20, Flags: uapi.UBLK_F_USER_RECOVERY, UblksrvFlags: 99,
	}
	installRootController(t, func(op uint32, cmd *uapi.UblksrvCtrlCmd) (int32, error) {
		if op != uapi.UBLK_U_CMD_GET_DEV_INFO {
			return 0, nil
		}
		if cmd.DevID == 8 {
			return -int32(syscall.ENODEV), nil
		}
		rootWriteDevInfo(cmd, info)
		return 0, nil
	})
	got, err := GetDeviceInfo(7)
	if err != nil {
		t.Fatal(err)
	}
	want := KernelDeviceInfo{
		ID: 7, State: KernelStateLive, Features: FeatureUserRecovery,
		NumQueues: 2, QueueDepth: 64, MaxIOSize: 1 << 20, Tag: 99,
	}
	if got != want {
		t.Fatalf("GetDeviceInfo = %+v, want %+v", got, want)
	}
	if _, err := GetDeviceInfo(8); !errors.Is(err, syscall.ENODEV) {
		t.Fatalf("missing device error = %v", err)
	}
	d := &Device{ID: 7}
	if got, err := d.KernelInfo(); err != nil || got != want {
		t.Fatalf("KernelInfo = %+v, %v", got, err)
	}

	sentinel := errors.New("open failed")
	installRootControllerError(t, sentinel)
	if _, err := GetDeviceInfo(7); !errors.Is(err, sentinel) {
		t.Fatalf("open error = %v", err)
	}
}

func TestListDevices(t *testing.T) {
	installSysfsReader(t, nil, syscall.ENOENT)
	t.Run("scan", func(t *testing.T) {
		live := map[uint32]bool{1: true, 3: true}
		opened := installRootController(t, func(op uint32, cmd *uapi.UblksrvCtrlCmd) (int32, error) {
			if op != uapi.UBLK_U_CMD_GET_DEV_INFO {
				return 0, nil
			}
			if !live[cmd.DevID] {
				return -int32(syscall.ENODEV), nil
			}
			rootWriteDevInfo(cmd, uapi.UblksrvCtrlDevInfo{DevID: cmd.DevID})
			return 0, nil
		})
		got, err := ListDevices()
		if err != nil {
			t.Fatal(err)
		}
		if fmt.Sprint(got) != "[1 3]" || *opened != 1 {
			t.Fatalf("ListDevices = %v after %d opens", got, *opened)
		}
	})
	t.Run("query error", func(t *testing.T) {
		installRootController(t, func(op uint32, cmd *uapi.UblksrvCtrlCmd) (int32, error) {
			if op != uapi.UBLK_U_CMD_GET_DEV_INFO {
				return 0, nil
			}
			if cmd.DevID == 2 {
				return -int32(syscall.EFAULT), nil
			}
			return -int32(syscall.ENODEV), nil
		})
		if _, err := ListDevices(); !errors.Is(err, syscall.EFAULT) {
			t.Fatalf("ListDevices error = %v", err)
		}
	})
	t.Run("open error", func(t *testing.T) {
		sentinel := errors.New("open failed")
		installRootControllerError(t, sentinel)
		if _, err := ListDevices(); !errors.Is(err, sentinel) {
			t.Fatalf("ListDevices error = %v", err)
		}
	})
}

func TestFindDevices(t *testing.T) {
	installSysfsReader(t, nil, syscall.ENOENT)
	tags := map[uint32]uint64{2: 7, 5: 9}
	var infoCalls map[uint32]int
	installRootController(t, func(op uint32, cmd *uapi.UblksrvCtrlCmd) (int32, error) {
		if op != uapi.UBLK_U_CMD_GET_DEV_INFO {
			return 0, nil
		}
		tag, ok := tags[cmd.DevID]
		if !ok {
			return -int32(syscall.ENODEV), nil
		}
		infoCalls[cmd.DevID]++
		rootWriteDevInfo(cmd, uapi.UblksrvCtrlDevInfo{DevID: cmd.DevID, UblksrvFlags: tag})
		return 0, nil
	})
	infoCalls = make(map[uint32]int)
	got, err := FindDevices(7)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(got) != "[2]" {
		t.Fatalf("FindDevices = %v", got)
	}
	if infoCalls[2] != 2 || infoCalls[5] != 2 {
		t.Fatalf("GET_DEV_INFO calls = %v", infoCalls)
	}

	// A device deleted between the scan and the query is skipped.
	infoCalls = make(map[uint32]int)
	installRootController(t, func(op uint32, cmd *uapi.UblksrvCtrlCmd) (int32, error) {
		if op != uapi.UBLK_U_CMD_GET_DEV_INFO {
			return 0, nil
		}
		tag, ok := tags[cmd.DevID]
		if !ok {
			return -int32(syscall.ENODEV), nil
		}
		if infoCalls[cmd.DevID] == 1 {
			return -int32(syscall.ENODEV), nil
		}
		infoCalls[cmd.DevID]++
		rootWriteDevInfo(cmd, uapi.UblksrvCtrlDevInfo{DevID: cmd.DevID, UblksrvFlags: tag})
		return 0, nil
	})
	got, err = FindDevices(7)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("FindDevices after deletion = %v", got)
	}

	// Any other query failure aborts the search.
	infoCalls = make(map[uint32]int)
	installRootController(t, func(op uint32, cmd *uapi.UblksrvCtrlCmd) (int32, error) {
		if op != uapi.UBLK_U_CMD_GET_DEV_INFO {
			return 0, nil
		}
		if _, ok := tags[cmd.DevID]; !ok {
			return -int32(syscall.ENODEV), nil
		}
		infoCalls[cmd.DevID]++
		if infoCalls[cmd.DevID] == 2 {
			return -int32(syscall.EFAULT), nil
		}
		rootWriteDevInfo(cmd, uapi.UblksrvCtrlDevInfo{DevID: cmd.DevID, UblksrvFlags: tags[cmd.DevID]})
		return 0, nil
	})
	if _, err := FindDevices(7); !errors.Is(err, syscall.EFAULT) {
		t.Fatalf("FindDevices error = %v", err)
	}
}

func TestDeleteDevice(t *testing.T) {
	for _, async := range []bool{false, true} {
		name := "DeleteDevice"
		if async {
			name = "DeleteDeviceAsync"
		}
		deleteOp := uint32(uapi.UBLK_U_CMD_DEL_DEV)
		if async {
			deleteOp = uapi.UBLK_U_CMD_DEL_DEV_ASYNC
		}
		call := DeleteDevice
		if async {
			call = DeleteDeviceAsync
		}
		t.Run(name, func(t *testing.T) {
			t.Run("success", func(t *testing.T) {
				var ops []uint32
				installRootController(t, func(op uint32, cmd *uapi.UblksrvCtrlCmd) (int32, error) {
					ops = append(ops, op)
					if op == uapi.UBLK_U_CMD_GET_DEV_INFO {
						rootWriteDevInfo(cmd, uapi.UblksrvCtrlDevInfo{DevID: cmd.DevID})
					}
					return 0, nil
				})
				if err := call(3); err != nil {
					t.Fatal(err)
				}
				want := []uint32{
					uapi.UBLK_U_CMD_GET_DEV_INFO, uapi.UBLK_U_CMD_GET_DEV_INFO,
					uapi.UBLK_U_CMD_STOP_DEV, uapi.UBLK_U_CMD_GET_DEV_INFO, deleteOp,
				}
				if fmt.Sprint(ops) != fmt.Sprint(want) {
					t.Fatalf("ops = %v, want %v", ops, want)
				}
			})
			t.Run("missing", func(t *testing.T) {
				installRootController(t, func(op uint32, _ *uapi.UblksrvCtrlCmd) (int32, error) {
					if op == uapi.UBLK_U_CMD_GET_DEV_INFO {
						return -int32(syscall.ENODEV), nil
					}
					t.Fatalf("unexpected op %d after failed probe", op)
					return 0, nil
				})
				if err := call(3); !errors.Is(err, syscall.ENODEV) {
					t.Fatalf("error = %v", err)
				}
			})
			t.Run("delete error", func(t *testing.T) {
				installRootController(t, func(op uint32, cmd *uapi.UblksrvCtrlCmd) (int32, error) {
					switch op {
					case uapi.UBLK_U_CMD_GET_DEV_INFO:
						rootWriteDevInfo(cmd, uapi.UblksrvCtrlDevInfo{DevID: cmd.DevID})
					case uapi.UBLK_U_CMD_STOP_DEV:
						return -int32(syscall.ENODEV), nil
					case deleteOp:
						return -int32(syscall.EINTR), nil
					}
					return 0, nil
				})
				if err := call(3); !errors.Is(err, syscall.EINTR) {
					t.Fatalf("error = %v", err)
				}
			})
			t.Run("open error", func(t *testing.T) {
				sentinel := errors.New("open failed")
				installRootControllerError(t, sentinel)
				if err := call(3); !errors.Is(err, sentinel) {
					t.Fatalf("error = %v", err)
				}
			})
		})
	}
}

func TestSharedMemoryRegistration(t *testing.T) {
	region := make([]byte, 4096)
	device := func(flags uint64) *Device {
		return &Device{ID: 3, flags: flags}
	}
	t.Run("unsupported", func(t *testing.T) {
		if _, err := device(0).RegisterSharedMemory(region, false); !errors.Is(err, ErrNotImplemented) {
			t.Fatalf("error = %v", err)
		}
	})
	t.Run("empty", func(t *testing.T) {
		if _, err := device(uapi.UBLK_F_SHMEM_ZC).RegisterSharedMemory(nil, false); err == nil {
			t.Fatal("empty region accepted")
		}
	})
	t.Run("round trip", func(t *testing.T) {
		var regFlags uint32
		var unregistered uint64
		installRootController(t, func(op uint32, cmd *uapi.UblksrvCtrlCmd) (int32, error) {
			switch op {
			case uapi.UBLK_U_CMD_REG_BUF:
				if cmd.Len != 24 {
					t.Fatalf("REG_BUF payload = %d", cmd.Len)
				}
				regFlags = binary.LittleEndian.Uint32(rootCmdBuffer(cmd)[16:])
				return 4, nil
			case uapi.UBLK_U_CMD_UNREG_BUF:
				unregistered = cmd.Data
				return 0, nil
			}
			return 0, nil
		})
		d := device(uapi.UBLK_F_SHMEM_ZC)
		idx, err := d.RegisterSharedMemory(region, true)
		if err != nil || idx != 4 || regFlags != uapi.UBLK_SHMEM_BUF_READ_ONLY {
			t.Fatalf("RegisterSharedMemory = %d, %v, flags %#x", idx, err, regFlags)
		}
		if err := d.UnregisterSharedMemory(4); err != nil || unregistered != 4 {
			t.Fatalf("UnregisterSharedMemory = %v, index %d", err, unregistered)
		}
	})
	t.Run("command errors", func(t *testing.T) {
		installRootController(t, func(op uint32, _ *uapi.UblksrvCtrlCmd) (int32, error) {
			if op == uapi.UBLK_U_CMD_REG_BUF || op == uapi.UBLK_U_CMD_UNREG_BUF {
				return -int32(syscall.EINVAL), nil
			}
			return 0, nil
		})
		d := device(uapi.UBLK_F_SHMEM_ZC)
		if _, err := d.RegisterSharedMemory(region, false); !errors.Is(err, syscall.EINVAL) {
			t.Fatalf("register error = %v", err)
		}
		if err := d.UnregisterSharedMemory(1); !errors.Is(err, syscall.EINVAL) {
			t.Fatalf("unregister error = %v", err)
		}
	})
	t.Run("open errors", func(t *testing.T) {
		sentinel := errors.New("open failed")
		installRootControllerError(t, sentinel)
		d := device(uapi.UBLK_F_SHMEM_ZC)
		if _, err := d.RegisterSharedMemory(region, false); !errors.Is(err, sentinel) {
			t.Fatalf("register error = %v", err)
		}
		if err := d.UnregisterSharedMemory(1); !errors.Is(err, sentinel) {
			t.Fatalf("unregister error = %v", err)
		}
	})
}

func TestDetach(t *testing.T) {
	t.Run("state and flag checks", func(t *testing.T) {
		d, _, _, _ := fixture()
		if err := d.Detach(); err == nil {
			t.Fatal("Detach accepted a created device")
		}
		d.state = DeviceStateRunning
		if err := d.Detach(); err == nil {
			t.Fatal("Detach accepted a device without user recovery")
		}
	})
	t.Run("success", func(t *testing.T) {
		d, _, q, l := fixture()
		d.runners = []deviceQueue{q}
		d.state = DeviceStateRunning
		d.flags = uapi.UBLK_F_USER_RECOVERY
		d.unwatch = make(chan struct{})
		if err := d.Detach(); err != nil {
			t.Fatal(err)
		}
		if d.State() != DeviceStateDetached || d.Err() != nil {
			t.Fatalf("state = %s, err = %v", d.State(), d.Err())
		}
		select {
		case <-q.done:
		default:
			t.Fatal("queue was not abandoned")
		}
		if l.count("queue-close") != 1 {
			t.Fatalf("ledger = %v", l.snapshot())
		}
		if err := d.Close(); err != nil || d.State() != DeviceStateClosed {
			t.Fatalf("Close after Detach = %v, state %s", err, d.State())
		}
		if l.count("delete") != 0 {
			t.Fatalf("Detach Close deleted the device: %v", l.snapshot())
		}
	})
	t.Run("quiesce", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			flags uint64
			want  int
		}{
			{"quiesce", uapi.UBLK_F_USER_RECOVERY | uapi.UBLK_F_QUIESCE, 1},
			{"batch skips quiesce", uapi.UBLK_F_USER_RECOVERY | uapi.UBLK_F_QUIESCE | uapi.UBLK_F_BATCH_IO, 0},
		} {
			t.Run(tc.name, func(t *testing.T) {
				quiesces := 0
				installRootController(t, func(op uint32, _ *uapi.UblksrvCtrlCmd) (int32, error) {
					if op == uapi.UBLK_U_CMD_QUIESCE_DEV {
						quiesces++
					}
					return 0, nil
				})
				d, _, _, _ := fixture()
				d.state = DeviceStateRunning
				d.flags = tc.flags
				d.unwatch = make(chan struct{})
				if err := d.Detach(); err != nil {
					t.Fatal(err)
				}
				if quiesces != tc.want {
					t.Fatalf("QUIESCE_DEV calls = %d, want %d", quiesces, tc.want)
				}
			})
		}
	})
	t.Run("queue close error", func(t *testing.T) {
		d, _, q, _ := fixture()
		sentinel := errors.New("close failed")
		q.closeErr = sentinel
		d.runners = []deviceQueue{q}
		d.state = DeviceStateRunning
		d.flags = uapi.UBLK_F_USER_RECOVERY
		d.unwatch = make(chan struct{})
		if err := d.Detach(); !errors.Is(err, sentinel) || d.State() != DeviceStateDetached {
			t.Fatalf("Detach = %v, state %s", err, d.State())
		}
	})
}

func TestResize(t *testing.T) {
	newDevice := func() *Device {
		return &Device{
			ID: 3, state: DeviceStateRunning, blockSize: 512,
			params: DefaultParams(NewMockBackend(4096)), flags: uapi.UBLK_F_UPDATE_SIZE,
		}
	}
	t.Run("success", func(t *testing.T) {
		var sectors uint64
		installRootController(t, func(op uint32, cmd *uapi.UblksrvCtrlCmd) (int32, error) {
			switch op {
			case uapi.UBLK_U_CMD_GET_DEV_INFO:
				rootWriteDevInfo(cmd, uapi.UblksrvCtrlDevInfo{DevID: cmd.DevID, State: uapi.UBLK_S_DEV_LIVE})
			case uapi.UBLK_U_CMD_UPDATE_SIZE:
				sectors = cmd.Data
			}
			return 0, nil
		})
		d := newDevice()
		if err := d.Resize(4096); err != nil {
			t.Fatal(err)
		}
		if sectors != 8 || d.params.Size != 4096 {
			t.Fatalf("UPDATE_SIZE sectors = %d, size = %d", sectors, d.params.Size)
		}
	})
	for _, tc := range []struct {
		name string
		op   uint32
		err  syscall.Errno
	}{
		{"info error", uapi.UBLK_U_CMD_GET_DEV_INFO, syscall.ENODEV},
		{"update error", uapi.UBLK_U_CMD_UPDATE_SIZE, syscall.EPERM},
	} {
		t.Run(tc.name, func(t *testing.T) {
			installRootController(t, func(op uint32, cmd *uapi.UblksrvCtrlCmd) (int32, error) {
				if op == uapi.UBLK_U_CMD_GET_DEV_INFO && tc.op != uapi.UBLK_U_CMD_GET_DEV_INFO {
					rootWriteDevInfo(cmd, uapi.UblksrvCtrlDevInfo{DevID: cmd.DevID, State: uapi.UBLK_S_DEV_LIVE})
					return 0, nil
				}
				if op == tc.op {
					return -int32(tc.err), nil
				}
				return 0, nil
			})
			if err := newDevice().Resize(4096); !errors.Is(err, tc.err) {
				t.Fatalf("Resize error = %v, want %v", err, tc.err)
			}
		})
	}
	t.Run("open error", func(t *testing.T) {
		sentinel := errors.New("open failed")
		installRootControllerError(t, sentinel)
		if err := newDevice().Resize(4096); !errors.Is(err, sentinel) {
			t.Fatalf("Resize error = %v", err)
		}
	})
	for _, tc := range []struct {
		name  string
		state DeviceState
		flags uint64
		size  int64
	}{
		{"not running", DeviceStateStopped, uapi.UBLK_F_UPDATE_SIZE, 4096},
		{"no update size", DeviceStateRunning, 0, 4096},
		{"zero size", DeviceStateRunning, uapi.UBLK_F_UPDATE_SIZE, 0},
		{"unaligned size", DeviceStateRunning, uapi.UBLK_F_UPDATE_SIZE, 513},
		{"larger than backend", DeviceStateRunning, uapi.UBLK_F_UPDATE_SIZE, 8192},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opened := installRootController(t, func(uint32, *uapi.UblksrvCtrlCmd) (int32, error) { return 0, nil })
			d := newDevice()
			d.state, d.flags = tc.state, tc.flags
			if err := d.Resize(tc.size); err == nil {
				t.Fatal("Resize accepted invalid input")
			}
			if *opened != 0 {
				t.Fatalf("invalid Resize opened %d controllers", *opened)
			}
		})
	}
}

func TestDeviceWaitAndMetrics(t *testing.T) {
	sentinel := errors.New("serving failed")
	d := &Device{done: make(chan struct{}), err: sentinel}
	close(d.done)
	if err := d.Wait(context.Background()); !errors.Is(err, sentinel) {
		t.Fatalf("Wait = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := (&Device{done: make(chan struct{})}).Wait(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Wait cancellation = %v", err)
	}

	var nilDevice *Device
	if nilDevice.Metrics() != nil || nilDevice.MetricsSnapshot() != (MetricsSnapshot{}) {
		t.Fatal("nil device metrics")
	}
	dev := newDevice(1, DefaultParams(NewMockBackend(4096)), &Options{}, 0)
	if dev.Metrics() != dev.metrics {
		t.Fatal("Metrics returned a different instance")
	}
	dev.metrics.RecordWriteZeroes(64, 1, true)
	snap := dev.MetricsSnapshot()
	if snap.WriteZeroesOps != 1 || snap.WriteZeroesBytes != 64 {
		t.Fatalf("snapshot = %+v", snap)
	}
}

func TestRecordWriteZeroesAndObserver(t *testing.T) {
	m := NewMetrics()
	o := NewMetricsObserver(m)
	o.ObserveWriteZeroes(64, 1_000, true)
	o.ObserveWriteZeroes(32, 2_000, false)
	snap := m.Snapshot()
	if snap.WriteZeroesOps != 2 || snap.WriteZeroesBytes != 64 || snap.WriteZeroesErrors != 1 {
		t.Fatalf("snapshot = %+v", snap)
	}
	if snap.TotalOps != 2 || snap.TotalBytes != 64 {
		t.Fatalf("totals = %+v", snap)
	}
}

func TestMockBackendStats(t *testing.T) {
	b := NewMockBackend(8)
	b.SetCustomStats(map[string]interface{}{"custom": 1})
	if _, err := b.ReadAt(make([]byte, 2), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := b.WriteAt([]byte{1, 2}, 0); err != nil {
		t.Fatal(err)
	}
	stats := b.Stats()
	if stats["custom"] != 1 || stats["read_calls"] != 1 || stats["write_calls"] != 1 {
		t.Fatalf("Stats = %v", stats)
	}
	stats["custom"] = 2
	if got := b.Stats()["custom"]; got != 1 {
		t.Fatalf("Stats did not copy custom values: %v", got)
	}
	b.SetCustomStats(map[string]interface{}{"replacement": true})
	stats = b.Stats()
	if _, ok := stats["custom"]; ok || stats["replacement"] != true {
		t.Fatalf("SetCustomStats did not replace: %v", stats)
	}
}

func TestErrno(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want syscall.Errno
	}{
		{"nil", nil, 0},
		{"errno", syscall.ENOSPC, syscall.ENOSPC},
		{"wrapped errno", fmt.Errorf("wrap: %w", syscall.ETIMEDOUT), syscall.ETIMEDOUT},
		{"deadline", context.DeadlineExceeded, syscall.ETIMEDOUT},
		{"os deadline", os.ErrDeadlineExceeded, syscall.ETIMEDOUT},
		{"unsupported", fmt.Errorf("op: %w", errors.ErrUnsupported), syscall.EOPNOTSUPP},
		{"eof", io.EOF, syscall.EIO},
		{"generic", errors.New("boom"), syscall.EIO},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Errno(tc.err); got != tc.want {
				t.Fatalf("Errno(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestOpenCharDevice(t *testing.T) {
	file, err := os.CreateTemp(t.TempDir(), "ublkc")
	if err != nil {
		t.Fatal(err)
	}
	file.Close()
	fd, err := openCharDevice(file.Name())
	if err != nil || fd < 0 {
		t.Fatalf("openCharDevice = %d, %v", fd, err)
	}
	if err := syscall.Close(fd); err != nil {
		t.Fatal(err)
	}

	if _, err := openCharDevice(t.TempDir()); err == nil {
		t.Fatal("opening a directory succeeded")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := openCharDeviceContext(ctx, file.Name()); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled open = %v", err)
	}
}

func TestLoggerWriter(t *testing.T) {
	l := &recordingLogger{}
	w := loggerWriter{l: l}
	n, err := w.Write([]byte("line\n"))
	if err != nil || n != 5 || l.last() != "line" {
		t.Fatalf("Write = %d, %v, last %q", n, err, l.last())
	}
}

type recordingLogger struct{ lines []string }

func (l *recordingLogger) Printf(format string, args ...interface{}) {
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}
func (l *recordingLogger) Debugf(format string, args ...interface{}) {
	l.Printf(format, args...)
}
func (l *recordingLogger) last() string {
	if len(l.lines) == 0 {
		return ""
	}
	return l.lines[len(l.lines)-1]
}
