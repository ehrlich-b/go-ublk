package uapi

import (
	"bytes"
	"testing"
)

// TestDsMarshalInputLayout verifies that Marshal refuses inputs whose layout is
// not a fixed-width, pointer-free struct, and that accepted inputs still use
// the little-endian wire layout.
func TestDsMarshalInputLayout(t *testing.T) {
	type pointerField struct {
		Value *uint32
	}
	type stringField struct {
		Value string
	}
	type sliceField struct {
		Value []byte
	}
	type mapField struct {
		Value map[uint32]uint32
	}
	type nestedSliceField struct {
		Value [2]struct{ Data []byte }
	}

	var (
		nilCtrlCmd *UblksrvCtrlCmd
		nilIOCmd   *UblksrvIOCmd
		nilParams  *UblkParams
		nilDevInfo *UblksrvCtrlDevInfo
		nilPlain   *struct{ Value uint32 }
	)

	invalid := []struct {
		name string
		in   interface{}
	}{
		{"nil interface", nil},
		{"typed nil CtrlCmd", nilCtrlCmd},
		{"typed nil IOCmd", nilIOCmd},
		{"typed nil Params", nilParams},
		{"typed nil CtrlDevInfo", nilDevInfo},
		{"typed nil plain struct", nilPlain},
		{"nonpointer struct", struct{ Value uint32 }{}},
		{"nonpointer integer", uint32(7)},
		{"nonpointer string", "fixed"},
		{"nonpointer slice", []byte{1, 2, 3}},
		{"nonpointer map", map[uint32]uint32{1: 2}},
		{"pointer to signed integer", new(int64)},
		{"pointer to unsigned integer", new(uint32)},
		{"pointer to string", new(string)},
		{"pointer to slice", new([]byte)},
		{"pointer to map", new(map[uint32]uint32)},
		{"pointer field", &pointerField{}},
		{"string field", &stringField{}},
		{"slice field", &sliceField{}},
		{"map field", &mapField{}},
		{"nested slice field", &nestedSliceField{}},
		{"array of strings", &struct{ Value [2]string }{}},
	}

	for _, tt := range invalid {
		t.Run(tt.name, func(t *testing.T) {
			defer func() {
				if p := recover(); p != nil {
					t.Fatalf("Marshal(%T) panicked: %v", tt.in, p)
				}
			}()
			if got := Marshal(tt.in); got != nil {
				t.Fatalf("Marshal(%T) = %x, want nil", tt.in, got)
			}
		})
	}

	type nested struct {
		Prefix uint16
		Flags  uint16
		Words  [2]uint32
	}
	type input struct {
		Head   uint32
		Pairs  [2]uint16
		Nested [3]nested
		Tail   [4]uint8
	}

	accepted := []struct {
		name string
		in   interface{}
		want []byte
	}{
		{
			name: "nested fixed-width arrays and structs",
			in: &input{
				Head:  0x11223344,
				Pairs: [2]uint16{0x5566, 0x7788},
				Nested: [3]nested{
					{Prefix: 0x0102, Flags: 0x0304, Words: [2]uint32{0x05060708, 0x090a0b0c}},
					{Prefix: 0xa1a2, Flags: 0xb1b2, Words: [2]uint32{0xc1c2c3c4, 0xd1d2d3d4}},
					{Prefix: 0xe1e2, Flags: 0xf1f2, Words: [2]uint32{0x10203040, 0x50607080}},
				},
				Tail: [4]uint8{0x91, 0x92, 0x93, 0x94},
			},
			want: []byte{
				0x44, 0x33, 0x22, 0x11, // Head @0
				0x66, 0x55, 0x88, 0x77, // Pairs @4
				0x02, 0x01, 0x04, 0x03, // Nested[0].Prefix, .Flags @8
				0x08, 0x07, 0x06, 0x05, // Nested[0].Words[0] @12
				0x0c, 0x0b, 0x0a, 0x09, // Nested[0].Words[1] @16
				0xa2, 0xa1, 0xb2, 0xb1, // Nested[1].Prefix, .Flags @20
				0xc4, 0xc3, 0xc2, 0xc1, // Nested[1].Words[0] @24
				0xd4, 0xd3, 0xd2, 0xd1, // Nested[1].Words[1] @28
				0xe2, 0xe1, 0xf2, 0xf1, // Nested[2].Prefix, .Flags @32
				0x40, 0x30, 0x20, 0x10, // Nested[2].Words[0] @36
				0x80, 0x70, 0x60, 0x50, // Nested[2].Words[1] @40
				0x91, 0x92, 0x93, 0x94, // Tail @44
			},
		},
		{
			name: "typed command fast path",
			in: &UblksrvCtrlCmd{
				DevID:      0x11223344,
				QueueID:    0x5566,
				Len:        0x7788,
				Addr:       0x1020304050607080,
				Data:       0x90a0b0c0d0e0f001,
				DevPathLen: 0x0203,
				Pad:        0x0405,
				Reserved:   0x06070809,
			},
			want: []byte{
				0x44, 0x33, 0x22, 0x11, // DevID @0
				0x66, 0x55, // QueueID @4
				0x88, 0x77, // Len @6
				0x80, 0x70, 0x60, 0x50, 0x40, 0x30, 0x20, 0x10, // Addr @8
				0x01, 0xf0, 0xe0, 0xd0, 0xc0, 0xb0, 0xa0, 0x90, // Data @16
				0x03, 0x02, // DevPathLen @24
				0x05, 0x04, // Pad @26
				0x09, 0x08, 0x07, 0x06, // Reserved @28
			},
		},
	}

	for _, tt := range accepted {
		t.Run(tt.name, func(t *testing.T) {
			if got := Marshal(tt.in); !bytes.Equal(got, tt.want) {
				t.Fatalf("Marshal(%T) =\n  %x\nwant\n  %x", tt.in, got, tt.want)
			}
		})
	}
}
