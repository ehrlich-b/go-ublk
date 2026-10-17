package main

import (
	"strings"
	"testing"
)

func TestCompressionDemo_ShadowAndPayload(t *testing.T) {
	report, err := collectCompressionDemo()
	if err != nil {
		t.Fatal(err)
	}
	if report.LogicalBytes != 32*1024*1024 || len(report.Backends) != 2 {
		t.Fatalf("unexpected workload: %+v", report)
	}
	for backendIndex, backend := range report.Backends {
		if len(backend.Phases) != 6 {
			t.Fatalf("%s: got %d phases", backend.Name, len(backend.Phases))
		}
		for phaseIndex, phase := range backend.Phases {
			if phase.VerifiedBytes != demoDiskSize || phase.Mismatches != 0 || phase.Read.Calls != 512 {
				t.Fatalf("%s/%s: incomplete verification", backend.Name, phase.Name)
			}
			if len(phase.ChunkPayloadBytes) != 512 || len(phase.ChunkAllocatedBytes) != 512 {
				t.Fatal("incomplete block map")
			}
			if phase.SHA256 != report.Backends[0].Phases[phaseIndex].SHA256 {
				t.Fatalf("%s/%s: workload differs from RAM replay", backend.Name, phase.Name)
			}
			if backendIndex == 0 && phase.AllocatedPayloadBytes != demoDiskSize {
				t.Fatal("RAM must retain its flat allocation")
			}
		}
	}
	phases := report.Backends[1].Phases
	for _, index := range []int{0, 5} {
		if phases[index].PayloadBytes != 0 || phases[index].AllocatedPayloadBytes != 0 ||
			phases[index].LogicalPerPayload != nil {
			t.Fatalf("%s: holes retain storage or report a finite ratio", phases[index].Name)
		}
	}
	if phases[1].PayloadBytes <= 0 || phases[1].PayloadBytes >= demoDiskSize/10 {
		t.Fatal("repeated text did not compress")
	}
	if phases[2].PayloadBytes <= demoDiskSize || phases[2].AllocatedPayloadBytes < phases[2].PayloadBytes {
		t.Fatal("random data must expose flate expansion and its allocation")
	}
	if phases[4].PayloadBytes >= phases[3].PayloadBytes || phases[4].PayloadBytes == 0 {
		t.Fatal("partial discard must release only covered chunks")
	}
	if phases[3].Write.Calls != 34 || phases[4].Discard.Calls != 1 || phases[5].Discard.Calls != 1 {
		t.Fatal("mutation stream changed")
	}
}

func TestCompressionDemo_DetectsCorruption(t *testing.T) {
	backend := newMemoryBackend(demoDiskSize)
	backend.data[zipChunkSize+7] = 1
	err := verifyDemoPhase(backend, make([]byte, demoDiskSize), &demoPhase{})
	if err == nil || !strings.Contains(err.Error(), "1 byte mismatches") {
		t.Fatalf("shadow oracle accepted corruption: %v", err)
	}
}

func TestCompressionDemo_DetectsStoredZeroChunk(t *testing.T) {
	backend := newZipBackend(demoDiskSize)
	backend.chunks[0] = []byte{1}
	err := measureDemoPayload(backend, make([]byte, demoDiskSize), &demoPhase{})
	if err == nil || !strings.Contains(err.Error(), "zero chunk 0 retains payload") {
		t.Fatalf("payload oracle accepted stored zeros: %v", err)
	}
}

func TestDemoPercentiles_NearestRank(t *testing.T) {
	if got := demoPercentiles(nil); got != (demoLatency{}) {
		t.Fatalf("empty samples: %+v", got)
	}
	if got := demoPercentiles([]int64{7}); got.Calls != 1 || got.P50NS != 7 || got.P99NS != 7 {
		t.Fatalf("single sample: %+v", got)
	}
	if got := demoPercentiles([]int64{5, 1, 4, 2, 3}); got.P50NS != 3 || got.P99NS != 5 {
		t.Fatalf("nearest rank: %+v", got)
	}
}
