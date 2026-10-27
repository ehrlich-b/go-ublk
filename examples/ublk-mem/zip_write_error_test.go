package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestZipWriteCorruptChunkRecovery(t *testing.T) {
	setup := func(t *testing.T) (*zipBackend, []byte, []byte) {
		t.Helper()
		b := newZipBackend(2 * zipChunkSize)
		control := bytes.Repeat([]byte{0x42}, zipChunkSize)
		if n, err := b.WriteAt(control, 0); n != len(control) || err != nil {
			t.Fatalf("seed first chunk: (%d, %v)", n, err)
		}
		b.chunks[1] = []byte{0x07}
		return b, control, bytes.Clone(b.chunks[1])
	}
	checkFirst := func(t *testing.T, b *zipBackend, want []byte) {
		t.Helper()
		got := make([]byte, zipChunkSize)
		if n, err := b.ReadAt(got, 0); n != len(got) || err != nil {
			t.Fatalf("read first chunk: (%d, %v)", n, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatal("first chunk differs from expected contents")
		}
	}
	checkError := func(t *testing.T, n, want int, err error) {
		t.Helper()
		if n != want || err == nil || !strings.Contains(err.Error(), "chunk 1:") || !strings.Contains(err.Error(), "decompress:") {
			t.Fatalf("WriteAt = (%d, %v), want (%d, chunk 1 decompression error)", n, err, want)
		}
	}

	t.Run("cross chunk partial failure", func(t *testing.T) {
		b, control, corrupt := setup(t)
		data := []byte("0123456789abcdef")
		n, err := b.WriteAt(data, zipChunkSize-8)
		checkError(t, n, 8, err)
		copy(control[zipChunkSize-8:], data[:8])
		checkFirst(t, b, control)
		if !bytes.Equal(b.chunks[1], corrupt) {
			t.Fatalf("corrupt encoded chunk changed: %x, want %x", b.chunks[1], corrupt)
		}
	})

	t.Run("partial corrupt chunk", func(t *testing.T) {
		b, control, corrupt := setup(t)
		n, err := b.WriteAt([]byte("partial write"), zipChunkSize+17)
		checkError(t, n, 0, err)
		if !bytes.Equal(b.chunks[1], corrupt) {
			t.Fatalf("corrupt encoded chunk changed: %x, want %x", b.chunks[1], corrupt)
		}
		checkFirst(t, b, control)
	})

	t.Run("full corrupt chunk overwrite", func(t *testing.T) {
		b, control, _ := setup(t)
		data := bytes.Repeat([]byte{0xa5}, zipChunkSize)
		if n, err := b.WriteAt(data, zipChunkSize); n != len(data) || err != nil {
			t.Fatalf("full overwrite: (%d, %v), want (%d, nil)", n, err, len(data))
		}
		got := make([]byte, zipChunkSize)
		if n, err := b.ReadAt(got, zipChunkSize); n != len(got) || err != nil {
			t.Fatalf("read recovered chunk: (%d, %v)", n, err)
		}
		if !bytes.Equal(got, data) {
			t.Fatal("recovered chunk differs from overwrite")
		}
		checkFirst(t, b, control)
	})
}
