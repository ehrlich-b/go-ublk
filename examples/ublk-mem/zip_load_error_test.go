package main

import (
	"bytes"
	"compress/flate"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestZipLoadTruncatedThenValid(t *testing.T) {
	encode := func(src []byte) []byte {
		t.Helper()
		var buf bytes.Buffer
		w, err := flate.NewWriter(&buf, zipLevel)
		if err != nil {
			t.Fatalf("create flate writer: %v", err)
		}
		if _, err := w.Write(src); err != nil {
			t.Fatalf("write flate payload: %v", err)
		}
		if err := w.Close(); err != nil {
			t.Fatalf("close flate writer: %v", err)
		}
		return buf.Bytes()
	}

	b := newZipBackend(zipChunkSize)
	b.chunks[0] = encode([]byte{1, 2, 3})
	dst := make([]byte, zipChunkSize)
	b.locks[0].RLock()
	err := b.loadLocked(0, dst)
	b.locks[0].RUnlock()
	if err == nil || !strings.Contains(err.Error(), "decompress:") || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("short chunk: got error %v, want decompress: wrapping io.ErrUnexpectedEOF", err)
	}

	want := bytes.Repeat([]byte{0xa5}, zipChunkSize)
	b.chunks[0] = encode(want)
	b.locks[0].RLock()
	err = b.loadLocked(0, dst)
	b.locks[0].RUnlock()
	if err != nil {
		t.Fatalf("valid chunk: %v", err)
	}
	if !bytes.Equal(dst, want) {
		t.Fatal("valid chunk did not decode to the original bytes")
	}

	b.chunks[0] = nil
	b.locks[0].RLock()
	err = b.loadLocked(0, dst)
	b.locks[0].RUnlock()
	if err != nil {
		t.Fatalf("hole: %v", err)
	}
	if !bytes.Equal(dst, make([]byte, zipChunkSize)) {
		t.Fatal("hole did not clear the prefilled buffer")
	}
}
