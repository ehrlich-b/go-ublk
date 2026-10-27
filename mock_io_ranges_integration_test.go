package ublk_test

import (
	"bytes"
	ublk "github.com/ehrlich-b/go-ublk"
	"sync"
	"testing"
)

func TestMockIoRangesContractConsumer(t *testing.T) {
	b := ublk.NewMockBackend(4096)
	defer b.Close()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			p := bytes.Repeat([]byte{byte(i + 1)}, 64)
			if n, e := b.WriteAt(p, int64(i*64)); n != 64 || e != nil {
				t.Error(n, e)
			}
		}(i)
	}
	wg.Wait()
	for i := 0; i < 8; i++ {
		p := make([]byte, 64)
		if n, e := b.ReadAt(p, int64(i*64)); n != 64 || e != nil || !bytes.Equal(p, bytes.Repeat([]byte{byte(i + 1)}, 64)) {
			t.Fatal("consumer oracle")
		}
	}
	c := b.CallCounts()
	if c["read"] != 8 || c["write"] != 8 {
		t.Fatal(c)
	}
	c["write"] = 999
	if b.CallCounts()["write"] != 8 {
		t.Fatal("counter alias")
	}
}
