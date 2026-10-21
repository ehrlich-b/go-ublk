package main

import (
	"bytes"
	"errors"
	"io"
	"testing"
)

// These bounded histories use flat allocations; they never inspect page tables.
func oracleBytes(t *testing.T, v *snapshotBackend, want []byte, off int64) {
	t.Helper()
	got := make([]byte, len(want))
	n, err := v.ReadAt(got, off)
	if n != len(want) || err != nil || !bytes.Equal(got, want) {
		t.Fatalf("oracle: bytes at %d: count=%d err=%v equal=%v", off, n, err, bytes.Equal(got, want))
	}
}

func TestOracleSnapshotIsolation(t *testing.T) {
	root := newDisk()
	defer root.Close()
	flat := bytes.Repeat([]byte{17}, 8192)
	mustWrite(t, root, flat, 0)
	frozen := mustClone(t, root, true)
	child := mustClone(t, frozen, false)
	childFlat := bytes.Clone(flat)
	mustWrite(t, child, []byte{41, 42, 43}, 4095)
	copy(childFlat[4095:], []byte{41, 42, 43})
	mustWrite(t, root, []byte{71}, 12)
	flat[12] = 71
	oracleBytes(t, frozen, bytes.Repeat([]byte{17}, 8192), 0)
	oracleBytes(t, child, childFlat, 0)
	oracleBytes(t, root, flat, 0)
	_ = frozen.Close()
	oracleBytes(t, child, childFlat, 0)
	if _, err := child.WriteAt([]byte{9}, 0); err != nil {
		t.Fatal(err)
	}
}

func TestOracleSnapshotOffset(t *testing.T) {
	root := newDisk()
	defer root.Close()
	flat := make([]byte, 12288)
	for i := range flat {
		flat[i] = byte(i*19 + 3)
	}
	src := bytes.Clone(flat)
	mustWrite(t, root, src, 0)
	clear(src) // Caller buffer belongs to the caller again.
	if err := root.WriteZeroes(4093, 4102); err != nil {
		t.Fatal(err)
	}
	clear(flat[4093:8195])
	patch := []byte{91, 92, 93, 94, 95}
	mustWrite(t, root, patch, 8190)
	copy(flat[8190:], patch)
	clear(patch)
	oracleBytes(t, root, flat, 0)
}

func TestOracleSnapshotBounds(t *testing.T) {
	root := newDisk()
	defer root.Close()
	mustWrite(t, root, []byte{61, 62, 63}, diskSize-3)
	// Rejected overflow is atomic; a following EOF read leaves the tail untouched.
	if n, err := root.WriteAt([]byte{81, 82, 83, 84}, diskSize-3); n != 0 || !errors.Is(err, errRange) {
		t.Fatalf("oracle: overflow write n=%d err=%v", n, err)
	}
	got := []byte{99, 99, 99, 99, 99}
	n, err := root.ReadAt(got, diskSize-3)
	if n != 3 || err != io.EOF || !bytes.Equal(got, []byte{61, 62, 63, 99, 99}) {
		t.Fatalf("oracle: EOF count=%d err=%v bytes=%v", n, err, got)
	}
	if err := root.Discard(diskSize-1, 2); !errors.Is(err, errRange) {
		t.Fatalf("oracle: discard bounds: %v", err)
	}
	oracleBytes(t, root, []byte{61, 62, 63}, diskSize-3)
}
