package inputdelivery

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"syscall"
	"testing"

	"github.com/gabemahoney/agent-director/internal/testsupport/cwdfix"
)

// b.n81: relative HOME must be refused before native input creates any
// journal directories or lock files, including when Open later finds no launch.
func TestNativeInputUnusableHome(t *testing.T) {
	// Serial: native paths resolve process HOME and cwd.
	for _, home := range []string{"unset", "", "rel"} {
		t.Run(home, func(t *testing.T) {
			cwd := cwdfix.Temp(t)
			if err := os.Mkdir(filepath.Join(cwd, "rel"), 0700); err != nil {
				t.Fatal(err)
			}
			writeEvidence(t, filepath.Join(cwd, "rel", "keep"), []byte("bait"))
			t.Setenv("HOME", home)
			if home == "unset" {
				if err := os.Unsetenv("HOME"); err != nil {
					t.Fatal(err)
				}
			}
			before := nativeHomeTree(t, cwd)
			id := Identity{StoreID: "0123456789abcdef", Token: "fedcba9876543210", Agent: "claude", CWD: cwd}
			if path, err := launchDir(id.StoreID, id.Token); err == nil || path != "" {
				t.Errorf("launchDir = %q, %v; want empty path and refusal", path, err)
			}
			persist := &evidencePersistence{}
			session, err := (Native{Store: persist}).Open(id)
			if session != nil {
				_ = session.Close()
			}
			if err == nil {
				t.Error("Native.Open accepted unusable HOME")
			}
			observed := &ProgramVersion{Program: "/synthetic/claude", Output: "2.1.280 (Claude Code)"}
			if _, _, err := PrepareWithVersion(id, []string{observed.Program}, nil, true, observed, persist); err == nil {
				t.Error("PrepareWithVersion accepted unusable HOME")
			}
			if persist.launch != nil {
				t.Error("unusable HOME persisted a native launch")
			}
			if after := nativeHomeTree(t, cwd); !reflect.DeepEqual(after, before) {
				t.Errorf("native input changed cwd bait tree: before=%v after=%v", before, after)
			}
		})
	}
}

func nativeHomeTree(t *testing.T, root string) map[string]string {
	t.Helper()
	state := map[string]string{}
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		data := []byte(nil)
		if info.Mode().IsRegular() {
			data, err = os.ReadFile(path)
			if err != nil {
				return err
			}
		}
		state[path] = fmt.Sprintf("%v:%x", info.Mode(), sha256.Sum256(data))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func TestJournalRejectsCorruptIntent(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"payload changed", "negative bytes", "excess bytes", "unknown phase", "submitted without proof", "proof hash changed", "proof wrong payload"} {
		t.Run(mode, func(t *testing.T) {
			s, a := evidenceSession(t)
			switch mode {
			case "payload changed":
				a.Payload += "x"
			case "negative bytes":
				a.BytesAttempted = -1
			case "excess bytes":
				a.BytesAttempted = len(a.Payload) + 1
			case "unknown phase":
				a.Phase = "ready"
			case "submitted without proof":
				a.Phase = "submitted"
			case "proof hash changed", "proof wrong payload":
				a.Phase = "submitted"
				text := a.Payload
				if mode == "proof wrong payload" {
					text += "x"
				}
				raw := codexRecord(t, "turn", text)
				a.Proof = &Proof{SessionID: "session", Raw: raw, RawSHA256: Hash(raw)}
				if mode == "proof hash changed" {
					a.Proof.RawSHA256 = "wrong"
				}
			}
			if err := s.validateAttempt(a); err == nil {
				t.Fatalf("corrupt intent accepted: %+v", a)
			}
		})
	}
}

