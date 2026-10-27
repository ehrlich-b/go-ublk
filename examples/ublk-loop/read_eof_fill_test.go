package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestLoopReadPhysicalEOF(t *testing.T) {
	seed := bytes.Repeat([]byte{0x5a}, 600)
	path := filepath.Join(t.TempDir(), "short.bin")
	if err := os.WriteFile(path, seed, 0600); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	b := &loopBackend{f: f, size: 1024}
	got := bytes.Repeat([]byte{0xcc}, 256)
	n, err := b.ReadAt(got, 512)
	want := append(bytes.Repeat([]byte{0x5a}, 88), make([]byte, 168)...)
	if n != 256 || err != nil || !bytes.Equal(got, want) {
		t.Fatalf("physical EOF: n=%d err=%v data=%x", n, err, got)
	}
	got = bytes.Repeat([]byte{0xcc}, 32)
	if n, err := b.ReadAt(got, 800); n != 32 || err != nil || !bytes.Equal(got, make([]byte, 32)) {
		t.Fatalf("empty tail: %d %v %x", n, err, got)
	}
	got = bytes.Repeat([]byte{0xcc}, 64)
	want = append(make([]byte, 24), bytes.Repeat([]byte{0xcc}, 40)...)
	if n, err := b.ReadAt(got, 1000); n != 24 || err != nil || !bytes.Equal(got, want) {
		t.Fatalf("device clipping: %d %v %x", n, err, got)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	got = bytes.Repeat([]byte{0xcc}, 16)
	if n, err := b.ReadAt(got, 0); n != 0 || !errors.Is(err, os.ErrClosed) || !bytes.Equal(got, bytes.Repeat([]byte{0xcc}, 16)) {
		t.Fatalf("closed read: %d %v %x", n, err, got)
	}
}
