package ublk

import (
	"bytes"
	"errors"
	"math"
	"sync"
	"testing"
)

func TestMockDiscardRangesContract(t *testing.T) {
	for _, zero := range []bool{false, true} {
		for _, r := range [][2]int64{{-1, 1}, {0, -1}, {math.MinInt64, 0}, {100, -1}, {3, math.MaxInt64}, {30, 20}, {0, 0}, {32, 10}} {
			t.Run("ranges", func(t *testing.T) {
				b := NewMockBackend(32)
				for i := range b.data {
					b.data[i] = 7
				}
				want := bytes.Clone(b.data)
				call := b.Discard
				if zero {
					call = b.WriteZeroes
				}
				defer func() {
					if v := recover(); v != nil {
						t.Fatalf("range panic: %v", v)
					}
				}()
				e := call(r[0], r[1])
				if r[0] < 0 || r[1] < 0 {
					if !errors.Is(e, ErrInvalidParameters) {
						t.Fatal(e)
					}
				} else {
					if e != nil {
						t.Fatal(e)
					}
					if r[0] < 32 {
						clear(want[r[0] : r[0]+min(r[1], 32-r[0])])
					}
				}
				if !bytes.Equal(b.data, want) {
					t.Fatal("discard oracle")
				}
				_ = b.Close()
				if e := call(r[0], r[1]); !errors.Is(e, ErrDeviceNotFound) {
					t.Fatalf("closed range: %v", e)
				}
			})
		}
	}
	b := NewMockBackend(0)
	if e := b.Discard(0, math.MaxInt64); e != nil {
		t.Fatal(e)
	}
}
func TestMockDiscardRangesContractConcurrent(t *testing.T) {
	b := NewMockBackend(8192)
	for i := range b.data {
		b.data[i] = 9
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if e := b.WriteZeroes(int64(i*512), 512); e != nil {
				t.Error(e)
			}
		}(i)
	}
	wg.Wait()
	if !bytes.Equal(b.data[:4096], make([]byte, 4096)) || !bytes.Equal(b.data[4096:], bytes.Repeat([]byte{9}, 4096)) {
		t.Fatal("concurrent oracle")
	}
}