func TestReadyRequiresFreshSupportedLaunch(t *testing.T) {
	t.Parallel()
	for _, agent := range []string{"claude", "codex"} {
		modes := []string{"ready", "missing marker", "missing file", "unsafe launch", "unsupported version", "other token", "other socket", "other cwd", "other instance"}
		if agent == "codex" {
			modes = append(modes, "unpinned keymap", "readiness-only version", "symlink", "directory", "fifo", "unreadable")
		}
		for _, mode := range modes {
			t.Run(agent+"/"+mode, func(t *testing.T) {
				s, a := evidenceSession(t)
				id := a.Identity
				id.Agent, id.Token, id.Socket, id.InstanceID = agent, "0123456789abcdef", "/own/socket", "own"
				s.manifest.Agent, s.manifest.Token, s.manifest.Socket, s.manifest.InstanceID, s.manifest.Safe = agent, id.Token, id.Socket, id.InstanceID, true
				s.manifest.KeymapPinned = true
				file, marker, version := "claude-debug.log", "Terminal capabilities:", "2.1.280"
				if agent == "codex" {
					file, marker, version = "codex-tui.log", "tui startup initial frame scheduled", "0.159.2"
				}
				s.manifest.Version = version
				switch mode {
				case "unpinned keymap":
					s.manifest.KeymapPinned = false
				case "missing marker":
					marker = "SessionStart"
				case "unsafe launch":
					s.manifest.Safe = false
				case "unsupported version":
					s.manifest.Version = ""
				case "readiness-only version":
					// b.e37: watching 0.166.0 must not enable native input,
					// even when its log contains the shared readiness marker.
					s.manifest.Version = nativeVersion(agent, "codex-cli 0.166.0")
				case "other token":
					id.Token = "fedcba9876543210"
				case "other socket":
					id.Socket = "/other"
				case "other cwd":
					id.CWD = "/other"
				case "other instance":
					id.InstanceID = "other"
				}
				path := filepath.Join(s.dir, file)
				switch mode {
				case "missing file":
				case "symlink":
					target := filepath.Join(t.TempDir(), "ready.log")
					writeEvidence(t, target, []byte(marker))
					if err := os.Symlink(target, path); err != nil {
						t.Fatal(err)
					}
				case "directory":
					if err := os.Mkdir(path, 0700); err != nil {
						t.Fatal(err)
					}
				case "fifo":
					// No writer: the evidence reader must refuse without blocking.
					if err := syscall.Mkfifo(path, 0600); err != nil {
						t.Fatal(err)
					}
				default:
					writeEvidence(t, path, []byte(marker))
					if mode == "unreadable" {
						if os.Geteuid() == 0 {
							t.Skip("root bypasses file read permissions; run as the sandbox user")
						}
						if err := os.Chmod(path, 0000); err != nil {
							t.Fatal(err)
						}
					}
				}
				got, err := s.Ready(id)
				wantErr := mode != "ready" && mode != "missing marker" && mode != "missing file"
				if got != (mode == "ready") || (err != nil) != wantErr {
					t.Fatalf("ready=%v err=%v; want ready=%v error=%v", got, err, mode == "ready", wantErr)
				}
			})
		}
	}
}

func TestCodexReadyReadBound(t *testing.T) {
	t.Parallel()
	// b.e37: the extracted reader keeps the native 8 MiB boundary. These
	// cases exercise the helper's caller-supplied path without a native launch.
	const limit = 8 << 20
	const marker = "tui startup initial frame scheduled"
	for _, tt := range []struct {
		name   string
		size   int
		offset int
		ready  bool
	}{
		{"marker ends at bound", limit, limit - len(marker), true},
		{"oversized with early marker", limit + 1, 0, false},
		{"marker beyond bound", limit + len(marker), limit, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			data := bytes.Repeat([]byte{'x'}, tt.size)
			copy(data[tt.offset:], marker)
			path := filepath.Join(t.TempDir(), "supplied.log")
			writeEvidence(t, path, data)
			ready, err := CodexReady(path)
			if ready != tt.ready || (err != nil) != (tt.size > limit) {
				t.Fatalf("ready=%v err=%v; size=%d marker offset=%d, want ready=%v error=%v", ready, err, tt.size, tt.offset, tt.ready, tt.size > limit)
			}
		})
	}
}

func TestNativeLockRejectsConcurrentWriter(t *testing.T) {
	// Serial: launchDir uses HOME, which this test isolates.
	t.Setenv("HOME", t.TempDir())
	id := Identity{StoreID: "0123456789abcdef", Token: "fedcba9876543210"}
	first, err := (Native{Store: &evidencePersistence{}}).Open(id)
	if err != nil {
		t.Fatal(err)
	}
	second, err := (Native{Store: &evidencePersistence{}}).Open(id)
	if err == nil {
		second.Close()
		t.Error("concurrent writer acquired the launch lock")
	}
	if err = first.Close(); err != nil {
		t.Fatal(err)
	}
	third, err := (Native{Store: &evidencePersistence{}}).Open(id)
	if err != nil {
		t.Fatalf("lock was not released: %v", err)
	}
	// A lost descriptor makes cleanup fail. Releasing its OS lock cannot
	// make this abandoned session eligible to authorize another write.
	native := third.(*nativeSession)
	if err := native.lock.Close(); err != nil {
		t.Fatal(err)
	}
	if err = third.Close(); err == nil {
		t.Fatal("failed lock cleanup reported success")
	}
	if err = native.Check(); err == nil {
		t.Fatal("failed cleanup regained authority")
	}
}
