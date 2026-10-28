package ublk

import (
	"fmt"
	"io/fs"
	"reflect"
	"testing"
)

// The old scan accepted a numeric prefix even when the name continued.
func TestSysfsNameBaselineScan(t *testing.T) {
	var id uint32
	if n, err := fmt.Sscanf("ublkc1junk", "ublkc%d", &id); n != 1 || err != nil || id != 1 {
		t.Fatalf("baseline scan = (%d, %v, %d), want (1, nil, 1)", n, err, id)
	}
}

func TestParseSysfsDeviceName(t *testing.T) {
	tests := []struct {
		name string
		id   uint32
		ok   bool
	}{
		{"ublkc0", 0, true},
		{"ublkc1", 1, true},
		{"ublkc42", 42, true},
		{"ublkc4294967295", ^uint32(0), true},
		{"ublkc00042", 42, true},
		{"ublkc00000000000000000000000000000", 0, true},
		{"ublkc1junk", 0, false},
		{"ublkc1.0", 0, false},
		{"ublkc+1", 0, false},
		{"ublkc-1", 0, false},
		{"ublkc 1", 0, false},
		{"ublkc1 ", 0, false},
		{" ublkc1", 0, false},
		{"ublkb1", 0, false},
		{"ublkc", 0, false},
		{"", 0, false},
		{"ublkc4294967296", 0, false},
		{"ublkc999999999999999999999999", 0, false},
		{"ublkc١", 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id, ok := parseSysfsDeviceName(tt.name)
			if id != tt.id || ok != tt.ok {
				t.Errorf("parseSysfsDeviceName(%q) = (%d, %v), want (%d, %v)", tt.name, id, ok, tt.id, tt.ok)
			}
		})
	}
}

type sysfsTestEntry string

func (e sysfsTestEntry) Name() string               { return string(e) }
func (e sysfsTestEntry) IsDir() bool                { return false }
func (e sysfsTestEntry) Type() fs.FileMode          { return 0 }
func (e sysfsTestEntry) Info() (fs.FileInfo, error) { return nil, nil }

func TestSysfsDeviceIDs(t *testing.T) {
	dirEntries := []fs.DirEntry{
		sysfsTestEntry("ublkc10"), sysfsTestEntry("ublkc1junk"),
		sysfsTestEntry("ublkc0002"), sysfsTestEntry("ublkc4294967295"),
		sysfsTestEntry("ublkc0"), sysfsTestEntry("ublkc2"),
		sysfsTestEntry("ublkc4294967296"), sysfsTestEntry("ublkc1"),
	}
	want := []uint32{0, 1, 2, 2, 10, ^uint32(0)}
	if got := sysfsDeviceIDs(dirEntries); !reflect.DeepEqual(got, want) {
		t.Errorf("sysfsDeviceIDs = %v, want %v", got, want)
	}
	if got := sysfsDeviceIDs(nil); got != nil {
		t.Errorf("sysfsDeviceIDs(nil) = %v, want nil", got)
	}
}
