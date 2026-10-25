package uapi

import (
	"testing"
	"unsafe"
)

// TestBatchElemBytes pins the per-element stride implied by the batch flags:
// the element header plus one 8-byte field for each of HAS_BUF_ADDR and
// HAS_ZONE_LBA. The engine and the kernel must agree on this stride or every
// tag and result after the first element is read from the wrong offset.
func TestBatchElemBytes(t *testing.T) {
	header := uint8(unsafe.Sizeof(UblkElemHeader{}))
	for _, c := range []struct {
		name  string
		flags uint16
		want  uint8
	}{
		{"header only", 0, header},
		{"buffer address", UBLK_BATCH_F_HAS_BUF_ADDR, header + 8},
		{"zone LBA", UBLK_BATCH_F_HAS_ZONE_LBA, header + 8},
		{"buffer address and zone LBA", UBLK_BATCH_F_HAS_BUF_ADDR | UBLK_BATCH_F_HAS_ZONE_LBA, header + 16},
		{"auto-register fallback adds no field", UBLK_BATCH_F_AUTO_BUF_REG_FALLBACK, header},
		{"unknown bit adds no field", 1 << 15, header},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := BatchElemBytes(c.flags); got != c.want {
				t.Errorf("BatchElemBytes(%#x) = %d, want %d", c.flags, got, c.want)
			}
		})
	}
}
