package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ublk.ehrlich.dev/go-ublk/powercut"
	"ublk.ehrlich.dev/go-ublk/powercut/ext4"
)

func TestMissingOutcomeSavesCrashImage(t *testing.T) {
	epochs, err := powercut.Split([]byte("old"), powercut.Stream{{Op: powercut.Write, Data: []byte("new")}})
	if err != nil {
		t.Fatal(err)
	}
	e := epochs[0]
	brute, err := powercut.BruteForce(e, func(b []byte) (ext4.Outcome, error) {
		return ext4.Outcome{Tree: [32]byte{b[0]}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	err = compare(e, brute[:1], brute, dir)
	if err == nil || !strings.Contains(err.Error(), "mask=0x1") {
		t.Fatalf("missing image not reported: %v", err)
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1 {
		t.Fatalf("witness files: %v, %v", files, err)
	}
	b, err := os.ReadFile(filepath.Join(dir, files[0].Name()))
	if err != nil || string(b) != "new" {
		t.Fatalf("witness %q, %v", b, err)
	}
}
