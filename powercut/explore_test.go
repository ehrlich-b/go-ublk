package powercut

import (
	"bytes"
	"encoding/json"
	"io"
	"reflect"
	"slices"
	"testing"
)

func TestEpochs(t *testing.T) {
	var stream Stream
	err := json.Unmarshal([]byte(`[
		{"op":"write","offset":1,"data":"YWI="},
		{"op":"marker","text":"phase"},
		{"op":"fua-write","offset":2,"data":"Wg=="},
		{"op":"flush"},
		{"op":"write","offset":1,"data":"Yw=="},
		{"op":"write","offset":1,"data":"ZA=="}
	]`), &stream)
	if err != nil {
		t.Fatal(err)
	}
	base := []byte("....")
	epochs, err := Split(base, stream)
	if err != nil {
		t.Fatal(err)
	}
	base[0] = '!'
	stream[0].Data[0] = '!'
	if len(epochs) != 2 || epochs[0].Units() != 1 || epochs[1].Units() != 2 {
		t.Fatal("wrong epoch boundaries")
	}
	for i, want := range [][]string{{"..Z.", ".aZ."}, {".aZ.", ".cZ.", ".dZ.", ".dZ."}} {
		runs, err := BruteForce(epochs[i], func(data []byte) (string, error) { return string(data), nil })
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, run := range runs {
			got = append(got, run.Outcome)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("epoch %d: %v, want %v", i, got, want)
		}
	}
	runs, err := Explore(epochs[1], func(im *Image) (string, error) {
		buf := make([]byte, 4)
		_, err := im.ReadAt(buf, 0)
		return string(buf), err
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []Run[string]{
		{[]Decision{{1, false}, {0, false}}, ".aZ."},
		{[]Decision{{1, false}, {0, true}}, ".cZ."},
		{[]Decision{{1, true}}, ".dZ."},
	}
	if !reflect.DeepEqual(runs, want) {
		t.Fatalf("version paths: %v", runs)
	}
}

func TestAdaptiveReads(t *testing.T) {
	// A one-byte selector sends recovery to one of two addresses.
	stream := Stream{}
	for i := range 12 {
		stream = append(stream, Record{Op: Write, Offset: int64(i), Data: []byte{1}})
	}
	epochs, err := Split(make([]byte, 12), stream)
	if err != nil {
		t.Fatal(err)
	}
	read := func(r io.ReaderAt) ([2]byte, error) {
		var b [2]byte
		if _, err := r.ReadAt(b[:1], 0); err != nil {
			return b, err
		}
		_, err := r.ReadAt(b[1:], 1+int64(b[0]))
		return b, err
	}
	lazy, err := Explore(epochs[0], func(im *Image) ([2]byte, error) { return read(im) })
	if err != nil || len(lazy) != 4 {
		t.Fatalf("lazy %v, %v", lazy, err)
	}
	brute, err := BruteForce(epochs[0], func(data []byte) ([2]byte, error) { return read(bytes.NewReader(data)) })
	if err != nil || len(brute) != 4096 {
		t.Fatalf("brute %d, %v", len(brute), err)
	}
	for mask, b := range brute {
		run := lazy[2*b.Outcome[0]+b.Outcome[1]]
		if run.Outcome != b.Outcome || len(run.Path) != 2 || run.Path[1].Unit != int(1+b.Outcome[0]) {
			t.Fatalf("mask %x, leaf %v, want %v", mask, run, b.Outcome)
		}
	}
}

func TestOverlayAndPartialReads(t *testing.T) {
	epochs, err := Split([]byte("....."), Stream{
		{Op: Write, Data: []byte("abc")},
		{Op: Write, Offset: 2, Data: []byte("XYZ")},
	})
	if err != nil {
		t.Fatal(err)
	}
	e := epochs[0]
	im := e.NewImage([]Decision{{0, true}, {1, true}})
	repair := []byte("rr")
	if _, err := im.WriteAt(repair, 1); err != nil {
		t.Fatal(err)
	}
	repair[0] = '!'
	buf := make([]byte, 6)
	if _, err := im.ReadAt(buf[:2], 1); err != nil || string(buf[:2]) != "rr" || len(im.Decisions()) != 0 {
		t.Fatal("covered read made a decision or lost repair")
	}
	for range 2 {
		n, err := im.ReadAt(buf, 0)
		if n != 5 || err != io.EOF || string(buf[:5]) != "arrYZ" || len(im.Decisions()) != 2 {
			t.Fatalf("%q, %v, %v", buf, err, im.Decisions())
		}
	}
	if _, err := im.WriteAt(repair, 4); err != io.ErrShortWrite {
		t.Fatal(err)
	}
	if _, err := e.NewImage(nil).ReadAt(buf[:5], 0); err != nil || string(buf[:5]) != "....." {
		t.Fatal("overlay leaked")
	}
}

func TestInvalidStreamAndReplay(t *testing.T) {
	for _, r := range []Record{{Op: Write}, {Op: FUA, Offset: -1, Data: []byte("!")}, {Op: Write, Offset: 1 << 62, Data: []byte("!")}, {Op: Flush, Offset: 1}, {Op: "other"}} {
		if _, err := Split([]byte("."), Stream{r}); err == nil {
			t.Fatalf("accepted %v", r)
		}
	}
	e, err := Split([]byte("."), Stream{{Op: Write, Data: []byte("!")}})
	if err != nil {
		t.Fatal(err)
	}
	read := true
	_, err = Explore(e[0], func(im *Image) (int, error) {
		if read {
			read = false
			return im.ReadAt(make([]byte, 1), 0)
		}
		return 0, nil
	})
	if err == nil {
		t.Fatal("divergent replay succeeded")
	}
}
