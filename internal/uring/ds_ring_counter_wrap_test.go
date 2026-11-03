package uring

import (
	"encoding/binary"
	"fmt"
	"math"
	"testing"
	"unsafe"
)

// TestDsRingCounterWrap drives the SQ/CQ counter arithmetic on synthetic
// in-process ring memory, with the shared head/tail counters parked next to
// the uint32 boundary. No io_uring instance is created.
//
// The ring's counters wrap at 32 bits; the test's expected order and
// occupancy are kept in an unbounded FIFO and uint64 counters, so a wrapped
// counter cannot be mistaken for an empty or full queue.

// dsFIFO is an independent oracle for submission and completion order.
type dsFIFO[T any] struct {
	items []T
	head  int
}

func (q *dsFIFO[T]) push(v T) { q.items = append(q.items, v) }

func (q *dsFIFO[T]) pop() (T, bool) {
	var zero T
	if q.head == len(q.items) {
		return zero, false
	}
	v := q.items[q.head]
	q.items[q.head] = zero
	q.head++
	if q.head == len(q.items) {
		q.items = q.items[:0]
		q.head = 0
	}
	return v, true
}

func (q *dsFIFO[T]) peek(i int) T { return q.items[q.head+i] }
func (q *dsFIFO[T]) len() int     { return len(q.items) - q.head }

// dsCounterRing lays the ring index words and slot arrays over plain Go byte
// slices, like ring_index_test.go, but it can model either SQE/CQE size.
type dsCounterRing struct {
	*IoUring
	sqRing []byte
	sqes   []byte
	cqRing []byte
}

func newDsCounterRing(sqEntries, cqEntries, sqeShift, cqeShift uint32) *dsCounterRing {
	s := &dsCounterRing{
		sqRing: make([]byte, 16),
		sqes:   make([]byte, int(sqEntries)<<(6+sqeShift)),
		cqRing: make([]byte, 16+int(cqEntries)<<(4+cqeShift)),
	}
	sq, cq := unsafe.Pointer(&s.sqRing[0]), unsafe.Pointer(&s.cqRing[0])
	s.IoUring = &IoUring{
		sqHead:     (*uint32)(sq),
		sqTail:     (*uint32)(unsafe.Add(sq, 4)),
		sqFlags:    (*uint32)(unsafe.Add(sq, 8)),
		sqMask:     sqEntries - 1,
		sqEntries:  sqEntries,
		sqeShift:   sqeShift,
		sqes:       unsafe.Pointer(&s.sqes[0]),
		cqHead:     (*uint32)(cq),
		cqTail:     (*uint32)(unsafe.Add(cq, 4)),
		cqOverflow: (*uint32)(unsafe.Add(cq, 8)),
		cqMask:     cqEntries - 1,
		cqEntries:  cqEntries,
		cqeShift:   cqeShift,
		cqes:       unsafe.Add(cq, 16),
	}
	return s
}

func (s *dsCounterRing) initSQ(at uint32) {
	binary.LittleEndian.PutUint32(s.sqRing[0:], at)
	binary.LittleEndian.PutUint32(s.sqRing[4:], at)
	s.sqeTail = at
}
func (s *dsCounterRing) sqHead() uint32 { return binary.LittleEndian.Uint32(s.sqRing[0:]) }
func (s *dsCounterRing) sqTail() uint32 { return binary.LittleEndian.Uint32(s.sqRing[4:]) }
func (s *dsCounterRing) setSQHead(at uint32) {
	binary.LittleEndian.PutUint32(s.sqRing[0:], at)
}

func (s *dsCounterRing) initCQ(at uint32) {
	binary.LittleEndian.PutUint32(s.cqRing[0:], at)
	binary.LittleEndian.PutUint32(s.cqRing[4:], at)
	s.cqHeadLocal = at
}
func (s *dsCounterRing) cqHead() uint32 { return binary.LittleEndian.Uint32(s.cqRing[0:]) }
func (s *dsCounterRing) cqTail() uint32 { return binary.LittleEndian.Uint32(s.cqRing[4:]) }
func (s *dsCounterRing) postCQE(at uint32, userData uint64, res int32) {
	p := unsafe.Add(s.cqes, uintptr(at&s.cqMask)<<(4+s.cqeShift))
	if s.cqeShift == 0 {
		*(*CQE)(p) = CQE{UserData: userData, Res: res}
	} else {
		*(*CQE32)(p) = CQE32{CQE: CQE{UserData: userData, Res: res}}
	}
	binary.LittleEndian.PutUint32(s.cqRing[4:], at+1)
}

