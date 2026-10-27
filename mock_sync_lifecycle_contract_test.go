package ublk

import (
	"errors"
	"math"
	"sync"
	"testing"
)

func TestMockSyncLifecycleContract(t *testing.T) {
	b := NewMockBackend(16)
	_ = b.Close()
	if e := b.Flush(); !errors.Is(e, ErrDeviceNotFound) {
		t.Fatalf("closed Flush=%v", e)
	}
	if e := b.Sync(); !errors.Is(e, ErrDeviceNotFound) {
		t.Fatalf("closed Sync=%v", e)
	}
	if e := b.SyncRange(-1, -1); !errors.Is(e, ErrDeviceNotFound) {
		t.Fatalf("closed SyncRange=%v", e)
	}
	if b.IsFlushed() || b.IsSynced() {
		t.Fatal("failed call marked success")
	}
	c := b.CallCounts()
	if c["flush"] != 1 || c["sync"] != 2 {
		t.Fatal(c)
	}
	b = NewMockBackend(16)
	for _, r := range [][2]int64{{-1, 1}, {0, -1}, {math.MinInt64, 0}} {
		if e := b.SyncRange(r[0], r[1]); !errors.Is(e, ErrInvalidParameters) {
			t.Fatal(e)
		}
	}
	if b.IsSynced() || b.CallCounts()["sync"] != 3 {
		t.Fatal("invalid sync bookkeeping")
	}
	for _, r := range [][2]int64{{0, 0}, {1, math.MaxInt64}, {math.MaxInt64, 1}} {
		if e := b.SyncRange(r[0], r[1]); e != nil {
			t.Fatal(e)
		}
	}
	if !b.IsSynced() {
		t.Fatal("successful sync missing flag")
	}
	b.Reset()
	if b.IsSynced() || b.IsFlushed() {
		t.Fatal("reset flags")
	}
	if e := b.Flush(); e != nil {
		t.Fatal(e)
	}
	if e := b.Sync(); e != nil {
		t.Fatal(e)
	}
	if !b.IsSynced() || !b.IsFlushed() {
		t.Fatal("success flags")
	}
}
func TestMockSyncLifecycleContractConcurrent(t *testing.T) {
	b := NewMockBackend(16)
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _ = b.Flush(); _ = b.Sync(); _ = b.SyncRange(0, 1) }()
	}
	wg.Wait()
	c := b.CallCounts()
	if c["flush"] != 16 || c["sync"] != 32 {
		t.Fatal(c)
	}
}
