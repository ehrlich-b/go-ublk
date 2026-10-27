package main

import (
	"bytes"
	"errors"
	"math"
	"sync"
	"syscall"
	"testing"
)

func TestRamIoRangesContract(t *testing.T) {
	for _, off := range []int64{-1, -shardSize - 1, math.MinInt64} {
		for _, n := range []int{0, 7} {
			t.Run("negative", func(t *testing.T) {
				b := newMemoryBackend(2*shardSize + 19)
				b.data[0] = 9
				p := bytes.Repeat([]byte{0xcc}, n)
				before := bytes.Clone(b.data)
				defer func() {
					if v := recover(); v != nil {
						t.Fatalf("negative I/O panicked: %v", v)
					}
				}()
				if n, e := b.ReadAt(p, off); n != 0 || !errors.Is(e, syscall.EINVAL) {
					t.Fatalf("negative read: %d %v", n, e)
				}
				if !bytes.Equal(p, bytes.Repeat([]byte{0xcc}, len(p))) {
					t.Fatal("read mutated destination")
				}
				if n, e := b.WriteAt(p, off); n != 0 || !errors.Is(e, syscall.EINVAL) {
					t.Fatalf("negative write: %d %v", n, e)
				}
				if !bytes.Equal(before, b.data) {
					t.Fatal("rejected I/O mutated disk")
				}
			})
		}
	}
	b := newMemoryBackend(2*shardSize + 19)
	want := make([]byte, b.size)
	for _, off := range []int64{0, shardSize - 7, 2*shardSize + 12} {
		p := bytes.Repeat([]byte{byte(off%127 + 1)}, 25)
		n := min(len(p), int(b.size-off))
		copy(want[off:], p)
		if got, e := b.WriteAt(p, off); got != n || e != nil {
			t.Fatalf("write: %d %v", got, e)
		}
		dst := bytes.Repeat([]byte{0xcc}, 25)
		if got, e := b.ReadAt(dst, off); got != n || e != nil || !bytes.Equal(dst[:n], want[off:off+int64(n)]) || !bytes.Equal(dst[n:], bytes.Repeat([]byte{0xcc}, 25-n)) {
			t.Fatal("clipped read")
		}
	}
	if !bytes.Equal(b.data, want) {
		t.Fatal("flat oracle")
	}
	if n, e := b.ReadAt(nil, 1); n != 0 || e != nil {
		t.Fatal(n, e)
	}
	if n, e := b.WriteAt(nil, 1); n != 0 || e != nil {
		t.Fatal(n, e)
	}
	if n, e := b.ReadAt(make([]byte, 1), b.size); n != 0 || e != nil {
		t.Fatal(n, e)
	}
	if _, e := b.WriteAt([]byte{1}, b.size); e == nil {
		t.Fatal("accepted end write")
	}
}
func TestRamIoRangesContractConcurrent(t *testing.T) {
	b := newMemoryBackend(3 * shardSize)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			p := bytes.Repeat([]byte{byte(i + 1)}, 128)
			for j := 0; j < 32; j++ {
				if n, e := b.WriteAt(p, int64(i*128)); n != len(p) || e != nil {
					t.Error(n, e)
				}
			}
		}(i)
	}
	wg.Wait()
	for i := 0; i < 8; i++ {
		p := make([]byte, 128)
		if n, e := b.ReadAt(p, int64(i*128)); n != 128 || e != nil || !bytes.Equal(p, bytes.Repeat([]byte{byte(i + 1)}, 128)) {
			t.Fatal("parallel data mismatch")
		}
	}
}
