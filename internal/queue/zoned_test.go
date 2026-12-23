package queue

import (
	"bytes"
	"encoding/binary"
	"syscall"
	"testing"
	"time"

	"ublk.ehrlich.dev/go-ublk/internal/uapi"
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
			startEngine(t, k, HandlerFunc(func(r *Request) { r.ReportZones(tc.zones) }), dispatchCase{inline: true})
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
	startEngine(t, k, HandlerFunc(func(r *Request) { r.ReportZones(nil) }), dispatchCase{inline: true})
	k.inject(0, fkReq{op: uapi.UBLK_IO_OP_FLUSH, id: 1})

	c := k.waitCommits(1, 5*time.Second)
	if want := -int32(syscall.EINVAL); c[0].result != want {
		t.Fatalf("result = %d, want %d", c[0].result, want)
	}
}

// TestRequestReportZonesEncodesBlkZone checks the on-wire encoding of a zone
// report: each 64-byte struct blk_zone carries sector counts (not bytes) in
// little-endian order, the type/condition/flags bytes, and capacity defaulting
// to Len. Data starts as 0xff so every reserved byte must be cleared.
func TestRequestReportZonesEncodesBlkZone(t *testing.T) {
	zones := []BlkZone{
		{Start: 0, Len: 8 << 20, WritePointer: 2 << 20, Type: ZoneTypeSeqWriteReq, Cond: ZoneCondExpOpen, NonSeq: true, Reset: true},
		{Start: 8 << 20, Len: 16 << 20, Capacity: 4 << 20, Type: ZoneTypeConventional, Cond: ZoneCondNotWP},
	}
	data := bytes.Repeat([]byte{0xff}, len(zones)*BlkZoneSize)
	r := &Request{Op: OpReportZones, Length: int64(len(data)), NrZones: 2, Data: data, e: &engine{}}
	r.state.Store(reqDispatching)

	r.ReportZones(zones)

	if want := int32(len(data)); r.result != want {
		t.Fatalf("result = %d, want %d (the full report length)", r.result, want)
	}
	var zero [24]byte
	for i, z := range zones {
		b := data[i*BlkZoneSize : (i+1)*BlkZoneSize]
		capacity := z.Capacity
		if capacity == 0 {
			capacity = z.Len
		}
		if got := binary.LittleEndian.Uint64(b[0:]); got != uint64(z.Start>>9) {
			t.Errorf("zone %d start = %d sectors, want %d", i, got, z.Start>>9)
		}
		if got := binary.LittleEndian.Uint64(b[8:]); got != uint64(z.Len>>9) {
			t.Errorf("zone %d len = %d sectors, want %d", i, got, z.Len>>9)
		}
		if got := binary.LittleEndian.Uint64(b[16:]); got != uint64(z.WritePointer>>9) {
			t.Errorf("zone %d write pointer = %d sectors, want %d", i, got, z.WritePointer>>9)
		}
		if b[24] != z.Type || b[25] != z.Cond {
			t.Errorf("zone %d type/cond = %#x/%#x, want %#x/%#x", i, b[24], b[25], z.Type, z.Cond)
		}
		if got := b[26] != 0; got != z.NonSeq {
			t.Errorf("zone %d non-seq = %v, want %v", i, got, z.NonSeq)
		}
		if got := b[27] != 0; got != z.Reset {
			t.Errorf("zone %d reset = %v, want %v", i, got, z.Reset)
		}
		if !bytes.Equal(b[28:32], []byte{0, 0, 0, 0}) {
			t.Errorf("zone %d reserved bytes = %x, want zero", i, b[28:32])
		}
		if got := binary.LittleEndian.Uint64(b[32:]); got != uint64(capacity>>9) {
			t.Errorf("zone %d capacity = %d sectors, want %d", i, got, capacity>>9)
		}
		if !bytes.Equal(b[40:], zero[:]) {
			t.Errorf("zone %d trailing reserved bytes = %x, want zero", i, b[40:])
		}
	}
}

// TestRequestReportZonesTruncatesToBuffer ensures a handler that returns more
// zones than the request buffer holds writes only what fits instead of
// overrunning the buffer.
func TestRequestReportZonesTruncatesToBuffer(t *testing.T) {
	data := make([]byte, BlkZoneSize)
	r := &Request{Op: OpReportZones, Length: int64(len(data)), NrZones: 2, Data: data, e: &engine{}}
	r.state.Store(reqDispatching)

	r.ReportZones([]BlkZone{
		{Start: 0, Len: 1 << 20, Type: ZoneTypeSeqWriteReq, Cond: ZoneCondEmpty},
		{Start: 1 << 20, Len: 1 << 20, Type: ZoneTypeSeqWriteReq, Cond: ZoneCondEmpty},
	})

	if want := int32(len(data)); r.result != want {
		t.Fatalf("result = %d, want %d", r.result, want)
	}
	if got := binary.LittleEndian.Uint64(data[8:]); got != uint64((1<<20)>>9) {
		t.Errorf("first zone len = %d sectors, want %d", got, (1<<20)>>9)
	}
}

// TestRequestReportZonesRejectsOtherOps checks that calling ReportZones on a
// non-report request fails it with EINVAL instead of writing a zone report.
func TestRequestReportZonesRejectsOtherOps(t *testing.T) {
	r := &Request{Op: OpRead, Length: BlkZoneSize, Data: make([]byte, BlkZoneSize), e: &engine{}}
	r.state.Store(reqDispatching)

	r.ReportZones(nil)

	if want := -int32(syscall.EINVAL); r.result != want {
		t.Fatalf("result = %d, want %d (EINVAL)", r.result, want)
	}
}
