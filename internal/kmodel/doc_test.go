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
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	docPath = "../../docs/KERNEL-MODEL.md"
	// quotedPath has the text of every source line that is cited.
	quotedPath = "testdata/ublk_drv-lines.txt"
	// envSource names a directory with <tag>/ublk_cmd.h and <tag>/ublk_drv.c.
	envSource = "GOUBLK_KMODEL_SRC"
	// envWriteDoc set to 1 rewrites the document's generated tables and, given
	// the source, quotedPath.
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

// citations returns every citation of a ublk_drv.c line, by version, in the
// model and the document, each with where it is made.
func citations(t *testing.T, doc string) map[string]map[Src]string {
	t.Helper()
	all := map[string]map[Src]string{}
	add := func(where, version string, s Src) {
		if all[version] == nil {
			all[version] = map[Src]string{}
		}
		all[version][s] = where
	}
	for _, v := range Versions {
		for _, tr := range Transitions {
			if tr.Src[v].Line != 0 {
				add("transition "+tr.Name, v.String(), tr.Src[v])
			}
		}
		for _, c := range Commands {
			if c.Case[v].Line != 0 {
				add("command "+c.Name, v.String(), c.Case[v])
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
			add("document", version, Src{n, m[1]})
			prose++
		}
	}
	if n := len(anyCite.FindAllString(doc, -1)); prose != n {
		t.Errorf("%d of the document's %d citations are in the form that is checked", prose, n)
	}
	return all
}

// quotedLines renders the cited lines of the source in dir, after checking
// that it is the source the document names.
func quotedLines(t *testing.T, dir string, sums [][]string, cited map[string]map[Src]string) string {
	t.Helper()
	var b strings.Builder
	b.WriteString("# The lines of the Linux ublk driver that docs/KERNEL-MODEL.md and the model cite,\n" +
		"# written by TestSourceCitations from the files with these checksums. Do not edit.\n")
	for _, m := range sums {
		data, err := os.ReadFile(filepath.Join(dir, m[1], m[2]))
		if err != nil {
			t.Fatal(err)
		}
		if got := fmt.Sprintf("%x", sha256.Sum256(data)); got != m[3] {
			t.Fatalf("%s %s has sha256 %s, the document says %s", m[1], m[2], got, m[3])
		}
		fmt.Fprintf(&b, "%s %s %s\n", m[1], m[2], m[3])
		if m[2] != "ublk_drv.c" {
			continue
		}
		var lines []int
		for s := range cited[m[1]] {
			lines = append(lines, s.Line)
		}
		slices.Sort(lines)
		source := strings.Split(string(data), "\n")
		for _, n := range slices.Compact(lines) {
			if n < 1 || n > len(source) {
				t.Fatalf("%s ublk_drv.c has no line %d", m[1], n)
			}
			fmt.Fprintf(&b, "%s:%d %s\n", m[1], n, strings.TrimSpace(source[n-1]))
		}
	}
	return b.String()
}

// TestSourceCitations checks every cited line number against the text quoted
// for it. The lines come from quotedPath, so this needs no kernel source; where
// GOUBLK_KMODEL_SRC names it, quotedPath is itself checked against the source.
func TestSourceCitations(t *testing.T) {
	raw, err := os.ReadFile(docPath)
	if err != nil {
		t.Fatal(err)
	}
	sums := sourceLine.FindAllStringSubmatch(string(raw), -1)
	if len(sums) != 2*len(Versions) {
		t.Fatalf("the document lists %d source files, want %d", len(sums), 2*len(Versions))
	}
	cited := citations(t, string(raw))
	if dir := os.Getenv(envSource); dir != "" {
		want := quotedLines(t, dir, sums, cited)
		if os.Getenv(envWriteDoc) == "1" {
			if err := os.WriteFile(quotedPath, []byte(want), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if got, err := os.ReadFile(quotedPath); err != nil || string(got) != want {
			t.Errorf("%s does not match the source (%v); run the test with %s=1", quotedPath, err, envWriteDoc)
		}
	}

	quoted, err := os.ReadFile(quotedPath)
	if err != nil {
		t.Fatal(err)
	}
	text := map[string]string{}
	for _, line := range strings.Split(string(quoted), "\n") {
		at, rest, _ := strings.Cut(line, " ")
		text[at] = rest
	}
	for _, m := range sums {
		if want := m[1] + " " + m[2] + " " + m[3] + "\n"; !strings.Contains(string(quoted), want) {
			t.Errorf("%s was not taken from the %s %s the document names", quotedPath, m[1], m[2])
		}
	}
	checked := 0
	for version, srcs := range cited {
		for s, where := range srcs {
			checked++
			if got, ok := text[fmt.Sprintf("%s:%d", version, s.Line)]; !ok {
				t.Errorf("%s: %s ublk_drv.c:%d is not in %s; run the test with %s and %s=1", where, version, s.Line, quotedPath, envSource, envWriteDoc)
			} else if !strings.Contains(got, s.Text) {
				t.Errorf("%s: %s ublk_drv.c:%d is %q, which does not contain %q", where, version, s.Line, got, s.Text)
			}
		}
	}
	t.Logf("%d citations checked", checked)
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
