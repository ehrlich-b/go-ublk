package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestZipReadCorruptSecondChunk(t *testing.T) {
	for _, tc := range []struct {
		name    string
		corrupt int
		wantN   int
	}{
		{name: "corrupt second chunk", corrupt: 1, wantN: 8},
		{name: "corrupt first chunk", corrupt: 0, wantN: 0},
		{name: "valid two chunks", corrupt: -1, wantN: 16},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newZipBackend(2 * zipChunkSize)
			data := bytes.Repeat([]byte{0x31, 0x42, 0x53, 0x64}, zipChunkSize/2)
			if n, err := b.WriteAt(data, 0); err != nil || n != len(data) {
				t.Fatalf("seed backend: WriteAt = (%d, %v), want (%d, nil)", n, err, len(data))
			}
			if tc.corrupt >= 0 {
				b.chunks[tc.corrupt] = []byte{0x07}
			}

			got := bytes.Repeat([]byte{0xCC}, 16)
			n, err := b.ReadAt(got, zipChunkSize-8)
			if n != tc.wantN {
				t.Errorf("ReadAt returned n=%d, want %d", n, tc.wantN)
			}
			if tc.corrupt >= 0 {
				prefix := "chunk 1:"
				if tc.corrupt == 0 {
					prefix = "chunk 0:"
				}
				if err == nil || !strings.Contains(err.Error(), prefix) || !strings.Contains(err.Error(), "decompress:") {
					t.Errorf("ReadAt error = %v, want %q and decompress: wrappers", err, prefix)
				}
			} else if err != nil {
				t.Errorf("ReadAt error = %v, want nil", err)
			}
			want := bytes.Repeat([]byte{0xCC}, 16)
			copy(want[:tc.wantN], data[zipChunkSize-8:zipChunkSize-8+tc.wantN])
			if !bytes.Equal(got, want) {
				t.Errorf("ReadAt buffer = % x, want % x", got, want)
			}
		})
	}
}
