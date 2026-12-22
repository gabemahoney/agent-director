package codexreadiness

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/spawn"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
	"github.com/gabemahoney/agent-director/test/claude-live/runner"
	"golang.org/x/sys/unix"
)

func TestCodexReadinessEnvelopeAndPrerequisites(t *testing.T) {
	for _, mode := range []string{"wrong-version", "missing-login", "ambiguous-login", "unknown-schema", "profile", "profile-hash", "profile-current-with-retained-inputs", "profile-retained-with-current-inputs", "profile-v4-with-v3-inputs", "profile-v3-with-v4-inputs", "product", "unsafe-ref", "bad-hash", "capture-identity", "missing-login-and-runtime", "additive"} {
		t.Run(mode, func(t *testing.T) {
			f := specimenFor(t, "fresh-ordinary")
			version := f.command(t, "codex-version").Stdout
			login := f.command(t, "codex-login-status-redacted").Stdout
			want := "not_completed"
			switch mode {
			case "wrong-version":
				f.Put(version, []byte("codex-cli 0.170.0\n"))
			case "missing-login":
				if err := os.Remove(filepath.Join(f.Root, login)); err != nil {
					t.Fatal(err)
				}
			case "ambiguous-login":
				f.Put(login, []byte("{\"redacted\":true,\"accepted\":false}\n"))
			case "unknown-schema":
				f.b.Schema++
			case "profile":
				f.b.Campaign.Contract.ID = "unsupported"
				want = "fail"
			case "profile-hash":
				f.b.Campaign.Contract.Inputs["docs/caller-contract.md"] = strings.Repeat("0", 64)
				want = "fail"
			case "profile-current-with-retained-inputs":
				f.b.Campaign.Contract.ID = currentProfileID
				want = "fail"
			case "profile-retained-with-current-inputs":
				f.b.Campaign.Contract.Inputs["docs/caller-contract.md"] = currentTestProfile(t).Inputs["docs/caller-contract.md"]
				want = "fail"
			case "profile-v4-with-v3-inputs":
				f.b.Campaign.Contract = Profile{ID: retainedV4ProfileID, Inputs: maps.Clone(retainedV3ContractInputs), PendingSeconds: 20}
				want = "fail"
			case "profile-v3-with-v4-inputs":
				f.b.Campaign.Contract = Profile{ID: retainedV3ProfileID, Inputs: maps.Clone(retainedV4ContractInputs), PendingSeconds: 20}
				want = "fail"
			case "product":
				f.b.Product.Product = strings.Repeat("0", 64)
				want = "fail"
			case "unsafe-ref":
				f.b.Cases[0].After.LogRef = "../outside"
				want = "fail"
			case "bad-hash", "capture-identity":
				want = "fail"
			case "missing-login-and-runtime":
				if err := os.Remove(filepath.Join(f.Root, login)); err != nil {
					t.Fatal(err)
				}
				f.Put(f.command(t, "verify-agent-director").Stdout, []byte("{\"version\":\"wrong\",\"commit\":\"wrong\"}\n"))
				want = "fail"
			case "additive":
				want = "not_completed"
			}
			f.save()
			if mode == "bad-hash" {
				f.Put(version, []byte("corrupt\n"))
			}
			if mode == "capture-identity" {
				ref := f.b.Cases[0].After.IdentityRef
				var snapshot runner.Snapshot
				if err := json.Unmarshal(f.Read(ref), &snapshot); err != nil {
					t.Fatal(err)
				}
				// The projection uses Snapshot.InstanceID; keep its raw row coherent.
				snapshot.InstanceID = "another-instance"
				snapshot.Tables["spawns"][0]["instance_id"] = snapshot.InstanceID
				f.JSON(ref, snapshot)
				f.Reindex()
			}
			if mode == "additive" {
				var b map[string]any
				if err := json.Unmarshal(f.Read("raw/readiness.json"), &b); err != nil {
					t.Fatal(err)
				}
				b["unrelated_additive_field"] = true
				f.JSON("raw/readiness.json", b)
				f.Reindex()
			}
			r := Analyze([]string{f.Root}, false)
			requireStatus(t, r, want)
			if mode == "additive" {
				if _, err := Load(f.Root); err != nil {
					f.observationDiffs(t)
					t.Fatalf("additive evidence no longer loads: %v", err)
				}
				result(t, r, "fresh-ordinary/item1", "not_completed")
				result(t, r, "fresh-ordinary/item2", "pass")
			}
			if mode == "profile" || strings.HasPrefix(mode, "profile-") {
				reason := "unqualified contract provenance"
				if mode == "profile" || mode == "profile-current-with-retained-inputs" {
					reason = "unknown send-result profile"
				}
				if row := result(t, r, "load/"+f.Root, "fail"); row.Reason != reason {
					t.Fatalf("profile failed for another reason: %+v", row)
				}
			}
			if mode == "capture-identity" {
				row := result(t, r, "load/"+f.Root, "fail")
				if !strings.Contains(row.Reason, "capture identity differs from raw snapshot") {
					t.Fatal(row.Reason)
				}
			}
			if mode == "missing-login-and-runtime" {
				row := result(t, r, "load/"+f.Root, "fail")
				if !strings.Contains(row.Reason, "installed component version differs from kit") {
					t.Fatal(row.Reason)
				}
			}
		})
	}
}

