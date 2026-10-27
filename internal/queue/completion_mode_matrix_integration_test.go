package queue

import (
	"math/rand"
	"syscall"
	"testing"
)

func TestCompletionModeMatrixContractAppend(t *testing.T) {
	rng := rand.New(rand.NewSource(1025))
	for i := 0; i < 256; i++ {
		sector := rng.Uint64()
		if i == 0 {
			sector = ^uint64(0)
		}
		r := &Request{e: &engine{}, Op: OpZoneAppend, Length: 4096, lba: 17}
		r.state.Store(reqDispatching)
		if i%2 == 0 {
			r.CompleteZoneAppend(sector, nil)
			if r.result != 4096 || r.lba != sector {
				t.Fatalf("append sector truncated: result=%d lba=%x want=%x", r.result, r.lba, sector)
			}
		} else {
			r.CompleteZoneAppend(sector, syscall.EROFS)
			if r.result != -int32(syscall.EROFS) || r.lba != 17 {
				t.Fatal("failed append changed sector")
			}
		}
		if r.state.Load() != reqDone {
			t.Fatal("append not done")
		}
	}
}
