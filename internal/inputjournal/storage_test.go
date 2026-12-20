package inputjournal

import (
	"errors"
	"path/filepath"
	"testing"
	"time"
)

// b.xdb/R2-1: native evidence paths stay in the existing Launch record.
func TestValidateLaunchNativeEvidenceDirectory(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	id := Identity{StoreID: "0123456789abcdef", Token: "fedcba9876543210", InstanceID: "native", Agent: "codex", CWD: root, Socket: filepath.Join(root, "tmux.sock")}
	l := Launch{
		Identity: id, Revision: 1,
		EvidenceDir: filepath.Join(root, "input", id.StoreID, id.Token),
		Capability: Capability{
			Agent: id.Agent, Version: "0.159.2", InstanceID: id.InstanceID, Token: id.Token,
			Socket: id.Socket, CWD: id.CWD, Created: time.Unix(1, 0), Safe: true, KeymapPinned: true,
		},
	}
	for _, tc := range []struct {
		name, path string
		invalid    bool
	}{
		{"retained input directory", l.EvidenceDir, false},
		{"legacy absolute directory", root, false},
		{"relative directory", "input/relative", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			candidate := l
			candidate.EvidenceDir = tc.path
			err := ValidateLaunch(candidate)
			if tc.invalid {
				if !errors.Is(err, ErrInvalidState) {
					t.Fatalf("ValidateLaunch(%q) = %v; want ErrInvalidState", tc.path, err)
				}
			} else if err != nil {
				t.Fatalf("ValidateLaunch(%q) = %v; want valid", tc.path, err)
			}
		})
	}
}
