// Package powercut explores losses of accepted writes during deterministic
// recovery. A unit is one write record, even if it overlaps another write.
package powercut

import (
	"bytes"
	"fmt"
)

// A Stream encodes as a JSON array. Data is base64, offsets are in bytes.
type Stream []Record

type Record struct {
	Op     string `json:"op"`
	Offset int64  `json:"offset,omitempty"`
	Data   []byte `json:"data,omitempty"`
	Text   string `json:"text,omitempty"`
}

const (
	Write  = "write"
	Flush  = "flush"
	FUA    = "fua-write"
	Marker = "marker"
)

type patch struct {
	offset int64
	data   []byte
	unit   int // -1 for an unconditional write
}

// Epoch describes a cut immediately before a flush or at the end of a stream.
// The stable prefix is shared by all recovery runs.
type Epoch struct {
	base   []byte
	writes []patch
	units  int
}

func (e Epoch) Units() int  { return e.units }
func (e Epoch) Size() int64 { return int64(len(e.base)) }

// Split returns one epoch per flush plus the final epoch, including empty
// epochs. FUA persists just its own bytes in issue order. Markers are inert.
// Split takes a snapshot so callers may reuse the input buffers.
func Split(base []byte, stream Stream) ([]Epoch, error) {
	e := Epoch{base: bytes.Clone(base)}
	var epochs []Epoch
	for i, r := range stream {
		switch r.Op {
		case Write, FUA:
			if r.Offset < 0 || len(r.Data) == 0 || r.Offset > e.Size()-int64(len(r.Data)) || r.Text != "" {
				return nil, fmt.Errorf("invalid write at record %d", i)
			}
			unit := -1
			if r.Op == Write {
				unit = e.units
				e.units++
			}
			e.writes = append(e.writes, patch{r.Offset, bytes.Clone(r.Data), unit})
		case Flush, Marker:
			if r.Offset != 0 || len(r.Data) != 0 || r.Op == Flush && r.Text != "" {
				return nil, fmt.Errorf("invalid %s at record %d", r.Op, i)
			}
			if r.Op == Flush {
				epochs = append(epochs, e)
				stable := bytes.Clone(e.base)
				for _, w := range e.writes {
					copy(stable[w.offset:], w.data)
				}
				e = Epoch{base: stable}
			}
		default:
			return nil, fmt.Errorf("unknown operation %q at record %d", r.Op, i)
		}
	}
	return append(epochs, e), nil
}

// Decision records the first observation of a write. Unit indexes ordinary
// writes within this epoch, starting at zero.
type Decision struct {
	Unit   int
	Landed bool
}

// Materialize constructs an independent pre-recovery image in issue order.
// Unspecified units are lost.
func (e Epoch) Materialize(path []Decision) []byte {
	landed := make([]bool, e.units)
	for _, d := range path {
		landed[d.Unit] = d.Landed
	}
	data := bytes.Clone(e.base)
	for _, w := range e.writes {
		if w.unit < 0 || landed[w.unit] {
			copy(data[w.offset:], w.data)
		}
	}
	return data
}
