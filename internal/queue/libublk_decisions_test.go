package queue

import (
	"bufio"
	"bytes"
	"compress/gzip"
	_ "embed"
	"fmt"
	"maps"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"ublk.ehrlich.dev/go-ublk/internal/uapi"
)

// What lib-ublk's engine did with each descriptor, on its own fake driver.
// scripts/libublk-abi.py generates it; `make conformance` checks it is current.
//
//go:embed testdata/libublk-decisions.txt.gz
var libublkDecisions []byte

// lib-ublk's parameter bits in the table's first column.
const (
	libReadOnly = 2
	libFUA      = 4
)

type decision struct {
	delivered      bool
	offset, length int64
	result         int32
}

type vector struct {
	params, logical, opFlags, sectors uint32
	sector                            uint64
}

func (v vector) op() uint32  { return v.opFlags & 0xff }
func (v vector) fua() bool   { return v.opFlags&uapi.UBLK_IO_F_FUA != 0 }
func (v vector) end() uint64 { return (v.sector + uint64(v.sectors)) * 512 }

func (v vector) aligned() bool {
	return v.sector*512%uint64(v.logical) == 0 && uint64(v.sectors)*512%uint64(v.logical) == 0
}

// The ways go-ublk and lib-ublk may differ, none of which the kernel can
// produce. Each reports whether this difference is that one, where plain is
// what go-ublk did with the same descriptor without the FUA bit.
var acceptedDifferences = []struct {
	name string
	is   func(v vector, lib, ours, plain decision) bool
}{
	// lib-ublk refuses FUA unless negotiated, and on anything but a write;
	// go-ublk ignores the bit there. The block layer strips FUA for a queue
	// that does not advertise it (blk-flush.c) and only writes carry it.
	{"unnegotiated FUA", func(v vector, lib, ours, plain decision) bool {
		return v.fua() && (v.op() != uapi.UBLK_IO_OP_WRITE || v.params&libFUA == 0) &&
			!lib.delivered && lib.result == -int32(syscall.EOPNOTSUPP) && ours == plain
	}},
	// go-ublk passes an empty discard or write-zeroes on and succeeds; lib-ublk
	// says EIO. blk-lib.c issues them only while sectors remain, and the ioctl
	// and fallocate paths refuse a zero length.
	{"empty range operation", func(v vector, lib, ours, _ decision) bool {
		return (v.op() == uapi.UBLK_IO_OP_DISCARD || v.op() == uapi.UBLK_IO_OP_WRITE_ZEROES) && v.sectors == 0 &&
			!lib.delivered && lib.result == -int32(syscall.EIO) && ours.delivered && ours.length == 0 && ours.result == 0
	}},
	// An operation this device does not have, in a shape go-ublk's range check
	// refuses with EIO (misaligned, or a zone append that is empty or larger
	// than a buffer); lib-ublk hands it over and its caller says EOPNOTSUPP.
	// ublk_setup_iod fails such operations before any server sees them.
	{"unsupported operation", func(v vector, lib, ours, _ decision) bool {
		known := v.op() <= uapi.UBLK_IO_OP_DISCARD || v.op() == uapi.UBLK_IO_OP_WRITE_ZEROES
		badAppend := v.op() == uapi.UBLK_IO_OP_ZONE_APPEND && (v.sectors == 0 || v.sectors > 256)
		return !known && (!v.aligned() || badAppend) && lib.delivered && lib.result == -int32(syscall.EOPNOTSUPP) &&
			!ours.delivered && ours.result == -int32(syscall.EIO)
	}},
	// go-ublk serves a read that starts inside a logical block and ends on its
	// boundary: the rest of a read it completed short, which the driver
	// requeues. lib-ublk never completes a read short, so it says EIO.
	{"tail of a short read", func(v vector, lib, ours, _ decision) bool {
		return v.op() == uapi.UBLK_IO_OP_READ && v.sector*512%uint64(v.logical) != 0 && v.end()%uint64(v.logical) == 0 &&
			!lib.delivered && lib.result == -int32(syscall.EIO) && ours.delivered &&
			ours.result == int32(v.sectors)*512
	}},
}

// How many of the table's descriptors differ in each way. A new count means
// one of the two libraries changed what it does.
var wantDifferences = map[string]int{
	"unnegotiated FUA": 9792, "empty range operation": 144,
	"unsupported operation": 2368, "tail of a short read": 64,
}

