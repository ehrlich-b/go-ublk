package main

import (
	"bytes"
	"encoding/hex"
	"testing"
)

func TestComparePageTailPreview(t *testing.T) {
	root := newDisk()
	t.Cleanup(func() { _ = root.Close() })
	fork, err := root.fork()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fork.Close() })
	if n, err := fork.WriteAt([]byte{0xa5, 0x5a}, pageSize-1); err != nil || n != 2 {
		t.Fatalf("write boundary: n=%d err=%v", n, err)
	}

	root.store.mu.Lock()
	diff := compareLocked(namedView{"root", root}, namedView{"fork", fork})
	equal := compareLocked(namedView{"root", root}, namedView{"root", root})
	root.store.mu.Unlock()

	if diff.ChangedBlocks != 2 || len(diff.Blocks) != 2 {
		t.Fatalf("changed blocks: %+v", diff)
	}
	for i, want := range []struct {
		index, first, offset, size int
		changed                    byte
	}{
		{0, pageSize - 1, pageSize - 16, 16, 0xa5},
		{1, 0, 0, 32, 0x5a},
	} {
		block := diff.Blocks[i]
		if block.Index != want.index || block.ChangedBytes != 1 || block.FirstByte != want.first || block.PreviewOffset != want.offset {
			t.Errorf("block %d metadata: %+v", i, block)
		}
		left, err := hex.DecodeString(block.LeftHex)
		if err != nil {
			t.Fatalf("block %d left hex: %v", i, err)
		}
		right, err := hex.DecodeString(block.RightHex)
		if err != nil {
			t.Fatalf("block %d right hex: %v", i, err)
		}
		wantLeft := make([]byte, want.size)
		wantRight := make([]byte, want.size)
		wantRight[want.first-want.offset] = want.changed
		if !bytes.Equal(left, wantLeft) || !bytes.Equal(right, wantRight) {
			t.Errorf("block %d previews: left=%x right=%x; want left=%x right=%x", i, left, right, wantLeft, wantRight)
		}
	}
	if equal.ChangedBlocks != 0 || equal.Blocks == nil || len(equal.Blocks) != 0 {
		t.Errorf("equal views: %+v", equal)
	}
}
