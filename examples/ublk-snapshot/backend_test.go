package main

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand"
	"os"
	"sync"
	"testing"
)

func mustClone(t *testing.T, parent *snapshotBackend, frozen bool) *snapshotBackend {
	t.Helper()
	child, err := parent.clone(frozen)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = child.Close() })
	return child
}

func mustWrite(t *testing.T, view *snapshotBackend, data []byte, offset int64) {
	t.Helper()
	if n, err := view.WriteAt(data, offset); err != nil || n != len(data) {
		t.Fatalf("write at %d: n=%d err=%v", offset, n, err)
	}
}

func checkRead(t *testing.T, view *snapshotBackend, expected []byte, offset, length int) {
	t.Helper()
	actual := make([]byte, length)
	if n, err := view.ReadAt(actual, int64(offset)); err != nil || n != length {
		t.Fatalf("read at %d: n=%d err=%v", offset, n, err)
	}
	if !bytes.Equal(actual, expected[offset:offset+length]) {
		t.Fatalf("byte-array mismatch at offset %d length %d", offset, length)
	}
}

func checkAccounting(t *testing.T, store *pageStore, views ...*snapshotBackend) {
	t.Helper()
	store.mu.Lock()
	defer store.mu.Unlock()
	expected := make(map[*page]int)
	live := 0
	for _, view := range views {
		if view.closed {
			continue
		}
		live++
		for _, payload := range view.pages {
			if payload != nil {
				expected[payload]++
			}
		}
	}
	if len(expected) != len(store.refs) || store.views != live {
		t.Fatalf("accounting: payloads %d want %d, views %d want %d",
			len(store.refs), len(expected), store.views, live)
	}
	for payload, count := range expected {
		if store.refs[payload] != count {
			t.Fatalf("reference count %d want %d", store.refs[payload], count)
		}
	}
}

func TestSnapshot_SeededFlatHistories(t *testing.T) {
	const seed = 20261017
	random := rand.New(rand.NewSource(seed))
	root := newDisk()
	base := make([]byte, diskSize)
	for index := 0; index < pageCount; index += 127 {
		data := make([]byte, pageSize)
		_, _ = random.Read(data)
		mustWrite(t, root, data, int64(index*pageSize))
		copy(base[index*pageSize:], data)
	}
	a := mustClone(t, root, true)
	_ = root.Close()
	b := mustClone(t, a, false)
	c := mustClone(t, a, false)
	bHistory, cHistory := bytes.Clone(base), bytes.Clone(base)
	mustWrite(t, b, []byte("B checkpoint"), pageSize-3)
	copy(bHistory[pageSize-3:], "B checkpoint")
	mustWrite(t, c, []byte("C checkpoint"), 2*pageSize-3)
	copy(cHistory[2*pageSize-3:], "C checkpoint")
	b1, c1 := mustClone(t, b, true), mustClone(t, c, true)
	views := []*snapshotBackend{a, b, c, b1, c1}
	// Each history owns a separate flat allocation, independent of page tables.
	histories := [][]byte{bytes.Clone(base), bHistory, cHistory, bytes.Clone(bHistory), bytes.Clone(cHistory)}
	counts := [3]int{}
	for operation := 0; operation < 10000; operation++ {
		// Every operation crosses at least one page boundary and stays in bounds.
		boundary := (1 + random.Intn(pageCount-3)) * pageSize
		prefix := 1 + random.Intn(255)
		offset := boundary - prefix
		length := prefix + 1 + random.Intn(2*pageSize)
		kind := operation % 3
		counts[kind]++
		target := 1 + random.Intn(2)
		switch kind {
		case 0:
			data := make([]byte, length)
			_, _ = random.Read(data)
			mustWrite(t, views[target], data, int64(offset))
			copy(histories[target][offset:], data)
		case 1:
			target = random.Intn(len(views))
			checkRead(t, views[target], histories[target], offset, length)
		case 2:
			if err := views[target].Discard(int64(offset), int64(length)); err != nil {
				t.Fatal(err)
			}
			clear(histories[target][offset : offset+length])
		}
		// Validate the touched region in ALL histories, including unaffected siblings.
		for index, view := range views {
			checkRead(t, view, histories[index], offset, length)
		}
		if operation%2500 == 0 {
			for index, view := range views {
				checkRead(t, view, histories[index], 0, diskSize)
			}
			checkAccounting(t, root.store, views...)
		}
	}
	for index, view := range views {
		checkRead(t, view, histories[index], 0, diskSize)
		actual, err := view.hash()
		expected := fmt.Sprintf("%x", sha256.Sum256(histories[index]))
		if err != nil || actual != expected {
			t.Fatalf("view %d hash=%s want=%s err=%v", index, actual, expected, err)
		}
		t.Logf("view=%d frozen=%t sha256=%s", index, view.frozen, actual)
	}
	checkAccounting(t, root.store, views...)
	for _, view := range views {
		_ = view.Close()
	}
	checkAccounting(t, root.store, views...)
	t.Logf("seed=%d operations=10000 cross-page writes=%d reads=%d discards=%d; five flat histories exact",
		seed, counts[0], counts[1], counts[2])
}

