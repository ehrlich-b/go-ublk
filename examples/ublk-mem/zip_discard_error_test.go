package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestZipDiscardCorruptChunkRecovery(t *testing.T) {
	const corrupt = 0x07

	installCorrupt := func(t *testing.T, b *zipBackend, idx int) {
		t.Helper()
		b.locks[idx].Lock()
		b.chunks[idx] = []byte{corrupt}
		b.locks[idx].Unlock()
	}
	chunkBytes := func(t *testing.T, b *zipBackend, idx int) []byte {
		t.Helper()
		b.locks[idx].RLock()
		defer b.locks[idx].RUnlock()
		return append([]byte(nil), b.chunks[idx]...)
	}

	t.Run("cross-chunk partial discard is non-atomic", func(t *testing.T) {
		b := newZipBackend(int64(2 * zipChunkSize))
		seed := make([]byte, zipChunkSize)
		for i := range seed {
			seed[i] = byte(i*7 + 1)
		}
		if n, err := b.WriteAt(seed, 0); err != nil || n != len(seed) {
			t.Fatalf("seed chunk 0: (%d,%v)", n, err)
		}
		installCorrupt(t, b, 1)
		corruptBefore := chunkBytes(t, b, 1)

		err := b.Discard(int64(zipChunkSize-8), 16)
		if err == nil {
			t.Fatal("Discard across corrupt chunk succeeded, want error")
		}
		if !strings.Contains(err.Error(), "chunk 1:") {
			t.Fatalf("Discard error = %q, want chunk 1:", err)
		}
		if !strings.Contains(err.Error(), "decompress:") {
			t.Fatalf("Discard error = %q, want decompress:", err)
		}

		got := make([]byte, zipChunkSize)
		if n, err := b.ReadAt(got, 0); err != nil || n != len(got) {
			t.Fatalf("read chunk 0: (%d,%v)", n, err)
		}
		if !bytes.Equal(got[:zipChunkSize-8], seed[:zipChunkSize-8]) {
			t.Fatal("Discard cleared bytes before the requested range in chunk 0")
		}
		if !bytes.Equal(got[zipChunkSize-8:], make([]byte, 8)) {
			t.Fatalf("tail of chunk 0 = % x, want eight zero bytes", got[zipChunkSize-8:])
		}
		if !bytes.Equal(chunkBytes(t, b, 1), corruptBefore) {
			t.Fatalf("chunk 1 encoded bytes changed: got % x, want % x",
				chunkBytes(t, b, 1), corruptBefore)
		}
	})

	t.Run("partial discard inside corrupt chunk fails without replacing it", func(t *testing.T) {
		b := newZipBackend(int64(2 * zipChunkSize))
		installCorrupt(t, b, 1)
		before := chunkBytes(t, b, 1)

		err := b.Discard(int64(zipChunkSize+8), 16)
		if err == nil {
			t.Fatal("partial Discard of corrupt chunk succeeded, want error")
		}
		if !strings.Contains(err.Error(), "chunk 1:") || !strings.Contains(err.Error(), "decompress:") {
			t.Fatalf("Discard error = %q, want chunk 1: decompress:", err)
		}
		if !bytes.Equal(chunkBytes(t, b, 1), before) {
			t.Fatalf("chunk 1 encoded bytes changed: got % x, want % x",
				chunkBytes(t, b, 1), before)
		}
	})

	t.Run("full-chunk discard reclaims corrupt chunk", func(t *testing.T) {
		b := newZipBackend(int64(2 * zipChunkSize))
		installCorrupt(t, b, 1)

		if err := b.Discard(int64(zipChunkSize), zipChunkSize); err != nil {
			t.Fatalf("full-chunk Discard: %v", err)
		}

		b.locks[1].RLock()
		reclaimed := b.chunks[1] == nil
		b.locks[1].RUnlock()
		if !reclaimed {
			t.Fatalf("chunk 1 = % x, want nil after full-chunk discard", chunkBytes(t, b, 1))
		}

		got := make([]byte, zipChunkSize)
		if n, err := b.ReadAt(got, int64(zipChunkSize)); err != nil || n != len(got) {
			t.Fatalf("read chunk 1: (%d,%v)", n, err)
		}
		if !bytes.Equal(got, make([]byte, zipChunkSize)) {
			t.Fatal("reclaimed chunk 1 did not read as zeros")
		}
	})

	t.Run("valid partial discard preserves both edges", func(t *testing.T) {
		b := newZipBackend(int64(2 * zipChunkSize))
		seed := make([]byte, 2*zipChunkSize)
		for i := range seed {
			seed[i] = byte(i*13 + 3)
		}
		if n, err := b.WriteAt(seed, 0); err != nil || n != len(seed) {
			t.Fatalf("seed backend: (%d,%v)", n, err)
		}

		const off, length = 1000, 500
		if err := b.Discard(off, length); err != nil {
			t.Fatalf("partial Discard: %v", err)
		}

		got := make([]byte, 2*zipChunkSize)
		if n, err := b.ReadAt(got, 0); err != nil || n != len(got) {
			t.Fatalf("read backend: (%d,%v)", n, err)
		}
		if !bytes.Equal(got[:off], seed[:off]) {
			t.Fatal("bytes before partial discard changed")
		}
		if !bytes.Equal(got[off:off+length], make([]byte, length)) {
			t.Fatalf("discarded range = % x, want zeros", got[off:off+length])
		}
		if !bytes.Equal(got[off+length:], seed[off+length:]) {
			t.Fatal("bytes after partial discard changed")
		}
	})
}