func TestCodexReadinessReviewedProfiles(t *testing.T) {
	profiles := []Profile{
		{ID: "codex-0166-fallback-20s-v1", Inputs: retainedContractInputs, PendingSeconds: 20},
		{ID: "codex-0166-fallback-20s-v2", Inputs: retainedV2ContractInputs, PendingSeconds: 20},
		{ID: "codex-0166-fallback-20s-v3", Inputs: retainedV3ContractInputs, PendingSeconds: 20},
		{ID: "codex-0166-fallback-20s-v4", Inputs: retainedV4ContractInputs, PendingSeconds: 20},
		{ID: "codex-0166-fallback-20s-v5", Inputs: retainedV5ContractInputs, PendingSeconds: 20},
		{ID: "codex-0166-fallback-20s-v6", Inputs: retainedV6ContractInputs, PendingSeconds: 20},
		{ID: "codex-0166-fallback-20s-v7", Inputs: retainedV7ContractInputs, PendingSeconds: 20},
		{ID: "codex-0166-fallback-20s-v8", Inputs: retainedV8ContractInputs, PendingSeconds: 20},
		{ID: "codex-0166-fallback-20s-v9", Inputs: retainedV9ContractInputs, PendingSeconds: 20},
		{ID: "codex-0166-fallback-20s-v10", Inputs: retainedV10ContractInputs, PendingSeconds: 20},
		{ID: "codex-0166-fallback-20s-v11", Inputs: retainedV11ContractInputs, PendingSeconds: 20},
		{ID: "codex-0166-fallback-20s-v12", Inputs: retainedV12ContractInputs, PendingSeconds: 20},
		{ID: "codex-0166-fallback-20s-v13", Inputs: retainedV13ContractInputs, PendingSeconds: 20},
		{ID: "codex-0166-fallback-20s-v14", Inputs: retainedV14ContractInputs, PendingSeconds: 20},
		{ID: "codex-0166-fallback-20s-v15", Inputs: retainedV15ContractInputs, PendingSeconds: 20},
		{ID: "codex-0166-fallback-20s-v16", Inputs: retainedV16ContractInputs, PendingSeconds: 20},
		{ID: "codex-0166-fallback-20s-v17", Inputs: retainedV17ContractInputs, PendingSeconds: 20},
		{ID: "codex-0166-fallback-20s-v18", Inputs: retainedV18ContractInputs, PendingSeconds: 20},
		{ID: "codex-0166-fallback-20s-v19", Inputs: retainedV19ContractInputs, PendingSeconds: 20},
		{ID: "codex-0166-fallback-20s-v20", Inputs: retainedV20ContractInputs, PendingSeconds: 20},
		{ID: "codex-0166-fallback-20s-v21", Inputs: retainedV21ContractInputs, PendingSeconds: 20},
		{ID: "codex-0166-fallback-20s-v22", Inputs: retainedV22ContractInputs, PendingSeconds: 20},
		{ID: "codex-0166-fallback-20s-v23", Inputs: retainedV23ContractInputs, PendingSeconds: 20},
		{ID: "codex-0166-fallback-20s-v24", Inputs: retainedV24ContractInputs, PendingSeconds: 20},
		{ID: "codex-0166-fallback-20s-v25", Inputs: retainedV25ContractInputs, PendingSeconds: 20},
		{ID: "codex-0166-fallback-20s-v26", Inputs: retainedV26ContractInputs, PendingSeconds: 20},
		{ID: "codex-0166-fallback-20s-v27", Inputs: retainedV27ContractInputs, PendingSeconds: 20},
		{ID: "codex-0166-fallback-20s-v28", Inputs: retainedV28ContractInputs, PendingSeconds: 20},
		{ID: "codex-0166-fallback-20s-v29", Inputs: retainedV29ContractInputs, PendingSeconds: 20},
		{ID: "codex-0166-fallback-20s-v30", Inputs: retainedV30ContractInputs, PendingSeconds: 20},
		{ID: "codex-0166-fallback-20s-v31", Inputs: retainedV31ContractInputs, PendingSeconds: 20},
		{ID: "codex-0166-fallback-20s-v32", Inputs: retainedV32ContractInputs, PendingSeconds: 20},
		{ID: "codex-0166-fallback-20s-v33", Inputs: retainedV33ContractInputs, PendingSeconds: 20},
		{ID: "codex-0166-fallback-20s-v34", Inputs: retainedV34ContractInputs, PendingSeconds: 20},
		{ID: "codex-0166-fallback-20s-v35", Inputs: retainedV35ContractInputs, PendingSeconds: 20},
		{ID: "codex-0166-fallback-20s-v36", Inputs: retainedV36ContractInputs, PendingSeconds: 20},
		retainedV37TestProfile(t),
		retainedV38TestProfile(t),
		retainedV40TestProfile(t), retainedV39TestProfile(t),
		retainedV41TestProfile(t),
		retainedV42TestProfile(t),
		currentTestProfile(t),
	}
	for _, original := range profiles {
		t.Run(original.ID, func(t *testing.T) {
			if err := original.Validate(); err != nil {
				t.Fatal(err)
			}
			// b.xdb: provider independence remains part of v41 even after it is retained.
			unpinned := original.ID == "codex-readiness-fallback-20s-v41" || original.ID == "codex-readiness-fallback-20s-v42" || original.ID == "codex-readiness-fallback-20s-v43"
			if providerVersionAllowed(original, "codex-cli 0.179.0") != unpinned || !providerVersionAllowed(original, CodexVersion) {
				t.Fatal("provider/profile attribution changed")
			}

			// b.jf1 changes only ordinary waiting uncertainty, from v22 on.
			uncertain := []byte(`{"err_name":"ErrSubmissionUnconfirmed","err_details":{"keys_sent":true,"submission_confirmed":false,"row_state":"waiting"}}`)
			for _, tc := range []struct {
				path, form string
				want       bool
			}{
				{"pending", "ordinary", true},
				{"waiting", "ordinary", original.ID == currentProfileID || original.ID == retainedV42ProfileID || original.ID == retainedV41ProfileID || original.ID == retainedV40ProfileID || original.ID == "codex-0166-fallback-20s-v22" || original.ID == "codex-0166-fallback-20s-v23" || original.ID == "codex-0166-fallback-20s-v24" || original.ID == "codex-0166-fallback-20s-v25" || original.ID == "codex-0166-fallback-20s-v26" || original.ID == "codex-0166-fallback-20s-v27" || original.ID == "codex-0166-fallback-20s-v28" || original.ID == "codex-0166-fallback-20s-v29" || original.ID == "codex-0166-fallback-20s-v30" || original.ID == "codex-0166-fallback-20s-v31" || original.ID == "codex-0166-fallback-20s-v32" || original.ID == "codex-0166-fallback-20s-v33" || original.ID == "codex-0166-fallback-20s-v34" || original.ID == "codex-0166-fallback-20s-v35" || original.ID == "codex-0166-fallback-20s-v36" || original.ID == "codex-0166-fallback-20s-v37" || original.ID == "codex-0166-fallback-20s-v38" || original.ID == "codex-0166-fallback-20s-v39"},
				{"pending", "manual", false},
				{"waiting", "manual", false},
			} {
				if got := original.ResultMatches(tc.path, tc.form, runner.Command{ExitCode: 1}, uncertain); got != tc.want {
					t.Errorf("%s %s uncertainty=%v; want %v", tc.path, tc.form, got, tc.want)
				}
				if !original.ResultMatches(tc.path, tc.form, runner.Command{}, []byte(`{}`)) {
					t.Errorf("%s %s empty success rejected", tc.path, tc.form)
				}
			}
			for _, tc := range []struct {
				name string
				cmd  runner.Command
				data string
			}{
				{"nonempty-success", runner.Command{}, `{"accepted":true}`},
				{"timeout", runner.Command{ExitCode: 1, Timeout: true}, string(uncertain)},
				{"spawn-error", runner.Command{SpawnError: "not started"}, `{}`},
				{"refused", runner.Command{ExitCode: 1}, `{"err_name":"ErrCantSend"}`},
				{"gateway-outcome", runner.Command{ExitCode: 1}, `{"err_name":"ErrSubmissionUnconfirmed","err_details":{"keys_sent":true,"submission_confirmed":false,"row_state":"waiting","outcome":"gateway_refused"}}`},
				{"keys-not-sent", runner.Command{ExitCode: 1}, strings.Replace(string(uncertain), `"keys_sent":true`, `"keys_sent":false`, 1)},
				{"confirmed", runner.Command{ExitCode: 1}, strings.Replace(string(uncertain), `"submission_confirmed":false`, `"submission_confirmed":true`, 1)},
				{"no-state", runner.Command{ExitCode: 1}, strings.Replace(string(uncertain), `"row_state":"waiting"`, `"row_state":""`, 1)},
			} {
				t.Run(tc.name, func(t *testing.T) {
					if original.ResultMatches("pending", "ordinary", tc.cmd, []byte(tc.data)) {
						t.Fatal("accepted a result outside the reviewed send contract")
					}
				})
			}
			for _, other := range profiles {
				if other.ID == original.ID {
					continue
				}
				t.Run("inputs-as-"+other.ID, func(t *testing.T) {
					wrongID := original
					wrongID.ID = other.ID
					// b.xdb: profile revisions may retain identical reviewed inputs.
					sameInputs := reflect.DeepEqual(original.Inputs, other.Inputs) && bytes.Equal(original.CallerContract, other.CallerContract) && original.PendingSeconds == other.PendingSeconds
					if got := wrongID.Validate() == nil; got != sameInputs {
						t.Fatalf("%s with %s inputs: accepted=%v; want %v", other.ID, original.ID, got, sameInputs)
					}
				})
				t.Run("doc-from-"+other.ID, func(t *testing.T) {
					mixed := original
					mixed.Inputs = maps.Clone(original.Inputs)
					mixed.Inputs["docs/caller-contract.md"] = other.Inputs["docs/caller-contract.md"]
					// Distinct profiles may share unchanged documentation bytes.
					unchanged := other.Inputs["docs/caller-contract.md"] == original.Inputs["docs/caller-contract.md"]
					if got := mixed.Validate() == nil; got != unchanged {
						t.Fatalf("%s with %s documentation: valid=%v; want %v", original.ID, other.ID, got, unchanged)
					}
				})
			}
			for _, mode := range []string{"unknown-id", "unknown-hash", "missing-input", "extra-input", "pending-duration"} {
				t.Run(mode, func(t *testing.T) {
					bad := original
					bad.Inputs = maps.Clone(original.Inputs)
					switch mode {
					case "unknown-id":
						bad.ID = "unsupported-profile"
					case "unknown-hash":
						bad.Inputs["pkg/api/sendkeys.go"] = strings.Repeat("0", 64)
					case "missing-input":
						delete(bad.Inputs, "pkg/api/sendkeys.go")
					case "extra-input":
						bad.Inputs["unreviewed.go"] = strings.Repeat("0", 64)
					case "pending-duration":
						bad.PendingSeconds = 21
					}
					if bad.Validate() == nil {
						t.Fatalf("accepted %s profile", mode)
					}
				})
			}
			if original.ID != currentProfileID && original.ID != retainedV42ProfileID && original.ID != retainedV41ProfileID && original.ID != retainedV40ProfileID && original.ID != retainedV39ProfileID && original.ID != retainedV38ProfileID && original.ID != retainedV37ProfileID {
				mixed := original
				mixed.CallerContract = []byte("unexpected section-profile payload")
				if err := mixed.Validate(); err == nil || err.Error() != "unexpected caller contract bytes for whole-file profile" {
					t.Fatalf("retained profile accepted mixed format: %v", err)
				}
			}
		})
	}
}

func putTestFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