func TestSnapshot_IsolationAndReclamation(t *testing.T) {
	root := newDisk()
	mustWrite(t, root, bytes.Repeat([]byte{9}, 2*pageSize), 0)
	a := mustClone(t, root, true)
	_ = root.Close()
	b, c := mustClone(t, a, false), mustClone(t, a, false)
	if got := root.store.allocation(); got.DistinctPayloadBytes != 2*pageSize || got.SharedPages != 2 {
		t.Fatalf("initial sharing: %+v", got)
	}
	mustWrite(t, b, []byte{42, 43}, pageSize-1)
	baseline := bytes.Repeat([]byte{9}, 2*pageSize)
	checkRead(t, a, baseline, 0, len(baseline))
	checkRead(t, c, baseline, 0, len(baseline))
	if got := root.store.allocation(); got.DistinctPayloadBytes != 4*pageSize {
		t.Fatalf("two changed pages should split: %+v", got)
	}
	if err := b.Discard(0, 2*pageSize); err != nil {
		t.Fatal(err)
	}
	if got := root.store.allocation(); got.DistinctPayloadBytes != 2*pageSize {
		t.Fatalf("discard should reclaim private pages: %+v", got)
	}
	_ = a.Close()
	checkRead(t, c, baseline, 0, len(baseline)) // Fork outlives its parent.
	_ = c.Close()
	if got := root.store.allocation(); got.DistinctPayloadBytes != 0 || got.LiveViews != 1 {
		t.Fatalf("last reference drop: %+v", got)
	}
	_ = b.Close()
	_ = b.Close()
	if got := root.store.allocation(); got.LogicalBytes != 0 || got.ReclaimedPages != 4 {
		t.Fatalf("all closed: %+v", got)
	}
	t.Log("B cannot modify A/C; parent drop preserves children; discard and close release all 4 payloads")
}

func TestSnapshot_ConcurrentReadsWritesAndDrops(t *testing.T) {
	root := newDisk()
	mustWrite(t, root, bytes.Repeat([]byte{1}, 4*pageSize), 0)
	a := mustClone(t, root, true)
	b, c := mustClone(t, a, false), mustClone(t, a, false)
	mustWrite(t, b, []byte("before B"), pageSize-2)
	mustWrite(t, c, []byte("before C"), 2*pageSize-2)
	b1, c1 := mustClone(t, b, true), mustClone(t, c, true)
	frozen := []*snapshotBackend{a, b1, c1}
	hashes := make([]string, len(frozen))
	for index, view := range frozen {
		var err error
		hashes[index], err = view.hash()
		if err != nil {
			t.Fatal(err)
		}
	}
	start := make(chan struct{})
	var workers sync.WaitGroup
	for index, view := range []*snapshotBackend{b, c} {
		workers.Go(func() {
			<-start
			random := rand.New(rand.NewSource(int64(index)))
			data := make([]byte, 2*pageSize+7)
			for iteration := 0; iteration < 500; iteration++ {
				offset := int64(random.Intn(diskSize - len(data)))
				_, _ = random.Read(data)
				if _, err := view.WriteAt(data, offset); err != nil {
					t.Error(err)
					return
				}
				if err := view.Discard(offset+3, pageSize); err != nil {
					t.Error(err)
					return
				}
			}
		})
		// Clone/drop races with writes to the same parent and other fork.
		workers.Go(func() {
			<-start
			for iteration := 0; iteration < 100; iteration++ {
				child, err := view.snapshot()
				if err != nil {
					t.Error(err)
					return
				}
				before, beforeErr := child.hash()
				after, afterErr := child.hash()
				if beforeErr != nil || afterErr != nil || before != after {
					t.Errorf("concurrently created snapshot changed: before=%v after=%v", beforeErr, afterErr)
				}
				_ = child.Close()
			}
		})
	}
	for index, view := range frozen {
		workers.Go(func() {
			<-start
			for iteration := 0; iteration < 12; iteration++ {
				actual, err := view.hash()
				if err != nil || actual != hashes[index] {
					t.Errorf("frozen hash changed: %s err=%v", actual, err)
				}
				buffer := make([]byte, pageSize+3)
				if _, err := view.ReadAt(buffer, pageSize-1); err != nil {
					t.Error(err)
				}
			}
		})
	}
	close(start)
	workers.Wait()
	views := []*snapshotBackend{root, a, b, c, b1, c1}
	checkAccounting(t, root.store, views...)
	for _, view := range views {
		_ = view.Close()
	}
	checkAccounting(t, root.store, views...)
	t.Log("three snapshot hashes stable during 1000 writes/discards and 200 concurrent snapshot/drop cycles")
}

