package ublk

import (
	"bytes"
	"errors"
	"sync"
	"testing"
)

func TestMockResizeLifecycleContract(t *testing.T) {
	b := NewMockBackend(8)
	copy(b.data, []byte{1, 2, 3, 4, 5, 6, 7, 8})
	for _, size := range []int64{12, 4, 9, 0, 5} {
		old := bytes.Clone(b.data)
		if e := b.Resize(size); e != nil {
			t.Fatal(e)
		}
		want := make([]byte, size)
		copy(want, old)
		if b.Size() != size || !bytes.Equal(b.data, want) {
			t.Fatal("resize oracle")
		}
	}
	if e := b.Resize(-1); !errors.Is(e, ErrInvalidParameters) {
		t.Fatal(e)
	}
	_ = b.Close()
	size := b.Size()
	for _, n := range []int64{-1, 0, 1, 64} {
		if e := b.Resize(n); !errors.Is(e, ErrDeviceNotFound) {
			t.Fatalf("closed Resize(%d)=%v", n, e)
		}
		if b.Size() != size || b.data != nil || !b.IsClosed() {
			t.Fatal("closed resize mutated state")
		}
	}
}
func TestMockResizeLifecycleContractCloseRace(t *testing.T) {
	for i := 0; i < 64; i++ {
		b := NewMockBackend(32)
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); <-start; _ = b.Resize(64) }()
		go func() { defer wg.Done(); <-start; _ = b.Close() }()
		close(start)
		wg.Wait()
		if !b.IsClosed() || b.data != nil {
			t.Fatal("resize resurrected storage")
		}
		if e := b.Resize(1); !errors.Is(e, ErrDeviceNotFound) {
			t.Fatal(e)
		}
	}
}
