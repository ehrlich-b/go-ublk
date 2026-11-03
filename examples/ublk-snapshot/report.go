package main

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"io"
	"os"
)

type allocation struct {
	LogicalBytes           int64 `json:"logical_bytes"`
	DistinctPayloadBytes   int   `json:"distinct_allocated_page_payload_bytes"`
	ReferencedPayloadBytes int   `json:"referenced_page_payload_bytes"`
	SharedPages            int   `json:"shared_pages"`
	LiveViews              int   `json:"live_views"`
	ReclaimedPages         int   `json:"reclaimed_pages"`
}

func (s *pageStore) allocationLocked() allocation {
	result := allocation{
		LogicalBytes:         int64(s.views) * diskSize,
		DistinctPayloadBytes: len(s.refs) * pageSize,
		LiveViews:            s.views,
		ReclaimedPages:       s.reclaimed,
	}
	for _, refs := range s.refs {
		result.ReferencedPayloadBytes += refs * pageSize
		if refs > 1 {
			result.SharedPages++
		}
	}
	return result
}

func (s *pageStore) allocation() allocation {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.allocationLocked()
}

type namedView struct {
	name string
	view *snapshotBackend
}

type viewReceipt struct {
	Name           string `json:"name"`
	Frozen         bool   `json:"frozen"`
	SHA256         string `json:"sha256"`
	MappedPages    int    `json:"mapped_pages"`
	SharedMappings int    `json:"shared_mappings"`
}

type blockDiff struct {
	Index         int    `json:"index"`
	ChangedBytes  int    `json:"changed_bytes"`
	FirstByte     int    `json:"first_changed_byte"`
	PreviewOffset int    `json:"preview_offset"`
	LeftHex       string `json:"left_hex"`
	RightHex      string `json:"right_hex"`
}

type comparison struct {
	Left          string      `json:"left"`
	Right         string      `json:"right"`
	ChangedBlocks int         `json:"changed_block_count"`
	Blocks        []blockDiff `json:"blocks"`
}

type receipt struct {
	Scope           string        `json:"scope"`
	DiskBytes       int           `json:"disk_bytes_per_view"`
	PageBytes       int           `json:"page_bytes"`
	Allocation      allocation    `json:"allocation"`
	Views           []viewReceipt `json:"views"`
	Comparisons     []comparison  `json:"comparisons"`
	AfterFrozenDrop allocation    `json:"after_frozen_views_dropped"`
	AfterClose      allocation    `json:"after_all_views_closed"`
}

// capture takes one family-wide lock so hashes, diffs and counters describe
// the same instant, even when writable views are active.
func capture(views []namedView) (receipt, error) {
	result := receipt{
		Scope:     "ephemeral RAM only; no persistence, power-loss, mounted-filesystem or kernel recovery validation",
		DiskBytes: diskSize,
		PageBytes: pageSize,
	}
	if len(views) == 0 {
		return result, fmt.Errorf("no views to capture")
	}
	names := make(map[string]struct{}, len(views))
	for index, named := range views {
		if named.view == nil {
			return result, fmt.Errorf("view %d is nil", index)
		}
		if named.view.store == nil {
			return result, fmt.Errorf("view %d has no page store", index)
		}
		if named.name == "" {
			return result, fmt.Errorf("view %d has an empty name", index)
		}
		if _, exists := names[named.name]; exists {
			return result, fmt.Errorf("view %d repeats name %q", index, named.name)
		}
		names[named.name] = struct{}{}
	}
	store := views[0].view.store
	for _, named := range views {
		if named.view.store != store {
			return result, fmt.Errorf("views must share a page store")
		}
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	for _, named := range views {
		if named.view.closed {
			return result, os.ErrClosed
		}
		entry := viewReceipt{Name: named.name, Frozen: named.view.frozen, SHA256: named.view.hashLocked()}
		for _, payload := range named.view.pages {
			if payload != nil {
				entry.MappedPages++
				if store.refs[payload] > 1 {
					entry.SharedMappings++
				}
			}
		}
		result.Views = append(result.Views, entry)
	}
	result.Allocation = store.allocationLocked()
	// Compare the frozen root A with B/C, and the two writable forks with
	// each other. The additional frozen B1/C1 views are included in hashes.
	for _, pair := range [][2]int{{0, 1}, {0, 2}, {1, 2}} {
		if pair[1] >= len(views) {
			continue
		}
		left, right := views[pair[0]], views[pair[1]]
		result.Comparisons = append(result.Comparisons, compareLocked(left, right))
	}
	return result, nil
}

func compareLocked(left, right namedView) comparison {
	result := comparison{Left: left.name, Right: right.name, Blocks: []blockDiff{}}
	for index := 0; index < pageCount; index++ {
		a, b := left.view.pageBytes(index), right.view.pageBytes(index)
		if bytes.Equal(a, b) {
			continue
		}
		block := blockDiff{Index: index, FirstByte: -1}
		for offset := range a {
			if a[offset] != b[offset] {
				block.ChangedBytes++
				if block.FirstByte == -1 {
					block.FirstByte = offset
				}
			}
		}
		// Show up to two hex rows around the first difference, aligned to 16 bytes.
		block.PreviewOffset = block.FirstByte / 16 * 16
		end := min(block.PreviewOffset+32, pageSize)
		block.LeftHex = hex.EncodeToString(a[block.PreviewOffset:end])
		block.RightHex = hex.EncodeToString(b[block.PreviewOffset:end])
		result.Blocks = append(result.Blocks, block)
	}
	result.ChangedBlocks = len(result.Blocks)
	return result
}

func terminalCapture(out io.Writer, result receipt) error {
	if _, err := fmt.Fprintln(out, "\x1b[1;36mTIME-TRAVEL RAM / 16 MiB / 4 KiB pages\x1b[0m"); err != nil {
		return err
	}
	for _, diff := range result.Comparisons {
		if _, err := fmt.Fprintf(out, "\x1b[33m%s → %s\x1b[0m  %d changed blocks:",
			diff.Left, diff.Right, diff.ChangedBlocks); err != nil {
			return err
		}
		for _, block := range diff.Blocks {
			if _, err := fmt.Fprintf(out, " [%d: %d bytes]", block.Index, block.ChangedBytes); err != nil {
				return err
			}
		}
		if _, err := fmt.Fprintln(out); err != nil {
			return err
		}
	}
	_, err := fmt.Fprintf(out,
		"5 live views / %d logical bytes / %d distinct payload bytes / %d shared pages\n"+
			"After dropping A/B1/C1: %d payload bytes; after closing B/C: %d payload bytes\n"+
			"Open diff.html; choose a pair, filter a block, and expand its hex bytes.\n%s\n",
		result.Allocation.LogicalBytes, result.Allocation.DistinctPayloadBytes, result.Allocation.SharedPages,
		result.AfterFrozenDrop.DistinctPayloadBytes, result.AfterClose.DistinctPayloadBytes, result.Scope)
	return err
}
