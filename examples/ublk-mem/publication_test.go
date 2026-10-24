package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestCompressionDemo_PublicationFailurePreservesPair(t *testing.T) {
	output := t.TempDir()
	reportPath, htmlPath := filepath.Join(output, "report.json"), filepath.Join(output, "index.html")
	oldJSON, oldHTML := []byte("old report\n"), []byte("old HTML\n")
	if err := os.WriteFile(reportPath, oldJSON, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(htmlPath, oldHTML, 0444); err != nil {
		t.Fatal(err)
	}
	err := runCompressionDemo(output)
	report, readErr := os.ReadFile(reportPath)
	if readErr != nil {
		t.Fatal(readErr)
	}
	html, readErr := os.ReadFile(htmlPath)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if err != nil {
		if string(report) != string(oldJSON) || string(html) != string(oldHTML) {
			t.Fatalf("publication failed but changed the previous pair: %v", err)
		}
	} else {
		var got demoReport
		if json.Unmarshal(report, &got) != nil || got.Kind != "In-memory backend demo" || string(html) == string(oldHTML) {
			t.Fatal("publication succeeded without a complete new pair")
		}
	}
}

func TestCompressionDemo_PublicationStagingFailure(t *testing.T) {
	for _, existing := range []bool{false, true} {
		t.Run(fmt.Sprint(existing), func(t *testing.T) {
			parent := t.TempDir()
			output := filepath.Join(parent, "demo")
			if existing {
				if err := os.Mkdir(output, 0755); err != nil {
					t.Fatal(err)
				}
				for _, name := range []string{"report.json", "index.html"} {
					if err := os.WriteFile(filepath.Join(output, name), []byte("old "+name), 0644); err != nil {
						t.Fatal(err)
					}
				}
			}
			var writeErr error
			err := publishDemoDirectory(output, func(staged string) error {
				if err := os.WriteFile(filepath.Join(staged, "report.json"), []byte("new report"), 0644); err != nil {
					t.Fatal(err)
				}
				// A real HTML write error after JSON has been staged.
				if err := os.Mkdir(filepath.Join(staged, "index.html"), 0755); err != nil {
					t.Fatal(err)
				}
				writeErr = os.WriteFile(filepath.Join(staged, "index.html"), []byte("new HTML"), 0644)
				return writeErr
			})
			if writeErr == nil || !errors.Is(err, writeErr) {
				t.Fatalf("HTML failure was lost: %v / %v", err, writeErr)
			}
			if existing {
				for _, name := range []string{"report.json", "index.html"} {
					data, err := os.ReadFile(filepath.Join(output, name))
					if err != nil || string(data) != "old "+name {
						t.Fatalf("previous %s changed: %s / %v", name, data, err)
					}
				}
			} else if _, err := os.Stat(output); !os.IsNotExist(err) {
				t.Fatalf("failed first publication left output: %v", err)
			}
			entries, err := os.ReadDir(parent)
			want := 0
			if existing {
				want = 1
			}
			if err != nil || len(entries) != want {
				t.Fatalf("staging files leaked: %v / %v", entries, err)
			}
		})
	}
}

func TestCompressionDemo_PublicationExchangesGeneration(t *testing.T) {
	output := filepath.Join(t.TempDir(), "demo")
	publish := func(value string) {
		t.Helper()
		if err := publishDemoDirectory(output, func(staged string) error {
			for _, name := range []string{"report.json", "index.html"} {
				if err := os.WriteFile(filepath.Join(staged, name), []byte(value), 0644); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	publish("first")
	publish("second")
	for _, name := range []string{"report.json", "index.html"} {
		data, err := os.ReadFile(filepath.Join(output, name))
		if err != nil || string(data) != "second" {
			t.Fatalf("incomplete replacement: %q / %v", data, err)
		}
	}
	// Refuse an unrelated entry without replacing or deleting any user data.
	extra := filepath.Join(output, "notes.txt")
	if err := os.WriteFile(extra, []byte("keep me"), 0644); err != nil {
		t.Fatal(err)
	}
	called := false
	if err := publishDemoDirectory(output, func(string) error { called = true; return nil }); err == nil || called {
		t.Fatalf("unrelated entry accepted: %v", err)
	}
	data, err := os.ReadFile(extra)
	if err != nil || string(data) != "keep me" {
		t.Fatalf("unrelated entry changed: %q / %v", data, err)
	}
}
