package main

import (
	"bytes"
	"encoding/json"
	"html/template"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"testing"
)

func TestDemo_ReceiptAndHTMLKnownBlocks(t *testing.T) {
	result, err := demo()
	if err != nil {
		t.Fatal(err)
	}
	want := [][]int{{7, 8, 128, 2048}, {1024, 1025, 2048}, {7, 8, 128, 1024, 1025, 2048}}
	if len(result.Comparisons) != len(want) || len(result.Views) != 5 {
		t.Fatalf("unexpected receipt shape: %+v", result)
	}
	for index, diff := range result.Comparisons {
		got := []int{}
		for _, block := range diff.Blocks {
			got = append(got, block.Index)
			if block.ChangedBytes < 1 || block.FirstByte < 0 || block.FirstByte >= pageSize {
				t.Fatalf("invalid diff block: %+v", block)
			}
		}
		if !reflect.DeepEqual(got, want[index]) || diff.ChangedBlocks != len(want[index]) {
			t.Fatalf("pair %d blocks=%v count=%d want=%v", index, got, diff.ChangedBlocks, want[index])
		}
	}
	if result.Allocation.LogicalBytes != 5*diskSize || result.Allocation.DistinctPayloadBytes != 10*pageSize ||
		result.Allocation.ReferencedPayloadBytes != 26*pageSize || result.Allocation.SharedPages != 10 {
		t.Fatalf("live payload accounting: %+v", result.Allocation)
	}
	if result.AfterFrozenDrop.DistinctPayloadBytes != 10*pageSize || result.AfterFrozenDrop.LiveViews != 2 ||
		result.AfterClose.DistinctPayloadBytes != 0 || result.AfterClose.ReferencedPayloadBytes != 0 ||
		result.AfterClose.LiveViews != 0 || result.AfterClose.LogicalBytes != 0 {
		t.Fatalf("drop accounting: %+v / %+v", result.AfterFrozenDrop, result.AfterClose)
	}
	if !result.Views[0].Frozen || result.Views[1].Frozen || result.Views[2].Frozen ||
		!result.Views[3].Frozen || !result.Views[4].Frozen ||
		result.Views[1].SHA256 != result.Views[3].SHA256 || result.Views[2].SHA256 != result.Views[4].SHA256 {
		t.Fatal("expected three frozen views, two writable forks and identical checkpoint hashes")
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	var decoded receipt
	if err := json.Unmarshal(encoded, &decoded); err != nil || !reflect.DeepEqual(decoded, result) {
		t.Fatalf("JSON round-trip err=%v", err)
	}
	page, err := template.New("diff").Parse(diffTemplate)
	if err != nil {
		t.Fatal(err)
	}
	var html bytes.Buffer
	if err := page.Execute(&html, decoded); err != nil {
		t.Fatal(err)
	}
	matches := regexp.MustCompile(`data-block="([0-9]+)"`).FindAllStringSubmatch(html.String(), -1)
	gotBlocks := []int{}
	for _, match := range matches {
		index, err := strconv.Atoi(match[1])
		if err != nil {
			t.Fatal(err)
		}
		gotBlocks = append(gotBlocks, index)
	}
	wantBlocks := append([]int(nil), want[0]...)
	wantBlocks = append(wantBlocks, want[1]...)
	wantBlocks = append(wantBlocks, want[2]...)
	if !reflect.DeepEqual(gotBlocks, wantBlocks) {
		t.Fatalf("HTML includes blocks %v want exactly %v", gotBlocks, wantBlocks)
	}
	t.Logf("exact changed-block lists=%v; logical=%d distinct=%d shared=%d; after close=0",
		want, result.Allocation.LogicalBytes, result.Allocation.DistinctPayloadBytes, result.Allocation.SharedPages)
}

func TestDiff_ContentEqualityAndRevert(t *testing.T) {
	a := newDisk()
	t.Cleanup(func() { _ = a.Close() })
	b, c := mustClone(t, a, false), mustClone(t, a, false)
	data := bytes.Repeat([]byte{7}, pageSize)
	mustWrite(t, b, data, 3*pageSize)
	mustWrite(t, c, data, 3*pageSize)
	result, err := capture([]namedView{{"A", a}, {"B", b}, {"C", c}})
	if err != nil || result.Comparisons[2].ChangedBlocks != 0 {
		t.Fatalf("equal bytes in distinct payloads should have no diff: %+v err=%v", result, err)
	}
	before := a.store.allocation()
	mustWrite(t, b, data, 3*pageSize)
	if got := a.store.allocation(); got != before {
		t.Fatalf("no-op write changed allocation: %+v -> %+v", before, got)
	}
	if err := b.Discard(3*pageSize, pageSize); err != nil {
		t.Fatal(err)
	}
	result, err = capture([]namedView{{"A", a}, {"B", b}, {"C", c}})
	if err != nil || result.Comparisons[0].ChangedBlocks != 0 {
		t.Fatalf("reverted page should disappear from diff: %+v err=%v", result, err)
	}
}

func TestDemo_WritesStandaloneArtifacts(t *testing.T) {
	output := t.TempDir()
	if err := run(output); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"receipt.json", "diff.html"} {
		data, err := os.ReadFile(filepath.Join(output, name))
		if err != nil || len(data) == 0 {
			t.Fatalf("artifact %s length=%d err=%v", name, len(data), err)
		}
	}
	blocker := filepath.Join(output, "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run(blocker); err == nil {
		t.Fatal("output path error should propagate")
	}
}
