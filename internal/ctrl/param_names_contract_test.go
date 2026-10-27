package ctrl

import "testing"

func TestParamTypeNamesFutureBits(t *testing.T) {
	for _, tc := range []struct {
		mask uint32
		want string
	}{
		{0, "none"},
		{1 << 0, "BASIC"}, {1 << 1, "DISCARD"}, {1 << 2, "DEVT"}, {1 << 3, "ZONED"},
		{1 << 4, "DMA_ALIGN"}, {1 << 5, "SEGMENT"}, {1 << 6, "INTEGRITY"},
		{1 << 7, "bit7"}, {1 << 31, "bit31"},
		{0x7f, "BASIC|DISCARD|DEVT|ZONED|DMA_ALIGN|SEGMENT|INTEGRITY"},
		{(1 << 0) | (1 << 6) | (1 << 7) | (1 << 31), "BASIC|INTEGRITY|bit7|bit31"},
	} {
		if got := ParamTypeNames(tc.mask); got != tc.want {
			t.Fatalf("mask=%#x got=%q want=%q", tc.mask, got, tc.want)
		}
	}
}
