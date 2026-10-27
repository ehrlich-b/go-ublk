package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestLoopDiscardLatchedAdvisory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "discard.bin")
	seed := bytes.Repeat([]byte{0x6d}, 4096)
	if err := os.WriteFile(path, seed, 0600); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	b := &loopBackend{f: f, size: 4096}
	b.noPunch.Store(true)
	for _, r := range [][2]int64{{7, 100}, {4080, 100}, {4096, 512}, {8192, 512}} {
		if err := b.Discard(r[0], r[1]); err != nil {
			t.Fatalf("latched discard %v: %v", r, err)
		}
	}
	if !b.noPunch.Load() {
		t.Fatal("discard reset latch")
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := b.Discard(0, 512); err != nil {
		t.Fatalf("latched closed fd: %v", err)
	}
	f2, err := os.OpenFile(path, os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err := f2.Close(); err != nil {
		t.Fatal(err)
	}
	unlatched := &loopBackend{f: f2, size: 4096}
	if err := unlatched.Discard(0, 512); !errors.Is(err, syscall.EBADF) {
		t.Fatalf("closed fd error=%v", err)
	}
	if unlatched.noPunch.Load() {
		t.Fatal("EBADF incorrectly latched unsupported filesystem")
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, seed) {
		t.Fatal("advisory discard changed file")
	}
}