func readDecisions(t *testing.T) (vectors []vector, lib []decision) {
	z, err := gzip.NewReader(bytes.NewReader(libublkDecisions))
	if err != nil {
		t.Fatal(err)
	}
	s := bufio.NewScanner(z)
	for s.Scan() {
		if strings.HasPrefix(s.Text(), "#") {
			continue
		}
		var v vector
		var d decision
		var delivered int
		if _, err := fmt.Sscan(s.Text(), &v.params, &v.logical, &v.opFlags, &v.sectors, &v.sector,
			&delivered, &d.offset, &d.length, &d.result); err != nil {
			t.Fatalf("%q: %v", s.Text(), err)
		}
		d.delivered = delivered == 1
		vectors, lib = append(vectors, v), append(lib, d)
	}
	if err := s.Err(); err != nil {
		t.Fatal(err)
	}
	return vectors, lib
}

// serveVectors gives one engine, configured as vectors[0] says, each
// descriptor in turn and records what it did with it.
func serveVectors(t *testing.T, vectors []vector) []decision {
	const bufSize = 128 << 10
	k := newFakeKernel(t, 1, bufSize)
	got := make([]decision, len(vectors))
	handler := HandlerFunc(func(r *Request) {
		// One tag, so the commits so far say which descriptor this is.
		commits, _ := k.snapshot()
		d := &got[len(commits)]
		d.delivered, d.offset, d.length = true, r.Offset, r.Length
		switch r.Op {
		case OpRead, OpWrite, OpFlush, OpDiscard, OpWriteZeroes:
			r.Complete(nil)
		default:
			r.Complete(syscall.EOPNOTSUPP)
		}
	})
	e := startEngineConfig(t, k, handler, dispatchCase{name: "inline", inline: true}, func(cfg *engineConfig) {
		cfg.capacity = func() int64 { return 1 << 20 }
		cfg.logicalBlockSize = int(vectors[0].logical)
		cfg.readOnly = vectors[0].params&libReadOnly != 0
		cfg.bufSize = bufSize
		cfg.desc = unsafe.Pointer(&k.desc[0])
	})
	for id, v := range vectors {
		k.inject(0, fkReq{op: uint8(v.op()), flags: v.opFlags &^ 0xff, nr: v.sectors, sector: v.sector, id: id})
	}
	for i, c := range k.waitCommits(len(vectors), time.Minute) {
		got[i].result = c.result
	}
	k.stop()
	waitDone(t, e)
	if e.err != nil {
		t.Fatalf("engine: %v", e.err)
	}
	return got
}

// Both engines get the same descriptors. Whatever differs must be one of the
// accepted differences above.
func TestDescriptorDecisionsMatchLibUblk(t *testing.T) {
	vectors, lib := readDecisions(t)
	var ours []decision
	for start, end := 0, 0; start < len(vectors); start = end {
		for end = start; end < len(vectors) && vectors[end].params == vectors[start].params &&
			vectors[end].logical == vectors[start].logical; end++ {
		}
		ours = append(ours, serveVectors(t, vectors[start:end])...)
	}
	byVector := map[vector]decision{}
	for i, v := range vectors {
		byVector[v] = ours[i]
	}
	count, unexplained := map[string]int{}, 0
next:
	for i, v := range vectors {
		same := lib[i] == ours[i]
		if !lib[i].delivered && !ours[i].delivered {
			same = lib[i].result == ours[i].result
		}
		if same {
			continue
		}
		plain := v
		plain.opFlags &^= uapi.UBLK_IO_F_FUA
		for _, a := range acceptedDifferences {
			if a.is(v, lib[i], ours[i], byVector[plain]) {
				count[a.name]++
				continue next
			}
		}
		if unexplained++; unexplained <= 20 {
			t.Errorf("%+v: lib-ublk %+v, go-ublk %+v", v, lib[i], ours[i])
		}
	}
	if unexplained > 0 {
		t.Errorf("%d descriptors differ in no accepted way", unexplained)
	}
	t.Logf("%d descriptors, differences: %v", len(vectors), count)
	if !maps.Equal(count, wantDifferences) {
		t.Errorf("differences %v, want %v", count, wantDifferences)
	}
}
