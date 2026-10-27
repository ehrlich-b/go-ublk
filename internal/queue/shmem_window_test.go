package queue

import (
	"bytes"
	"testing"
)

func TestSharedMemoryWindowLifecycle(t *testing.T) {
	var s SharedMemory
	if got, ok := s.slice(0, 1); ok || got != nil {
		t.Fatal("empty table resolved a region")
	}
	region := []byte{10, 11, 12, 13, 14, 15, 16, 17}
	const base = uint64(65535) << 32
	s.Add(65535, region)
	got, ok := s.slice(base|2, 2)
	if !ok || len(got) != 2 || cap(got) != 2 || !bytes.Equal(got, []byte{12, 13}) {
		t.Fatalf("window=%v ok=%v len=%d cap=%d", got, ok, len(got), cap(got))
	}
	got[0] = 99
	if region[2] != 99 {
		t.Fatal("window does not alias region")
	}
	grown := append(got, 88)
	if grown[2] != 88 || region[4] != 14 {
		t.Fatal("append escaped window into neighbor")
	}
	if got, ok := s.slice(base|8, 0); !ok || len(got) != 0 || cap(got) != 0 {
		t.Fatalf("exact end zero window=%v %v", got, ok)
	}
	for _, r := range [][2]uint64{{base | 7, 2}, {base | 9, 0}, {uint64(123) << 32, 1}} {
		if got, ok := s.slice(r[0], int64(r[1])); ok || got != nil {
			t.Fatalf("invalid window %v resolved: %v", r, got)
		}
	}
	replacement := []byte{1, 2, 3, 4}
	s.Add(65535, replacement)
	if got, ok := s.slice(base|2, 2); !ok || !bytes.Equal(got, []byte{3, 4}) || &got[0] != &replacement[2] {
		t.Fatal("replacement not visible")
	}
	s.Remove(65535)
	s.Remove(65535)
	if got, ok := s.slice(base, 1); ok || got != nil {
		t.Fatal("removed region resolved")
	}
}
