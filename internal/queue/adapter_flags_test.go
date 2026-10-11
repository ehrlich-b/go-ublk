package queue

import (
	"errors"
	"syscall"
	"testing"
)

// This backend models an allocation-destroying legacy WriteZeroes. Rejection
// must precede that call; a successful byte comparison alone is insufficient.
type flagBackend struct {
	allocated                    bool
	zeroes, writes, fua, flushes int
}

func (*flagBackend) ReadAt(p []byte, _ int64) (int, error) { return len(p), nil }
func (b *flagBackend) WriteAt(p []byte, _ int64) (int, error) {
	b.writes++
	return len(p), nil
}
func (b *flagBackend) WriteAtFUA(p []byte, _ int64) (int, error) {
	b.fua++
	return len(p), nil
}
func (b *flagBackend) WriteZeroes(int64, int64) error {
	b.zeroes++
	b.allocated = false
	return nil
}
func (b *flagBackend) Flush() error { b.flushes++; return nil }
func (*flagBackend) Close() error   { return nil }
func (*flagBackend) Size() int64    { return 4096 }

func TestBackendNoUnmapRejectsBeforeZeroing(t *testing.T) {
	b := &flagBackend{allocated: true}
	h := BackendHandler(b, nil).(*backendHandler)
	r := &Request{Op: OpWriteZeroes, Flags: FlagNoUnmap, Length: 4096}
	if err := h.serve(r); !errors.Is(err, syscall.EOPNOTSUPP) {
		t.Fatalf("NOUNMAP result %v, want EOPNOTSUPP", err)
	}
	if !b.allocated || b.zeroes != 0 {
		t.Fatal("NOUNMAP reached a backend that cannot preserve its flags")
	}
	r.Flags = 0
	if err := h.serve(r); err != nil || b.zeroes != 1 || b.allocated {
		t.Fatalf("ordinary zeroes result %v, backend %+v", err, b)
	}
}

type noUnmapBackend struct{ *flagBackend }

func (b noUnmapBackend) WriteZeroesNoUnmap(int64, int64) error {
	b.zeroes++
	return nil
}

func TestBackendNoUnmapUsesAllocationPreservingMethod(t *testing.T) {
	b := noUnmapBackend{&flagBackend{allocated: true}}
	h := BackendHandler(b, nil).(*backendHandler)
	if err := h.serve(&Request{Op: OpWriteZeroes, Flags: FlagNoUnmap, Length: 4096}); err != nil {
		t.Fatal(err)
	}
	if !b.allocated || b.zeroes != 1 {
		t.Fatal("NOUNMAP did not use the allocation-preserving method")
	}
}

func TestBackendFUAAndFlushDispatch(t *testing.T) {
	b := &flagBackend{}
	h := BackendHandler(b, nil).(*backendHandler)
	for _, r := range []*Request{
		{Op: OpWrite, Flags: FlagFUA, Data: make([]byte, 512)},
		{Op: OpWrite, Data: make([]byte, 512)},
		{Op: OpFlush},
	} {
		if err := h.serve(r); err != nil {
			t.Fatal(err)
		}
	}
	if b.fua != 1 || b.writes != 1 || b.flushes != 1 {
		t.Fatalf("flag dispatch %+v", b)
	}
}
