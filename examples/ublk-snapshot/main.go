// ublk-snapshot is an offline demonstration of ephemeral copy-on-write RAM.
// It never opens a control device or mounts a filesystem.
package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"flag"
	"fmt"
	"html/template"
	"io"
	"os"
	"path/filepath"
)

//go:embed diff.html
var diffTemplate string

func demo() (receipt, error) {
	root := newDisk()
	defer func() { _ = root.Close() }()
	// Four recognizable pages in an otherwise sparse root.
	for _, index := range []int{7, 128, 1024, pageCount - 1} {
		if _, err := root.WriteAt(bytes.Repeat([]byte{byte(index%251 + 1)}, pageSize), int64(index*pageSize)); err != nil {
			return receipt{}, err
		}
	}
	a, err := root.snapshot()
	if err != nil {
		return receipt{}, err
	}
	defer func() { _ = a.Close() }()
	_ = root.Close()
	b, err := a.fork()
	if err != nil {
		return receipt{}, err
	}
	defer func() { _ = b.Close() }()
	c, err := a.fork()
	if err != nil {
		return receipt{}, err
	}
	defer func() { _ = c.Close() }()
	if err = mutateForks(b, c); err != nil {
		return receipt{}, err
	}
	b1, err := b.snapshot()
	if err != nil {
		return receipt{}, err
	}
	defer func() { _ = b1.Close() }()
	c1, err := c.snapshot()
	if err != nil {
		return receipt{}, err
	}
	defer func() { _ = c1.Close() }()
	result, err := capture([]namedView{{"A", a}, {"B", b}, {"C", c}, {"B1", b1}, {"C1", c1}})
	if err != nil {
		return receipt{}, err
	}
	for _, frozen := range []*snapshotBackend{a, b1, c1} {
		_ = frozen.Close()
	}
	result.AfterFrozenDrop = root.store.allocation()
	_ = b.Close()
	_ = c.Close()
	result.AfterClose = root.store.allocation()
	return result, nil
}

func mutateForks(b, c *snapshotBackend) error {
	if _, err := b.WriteAt([]byte("B crosses a page boundary"), 8*pageSize-8); err != nil {
		return err
	}
	if err := b.Discard(128*pageSize, pageSize); err != nil {
		return err
	}
	if _, err := b.WriteAt([]byte("B took the left path"), 2048*pageSize+32); err != nil {
		return err
	}
	if _, err := c.WriteAt([]byte("C crosses a different boundary"), 1025*pageSize-8); err != nil {
		return err
	}
	_, err := c.WriteAt([]byte("C took the right path"), 2048*pageSize+32)
	return err
}

func writeArtifact(path string, render func(io.Writer) error) error {
	var mode os.FileMode
	replacing := false
	info, err := os.Lstat(path)
	if err == nil {
		if !info.Mode().IsRegular() {
			return fmt.Errorf("artifact destination is not a regular file: %s", path)
		}
		mode = info.Mode().Perm()
		replacing = true
	} else if !os.IsNotExist(err) {
		return err
	}

	dir, err := os.MkdirTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	file, err := os.OpenFile(filepath.Join(dir, "artifact"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	if replacing {
		if err := file.Chmod(mode); err != nil {
			_ = file.Close()
			return err
		}
	}
	renderErr := render(file)
	closeErr := file.Close()
	if renderErr != nil {
		return renderErr
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(file.Name(), path)
}

func run(output string) error {
	result, err := demo()
	if err != nil {
		return err
	}
	if err = os.MkdirAll(output, 0o755); err != nil {
		return err
	}
	if err = writeArtifact(filepath.Join(output, "receipt.json"), func(out io.Writer) error {
		encoder := json.NewEncoder(out)
		encoder.SetIndent("", "  ")
		return encoder.Encode(result)
	}); err != nil {
		return err
	}
	page, err := template.New("diff").Parse(diffTemplate)
	if err != nil {
		return err
	}
	if err = writeArtifact(filepath.Join(output, "diff.html"), func(out io.Writer) error {
		return page.Execute(out, result)
	}); err != nil {
		return err
	}
	return terminalCapture(os.Stdout, result)
}

func main() {
	output := flag.String("out", "build/snapshots", "directory for offline HTML and JSON")
	flag.Parse()
	if err := run(*output); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
