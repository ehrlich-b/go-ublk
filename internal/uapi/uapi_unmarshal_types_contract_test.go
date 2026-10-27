package uapi

import (
	"bytes"
	"testing"
)

func TestUapiUnmarshalTypesContract(t *testing.T) {
	var nilCmd *UblksrvCtrlCmd
	var nilIO *UblksrvIOCmd
	var nilParams *UblkParams
	var nilInfo *UblksrvCtrlDevInfo
	var nilPlain *struct{ A uint64 }
	bad := []any{nil, nilCmd, nilIO, nilParams, nilInfo, nilPlain, 7, "x", []byte{1}, new(int), new(string), new([]byte), new(map[int]int), new(struct{ P *int }), new(struct{ A [2]string }), new(struct{ N struct{ B []byte } })}
	for _, v := range bad {
		t.Run("invalid", func(t *testing.T) {
			defer func() {
				if p := recover(); p != nil {
					t.Fatalf("invalid UAPI argument panicked: %v", p)
				}
			}()
			buf := make([]byte, 256)
			before := bytes.Clone(buf)
			if e := Unmarshal(buf, v); e != ErrInvalidType {
				t.Fatalf("invalid destination %T: %v", v, e)
			}
			if !bytes.Equal(buf, before) {
				t.Fatal("invalid argument modified wire bytes")
			}
		})
	}
	type TestUapiUnmarshalTypesContractPlain struct {
		A uint64
		B [2]uint32
	}
	want := TestUapiUnmarshalTypesContractPlain{0x102030405060708, [2]uint32{17, 29}}
	wire := Marshal(&want)
	var got TestUapiUnmarshalTypesContractPlain
	if e := Unmarshal(wire, &got); e != nil || got != want {
		t.Fatal(e, got)
	}
	for i := 0; i < len(wire); i++ {
		got = want
		if e := Unmarshal(wire[:i], &got); e != ErrInsufficientData || got != want {
			t.Fatal("short decode mutated destination")
		}
	}
	withTail := append(bytes.Clone(wire), 9, 9, 9)
	got = TestUapiUnmarshalTypesContractPlain{}
	if e := Unmarshal(withTail, &got); e != nil || got != want {
		t.Fatal("trailing bytes", e)
	}
	var refs struct{ P *int }
	sentinel := 77
	refs.P = &sentinel
	if e := Unmarshal(make([]byte, 8), &refs); e != ErrInvalidType || refs.P != &sentinel || sentinel != 77 {
		t.Fatal("pointer destination changed")
	}
	for _, v := range []any{&UblksrvCtrlCmd{}, &UblksrvIOCmd{}, &UblkParams{}, &UblksrvCtrlDevInfo{}} {
		b := Marshal(v)
		if e := Unmarshal(b, v); e != nil {
			t.Fatal("typed fast path", e)
		}
	}
}
