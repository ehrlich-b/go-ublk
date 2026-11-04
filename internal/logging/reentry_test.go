package logging

import (
	"bytes"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type nestedStringer struct{ logger *Logger }

func (s nestedStringer) String() string {
	s.logger.Info("inner")
	return "value"
}

type countingStringer struct{ calls *atomic.Int32 }

func (s countingStringer) String() string {
	s.calls.Add(1)
	return "value"
}

func TestStructuredLoggingReentry(t *testing.T) {
	var buf bytes.Buffer
	logger := NewLogger(&Config{Level: LevelInfo, Output: &buf, NoTimestamp: true})
	done := make(chan struct{})
	go func() {
		logger.Info("outer", "key", nestedStringer{logger}, "ignored")
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("nested logging did not complete")
	}
	if got, want := buf.String(), "[INFO] inner\n[INFO] outer key=value\n"; got != want {
		t.Fatalf("output = %q, want %q", got, want)
	}
}

func TestSuppressedStructuredDebugDoesNotFormat(t *testing.T) {
	var buf bytes.Buffer
	var calls atomic.Int32
	logger := NewLogger(&Config{Level: LevelInfo, Output: &buf, NoTimestamp: true})
	logger.Debug("hidden", "key", countingStringer{&calls})
	if calls.Load() != 0 || buf.Len() != 0 {
		t.Fatalf("suppressed debug formatted %d values, output %q", calls.Load(), buf.String())
	}
}

func TestConcurrentStructuredRecords(t *testing.T) {
	var buf bytes.Buffer
	logger := NewLogger(&Config{Level: LevelInfo, Output: &buf, NoTimestamp: true})
	const count = 64
	start := make(chan struct{})
	var ready, done sync.WaitGroup
	ready.Add(count)
	done.Add(count)
	for i := 0; i < count; i++ {
		go func(i int) {
			defer done.Done()
			ready.Done()
			<-start
			logger.Info("record", "id", i)
		}(i)
	}
	ready.Wait()
	close(start)
	done.Wait()
	lines := strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n")
	if len(lines) != count {
		t.Fatalf("got %d records, want %d: %q", len(lines), count, buf.String())
	}
	seen := make(map[string]bool, count)
	for _, line := range lines {
		seen[line] = true
	}
	for i := 0; i < count; i++ {
		if !seen[fmt.Sprintf("[INFO] record id=%d", i)] {
			t.Errorf("missing intact record %d", i)
		}
	}
}
