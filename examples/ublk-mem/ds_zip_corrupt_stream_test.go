package main

import (
	"bytes"
	"compress/flate"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
)

// TestDsZipCorruptStream pins the decoded-length contract of loadLocked: a
// chunk's flate stream must end at exactly chunkLen(idx) bytes. A stream that
// is too short, malformed, or decodes past that boundary must fail as a
// decompression error, report the same byte count a caller would see from a
// normal short read/write, leave the encoded chunk untouched, and leave the
// reader pool usable for the next valid chunk.
func TestDsZipCorruptStream(t *testing.T) {
	const finalLen = 37
	const size = zipChunkSize + finalLen

	encode := func(t *testing.T, src []byte) []byte {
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
	pattern := func(seed byte, n int) []byte {
		p := make([]byte, n)
		for i := range p {
			p[i] = seed + byte(i*13)
		}
		return p
	}
	install := func(t *testing.T, b *zipBackend, idx int, payload []byte) []byte {
		t.Helper()
		b.locks[idx].Lock()
		b.chunks[idx] = payload
		stored := bytes.Clone(payload)
		b.locks[idx].Unlock()
		return stored
	}
	chunkBytes := func(t *testing.T, b *zipBackend, idx int) []byte {
		t.Helper()
		b.locks[idx].RLock()
		defer b.locks[idx].RUnlock()
		return bytes.Clone(b.chunks[idx])
	}
	newBackend := func(t *testing.T) (*zipBackend, []byte, []byte) {
		t.Helper()
		b := newZipBackend(size)
		full := pattern(0x41, zipChunkSize)
		final := pattern(0x71, finalLen)
		install(t, b, 0, encode(t, full))
		install(t, b, 1, encode(t, final))
		return b, full, final
	}
	checkError := func(t *testing.T, gotN, wantN int, err error, idx int, wantIs error) {
		t.Helper()
		if gotN != wantN {
			t.Fatalf("operation returned n=%d, want %d before the error", gotN, wantN)
		}
		if err == nil {
			t.Fatal("operation succeeded, want a decompression error")
		}
		if want := fmt.Sprintf("chunk %d:", idx); !strings.Contains(err.Error(), want) {
			t.Fatalf("error = %q, want %q", err, want)
		}
		if !strings.Contains(err.Error(), "decompress:") {
			t.Fatalf("error = %q, want decompress: wrapper", err)
		}
		if wantIs != nil && !errors.Is(err, wantIs) {
			t.Fatalf("error = %v, want errors.Is(_, %v)", err, wantIs)
		}
	}
	checkUnchanged := func(t *testing.T, b *zipBackend, idx int, before []byte) {
		t.Helper()
		if got := chunkBytes(t, b, idx); !bytes.Equal(got, before) {
			t.Fatalf("chunk %d encoded bytes changed on failure: got %x, want %x", idx, got, before)
		}
	}

	t.Run("exact streams", func(t *testing.T) {
		b, full, final := newBackend(t)
		got := make([]byte, size)
		n, err := b.ReadAt(got, 0)
		if n != len(got) || err != nil {
			t.Fatalf("ReadAt = (%d, %v), want (%d, nil)", n, err, len(got))
		}
		if !bytes.Equal(got[:zipChunkSize], full) || !bytes.Equal(got[zipChunkSize:], final) {
			t.Fatal("exact flate streams did not decode to the injected data")
		}
	})

	t.Run("short full chunk", func(t *testing.T) {
		b, full, _ := newBackend(t)
		before := install(t, b, 0, encode(t, full[:zipChunkSize-1]))

		got := bytes.Repeat([]byte{0xCC}, 16)
		n, err := b.ReadAt(got, 0)
		checkError(t, n, 0, err, 0, io.ErrUnexpectedEOF)
		checkUnchanged(t, b, 0, before)

		// Repair through the same pool: the failed load returned its reader.
		install(t, b, 0, encode(t, full))
		got = bytes.Repeat([]byte{0xCC}, 16)
		n, err = b.ReadAt(got, 0)
		if n != len(got) || err != nil {
			t.Fatalf("valid read after short stream = (%d, %v), want (%d, nil)", n, err, len(got))
		}
		if !bytes.Equal(got, full[:16]) {
			t.Fatal("valid read after short stream returned the wrong bytes")
		}
	})

	t.Run("corrupt full chunk", func(t *testing.T) {
		b, full, _ := newBackend(t)
		before := install(t, b, 0, []byte{0x07})

		got := bytes.Repeat([]byte{0xCC}, 16)
		n, err := b.ReadAt(got, 0)
		checkError(t, n, 0, err, 0, nil)
		checkUnchanged(t, b, 0, before)

		install(t, b, 0, encode(t, full))
		n, err = b.ReadAt(got, 0)
		if n != len(got) || err != nil {
			t.Fatalf("valid read after corrupt stream = (%d, %v), want (%d, nil)", n, err, len(got))
		}
		if !bytes.Equal(got, full[:16]) {
			t.Fatal("valid read after corrupt stream returned the wrong bytes")
		}
	})

	t.Run("overlong full chunk", func(t *testing.T) {
		b, full, _ := newBackend(t)
		overlong := append(bytes.Clone(full), 0xEE)
		before := install(t, b, 0, encode(t, overlong))

		got := bytes.Repeat([]byte{0xCC}, 16)
		n, err := b.ReadAt(got, 0)
		checkError(t, n, 0, err, 0, io.ErrShortBuffer)
		checkUnchanged(t, b, 0, before)

		install(t, b, 0, encode(t, full))
		n, err = b.ReadAt(got, 0)
		if n != len(got) || err != nil {
			t.Fatalf("valid read after overlong stream = (%d, %v), want (%d, nil)", n, err, len(got))
		}
		if !bytes.Equal(got, full[:16]) {
			t.Fatal("valid read after overlong stream returned the wrong bytes")
		}
	})

	t.Run("short final chunk", func(t *testing.T) {
		b, full, final := newBackend(t)
		before := install(t, b, 1, encode(t, final[:finalLen-1]))

		// The read starts in chunk 0, so the count proves chunk 0's bytes were
		// returned before chunk 1's failure; the tail stays untouched.
		got := bytes.Repeat([]byte{0xCC}, 16)
		n, err := b.ReadAt(got, zipChunkSize-8)
		checkError(t, n, 8, err, 1, io.ErrUnexpectedEOF)
		if !bytes.Equal(got[:8], full[zipChunkSize-8:]) {
			t.Fatal("bytes before the failing final chunk were not returned")
		}
		if !bytes.Equal(got[8:], bytes.Repeat([]byte{0xCC}, 8)) {
			t.Fatal("bytes from the failing final chunk were copied")
		}
		checkUnchanged(t, b, 1, before)

		install(t, b, 1, encode(t, final))
		got = make([]byte, finalLen)
		n, err = b.ReadAt(got, zipChunkSize)
		if n != len(got) || err != nil {
			t.Fatalf("valid final-chunk read = (%d, %v), want (%d, nil)", n, err, len(got))
		}
		if !bytes.Equal(got, final) {
			t.Fatal("valid read after short final stream returned the wrong bytes")
		}
	})

	t.Run("overlong final chunk", func(t *testing.T) {
		b, full, final := newBackend(t)
		overlong := append(bytes.Clone(final), 0xEE)
		before := install(t, b, 1, encode(t, overlong))

		got := bytes.Repeat([]byte{0xCC}, 16)
		n, err := b.ReadAt(got, zipChunkSize-8)
		checkError(t, n, 8, err, 1, io.ErrShortBuffer)
		if !bytes.Equal(got[:8], full[zipChunkSize-8:]) {
			t.Fatal("bytes before the failing final chunk were not returned")
		}
		if !bytes.Equal(got[8:], bytes.Repeat([]byte{0xCC}, 8)) {
			t.Fatal("bytes from the failing final chunk were copied")
		}
		checkUnchanged(t, b, 1, before)

		install(t, b, 1, encode(t, final))
		got = make([]byte, 16)
		n, err = b.ReadAt(got, zipChunkSize-8)
		if n != len(got) || err != nil {
			t.Fatalf("valid boundary read = (%d, %v), want (%d, nil)", n, err, len(got))
		}
		want := append(bytes.Clone(full[zipChunkSize-8:]), final[:8]...)
		if !bytes.Equal(got, want) {
			t.Fatal("valid boundary read after overlong final stream returned the wrong bytes")
		}
	})

	t.Run("partial write short final chunk", func(t *testing.T) {
		b, full, final := newBackend(t)
		before := install(t, b, 1, encode(t, final[:finalLen-1]))

		data := pattern(0xA9, 16)
		n, err := b.WriteAt(data, zipChunkSize-8)
		checkError(t, n, 8, err, 1, io.ErrUnexpectedEOF)
		checkUnchanged(t, b, 1, before)

		// Chunk 0's partial update committed before chunk 1 failed.
		wantFull := bytes.Clone(full)
		copy(wantFull[zipChunkSize-8:], data[:8])
		gotFull := make([]byte, zipChunkSize)
		n, err = b.ReadAt(gotFull, 0)
		if n != len(gotFull) || err != nil {
			t.Fatalf("read chunk 0 after failed write = (%d, %v), want (%d, nil)", n, err, len(gotFull))
		}
		if !bytes.Equal(gotFull, wantFull) {
			t.Fatal("chunk 0 was not updated exactly up to the failing chunk")
		}

		// The failed update did not touch the final chunk.
		install(t, b, 1, encode(t, final))
		gotFinal := make([]byte, finalLen)
		n, err = b.ReadAt(gotFinal, zipChunkSize)
		if n != len(gotFinal) || err != nil {
			t.Fatalf("read repaired final chunk = (%d, %v), want (%d, nil)", n, err, len(gotFinal))
		}
		if !bytes.Equal(gotFinal, final) {
			t.Fatal("failed partial write changed the final chunk")
		}
	})

	t.Run("partial write overlong final chunk", func(t *testing.T) {
		b, _, final := newBackend(t)
		overlong := append(bytes.Clone(final), 0xEE)
		before := install(t, b, 1, encode(t, overlong))

		// A write wholly inside the corrupt chunk cannot commit any byte.
		data := pattern(0xB7, 8)
		n, err := b.WriteAt(data, zipChunkSize+5)
		checkError(t, n, 0, err, 1, io.ErrShortBuffer)
		checkUnchanged(t, b, 1, before)

		// Reuse the pool for a valid chunk and confirm the failed update left
		// the previous contents in place.
		install(t, b, 1, encode(t, final))
		got := make([]byte, finalLen)
		n, err = b.ReadAt(got, zipChunkSize)
		if n != len(got) || err != nil {
			t.Fatalf("read repaired final chunk = (%d, %v), want (%d, nil)", n, err, len(got))
		}
		if !bytes.Equal(got, final) {
			t.Fatal("failed partial write changed the final chunk")
		}
	})
}
