package ublk

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	traceMaxDocument = 64 << 10
	traceMaxSize     = 4096
	traceMaxOps      = 128
	traceMaxPayload  = 4096
)

type backendTrace struct {
	Size       int       `json:"size"`
	Operations []traceOp `json:"operations"`
}
type traceOp struct {
	Op     string `json:"op"`
	Offset int64  `json:"offset"`
	Length int64  `json:"length,omitempty"`
	Data   string `json:"data,omitempty"`
	Want   string `json:"want"`
	N      int    `json:"n"`
	Error  string `json:"error,omitempty"`
}

// The document limit bounds JSON decoder allocations before any decoded fields are trusted.
func readBackendTrace(r io.Reader) (backendTrace, error) {
	var tr backendTrace
	b, err := io.ReadAll(io.LimitReader(r, traceMaxDocument+1))
	if err != nil {
		return tr, err
	}
	if len(b) > traceMaxDocument {
		return tr, errors.New("trace document too large")
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err = d.Decode(&tr); err != nil {
		return tr, err
	}
	if err = d.Decode(new(interface{})); err != io.EOF {
		return tr, errors.New("trailing JSON")
	}
	if tr.Size < 1 || tr.Size > traceMaxSize || len(tr.Operations) > traceMaxOps {
		return tr, errors.New("trace size or operation count out of bounds")
	}
	for i, op := range tr.Operations {
		switch op.Op {
		case "read", "write", "discard", "zero":
		default:
			return tr, fmt.Errorf("operation %d: unknown operation %q", i, op.Op)
		}
		if op.Length < 0 || op.Length > traceMaxPayload || len(op.Data) > 2*traceMaxPayload || len(op.Want) != 2*tr.Size {
			return tr, fmt.Errorf("operation %d: size out of bounds", i)
		}
		if _, err := hex.DecodeString(op.Data); err != nil {
			return tr, fmt.Errorf("operation %d: data: %w", i, err)
		}
		if _, err := hex.DecodeString(op.Want); err != nil {
			return tr, fmt.Errorf("operation %d: want: %w", i, err)
		}
		if op.Error != "" && op.Error != "invalid" {
			return tr, fmt.Errorf("operation %d: unknown error", i)
		}
	}
	return tr, nil
}

func replayBackendTrace(tr backendTrace) error {
	b := NewMockBackend(int64(tr.Size))
	model := make([]byte, tr.Size)
	for i, op := range tr.Operations {
		data, _ := hex.DecodeString(op.Data)
		expected, _ := hex.DecodeString(op.Want)
		var gotN, modelN int
		var gotErr, modelErr error
		switch op.Op {
		case "read":
			got := bytes.Repeat([]byte{0xcc}, int(op.Length))
			want := bytes.Repeat([]byte{0xcc}, int(op.Length))
			gotN, gotErr = b.ReadAt(got, op.Offset)
			if op.Offset < 0 {
				modelErr = ErrInvalidParameters
			} else if op.Offset < int64(len(model)) {
				modelN = copy(want, model[op.Offset:])
			}
			if !bytes.Equal(got, want) {
				return fmt.Errorf("operation %d: read bytes %x != %x", i, got, want)
			}
		case "write":
			gotN, gotErr = b.WriteAt(data, op.Offset)
			if op.Offset < 0 || op.Offset >= int64(len(model)) {
				modelErr = ErrInvalidParameters
			} else {
				modelN = copy(model[op.Offset:], data)
			}
		case "discard", "zero":
			if op.Op == "discard" {
				gotErr = b.Discard(op.Offset, op.Length)
			} else {
				gotErr = b.WriteZeroes(op.Offset, op.Length)
			}
			if op.Offset < 0 {
				modelErr = ErrInvalidParameters
			} else {
				for j := int64(0); j < op.Length && op.Offset < int64(len(model)) && j < int64(len(model))-op.Offset; j++ {
					model[op.Offset+j] = 0
				}
			}
		}
		if gotN != modelN || !errors.Is(gotErr, modelErr) || !errors.Is(modelErr, gotErr) {
			return fmt.Errorf("operation %d: result (%d, %v) != model (%d, %v)", i, gotN, gotErr, modelN, modelErr)
		}
		if gotN != op.N || (op.Error == "invalid") != errors.Is(gotErr, ErrInvalidParameters) {
			return fmt.Errorf("operation %d: unexpected result (%d, %v)", i, gotN, gotErr)
		}
		snapshot := make([]byte, tr.Size)
		n, err := b.ReadAt(snapshot, 0)
		if n != tr.Size || err != nil || !bytes.Equal(snapshot, model) || !bytes.Equal(model, expected) {
			return fmt.Errorf("operation %d: state %x model %x expected %x", i, snapshot, model, expected)
		}
	}
	return nil
}

func TestBackendTraceReplay(t *testing.T) {
	paths, err := filepath.Glob("testdata/backend-traces/*.json")
	if err != nil || len(paths) == 0 {
		t.Fatalf("traces: %v", err)
	}
	for _, path := range paths {
		t.Run(filepath.Base(path), func(t *testing.T) {
			f, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			tr, err := readBackendTrace(f)
			if err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 2; i++ {
				if err := replayBackendTrace(tr); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
	t.Run("negative-controls", func(t *testing.T) {
		f, err := os.Open(paths[0])
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		tr, err := readBackendTrace(f)
		if err != nil {
			t.Fatal(err)
		}
		original := tr.Operations[0]
		tr.Operations[0].Want = "ff" + original.Want[2:]
		if replayBackendTrace(tr) == nil {
			t.Fatal("changed expected byte accepted")
		}
		tr.Operations[0] = original
		tr.Operations[0].Offset++
		if replayBackendTrace(tr) == nil {
			t.Fatal("changed offset accepted")
		}
	})
	t.Run("invalid-input", func(t *testing.T) {
		cases := []string{`{"size":1,"operations":[{"op":"bogus","want":"00"}]}`, `{"size":4097}`, `{"size":1,"operations":[{"op":"read","length":4097,"want":"00"}]}`, `{"size":1,"operations":[` + strings.Repeat(`{"op":"read","want":"00"},`, 128) + `{"op":"read","want":"00"}]}`, `{"size":1,"operations":[{"op":"write","data":"` + strings.Repeat("aa", traceMaxPayload+1) + `","want":"00"}]}`, strings.Repeat(" ", traceMaxDocument+1)}
		for _, s := range cases {
			if _, err := readBackendTrace(strings.NewReader(s)); err == nil {
				t.Fatal("invalid trace accepted")
			}
		}
	})
}
