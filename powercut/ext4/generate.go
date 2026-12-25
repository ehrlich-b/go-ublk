package ext4

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"ublk.ehrlich.dev/go-ublk/powercut"
)

const BlockSize = 1024

// Transaction holds the two unjournaled trees and the ordered difference
// between Before and the image containing their committed transaction.
type Transaction struct {
	Before, After []byte
	Writes        powercut.Stream
	PayloadBlocks int
}

// Stream places the optional durability barrier just before the commit.
func (t Transaction) Stream(flush bool) powercut.Stream {
	last := len(t.Writes) - 1
	s := append(powercut.Stream(nil), t.Writes[:last]...)
	if flush {
		s = append(s, powercut.Record{Op: powercut.Flush})
	}
	return append(s, t.Writes[last])
}

// Generate makes a fresh 4 MiB ext4 image, applies trusted debugfs commands
// (the local file "payload" contains data), then journals the changed blocks
// on a copy of the original image. Nothing is mounted.
func (l *Lab) Generate(data []byte, commands ...string) (*Transaction, error) {
	dir := filepath.Join(l.dir, "src", "d1")
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, err
	}
	for i := range 5 {
		path := filepath.Join(dir, fmt.Sprintf("f%d", i))
		if err := os.WriteFile(path, bytes.Repeat([]byte{byte('A' + i)}, 3000), 0644); err != nil {
			return nil, err
		}
	}
	path := filepath.Join(l.dir, "fs")
	if err := os.WriteFile(path, make([]byte, 4<<20), 0600); err != nil {
		return nil, err
	}
	if _, err := l.run(nil, "mke2fs", "-q", "-F", "-t", "ext4", "-b", "1024", "-J", "size=1",
		"-E", "lazy_itable_init=0,lazy_journal_init=0", "-d", "src", "fs"); err != nil {
		return nil, err
	}
	before, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(l.dir, "payload"), data, 0600); err != nil {
		return nil, err
	}
	for _, command := range commands {
		if _, err := l.debugfs("-w", "-R", command); err != nil {
			return nil, err
		}
	}
	after, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var ids []string
	var payload []byte
	for _, i := range changed(before, after) {
		ids = append(ids, strconv.Itoa(i))
		payload = append(payload, block(after, i)...)
	}
	if len(ids) == 0 {
		return nil, fmt.Errorf("no changes from %v", commands)
	}
	if err := os.WriteFile(filepath.Join(l.dir, "tx"), payload, 0600); err != nil {
		return nil, err
	}
	script := fmt.Sprintf("jo\njw -b %s tx\njc\n", strings.Join(ids, ","))
	if err := os.WriteFile(filepath.Join(l.dir, "journal"), []byte(script), 0600); err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, before, 0600); err != nil {
		return nil, err
	}
	if _, err := l.debugfs("-w", "-f", "journal"); err != nil {
		return nil, err
	}
	journaled, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	// Inode 8 is the internal journal. Its logical order can cross extents.
	order, err := l.debugfs("-R", "blocks <8>")
	if err != nil {
		return nil, err
	}
	writes, err := journalWrites(before, journaled, order)
	if err != nil {
		return nil, err
	}
	return &Transaction{before, after, writes, len(ids)}, nil
}

func (l *Lab) debugfs(args ...string) (string, error) {
	r, err := l.run(nil, "debugfs", append(args, "fs")...)
	if err != nil {
		return "", err
	}
	if msg := diagnostic(r); msg != "" {
		return "", fmt.Errorf("debugfs %v: %s", args, msg)
	}
	return r.stdout.String(), nil
}

func block(b []byte, i int) []byte { return b[i*BlockSize : (i+1)*BlockSize] }

func changed(a, b []byte) []int {
	var ids []int
	for i := range len(a) / BlockSize {
		if !bytes.Equal(block(a, i), block(b, i)) {
			ids = append(ids, i)
		}
	}
	return ids
}

func journalWrites(before, after []byte, order string) (powercut.Stream, error) {
	changes := make(map[int]bool)
	for _, i := range changed(before, after) {
		changes[i] = true
	}
	var writes powercut.Stream
	add := func(i int) {
		writes = append(writes, powercut.Record{Op: powercut.Write, Offset: int64(i * BlockSize), Data: block(after, i)})
		delete(changes, i)
	}
	// The filesystem superblock sets needs_recovery before journal replay.
	if !changes[1] {
		return nil, fmt.Errorf("missing filesystem superblock update")
	}
	add(1)
	commit := false
	for _, field := range strings.Fields(order) {
		i, err := strconv.Atoi(field)
		if err != nil {
			return nil, err
		}
		if !changes[i] {
			continue
		}
		if commit {
			return nil, fmt.Errorf("journal write after commit at block %d", i)
		}
		b := block(after, i)
		commit = binary.BigEndian.Uint32(b) == 0xc03b3998 && binary.BigEndian.Uint32(b[4:]) == 2
		add(i)
	}
	if !commit || len(changes) != 0 {
		return nil, fmt.Errorf("incomplete journal: commit=%v extra blocks=%v", commit, changes)
	}
	return writes, nil
}
