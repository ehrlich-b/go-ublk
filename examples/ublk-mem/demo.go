package main

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"syscall"
	"time"

	"github.com/ehrlich-b/go-ublk"
	"golang.org/x/sys/unix"
)

const (
	demoDiskSize = 32 * 1024 * 1024
	demoSeed     = 1016
	demoText     = "A little RAM, a lot of possibility. Write, squeeze, discard, repeat.\n"
)

//go:embed demo.html
var demoHTML string

var demoPhaseNames = []string{
	"Zero", "Repeated text", "Seeded random", "Partial overwrites", "Partial discard", "Full discard",
}

type demoOperation struct {
	offset int64
	data   []byte
	length int64 // Nonzero for discard; writes use len(data).
}

type demoLatency struct {
	Calls int   `json:"calls"`
	P50NS int64 `json:"p50_ns"`
	P99NS int64 `json:"p99_ns"`
}

type demoPhase struct {
	Name                  string      `json:"name"`
	PayloadBytes          int64       `json:"payload_bytes"`
	AllocatedPayloadBytes int64       `json:"allocated_payload_bytes"`
	PayloadFraction       float64     `json:"payload_fraction"`
	LogicalPerPayload     *float64    `json:"logical_per_payload"` // null when no payload is stored.
	ChunkPayloadBytes     []int       `json:"chunk_payload_bytes"`
	ChunkAllocatedBytes   []int       `json:"chunk_allocated_bytes"`
	HeapAllocBytes        uint64      `json:"heap_alloc_bytes"`
	PeakRSSBytes          int64       `json:"peak_rss_bytes"`
	CPUUserNS             int64       `json:"cpu_user_ns"`
	CPUSystemNS           int64       `json:"cpu_system_ns"`
	Write                 demoLatency `json:"write"`
	Discard               demoLatency `json:"discard"`
	Read                  demoLatency `json:"read"`
	VerifiedBytes         int64       `json:"verified_bytes"`
	Mismatches            int64       `json:"mismatches"`
	SHA256                string      `json:"shadow_sha256"`
}

type demoBackendResult struct {
	Name   string      `json:"name"`
	Phases []demoPhase `json:"phases"`
}

type demoReport struct {
	Kind         string              `json:"kind"`
	LogicalBytes int64               `json:"logical_bytes"`
	ChunkBytes   int                 `json:"chunk_bytes"`
	Seed         int64               `json:"seed"`
	Notes        []string            `json:"notes"`
	Backends     []demoBackendResult `json:"backends"`
}

func runCompressionDemo(directory string) error {
	report, err := collectCompressionDemo()
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	page, err := template.New("demo").Parse(demoHTML)
	if err != nil {
		return err
	}
	var html bytes.Buffer
	if err := page.Execute(&html, report); err != nil {
		return err
	}
	if err := publishDemoDirectory(directory, func(staged string) error {
		if err := os.WriteFile(filepath.Join(staged, "report.json"), append(data, '\n'), 0644); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(staged, "index.html"), html.Bytes(), 0644)
	}); err != nil {
		return err
	}
	fmt.Println("In-memory backend demo · 32 MiB · seed 1016 · no block device")
	for _, backend := range report.Backends {
		for _, phase := range backend.Phases {
			fmt.Printf("%s / %s: payload=%d allocated=%d verified=%d mismatches=%d\n",
				backend.Name, phase.Name, phase.PayloadBytes, phase.AllocatedPayloadBytes,
				phase.VerifiedBytes, phase.Mismatches)
		}
	}
	fmt.Printf("Open %s; JSON: %s\n", filepath.Join(directory, "index.html"),
		filepath.Join(directory, "report.json"))
	return nil
}

// publishDemoDirectory stages the complete pair on the same filesystem and
// exchanges directories in one syscall. Errors before publication leave the old
// pair intact; readers never see a directory containing half a new generation.
// The destination is dedicated to these artifacts. Reject other entries rather
// than discarding user files. Concurrent publishers and crash durability are not
// supported.
func publishDemoDirectory(directory string, write func(string) error) error {
	directory, err := filepath.Abs(directory)
	if err != nil {
		return err
	}
	mode := os.FileMode(0755)
	exists := false
	if info, err := os.Lstat(directory); err == nil {
		if !info.IsDir() {
			return fmt.Errorf("demo output must be a directory: %s", directory)
		}
		exists = true
		mode = info.Mode().Perm()
		entries, err := os.ReadDir(directory)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if (entry.Name() != "report.json" && entry.Name() != "index.html") || !entry.Type().IsRegular() {
				return fmt.Errorf("demo output contains an unrelated entry: %s", entry.Name())
			}
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(directory), 0755); err != nil {
		return err
	}
	staged, err := os.MkdirTemp(filepath.Dir(directory), ".compression-demo-*")
	if err != nil {
		return err
	}
	defer func() {
		// The old generation may have been read-only. It is now private and
		// contains only generated artifacts, so allow its temporary cleanup.
		_ = os.Chmod(staged, 0700)
		_ = os.RemoveAll(staged)
	}()
	if err := write(staged); err != nil {
		return err
	}
	if err := os.Chmod(staged, mode); err != nil {
		return err
	}
	// NOREPLACE handles the first publication without overwriting an output
	// directory that appeared while staging. EXCHANGE also works on nonempty
	// directories, so there is no interval where the destination is absent.
	err = unix.Renameat2(unix.AT_FDCWD, staged, unix.AT_FDCWD, directory, unix.RENAME_NOREPLACE)
	if err == unix.EEXIST && exists {
		err = unix.Renameat2(unix.AT_FDCWD, staged, unix.AT_FDCWD, directory, unix.RENAME_EXCHANGE)
	}
	return err
}

