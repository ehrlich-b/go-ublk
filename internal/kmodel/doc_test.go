package kmodel

import (
	"crypto/sha256"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

const (
	docPath = "../../docs/KERNEL-MODEL.md"
	// envSource names a directory with <tag>/ublk_cmd.h and <tag>/ublk_drv.c.
	envSource = "GOUBLK_KMODEL_SRC"
	// envWriteDoc set to 1 rewrites the document's generated tables.
	envWriteDoc = "GOUBLK_KMODEL_WRITE_DOC"
)

func srcCells(src [3]Src) string {
	var b strings.Builder
	for _, s := range src {
		if s.Line == 0 {
			b.WriteString(" none |")
		} else {
			fmt.Fprintf(&b, " %d |", s.Line)
		}
	}
	return b.String()
}

func transitionTable() string {
	var b strings.Builder
	b.WriteString("| Name | From | To | Trigger | v6.12 ublk_drv.c line | v6.19.14 line | v7.4 line |\n| --- | --- | --- | --- | --- | --- | --- |\n")
	for _, t := range Transitions {
		fmt.Fprintf(&b, "| `%s` | %s | %s | %s |%s\n", t.Name, t.From, t.To, t.Trigger, srcCells(t.Src))
	}
	return b.String()
}

func commandTable() string {
	var b strings.Builder
	b.WriteString("| Command | Nr | What it does | Errors of its own | v6.12 ublk_drv.c line | v6.19.14 line | v7.4 line |\n| --- | --- | --- | --- | --- | --- | --- |\n")
	for _, c := range Commands {
		errs := strings.ReplaceAll(c.Errno, " ", ", ")
		if errs == "" {
			errs = "none"
		}
		fmt.Fprintf(&b, "| `%s` | %#02x | %s | %s |%s\n", c.Name, c.Nr, c.Doc, errs, srcCells(c.Case))
	}
	return b.String()
}

// TestDocTables keeps docs/KERNEL-MODEL.md in step with the model.
func TestDocTables(t *testing.T) {
	raw, err := os.ReadFile(docPath)
	if err != nil {
		t.Fatal(err)
	}
	doc := string(raw)
	for name, table := range map[string]string{"transitions": transitionTable(), "commands": commandTable()} {
		start, end := "<!-- "+name+":start -->\n", "<!-- "+name+":end -->"
		i, j := strings.Index(doc, start), strings.Index(doc, end)
		if i < 0 || j < i {
			t.Fatalf("no %s section in %s", name, docPath)
		}
		i += len(start)
		if doc[i:j] == table {
			continue
		}
		if os.Getenv(envWriteDoc) != "1" {
			t.Errorf("the %s table is out of date; run the test with %s=1", name, envWriteDoc)
		}
		doc = doc[:i] + table + doc[j:]
	}
	if os.Getenv(envWriteDoc) == "1" {
		if err := os.WriteFile(docPath, []byte(doc), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// TestEveryTransitionHasASource: a step may be missing from a version, but not
// from all, and every citation says what the line contains.
func TestEveryTransitionHasASource(t *testing.T) {
	check := func(name string, src [3]Src) {
		cited := 0
		for _, s := range src {
			if s.Line != 0 {
				cited++
			}
			if (s.Line == 0) != (s.Text == "") {
				t.Errorf("%s: line %d with text %q", name, s.Line, s.Text)
			}
		}
		if cited == 0 {
			t.Errorf("%s cites no source line", name)
		}
	}
	for _, tr := range Transitions {
		check(tr.Name, tr.Src)
	}
	for _, c := range Commands {
		check(c.Name, c.Case)
	}
}

var (
	proseCite  = regexp.MustCompile("`([^`]+)` \\((v[0-9.]+:[0-9]+(?:, v[0-9.]+:[0-9]+)*)\\)")
	anyCite    = regexp.MustCompile(`v[0-9.]+:[0-9]+`)
	sourceLine = regexp.MustCompile("(?m)^\\| (v[0-9.]+) \\| \\S+ \\| (\\S+) \\| `([0-9a-f]{64})` \\|$")
)

// TestSourceCitations checks every line number against the kernel source.
func TestSourceCitations(t *testing.T) {
	dir := os.Getenv(envSource)
	if dir == "" {
		t.Skipf("%s is not set; docs/KERNEL-MODEL.md says how to fetch the source", envSource)
	}
	raw, err := os.ReadFile(docPath)
	if err != nil {
		t.Fatal(err)
	}
	doc := string(raw)
	sums := sourceLine.FindAllStringSubmatch(doc, -1)
	if len(sums) != 2*len(Versions) {
		t.Fatalf("the document lists %d source files, want %d", len(sums), 2*len(Versions))
	}
	driver := map[string][]string{}
	for _, m := range sums {
		data, err := os.ReadFile(filepath.Join(dir, m[1], m[2]))
		if err != nil {
			t.Fatal(err)
		}
		if got := fmt.Sprintf("%x", sha256.Sum256(data)); got != m[3] {
			t.Fatalf("%s %s has sha256 %s, the document says %s", m[1], m[2], got, m[3])
		}
		if m[2] == "ublk_drv.c" {
			driver[m[1]] = strings.Split(string(data), "\n")
		}
	}
	checked := 0
	check := func(where, version string, s Src) {
		t.Helper()
		checked++
		lines := driver[version]
		if s.Line < 1 || s.Line > len(lines) || !strings.Contains(lines[s.Line-1], s.Text) {
			t.Errorf("%s: %s ublk_drv.c:%d does not contain %q", where, version, s.Line, s.Text)
		}
	}
	for _, v := range Versions {
		for _, tr := range Transitions {
			if tr.Src[v].Line != 0 {
				check(tr.Name, v.String(), tr.Src[v])
			}
		}
		for _, c := range Commands {
			if c.Case[v].Line != 0 {
				check(c.Name, v.String(), c.Case[v])
			}
		}
	}
	prose := 0
	for _, m := range proseCite.FindAllStringSubmatch(doc, -1) {
		for _, c := range strings.Split(m[2], ", ") {
			version, line, _ := strings.Cut(c, ":")
			n, err := strconv.Atoi(line)
			if err != nil {
				t.Fatal(err)
			}
			check("document", version, Src{n, m[1]})
			prose++
		}
	}
	if all := len(anyCite.FindAllString(doc, -1)); prose != all {
		t.Errorf("%d of the document's %d citations are in the form that is checked", prose, all)
	}
	t.Logf("%d citations checked, %d of them in prose", checked, prose)
}

// TestOnlyTestsImportTheModel keeps the model out of anything that serves a
// real disk.
func TestOnlyTestsImportTheModel(t *testing.T) {
	const root, self = "../..", "ublk.ehrlich.dev/go-ublk/internal/kmodel"
	seen := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return nil // not every fixture in the tree is meant to parse
		}
		for _, imp := range f.Imports {
			if imp.Path.Value != strconv.Quote(self) {
				continue
			}
			seen++
			if !strings.HasSuffix(path, "_test.go") {
				t.Errorf("%s imports the kernel model", path)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if seen == 0 {
		t.Error("nothing imports the kernel model, so this test looked in the wrong place")
	}
}
