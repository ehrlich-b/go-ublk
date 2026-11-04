package uapi

import (
	"bytes"
	"encoding/hex"
	"reflect"
	"strings"
	"testing"
)

func TestByteOrderRefusal(t *testing.T) {
	requireLittleEndian(1)
	defer func() {
		r := recover()
		if r == nil || !strings.Contains(r.(string), "big-endian native layouts are unsupported") {
			t.Fatalf("unexpected refusal: %v", r)
		}
	}()
	requireLittleEndian(0)
}

func TestByteOrderHighBits(t *testing.T) {
	cases := []struct {
		name   string
		value  interface{}
		golden string
	}{
		{"control", &UblksrvCtrlCmd{DevID: 0x87654321, QueueID: 0xfedc, Len: 0x8001, Addr: 0x8877665544332211, Data: 0xffeeddccbbaa9988, DevPathLen: 0x8002, Pad: 0x8003, Reserved: 0x80000004}, "21436587dcfe018011223344556677888899aabbccddeeff0280038004000080"},
		{"io", &UblksrvIOCmd{QID: 0x8001, Tag: 0xfedc, Result: -2147483647, Addr: 0x8877665544332211}, "0180dcfe010000801122334455667788"},
		{"fallback", &UblksrvIODesc{OpFlags: 0x87654321, NrSectors: 0xfedcba98, StartSector: 0x8877665544332211, Addr: 0xffeeddccbbaa9988}, "2143658798badcfe11223344556677888899aabbccddeeff"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			want, err := hex.DecodeString(tc.golden)
			if err != nil {
				t.Fatal(err)
			}
			if got := Marshal(tc.value); !bytes.Equal(got, want) {
				t.Fatalf("Marshal = %x, want %x", got, want)
			}
			buf := make([]byte, len(want))
			n, err := MarshalInto(tc.value, buf)
			if err != nil || n != len(want) || !bytes.Equal(buf, want) {
				t.Fatalf("MarshalInto = %x, %d, %v; want %x", buf, n, err, want)
			}
			back := reflect.New(reflect.TypeOf(tc.value).Elem()).Interface()
			if err := Unmarshal(want, back); err != nil || !reflect.DeepEqual(back, tc.value) {
				t.Fatalf("Unmarshal = %+v, %v; want %+v", back, err, tc.value)
			}
		})
	}
}