// CR-8V-R1-1: retaining v41 preserves its offline provider and phase rules.
// These temporary profile substitutions qualify no new native captures.
func TestCodexReadinessRetainedProviderSemantics(t *testing.T) {
	for _, tc := range []struct {
		profile Profile
		pinned  bool
	}{
		{retainedV38TestProfile(t), true},
		{retainedV39TestProfile(t), true},
		{retainedV40TestProfile(t), true},
		{retainedV41TestProfile(t), false},
		{retainedV42TestProfile(t), false},
		{currentTestProfile(t), false},
	} {
		t.Run(tc.profile.ID, func(t *testing.T) {
			t.Run("qualification", func(t *testing.T) {
				f := specimenFor(t, "cr-e37i-fresh-ordinary-1")
				rebindSyntheticProfile(t, f, tc.profile, "synthetic-retained-profile-control")
				f.loaded(t)
				q := Qualify([]string{f.Root}, nil, f.b.Campaign.ID, f.b.Campaign.ID)
				found := false
				for _, row := range q.Verdict.Results {
					if row.SignalID == "SR-7.2/version-unqualified/startup" {
						found = true
					}
				}
				if found != tc.pinned {
					t.Fatalf("retired phase requirement: present=%t want=%t", found, tc.pinned)
				}
				result(t, Report{Verdict: q.Verdict}, "SR-7.2/startup-prompt/startup", "not_completed")
			})
			t.Run("newer-provider", func(t *testing.T) {
				f := specimenFor(t, "cr-e37i-fresh-ordinary-1")
				rebindSyntheticProfile(t, f, tc.profile, "synthetic-retained-profile-control")
				f.b.Campaign.CodexVersion = "codex-cli 0.179.0"
				f.Put(f.command(t, "codex-version").Stdout, []byte("codex-cli 0.179.0\n"))
				// Match the synthetic receipt in every rollout projection, preserving
				// its byte lengths, prefix joins and all captured input/output.
				for n := range f.b.Cases {
					c := &f.b.Cases[n]
					for _, capture := range []*Capture{c.Before, c.AfterText, c.BeforeAgent, &c.After, &c.Ended, c.Baseline} {
						if capture != nil && capture.RolloutRef != "" {
							f.rollout(capture, func(raw []byte) []byte {
								return bytes.ReplaceAll(raw, []byte(`"cli_version":"0.166.0"`), []byte(`"cli_version":"0.179.0"`))
							})
						}
					}
				}
				f.save()
				l, err := Load(f.Root)
				if tc.pinned {
					if !errors.Is(err, ErrMissing) || l.Attributable {
						t.Fatalf("pinned profile accepted newer provider: %v", err)
					}
					return
				}
				if err != nil || !l.Attributable || l.Bundle.Campaign.CodexVersion != "codex-cli 0.179.0" {
					t.Fatalf("recorded newer provider did not load: %v", err)
				}
				r := Analyze([]string{f.Root}, false)
				if r.Verdict.ProviderVersion != "codex-cli 0.179.0" {
					t.Fatal("analysis lost the recorded provider")
				}
				result(t, r, "fresh-ordinary/item2", "pass")
			})
			t.Run("retired-phase", func(t *testing.T) {
				f := startupSpecimen(t, "version-unqualified")
				f.modeledObservations(t)
				rebindSyntheticProfile(t, f, tc.profile, "synthetic-retained-profile-control")
				f.save()
				l, err := Load(f.Root)
				if tc.pinned {
					if err != nil {
						t.Fatalf("historical version-exclusion evidence did not load: %v", err)
					}
					if err := checkStartup(l, l.Bundle.Cases[0]); err != nil {
						t.Fatalf("historical version-exclusion phase changed: %v", err)
					}
					return
				}
				if !errors.Is(err, ErrMissing) || l.Attributable {
					t.Fatalf("retired phase accepted by loader: %v", err)
				}
				if err := checkStartup(l, l.Bundle.Cases[0]); err == nil || !strings.Contains(err.Error(), "has no version-unqualified startup phase") {
					t.Fatalf("retired phase accepted by startup interpreter: %v", err)
				}
			})
		})
	}
}

// Real temporary SQLite and E1 launch files; no provider/store simulator.
func collectorFixture(t *testing.T) (*runner.Run, Campaign, Identity, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(home, ".config/agent-director/state.db")
	if _, err := apitest.InitStore(path); err != nil {
		t.Fatal(err)
	}
	id := "offline-collector"
	if _, err := apitest.SeedSpawn(path, id, "waiting", home, "off", "", false,
		apitest.WithAgent("codex"), apitest.WithNoPID(),
		apitest.WithExtraEnv(map[string]string{"SECRET_CANARY": "interim-secret-canary"}),
		apitest.WithLaunchIdentity(store.LaunchIdentity{Token: "collector-launch", Socket: "/tmp/offline.sock"})); err != nil {
		t.Fatal(err)
	}
	storeID, schema, err := storeIdentity(context.Background(), home)
	if err != nil {
		t.Fatal(err)
	}
	c := Campaign{CodexVersion: CodexVersion, Home: home, Store: storeID, StoreSchema: schema, CWD: home, CodexHome: filepath.Join(home, ".codex")}
	i, _, err := ReadIdentity(context.Background(), c, id)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := spawn.LaunchDirectory(storeID, i.Launch)
	if err != nil {
		t.Fatal(err)
	}
	putTestFile(t, filepath.Join(dir, "codex-readiness.json"), []byte("{\"watched\":true,\"reason\":\"\"}"))
	putTestFile(t, filepath.Join(dir, "codex-log/codex-tui.log"), []byte("2026-01-01T00:00:00Z INFO tui startup initial frame scheduled\n"))
	putTestFile(t, filepath.Join(home, ".config/agent-director/ad-trail.jsonl"), nil)
	e, err := runner.NewEvidence(filepath.Join(t.TempDir(), "evidence"))
	if err != nil {
		t.Fatal(err)
	}
	clock := tmuxfix.NewClock(time.Date(2026, 1, 1, 0, 0, 1, 0, time.UTC))
	r := &runner.Run{Home: home, Evidence: e, Now: clock.Now}
	return r, c, i, dir
}

func TestCodexReadinessCollectorsPreserveBoundaries(t *testing.T) {
	r, c, i, dir := collectorFixture(t)
	dbPath := filepath.Join(c.Home, ".config/agent-director/state.db")
	before, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	cap := Collect(context.Background(), r, c, i, "before", time.Time{})
	if len(cap.Errors) != 0 || cap.RolloutAbsent || cap.RolloutRef != "" || !cap.Ready || cap.Record == nil || !cap.Record.Watched {
		t.Fatalf("unobserved product-row absence was credited: %+v", cap)
	}
	retained, err := runner.Read(r.Evidence.Root, cap.LogRef)
	if err != nil {
		t.Fatal(err)
	}
	putTestFile(t, filepath.Join(dir, "codex-log/codex-tui.log"), []byte("changed after boundary"))
	got, err := runner.Read(r.Evidence.Root, cap.LogRef)
	if err != nil || !bytes.Equal(got, retained) {
		t.Fatal("mutable launch overwrote retained evidence")
	}
	stale := i
	stale.Launch = "old-launch"
	if got := Collect(context.Background(), r, c, stale, "stale", time.Time{}); len(got.Errors) != 1 || got.Errors[0] != "Start changed before capture" {
		t.Fatalf("stale Start collected: %+v", got)
	}
	if err := os.Remove(filepath.Join(c.Home, ".config/agent-director/ad-trail.jsonl")); err != nil {
		t.Fatal(err)
	}
	if got := Collect(context.Background(), r, c, i, "gap", time.Time{}); len(got.Errors) == 0 {
		t.Fatal("missing trail became empty proof")
	}
	after, err := os.ReadFile(dbPath)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("read-only collector changed database/schema")
	}
	index, err := r.Evidence.Index()
	if err != nil {
		t.Fatal(err)
	}
	for name := range index {
		b, err := runner.Read(r.Evidence.Root, name)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(b, []byte("interim-secret-canary")) {
			t.Fatalf("secret canary leaked into %s", name)
		}
	}
}

// beginRolloutCollection is the only candidate-only test adapter. Red runs on
// a6cc2053 replace its body with the original Collect call, without an observer;
// all filesystem setup, verdict assertions and privacy checks stay identical.
func beginRolloutCollection(t *testing.T, r *runner.Run, c Campaign, i Identity, start *runner.Command, mode string, saved *Capture) func(context.Context, string) Capture {
	t.Helper()
	e := &exercise{r: r, c: c, goalEnvironment: goalEnvironmentFixture{home: c.Home, codexHome: c.CodexHome, socket: i.Socket}}
	var extra map[string]string
	if mode == "tmux-home" || mode == "unsigned-home" {
		e.goalEnvironment = nil // Exercise the actual tmux launch-environment reader.
		if mode == "unsigned-home" {
			extra = map[string]string{"CODEX_HOME": c.CodexHome}
		}
	}
	o, err := e.observeStart(context.Background(), c, i.Instance, "inventory", extra, saved)
	if err != nil {
		t.Fatal(err)
	}
	if mode == "aggregate-bound" {
		// TR-7m-1: exercise the real byte cutoff independently of machine speed.
		o.inventoryContext = func(parent context.Context, limit time.Duration) (context.Context, context.CancelFunc) {
			if limit != 2*time.Second {
				t.Fatalf("inventory timeout = %v, want 2s", limit)
			}
			return context.WithCancel(parent)
		}
	}
	start.Started, start.Ended = r.Now(), r.Now()
	start.DurationNS = start.Ended.Sub(start.Started).Nanoseconds()
	o.start = *start
	return func(ctx context.Context, label string) Capture { return Collect(ctx, r, c, i, label, start.Started, o) }
}