func TestSnapshot_CloseRacesWithIOAndClone(t *testing.T) {
	root := newDisk()
	var workers sync.WaitGroup
	for worker := 0; worker < 6; worker++ {
		workers.Go(func() {
			for iteration := 0; iteration < 100; iteration++ {
				_, _ = root.WriteAt([]byte{1}, 0)
				_, _ = root.ReadAt(make([]byte, 1), 0)
				_ = root.Discard(0, 1)
				_ = root.Flush()
				if child, err := root.fork(); err == nil {
					_ = child.Close()
				} else if !errors.Is(err, os.ErrClosed) {
					t.Error(err)
				}
				_ = root.Close()
			}
		})
	}
	workers.Wait()
	checkAccounting(t, root.store, root)
}

func TestSnapshot_BoundsReadOnlyAndZeroes(t *testing.T) {
	root := newDisk()
	t.Cleanup(func() { _ = root.Close() })
	for _, test := range []struct{ offset, length int64 }{
		{-1, 1}, {0, -1}, {diskSize, 1}, {diskSize - 1, 2}, {1, math.MaxInt64}, {math.MaxInt64, 1},
	} {
		if err := root.Discard(test.offset, test.length); !errors.Is(err, errRange) {
			t.Errorf("discard %+v err=%v", test, err)
		}
	}
	for _, offset := range []int64{-1, diskSize, math.MaxInt64} {
		if n, err := root.WriteAt([]byte{1}, offset); n != 0 || !errors.Is(err, errRange) {
			t.Errorf("write %d n=%d err=%v", offset, n, err)
		}
	}
	mustWrite(t, root, []byte{9}, diskSize-1)
	if n, err := root.WriteAt([]byte{7, 8}, diskSize-1); n != 0 || !errors.Is(err, errRange) {
		t.Fatalf("overflow write n=%d err=%v", n, err)
	}
	buffer := make([]byte, 2)
	if n, err := root.ReadAt(buffer, diskSize-1); n != 1 || err != io.EOF || buffer[0] != 9 {
		t.Fatalf("short read n=%d err=%v bytes=%v", n, err, buffer)
	}
	if n, err := root.ReadAt(buffer, diskSize); n != 0 || err != io.EOF {
		t.Fatalf("EOF read n=%d err=%v", n, err)
	}
	for _, offset := range []int64{-1, math.MaxInt64} {
		if _, err := root.ReadAt(buffer, offset); !errors.Is(err, errRange) {
			t.Fatalf("invalid read %d err=%v", offset, err)
		}
	}
	mustWrite(t, root, nil, diskSize)
	if n, err := root.ReadAt(nil, diskSize); n != 0 || err != nil {
		t.Fatalf("empty read n=%d err=%v", n, err)
	}
	snapshot := mustClone(t, root, true)
	if _, err := snapshot.WriteAt(nil, 0); !errors.Is(err, errFrozen) {
		t.Fatalf("snapshot write err=%v", err)
	}
	if err := snapshot.Discard(0, 0); !errors.Is(err, errFrozen) {
		t.Fatalf("snapshot discard err=%v", err)
	}
	if err := snapshot.WriteZeroes(0, 1); !errors.Is(err, errFrozen) {
		t.Fatalf("snapshot zero err=%v", err)
	}
	data := bytes.Repeat([]byte{3}, 2*pageSize)
	mustWrite(t, root, data, 0)
	data[0] = 4 // The backend must not retain the caller's buffer.
	if err := root.WriteZeroes(pageSize-1, 2); err != nil {
		t.Fatal(err)
	}
	expected := bytes.Repeat([]byte{3}, 2*pageSize)
	clear(expected[pageSize-1 : pageSize+1])
	checkRead(t, root, expected, 0, len(expected))
	_ = root.Close()
	if _, err := root.ReadAt(buffer, 0); !errors.Is(err, os.ErrClosed) {
		t.Fatal(err)
	}
	if _, err := root.WriteAt(buffer, 0); !errors.Is(err, os.ErrClosed) {
		t.Fatal(err)
	}
	if err := root.Discard(0, 1); !errors.Is(err, os.ErrClosed) {
		t.Fatal(err)
	}
	if err := root.Flush(); !errors.Is(err, os.ErrClosed) {
		t.Fatal(err)
	}
	if _, err := root.snapshot(); !errors.Is(err, os.ErrClosed) {
		t.Fatal(err)
	}
}
