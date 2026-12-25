package ext4

import (
	"bytes"
	"reflect"
	"testing"

	"ublk.ehrlich.dev/go-ublk/powercut"
)

func TestJournalReplay(t *testing.T) {
	l, err := NewLab()
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	data := bytes.Repeat([]byte("Z"), 2500)
	tx, err := l.Generate(data, "mkdir /new", "write payload /new/file")
	if err != nil {
		t.Fatal(err)
	}
	s := tx.Stream(true)
	epochs, err := powercut.Split(tx.Before, s)
	if err != nil {
		t.Fatal(err)
	}
	if len(epochs) != 2 || epochs[1].Units() != 1 || len(tx.Stream(false)) != len(s)-1 {
		t.Fatal("commit barrier")
	}
	read := func(im *powercut.Image) (Outcome, error) { return l.Lazy(im, "/new/file", "/d1/f0") }
	runs, err := powercut.Explore(epochs[1], read)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 2 {
		t.Fatalf("%d paths", len(runs))
	}
	for i, base := range [][]byte{tx.Before, tx.After} {
		plain, err := l.Plain(base, "/new/file", "/d1/f0")
		if err != nil {
			t.Fatal(err)
		}
		got := runs[i].Outcome
		if got.Exit != 0 || !reflect.DeepEqual(plain, got) {
			t.Fatalf("commit=%d exit=%d tree=%x, expected %x", i, got.Exit, got.Tree, plain.Tree)
		}
	}
	if _, ok := runs[0].Outcome.Files["/new/file"]; ok || !bytes.Equal(runs[1].Outcome.Files["/new/file"], data) {
		t.Fatal("repair failed to change the observed bytes")
	}
}

// Replay a transaction whose descriptor and commit landed but whose copy
// of the superblock was lost. Both drivers must observe the failed repair.
func TestUnreadableAfterReplay(t *testing.T) {
	l, err := NewLab()
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	tx, err := l.Generate(nil, "write payload /empty")
	if err != nil {
		t.Fatal(err)
	}
	epochs, err := powercut.Split(tx.Before, tx.Stream(false))
	if err != nil {
		t.Fatal(err)
	}
	e := epochs[0]
	path := []powercut.Decision{{Unit: 1, Landed: true}, {Unit: 2, Landed: true}, {Unit: e.Units() - 1, Landed: true}}
	want, err := l.Plain(e.Materialize(path), "/empty")
	if err != nil {
		t.Fatal(err)
	}
	got, err := l.Lazy(e.NewImage(path), "/empty")
	if err != nil {
		t.Fatal(err)
	}
	if got.Exit == 0 || len(got.Errors) == 0 || !reflect.DeepEqual(got, want) {
		t.Fatalf("lazy %+v, plain %+v", got, want)
	}
}

func TestNamedFileReadBranches(t *testing.T) {
	l, err := NewLab()
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	tx, err := l.Generate(nil, "write payload /empty")
	if err != nil {
		t.Fatal(err)
	}
	// Change just a data byte in f0. Observing metadata alone cannot
	// distinguish the two contents. cat must use the same lazy image.
	off := bytes.Index(tx.Before, bytes.Repeat([]byte("A"), BlockSize))
	epochs, err := powercut.Split(tx.Before, powercut.Stream{{Op: powercut.Write, Offset: int64(off), Data: []byte("!")}})
	if err != nil {
		t.Fatal(err)
	}
	runs, err := powercut.Explore(epochs[0], func(im *powercut.Image) (Outcome, error) { return l.Lazy(im, "/d1/f0") })
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 2 || runs[0].Outcome.Tree == runs[1].Outcome.Tree {
		t.Fatal("lost a file observation")
	}
	for i, b := range []byte{'A', '!'} {
		data := runs[i].Outcome.Files["/d1/f0"]
		if len(data) != 3000 || data[0] != b {
			t.Fatalf("wrong contents for leaf %d", i)
		}
	}
}