// b.e37, t2.hm7.64.xw: Ubuntu's setgid directories remain observable only
// when group writes belong to the observer's effective group.
func TestCodexReadinessInventoryDirectoryGroups(t *testing.T) {
	for _, target := range []string{".", "sessions/2026/01/01"} {
		for _, mode := range []string{"same-group", "world-write", "private"} {
			t.Run(target+"/"+mode, func(t *testing.T) {
				r, c, _, _ := collectorFixture(t)
				leaf := filepath.Join(c.CodexHome, "sessions/2026/01/01")
				if err := os.MkdirAll(leaf, 0700); err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(c.CodexHome, target)
				permissions := os.FileMode(0775) | os.ModeSetgid
				if mode == "private" {
					permissions = 0755
				}
				if mode == "world-write" {
					permissions = 0777 | os.ModeSetgid
				}
				if err := os.Chown(path, -1, os.Getegid()); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(path, permissions); err != nil {
					t.Fatal(err)
				}
				o := &rolloutObserver{baseline: RolloutBaseline{Home: c.CodexHome, CWD: c.CWD, Owner: uint32(os.Geteuid())}}
				snap, _ := observeRollouts(context.Background(), o, true, r.Now)
				if mode == "world-write" {
					if snap.Complete || !reflect.DeepEqual(snap.Problems, []string{"unsafe rollout directory ownership or type"}) {
						t.Fatalf("unsafe directory credited: %+v", snap)
					}
					return
				}
				if !snap.Complete || len(snap.Problems) != 0 {
					t.Fatalf("safe directory rejected: %+v", snap)
				}
				if mode == "private" {
					return // Strict-rule positive control, also valid on old source.
				}
				raw, err := json.Marshal(snap)
				if err != nil {
					t.Fatal(err)
				}
				var projection map[string]any
				if err := json.Unmarshal(raw, &projection); err != nil {
					t.Fatal(err)
				}
				if projection["observer_egid"] != float64(os.Getegid()) {
					t.Fatalf("same-group setgid directory rejected or egid lost: %+v", snap)
				}
				for _, raw := range projection["roots"].([]any) {
					root := raw.(map[string]any)
					if root["path"] == target {
						file := root["file"].(map[string]any)
						if root["absent"] == true || file["gid"] != float64(os.Getegid()) || uint32(file["mode"].(float64))&07777 != 02775 {
							t.Fatalf("directory metadata lost: %+v", root)
						}
						return
					}
				}
				t.Fatal("observed directory missing from projection")
			})
		}
	}
}

