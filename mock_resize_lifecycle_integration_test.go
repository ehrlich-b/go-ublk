package ublk_test

import (
	"bytes"
	ublk "github.com/ehrlich-b/go-ublk"
	"testing"
)

func TestMockResizeLifecycleContractConsumer(t *testing.T) {
	b := ublk.NewMockBackend(0)
	defer b.Close()
	want := []byte{}
	for _, n := range []int64{32, 5, 20, 1, 40, 0, 8} {
		next := make([]byte, n)
		copy(next, want)
		want = next
		if e := b.Resize(n); e != nil {
			t.Fatal(e)
		}
		got := make([]byte, n)
		if k, e := b.ReadAt(got, 0); k != len(got) || e != nil || !bytes.Equal(got, want) {
			t.Fatal("consumer resize mismatch")
		}
		if n > 0 {
			want[n-1] = 77
			if k, e := b.WriteAt([]byte{77}, n-1); k != 1 || e != nil {
				t.Fatal(k, e)
			}
		}
	}
}