func collectCompressionDemo() (demoReport, error) {
	report := demoReport{
		Kind: "In-memory backend demo", LogicalBytes: demoDiskSize, ChunkBytes: zipChunkSize, Seed: demoSeed,
		Notes: []string{
			"Existing RAM and flate backends called directly; no ublk device, network or privileged operations.",
			"Payload is encoded slice length; allocated payload is backing-slice capacity, excluding metadata and pools.",
			"HeapAlloc and peak RSS are process-wide snapshots including the shadow, buffers, pools and unreclaimed garbage.",
			"Peak RSS is the Linux process high-water mark; neither heap nor RSS is expected to fall after discard.",
			"Latency is sequential backend call wall time; read timing covers full-disk verification reads only.",
			"Process user/system CPU deltas cover backend mutation batches, excluding data generation, shadow replay and verification.",
			"Timing includes instrumentation and scheduling noise; these are not block-device IOPS or durability results.",
			"Logical/payload is null for zero payload; RAM keeps its flat allocation after discard. Seed and data are fixed.",
		},
	}
	for _, name := range []string{"RAM", "Zip"} {
		result, err := replayDemoBackend(name)
		if err != nil {
			return report, fmt.Errorf("%s: %w", name, err)
		}
		report.Backends = append(report.Backends, result)
	}
	return report, nil
}

// Each backend gets a separately generated copy of the same deterministic stream.
func replayDemoBackend(name string) (demoBackendResult, error) {
	var backend ublk.Backend
	if name == "Zip" {
		backend = newZipBackend(demoDiskSize)
	} else {
		backend = newMemoryBackend(demoDiskSize)
	}
	defer func() { _ = backend.Close() }()
	shadow := make([]byte, demoDiskSize)
	result := demoBackendResult{Name: name}
	for index, phaseName := range demoPhaseNames {
		operations := demoWorkload(index)
		phase := demoPhase{Name: phaseName}
		// Replay first so even a backend that corrupts write buffers cannot change the oracle.
		for _, operation := range operations {
			if operation.length != 0 {
				clear(shadow[operation.offset : operation.offset+operation.length])
			} else {
				copy(shadow[operation.offset:], operation.data)
			}
		}
		if err := applyDemoBatch(backend, operations, &phase); err != nil {
			return result, fmt.Errorf("%s: %w", phaseName, err)
		}
		if err := verifyDemoPhase(backend, shadow, &phase); err != nil {
			return result, fmt.Errorf("%s: %w", phaseName, err)
		}
		result.Phases = append(result.Phases, phase)
	}
	return result, nil
}

func demoWorkload(phase int) []demoOperation {
	random := rand.New(rand.NewSource(demoSeed))
	var operations []demoOperation
	if phase < 3 {
		for offset := int64(0); offset < demoDiskSize; offset += zipChunkSize {
			data := make([]byte, zipChunkSize)
			switch phase {
			case 1:
				fillDemoText(data, offset)
			case 2:
				_, _ = random.Read(data) // math/rand.Read always fills the slice and returns nil.
			}
			operations = append(operations, demoOperation{offset: offset, data: data})
		}
	} else if phase == 3 {
		// Spread 32 unaligned writes across the disk, straddling chunk boundaries.
		for i := 0; i < 32; i++ {
			offset := int64((i*16+1)*zipChunkSize - 123)
			data := make([]byte, 4097)
			switch i % 3 {
			case 1:
				fillDemoText(data, offset)
			case 2:
				_, _ = random.Read(data)
			}
			operations = append(operations, demoOperation{offset: offset, data: data})
		}
		// Also touch the first and final bytes without replacing their chunks.
		operations = append(operations, demoOperation{offset: 0, data: []byte("start")},
			demoOperation{offset: demoDiskSize - 3, data: []byte("end")})
	} else if phase == 4 {
		operations = append(operations, demoOperation{offset: demoDiskSize/4 - 123, length: demoDiskSize/2 + 246})
	} else {
		operations = append(operations, demoOperation{length: demoDiskSize})
	}
	return operations
}

func fillDemoText(data []byte, offset int64) {
	for i := range data {
		data[i] = demoText[(int(offset)+i)%len(demoText)]
	}
}

