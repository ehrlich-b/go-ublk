package ublk

import (
	"bytes"
	"errors"
	"math"
	"testing"
)

func TestMockIoRangesContract(t *testing.T) {
	for _, off := range []int64{-1, math.MinInt64} {
		for _, size := range []int{0, 4} {
			t.Run("invalid", func(t *testing.T) {
				b := NewMockBackend(32)
				p := bytes.Repeat([]byte{0xcc}, size)
				defer func() {
					if v := recover(); v != nil {
						t.Fatalf("mock negative I/O panic: %v", v)
					}
				}()
				if n, e := b.ReadAt(p, off); n != 0 || !errors.Is(e, ErrInvalidParameters) {
					t.Fatal(n, e)
				}
				if n, e := b.WriteAt(p, off); n != 0 || !errors.Is(e, ErrInvalidParameters) {
					t.Fatal(n, e)
				}
				if !bytes.Equal(b.data, make([]byte, 32)) || !bytes.Equal(p, bytes.Repeat([]byte{0xcc}, size)) {
					t.Fatal("mutated invalid call")
				}
				c := b.CallCounts()
				if c["read"] != 1 || c["write"] != 1 {
					t.Fatal(c)
				}
				_ = b.Close()
				if _, e := b.ReadAt(p, off); !errors.Is(e, ErrDeviceNotFound) {
					t.Fatal(e)
				}
				if _, e := b.WriteAt(p, off); !errors.Is(e, ErrDeviceNotFound) {
					t.Fatal(e)
				}
			})
		}
	}
	b := NewMockBackend(32)
	p := []byte{4, 5, 6, 7}
	if n, e := b.WriteAt(p, 30); n != 2 || e != nil {
		t.Fatal(n, e)
	}
	p[0] = 9
	got := bytes.Repeat([]byte{0xcc}, 4)
	if n, e := b.ReadAt(got, 30); n != 2 || e != nil || !bytes.Equal(got, []byte{4, 5, 0xcc, 0xcc}) {
		t.Fatal(n, e, got)
	}
}
