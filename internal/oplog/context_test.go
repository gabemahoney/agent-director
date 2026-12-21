package oplog

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// b.6pa: diagnostics cannot create startup artifacts, inject extra lines, or
// turn an unavailable log destination into a transaction/output failure.
func TestDiagnosticLoggerIsLazyAndBestEffort(t *testing.T) {
	path := filepath.Join(t.TempDir(), "errors.log")
	logger := NewLogger(path)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("logger eagerly created file: %v", err)
	}
	ctx := WithInvocation(context.Background(), logger, "hook\nsecret", "Stop\r\npayload")
	v := From(Inherit(context.Background(), ctx))
	if v.Role != "hook_secret" || v.Verb != "Stop__payload" {
		t.Fatalf("unsanitized labels: %+v", v)
	}
	v.Logger.Print("diagnostic")
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	NewLogger(filepath.Join(t.TempDir(), "missing", "errors.log")).Print("unavailable")
}
