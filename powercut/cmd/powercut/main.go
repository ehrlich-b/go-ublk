// Command powercut compares lazy recovery with exhaustive ext4 repairs.
package main

import (
	"bytes"
	"crypto/sha256"
	"flag"
	"fmt"
	"os"

	"ublk.ehrlich.dev/go-ublk/powercut"
	"ublk.ehrlich.dev/go-ublk/powercut/ext4"
)

func main() {
	dir := flag.String("witness-dir", os.TempDir(), "existing directory for failing pre-repair images")
	flag.Parse()
	if err := experiment(flag.Arg(0), *dir); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func experiment(suite, dir string) error {
	l, err := ext4.NewLab()
	if err != nil {
		return err
	}
	defer l.Close()
	switch suite {
	case "small":
		return small(l, dir)
	case "scale":
		return scale(l)
	case "toy":
		return toy(l, dir)
	default:
		return fmt.Errorf("usage: powercut [-witness-dir DIR] small|scale|toy")
	}
}

// Ten distinct transactions, each issued with and without a commit barrier.
// Check both epochs of the honest stream, including the cut before flush.
func small(l *ext4.Lab, dir string) error {
	cases := []struct {
		name, file string
		commands   []string
	}{
		{"chmod", "/d1/f0", []string{"set_inode_field /d1/f0 mode 0100600"}},
		{"chown", "/d1/f4", []string{"set_inode_field /d1/f4 uid 12345"}},
		{"shorten", "/d1/f3", []string{"set_inode_field /d1/f3 size 2100"}},
		{"directory", "/d1/f0", []string{"set_inode_field /d1 mode 040711"}},
		{"two-inodes", "/d1/f1", []string{"set_inode_field /d1/f1 gid 23456", "set_inode_field /d1/f4 mode 0100640"}},
		{"rename", "/d1/f2", []string{"link /d1/f2 /renamed", "unlink /d1/f2"}},
		{"hardlink", "/alias", []string{"link /d1/f0 /alias", "set_inode_field /d1/f0 links_count 2"}},
		{"unlink", "/d1/f1", []string{"unlink /d1/f1"}},
		{"two-links", "/d1/second", []string{"link /d1/f3 /first", "link /d1/f3 /d1/second", "set_inode_field /d1/f3 links_count 3"}},
		{"create-empty", "/empty", []string{"write payload /empty"}},
	}
	runs, images, maxUnits := 0, 0, 0
	for _, c := range cases {
		tx, err := l.Generate(nil, c.commands...)
		if err != nil {
			return fmt.Errorf("%s: %w", c.name, err)
		}
		for _, flush := range []bool{true, false} {
			epochs, err := powercut.Split(tx.Before, tx.Stream(flush))
			if err != nil {
				return err
			}
			for i, e := range epochs {
				label := "no-flush"
				if flush {
					label = []string{"before-flush", "after-flush"}[i]
				}
				lazy, brute, err := check(l, e, c.name+"/"+label, c.file, dir)
				if err != nil {
					return fmt.Errorf("%s/%s: %w", c.name, label, err)
				}
				runs += len(lazy)
				images += len(brute)
				maxUnits = max(maxUnits, e.Units())
			}
		}
	}
	fmt.Printf("streams=%d honest=%d no-flush=%d max-units=%d lazy=%d brute=%d\n", 2*len(cases), len(cases), len(cases), maxUnits, runs, images)
	return nil
}

const file = "/new/file"

func create(l *ext4.Lab, size int) (*ext4.Transaction, error) {
	return l.Generate(bytes.Repeat([]byte{'Z'}, size), "mkdir /new", "write payload /new/file")
}

func scale(l *ext4.Lab) error {
	for _, blocks := range []int{50, 100, 200} {
		// Eight changed metadata blocks plus the new file's data.
		size := (blocks - 8) * ext4.BlockSize
		tx, err := create(l, size)
		if err != nil {
			return err
		}
		if tx.PayloadBlocks != blocks {
			return fmt.Errorf("expected %d journal payload blocks, generated %d", blocks, tx.PayloadBlocks)
		}
		epochs, err := powercut.Split(tx.Before, tx.Stream(true))
		if err != nil {
			return err
		}
		if len(epochs) != 2 || epochs[1].Units() != 1 {
			return fmt.Errorf("unexpected commit barrier for %d blocks", blocks)
		}
		var counts [2]int
		for i, e := range epochs {
			runs, err := powercut.Explore(e, func(im *powercut.Image) (ext4.Outcome, error) { return l.Lazy(im, file) })
			if err != nil {
				return err
			}
			counts[i] = len(runs)
			maxReads := 0
			for _, r := range runs {
				maxReads = max(maxReads, len(r.Path))
			}
			fmt.Printf("  units=%d leaves=%d max-decisions=%d\n", e.Units(), len(runs), maxReads)
			if i == 1 && (len(runs) != 2 || runs[1].Outcome.Exit != 0 || !bytes.Equal(runs[1].Outcome.Files[file], bytes.Repeat([]byte{'Z'}, size))) {
				return fmt.Errorf("commit failed to replay %d bytes", size)
			}
		}
		total := counts[0] + counts[1]
		fmt.Printf("payload-blocks=%d journal-writes=%d before-flush=%d after-flush=%d leaves=%d under-10000=%v\n", blocks, len(tx.Writes)-1, counts[0], counts[1], total, total < 10000)
	}
	return nil
}

func toy(l *ext4.Lab, dir string) error {
	tx, err := create(l, 2500)
	if err != nil {
		return err
	}
	before, err := l.Plain(tx.Before, file)
	if err != nil {
		return err
	}
	after, err := l.Plain(tx.After, file)
	if err != nil {
		return err
	}
	if before.Exit != 0 || after.Exit != 0 || before.Tree == after.Tree || len(after.Files[file]) != 2500 {
		return fmt.Errorf("invalid before/after trees")
	}
	// The original experiment fixed all but the last nine writes as landed.
	stream := tx.Stream(false)
	if len(stream) < 9 {
		return fmt.Errorf("toy only generated %d writes", len(stream))
	}
	for i := range len(stream) - 9 {
		stream[i].Op = powercut.FUA
	}
	epochs, err := powercut.Split(tx.Before, stream)
	if err != nil {
		return err
	}
	fmt.Printf("toy durable-prefix=%d before=%x after=%x\n", len(stream)-9, before.Tree, after.Tree)
	lazy, brute, err := check(l, epochs[0], "toy/no-flush", file, dir)
	if err != nil {
		return err
	}
	// On debugfs 1.47.2 the toy's ls -R returned a constant diagnostic.
	// Report the corresponding exit/file-only grouping separately.
	type projection struct {
		exit    int
		present bool
		hash    [32]byte
	}
	groups := make(map[projection]int)
	for _, r := range brute {
		data, ok := r.Outcome.Files[file]
		groups[projection{r.Outcome.Exit, ok, sha256.Sum256(data)}]++
	}
	first, second := 0, 0
	for _, n := range groups {
		if n > first {
			first, second = n, first
		} else if n > second {
			second = n
		}
	}
	fmt.Printf("exit/file-only outcomes=%d largest-two=%d\n", len(groups), first+second)
	seen := make(map[key]bool)
	for _, r := range lazy {
		o := r.Outcome
		if o.Exit != 0 || o.Tree == before.Tree || o.Tree == after.Tree || seen[id(o)] {
			continue
		}
		seen[id(o)] = true
		mask := 0
		for _, d := range r.Path {
			if d.Landed {
				mask |= 1 << d.Unit
			}
		}
		fmt.Printf("neither exit=0 mask=%#x tree=%x file-sha256=%x lazy=brute\n", mask, o.Tree, sha256.Sum256(o.Files[file]))
	}
	fmt.Printf("exit-0 neither=%d\n", len(seen))
	if len(seen) != 7 {
		return fmt.Errorf("expected seven exit-0 intermediate trees")
	}
	return nil
}
