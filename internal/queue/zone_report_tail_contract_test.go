package queue

import (
	"bytes"
	"encoding/binary"
	"syscall"
	"testing"
)

func TestZoneReportTailContract(t *testing.T) {
	zones := []BlkZone{{Start: 512, Len: 4096, WritePointer: 1024, Type: 2, Cond: 3, NonSeq: true, Reset: true}, {Start: 8192, Len: 8192, WritePointer: 12288, Type: 3, Cond: 4, Capacity: 4096}}
	for _, tc := range []struct {
		size  int
		nr    uint32
		count int
	}{{192, 3, 2}, {192, 1, 1}, {192, 0, 0}, {63, 3, 0}, {65, 3, 1}, {0, 3, 0}} {
		t.Run("buffer", func(t *testing.T) {
			data := bytes.Repeat([]byte{0xcc}, tc.size)
			r := &Request{e: &engine{}, Op: OpReportZones, Length: int64(len(data)), NrZones: tc.nr, Data: data}
			r.state.Store(reqDispatching)
			r.ReportZones(zones)
			want := make([]byte, tc.size)
			for i := 0; i < tc.count; i++ {
				z := zones[i]
				p := want[i*64:]
				binary.LittleEndian.PutUint64(p, uint64(z.Start/512))
				binary.LittleEndian.PutUint64(p[8:], uint64(z.Len/512))
				binary.LittleEndian.PutUint64(p[16:], uint64(z.WritePointer/512))
				p[24], p[25] = z.Type, z.Cond
				if z.NonSeq {
					p[26] = 1
				}
				if z.Reset {
					p[27] = 1
				}
				capacity := z.Capacity
				if capacity == 0 {
					capacity = z.Len
				}
				binary.LittleEndian.PutUint64(p[32:], uint64(capacity/512))
			}
			if !bytes.Equal(data, want) {
				t.Fatalf("zone report leaks stale bytes or ignores NrZones: %x want %x", data, want)
			}
			if r.result != int32(tc.size) || r.state.Load() != reqDone {
				t.Fatal("completion", r.result)
			}
		})
	}
	r := &Request{e: &engine{}, Op: OpReportZones, Length: 128, NrZones: 2, Data: bytes.Repeat([]byte{0xcc}, 128)}
	r.state.Store(reqDispatching)
	r.ReportZones(nil)
	if !bytes.Equal(r.Data, make([]byte, 128)) {
		t.Fatal("empty report retained old records")
	}
	r = &Request{e: &engine{}, Op: OpRead, Length: 64, Data: bytes.Repeat([]byte{0xcc}, 64)}
	r.state.Store(reqDispatching)
	r.ReportZones(zones)
	if r.result != -int32(syscall.EINVAL) || !bytes.Equal(r.Data, bytes.Repeat([]byte{0xcc}, 64)) {
		t.Fatal("wrong op mutated bytes or wrong errno")
	}
}
