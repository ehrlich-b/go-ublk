package ublk

import (
	"errors"
	"os"
	"slices"
	"syscall"
	"testing"

	"ublk.ehrlich.dev/go-ublk/internal/uapi"
)

func installSysfsReader(t *testing.T, entries []os.DirEntry, err error) {
	t.Helper()
	read := readSysfsDir
	readSysfsDir = func(path string) ([]os.DirEntry, error) {
		if path != sysfsDeviceClass {
			t.Fatalf("read directory %q, want %q", path, sysfsDeviceClass)
		}
		if err != nil {
			return entries, &os.PathError{Op: "readdir", Path: path, Err: err}
		}
		return entries, nil
	}
	t.Cleanup(func() { readSysfsDir = read })
}

const discoveryTag = 7

var discoveryCalls = []struct {
	name string
	call func() ([]uint32, error)
}{
	{"ListDevices", ListDevices},
	{"FindDevices", func() ([]uint32, error) { return FindDevices(discoveryTag) }},
}

func installDiscoveryController(t *testing.T, liveID uint32) *[]uint32 {
	t.Helper()
	var probes []uint32
	installRootController(t, func(op uint32, cmd *uapi.UblksrvCtrlCmd) (int32, error) {
		if op != uapi.UBLK_U_CMD_GET_DEV_INFO {
			t.Fatalf("unexpected control command %#x", op)
		}
		probes = append(probes, cmd.DevID)
		if cmd.DevID != liveID {
			return -int32(syscall.ENODEV), nil
		}
		rootWriteDevInfo(cmd, uapi.UblksrvCtrlDevInfo{
			DevID: liveID, State: uapi.UBLK_S_DEV_LIVE, UblksrvFlags: discoveryTag,
		})
		return 0, nil
	})
	return &probes
}

func TestDeviceDiscoveryUnreadableSysfs(t *testing.T) {
	for _, fault := range []struct {
		name  string
		errno syscall.Errno
	}{
		{"EACCES", syscall.EACCES},
		{"EIO", syscall.EIO},
	} {
		for _, operation := range discoveryCalls {
			t.Run(fault.name+"/"+operation.name, func(t *testing.T) {
				installSysfsReader(t, nil, fault.errno)
				probes := installDiscoveryController(t, 70)
				ids, err := operation.call()
				matches := errors.Is(err, fault.errno)
				t.Logf("%s %s: errors.Is=%t ids=%v probeCount=%d probes=%v err=%v",
					fault.name, operation.name, matches, ids, len(*probes), *probes, err)
				if !matches || ids != nil || len(*probes) != 0 {
					t.Fatalf("want %s, nil IDs and zero probes", fault.name)
				}
			})
		}
	}
}

func TestDeviceDiscoverySysfsEntries(t *testing.T) {
	entries := []os.DirEntry{sysfsTestEntry("ublkc70"), sysfsTestEntry("ublkc65")}
	for _, operation := range discoveryCalls {
		t.Run(operation.name, func(t *testing.T) {
			installSysfsReader(t, entries, nil)
			probes := installDiscoveryController(t, 70)
			wantProbes := []uint32{65, 70}
			if operation.name == "FindDevices" {
				wantProbes = append(wantProbes, 70)
			}
			ids, err := operation.call()
			t.Logf("ids=%v probeCount=%d probes=%v err=%v", ids, len(*probes), *probes, err)
			if err != nil || !slices.Equal(ids, []uint32{70}) || !slices.Equal(*probes, wantProbes) {
				t.Fatalf("want IDs [70], probes %v and no error", wantProbes)
			}
		})
	}
}

func TestDeviceDiscoveryMissingSysfs(t *testing.T) {
	for _, operation := range discoveryCalls {
		t.Run(operation.name, func(t *testing.T) {
			installSysfsReader(t, nil, syscall.ENOENT)
			probes := installDiscoveryController(t, 3)
			wantProbes := make([]uint32, 64)
			for i := range wantProbes {
				wantProbes[i] = uint32(i)
			}
			if operation.name == "FindDevices" {
				wantProbes = append(wantProbes, 3)
			}
			ids, err := operation.call()
			t.Logf("ids=%v probeCount=%d probes=%v err=%v", ids, len(*probes), *probes, err)
			if err != nil || !slices.Equal(ids, []uint32{3}) || !slices.Equal(*probes, wantProbes) {
				t.Fatalf("want IDs [3], probes %v and no error", wantProbes)
			}
		})
	}
}