func dsCheckSQCounters(t *testing.T, sqeShift, cqeShift uint32) {
	t.Helper()
	const entries uint32 = 4
	s := newDsCounterRing(entries, entries, sqeShift, cqeShift)
	start := uint32(math.MaxUint32) - 1
	s.initSQ(start)
	order := &dsFIFO[uint32]{}
	slotSize := uintptr(64 << sqeShift)
	var issued, consumed, published uint64

	check := func(stage string) {
		t.Helper()
		if got, want := s.SQReady(), uint32(issued-published); got != want {
			t.Fatalf("%s: SQReady = %d, want %d", stage, got, want)
		}
		if got, want := s.SQSpaceLeft(), entries-uint32(issued-consumed); got != want {
			t.Fatalf("%s: SQSpaceLeft = %d, want %d", stage, got, want)
		}
		if got, want := order.len(), int(issued-consumed); got != want {
			t.Fatalf("%s: FIFO holds %d SQEs, want %d", stage, got, want)
		}
		if got, want := s.sqHead(), start+uint32(consumed); got != want {
			t.Fatalf("%s: shared SQ head = %d, want %d", stage, got, want)
		}
		if got, want := s.sqTail(), start+uint32(published); got != want {
			t.Fatalf("%s: shared SQ tail = %d, want %d", stage, got, want)
		}
		if got, want := s.sqeTail, start+uint32(issued); got != want {
			t.Fatalf("%s: local SQ tail = %d, want %d", stage, got, want)
		}
	}

	// getOne simulates stale bytes in the next slot, then checks that GetSQE
	// returns that slot, zeroes the whole entry (64 or 128 bytes) and advances
	// only the local tail.
	getOne := func(stage string) {
		t.Helper()
		slot := (start + uint32(issued)) & s.sqMask
		p := unsafe.Add(unsafe.Pointer(&s.sqes[0]), uintptr(slot)*slotSize)
		b := unsafe.Slice((*byte)(p), int(slotSize))
		for i := range b {
			b[i] = 0xA5
		}
		sqe := s.GetSQE()
		if sqe == nil {
			t.Fatalf("%s: GetSQE = nil with %d slots free", stage, entries-uint32(issued-consumed))
		}
		if unsafe.Pointer(sqe) != p {
			t.Fatalf("%s: GetSQE = %p, want slot %d at %p", stage, sqe, slot, p)
		}
		for i, v := range b {
			if v != 0 {
				t.Fatalf("%s: slot %d byte %d = %#x after GetSQE, want 0", stage, slot, i, v)
			}
		}
		sqe.UserData = issued
		order.push(slot)
		issued++
		check(stage)
	}

	// consume advances the kernel-owned SQ head and checks the FIFO order of
	// the slots the kernel would have read.
	consume := func(n uint32, stage string) {
		t.Helper()
		for i := uint32(0); i < n; i++ {
			got, ok := order.pop()
			if !ok {
				t.Fatalf("%s: FIFO empty after %d of %d consumed SQEs", stage, i, n)
			}
			if want := (start + uint32(consumed)) & s.sqMask; got != want {
				t.Fatalf("%s: kernel read slot %d, want %d", stage, got, want)
			}
			consumed++
		}
		s.setSQHead(start + uint32(consumed))
		check(stage)
	}

	flush := func(stage string) {
		t.Helper()
		if got, want := s.flushSQ(), uint32(issued-consumed); got != want {
			t.Fatalf("%s: flushSQ = %d, want %d", stage, got, want)
		}
		published = issued
		check(stage)
	}

	check("empty at wrap")
	flush("flush empty")

	// Fill to the full edge, crossing MaxUint32. The extra GetSQE must be
	// rejected without moving any counter.
	for i := uint32(0); i < entries; i++ {
		getOne("fill")
	}
	if s.GetSQE() != nil {
		t.Fatal("GetSQE returned an SQE from a full ring at the wrap")
	}
	if got, want := issued, uint64(entries); got != want {
		t.Fatalf("rejected GetSQE changed issued counter to %d, want %d", got, want)
	}
	check("full unpublished")
	flush("full published")
	if s.sqeTail >= start {
		t.Fatalf("SQ tail %d did not wrap past MaxUint32 at %d", s.sqeTail, start)
	}

	// Consume half, refill to full, and publish the refill: full/empty edges
	// on both sides of the wrap.
	consume(entries/2, "consume half")
	for i := uint32(0); i < entries/2; i++ {
		getOne("refill")
	}
	if s.GetSQE() != nil {
		t.Fatal("GetSQE returned an SQE from the refilled full ring")
	}
	check("refilled unpublished")
	flush("refilled published")
	consume(entries, "consume all")
	if got, want := s.SQSpaceLeft(), entries; got != want {
		t.Fatalf("drained SQ space = %d, want %d", got, want)
	}
	flush("flush drained")
	if order.len() != 0 {
		t.Fatalf("%d SQEs still in the order oracle after draining", order.len())
	}
}

