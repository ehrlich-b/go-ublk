package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"testing"
)

func TestSnapshotHashClosedParent(t *testing.T) {
	parent := newDisk()
	t.Cleanup(func() { _ = parent.Close() })

	pattern := []byte{0x11, 0x23, 0x45, 0x67, 0x89, 0xab}
	const offset = pageSize - 3
	if n, err := parent.WriteAt(pattern, offset); err != nil || n != len(pattern) {
		t.Fatalf("write: n=%d err=%v", n, err)
	}
	fork, err := parent.fork()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fork.Close() })

	oracle := make([]byte, diskSize)
	copy(oracle[offset:], pattern)
	want := fmt.Sprintf("%x", sha256.Sum256(oracle))
	checkLive := func(name string, view *snapshotBackend) {
		t.Helper()
		got, err := view.hash()
		if err != nil || got != want {
			t.Fatalf("%s hash=%q want=%q err=%v", name, got, want, err)
		}
	}
	checkClosed := func(name string, view *snapshotBackend) {
		t.Helper()
		got, err := view.hash()
		if got != "" || !errors.Is(err, os.ErrClosed) {
			t.Fatalf("%s closed hash=%q err=%v; want empty hash and os.ErrClosed", name, got, err)
		}
	}

	checkLive("parent", parent)
	checkLive("fork", fork)
	if err := parent.Close(); err != nil {
		t.Fatal(err)
	}
	checkClosed("parent", parent)
	checkLive("fork after parent close", fork)
	if err := fork.Close(); err != nil {
		t.Fatal(err)
	}
	checkClosed("fork", fork)
}
