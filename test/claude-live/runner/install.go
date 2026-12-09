package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/gabemahoney/agent-director/internal/installversion"
	"github.com/gabemahoney/agent-director/internal/layout"
)

func (r *Run) Preflight(ctx context.Context) error {
	if err := validateHome(r.Home, filepath.Join(r.scopeRoot(), "home")); err != nil {
		return err
	}
	for _, name := range []string{"claude", "tmux", "sqlite3", "bash", "cp", "jq"} {
		if _, err := exec.LookPath(name); err != nil {
			return fmt.Errorf("missing prerequisite %s", name)
		}
	}
	// Auth status may contain account details. Retain only login/subscription
	// booleans, never stdout, credential files, environment or account identity.
	var out, errout limitedBuffer
	ctx, c := context.WithTimeout(ctx, 15*time.Second)
	defer c()
	started := r.Now().UTC()
	code, err := r.Commands.Execute(ctx, []string{"claude", "auth", "status", "--json"}, r.Commands.Environment, &out, &errout)
	var auth struct {
		LoggedIn         bool   `json:"loggedIn"`
		SubscriptionType string `json:"subscriptionType"`
	}
	valid := err == nil && code == 0 && json.Unmarshal(out.b, &auth) == nil
	r.Commands.mu.Lock()
	r.Commands.rows = append(r.Commands.rows, Command{Name: "claude-auth-status-redacted", Argv: []string{"claude", "auth", "status", "--json"}, Started: started, Ended: r.Now().UTC(), ExitCode: code, Timeout: ctx.Err() != nil, Stdout: "raw/auth-status.json"})
	r.Commands.mu.Unlock()
	if err = r.Evidence.JSON("raw/auth-status.json", map[string]bool{"logged_in": auth.LoggedIn, "subscription": auth.SubscriptionType != ""}); err != nil {
		return err
	}
	if !valid {
		return errors.New("Claude authentication status unavailable; intelligence required")
	}
	if !auth.LoggedIn || auth.SubscriptionType == "" {
		return errors.New("Claude subscription login unavailable; stop for intelligence")
	}
	cmd, v, err := r.Commands.Run(ctx, "claude-version", 10*time.Second, "claude", "--version")
	if err != nil {
		return err
	}
	r.Manifest.ProviderVersion = strings.TrimSpace(string(v))
	r.ProviderCommand = cmd.Stdout
	return nil
}

// Install requires an explicit maintenance assertion. It refuses live or
// uncheckable recorded agents, retains a consistent DB backup and the original
// DB files, and never repairs legacy links or automatically restores state.
func (r *Run) Install(ctx context.Context, backup string, recreateV21, maintenance bool) error {
	return r.InstallWithOptions(ctx, backup, InstallOptions{RecreateV21: recreateV21, Maintenance: maintenance})
}

// InstallOptions extends the shared installer for qualifications which need an
// empty store and use product hooks only. Existing signal phases keep defaults.
type InstallOptions struct {
	RecreateV21 bool
	Maintenance bool
	// FreshStore requires an anchor preflight before any old-store access,
	// including read-only SQLite opens which can change sidecar files.
	FreshStore bool
	NoRecorder bool

	// Same-package scheduler tests can inject failures for the NULL-pid path.
	// Production leaves this nil and uses ProcessGone.
	recordedExitProbe func(int, string) (bool, error)
}

type retainedExitProof struct {
	InstanceID string `json:"instance_id"`
	PID        int    `json:"pid"`
	Start      string `json:"start"`
	Gone       bool   `json:"gone"`
}

func confirmRetainedExit(instanceID string, raw []byte, probe func(int, string) (bool, error)) (retainedExitProof, error) {
	proof := retainedExitProof{InstanceID: instanceID}
	if strings.TrimSpace(string(raw)) == "" {
		return proof, fmt.Errorf("retained row %s has no process exit evidence", instanceID)
	}
	var recorded map[string]json.RawMessage
	if err := json.Unmarshal(raw, &recorded); err != nil {
		return proof, fmt.Errorf("retained row %s has invalid process exit evidence JSON object", instanceID)
	}
	if recorded == nil {
		return proof, fmt.Errorf("retained row %s has no process exit evidence", instanceID)
	}
	var verdict string
	if err := json.Unmarshal(recorded["v"], &verdict); err != nil || verdict != "exited" {
		return proof, fmt.Errorf("retained row %s does not record an exited process", instanceID)
	}
	if err := json.Unmarshal(recorded["pid"], &proof.PID); err != nil || proof.PID <= 0 {
		return proof, fmt.Errorf("retained row %s has no positive integer process exit pid", instanceID)
	}
	if err := json.Unmarshal(recorded["start"], &proof.Start); err != nil || proof.Start == "" {
		return proof, fmt.Errorf("retained row %s has no non-empty process exit start time", instanceID)
	}
	if probe == nil {
		probe = ProcessGone
	}
	gone, err := probe(proof.PID, proof.Start)
	if err != nil {
		return proof, fmt.Errorf("retained row %s recorded process exit check failed", instanceID)
	}
	if !gone {
		return proof, fmt.Errorf("retained row %s recorded process exit not confirmed", instanceID)
	}
	proof.Gone = gone
	return proof, nil
}

