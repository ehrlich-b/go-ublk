// Package docs_test compiles every Go code block in the documentation against
// this checkout.
//
// A block that starts with "package main" is built as it stands. Any other block
// is a fragment and needs a comment above its fence naming the program around it:
//
//	<!-- go: context=NAME run=mock -->
//
// context=NAME is docs/testdata/NAME.go.tmpl, or scripts/desk/fixtures/NAME.go.tmpl,
// with the block in place of its "// DOCS_SNIPPET" line. A fragment without the
// comment fails, so that a new one cannot go unchecked.
//
// run=mock runs the built program; its template exercises the block on mocks and
// temporary files. run=ramdisk tests the block's ramDisk type without running
// main. Nothing run here opens /dev/ublk-control.
package docs_test

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

type block struct {
	file    string // relative to the repository root
	line    int    // of the block's first line
	code    string
	context string
	run     string
}

func (b block) String() string { return fmt.Sprintf("%s:%d", b.file, b.line) }

var (
	fence     = regexp.MustCompile("^([ \t]*)(```+|~~~+)[ \t]*([A-Za-z0-9_+-]*)")
	directive = regexp.MustCompile(`^<!-- go:((?: +[a-z]+=[A-Za-z0-9-]+)+) *-->$`)
)

// goBlocks returns the Go blocks of one Markdown file.
func goBlocks(file, text string) ([]block, error) {
	var out []block
	lines := strings.Split(text, "\n")
	for i := 0; i < len(lines); i++ {
		open := fence.FindStringSubmatch(lines[i])
		if open == nil {
			continue
		}
		end := i + 1
		for end < len(lines) && strings.TrimSpace(lines[end]) != open[2] {
			end++
		}
		if end == len(lines) {
			return nil, fmt.Errorf("%s:%d: unclosed code block", file, i+1)
		}
		if open[3] == "go" || open[3] == "golang" {
			b := block{file: file, line: i + 2}
			for _, line := range lines[i+1 : end] {
				b.code += strings.TrimPrefix(line, open[1]) + "\n"
			}
			// The directive may sit above other comments, such as the markers
			// scripts/docs/check-create-context.py looks for.
			for j := i - 1; j >= 0 && strings.HasPrefix(lines[j], "<!--"); j-- {
				if m := directive.FindStringSubmatch(lines[j]); m != nil {
					for _, field := range strings.Fields(m[1]) {
						key, value, _ := strings.Cut(field, "=")
						switch key {
						case "context":
							b.context = value
						case "run":
							b.run = value
						default:
							return nil, fmt.Errorf("%s:%d: unknown directive key %q", file, j+1, key)
						}
					}
				}
			}
			out = append(out, b)
		}
		i = end
	}
	return out, nil
}

