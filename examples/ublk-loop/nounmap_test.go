//go:build linux

package main

import (
	"bytes"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

func TestLoopNoUnmapRetainsPreallocation(t *testing.T) {
	l, err := openLoop(scratchDir(t)+"/allocated.bin", 1<<20, false, false)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	fd := int(l.f.Fd())
	if err := unix.Fallocate(fd, 0, 0, l.Size()); err != nil {
		t.Fatalf("preallocation prerequisite: %v", err)
	}
	pattern := bytes.Repeat([]byte{0xcd}, 1<<20)
	if _, err := l.WriteAt(pattern, 0); err != nil {
		t.Fatal(err)
	}
	var before, after syscall.Stat_t
	if err := syscall.Fstat(fd, &before); err != nil {
		t.Fatal(err)
	}
	if before.Blocks == 0 {
		t.Fatal("preallocation did not allocate any blocks")
	}
	if err := l.WriteZeroesNoUnmap(4096, (1<<20)-8192); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Fstat(fd, &after); err != nil {
		t.Fatal(err)
	}
	if after.Blocks < before.Blocks {
		t.Fatalf("NOUNMAP deallocated blocks: %d -> %d", before.Blocks, after.Blocks)
	}
	got := make([]byte, len(pattern))
	if _, err := l.ReadAt(got, 0); err != nil {
		t.Fatal(err)
	}
	clear(pattern[4096 : len(pattern)-4096])
	if !bytes.Equal(got, pattern) {
		t.Fatal("zeroed range or surrounding guards differ")
	}
}
