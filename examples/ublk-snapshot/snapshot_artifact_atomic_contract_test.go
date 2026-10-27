package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
)

func TestSnapshotArtifactAtomicContract(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "receipt.json")
	old := []byte("old complete receipt")
	if e := os.WriteFile(path, old, 0640); e != nil {
		t.Fatal(e)
	}
	sentinel := errors.New("render sentinel")
	e := writeArtifact(path, func(w io.Writer) error { _, _ = w.Write([]byte("partial")); return sentinel })
	if !errors.Is(e, sentinel) {
		t.Fatal(e)
	}
	got, e := os.ReadFile(path)
	if e != nil || !bytes.Equal(got, old) {
		t.Fatalf("render failure replaced previous artifact: %q err=%v", got, e)
	}
	entries, e := os.ReadDir(dir)
	if e != nil || len(entries) != 1 {
		t.Fatal("staging leak", entries, e)
	}
	if e := writeArtifact(path, func(w io.Writer) error { _, e := io.WriteString(w, "new complete"); return e }); e != nil {
		t.Fatal(e)
	}
	got, e = os.ReadFile(path)
	info, se := os.Stat(path)
	if e != nil || se != nil || string(got) != "new complete" || info.Mode().Perm() != 0640 {
		t.Fatal("replacement/permissions", string(got), e, se)
	}
	fresh := filepath.Join(dir, "new.json")
	if e := writeArtifact(fresh, func(w io.Writer) error { _, _ = w.Write([]byte("partial")); return sentinel }); !errors.Is(e, sentinel) {
		t.Fatal(e)
	}
	if _, e := os.Stat(fresh); !os.IsNotExist(e) {
		t.Fatal("failed first render published artifact")
	}
	if e := writeArtifact(fresh, func(w io.Writer) error { _, e := io.WriteString(w, "first"); return e }); e != nil {
		t.Fatal(e)
	}
	reference := filepath.Join(dir, "reference")
	if e := os.WriteFile(reference, nil, 0644); e != nil {
		t.Fatal(e)
	}
	info, e = os.Stat(fresh)
	refInfo, refErr := os.Stat(reference)
	if e != nil || refErr != nil || info.Mode().Perm() != refInfo.Mode().Perm() {
		t.Fatal("new file mode", e, refErr)
	}
}
func TestSnapshotArtifactAtomicContractRejectTargets(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if e := os.WriteFile(target, []byte("keep"), 0600); e != nil {
		t.Fatal(e)
	}
	link := filepath.Join(dir, "link")
	if e := os.Symlink(target, link); e != nil {
		t.Fatal(e)
	}
	for _, p := range []string{dir, link} {
		called := false
		e := writeArtifact(p, func(w io.Writer) error { called = true; _, e := io.WriteString(w, "bad"); return e })
		if e == nil || called {
			t.Fatal("invalid target reached renderer", p, e)
		}
	}
	data, e := os.ReadFile(target)
	if e != nil || string(data) != "keep" {
		t.Fatal("followed destination symlink", e)
	}
}

func TestSnapshotArtifactAtomicContractUmask(t *testing.T) {
	if os.Getenv("SNAPSHOT_UMASK_CHILD") == "1" {
		syscall.Umask(0077)
		dir := t.TempDir()
		if err := run(dir); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"receipt.json", "diff.html"} {
			info, err := os.Stat(filepath.Join(dir, name))
			if err != nil || info.Mode().Perm() != 0600 {
				t.Fatalf("%s mode: %v, error: %v", name, info, err)
			}
		}
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestSnapshotArtifactAtomicContractUmask$")
	cmd.Env = append(os.Environ(), "SNAPSHOT_UMASK_CHILD=1")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("umask subprocess: %v\n%s", err, output)
	}
}
