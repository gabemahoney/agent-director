//go:build linux

package adminapi

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// b.fcp: exercise the real scanner on proc-shaped files, including a vanished
// entry and unreadable namespaces. A regular ns/pid file makes readlink fail
// even for root; the process directory still exists, so it is not gone.
func TestScanPIDNamespace(t *testing.T) {
	// Serial: replaces the process root.
	for _, tc := range []struct {
		name        string
		link        string
		otherUser   bool
		gone        bool
		missingLink bool
		want        PIDNamespaceScan
	}{
		{name: "live own user", link: forgottenNamespace, want: PIDNamespaceScan{LivePIDs: []int{41}}},
		{name: "different namespace", link: "pid:[99]"},
		{name: "same user unreadable", want: PIDNamespaceScan{UnverifiablePIDs: []int{41}}},
		// b.fcp TR1: ENOENT for the namespace link does not prove PID exit.
		{name: "same user namespace link missing", missingLink: true, want: PIDNamespaceScan{UnverifiablePIDs: []int{41}}},
		{name: "proven gone", gone: true},
		{name: "other user live", link: forgottenNamespace, otherUser: true, want: PIDNamespaceScan{LivePIDs: []int{41}}},
		{name: "other user unreadable", otherUser: true, want: PIDNamespaceScan{SkippedOtherUsers: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			t.Cleanup(SetPIDNamespaceProcRootForTest(root))
			process := filepath.Join(root, "41")
			if tc.gone {
				if err := os.Symlink(filepath.Join(root, "already-gone"), process); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.MkdirAll(filepath.Join(process, "ns"), 0o700); err != nil {
					t.Fatal(err)
				}
				pidns := filepath.Join(process, "ns", "pid")
				if tc.link != "" {
					if err := os.Symlink(tc.link, pidns); err != nil {
						t.Fatal(err)
					}
				} else if !tc.missingLink {
					if err := os.WriteFile(pidns, []byte("unreadable as a namespace link"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				if tc.otherUser {
					// Ownership comes from stat, not a spoofable status-file UID.
					// Keep the fabricated directory's real owner and make the
					// scanner's invoking UID different, without requiring chown.
					t.Cleanup(SetPIDNamespaceSelfUIDForTest((os.Geteuid() + 1) % 65535))
				}
			}
			// Non-PID proc entries are irrelevant even when unreadable.
			if err := os.WriteFile(filepath.Join(root, "stat"), []byte("not process metadata"), 0o600); err != nil {
				t.Fatal(err)
			}
			got, err := scanPIDNamespace(context.Background(), forgottenNamespace)
			if err != nil {
				t.Fatal(err)
			}
			// Nil and empty lists represent the same absence at this internal seam.
			if len(got.LivePIDs) == 0 {
				got.LivePIDs = nil
			}
			if len(got.UnverifiablePIDs) == 0 {
				got.UnverifiablePIDs = nil
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("scan = %+v; want %+v", got, tc.want)
			}
		})
	}
}

// b.fcp: unknown ownership is uncertainty, never permission to skip a PID.
func TestScanPIDNamespaceUnknownOwnerAndInventory(t *testing.T) {
	// Serial: replaces the process root.
	root := t.TempDir()
	t.Cleanup(SetPIDNamespaceProcRootForTest(root))
	if err := os.Symlink("42", filepath.Join(root, "42")); err != nil {
		t.Fatal(err)
	}
	got, err := scanPIDNamespace(context.Background(), forgottenNamespace)
	if err == nil && !reflect.DeepEqual(got.UnverifiablePIDs, []int{42}) {
		t.Errorf("unstatable process silently ignored: %+v", got)
	}
	file := filepath.Join(t.TempDir(), "not-a-proc-directory")
	if err := os.WriteFile(file, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(SetPIDNamespaceProcRootForTest(file))
	if _, err := scanPIDNamespace(context.Background(), forgottenNamespace); err == nil {
		t.Error("unlistable process inventory succeeded")
	}
}