func TestCodexReadinessProviderInventory(t *testing.T) {
	// b.e37 CR-1: real provider files, independent discovery and saved prefixes.
	for _, mode := range []string{"empty", "tmux-home", "unsigned-home", "sessions", "archive", "local-date", "unrelated", "resume-old-date", "resume-old-date-extra", "unsafe-home", "missing-home", "unsafe-root", "invalid-header", "future-header", "changed-old-file", "replaced-root", "entry-bound", "header-bound", "aggregate-bound", "inventory-time"} {
		t.Run(mode, func(t *testing.T) {
			r, campaign, identity, _ := collectorFixture(t)
			r.Socket = identity.Socket
			r.Commands = &runner.Commands{Environment: []string{"HOME=" + campaign.Home}}
			at := time.Date(2026, 1, 1, 23, 59, 59, 0, time.UTC)
			if mode == "local-date" {
				old := time.Local
				time.Local = time.FixedZone("inventory-west", -8*60*60)
				t.Cleanup(func() { time.Local = old })
				at = time.Date(2026, 1, 2, 7, 59, 59, 0, time.UTC)
			}
			r.Now = func() time.Time { at = at.Add(time.Nanosecond); return at }
			putTestFile(t, filepath.Join(campaign.CodexHome, "sessions/1999/01/01/old"), []byte("unrelated historical body canary"))
			// Old dates must not be enumerated, even when entries are unsafe.
			if err := os.Symlink("/not-followed", filepath.Join(campaign.CodexHome, "sessions/1999/01/01/link")); err != nil {
				t.Fatal(err)
			}
			old := filepath.Join(campaign.CodexHome, "archived_sessions/old.jsonl")
			if mode == "changed-old-file" {
				putTestFile(t, old, []byte("baseline metadata only\n"))
			}
			if mode == "replaced-root" {
				putTestFile(t, filepath.Join(campaign.CodexHome, "archived_sessions/.keep"), nil)
			}
			var saved *Capture
			if strings.HasPrefix(mode, "resume-old-date") {
				// TR-7m-2: the owned file shares an old leaf with the unsafe,
				// unrelated history above; only its direct lookup is allowed.
				session := "30000000-0000-4000-8000-000000000098"
				transcript := filepath.Join(campaign.CodexHome, "sessions/1999/01/01/saved.jsonl")
				later := at
				at = time.Date(1999, 1, 1, 12, 0, 0, 0, time.UTC)
				header, err := json.Marshal(map[string]any{"type": "session_meta", "timestamp": at, "payload": map[string]any{"id": session, "cwd": campaign.CWD, "cli_version": "0.166.0"}})
				if err != nil {
					t.Fatal(err)
				}
				prefix := append(append(header, '\n'), []byte("{\"type\":\"event_msg\",\"payload\":{\"type\":\"task_started\"}}\n{\"type\":\"event_msg\",\"payload\":{\"type\":\"user_message\",\"message\":\"owned saved prompt\"}}\n{\"type\":\"event_msg\",\"payload\":{\"type\":\"task_complete\"}}\n")...)
				putTestFile(t, transcript, prefix)
				seed := func(state, launch string) Identity {
					t.Helper()
					dbPath := filepath.Join(campaign.Home, ".config/agent-director/state.db")
					db, err := store.Open(dbPath)
					if err != nil {
						t.Fatal(err)
					}
					err = storefix.DeleteWithExit(t, db, identity.Instance)
					db.Close()
					if err != nil {
						t.Fatal(err)
					}
					if _, err := apitest.SeedSpawn(dbPath, identity.Instance, state, campaign.CWD, "off", session, false,
						apitest.WithAgent("codex"), apitest.WithNoPID(), apitest.WithJsonlPath(transcript),
						apitest.WithExtraEnv(map[string]string{"SECRET_CANARY": "interim-secret-canary"}),
						apitest.WithLaunchIdentity(store.LaunchIdentity{Token: launch, Socket: identity.Socket})); err != nil {
						t.Fatal(err)
					}
					i, _, err := ReadIdentity(context.Background(), campaign, identity.Instance)
					if err != nil {
						t.Fatal(err)
					}
					return i
				}
				identity = seed("ended", identity.Launch)
				prior := Collect(context.Background(), r, campaign, identity, "saved", time.Time{})
				saved = &prior
				if len(prior.Errors) != 0 || prior.RolloutRef == "" || prior.RolloutBytes != int64(len(prefix)) {
					t.Fatalf("saved transcript capture is incomplete: %+v", prior)
				}
				at = later
				identity = seed("waiting", "collector-resume-launch")
			}
			start := runner.Command{Name: "inventory-start", Argv: []string{filepath.Join(campaign.Home, ".config/agent-director/bin/agent-director"), "spawn", "--instance-id", identity.Instance}, Stdout: "raw/start.stdout", Stderr: "raw/start.stderr"}
			if saved != nil {
				start.Argv[1] = "resume"
			}
			if mode == "tmux-home" || mode == "unsigned-home" {
				bin := filepath.Join(t.TempDir(), "tmux")
				global := campaign.CodexHome
				if mode == "unsigned-home" {
					global = filepath.Join(campaign.Home, "other-codex")
				}
				globals := fmt.Sprintf("HOME=\"%s\"; export HOME;\nCODEX_HOME=\"%s\"; export CODEX_HOME;\nPRIVATE=\"interim-global-env-canary\"; export PRIVATE;\n", campaign.Home, global)
				script := "#!/bin/sh\ncase \" $* \" in\n*' show-options '*) printf 'update-environment\\n';;\n*' show-environment '*) cat <<'VALUES'\n" + globals + "VALUES\n;;\n*) exit 99;;\nesac\n"
				putTestFile(t, bin, []byte(script))
				if err := os.Chmod(bin, 0700); err != nil {
					t.Fatal(err)
				}
				t.Setenv("PATH", filepath.Dir(bin)+":/usr/bin:/bin")
				r.Commands.Environment = []string{"HOME=" + campaign.Home, "CODEX_HOME=" + filepath.Join(campaign.Home, "wrong-client-home")}
			}
			collect := beginRolloutCollection(t, r, campaign, identity, &start, mode, saved)
			if err := r.Evidence.Put(start.Stdout, []byte("{}")); err != nil {
				t.Fatal(err)
			}
			if err := r.Evidence.Put(start.Stderr, nil); err != nil {
				t.Fatal(err)
			}
			at = at.Add(2 * time.Second) // Cross UTC midnight without waiting.
			path := filepath.Join(campaign.CodexHome, "sessions/2026/01/02/new.jsonl")
			if mode == "local-date" {
				path = filepath.Join(campaign.CodexHome, "sessions/2026/01/01/new.jsonl")
			}
			if mode == "archive" {
				path = filepath.Join(campaign.CodexHome, "archived_sessions/new.jsonl")
			}
			cwd, created := campaign.CWD, start.Started
			if mode == "unrelated" {
				cwd = filepath.Join(campaign.CWD, "other-project")
			}
			if mode == "future-header" {
				created = at.Add(time.Hour)
			}
			header, err := json.Marshal(map[string]any{"type": "session_meta", "timestamp": created, "payload": map[string]any{"id": "30000000-0000-4000-8000-000000000099", "cwd": cwd, "cli_version": "0.166.0", "private": "unrelated header canary"}})
			if err != nil {
				t.Fatal(err)
			}
			body := append(append(header, '\n'), []byte("unrelated message and goal body canary\n")...)
			want := "not_completed"
			switch mode {
			case "empty", "resume-old-date":
				want = "pass"
			case "sessions", "archive", "local-date", "tmux-home", "unsigned-home", "resume-old-date-extra":
				putTestFile(t, path, body)
				want = "fail"
			case "unrelated":
				putTestFile(t, path, body)
				want = "pass"
			case "unsafe-home":
				if err := os.Chmod(campaign.CodexHome, 0777); err != nil {
					t.Fatal(err)
				}
			case "missing-home":
				if err := os.Rename(campaign.CodexHome, campaign.CodexHome+"-moved"); err != nil {
					t.Fatal(err)
				}
			case "unsafe-root":
				if err := os.Symlink(t.TempDir(), filepath.Join(campaign.CodexHome, "archived_sessions")); err != nil {
					t.Fatal(err)
				}
			case "invalid-header":
				putTestFile(t, path, []byte("{not a complete header"))
			case "future-header":
				putTestFile(t, path, body)
			case "changed-old-file":
				putTestFile(t, old, body)
			case "replaced-root":
				root := filepath.Join(campaign.CodexHome, "archived_sessions")
				if err := os.Rename(root, root+"-old"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(root, 0700); err != nil {
					t.Fatal(err)
				}
			case "entry-bound":
				for n := 0; n < 4097; n++ {
					putTestFile(t, filepath.Join(filepath.Dir(path), fmt.Sprintf("entry-%04d", n)), nil)
				}
			case "header-bound":
				putTestFile(t, path, append(bytes.Repeat([]byte{' '}, 64<<10), body...))
			case "aggregate-bound":
				header, err := json.Marshal(map[string]any{"type": "session_meta", "timestamp": created, "payload": map[string]any{"id": "30000000-0000-4000-8000-000000000099", "cwd": filepath.Join(cwd, "unrelated"), "cli_version": "0.166.0"}})
				if err != nil {
					t.Fatal(err)
				}
				padded := append(append(bytes.Repeat([]byte{' '}, 65000-len(header)), header...), '\n')
				for n := 0; n < 130; n++ {
					putTestFile(t, filepath.Join(filepath.Dir(path), fmt.Sprintf("header-%03d.jsonl", n)), padded)
				}
			case "inventory-time":
				r.Now = func() time.Time { at = at.Add(3 * time.Second); return at }

			}
			ctx := context.Background()

			before, err := os.ReadFile(filepath.Join(campaign.Home, ".config/agent-director/state.db"))
			if err != nil {
				t.Fatal(err)
			}
			cap := collect(ctx, "boundary")
			c := Case{Kind: "fresh", Start: start, After: cap}
			if saved != nil {
				c.Kind, c.Baseline = "resume", saved
			}
			raw, err := json.Marshal(start)
			if err != nil {
				t.Fatal(err)
			}
			if err = r.Evidence.Put("commands.jsonl", append(raw, '\n')); err != nil {
				t.Fatal(err)
			}
			index, err := r.Evidence.Index()
			if err != nil {
				t.Fatal(err)
			}
			l := Loaded{Root: r.Evidence.Root, Commands: []runner.Command{start}, Bundle: Bundle{Campaign: campaign, Cases: []Case{c}}, Manifest: runner.Manifest{Artifacts: index, Owned: []runner.Owned{{InstanceID: identity.Instance, LaunchToken: identity.Launch, Socket: identity.Socket, Agent: identity.Agent}}}}
			if saved != nil {
				l.Manifest.Owned = append(l.Manifest.Owned, runner.Owned{InstanceID: saved.Identity.Instance, LaunchToken: saved.Identity.Launch, Socket: saved.Identity.Socket, Agent: saved.Identity.Agent})
				if err := checkCaptureEvidence(l, *saved); err != nil {
					t.Fatalf("saved transcript capture is not attributed: %v", err)
				}
			}
			if err := checkCaptureBinding(l, cap); err != nil {
				t.Fatalf("inventory control is not attributed: %v", err)
			}
			if err := checkCommandEvidence(l, start); err != nil {
				t.Fatalf("inventory Start is not evidenced: %v", err)
			}
			if saved != nil || mode == "entry-bound" || mode == "aggregate-bound" {
				if err := checkCaptureEvidence(l, cap); err != nil {
					t.Fatalf("inventory control broke indexed evidence: %v", err)
				}
			}
			row := verdictResult("absence", "independent no-input evidence", nil, noSubmittedInput(l, c, cap))
			result(t, Report{Verdict: runner.Verdict{Results: []runner.Result{row}}}, "absence", want)
			if saved != nil || mode == "entry-bound" || mode == "aggregate-bound" {
				// Decode the additive evidence without candidate-only types, so
				// the baseline adapter never replaces these behavior assertions.
				type snapshot struct {
					Entries     int      `json:"entries"`
					HeaderBytes int      `json:"header_bytes"`
					Complete    bool     `json:"complete"`
					Problems    []string `json:"problems"`
					Dates       []string `json:"dates"`
					Candidates  []struct {
						Path    string `json:"path"`
						Session string `json:"session"`
						Resume  bool   `json:"resume"`
					} `json:"candidates"`
				}
				var evidence struct {
					Observation *struct {
						Baseline struct {
							Resume       *Capture `json:"resume"`
							PrefixSHA256 string   `json:"resume_prefix_sha256"`
							Snapshot     snapshot `json:"snapshot"`
						} `json:"baseline"`
						Snapshot snapshot `json:"snapshot"`
					} `json:"rollout_observation"`
				}
				raw, err := json.Marshal(cap)
				if err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(raw, &evidence); err != nil {
					t.Fatal(err)
				}
				if evidence.Observation == nil {
					t.Fatal("collector omitted independent inventory evidence")
				}
				observed := evidence.Observation.Snapshot
				if mode == "entry-bound" || mode == "aggregate-bound" {
					entries, headerBytes := 4096, 0
					problems := []string{"directory entry bound reached"}
					if mode == "aggregate-bound" {
						entries, headerBytes = 130, 8<<20
						problems = []string{"rollout header unavailable or exceeds bound", "aggregate header bound reached"}
					}
					if observed.Entries != entries || observed.HeaderBytes != headerBytes || observed.Complete || !reflect.DeepEqual(observed.Problems, problems) {
						t.Fatalf("collector cutoff: entries=%d bytes=%d complete=%t problems=%q; want entries=%d bytes=%d complete=false problems=%q", observed.Entries, observed.HeaderBytes, observed.Complete, observed.Problems, entries, headerBytes, problems)
					}
				} else {
					baseline := evidence.Observation.Baseline
					prefix, err := l.read(saved.RolloutRef)
					if err != nil {
						t.Fatal(err)
					}
					retained, err := l.read(cap.RolloutRef)
					if err != nil || !bytes.Equal(retained, prefix) || !saved.Ended.Before(start.Started) || !reflect.DeepEqual(baseline.Resume, saved) || baseline.PrefixSHA256 != runner.Digest(prefix) {
						t.Fatalf("resume lost its unchanged pre-Start prefix: read=%v baseline=%+v", err, baseline)
					}
					for n, snap := range []snapshot{baseline.Snapshot, observed} {
						entries, candidates := 0, 1
						if n == 1 && mode == "resume-old-date-extra" {
							entries, candidates = 1, 2
						}
						if !snap.Complete || len(snap.Problems) != 0 || snap.Entries != entries || len(snap.Candidates) != candidates {
							t.Fatalf("resume inventory %d did not isolate owned history: %+v", n, snap)
						}
						for _, date := range snap.Dates {
							if date == "1999/01/01" {
								t.Fatal("old saved leaf entered the date enumeration")
							}
						}
						resumes := 0
						for _, candidate := range snap.Candidates {
							if candidate.Resume {
								resumes++
								if candidate.Session != saved.Identity.Session || filepath.Join(campaign.CodexHome, candidate.Path) != saved.Identity.Transcript {
									t.Fatalf("resume inventory %d observed another saved transcript: %+v", n, candidate)
								}
							}
						}
						if resumes != 1 {
							t.Fatalf("resume inventory %d retained %d saved candidates, want 1", n, resumes)
						}
					}
					if mode == "resume-old-date-extra" && row.Reason != "independently observed owned rollout contradicts absence of new conversation activity" {
						t.Fatalf("extra rollout failed for another reason: %+v", row)
					}
				}
			}
			after, err := os.ReadFile(filepath.Join(campaign.Home, ".config/agent-director/state.db"))
			if err != nil || !bytes.Equal(before, after) {
				t.Fatal("observer mutated database/schema")
			}
			index, err = r.Evidence.Index()
			if err != nil {
				t.Fatal(err)
			}
			for ref := range index {
				data, err := runner.Read(r.Evidence.Root, ref)
				if err != nil {
					t.Fatal(err)
				}
				for _, canary := range []string{"interim-secret-canary", "interim-global-env-canary", "unrelated header canary", "unrelated message and goal body canary", "unrelated historical body canary"} {
					if bytes.Contains(data, []byte(canary)) {
						t.Fatalf("private provider data retained in %s", ref)
					}
				}
			}
		})
	}
}

func TestCodexReadinessObservationIntegrity(t *testing.T) {
	// CR-1: the additive projection must remain tied to its indexed artifact
	// at each structurally distinct Capture nesting site.
	for _, site := range []string{"case", "saved-baseline", "goal-rpc", "person-answer"} {
		t.Run(site, func(t *testing.T) {
			phase := "fresh-ordinary"
			if site == "goal-rpc" {
				phase = "paused-goal"
			}
			if strings.HasPrefix(site, "person-") {
				phase = "pre-trust-off"
			}
			f := specimenFor(t, phase)
			f.modeledObservations(t)
			f.loaded(t)
			cap := &f.b.Cases[0].After
			switch site {
			case "saved-baseline":
				cap = f.b.Cases[1].Baseline
			case "goal-rpc":
				cap = &f.b.Goal.RPC.After
			case "person-answer":
				cap = &f.b.Cases[0].Startup.People[0].Before
			}
			if err := json.Unmarshal([]byte(`{"rollout_observation_ref":"raw/wrong-observation.json"}`), cap); err != nil {
				t.Fatal(err)
			}
			f.Put("raw/wrong-observation.json", []byte(`{"version":1}`))
			if site == "person-answer" {
				f.personPublication(t, f.b.Cases[0].Startup.People[0])
			}
			f.save()
			_, err := Load(f.Root)
			if err == nil || isMissing(err) || !strings.Contains(err.Error(), "rollout observation differs from indexed projection") {
				t.Fatalf("contradictory observation was accepted: %v", err)
			}
		})
	}
}

func TestCodexReadinessMetadataInventory(t *testing.T) {
	for _, mode := range []string{"complete", "empty", "absent", "missing-record", "unwatched", "symlink-entry", "directory-entry", "symlink-folder", "unsafe-mode", "entry-bound", "changed-start", "stat-error", "foreign-owner", "replaced", "deadline"} {
		t.Run(mode, func(t *testing.T) {
			r, c, i, dir := collectorFixture(t)
			folder := filepath.Join(dir, "codex-log")
			if err := os.Remove(filepath.Join(folder, "codex-tui.log")); err != nil {
				t.Fatal(err)
			}
			want := "complete"
			deps := inventoryDeps{}
			var observed []FileSize
			switch mode {
			case "complete":
				putTestFile(t, filepath.Join(folder, "state.db"), []byte("1234567"))
				putTestFile(t, filepath.Join(folder, "state.db-wal"), []byte("123"))
				// A regular unreadable payload must still contribute its stat size.
				if err := os.Chmod(filepath.Join(folder, "state.db"), 0000); err != nil {
					t.Fatal(err)
				}
			case "absent":
				if err := os.Remove(folder); err != nil {
					t.Fatal(err)
				}
				want = "absent"
			case "missing-record":
				if err := os.Remove(filepath.Join(dir, "codex-readiness.json")); err != nil {
					t.Fatal(err)
				}
				want = "unwatched_or_unsafe"
			case "unwatched":
				putTestFile(t, filepath.Join(dir, "codex-readiness.json"), []byte("{\"watched\":false,\"reason\":\"interim exclusion\"}"))
				want = "unwatched_or_unsafe"
			case "symlink-entry":
				if err := os.Symlink(filepath.Join(t.TempDir(), "missing"), filepath.Join(folder, "link")); err != nil {
					t.Fatal(err)
				}
				want = "partial"
			case "directory-entry":
				putTestFile(t, filepath.Join(folder, "nested/secret"), []byte("do not recurse"))
				want = "partial"
			case "symlink-folder":
				if err := os.Remove(folder); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(t.TempDir(), folder); err != nil {
					t.Fatal(err)
				}
				want = "unsafe"
			case "unsafe-mode":
				if err := os.Chmod(folder, 0755); err != nil {
					t.Fatal(err)
				}
				want = "unsafe"
			case "entry-bound":
				for n := 0; n < 257; n++ {
					putTestFile(t, filepath.Join(folder, fmt.Sprintf("f-%03d", n)), nil)
				}
				want = "truncated"
			case "changed-start":
				i.Life++
				want = "identity_changed"
			case "stat-error", "foreign-owner", "replaced", "deadline":
				putTestFile(t, filepath.Join(folder, "good"), []byte("12345"))
				putTestFile(t, filepath.Join(folder, "other"), []byte("123"))
				want = "partial"
				deps.statAt = func(fd int, name string, st *unix.Stat_t, flags int) error {
					if err := unix.Fstatat(fd, name, st, flags); err != nil {
						return err
					}
					if name == "other" && mode == "stat-error" {
						return unix.EIO
					}
					if name == "other" && mode == "foreign-owner" {
						st.Uid++
						return nil
					}
					observed = append(observed, FileSize{name, st.Size})
					return nil
				}
				if mode == "replaced" {
					want = "replaced"
					replacement := t.TempDir()
					deps.reopen = func(string) (*os.File, error) { return openDirectory(replacement) }
				}
				if mode == "deadline" {
					want = "timeout"
					deps.contextErr = func(ctx context.Context) error {
						if len(observed) == 1 {
							return context.DeadlineExceeded
						}
						return ctx.Err()
					}
				}
			}
			v := inventoryLogFolder(context.Background(), c, i, "fresh-ordinary", "counted-turn", r.Now, deps)
			if v.Status != want || v.Complete != (want == "complete") || (v.Total != nil) != (want == "complete") {
				t.Fatalf("inventory %s: %+v", mode, v)
			}
			if mode == "complete" && (*v.Total != 10 || !reflect.DeepEqual(v.Files, []FileSize{{"state.db", 7}, {"state.db-wal", 3}}) || !reflect.DeepEqual(v.Sidecars, []string{"state.db-wal"})) {
				t.Fatal(v)
			}
			if mode == "empty" && (*v.Total != 0 || len(v.Files) != 0) {
				t.Fatal(v)
			}
			if (mode == "symlink-entry" || mode == "directory-entry") && (len(v.Excluded) != 1 || v.Excluded[0].Reason != "non_regular" || len(v.Files) != 0) {
				t.Fatal(v)
			}
			if mode == "stat-error" || mode == "foreign-owner" {
				reason := "stat_error"
				if mode == "foreign-owner" {
					reason = "foreign_owner"
				}
				if !reflect.DeepEqual(v.Excluded, []ExcludedEntry{{"other", reason}}) || !reflect.DeepEqual(v.Files, []FileSize{{"good", 5}}) {
					t.Fatalf("failed metadata became a regular file: %+v", v)
				}
			}
			if mode == "deadline" && (len(observed) != 1 || !reflect.DeepEqual(v.Files, observed) || len(v.Excluded) != 0) {
				t.Fatalf("deadline lost or invented partial observations: %+v", v)
			}
			if mode == "replaced" {
				files := map[string]int64{}
				for _, file := range v.Files {
					files[file.Name] = file.Bytes
				}
				if !reflect.DeepEqual(files, map[string]int64{"good": 5, "other": 3}) || len(v.Excluded) != 0 {
					t.Fatalf("replacement lost traversal observations: %+v", v)
				}
			}
		})
	}
}

// Reuse the setup gate's synthetic command seam for phases with real receipts.
// The store, installed files, campaign and private runtime are real temp resources.
type readinessSetupFixture struct {
	o            Options
	phase        bool
	caseCommands int
	keeperCalls  int
	newRun       func(string) *runner.Run
}

func setupReadinessFixture(t *testing.T, kit, mode string) *readinessSetupFixture {
	t.Helper()
	k, err := runner.VerifyKit(kit)
	if err != nil {
		t.Fatal(err)
	}
	scope := t.TempDir()
	home := filepath.Join(scope, "home")
	if err := os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	codexHome := filepath.Join(home, ".codex")
	if err := os.Mkdir(codexHome, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CODEX_HOME", codexHome)
	bin := filepath.Join(scope, "prerequisites")
	for _, name := range []string{"claude", "tmux", "sqlite3", "bash", "cp", "jq"} {
		path := filepath.Join(bin, name)
		putTestFile(t, path, []byte("#!/bin/sh\nexit 99\n"))
		if err := os.Chmod(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	payload, err := os.ReadFile(filepath.Join(kit, "payload/agent-director-linux-"+runtime.GOARCH))
	if err != nil {
		t.Fatal(err)
	}
	o := Options{testRoot: scope, Root: filepath.Join(scope, "campaign"), Backup: filepath.Join(scope, "backup"), CodexSource: filepath.Join(scope, "native"), Maintenance: true, Attempt: "setup"}
	if mode == "setup-native" {
		payload = []byte("#!/bin/sh\nexit 0\n")
	}
	putTestFile(t, o.CodexSource, payload)
	o.CodexSHA256 = runner.Digest(payload)
	if mode == "setup-hash" {
		o.CodexSHA256 = strings.Repeat("0", 64)
	}
	if mode == "setup-profile" {
		name := "readiness/docs/caller-contract.md"
		original, err := runner.Read(kit, name)
		if err != nil {
			t.Fatal(err)
		}
		manifest, err := runner.Read(kit, "kit.json")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			putTestFile(t, filepath.Join(kit, name), original)
			putTestFile(t, filepath.Join(kit, "kit.json"), manifest)
		})
		if bytes.Count(original, []byte("## Ordinary text submission\n")) != 1 {
			t.Fatal("submission heading changed; re-read its contract")
		}
		changed := []byte(strings.Replace(string(original), "## Ordinary text submission\n", "## Ordinary text submission\n\nChanged send contract.\n", 1))
		putTestFile(t, filepath.Join(kit, name), changed)
		var altered runner.Kit
		if err := json.Unmarshal(manifest, &altered); err != nil {
			t.Fatal(err)
		}
		altered.Files[name] = runner.Artifact{SHA256: runner.Digest(changed), Bytes: int64(len(changed))}
		putTestJSON(t, filepath.Join(kit, "kit.json"), altered)
	}
	f := &readinessSetupFixture{o: o}
	gatePassed := errors.New("controlled stop after campaign gate")
	execute := func(ctx context.Context, argv, environment []string, out, errout io.Writer) (int, error) {
		verb := argv[1]
		text := "{}"
		switch {
		case len(argv) == 2 && (argv[0] == filepath.Join(kit, "payload/agent-director-linux-"+runtime.GOARCH) && verb == "--install-version-facts" ||
			argv[0] == filepath.Join(kit, "payload/agent-director-admin-linux-"+runtime.GOARCH) && verb == "version-facts"):
			return runner.Exec(ctx, argv, environment, out, errout)
		case argv[0] == "claude" && verb == "auth":
			text = `{"loggedIn":true,"subscriptionType":"synthetic","account":"setup-secret-canary"}`
		case argv[0] == "claude" && verb == "--version":
			text = "synthetic-claude-version"
		case argv[0] == "tmux":
			f.keeperCalls++
			return 1, gatePassed
		case argv[0] == "bash":
			for _, component := range []string{"agent-director", "agent-director-admin"} {
				b, err := os.ReadFile(filepath.Join(kit, "payload", component+"-linux-"+runtime.GOARCH))
				if err != nil {
					return 1, err
				}
				dir := "bin"
				if component == "agent-director-admin" {
					dir = "admin"
				}
				putTestFile(t, filepath.Join(home, ".config/agent-director", dir, component), b)
			}
			putTestFile(t, filepath.Join(home, ".config/agent-director/config.toml"), []byte("[launch]\n"))
		case verb == "version":
			text = fmt.Sprintf(`{"version":%q,"commit":%q}`, k.Version, k.CommitStamp)
		case verb == "--version":
			text = CodexVersion
			if mode == "provider-current" {
				text = "codex-cli 0.179.0"
			}
			if mode == "provider-future" {
				text = "codex-cli 9.999.0"
			}
			if mode == "setup-version" || f.phase && mode == "phase-version" {
				text = ""
				if f.phase {
					text = "codex-cli 0.166.1"
				}
			}
		case verb == "login":
			text = "Logged in using ChatGPT"
			if mode == "setup-subscription" || f.phase && mode == "phase-subscription" {
				text = "Not logged in: setup-secret-canary"
			}
		case verb == "list":
			if _, err := apitest.InitStore(filepath.Join(home, ".config/agent-director/state.db")); err != nil {
				return 1, err
			}
		case verb == "make-template":
			agent, delivery := argValue(argv, "--agent"), argValue(argv, "--delivery")
			fields := apitest.TemplateFields{Agent: agent, CWD: argValue(argv, "--cwd")}
			if agent == "claude" {
				if delivery != "busy_send" {
					return 1, errors.New("Claude seed template must state busy_send delivery")
				}
				fields.Delivery = &delivery
			} else if delivery != "" {
				return 1, errors.New("Codex template must omit delivery")
			}
			body := apitest.TemplateBody(fields)
			if _, err := apitest.SeedTemplate(filepath.Join(home, ".config/agent-director/templates"), argValue(argv, "--name"), body); err != nil {
				return 1, err
			}
		case verb == "spawn" || verb == "resume" || verb == "send-keys":
			f.caseCommands++
			return 1, errors.New("prerequisite refusal reached a case")
		default:
			return 1, fmt.Errorf("unexpected setup command %v", argv)
		}
		_, err := io.WriteString(out, text)
		return 0, err
	}
	f.newRun = func(label string) *runner.Run {
		r, err := runner.NewRunForTest(scope, home, kit, filepath.Join(scope, label+"-evidence"), "codex-readiness-"+label, 0)
		if err != nil {
			t.Fatal(err)
		}
		r.Commands.Execute = execute
		return r
	}
	return f
}

func TestCodexReadinessSetupAndPhaseGates(t *testing.T) {
	kit := readinessKit(t)
	for _, mode := range []string{"valid", "provider-current", "provider-future", "setup-version", "setup-subscription", "setup-profile", "setup-native", "setup-hash", "phase-profile", "phase-version", "phase-subscription", "phase-candidate", "phase-contract", "phase-executable", "phase-config", "phase-store"} {
		t.Run(mode, func(t *testing.T) {
			f := setupReadinessFixture(t, kit, mode)
			o := f.o
			r := f.newRun("setup")
			v, err := RunSetup(context.Background(), r, o)
			if err != nil {
				t.Fatal(err)
			}
			want := "pass"
			if strings.HasPrefix(mode, "setup-") {
				want = "not_completed"
			}
			if v.Status != want || f.caseCommands != 0 || f.keeperCalls != 0 {
				t.Fatalf("setup gate: status=%s want=%s cases=%d keeper=%d results=%+v", v.Status, want, f.caseCommands, f.keeperCalls, v.Results)
			}
			if want == "pass" {
				c, err := loadCampaignAt(o.testRoot, o.Root)
				if err != nil {
					t.Fatal(err)
				}
				if mode == "provider-current" && c.CodexVersion != "codex-cli 0.179.0" || mode == "provider-future" && c.CodexVersion != "codex-cli 9.999.0" {
					t.Fatalf("setup lost selected provider version: %q", c.CodexVersion)
				}
				if c.Contract.ID != currentProfileID || c.Contract.PendingSeconds != 20 || !reflect.DeepEqual(c.Contract, currentTestProfile(t)) || c.Contract.Validate() != nil {
					t.Fatalf("new setup did not use the current reviewed profile: id=%s, document bytes=%d", c.Contract.ID, len(c.Contract.CallerContract))
				}
				switch mode {
				case "phase-profile":
					// Exercise the live gate without relabeling a current kit's
					// finalized evidence as a legacy-profile campaign.
					for _, profile := range []Profile{
						specimenFor(t, "setup").b.Campaign.Contract,
						specimenFor(t, "cr-e37i-setup-1").b.Campaign.Contract,
						{ID: retainedV3ProfileID, Inputs: maps.Clone(retainedV3ContractInputs), PendingSeconds: 20},
						{ID: retainedV4ProfileID, Inputs: maps.Clone(retainedV4ContractInputs), PendingSeconds: 20},
						{ID: retainedV5ProfileID, Inputs: maps.Clone(retainedV5ContractInputs), PendingSeconds: 20},
						{ID: retainedV6ProfileID, Inputs: maps.Clone(retainedV6ContractInputs), PendingSeconds: 20},
						{ID: retainedV7ProfileID, Inputs: maps.Clone(retainedV7ContractInputs), PendingSeconds: 20},
						{ID: retainedV8ProfileID, Inputs: maps.Clone(retainedV8ContractInputs), PendingSeconds: 20},
						{ID: retainedV9ProfileID, Inputs: maps.Clone(retainedV9ContractInputs), PendingSeconds: 20},
						{ID: retainedV10ProfileID, Inputs: maps.Clone(retainedV10ContractInputs), PendingSeconds: 20},
						{ID: retainedV11ProfileID, Inputs: maps.Clone(retainedV11ContractInputs), PendingSeconds: 20},
						{ID: retainedV12ProfileID, Inputs: maps.Clone(retainedV12ContractInputs), PendingSeconds: 20},
						{ID: retainedV13ProfileID, Inputs: maps.Clone(retainedV13ContractInputs), PendingSeconds: 20},
						{ID: retainedV14ProfileID, Inputs: maps.Clone(retainedV14ContractInputs), PendingSeconds: 20},
						{ID: retainedV15ProfileID, Inputs: maps.Clone(retainedV15ContractInputs), PendingSeconds: 20},
						{ID: retainedV16ProfileID, Inputs: maps.Clone(retainedV16ContractInputs), PendingSeconds: 20},
						{ID: retainedV17ProfileID, Inputs: maps.Clone(retainedV17ContractInputs), PendingSeconds: 20},
						{ID: retainedV18ProfileID, Inputs: maps.Clone(retainedV18ContractInputs), PendingSeconds: 20},
						{ID: retainedV19ProfileID, Inputs: maps.Clone(retainedV19ContractInputs), PendingSeconds: 20},
						{ID: retainedV20ProfileID, Inputs: maps.Clone(retainedV20ContractInputs), PendingSeconds: 20},
						{ID: retainedV21ProfileID, Inputs: maps.Clone(retainedV21ContractInputs), PendingSeconds: 20},
						{ID: retainedV22ProfileID, Inputs: maps.Clone(retainedV22ContractInputs), PendingSeconds: 20},
						{ID: retainedV23ProfileID, Inputs: maps.Clone(retainedV23ContractInputs), PendingSeconds: 20},
						{ID: retainedV24ProfileID, Inputs: maps.Clone(retainedV24ContractInputs), PendingSeconds: 20},
						{ID: retainedV25ProfileID, Inputs: maps.Clone(retainedV25ContractInputs), PendingSeconds: 20},
						{ID: retainedV26ProfileID, Inputs: maps.Clone(retainedV26ContractInputs), PendingSeconds: 20},
						{ID: retainedV27ProfileID, Inputs: maps.Clone(retainedV27ContractInputs), PendingSeconds: 20},
						{ID: retainedV28ProfileID, Inputs: maps.Clone(retainedV28ContractInputs), PendingSeconds: 20},
						{ID: retainedV29ProfileID, Inputs: maps.Clone(retainedV29ContractInputs), PendingSeconds: 20},
						{ID: retainedV30ProfileID, Inputs: maps.Clone(retainedV30ContractInputs), PendingSeconds: 20},
						{ID: retainedV31ProfileID, Inputs: maps.Clone(retainedV31ContractInputs), PendingSeconds: 20},
						{ID: retainedV32ProfileID, Inputs: maps.Clone(retainedV32ContractInputs), PendingSeconds: 20},
						{ID: retainedV33ProfileID, Inputs: maps.Clone(retainedV33ContractInputs), PendingSeconds: 20},
						{ID: retainedV34ProfileID, Inputs: maps.Clone(retainedV34ContractInputs), PendingSeconds: 20},
						{ID: retainedV35ProfileID, Inputs: maps.Clone(retainedV35ContractInputs), PendingSeconds: 20},
						{ID: retainedV36ProfileID, Inputs: maps.Clone(retainedV36ContractInputs), PendingSeconds: 20},
						retainedV37TestProfile(t),
						retainedV38TestProfile(t),
						retainedV40TestProfile(t), retainedV39TestProfile(t),
						retainedV41TestProfile(t),
						retainedV42TestProfile(t),
					} {
						t.Run(profile.ID, func(t *testing.T) {
							if err := profile.Validate(); err != nil {
								t.Fatal(err)
							}
							c.Contract = profile
							if profile.ID == retainedV41ProfileID || profile.ID == retainedV42ProfileID {
								c.CodexVersion = "codex-cli 0.179.0"
								raw, err := json.Marshal(c)
								if err != nil {
									t.Fatal(err)
								}
								putTestFile(t, filepath.Join(o.Root, "campaign.json"), raw)
								loaded, err := loadCampaignAt(o.testRoot, o.Root)
								if err != nil || loaded.CodexVersion != c.CodexVersion || !reflect.DeepEqual(loaded.Contract, profile) {
									t.Fatalf("retained campaign %s metadata did not load: %v", profile.ID, err)
								}
							}
							err := verifyCampaign(context.Background(), r, c, o)
							if err == nil || err.Error() != "retained contract profile is for evidence only; start a new campaign" || f.caseCommands != 0 || f.keeperCalls != 0 {
								t.Fatalf("retained profile reached live execution: %v cases=%d keeper=%d", err, f.caseCommands, f.keeperCalls)
							}
						})
					}
					return
				case "phase-candidate":
					putTestFile(t, filepath.Join(o.expectedHome(), ".config/agent-director/bin/agent-director"), []byte("changed candidate"))
				case "phase-contract":
					// An unrelated edit permits a new campaign, not a changed
					// kit inside an existing campaign. Refuse before dispatch.
					path := filepath.Join(kit, "readiness", callerContractPath)
					original := c.Contract.CallerContract
					manifest, err := os.ReadFile(filepath.Join(kit, "kit.json"))
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() {
						putTestFile(t, path, original)
						putTestFile(t, filepath.Join(kit, "kit.json"), manifest)
					})
					changed := bytes.Replace(original, []byte("## Notes\n"), []byte("## Notes\n\nChanged campaign document.\n"), 1)
					if bytes.Count(original, []byte("## Notes\n")) != 1 {
						t.Fatal("Notes heading changed; re-read its contract")
					}
					putTestFile(t, path, changed)
					var index runner.Kit
					if err := json.Unmarshal(manifest, &index); err != nil {
						t.Fatal(err)
					}
					index.Files["readiness/"+callerContractPath] = runner.Artifact{SHA256: runner.Digest(changed), Bytes: int64(len(changed))}
					putTestJSON(t, filepath.Join(kit, "kit.json"), index)
					profile, err := LoadProfile(kit)
					if err != nil || profile.ID != c.Contract.ID || profile.Inputs[callerContractPath] == c.Contract.Inputs[callerContractPath] {
						t.Fatalf("unrelated edit did not preserve the profile with new provenance: %v", err)
					}
				case "phase-executable":
					putTestFile(t, c.CodexPath, []byte("changed Codex payload"))
				case "phase-config":
					putTestFile(t, filepath.Join(o.expectedHome(), ".config/agent-director/config.toml"), []byte("# changed overlay\n"))
				case "phase-store":
					path := filepath.Join(o.expectedHome(), ".config/agent-director/state.db")
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
					if _, err := apitest.InitStore(path); err != nil {
						t.Fatal(err)
					}
				}
				f.phase = true
				o.Phase, o.Attempt = "fresh-ordinary", "phase"
				r = f.newRun(o.Phase)
				v, err = RunPhase(context.Background(), r, o)
				wantPhase := "not_completed"
				if mode == "phase-contract" {
					// VerifyCandidate records the changed kit before the gate
					// refuses it. Its contradiction with the campaign must fail
					// analysis, even though the live phase is not_completed.
					wantPhase = "fail"
					var proof runner.CandidateEvidence
					if err := readJSON(r.Evidence.Root, "raw/candidate-installed.json", &proof); err != nil {
						t.Fatal(err)
					}
					if reflect.DeepEqual(proof.Kit, c.Kit) || proof.Kit.Files["readiness/"+callerContractPath].SHA256 == c.Contract.Inputs[callerContractPath] {
						t.Fatal("changed kit was not retained in the candidate receipt")
					}
					contradiction := false
					for _, result := range v.Results {
						if result.SignalID == "load/"+r.Evidence.Root && result.Status == "fail" && strings.Contains(result.Reason, "installed runtime/admin receipt differs from candidate") {
							contradiction = true
						}
					}
					if !contradiction {
						t.Fatalf("changed kit lost its candidate contradiction: %+v", v.Results)
					}
				}
				if err != nil || v.Status != wantPhase || f.caseCommands != 0 {
					t.Fatalf("pre-dispatch gate: %v %+v want=%s cases=%d", err, v, wantPhase, f.caseCommands)
				}
				if (f.keeperCalls > 0) != (mode == "valid" || strings.HasPrefix(mode, "provider-")) {
					t.Fatalf("gate dispatched keeper on refused prerequisite: %d", f.keeperCalls)
				}
				n, err := LoadCounts(c)
				if err != nil || n.Codex != 0 || n.Claude != 0 || len(n.Charges) != 0 {
					t.Fatalf("gate consumed input: %+v %v", n, err)
				}
			}
			m, err := runner.ReadManifest(r.Evidence.Root)
			if err != nil || len(m.Artifacts) == 0 {
				t.Fatalf("refusal lost indexed evidence: %v", err)
			}
			reason := map[string]string{
				"valid":              "controlled stop after campaign gate",
				"setup-version":      "selected binary returned no provider version",
				"provider-current":   "controlled stop after campaign gate",
				"provider-future":    "controlled stop after campaign gate",
				"setup-subscription": "provider subscription status unavailable; stop for intelligence",
				"setup-profile":      "unsupported send contract: docs/caller-contract.md changed",
				"setup-native":       "Codex payload is not a native ELF executable",
				"setup-hash":         "Codex native payload checksum mismatch",
				"phase-version":      "Codex version gate failed",
				"phase-subscription": "provider subscription status unavailable; stop for intelligence",
				"phase-candidate":    "installed candidate hash differs from kit",
				"phase-contract":     "profile does not match candidate kit assets",
				"phase-executable":   "selected Codex executable hash changed",
				"phase-config":       "run configuration changed",
				"phase-store":        "run store changed",
			}[mode]
			found := false
			for _, problem := range m.Problems {
				if problem.SignalID == "phase" && problem.Status == "not_completed" && strings.Contains(problem.Reason, reason) {
					found = true
				}
			}
			if !found {
				t.Fatalf("gate failed for another reason: want %q, got %+v", reason, m.Problems)
			}
			var b Bundle
			if err := readJSON(r.Evidence.Root, "raw/readiness.json", &b); err != nil || len(b.Cases) != 0 || b.Counts.Codex != 0 || b.Counts.Claude != 0 {
				t.Fatalf("gate retained cases/charges: %+v %v", b, err)
			}
			for name := range m.Artifacts {
				data, err := runner.Read(r.Evidence.Root, name)
				if err != nil || bytes.Contains(data, []byte("setup-secret-canary")) {
					t.Fatalf("lost artifact or unredacted status in %s: %v", name, err)
				}
			}
		})
	}
}
