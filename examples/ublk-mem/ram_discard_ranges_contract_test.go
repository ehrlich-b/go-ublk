package main

import (
	"bytes"
	"errors"
	"math"
	"sync"
	"syscall"
	"testing"
)

func TestRamDiscardRangesContract(t *testing.T) {
	for _, zero := range []bool{false, true} {
		for _, r := range [][2]int64{{-1, 1}, {0, -1}, {math.MinInt64, 0}, {math.MaxInt64, -1}, {1, math.MaxInt64}, {shardSize - 3, 12}, {0, 0}, {3 * shardSize, 8}} {
			t.Run("range", func(t *testing.T) {
				b := newMemoryBackend(2*shardSize + 17)
				for i := range b.data {
					b.data[i] = byte(i%251 + 1)
				}
				want := bytes.Clone(b.data)
				defer func() {
					if v := recover(); v != nil {
						t.Fatalf("discard panicked: %v", v)
					}
				}()
				var e error
				if zero {
					e = b.WriteZeroes(r[0], r[1])
				} else {
					e = b.Discard(r[0], r[1])
				}
				if r[0] < 0 || r[1] < 0 {
					if !errors.Is(e, syscall.EINVAL) {
						t.Fatalf("invalid range: %v", e)
					}
				} else {
					if e != nil {
						t.Fatal(e)
					}
					if r[0] < b.size {
						end := r[0] + min(r[1], b.size-r[0])
						clear(want[r[0]:end])
					}
				}
				if !bytes.Equal(b.data, want) {
					t.Fatal("range oracle mismatch")
				}
			})
		}
	}
	b := newMemoryBackend(0)
	if e := b.Discard(0, math.MaxInt64); e != nil {
		t.Fatal(e)
	}
}
func TestRamDiscardRangesContractConcurrent(t *testing.T) {
	b := newMemoryBackend(2 * shardSize)
	for i := range b.data {
		b.data[i] = 7
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 16; j++ {
				if e := b.Discard(int64(i*1024), 1024); e != nil {
					t.Error(e)
				}
			}
		}(i)
	}
	wg.Wait()
	if !bytes.Equal(b.data[:8192], make([]byte, 8192)) || !bytes.Equal(b.data[8192:], bytes.Repeat([]byte{7}, len(b.data)-8192)) {
		t.Fatal("parallel range oracle")
	}
}
