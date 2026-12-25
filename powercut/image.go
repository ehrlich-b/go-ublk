package powercut

import (
	"errors"
	"io"
	"slices"
)

// Image is a serial, fixed-size view for one recovery and its observations.
// Reads record visible choices once. Repair writes never force a choice.
type Image struct {
	epoch      Epoch
	overlay    []patch
	path       []Decision
	choices    map[int]bool
	assignment map[int]bool
}

// NewImage uses the supplied choices on first read, defaulting to lost.
func (e Epoch) NewImage(assignment []Decision) *Image {
	im := &Image{epoch: e, choices: make(map[int]bool), assignment: make(map[int]bool)}
	for _, d := range assignment {
		im.assignment[d.Unit] = d.Landed
	}
	return im
}

func (im *Image) Size() int64           { return im.epoch.Size() }
func (im *Image) Decisions() []Decision { return slices.Clone(im.path) }

func (im *Image) landed(unit int) bool {
	if unit < 0 {
		return true
	}
	v, ok := im.choices[unit]
	if !ok {
		v = im.assignment[unit]
		im.choices[unit] = v
		im.path = append(im.path, Decision{Unit: unit, Landed: v})
	}
	return v
}

func (im *Image) ReadAt(dst []byte, off int64) (int, error) {
	if off < 0 {
		return 0, errors.New("negative read offset")
	}
	if len(dst) == 0 {
		return 0, nil
	}
	if off >= im.Size() {
		return 0, io.EOF
	}
	n := copy(dst, im.epoch.base[off:])
	// Visit newest first. A later write can hide even part of an older
	// version. Consult a choice only for a byte still visible to this read.
	var covered []bool
	for _, writes := range [][]patch{im.overlay, im.epoch.writes} {
		for i := len(writes) - 1; i >= 0; i-- {
			w := writes[i]
			lo := max(off, w.offset)
			hi := min(off+int64(n), w.offset+int64(len(w.data)))
			if hi <= lo {
				continue
			}
			if covered == nil {
				covered = make([]bool, n)
			}
			for lo < hi && covered[lo-off] {
				lo++
			}
			if lo == hi || !im.landed(w.unit) {
				continue
			}
			for j := lo; j < hi; j++ {
				if covered[j-off] {
					continue
				}
				dst[j-off] = w.data[j-w.offset]
				covered[j-off] = true
			}
		}
	}
	if n < len(dst) {
		return n, io.EOF
	}
	return n, nil
}

func (im *Image) WriteAt(src []byte, off int64) (int, error) {
	if off < 0 || off > im.Size()-int64(len(src)) {
		return 0, io.ErrShortWrite
	}
	im.overlay = append(im.overlay, patch{off, slices.Clone(src), -1})
	return len(src), nil
}
