package main

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"

	"github.com/ehrlich-b/go-ublk"
)

const (
	diskSize  = 16 << 20
	pageSize  = 4096
	pageCount = diskSize / pageSize
)

var (
	errFrozen = errors.New("snapshot is read-only")
	errRange  = errors.New("range outside disk")
	zeroPage  [pageSize]byte
)

type page [pageSize]byte

// Every view in a family uses the same lock, including reads, snapshot creation,
// refcounts and close. Pages are immutable after publication. This deliberately
// favors an auditable example over throughput or kernel-facing integration.
type pageStore struct {
	mu        sync.Mutex
	refs      map[*page]int
	views     int
	reclaimed int
}

type snapshotBackend struct {
	store  *pageStore
	pages  [pageCount]*page
	frozen bool
	closed bool
}

func newDisk() *snapshotBackend {
	return &snapshotBackend{store: &pageStore{refs: make(map[*page]int), views: 1}}
}

func (v *snapshotBackend) clone(frozen bool) (*snapshotBackend, error) {
	v.store.mu.Lock()
	defer v.store.mu.Unlock()
	if v.closed {
		return nil, os.ErrClosed
	}
	child := &snapshotBackend{store: v.store, pages: v.pages, frozen: frozen}
	for _, payload := range child.pages {
		if payload != nil {
			v.store.refs[payload]++
		}
	}
	v.store.views++
	return child, nil
}

func (v *snapshotBackend) snapshot() (*snapshotBackend, error) { return v.clone(true) }
func (v *snapshotBackend) fork() (*snapshotBackend, error)     { return v.clone(false) }

func validRange(offset, length int64) bool {
	return offset >= 0 && length >= 0 && offset <= diskSize && length <= diskSize-offset
}

// ReadAt follows io.ReaderAt: short reads return EOF; invalid offsets fail.
func (v *snapshotBackend) ReadAt(dst []byte, offset int64) (int, error) {
	v.store.mu.Lock()
	defer v.store.mu.Unlock()
	if v.closed {
		return 0, os.ErrClosed
	}
	if offset < 0 || offset > diskSize {
		return 0, errRange
	}
	length := min(len(dst), diskSize-int(offset))
	for done := 0; done < length; {
		position := int(offset) + done
		index, within := position/pageSize, position%pageSize
		n := min(pageSize-within, length-done)
		copy(dst[done:done+n], v.pageBytes(index)[within:within+n])
		done += n
	}
	if length < len(dst) {
		return length, io.EOF
	}
	return length, nil
}

// WriteAt rejects an out-of-range request in full; it never retains src.
func (v *snapshotBackend) WriteAt(src []byte, offset int64) (int, error) {
	v.store.mu.Lock()
	defer v.store.mu.Unlock()
	if err := v.writable(offset, int64(len(src))); err != nil {
		return 0, err
	}
	v.changeLocked(offset, int64(len(src)), src)
	return len(src), nil
}

func (v *snapshotBackend) writable(offset, length int64) error {
	if v.closed {
		return os.ErrClosed
	}
	if v.frozen {
		return errFrozen
	}
	if !validRange(offset, length) {
		return errRange
	}
	return nil
}

// changeLocked builds a replacement page, preserving untouched bytes on either
// side of a partial write/discard. An all-zero result becomes a sparse hole.
// nil src means zero the range. The store lock covers the entire request.
func (v *snapshotBackend) changeLocked(offset, length int64, src []byte) {
	for done := 0; int64(done) < length; {
		position := int(offset) + done
		index, within := position/pageSize, position%pageSize
		n := min(pageSize-within, int(length)-done)
		var next page
		copy(next[:], v.pageBytes(index))
		if src == nil {
			clear(next[within : within+n])
		} else {
			copy(next[within:within+n], src[done:done+n])
		}
		if !bytes.Equal(next[:], v.pageBytes(index)) {
			v.releaseLocked(v.pages[index])
			v.pages[index] = nil
			if !bytes.Equal(next[:], zeroPage[:]) {
				payload := new(page)
				*payload = next
				v.pages[index] = payload
				v.store.refs[payload] = 1
			}
		}
		done += n
	}
}

func (v *snapshotBackend) pageBytes(index int) []byte {
	if v.pages[index] == nil {
		return zeroPage[:]
	}
	return v.pages[index][:]
}

func (v *snapshotBackend) releaseLocked(payload *page) {
	if payload == nil {
		return
	}
	v.store.refs[payload]--
	if v.store.refs[payload] == 0 {
		delete(v.store.refs, payload)
		v.store.reclaimed++
	}
}

// Discard is deterministic zeroing in this example, including partial pages.
func (v *snapshotBackend) Discard(offset, length int64) error {
	v.store.mu.Lock()
	defer v.store.mu.Unlock()
	if err := v.writable(offset, length); err != nil {
		return err
	}
	v.changeLocked(offset, length, nil)
	return nil
}

// WriteZeroes has the same sparse representation as Discard.
func (v *snapshotBackend) WriteZeroes(offset, length int64) error {
	return v.Discard(offset, length)
}

// Size is fixed for the lifetime of every view.
func (v *snapshotBackend) Size() int64 { return diskSize }

// Flush is only a RAM synchronization point. It provides NO durable storage.
// This backend is used offline only; it is not advertised as a durable device.
func (v *snapshotBackend) Flush() error {
	v.store.mu.Lock()
	defer v.store.mu.Unlock()
	if v.closed {
		return os.ErrClosed
	}
	return nil
}

// Close drops this view; another view may still own its payloads. Idempotent.
func (v *snapshotBackend) Close() error {
	v.store.mu.Lock()
	defer v.store.mu.Unlock()
	if !v.closed {
		for index, payload := range v.pages {
			v.releaseLocked(payload)
			v.pages[index] = nil
		}
		v.closed = true
		v.store.views--
	}
	return nil
}

func (v *snapshotBackend) hashLocked() string {
	hash := sha256.New()
	for index := range v.pages {
		_, _ = hash.Write(v.pageBytes(index)) // hash.Hash.Write never returns an error.
	}
	return fmt.Sprintf("%x", hash.Sum(nil))
}

func (v *snapshotBackend) hash() (string, error) {
	v.store.mu.Lock()
	defer v.store.mu.Unlock()
	if v.closed {
		return "", os.ErrClosed
	}
	return v.hashLocked(), nil
}

var (
	_ ublk.Backend            = (*snapshotBackend)(nil)
	_ ublk.DiscardBackend     = (*snapshotBackend)(nil)
	_ ublk.WriteZeroesBackend = (*snapshotBackend)(nil)
)
