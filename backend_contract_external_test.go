package ublk_test

import (
	"os/exec"
	"strings"
	"testing"
)

// TestBackendExternalContract runs the external consumer against the queue's
// test-only completion harness, which cannot be imported by another package.
func TestBackendExternalContract(t *testing.T) {
	cmd := exec.Command("go", "test", "-p", "2", "-count=1", "-v", "./internal/queue", "-run", "^(TestBackendExternalFaultCompletions|TestHandlerExternalCompletion)$")
	out, err := cmd.CombinedOutput()
	t.Logf("external completion cases:\n%s", out)
	if err != nil {
		t.Fatalf("external completion cases failed: %v", err)
	}
	for _, name := range []string{
		"full", "short_nil", "short_errno", "full_errno", "invalid_errno", "negative_errno", "literal_eof", "wrapped_eof", "panic",
	} {
		for _, op := range []string{"READ", "WRITE"} {
			want := "--- PASS: TestBackendExternalFaultCompletions/" + name + "/" + op
			if !strings.Contains(string(out), want) {
				t.Errorf("missing case %q", want)
			}
		}
	}
	for _, name := range []string{"short_read", "short_write", "error_precedes_count", "invalid"} {
		want := "--- PASS: TestHandlerExternalCompletion/" + name
		if !strings.Contains(string(out), want) {
			t.Errorf("missing case %q", want)
		}
	}
}
