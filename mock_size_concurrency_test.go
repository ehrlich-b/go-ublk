package ublk

import (
	"bytes"
	"sync"
	"testing"
)

func TestMockSizeConcurrentResize(t *testing.T) {
	b := NewMockBackend(8)
	const iterations = 2000
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		<-start
		for i := 0; i < iterations; i++ {
			if err := b.Resize(int64(8 + i%2*8)); err != nil {
				t.Errorf("Resize: %v", err)
				return
			}
		}
	}()
	for i := 0; i < 2; i++ {
		go func() {
			defer wg.Done()
			<-start
			for j := 0; j < iterations; j++ {
				if got := b.Size(); got != 8 && got != 16 {
					t.Errorf("Size() = %d, want 8 or 16", got)
					return
				}
			}
		}()
	}
	close(start)
	wg.Wait()
	if got := b.Size(); got != 16 {
		t.Fatalf("final Size() = %d, want 16", got)
	}
}

func TestMockSizeResizeBehavior(t *testing.T) {
	b := NewMockBackend(4)
	if got := b.Size(); got != 4 {
		t.Fatalf("initial Size() = %d", got)
	}
	if n, err := b.WriteAt([]byte{1, 2, 3, 4}, 0); n != 4 || err != nil {
		t.Fatalf("WriteAt = %d, %v", n, err)
	}
	if err := b.Resize(8); err != nil {
		t.Fatal(err)
	}
	if got := b.Size(); got != 8 {
		t.Fatalf("grown Size() = %d", got)
	}
	if err := b.Discard(1, 2); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 8)
	if n, err := b.ReadAt(buf, 0); n != 8 || err != nil {
		t.Fatalf("ReadAt = %d, %v", n, err)
	}
	if want := []byte{1, 0, 0, 4, 0, 0, 0, 0}; !bytes.Equal(buf, want) {
		t.Fatalf("ReadAt = %v, want %v", buf, want)
	}
	if err := b.Resize(2); err != nil {
		t.Fatal(err)
	}
	if got := b.Size(); got != 2 {
		t.Fatalf("shrunk Size() = %d", got)
	}
	if err := b.Resize(-1); err != ErrInvalidParameters {
		t.Fatalf("negative Resize = %v", err)
	}
	if got := b.Size(); got != 2 {
		t.Fatalf("Size() after invalid resize = %d", got)
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	if got := b.Size(); got != 2 {
		t.Fatalf("Size() after Close = %d", got)
	}
	if _, err := b.ReadAt(buf, 0); err != ErrDeviceNotFound {
		t.Fatalf("closed ReadAt = %v", err)
	}
	if _, err := b.WriteAt(buf, 0); err != ErrDeviceNotFound {
		t.Fatalf("closed WriteAt = %v", err)
	}
	if err := b.Discard(0, 1); err != ErrDeviceNotFound {
		t.Fatalf("closed Discard = %v", err)
	}
}