func (r *Run) InstallWithOptions(ctx context.Context, backup string, options InstallOptions) error {
	recreateV21, maintenance := options.RecreateV21, options.Maintenance
	if !maintenance {
		return errors.New("install requires --maintenance-window after excluding all old writers")
	}
	if r.Manifest.ProviderVersion == "" {
		if err := r.Preflight(ctx); err != nil {
			return err
		}
	}
	var k Kit
	var err error
	if r.Manifest.Candidate == "" {
		if k, err = r.VerifyCandidate(ctx, false); err != nil {
			return err
		}
	} else {
		k, err = VerifyKit(r.Kit)
		if err != nil {
			return err
		}
		if r.Manifest.Candidate != k.BaseCommit+"/"+k.SnapshotTree {
			return errors.New("candidate changed since preflight")
		}
	}
	if filepath.Clean(backup) != backup || filepath.Dir(backup) != r.scopeRoot() || backup == r.Evidence.Root {
		return errors.New("backup must be a new private test-root directory outside evidence")
	}
	if strings.ContainsAny(backup, "'\n\r\t") {
		return errors.New("unsafe backup path")
	}
	if _, err := Confined(r.scopeRoot(), filepath.Base(backup)); err != nil {
		return err
	}
	cfg, err := Confined(r.Home, ".config/agent-director")
	if err != nil {
		return err
	}
	if options.FreshStore {
		if err = r.preflightInstallAnchor(ctx, cfg, k); err != nil {
			return err
		}
	}
	// Reject relocated stores rather than guessing around their recovery set.
	config, err := os.ReadFile(filepath.Join(cfg, "config.toml"))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	dbPath := filepath.Join(cfg, "state.db")
	if _, err = Confined(cfg, "state.db"); err != nil {
		return err
	}
	var settings struct {
		Store struct {
			DBPath string `toml:"db_path"`
		} `toml:"store"`
	}
	if _, err = toml.Decode(string(config), &settings); err != nil {
		return errors.New("invalid install config")
	}
	if p := settings.Store.DBPath; p != "" && p != dbPath && p != "~/.config/agent-director/state.db" {
		return errors.New("custom db_path requires an operator install")
	}
	var version int
	if _, err = os.Stat(dbPath); err == nil {
		db, err := OpenReadOnly(dbPath)
		if err != nil {
			return err
		}
		defer db.Close()
		if err = db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
			return err
		}
		hasProcessEvidence := false
		query := "SELECT instance_id,state,pid,proc_starttime,NULL FROM spawns"
		if options.FreshStore {
			if err = db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM pragma_table_info('spawns') WHERE name='process_evidence')").Scan(&hasProcessEvidence); err != nil {
				return err
			}
			if hasProcessEvidence {
				query = "SELECT instance_id,state,pid,proc_starttime,process_evidence FROM spawns"
			}
		}
		rows, err := db.QueryContext(ctx, query)
		if err != nil {
			return err
		}
		acceptedExits := 0
		for rows.Next() {
			var instanceID, state string
			var pid any
			var start any
			var processEvidence []byte
			if err = rows.Scan(&instanceID, &state, &pid, &start, &processEvidence); err != nil {
				rows.Close()
				return err
			}
			ownedLive := false
			if r.AllowOwnedInstall && version >= 16 && version < 21 {
				for _, o := range r.Manifest.Owned {
					p, ok := pid.(int64)
					st, _ := start.(string)
					if o.InstanceID == instanceID && ok && o.PID == int(p) && o.ProcessStart == st && o.LaunchToken != "" {
						ownedLive = true
					}
				}
			}
			if !ownedLive && state != "ended" && state != "missing" {
				rows.Close()
				return errors.New("old agent still live; operator must stop it")
			}
			if options.FreshStore && pid == nil {
				if !hasProcessEvidence {
					rows.Close()
					return fmt.Errorf("retained row %s has no process exit evidence column", instanceID)
				}
				proof, err := confirmRetainedExit(instanceID, processEvidence, options.recordedExitProbe)
				if err != nil {
					rows.Close()
					return err
				}
				acceptedExits++
				if err = r.Evidence.JSON(fmt.Sprintf("raw/retained-exit-%03d.json", acceptedExits), proof); err != nil {
					rows.Close()
					return fmt.Errorf("retained row %s exit proof evidence could not be recorded: %w", instanceID, err)
				}
			}
			if pid != nil && !ownedLive {
				p, ok := pid.(int64)
				s, _ := start.(string)
				gone, e := ProcessGone(int(p), s)
				if !ok || e != nil || !gone {
					rows.Close()
					return errors.New("old process exit not proven")
				}
			}
		}
		err = errors.Join(rows.Err(), rows.Close())
		if err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if recreateV21 && version != 21 {
		return errors.New("--recreate-v21 requires an existing v21 store")
	}
	if err = os.Mkdir(backup, 0700); err != nil {
		return err
	}
	if _, err = os.Stat(cfg); err == nil {
		if _, _, err = r.Commands.Run(ctx, "backup-install", time.Minute, "cp", "-a", "--", cfg, filepath.Join(backup, "install")); err != nil {
			return err
		}
	}
	if version > 0 {
		backupDB := filepath.Join(backup, "state.db")
		// SQLite preserves an existing target's mode; create it privately before
		// any store contents are written, regardless of the caller's umask.
		file, err := os.OpenFile(backupDB, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		if err = file.Close(); err != nil {
			return err
		}
		_, _, err = r.Commands.Run(ctx, "backup-store", 30*time.Second, "sqlite3", "-readonly", "-batch", "-init", "/dev/null", dbPath, ".backup '"+backupDB+"'")
		if err != nil {
			return err
		}
	}
	if err = r.Evidence.JSON("raw/backup.json", map[string]any{"path": backup, "schema": version, "recreated": recreateV21 || options.FreshStore}); err != nil {
		return err
	}
	if recreateV21 || options.FreshStore {
		moved := filepath.Join(backup, "original-store")
		if err = os.Mkdir(moved, 0700); err != nil {
			return err
		}
		for _, name := range []string{"state.db", "state.db-wal", "state.db-shm", "state.db-journal", "state.db.initlock"} {
			p := filepath.Join(cfg, name)
			if _, err = os.Lstat(p); os.IsNotExist(err) {
				continue
			}
			if err != nil {
				return err
			}
			if err = os.Rename(p, filepath.Join(moved, name)); err != nil {
				return err
			}
		}
	}
	// Exercise the installer's --no-hooks preservation as well as the later
	// probe's spawn-time hook merge. Cleanup verifies that every exact entry
	// survives installation before removing this install phase's recorder.
	if r.Settings == nil && !options.NoRecorder {
		if err = r.StartRecorder([]string{"SessionStart", "FileChanged", "PostToolBatch", "UserPromptSubmit", "Stop"}); err != nil {
			return err
		}
	}
	_, _, err = r.Commands.Run(ctx, "install-candidate", 4*time.Minute, "bash", filepath.Join(r.Kit, "skills/install-agent-director/install.sh"), "--binary", filepath.Join(r.Kit, "payload/agent-director-linux-"+runtime.GOARCH), "--admin-binary", filepath.Join(r.Kit, "payload/agent-director-admin-linux-"+runtime.GOARCH), "--no-hooks", "--keep-prior", "--symlink-dir", filepath.Join(r.Home, ".local/bin"))
	if err != nil {
		r.Problem("candidate-install", "fail", err)
		return err
	}
	_, err = r.VerifyCandidate(ctx, true)
	if err != nil {
		r.Problem("installed-candidate", "fail", err)
	}
	return err
}

