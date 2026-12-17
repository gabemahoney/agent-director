package codexreadiness

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/test/claude-live/runner"
)

func TestCodexReadinessContractDiagnostic(t *testing.T) {
	kit := readinessKit(t)
	path := filepath.Join(kit, "readiness/docs/caller-contract.md")
	doc, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	doc = append(doc, []byte("\nchanged send contract\n")...)
	putTestFile(t, path, doc)
	_, err = LoadProfile(kit)
	want := fmt.Sprintf("unsupported send contract: docs/caller-contract.md changed; profile %s; pin %s; actual sha256 %s; re-read the contract before updating the pin", currentProfileID, callerContractPin.Location, runner.Digest(doc))
	if err == nil || err.Error() != want {
		t.Fatalf("mismatch diagnostic = %v; want %s", err, want)
	}
	// b.gop: the captured location must identify the declaration, not the error.
	file, line, ok := strings.Cut(callerContractPin.Location, ":")
	n, parseErr := strconv.Atoi(line)
	source, readErr := os.ReadFile("contract.go")
	if !ok || file != "test/claude-live/codexreadiness/contract.go" || parseErr != nil || readErr != nil {
		t.Fatalf("pin location %q: %v %v", callerContractPin.Location, parseErr, readErr)
	}
	lines := strings.Split(string(source), "\n")
	if n <= 0 || n > len(lines) || !strings.Contains(lines[n-1], "var callerContractPin = reviewedContractPin(") {
		t.Fatalf("pin location %q does not identify its declaration", callerContractPin.Location)
	}
	// Follow the diagnostic after reading the changed contract above; update
	// only the in-memory pin, never a source file in the checkout.
	originalHash := contractInputs["docs/caller-contract.md"]
	t.Cleanup(func() { contractInputs["docs/caller-contract.md"] = originalHash })
	contractInputs["docs/caller-contract.md"] = runner.Digest(doc)
	if _, err := LoadProfile(kit); err != nil {
		t.Fatalf("reviewed pin update failed: %v", err)
	}
}
