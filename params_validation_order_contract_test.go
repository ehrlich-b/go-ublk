package ublk

import (
	"math"
	"os"
	"reflect"
	"testing"
)

type TestParamsValidationOrderContractFile struct {
	*MockBackend
	fd   int
	base int64
}

func (b TestParamsValidationOrderContractFile) ZeroCopyFile() (int, int64) { return b.fd, b.base }
func TestParamsValidationOrderContract(t *testing.T) {
	for _, bs := range []int{0, -512, 3, 256} {
		t.Run("zoned-bs", func(t *testing.T) {
			p := DefaultParams(nil)
			p.Handler = HandlerFunc(func(*Request) {})
			p.Size = 8192
			p.EnableZoned = true
			p.Zoned.ZoneSize = 4096
			p.LogicalBlockSize = bs
			before := p
			before.Handler = nil
			defer func() {
				if v := recover(); v != nil {
					t.Fatalf("validation panicked: %v", v)
				}
			}()
			if e := validateParams(&p); e == nil {
				t.Fatal("accepted invalid zoned block size")
			}
			after := p
			after.Handler = nil
			if !reflect.DeepEqual(after, before) {
				t.Fatal("mutated params")
			}
		})
	}
	f, e := os.CreateTemp(t.TempDir(), "backing")
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	if e = f.Truncate(8192); e != nil {
		t.Fatal(e)
	}
	for _, tc := range []struct {
		base, size int64
		ok         bool
	}{{0, 8192, true}, {4096, 4096, true}, {4097, 4096, false}, {-1, 4096, false}, {math.MaxInt64, 4096, false}, {math.MaxInt64 - 1024, 4096, false}} {
		t.Run("file-geometry", func(t *testing.T) {
			b := TestParamsValidationOrderContractFile{NewMockBackend(tc.size), int(f.Fd()), tc.base}
			p := DefaultParams(b)
			p.EnableZeroCopy = true
			before := p
			err := validateParams(&p)
			if (err == nil) != tc.ok {
				t.Fatalf("base=%d size=%d err=%v", tc.base, tc.size, err)
			}
			if !reflect.DeepEqual(p, before) {
				t.Fatal("mutated params")
			}
		})
	}
	p := DefaultParams(nil)
	p.Handler = HandlerFunc(func(*Request) {})
	p.Size = 8192
	p.EnableZoned = true
	p.Zoned.ZoneSize = 4096
	if e := validateParams(&p); e != nil {
		t.Fatal("valid zoned control", e)
	}
	_ = f.Close()
	q := DefaultParams(TestParamsValidationOrderContractFile{NewMockBackend(4096), int(f.Fd()), 0})
	q.EnableZeroCopy = true
	if e := validateParams(&q); e == nil {
		t.Fatal("accepted closed fd")
	}
}