// This checks only core compatibility. The installer still owns coverage,
// staging, publication and its own anchor validation.
func (r *Run) preflightInstallAnchor(ctx context.Context, cfg string, k Kit) (err error) {
	proof := struct {
		Schema         int                          `json:"schema"`
		Outcome        string                       `json:"outcome"`
		Reason         string                       `json:"reason"`
		CandidateCore  *installversion.CoreIdentity `json:"candidate_core,omitempty"`
		AnchoredCore   *installversion.CoreIdentity `json:"anchored_core,omitempty"`
		RuntimeCommand *Command                     `json:"runtime_command,omitempty"`
		AdminCommand   *Command                     `json:"admin_command,omitempty"`
	}{Schema: Schema, Outcome: "refused"}
	defer func() {
		if evidenceErr := r.Evidence.JSON("raw/install-anchor-preflight.json", proof); evidenceErr != nil {
			err = errors.Join(err, fmt.Errorf("install anchor preflight evidence could not be recorded: %w", evidenceErr))
		}
	}()
	var runtimeFacts installversion.Facts
	for _, component := range []string{"agent-director", "agent-director-admin"} {
		argument, label := installversion.RuntimeFactsArgument, "runtime"
		if component == "agent-director-admin" {
			argument, label = "version-facts", "admin"
		}
		command, raw, queryErr := r.Commands.Run(ctx, "install-anchor-"+label+"-facts", 10*time.Second,
			filepath.Join(r.Kit, "payload", component+"-linux-"+runtime.GOARCH), argument)
		if label == "runtime" {
			proof.RuntimeCommand = &command
		} else {
			proof.AdminCommand = &command
		}
		if queryErr != nil {
			proof.Reason = label + "_facts_command_failed"
			return fmt.Errorf("install anchor preflight %s facts could not be recorded: %w", label, queryErr)
		}
		var facts installversion.Facts
		if json.Unmarshal(raw, &facts) != nil || facts.Validate() != nil {
			proof.Reason = label + "_facts_invalid"
			return fmt.Errorf("install anchor preflight %s facts invalid", label)
		}
		if label == "runtime" {
			proof.CandidateCore = &installversion.CoreIdentity{CoreVersion: facts.CoreVersion, CoreDeclarationsSHA256: facts.CoreDeclarationsSHA256}
		}
		if facts.Version != k.Version || facts.Commit != k.CommitStamp {
			proof.Reason = label + "_facts_stamp_mismatch"
			return fmt.Errorf("install anchor preflight %s facts differ from kit stamp", label)
		}
		if label == "runtime" {
			runtimeFacts = facts
		} else if !runtimeFacts.Equal(facts) {
			proof.Reason = "facts_pair_mismatch"
			return errors.New("install anchor preflight runtime/admin facts differ")
		}
	}
	info, statErr := os.Lstat(filepath.Join(cfg, layout.InstallContract))
	if os.IsNotExist(statErr) {
		proof.Outcome, proof.Reason = "pass", "anchor_absent"
		return nil
	}
	if statErr != nil {
		proof.Reason = "anchor_unreadable"
		return fmt.Errorf("install anchor preflight cannot inspect anchor: %w", statErr)
	}
	proof.Reason = "anchor_invalid"
	if !info.Mode().IsRegular() {
		return errors.New("install anchor preflight anchor is not a regular file")
	}
	if _, err = Confined(cfg, layout.InstallContract); err != nil {
		return fmt.Errorf("install anchor preflight unsafe anchor: %w", err)
	}
	anchor, err := installversion.ReadContract(cfg)
	if err != nil {
		return fmt.Errorf("install anchor preflight cannot read valid anchor: %w", err)
	}
	proof.AnchoredCore = &installversion.CoreIdentity{CoreVersion: anchor.CoreVersion, CoreDeclarationsSHA256: anchor.CoreDeclarationsSHA256}
	if *proof.CandidateCore != *proof.AnchoredCore {
		proof.Reason = "core_mismatch"
		return errors.New("install anchor preflight candidate does not match permanent core contract; stop for intelligence")
	}
	proof.Outcome, proof.Reason = "pass", "anchor_match"
	return nil
}

func (r *Run) StartRecorder(events []string) error {
	exe := filepath.Join(r.Kit, "bin/claude-live")
	b, err := os.ReadFile(exe)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Join(r.Evidence.Root, "raw/hooks"), 0700); err != nil {
		return err
	}
	r.Manifest.RecordingHook = RecordingHook{Command: exe, SHA256: Digest(b), Events: events, Directory: "raw/hooks"}
	r.Settings, err = installRecorderAt(r.scopeRoot(), r.Home, exe, r.Evidence.Root, r.Manifest.RunID, events)
	if err == nil {
		r.Manifest.RecordingHook.Installed = true
	}
	return err
}
