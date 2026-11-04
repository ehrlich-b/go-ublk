package ublk_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCrossBuildContract(t *testing.T) {
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	fake := t.TempDir()
	log := filepath.Join(fake, "calls")
	goPath := filepath.Join(fake, "go")
	script := `#!/bin/sh
if [ "$1" = version ]; then echo fake-go; exit 0; fi
printf '%s %s %s %s\n' "$GOOS" "$GOARCH" "$CGO_ENABLED" "$*" >> "$CALL_LOG"
if [ "${FAIL_ARCH:-}" = "$GOARCH" ]; then exit 37; fi
`
	if err := os.WriteFile(goPath, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	for _, fail := range []string{"", "amd64", "arm64"} {
		t.Run("fail_"+fail, func(t *testing.T) {
			if err := os.WriteFile(log, nil, 0600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("bash", "scripts/check-cross-build.sh", t.TempDir())
			cmd.Dir = root
			cmd.Env = append(os.Environ(), "PATH="+fake+string(os.PathListSeparator)+os.Getenv("PATH"), "CALL_LOG="+log, "FAIL_ARCH="+fail)
			out, err := cmd.CombinedOutput()
			if fail == "" && err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			if fail != "" {
				if e, ok := err.(*exec.ExitError); !ok || e.ExitCode() != 37 {
					t.Fatalf("expected exit 37, got %v: %s", err, out)
				}
			}
			calls, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			s := string(calls)
			if !strings.Contains(s, "linux amd64 0 build") {
				t.Fatalf("missing amd64: %s", s)
			}
			if fail != "amd64" && !strings.Contains(s, "linux arm64 0 build") {
				t.Fatalf("missing arm64: %s", s)
			}
			if fail == "" && (strings.Count(s, "linux amd64 0 build") != 6 || strings.Count(s, "linux arm64 0 build") != 6) {
				t.Fatalf("unexpected calls: %s", s)
			}
		})
	}
}
