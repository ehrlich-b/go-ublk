package ublk_test

import (
	"crypto/sha256"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func sourceTreeDigest(t *testing.T, root string) string {
	t.Helper()
	h := sha256.New()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == filepath.Join(root, ".git") {
			return filepath.SkipDir
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		fmt.Fprintf(h, "%s %s\n", rel, d.Type())
		if d.Type().IsRegular() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			h.Write(data)
		} else if d.Type()&os.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			fmt.Fprint(h, target)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

func TestCrossBuildContract(t *testing.T) {
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	// The contract hashes its source tree, so keep it separate from packages
	// that create temporary files in the checkout during parallel test runs.
	checkout := root
	root = filepath.Join(t.TempDir(), "source")
	clone := exec.Command("git", "clone", "--quiet", "--no-hardlinks", checkout, root)
	if output, err := clone.CombinedOutput(); err != nil {
		t.Fatalf("clone source: %v: %s", err, output)
	}
	// Exercise the working script, including changes not yet committed.
	scriptPath := filepath.Join("scripts", "check-cross-build.sh")
	scriptData, err := os.ReadFile(filepath.Join(checkout, scriptPath))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, scriptPath), scriptData, 0755); err != nil {
		t.Fatal(err)
	}
	fake := t.TempDir()
	log := filepath.Join(fake, "calls")
	goPath := filepath.Join(fake, "go")
	script := `#!/bin/sh
if [ "$1" = version ]; then echo fake-go; exit 0; fi
printf '%s %s %s %s\n' "$GOOS" "$GOARCH" "$CGO_ENABLED" "$*" >> "$CALL_LOG"
if [ "${FAIL_ARCH:-}" = "$GOARCH" ]; then exit 37; fi
while [ "$#" -gt 0 ]; do
  if [ "$1" = -o ]; then shift; printf artifact > "$1"; break; fi
  shift
done
`
	if err := os.WriteFile(goPath, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	for _, fail := range []string{"", "amd64", "arm64"} {
		t.Run("fail_"+fail, func(t *testing.T) {
			if err := os.WriteFile(log, nil, 0600); err != nil {
				t.Fatal(err)
			}
			before := sourceTreeDigest(t, root)
			cmd := exec.Command("bash", "scripts/check-cross-build.sh", t.TempDir())
			cmd.Dir = root
			cmd.Env = append(os.Environ(), "PATH="+fake+string(os.PathListSeparator)+os.Getenv("PATH"), "CALL_LOG="+log, "FAIL_ARCH="+fail)
			out, err := cmd.CombinedOutput()
			if after := sourceTreeDigest(t, root); after != before {
				t.Fatal("build modified source tree")
			}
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
	t.Run("output_symlinks_into_source", func(t *testing.T) {
		inside, err := os.MkdirTemp(root, "cross-build-test-")
		if err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(inside)
		for _, target := range []string{"amd64", "arm64", "amd64/go-ublk.a"} {
			t.Run(target, func(t *testing.T) {
				out := t.TempDir()
				link := filepath.Join(out, target)
				if err := os.MkdirAll(filepath.Dir(link), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(inside, link); err != nil {
					t.Fatal(err)
				}
				before := sourceTreeDigest(t, root)
				cmd := exec.Command("bash", "scripts/check-cross-build.sh", out)
				cmd.Dir = root
				cmd.Env = append(os.Environ(), "PATH="+fake+string(os.PathListSeparator)+os.Getenv("PATH"), "CALL_LOG="+log)
				output, err := cmd.CombinedOutput()
				if e, ok := err.(*exec.ExitError); !ok || e.ExitCode() != 2 {
					t.Fatalf("expected exit 2, got %v: %s", err, output)
				}
				if after := sourceTreeDigest(t, root); after != before {
					t.Fatal("build modified source tree")
				}
			})
		}
	})
}