func demoUsage() (syscall.Rusage, error) {
	var usage syscall.Rusage
	err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage)
	return usage, err
}

func applyDemoBatch(backend ublk.Backend, operations []demoOperation, phase *demoPhase) error {
	before, err := demoUsage()
	if err != nil {
		return err
	}
	var writes, discards []int64
	for index, operation := range operations {
		start := time.Now()
		if operation.length != 0 {
			discard, ok := backend.(ublk.DiscardBackend)
			if !ok {
				return fmt.Errorf("discard %d: %w", index, errors.ErrUnsupported)
			}
			if err := discard.Discard(operation.offset, operation.length); err != nil {
				return fmt.Errorf("discard %d: %w", index, err)
			}
			discards = append(discards, time.Since(start).Nanoseconds())
		} else {
			n, err := backend.WriteAt(operation.data, operation.offset)
			elapsed := time.Since(start).Nanoseconds()
			if err != nil {
				return fmt.Errorf("write %d: %w", index, err)
			}
			if n != len(operation.data) {
				return fmt.Errorf("write %d: %d/%d: %w", index, n, len(operation.data), io.ErrShortWrite)
			}
			writes = append(writes, elapsed)
		}
	}
	after, err := demoUsage()
	if err != nil {
		return err
	}
	phase.CPUUserNS = after.Utime.Nano() - before.Utime.Nano()
	phase.CPUSystemNS = after.Stime.Nano() - before.Stime.Nano()
	phase.Write, phase.Discard = demoPercentiles(writes), demoPercentiles(discards)
	return nil
}

// Nearest-rank percentiles are meaningful even for a single discard call;
// sample counts stay visible so that one call cannot look like a distribution.
func demoPercentiles(samples []int64) demoLatency {
	if len(samples) == 0 {
		return demoLatency{}
	}
	slices.Sort(samples)
	return demoLatency{Calls: len(samples), P50NS: samples[(len(samples)*50+99)/100-1],
		P99NS: samples[(len(samples)*99+99)/100-1]}
}

func verifyDemoPhase(backend ublk.Backend, shadow []byte, phase *demoPhase) error {
	buffer := make([]byte, zipChunkSize)
	var reads []int64
	for offset := 0; offset < len(shadow); offset += len(buffer) {
		start := time.Now()
		n, err := backend.ReadAt(buffer, int64(offset))
		reads = append(reads, time.Since(start).Nanoseconds())
		if err != nil {
			return fmt.Errorf("verify read at %d: %w", offset, err)
		}
		if n != len(buffer) {
			return fmt.Errorf("verify short read at %d: %d/%d", offset, n, len(buffer))
		}
		for i, value := range buffer {
			if value != shadow[offset+i] {
				phase.Mismatches++
			}
		}
		phase.VerifiedBytes += int64(n)
	}
	if phase.Mismatches != 0 {
		return fmt.Errorf("shadow has %d byte mismatches", phase.Mismatches)
	}
	phase.Read = demoPercentiles(reads)
	digest := sha256.Sum256(shadow)
	phase.SHA256 = hex.EncodeToString(digest[:])
	if err := measureDemoPayload(backend, shadow, phase); err != nil {
		return err
	}
	var memory runtime.MemStats
	runtime.ReadMemStats(&memory)
	phase.HeapAllocBytes = memory.HeapAlloc
	usage, err := demoUsage()
	if err != nil {
		return err
	}
	phase.PeakRSSBytes = usage.Maxrss * 1024 // Linux reports ru_maxrss in KiB.
	phase.PayloadFraction = float64(phase.PayloadBytes) / demoDiskSize
	if phase.PayloadBytes > 0 {
		ratio := float64(demoDiskSize) / float64(phase.PayloadBytes)
		phase.LogicalPerPayload = &ratio
	}
	return nil
}

func measureDemoPayload(backend ublk.Backend, shadow []byte, phase *demoPhase) error {
	for index := 0; index < demoDiskSize/zipChunkSize; index++ {
		length, allocated := zipChunkSize, zipChunkSize
		if zipped, ok := backend.(*zipBackend); ok {
			zipped.locks[index].RLock()
			length, allocated = len(zipped.chunks[index]), cap(zipped.chunks[index])
			zipped.locks[index].RUnlock()
			start := index * zipChunkSize
			zero := bytes.Equal(shadow[start:start+zipChunkSize], zeroChunk[:])
			if zero && (length != 0 || allocated != 0) {
				return fmt.Errorf("zero chunk %d retains payload %d or capacity %d", index, length, allocated)
			}
			if !zero && length == 0 {
				return fmt.Errorf("nonzero chunk %d has no payload", index)
			}
		}
		phase.ChunkPayloadBytes = append(phase.ChunkPayloadBytes, length)
		phase.ChunkAllocatedBytes = append(phase.ChunkAllocatedBytes, allocated)
		phase.PayloadBytes += int64(length)
		phase.AllocatedPayloadBytes += int64(allocated)
	}
	return nil
}
