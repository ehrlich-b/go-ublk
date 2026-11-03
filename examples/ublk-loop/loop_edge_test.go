package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

// TestOpenLoopErrorPaths covers the two failures that happen after openLoop
// has already opened the file: a path whose parent does not exist, and a file
// whose metadata says it can be opened but cannot be grown (a FIFO).
func TestOpenLoopErrorPaths(t *testing.T) {
	dir := scratchDir(t)
	fifo := filepath.Join(dir, "backing.fifo")
	if err := unix.Mkfifo(fifo, 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}

	for _, tc := range []struct {
		name    string
		path    string
		wantErr string
	}{
		{"missingParent", filepath.Join(dir, "missing", "backing.bin"), "no such file or directory"},
		{"truncateOnFIFO", fifo, "grow to 4096 bytes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend, err := openLoop(tc.path, 4096, false, false)
			if err == nil {
				_ = backend.Close()
				t.Fatalf("openLoop(%q) succeeded, want an error", tc.path)
			}
			if backend != nil {
				t.Errorf("openLoop returned a backend alongside error %v", err)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("openLoop error = %q, want it to contain %q", err, tc.wantErr)
			}
		})
	}
}

// TestLoopCloseReportsSyncFailure verifies that Close surfaces a failed final
// fsync instead of silently losing the last writes.
func TestLoopCloseReportsSyncFailure(t *testing.T) {
	l, err := openLoop(filepath.Join(scratchDir(t), "close-sync.bin"), 4096, false, false)
	if err != nil {
		t.Fatalf("openLoop: %v", err)
	}

	// Close the descriptor underneath the backend so the final Sync fails.
	if err := l.f.Close(); err != nil {
		t.Fatalf("close backing descriptor: %v", err)
	}
	if err := l.Close(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("Close() error = %v, want the failed-sync close error", err)
	}
}

// TestWriteZeroesEdgeCases covers the no-op boundary cases and the unlatched
// fallocate error path. A failed fallocate for a reason other than
// EOPNOTSUPP/ENOSYS must be reported, not swallowed and latched away.
func TestWriteZeroesEdgeCases(t *testing.T) {
	dir := scratchDir(t)

	l, err := openLoop(filepath.Join(dir, "wz-edges.bin"), 4096, false, false)
	if err != nil {
		t.Fatalf("openLoop: %v", err)
	}
	defer func() { _ = l.Close() }()

	seed := patternBytes(4096, 11)
	if n, err := l.WriteAt(seed, 0); err != nil || n != len(seed) {
		t.Fatalf("seed WriteAt: n=%d err=%v", n, err)
	}

	for _, tc := range []struct {
		name   string
		offset int64
		length int64
	}{
		{"atSize", l.Size(), 512},
		{"beyondSize", l.Size() + 1024, 512},
		{"zeroLengthAtSize", l.Size(), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := l.WriteZeroes(tc.offset, tc.length); err != nil {
				t.Fatalf("WriteZeroes(%d, %d): %v", tc.offset, tc.length, err)
			}
			got := make([]byte, l.Size())
			if n, err := l.ReadAt(got, 0); err != nil || int64(n) != l.Size() {
				t.Fatalf("ReadAt after no-op: n=%d err=%v", n, err)
			}
			if !bytes.Equal(got, seed) {
				t.Error("WriteZeroes outside the device changed the backing file")
			}
		})
	}

	t.Run("closedDescriptor", func(t *testing.T) {
		if err := l.f.Close(); err != nil {
			t.Fatalf("close backing descriptor: %v", err)
		}
		err := l.WriteZeroes(0, 512)
		if !errors.Is(err, syscall.EBADF) {
			t.Fatalf("WriteZeroes on a closed descriptor = %v, want EBADF", err)
		}
		if l.noPunch.Load() {
			t.Error("EBADF incorrectly latched the unsupported-filesystem flag")
		}
	})
}

// TestZeroCopyFile pins the descriptor and base that the zero-copy data path
// needs to map the same file the backend reads and writes.
func TestZeroCopyFile(t *testing.T) {
	l, err := openLoop(filepath.Join(scratchDir(t), "zerocopy.bin"), 8192, false, false)
	if err != nil {
		t.Fatalf("openLoop: %v", err)
	}
	defer func() { _ = l.Close() }()

	fd, base := l.ZeroCopyFile()
	if fd != int(l.f.Fd()) {
		t.Errorf("ZeroCopyFile fd = %d, want backing fd %d", fd, l.f.Fd())
	}
	if base != 0 {
		t.Errorf("ZeroCopyFile base = %d, want 0", base)
	}

	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		t.Fatalf("fstat zero-copy fd: %v", err)
	}
	if st.Size != l.Size() {
		t.Errorf("zero-copy fd size = %d, backend Size() = %d", st.Size, l.Size())
	}
}

// tracedLoopFile injects sync and close results while writes use an ordinary file.
type tracedLoopFile struct {
	*os.File
	trace      []string
	syncErrors []error
	closeError error
}

func (f *tracedLoopFile) WriteAt(p []byte, off int64) (int, error) {
	f.trace = append(f.trace, "write")
	return f.File.WriteAt(p, off)
}

func (f *tracedLoopFile) Sync() error {
	f.trace = append(f.trace, "sync")
	err := f.syncErrors[0]
	f.syncErrors = f.syncErrors[1:]
	if err != nil {
		return err
	}
	return f.File.Sync()
}

func (f *tracedLoopFile) Close() error {
	f.trace = append(f.trace, "close")
	if err := f.File.Close(); err != nil {
		return err
	}
	return f.closeError
}

func TestLoopDurabilityFailureOrder(t *testing.T) {
	syncErr := errors.New("injected sync failure")
	closeErr := errors.New("injected close failure")
	for _, tc := range []struct {
		name       string
		syncErrors []error
		wantFlush  []error
		wantClose  error
		wantTrace  []string
	}{
		{"flushFailureRetryThenCloseFailure", []error{syncErr, nil, nil}, []error{syncErr, nil}, closeErr, []string{"write", "sync", "sync", "sync", "close"}},
		{"closeSyncFailurePrecedesCloseFailure", []error{syncErr, syncErr}, []error{syncErr}, syncErr, []string{"write", "sync", "sync", "close"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, err := os.CreateTemp(t.TempDir(), "backing-*")
			if err != nil {
				t.Fatal(err)
			}
			file := &tracedLoopFile{File: f, syncErrors: tc.syncErrors, closeError: closeErr}
			l := &loopBackend{f: file, size: 512}
			if n, err := l.WriteAt([]byte("data"), 0); n != 4 || err != nil {
				t.Fatalf("WriteAt = %d, %v", n, err)
			}
			witnesses := 0
			for i, want := range tc.wantFlush {
				err := l.Flush()
				if !errors.Is(err, want) || (want == nil && err != nil) {
					t.Fatalf("Flush %d = %v, want %v", i, err, want)
				}
				if err == nil {
					witnesses++
				}
				if i == 0 && witnesses != 0 {
					t.Fatal("failed Flush recorded as durable")
				}
			}
			if witnesses != len(tc.wantFlush)-1 {
				t.Fatalf("durability witnesses = %d, want %d", witnesses, len(tc.wantFlush)-1)
			}
			if err := l.Close(); !errors.Is(err, tc.wantClose) {
				t.Fatalf("Close = %v, want %v", err, tc.wantClose)
			}
			if strings.Join(file.trace, ",") != strings.Join(tc.wantTrace, ",") {
				t.Fatalf("trace = %v, want %v", file.trace, tc.wantTrace)
			}
		})
	}
}
