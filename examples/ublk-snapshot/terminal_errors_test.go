package main

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"
)

type TestTerminalCaptureWriterErrorsWriter struct {
	failAt   int
	attempts int
	err      error
}

func (w *TestTerminalCaptureWriterErrorsWriter) Write(p []byte) (int, error) {
	w.attempts++
	if w.attempts == w.failAt {
		return 0, w.err
	}
	return len(p), nil
}

func TestTerminalCaptureWriterErrors(t *testing.T) {
	result := receipt{Scope: "test scope", Comparisons: []comparison{{Left: "left-view", Right: "right-view", ChangedBlocks: 1, Blocks: []blockDiff{{Index: 17, ChangedBytes: 23}}}}}
	for _, tc := range []struct {
		call int
		name string
	}{{1, "header"}, {2, "pair"}, {3, "block"}, {4, "newline"}, {5, "footer"}} {
		t.Run(tc.name, func(t *testing.T) {
			sentinel := errors.New(fmt.Sprintf("write failure at call %d", tc.call))
			w := &TestTerminalCaptureWriterErrorsWriter{failAt: tc.call, err: sentinel}
			err := terminalCapture(w, result)
			if !errors.Is(err, sentinel) {
				t.Errorf("error = %v, want %v", err, sentinel)
			}
			if w.attempts != tc.call {
				t.Errorf("attempts = %d, want %d", w.attempts, tc.call)
			}
		})
	}
	t.Run("buffer", func(t *testing.T) {
		var out bytes.Buffer
		if err := terminalCapture(&out, result); err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"left-view", "right-view", "[17: 23 bytes]", result.Scope} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("output missing %q: %q", want, out.String())
			}
		}
		if !strings.HasSuffix(out.String(), "\n") {
			t.Errorf("output lacks trailing newline: %q", out.String())
		}
	})
}
