package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestLoopWriteZeroesForcedFallback(t *testing.T) {
	const size = 3 * 65536
	path := filepath.Join(t.TempDir(), "zero.bin")
	want := bytes.Repeat([]byte{0x7b}, size)
	if err := os.WriteFile(path, want, 0600); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	b := &loopBackend{f: f, size: size}
	b.noPunch.Store(true)
	for _, r := range [][2]int64{{17, 65536 + 37}, {size - 23, 100}} {
		if err := b.WriteZeroes(r[0], r[1]); err != nil {
			t.Fatal(err)
		}
		clear(want[r[0]:min(int64(size), r[0]+r[1])])
		got, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("fallback range %v: err=%v exact file match=%v", r, err, bytes.Equal(got, want))
		}
	}
	if !b.noPunch.Load() {
		t.Fatal("fallback reset latch")
	}
	ro, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ro.Close() })
	rb := &loopBackend{f: ro, size: size}
	rb.noPunch.Store(true)
	if err := rb.WriteZeroes(0, 512); err == nil {
		t.Fatal("read-only fallback swallowed write error")
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatal("read-only fallback changed file")
	}
}
