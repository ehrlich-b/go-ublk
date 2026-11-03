package main

import (
	"encoding/json"
	"fmt"
	"os"
	"testing"
)

type memoryReference struct {
	Step         string `json:"step"`
	LogicalBytes int64  `json:"logical_bytes"`
	Distinct     int    `json:"distinct_allocated_page_payload_bytes"`
	Referenced   int    `json:"referenced_page_payload_bytes"`
	Shared       int    `json:"shared_pages"`
	Views        int    `json:"live_views"`
}

func checkMemoryReference(want memoryReference, got allocation) error {
	if want.LogicalBytes != got.LogicalBytes || want.Distinct != got.DistinctPayloadBytes || want.Referenced != got.ReferencedPayloadBytes || want.Shared != got.SharedPages || want.Views != got.LiveViews {
		return fmt.Errorf("%s: expected logical=%d distinct=%d referenced=%d shared=%d views=%d; actual logical=%d distinct=%d referenced=%d shared=%d views=%d", want.Step, want.LogicalBytes, want.Distinct, want.Referenced, want.Shared, want.Views, got.LogicalBytes, got.DistinctPayloadBytes, got.ReferencedPayloadBytes, got.SharedPages, got.LiveViews)
	}
	return nil
}

func TestMemoryReference(t *testing.T) {
	data, err := os.ReadFile("testdata/memory-reference.json")
	if err != nil {
		t.Fatal(err)
	}
	var rows []memoryReference
	if err := json.Unmarshal(data, &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 4 {
		t.Fatalf("expected four reference rows, got %d", len(rows))
	}
	root := newDisk()
	t.Cleanup(func() { _ = root.Close() })
	mustWrite(t, root, []byte{1}, 0)
	frozen, err := root.snapshot()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = frozen.Close() })
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	check := func(i int) {
		t.Helper()
		got := root.store.allocation()
		if err := checkMemoryReference(rows[i], got); err != nil {
			t.Fatal(err)
		}
		t.Logf("%s: expected = actual: logical=%d distinct=%d referenced=%d shared=%d views=%d", rows[i].Step, got.LogicalBytes, got.DistinctPayloadBytes, got.ReferencedPayloadBytes, got.SharedPages, got.LiveViews)
	}
	check(0)
	negativeData, err := os.ReadFile("testdata/memory-reference-negative.json")
	if err != nil {
		t.Fatal(err)
	}
	var negative memoryReference
	if err := json.Unmarshal(negativeData, &negative); err != nil {
		t.Fatal(err)
	}
	if err := checkMemoryReference(negative, root.store.allocation()); err == nil {
		t.Fatal("negative fixture incorrectly accepted logical bytes as payload")
	} else {
		t.Logf("negative fixture rejected as expected: %v", err)
	}
	fork, err := frozen.fork()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fork.Close() })
	check(1)
	mustWrite(t, fork, []byte{2}, 0)
	check(2)
	if err := frozen.Close(); err != nil {
		t.Fatal(err)
	}
	check(3)
}
