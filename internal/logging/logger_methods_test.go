package logging

import (
	"bytes"
	"fmt"
	"log"
	"os"
	"sync"
	"testing"
)

var allLevels = []LogLevel{LevelDebug, LevelInfo, LevelWarn, LevelError}

func TestLoggerMethodsEmitAtTheirLevel(t *testing.T) {
	methods := []struct {
		name  string
		level LogLevel
		emit  func(*Logger)
		want  string
	}{
		{"Debug", LevelDebug, func(l *Logger) { l.Debug("msg", "k", "v") }, "[DEBUG] msg k=v"},
		{"Info", LevelInfo, func(l *Logger) { l.Info("msg", "k", 1) }, "[INFO] msg k=1"},
		{"Warn", LevelWarn, func(l *Logger) { l.Warn("msg") }, "[WARN] msg"},
		{"Error", LevelError, func(l *Logger) { l.Error("msg", "k") }, "[ERROR] msg"},
		{"Debugf", LevelDebug, func(l *Logger) { l.Debugf("msg %d", 7) }, "[DEBUG] msg 7"},
		{"Infof", LevelInfo, func(l *Logger) { l.Infof("msg %s", "x") }, "[INFO] msg x"},
		{"Warnf", LevelWarn, func(l *Logger) { l.Warnf("msg %v", true) }, "[WARN] msg true"},
		{"Errorf", LevelError, func(l *Logger) { l.Errorf("msg %q", "x") }, "[ERROR] msg \"x\""},
		{"Printf", LevelInfo, func(l *Logger) { l.Printf("msg %s", "x") }, "[INFO] msg x"},
	}

	for _, m := range methods {
		for _, level := range allLevels {
			t.Run(fmt.Sprintf("%s/at%d", m.name, level), func(t *testing.T) {
				var buf bytes.Buffer
				logger := NewLogger(&Config{Level: level, Output: &buf, NoTimestamp: true})
				m.emit(logger)
				want := ""
				if m.level >= level {
					want = m.want + "\n"
				}
				if got := buf.String(); got != want {
					t.Fatalf("level %d output=%q want %q", level, got, want)
				}
			})
		}
	}
}

func TestDefaultCreatesAndReusesLogger(t *testing.T) {
	SetDefault(nil)
	t.Cleanup(func() { SetDefault(nil) })

	first := Default()
	if first == nil {
		t.Fatal("Default() returned nil")
	}
	if first.level != LevelInfo || first.logger.Writer() != os.Stderr || first.logger.Flags() != log.LstdFlags {
		t.Fatal("Default() did not use DefaultConfig")
	}
	if again := Default(); again != first {
		t.Fatal("Default() created a second logger")
	}

	var buf bytes.Buffer
	custom := NewLogger(&Config{Level: LevelDebug, Output: &buf, NoTimestamp: true})
	SetDefault(custom)
	if got := Default(); got != custom {
		t.Fatal("Default() ignored the logger installed by SetDefault")
	}
}

func TestDefaultIsSafeForConcurrentUse(t *testing.T) {
	SetDefault(nil)
	t.Cleanup(func() { SetDefault(nil) })

	const goroutines = 16
	loggers := make([]*Logger, goroutines)
	var wg sync.WaitGroup
	for i := range loggers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			loggers[i] = Default()
		}(i)
	}
	wg.Wait()

	for i, logger := range loggers {
		if logger == nil {
			t.Fatalf("goroutine %d got a nil logger", i)
		}
		if logger != loggers[0] {
			t.Fatalf("goroutine %d got a different logger than goroutine 0", i)
		}
	}
}
