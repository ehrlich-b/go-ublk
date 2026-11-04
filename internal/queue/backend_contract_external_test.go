package queue_test

import (
	"bytes"
	"fmt"
	"io"
	"syscall"
	"testing"

	ublk "ublk.ehrlich.dev/go-ublk"
	"ublk.ehrlich.dev/go-ublk/internal/queue"
)

type faultBackend struct {
	data     []byte
	n        int
	err      error
	panicNow bool
}

func (b *faultBackend) ReadAt(p []byte, off int64) (int, error) {
	if b.panicNow {
		panic("read")
	}
	copy(p, b.data[off:])
	return b.n, b.err
}
func (b *faultBackend) WriteAt(p []byte, off int64) (int, error) {
	if b.panicNow {
		panic("write")
	}
	copy(b.data[off:], p)
	return b.n, b.err
}
func (b *faultBackend) Size() int64 { return int64(len(b.data)) }
func (*faultBackend) Flush() error  { return nil }
func (*faultBackend) Close() error  { return nil }

var _ ublk.Backend = (*faultBackend)(nil)

func TestBackendExternalFaultCompletions(t *testing.T) {
	cases := []struct {
		name        string
		n           int
		err         error
		panicNow    bool
		read, write int32
	}{
		{"full", 4, nil, false, 4, 4}, {"short_nil", 2, nil, false, -int32(syscall.EIO), -int32(syscall.EIO)},
		{"short_errno", 2, syscall.ENOSPC, false, -int32(syscall.ENOSPC), -int32(syscall.ENOSPC)},
		{"full_errno", 4, syscall.ENOSPC, false, -int32(syscall.ENOSPC), -int32(syscall.ENOSPC)},
		{"invalid_errno", 5, syscall.ENOSPC, false, -int32(syscall.EIO), -int32(syscall.EIO)},
		{"negative_errno", -1, syscall.ENOSPC, false, -int32(syscall.EIO), -int32(syscall.EIO)},
		{"literal_eof", 4, io.EOF, false, 4, -int32(syscall.EIO)},
		{"wrapped_eof", 4, fmt.Errorf("wrapped: %w", io.EOF), false, -int32(syscall.EIO), -int32(syscall.EIO)},
		{"panic", 0, nil, true, -int32(syscall.EIO), -int32(syscall.EIO)},
	}
	for _, tc := range cases {
		for _, op := range []ublk.Op{ublk.OpRead, ublk.OpWrite} {
			t.Run(fmt.Sprintf("%s/%v", tc.name, op), func(t *testing.T) {
				b := &faultBackend{data: []byte("abcd"), n: tc.n, err: tc.err, panicNow: tc.panicNow}
				buf := []byte("wxyz")
				got, done := queue.DispatchContract(queue.BackendHandler(b, nil), op, buf)
				want := tc.read
				if op == ublk.OpWrite {
					want = tc.write
				}
				if !done || got != want {
					t.Fatalf("completion = %d, done %v; want %d, true", got, done, want)
				}
				if !tc.panicNow {
					if op == ublk.OpWrite {
						copy(buf, "----")
						if !bytes.Equal(b.data, []byte("wxyz")) {
							t.Fatal("backend retained write buffer")
						}
					} else {
						copy(b.data, "----")
						if !bytes.Equal(buf, []byte("abcd")) {
							t.Fatal("read buffer aliases backend storage")
						}
					}
				}
				t.Logf("completion=%d done=%v; buffers reusable after return", got, done)
			})
		}
	}
}

func TestHandlerExternalCompletion(t *testing.T) {
	for _, tc := range []struct {
		name string
		op   ublk.Op
		n    int
		err  error
		want int32
	}{
		{"short_read", ublk.OpRead, 2, nil, 2}, {"short_write", ublk.OpWrite, 2, nil, -int32(syscall.EIO)},
		{"error_precedes_count", ublk.OpRead, -1, syscall.ENOSPC, -int32(syscall.ENOSPC)},
		{"invalid", ublk.OpRead, 5, nil, -int32(syscall.EIO)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := ublk.HandlerFunc(func(r *ublk.Request) { r.CompleteN(tc.n, tc.err) })
			got, done := queue.DispatchContract(h, tc.op, make([]byte, 4))
			if !done || got != tc.want {
				t.Fatalf("got %d %v want %d true", got, done, tc.want)
			}
			t.Logf("completion=%d done=%v", got, done)
		})
	}
}
