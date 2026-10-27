package uapi

import (
	"bytes"
	"testing"
)

func TestUapiMarshalTypesContract(t *testing.T) {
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
			buf := bytes.Repeat([]byte{0xa5}, 256)
			before := bytes.Clone(buf)
			if n, e := MarshalInto(v, buf); n != 0 || e != ErrInvalidType {
				t.Fatalf("invalid argument %T: n=%d err=%v", v, n, e)
			}
			if !bytes.Equal(buf, before) {
				t.Fatal("invalid argument modified wire bytes")
			}
		})
	}
	type TestUapiMarshalTypesContractPlain struct {
		A uint64
		B [2]uint32
	}
	want := TestUapiMarshalTypesContractPlain{0x102030405060708, [2]uint32{17, 29}}
	buf := bytes.Repeat([]byte{0xa5}, 32)
	n, e := MarshalInto(&want, buf)
	if e != nil || n != 16 || !bytes.Equal(buf[16:], bytes.Repeat([]byte{0xa5}, 16)) {
		t.Fatal(n, e)
	}
	if !bytes.Equal(buf[:16], Marshal(&want)) {
		t.Fatal("valid fallback changed wire bytes")
	}
	for i := 0; i < 16; i++ {
		short := bytes.Repeat([]byte{0xcc}, i)
		if n, e := MarshalInto(&want, short); n != 0 || e != ErrBufferTooSmall || !bytes.Equal(short, bytes.Repeat([]byte{0xcc}, i)) {
			t.Fatal("short fallback mutation")
		}
	}
	for _, v := range []any{&UblksrvCtrlCmd{}, &UblksrvIOCmd{}, &UblkParams{}, &UblksrvCtrlDevInfo{}} {
		b := Marshal(v)
		if n, e := MarshalInto(v, make([]byte, len(b))); n != len(b) || e != nil {
			t.Fatal("typed fast path", n, e)
		}
	}
}
