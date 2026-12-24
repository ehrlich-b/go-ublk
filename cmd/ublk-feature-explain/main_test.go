package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	ublk "ublk.ehrlich.dev/go-ublk"
)

func TestRun(t *testing.T) {
	var out bytes.Buffer
	if err := run([]string{"-requested", "0x8000000000000000", "-supported", "testdata/unknown.json"}, &out); err != nil {
		t.Fatal(err)
	}
	var got ublk.FeatureExplanation
	if err := json.Unmarshal(out.Bytes(), &got); err != nil || got.Unknown != 1<<63 || got.Effective != 1<<63|64 {
		t.Fatalf("%+v: %v", got, err)
	}
	for _, input := range []string{`{}`, `{"flags":0,"known":null}`, `{"flags":0,"known":true} {}`, `{"flags":-1,"known":true}`, `{"flags":0,"known":true,"extra":1}`} {
		p := filepath.Join(t.TempDir(), "report.json")
		if err := os.WriteFile(p, []byte(input), 0600); err != nil {
			t.Fatal(err)
		}
		if err := run([]string{"-requested", "0", "-supported", p}, &out); err == nil {
			t.Errorf("accepted %s", input)
		}
	}
	if err := run([]string{"-requested", "bad", "-supported", "testdata/unknown.json"}, &out); err == nil {
		t.Error("accepted bad flags")
	}
}

// -h lists the flags and is not an error; the documentation check reads them.
func TestHelp(t *testing.T) {
	var out bytes.Buffer
	if err := run([]string{"-h"}, &out); err != nil || out.Len() != 0 {
		t.Fatalf("-h: %v, stdout %q", err, out.String())
	}
}
