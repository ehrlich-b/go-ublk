package queue

import (
	"bytes"
	"encoding/binary"
	"syscall"
	"testing"
	"time"

	"github.com/ehrlich-b/go-ublk/internal/uapi"
)

// TestReportZonesWireFormat drives ReportZones through the engine and checks
// the exact 64-byte struct blk_zone entries the kernel receives, including
// sector conversion, the capacity fallback, flags, truncation to NrZones, and
// the zero terminator when the handler reports fewer zones than asked.
func TestReportZonesWireFormat(t *testing.T) {
	zones := []BlkZone{
		{Start: 0, Len: 256 << 20, Type: ZoneTypeConventional, Cond: ZoneCondNotWP},
		{Start: 256 << 20, Len: 256 << 20, WritePointer: 512 << 9,
			Type: ZoneTypeSeqWriteReq, Cond: ZoneCondImpOpen, NonSeq: true},
		{Start: 512 << 20, Len: 256 << 20, WritePointer: 256 << 20,
			Type: ZoneTypeSeqWriteReq, Cond: ZoneCondFull, Reset: true, Capacity: 128 << 20},
	}
	// Capacity 0 means Len; the report always carries a concrete capacity.
	want := append([]BlkZone(nil), zones...)
	want[0].Capacity = want[0].Len
	want[1].Capacity = want[1].Len

	for _, tc := range []struct {
		name  string
		nr    uint32
		zones []BlkZone
		want  []BlkZone
	}{
		{name: "exact", nr: 3, zones: zones, want: want},
		{name: "truncated to nr", nr: 2, zones: zones, want: want[:2]},
		{name: "short report is zero terminated", nr: 4, zones: zones[:2],
			want: append(append([]BlkZone(nil), want[:2]...), BlkZone{}, BlkZone{})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := newFakeKernel(t, 1, testBufSize)
			startEngine(t, k, HandlerFunc(func(r *Request) { r.ReportZones(tc.zones) }), true)
			k.inject(0, fkReq{op: uapi.UBLK_IO_OP_REPORT_ZONES, nr: tc.nr, id: 1})

			c := k.waitCommits(1, 5*time.Second)
			if want := int32(tc.nr) * BlkZoneSize; c[0].result != want {
				t.Fatalf("result = %d, want %d (NrZones * BlkZoneSize)", c[0].result, want)
			}
			data := k.bytesAt(c[0].addr, int(c[0].result))
			for i, w := range tc.want {
				b := data[i*BlkZoneSize : (i+1)*BlkZoneSize]
				got := BlkZone{
					Start:        int64(binary.LittleEndian.Uint64(b[0:])) << 9,
					Len:          int64(binary.LittleEndian.Uint64(b[8:])) << 9,
					WritePointer: int64(binary.LittleEndian.Uint64(b[16:])) << 9,
					Type:         b[24],
					Cond:         b[25],
					NonSeq:       b[26] != 0,
					Reset:        b[27] != 0,
					Capacity:     int64(binary.LittleEndian.Uint64(b[32:])) << 9,
				}
				if got != w {
					t.Errorf("zone %d = %+v, want %+v", i, got, w)
				}
				if !bytes.Equal(b[28:32], make([]byte, 4)) {
					t.Errorf("zone %d reserved bytes = %x, want zero", i, b[28:32])
				}
			}
		})
	}
}

// TestReportZonesRejectsWrongOp proves a zone report on any other operation
// fails with EINVAL instead of overwriting the request's data buffer.
func TestReportZonesRejectsWrongOp(t *testing.T) {
	k := newFakeKernel(t, 1, testBufSize)
	startEngine(t, k, HandlerFunc(func(r *Request) { r.ReportZones(nil) }), true)
	k.inject(0, fkReq{op: uapi.UBLK_IO_OP_FLUSH, id: 1})

	c := k.waitCommits(1, 5*time.Second)
	if want := -int32(syscall.EINVAL); c[0].result != want {
		t.Fatalf("result = %d, want %d", c[0].result, want)
	}
}