func dsCheckCQCounters(t *testing.T, sqeShift, cqeShift uint32) {
	t.Helper()
	const entries uint32 = 4
	s := newDsCounterRing(entries, entries, sqeShift, cqeShift)
	start := uint32(math.MaxUint32) - 1
	s.initCQ(start)
	order := &dsFIFO[uint64]{}
	slotSize := uintptr(16 << cqeShift)
	var posted, advanced uint64

	check := func(stage string) {
		t.Helper()
		if got, want := s.CQReady(), uint32(posted-advanced); got != want {
			t.Fatalf("%s: CQReady = %d, want %d", stage, got, want)
		}
		if got, want := order.len(), int(posted-advanced); got != want {
			t.Fatalf("%s: FIFO holds %d CQEs, want %d", stage, got, want)
		}
		if got, want := s.cqHead(), start+uint32(advanced); got != want {
			t.Fatalf("%s: shared CQ head = %d, want %d", stage, got, want)
		}
		if got, want := s.cqTail(), start+uint32(posted); got != want {
			t.Fatalf("%s: shared CQ tail = %d, want %d", stage, got, want)
		}
		if got, want := s.cqHeadLocal, start+uint32(advanced); got != want {
			t.Fatalf("%s: local CQ head = %d, want %d", stage, got, want)
		}
	}

	postOne := func() {
		t.Helper()
		v := uint64(0x1000 + posted)
		at := start + uint32(posted)
		if got := s.cqTail(); got != at {
			t.Fatalf("post %d: CQ tail = %d, want %d", posted, got, at)
		}
		s.postCQE(at, v, int32(v))
		order.push(v)
		posted++
		check("post")
	}

	peek := func(size int, stage string) {
		t.Helper()
		batch := make([]*CQE, size)
		n := s.PeekBatchCQE(batch)
		want := int(posted - advanced)
		if want > size {
			want = size
		}
		if n != want {
			t.Fatalf("%s: PeekBatchCQE(%d) = %d, want %d (ready %d)", stage, size, n, want, posted-advanced)
		}
		for i := 0; i < n; i++ {
			wantUser := order.peek(i)
			if batch[i].UserData != wantUser || batch[i].Res != int32(wantUser) {
				t.Fatalf("%s: CQE %d = {%#x %d}, want {%#x %d}", stage, i,
					batch[i].UserData, batch[i].Res, wantUser, int32(wantUser))
			}
			slot := (start + uint32(advanced) + uint32(i)) & s.cqMask
			wantPtr := unsafe.Add(s.cqes, uintptr(slot)*slotSize)
			if unsafe.Pointer(batch[i]) != wantPtr {
				t.Fatalf("%s: CQE %d at %p, want slot %d at %p", stage, i, batch[i], slot, wantPtr)
			}
		}
		check(stage) // peeking must not consume anything
	}

	advance := func(n uint32, stage string) {
		t.Helper()
		if n > uint32(posted-advanced) {
			t.Fatalf("%s: advancing %d with only %d ready", stage, n, posted-advanced)
		}
		s.CQAdvance(n)
		for i := uint32(0); i < n; i++ {
			if _, ok := order.pop(); !ok {
				t.Fatalf("%s: FIFO empty after %d of %d advanced CQEs", stage, i, n)
			}
		}
		advanced += uint64(n)
		check(stage)
	}

	check("empty at wrap")
	peek(int(entries), "peek empty")

	// Fill the CQ across MaxUint32.
	for i := uint32(0); i < entries; i++ {
		postOne()
	}
	if s.cqTail() >= start {
		t.Fatalf("CQ tail %d did not wrap past MaxUint32 at %d", s.cqTail(), start)
	}
	if n := s.PeekBatchCQE(nil); n != 0 {
		t.Fatalf("PeekBatchCQE(nil) = %d, want 0", n)
	}

	// Bounded batches smaller than the ready count, and CQAdvance across the
	// boundary one entry at a time.
	peek(2, "bounded batch at wrap")
	advance(1, "advance across wrap")
	peek(int(entries), "batch larger than ready")
	advance(2, "advance mid-wrap")
	peek(int(entries), "last cqe after wrap")
	advance(1, "advance to empty after wrap")
	peek(1, "peek empty after drain")

	// Refill after the wrap and drain in one bounded batch.
	for i := uint32(0); i < entries; i++ {
		postOne()
	}
	peek(int(entries), "full after drain")
	advance(entries, "drain batch")
	if s.CQReady() != 0 || order.len() != 0 {
		t.Fatalf("after batch drain: CQReady %d, FIFO %d", s.CQReady(), order.len())
	}
}

func TestDsRingCounterWrap(t *testing.T) {
	for _, sqeShift := range []uint32{0, 1} {
		for _, cqeShift := range []uint32{0, 1} {
			name := fmt.Sprintf("SQE%d_CQE%d", 64<<sqeShift, 16<<cqeShift)
			t.Run(name, func(t *testing.T) {
				dsCheckSQCounters(t, sqeShift, cqeShift)
				dsCheckCQCounters(t, sqeShift, cqeShift)
			})
		}
	}
}