func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// documented returns every Go block of the README, docs/, the examples' README
// and the site's pages. STYLE.md is left out: its blocks show code not to write.
func documented(t *testing.T, root string) []block {
	t.Helper()
	files := []string{"README.md", "examples/README.md"}
	for _, dir := range []string{"docs", "site/content"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() && strings.HasSuffix(path, ".md") {
				relative, _ := filepath.Rel(root, path)
				files = append(files, filepath.ToSlash(relative))
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	var out []block
	for _, file := range files {
		text, err := os.ReadFile(filepath.Join(root, file))
		if err != nil {
			t.Fatal(err)
		}
		blocks, err := goBlocks(file, string(text))
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, blocks...)
	}
	return out
}

// program returns the source file that compiles b.
func program(root string, b block) (string, error) {
	// Compiler errors then name the document and its line.
	code := fmt.Sprintf("//line %s:%d\n%s", filepath.Join(root, b.file), b.line, b.code)
	if strings.HasPrefix(strings.TrimSpace(b.code), "package ") {
		if b.context != "" {
			return "", fmt.Errorf("%s: a complete program takes no context", b)
		}
		return code, nil
	}
	if b.context == "" {
		return "", fmt.Errorf(`%s: a fragment needs a "<!-- go: context=NAME -->" comment above it`, b)
	}
	var template []byte
	var err error
	for _, dir := range []string{"docs/testdata", "scripts/desk/fixtures"} {
		template, err = os.ReadFile(filepath.Join(root, dir, b.context+".go.tmpl"))
		if err == nil {
			break
		}
	}
	if err != nil {
		return "", fmt.Errorf("%s: no template for context %q", b, b.context)
	}
	before, after, found := strings.Cut(string(template), "// DOCS_SNIPPET")
	if !found {
		return "", fmt.Errorf("context %q has no // DOCS_SNIPPET line", b.context)
	}
	return strings.TrimRight(before, " \t") + "\n" + code + after, nil
}

// module creates an empty module that uses this checkout.
func module(t *testing.T, root string) string {
	t.Helper()
	dir := t.TempDir()
	mod, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	_, requirements, found := strings.Cut(string(mod), "\nrequire ")
	if !found {
		t.Fatal("go.mod has no require line")
	}
	sum, err := os.ReadFile(filepath.Join(root, "go.sum"))
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "go.mod"), "module docsnippets\n\ngo 1.25\n\nrequire ublk.ehrlich.dev/go-ublk v0.0.0\n\nrequire "+
		requirements+"\nreplace ublk.ehrlich.dev/go-ublk => "+root+"\n")
	write(t, filepath.Join(dir, "go.sum"), string(sum))
	return dir
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// check compiles one block in the module at dir, and runs it if it says to.
func check(t *testing.T, root, dir, name string, b block) error {
	t.Helper()
	source, err := program(root, b)
	if err != nil {
		return err
	}
	write(t, filepath.Join(dir, name, "main.go"), source)
	var args []string
	switch b.run {
	case "":
		args = []string{"build", "-o", os.DevNull, "./" + name}
	case "mock":
		args = []string{"run", "./" + name}
	case "ramdisk":
		template, err := os.ReadFile(filepath.Join(root, "docs/testdata/ramdisk_test.go.tmpl"))
		if err != nil {
			return err
		}
		write(t, filepath.Join(dir, name, "main_test.go"), string(template))
		args = []string{"test", "-count=1", "./" + name}
	default:
		return fmt.Errorf("%s: unknown run=%s", b, b.run)
	}
	command := exec.Command("go", args...)
	command.Dir = dir
	command.Env = append(os.Environ(), "GOPROXY=off", "GOSUMDB=off", "GOWORK=off", "GOFLAGS=-mod=mod")
	command.WaitDelay = time.Minute
	output, err := command.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s: go %s: %v\n%s", b, args[0], err, output)
	}
	return nil
}

func TestCodeBlocks(t *testing.T) {
	root := repoRoot(t)
	blocks := documented(t, root)
	if len(blocks) == 0 {
		t.Fatal("found no Go code blocks")
	}
	dir := module(t, root)
	ran := 0
	for i, b := range blocks {
		how := "built"
		if b.run != "" {
			how, ran = "built and run ("+b.run+")", ran+1
		}
		t.Run(b.String(), func(t *testing.T) {
			if err := check(t, root, dir, fmt.Sprintf("p%02d", i), b); err != nil {
				t.Fatal(err)
			}
			t.Log(how)
		})
	}
	t.Logf("%d Go code blocks, %d of them run", len(blocks), ran)
}

// A block that calls something the package does not have must fail.
func TestMissingFunctionFails(t *testing.T) {
	root := repoRoot(t)
	blocks, err := goBlocks("page.md", "<!-- go: context=params -->\n```go\nparams := ublk.NoSuchFunction(backend)\n```\n")
	if err != nil || len(blocks) != 1 {
		t.Fatal(blocks, err)
	}
	err = check(t, root, module(t, root), "broken", blocks[0])
	if err == nil || !strings.Contains(err.Error(), "undefined: ublk.NoSuchFunction") || !strings.Contains(err.Error(), "page.md:3") {
		t.Fatalf("want the compiler to reject ublk.NoSuchFunction at page.md:3, got %v", err)
	}
}

func TestFragmentWithoutContextFails(t *testing.T) {
	root := repoRoot(t)
	blocks, err := goBlocks("page.md", "```go\nx := 1\n```\n")
	if err != nil || len(blocks) != 1 {
		t.Fatal(blocks, err)
	}
	if _, err := program(root, blocks[0]); err == nil || !strings.Contains(err.Error(), "needs") {
		t.Fatalf("want a fragment without a context to fail, got %v", err)
	}
}
