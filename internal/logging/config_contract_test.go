package logging

import (
	"bytes"
	"log"
	"os"
	"testing"
)

func TestLoggerConfigurationContract(t *testing.T) {
	var out bytes.Buffer
	l := NewLogger(&Config{Level: LevelDebug, Output: &out, NoTimestamp: true})
	if l.logger.Flags() != 0 || l.logger.Writer() != &out || l.level != LevelDebug {
		t.Fatal("explicit config lost")
	}
	l.Info("hello", "key", "value")
	if got := out.String(); got != "[INFO] hello key=value\n" {
		t.Fatalf("unstamped output=%q", got)
	}
	stamped := NewLogger(&Config{Level: LevelWarn, Output: &out})
	if stamped.logger.Flags() != log.LstdFlags || stamped.logger.Writer() != &out || stamped.level != LevelWarn {
		t.Fatal("timestamped config lost")
	}
	defaults := NewLogger(nil)
	if defaults.level != LevelInfo || defaults.logger.Writer() != os.Stderr || defaults.logger.Flags() != log.LstdFlags {
		t.Fatal("nil config defaults lost")
	}
	fallback := NewLogger(&Config{Level: LevelError, NoTimestamp: true})
	if fallback.level != LevelError || fallback.logger.Writer() != os.Stderr || fallback.logger.Flags() != 0 {
		t.Fatal("nil output fallback lost explicit options")
	}
}
