package codexreadiness

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/test/claude-live/runner"
	"github.com/google/uuid"
)

const startupOracleHash = "99a25980d1c68a997a1ecbbb4ff89a35319d9760417f9eaadbe05d3e609e2500"

// StartupEvidence extends the existing Case; consumers must retain the raw
// settings, commands and person boundaries, not just their projected verdict.
type StartupEvidence struct {
	Template           string            `json:"template"`
	TemplateRef        string            `json:"template_ref"`
	CWD                string            `json:"cwd"`
	CodexHome          string            `json:"codex_home"`
	ExtraEnv           map[string]string `json:"extra_env,omitempty"`
	ConfigClear        bool              `json:"config_clear,omitempty"`
	EnvironmentChecked bool              `json:"environment_checked,omitempty"`
	EmptyHome          bool              `json:"empty_home,omitempty"`
	Untrusted          bool              `json:"untrusted,omitempty"`
	Auth               *runner.Command   `json:"auth,omitempty"`
	GraceNS            int64             `json:"grace_ns,omitempty"`
	Tmux               config.Tmux       `json:"tmux"`
	Until              time.Time         `json:"until,omitempty"`
	OracleRef          string            `json:"oracle_ref,omitempty"`
	WrapperRef         string            `json:"wrapper_ref,omitempty"`
	WrapperPath        string            `json:"wrapper_path,omitempty"`
	RealSHA256         string            `json:"real_sha256,omitempty"`
	ConfigDeltaRef     string            `json:"config_delta_ref,omitempty"`
	Restored           bool              `json:"restored,omitempty"`
	Reads              []runner.Command  `json:"reads,omitempty"`
	People             []PersonStep      `json:"person_steps,omitempty"`
	Reobserves         []PersonStep      `json:"person_reobserves,omitempty"`
	Cleanup            string            `json:"cleanup"`
	TrustMarkerRef     string            `json:"trust_marker_ref,omitempty"`
	TrustRestored      bool              `json:"trust_restored,omitempty"`
	PersonOutcome      string            `json:"person_outcome,omitempty"`
	PersonOutcomeRef   string            `json:"person_outcome_ref,omitempty"`
}

// PersonStep is an intelligence's explicit selection from its actual pane.
// The harness never interprets screen text. Each answer is exclusive, short
// lived, launch-bound and checked against the original pane digest.
// Future person startup cases/tests must reuse this bounded selection record.
type PersonStep struct {
	Schema    int            `json:"schema"`
	Campaign  string         `json:"campaign"`
	Attempt   string         `json:"attempt"`
	Identity  Identity       `json:"identity"`
	Step      int            `json:"step"`
	Republish int            `json:"republish,omitempty"`
	DrawRef   string         `json:"draw_ref,omitempty"`
	Action    string         `json:"action"`
	ActionAt  time.Time      `json:"action_at,omitempty"`
	Text      string         `json:"text"`
	Digest    string         `json:"pane_sha256"`
	Deadline  time.Time      `json:"deadline"`
	Pane      runner.Command `json:"pane"`
	Send      runner.Command `json:"send"`
	Before    Capture        `json:"before"`
}

func startupCase(id string) bool {
	switch id {
	case "pre-trust-off", "not-signed-in", "startup-prompt", "version-unqualified":
		return true
	}
	return false
}

func codexFixtureArgs() []string {
	return []string{"--model", "gpt-6.1-sol", "-c", "model_reasoning_effort=\"low\"", "--sandbox", "read-only", "--ask-for-approval", "never"}
}

// fixtureEnvironment keeps the exact inherited context, replacing only the
// named home/location settings. Negative fixtures explicitly clear auth keys
// and refuse unsupported selectors/configuration before their status check.
func fixtureEnvironment(environment []string, home, cwd string) []string {
	var out []string
	for _, value := range environment {
		key := strings.SplitN(value, "=", 2)[0]
		if key == "CODEX_HOME" || key == "CODEX_SQLITE_HOME" || key == "PWD" {
			continue
		}
		out = append(out, value)
	}
	return append(out, "CODEX_HOME="+home, "CODEX_SQLITE_HOME=", "PWD="+cwd)
}

func (e *exercise) startup(ctx context.Context) error {
	return e.startupWithConfigProbe(ctx, os.Lstat)
}

// startupWithConfigProbe keeps configuration-presence tests on the real
// before-login/Start refusal path without changing any host configuration.
func (e *exercise) startupWithConfigProbe(ctx context.Context, lstat func(string) (os.FileInfo, error)) (err error) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Minute)
	defer cancel()
	r := e.r
	r.NoPaneStops = true
	if e.o.Phase == "startup-prompt" {
		if err = checkTaskTwoAllowance(e.c, e.taskTwoShare("startup")); err != nil {
			return err
		}
	}
	id := "live-" + r.Manifest.RunID + "-startup"
	label := e.o.Phase
	s := &StartupEvidence{CWD: e.c.CWD, CodexHome: e.c.CodexHome, ExtraEnv: map[string]string{"CODEX_HOME": e.c.CodexHome, "CODEX_SQLITE_HOME": ""}}
	c := Case{ID: label, Kind: "fresh", Form: "none", Role: "startup", Startup: s}
	var templatePath string
	var templateBytes []byte
	homeCreated, folderCreated, trustOwned := false, false, false
	priorFinalize := r.Finalize
	r.Finalize = func(cleanup context.Context) error {
		var resourceErr error
		if allOwnedExited(r) {
			if templateBytes != nil {
				now, readErr := runner.Read(filepath.Dir(templatePath), filepath.Base(templatePath))
				if readErr == nil && bytes.Equal(now, templateBytes) {
					resourceErr = os.Remove(templatePath)
				} else {
					resourceErr = errors.Join(readErr, errors.New("owned startup template changed; retained"))
				}
			}
			if homeCreated {
				resourceErr = errors.Join(resourceErr, os.RemoveAll(s.CodexHome))
			}
			if folderCreated {
				var trustErr error
				if trustOwned {
					trustErr = removeOwnedTrust(e.c, s.CWD)
					s.TrustRestored = trustErr == nil
				}
				resourceErr = errors.Join(resourceErr, trustErr)
				if trustErr == nil {
					resourceErr = errors.Join(resourceErr, os.RemoveAll(s.CWD))
				}
			}
		}
		return errors.Join(resourceErr, priorFinalize(cleanup))
	}
	defer func() {
		if err != nil {
			if c.After.Identity.Launch == "" && c.Start.Stdout != "" {
				inspection, done := r.InspectionContext(ctx)
				if identity, snapshot, readErr := ReadIdentity(inspection, e.c, id); readErr == nil {
					err = errors.Join(err, r.BindOwned(snapshot))
					campaign := e.c
					campaign.CWD, campaign.CodexHome = s.CWD, s.CodexHome
					c.After = e.collect(inspection, campaign, identity, label+"-partial", c.Start.Started)
				}
				done()
			}
			c.Problem = err.Error()
		}
		e.b.Cases = append(e.b.Cases, c)
	}()
	cfg, err := config.Load(filepath.Join(e.c.Home, ".config/agent-director/config.toml"))
	if err != nil {
		return err
	}
	s.Tmux = cfg.Tmux
	s.GraceNS = int64(cfg.Tmux.EffectivePendingGrace())
	if time.Duration(s.GraceNS) > 2*time.Minute {
		return errors.New("pending grace exceeds this bounded phase; stop for intelligence")
	}
	if label == "pre-trust-off" {
		s.CWD = filepath.Join(e.c.Root, "untrusted-"+e.o.Attempt)
		if err = os.Mkdir(s.CWD, 0700); err != nil {
			return err
		}
		folderCreated = true
		if err = writeExclusive(filepath.Join(s.CWD, startupTrustMarker), []byte(startupTrustMarkerBytes), 0600); err != nil {
			return err
		}
		s.TrustMarkerRef = "raw/pre-trust-root-marker"
		if err = r.Evidence.Put(s.TrustMarkerRef, []byte(startupTrustMarkerBytes)); err != nil {
			return err
		}
		s.Untrusted, err = untrustedFixture(e.c, s.CWD)
		if err != nil || !s.Untrusted {
			return errors.Join(err, errors.New("fresh folder has a saved trust decision or unsupported configuration; no launch"))
		}
		trustOwned = true
	}
	if label == "not-signed-in" {
		s.CodexHome = filepath.Join(e.c.Root, "unsigned-"+e.o.Attempt)
		if err = os.Mkdir(s.CodexHome, 0700); err != nil {
			return err
		}
		homeCreated = true
		entries, readErr := os.ReadDir(s.CodexHome)
		if readErr != nil || len(entries) != 0 {
			return errors.Join(readErr, errors.New("negative fixture is not empty"))
		}
		s.EmptyHome = true
		for _, entry := range r.Commands.Environment {
			parts := strings.SplitN(entry, "=", 2)
			key := parts[0]
			if !strings.HasPrefix(key, "CODEX_") && !strings.HasPrefix(key, "OPENAI_") {
				continue
			}
			switch key {
			case "CODEX_HOME", "CODEX_SQLITE_HOME", "OPENAI_API_KEY", "CODEX_API_KEY", "OPENAI_BASE_URL", "CODEX_AUTH_TOKEN":
			default:
				if len(parts) != 2 || parts[1] != "" {
					return errors.New("unsupported inherited provider setting; unsigned fixture incomplete")
				}
			}
		}
		s.EnvironmentChecked = true
		s.ExtraEnv = map[string]string{"CODEX_HOME": s.CodexHome, "CODEX_SQLITE_HOME": "", "OPENAI_API_KEY": "", "CODEX_API_KEY": "", "OPENAI_BASE_URL": "", "CODEX_AUTH_TOKEN": ""}
		s.ConfigClear, err = emptyHomeConfigClear(s.CWD, lstat)
		if err != nil || !s.ConfigClear {
			return errors.Join(err, errors.New("unsigned fixture has inherited system/project configuration; no launch"))
		}
		environment := fixtureEnvironment(r.Commands.Environment, s.CodexHome, s.CWD)
		for _, key := range []string{"OPENAI_API_KEY", "CODEX_API_KEY", "OPENAI_BASE_URL", "CODEX_AUTH_TOKEN"} {
			environment = append(environment, key+"=")
		}
		auth, authErr := r.Commands.CheckStatusIn(ctx, "unsigned-login-status-redacted", 15*time.Second, environment, s.CWD, 1, func(out, errout []byte) bool {
			return strings.TrimSpace(string(out)+string(errout)) == "Not logged in"
		}, e.c.CodexPath, "-c", startupUnsignedBoundary, "login", "status")
		s.Auth = &auth
		if authErr != nil {
			return errors.Join(authErr, errors.New("unsigned-in fixture unavailable; no onboarding input authorized"))
		}
	}
	args := startupFixtureArgs(label)
	if label == "startup-prompt" {
		c.Form = "startup"
		c.Nonce = "word" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
		c.Prompt = "Reply with only " + c.Nonce + ". Do not use tools."
		args = append(args, c.Prompt)
		raw, readErr := runner.Read(r.Kit, "readiness/base-050aee2d/usage.md")
		if readErr != nil || runner.Digest(raw) != startupOracleHash {
			return errors.Join(readErr, errors.New("reviewed base Spawn states oracle unavailable"))
		}
		s.OracleRef = "raw/startup-base-usage.md"
		if err = r.Evidence.Put(s.OracleRef, raw); err != nil {
			return err
		}
	}
	s.Template = "live-" + r.Manifest.RunID + "-" + label
	if err = r.MakeAgentTemplate(ctx, s.Template, "codex", s.CWD, args, s.ExtraEnv); err != nil {
		return err
	}
	templatePath = filepath.Join(e.c.Home, ".config/agent-director/templates", s.Template+".toml")
	raw, err := runner.Read(filepath.Dir(templatePath), filepath.Base(templatePath))
	if err != nil {
		return err
	}
	templateBytes = raw
	s.TemplateRef = "raw/" + label + "-template.toml"
	if err = r.Evidence.Put(s.TemplateRef, raw); err != nil {
		return err
	}
	if label == "version-unqualified" {
		restore, setupErr := e.versionWrapper(s)
		if setupErr != nil {
			return setupErr
		}
		defer func() {
			restoreErr := restore()
			s.Restored = restoreErr == nil
			err = errors.Join(err, restoreErr)
		}()
	}
	r.Manifest.Owned = append(r.Manifest.Owned, runner.Owned{Agent: "codex", InstanceID: id, Socket: r.Socket, CWD: s.CWD, Started: r.Now().UTC(), AllowPaneExit: label != "startup-prompt"})
	index := len(r.Manifest.Owned) - 1
	p := startPoller(ctx, r, e.c, id, label)
	defer func() { c.Samples = p.stop() }()
	argv := []string{"spawn", "--instance-id", id, "--agent", "codex", "--template", s.Template}
	if label == "pre-trust-off" {
		argv = append(argv, "--no-pre-trust")
	}
	if label == "startup-prompt" {
		n, charge, chargeErr := ChargeSend(e.c, c.ID, e.o.Attempt, e.taskTwoShare("startup"), "codex", r.Now())
		if chargeErr != nil {
			r.Manifest.Owned = r.Manifest.Owned[:index]
			return chargeErr
		}
		e.b.Counts, c.Count = n, &charge
	}
	campaign := e.c
	campaign.CWD, campaign.CodexHome = s.CWD, s.CodexHome
	observer, err := e.observeStart(ctx, campaign, id, label, s.ExtraEnv, nil)
	if err != nil {
		return err
	}
	c.Start, _, err = r.AD(ctx, label+"-start", argv...)
	observer.start = c.Start
	c.Operations = append(c.Operations, Operation{Kind: "start", Command: c.Start.Stdout})
	if err != nil {
		return err
	}
	i, snapshot, err := ReadIdentity(ctx, e.c, id)
	if err != nil {
		return err
	}
	if err = r.BindOwned(snapshot); err != nil {
		return err
	}
	s.Until = c.Start.Ended.Add(time.Duration(s.GraceNS) + 2*PollInterval)
	switch label {
	case "pre-trust-off":
		if err = e.personStartup(ctx, &c, p, i, campaign); err != nil {
			return err
		}
		err = awaitSamples(ctx, r, p, i, c.Start.Started, false)
	case "startup-prompt":
		err = awaitSamples(ctx, r, p, i, c.Start.Started, true)
	default:
		err = r.AwaitEvidence(ctx, time.Duration(s.GraceNS)+10*time.Second, func(context.Context) (bool, error) {
			for _, sample := range p.snapshot() {
				if sample.Error != "" || !sample.Identity.SameStart(i) {
					continue
				}
				if sample.State == "waiting" {
					return false, errors.New("excluded startup unexpectedly read waiting; stop for intelligence")
				}
				if sample.State == "ended" || sample.State == "missing" {
					gone, exitErr := r.CheckOwnedExit(ctx, index)
					return gone, exitErr
				}
				if !sample.Command.Started.Before(s.Until) {
					return true, nil
				}
			}
			return false, nil
		})
	}
	c.Samples = p.stop()
	c.After = e.collect(ctx, campaign, i, label+"-after", c.Start.Started)
	if err != nil {
		return err
	}
	if label == "version-unqualified" || label == "not-signed-in" {
		for _, read := range [][]string{{"get", "--instance-id", id}, {"list", "--limit", "1000"}, {"get-many", id}} {
			command, _, callErr := r.AD(ctx, label+"-surface", read...)
			s.Reads = append(s.Reads, command)
			if callErr != nil {
				return callErr
			}
		}
	}
	if label == "startup-prompt" {
		if err = VerifyWholeInput(r.Evidence.Root, campaign, c); err != nil {
			return err
		}
	} else if err = noSubmittedInput(Loaded{Root: r.Evidence.Root, Bundle: *e.b, Manifest: r.Manifest}, c, c.After); err != nil {
		return err
	}
	if label == "not-signed-in" || label == "version-unqualified" {
		s.Cleanup = "kill"
		return e.killCase(ctx, &c, campaign, index, label)
	}
	s.Cleanup = "pause"
	if err = e.pauseCase(ctx, &c, campaign, index, label); err != nil {
		return err
	}
	if label == "startup-prompt" {
		return checkWholeInputThroughExit(Loaded{Root: r.Evidence.Root, Bundle: *e.b, Manifest: r.Manifest}, c)
	}
	return nil
}

func allOwnedExited(r *runner.Run) bool {
	for _, o := range r.Manifest.Owned {
		if !o.Exited {
			return false
		}
	}
	return true
}

func untrustedFixture(c Campaign, cwd string) (bool, error) {
	for _, path := range []string{filepath.Join(c.CodexHome, "config.toml"), "/etc/codex/config.toml", "/etc/codex/managed_config.toml", "/etc/codex/requirements.toml"} {
		raw, err := readNoFollow(path, 1<<20)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return false, err
		}
		var cfg struct {
			Projects map[string]struct {
				Trust string `toml:"trust_level"`
			} `toml:"projects"`
		}
		if _, err = toml.Decode(string(raw), &cfg); err != nil {
			return false, errors.New("untrusted-fixture configuration cannot be decoded")
		}
		for path, project := range cfg.Projects {
			rel, relErr := filepath.Rel(path, cwd)
			if filepath.Clean(path) == cwd || project.Trust != "" && relErr == nil && rel != ".." && !strings.HasPrefix(rel, "../") {
				return false, nil
			}
		}
	}
	return true, nil
}

func (e *exercise) personStartup(ctx context.Context, c *Case, p *poller, i Identity, campaign Campaign) error {
	for step := 0; step < 2; step++ {
		stepCtx, cancel := context.WithTimeout(ctx, personLimit)
		defer cancel()
		deadline := e.r.Now().Add(personLimit).UTC()
		boundary, pane, digest, err := e.awaitPersonPane(stepCtx, c, campaign, i, step, deadline)
		if errors.Is(err, errPersonReady) && step > 0 {
			return nil
		}
		if err != nil {
			return err
		}
		request := PersonStep{Schema: Schema, Campaign: e.c.ID, Attempt: e.o.Attempt, Identity: i, Step: step, Digest: digest, Deadline: deadline, Pane: pane, Before: boundary, DrawRef: boundary.IdentityRef}
		for {
			if err = e.publishPerson(request); err != nil {
				return err
			}
			var answer PersonStep
			base := personVersionBase(e.o.Attempt, step, request.Republish)
			err = e.r.AwaitEvidence(stepCtx, deadline.Sub(e.r.Now()), func(ctx context.Context) (bool, error) {
				if !e.r.Now().Before(deadline) {
					return false, fmt.Errorf("%w: person deadline exhausted", ErrMissing)
				}
				if _, stateErr := e.personCurrent(ctx, c, campaign, i, step); stateErr != nil {
					return false, stateErr
				}
				raw, readErr := readNoFollow(filepath.Join(e.c.Root, base+"-answer.json"), 16384)
				if os.IsNotExist(readErr) {
					return false, nil
				}
				if readErr != nil {
					return false, readErr
				}
				return true, json.Unmarshal(raw, &answer)
			})
			if errors.Is(err, errPersonReady) && step > 0 {
				return nil
			}
			if err != nil {
				if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || isMissing(err) {
					return fmt.Errorf("%w: person continuation unavailable: %v", ErrMissing, err)
				}
				return err
			}
			if err = validatePerson(request, answer, e.r.Now()); err != nil {
				return err
			}
			answer.ActionAt = e.r.Now().UTC()
			if err = e.r.Evidence.JSON("raw/"+base+"-answer.json", answer); err != nil {
				return err
			}
			if answer.Action == "observe-again" {
				if request.Republish >= personReobserveLimit {
					return fmt.Errorf("%w: person re-observation cap exhausted", ErrMissing)
				}
				c.Startup.Reobserves = append(c.Startup.Reobserves, answer)
				request.Republish++
				if !e.r.Now().Before(deadline) {
					return fmt.Errorf("%w: person deadline exhausted", ErrMissing)
				}
				draw := fmt.Sprintf("person-%d-republish-%d", step, request.Republish)
				boundary, pane, digest, err = e.readPersonPane(stepCtx, c, campaign, i, step, draw)
				if errors.Is(err, errPersonReady) && step > 0 {
					return nil
				}
				if err != nil {
					return err
				}
				if digest == "" {
					return fmt.Errorf("%w: person re-observation lacks a drawn pending pane", ErrMissing)
				}
				request.Before, request.Pane, request.Digest = boundary, pane, digest
				request.DrawRef = boundary.IdentityRef
				continue
			}
			if step == 0 && answer.Action != "trust-folder" || step == 1 && answer.Action != "skip-hooks" {
				return errors.New("person must identify folder trust, then decline hook review")
			}
			if _, currentErr := e.personCurrent(stepCtx, c, campaign, i, step); currentErr != nil {
				return currentErr
			}
			if !e.r.Now().Before(deadline) {
				return fmt.Errorf("%w: person deadline exhausted", ErrMissing)
			}
			command, _, sendErr := e.r.AD(stepCtx, "person-answer", "send-keys", "--instance-id", i.Instance, "--allow-pending", "--expect-pane-sha256", answer.Digest, "--n-lines", "80", "--text", answer.Text)
			answer.Send = command
			c.Startup.People = append(c.Startup.People, answer)
			c.Operations = append(c.Operations, Operation{Kind: "person", Command: command.Stdout})
			outcomeErr := checkPersonSend(Loaded{Root: e.r.Evidence.Root, Bundle: *e.b, Manifest: e.r.Manifest}, command)
			if outcomeErr != nil {
				return errors.Join(sendErr, outcomeErr)
			}
			if sendErr != nil && command.ExitCode != 1 {
				return sendErr
			}
			// Only an intelligence may identify a later hook question. Re-reads
			// never consume that answer step or submit an input themselves.
			wait, done := context.WithTimeout(ctx, 5*time.Second)
			err = awaitSamples(wait, e.r, p, i, command.Ended, false)
			done()
			cancel()
			if err == nil {
				return nil
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			break
		}
	}
	return fmt.Errorf("%w: startup still needs intelligence after bounded person steps", ErrMissing)
}

func validatePerson(request, answer PersonStep, now time.Time) error {
	if answer.Schema != Schema || answer.Campaign != request.Campaign || answer.Attempt != request.Attempt || answer.Step != request.Step || answer.Republish != request.Republish || answer.DrawRef != request.DrawRef || !reflect.DeepEqual(answer.Identity, request.Identity) || answer.Digest != request.Digest || !answer.Deadline.Equal(request.Deadline) || now.After(request.Deadline) || !reflect.DeepEqual(answer.Before, request.Before) || !reflect.DeepEqual(answer.Pane, request.Pane) {
		return errors.New("person answer is stale or belongs to another handoff")
	}
	if answer.Republish < 0 || answer.Republish > personReobserveLimit {
		return errors.New("invalid person republish counter")
	}
	if answer.Action == "observe-again" {
		if answer.Text != "" || !reflect.DeepEqual(answer.Send, runner.Command{}) {
			return errors.New("observe-again authorizes no input")
		}
		return nil
	}
	if answer.Action != "trust-folder" && answer.Action != "skip-hooks" || len(answer.Text) > 8 || strings.ContainsAny(answer.Text, "\r\n\x00") {
		return errors.New("only an explicit startup selection, never review or always-allow, is authorized")
	}
	if request.Step == 0 && answer.Action != "trust-folder" || request.Step == 1 && answer.Action != "skip-hooks" {
		return errors.New("person must identify folder trust, then decline hook review")
	}
	return nil
}

// AnswerPerson publishes a human/agent reader's answer; it sends nothing.
// The running phase alone owns commands and its deadline/cleanup obligation.
func AnswerPerson(root, attempt string, step int, action, text, digest string) error {
	return AnswerPersonRevision(root, attempt, step, 0, action, text, digest)
}

// AnswerPersonRevision binds even an unchanged pane to its current publication.
// Re-observation keeps the logical answer step and advances only this revision.
// Future person cases/tests must reuse this revision-bound publication path.
func AnswerPersonRevision(root, attempt string, step, republish int, action, text, digest string) error {
	return answerPersonRevisionUsing(root, attempt, step, republish, action, text, digest, LoadCampaign, nil)
}

// answerPersonRevisionUsing lets tests bind the real loader to a private scope.
// The optional checkpoint retains the real validation and atomic publication.
func answerPersonRevisionUsing(root, attempt string, step, republish int, action, text, digest string, load func(string) (Campaign, error), beforePublish func(string) error) error {
	c, err := load(root)
	if err != nil || step < 0 || step > 1 || filepath.Base(attempt) != attempt || strings.ContainsAny(attempt, ".\\\r\n") {
		return errors.Join(err, errors.New("invalid person handoff"))
	}
	base := fmt.Sprintf("person-%s-%d", attempt, step)
	var request PersonStep
	if err = readJSON(root, base+"-request.json", &request); err != nil {
		return err
	}
	if request.Campaign != c.ID || request.Attempt != attempt || request.Step != step || request.Republish != republish {
		return errors.New("person handoff identity mismatch")
	}
	answer := request
	answer.Action, answer.Text, answer.Digest = action, text, digest
	if err = validatePerson(request, answer, time.Now()); err != nil {
		return err
	}
	return writePersonJSONUsing(filepath.Join(root, personVersionBase(attempt, step, republish)+"-answer.json"), answer, beforePublish)
}

func (e *exercise) versionWrapper(s *StartupEvidence) (func() error, error) {
	path := filepath.Join(e.c.Home, ".config/agent-director/config.toml")
	before, err := runner.Read(filepath.Dir(path), filepath.Base(path))
	if err != nil || runner.Digest(before) != e.c.ConfigOverlay {
		return nil, errors.Join(err, errors.New("run configuration changed before wrapper"))
	}
	// POSIX single quoting preserves the real absolute program literally.
	program := "'" + strings.ReplaceAll(e.c.CodexPath, "'", "'\\''") + "'"
	wrapper := []byte("#!/bin/sh\nif [ \"$#\" -eq 1 ] && [ \"$1\" = --version ]; then\n  printf '%s\\n' 'codex-cli 0.165.0'\n  exit 0\nfi\nexec " + program + " \"$@\"\n")
	s.WrapperPath = filepath.Join(e.c.Root, "bin/version-"+e.o.Attempt)
	if err = writeExclusive(s.WrapperPath, wrapper, 0700); err != nil {
		return nil, err
	}
	s.WrapperRef, s.RealSHA256 = "raw/version-wrapper.sh", e.c.CodexSHA256
	if err = e.r.Evidence.Put(s.WrapperRef, wrapper); err != nil {
		return nil, err
	}
	var cfg map[string]any
	if _, err = toml.Decode(string(before), &cfg); err != nil {
		return nil, err
	}
	launch, ok := cfg["launch"].(map[string]any)
	if !ok {
		return nil, errors.New("launch configuration missing")
	}
	launch["codex_path"] = s.WrapperPath
	var out bytes.Buffer
	if err = toml.NewEncoder(&out).Encode(cfg); err != nil {
		return nil, err
	}
	s.ConfigDeltaRef = "raw/version-config-delta.json"
	delta := map[string]string{"before_sha256": runner.Digest(before), "after_sha256": runner.Digest(out.Bytes()), "launch.codex_path": s.WrapperPath, "wrapper_sha256": runner.Digest(wrapper), "real_sha256": e.c.CodexSHA256}
	if err = e.r.Evidence.JSON(s.ConfigDeltaRef, delta); err != nil {
		return nil, err
	}
	if err = atomicReplace(path, out.Bytes()); err != nil {
		return nil, err
	}
	return func() error {
		current, readErr := runner.Read(filepath.Dir(path), filepath.Base(path))
		if readErr != nil || !bytes.Equal(current, out.Bytes()) {
			return errors.Join(readErr, errors.New("wrapper configuration changed; no overwrite"))
		}
		if restoreErr := atomicReplace(path, before); restoreErr != nil {
			return restoreErr
		}
		return os.Remove(s.WrapperPath)
	}, nil
}

// pauseCase is shared by additional readiness lifecycle cases. Collection must
// finish before a subsequent Start can reclaim this launch's files.
func (e *exercise) pauseCase(ctx context.Context, c *Case, campaign Campaign, index int, label string) error {
	if _, err := e.rebindOwner(ctx, campaign, c.After.Identity); err != nil {
		return err
	}
	var err error
	c.Operations = append(c.Operations, Operation{Kind: "pause"})
	c.Pause, _, err = e.r.AD(ctx, label+"-pause", "pause", "--instance-id", c.After.Identity.Instance)
	if err != nil {
		inspection, done := e.r.InspectionContext(ctx)
		c.Ended = e.collect(inspection, campaign, c.After.Identity, label+"-pause-error", c.Start.Started)
		done()
		return errors.Join(err, e.pauseOutcome(*c))
	}
	c.Ended = e.collect(ctx, campaign, c.After.Identity, label+"-ended", c.Start.Started)
	if err = e.pauseOutcome(*c); err != nil {
		return err
	}
	if c.Ended.Identity.State != "ended" || len(c.Ended.Errors) != 0 {
		return errors.New("owned pause did not produce a complete ended capture")
	}
	return e.markExited(ctx, c, index)
}

// Record only an evidenced contradiction as fail. ExecutePhase can still keep
// an operational interruption incomplete without replacing this diagnostic.
func (e *exercise) pauseOutcome(c Case) error {
	err := checkPauseOutcome(Loaded{Root: e.r.Evidence.Root, Bundle: *e.b, Manifest: e.r.Manifest}, c)
	if err != nil && !isMissing(err) {
		e.r.Problem(c.ID+"/exit", "fail", err)
	}
	return err
}

func (e *exercise) markExited(ctx context.Context, c *Case, index int) error {
	if err := e.r.AwaitEvidence(ctx, 10*time.Second, func(ctx context.Context) (bool, error) {
		if _, err := e.rebindOwner(ctx, e.c, c.Ended.Identity); err != nil {
			return false, err
		}
		return e.r.CheckOwnedExit(ctx, index)
	}); err != nil {
		return err
	}
	if owned := e.r.Manifest.Owned[index]; owned.AllowPaneExit {
		snapshot, err := e.r.Observe(ctx, owned.InstanceID)
		if err != nil {
			return err
		}
		if err = e.r.BindOwned(snapshot); err != nil {
			return err
		}
		gone, err := runner.OwnedProcessGone(e.r.Manifest.Owned[index])
		if err != nil || !gone {
			return errors.Join(err, errors.New("owned startup exit changed before final evidence"))
		}
		ref := "raw/final-" + e.r.OwnedPrefix(e.r.Manifest.Owned[index]) + "-store.json"
		if err = e.r.Evidence.JSON(ref, snapshot); err != nil {
			return err
		}
	}
	c.Exited, c.ExitedAt = true, e.r.Now().UTC()
	e.r.Manifest.Owned[index].Exited = true
	e.r.Manifest.Owned[index].StoppedAt = c.ExitedAt
	return nil
}

// killCase follows the documented same-user/socket sequence, with no pane or
// input fallback. Every retry checks the original launch and process identity.
func (e *exercise) killCase(ctx context.Context, c *Case, campaign Campaign, index int, label string) error {
	i, err := e.rebindOwner(ctx, campaign, c.After.Identity)
	if err != nil {
		return err
	}
	c.Operations = append(c.Operations, Operation{Kind: "kill"})
	c.Pause, _, err = e.r.AD(ctx, label+"-kill", "kill", "--instance-id", i.Instance)
	if err != nil {
		return err
	}
	grace := 60 * time.Second
	if c.Startup != nil {
		grace = time.Duration(c.Startup.GraceNS)
	}
	if d := c.Start.Started.Add(grace).Sub(e.r.Now()); d > 0 {
		if err = e.r.Sleep(ctx, d); err != nil {
			return err
		}
	}
	for attempt := 0; attempt < 4; attempt++ {
		current, _, readErr := ReadIdentity(ctx, campaign, i.Instance)
		if readErr != nil || !i.SameStart(current) {
			return errors.Join(readErr, errors.New("keyless cleanup lost launch ownership"))
		}
		if attempt == 3 {
			if _, _, err = e.r.AD(ctx, label+"-kill-retry", "kill", "--instance-id", i.Instance); err != nil {
				return err
			}
		}
		if attempt > 0 {
			if err = e.r.Sleep(ctx, 5*time.Second); err != nil {
				return err
			}
		}
		if _, _, err = e.r.AD(ctx, label+"-sweep", "sweep"); err != nil {
			return err
		}
		if _, _, err = e.r.AD(ctx, label+"-status", "status", "--instance-id", i.Instance); err != nil {
			return err
		}
		c.Ended = e.collect(ctx, campaign, i, fmt.Sprintf("%s-killed-%d", label, attempt), c.Start.Started)
		if _, err = e.rebindOwner(ctx, campaign, i); err != nil {
			return err
		}
		gone, processErr := e.r.CheckOwnedExit(ctx, index)
		if processErr != nil {
			return processErr
		}
		if gone && (c.Ended.Identity.State == "ended" || c.Ended.Identity.State == "missing") {
			return e.markExited(ctx, c, index)
		}
	}
	return errors.New("keyless cleanup unresolved; stop for intelligence")
}

func checkStartup(l Loaded, c Case) error {
	if c.Startup == nil {
		return ErrMissing
	}
	s := c.Startup
	if c.Start.Stdout == "" || c.After.Identity.Launch == "" {
		return ErrMissing
	}
	var problems []error
	add := func(err error) { problems = append(problems, err) }
	add(checkStartupIdentity(l, c))
	add(checkStopped(l, c, s.Cleanup == "kill"))
	if c.ID != "startup-prompt" {
		add(noSubmittedInput(l, c, c.After))
		add(noSubmittedInput(l, c, c.Ended))
		if c.Count != nil || len(c.Sends) != 0 {
			add(errors.New("prompt-free startup spent a turn or sent input"))
		}
	}
	for _, command := range l.Commands {
		if len(command.Argv) > 1 && command.Argv[1] == "read-pane" && c.ID != "pre-trust-off" {
			add(errors.New("machine-only startup read a pane"))
		}
	}
	switch c.ID {
	case "startup-prompt":
		add(checkStartupPrompt(l, c))
	case "pre-trust-off":
		add(checkPersonStartup(l, c))
	case "not-signed-in":
		if !s.EmptyHome || !s.EnvironmentChecked || !s.ConfigClear || s.CodexHome != filepath.Join(l.Bundle.Campaign.Root, "unsigned-"+l.Bundle.Attempt) || s.Auth == nil {
			add(ErrMissing)
		} else {
			add(checkCommandEvidence(l, *s.Auth))
			raw, err := l.read(s.Auth.Stdout)
			add(err)
			var auth struct {
				Redacted    bool   `json:"redacted"`
				Accepted    bool   `json:"accepted"`
				Home        string `json:"codex_home"`
				CWD         string `json:"cwd"`
				SQLiteEmpty bool   `json:"codex_sqlite_home_empty"`
			}
			argv := []string{l.Bundle.Campaign.CodexPath, "-c", startupUnsignedBoundary, "login", "status"}
			if retainedUnsignedProfile(l.Bundle.Campaign.Contract.ID) {
				argv = []string{l.Bundle.Campaign.CodexPath, "login", "status"}
			}
			if err == nil && (json.Unmarshal(raw, &auth) != nil || !auth.Redacted || !auth.Accepted || auth.Home != s.CodexHome || auth.CWD != s.CWD || !auth.SQLiteEmpty || s.Auth.ExitCode != 1 || !reflect.DeepEqual(s.Auth.Argv, argv) || !s.Auth.Ended.Before(c.Start.Started)) {
				add(errors.New("unsigned fixture lacks its exact-home sanitized negative login receipt"))
			}
		}
		for _, key := range []string{"OPENAI_API_KEY", "CODEX_API_KEY", "OPENAI_BASE_URL", "CODEX_AUTH_TOKEN"} {
			if value, ok := s.ExtraEnv[key]; !ok || value != "" {
				add(errors.New("unsigned fixture did not clear inherited authentication"))
			}
		}
		add(checkExcludedSamples(l, c, ""))
		unreported := false
		for _, command := range s.Reads {
			add(checkCommandEvidence(l, command))
			raw, err := l.read(command.Stdout)
			add(err)
			var row struct {
				Instance string `json:"instance_id"`
				State    string `json:"state"`
				Note     string `json:"liveness_note"`
			}
			if json.Unmarshal(raw, &row) == nil && row.Instance == c.After.Identity.Instance && row.State == "pending" && row.Note == "unreported" && !command.Started.Before(s.Until) {
				unreported = true
			}
		}
		if !unreported && c.After.Identity.State != "ended" && c.After.Identity.State != "missing" {
			add(ErrMissing)
		}
	case "version-unqualified":
		add(checkExcludedSamples(l, c, "version_unqualified"))
		add(checkReadinessEvidence(l, c.After))
		if c.After.Record == nil {
			add(ErrMissing)
		} else if c.After.Record.Watched || c.After.Record.Reason != "version_unqualified" {
			add(errors.New("version wrapper did not produce its reason record"))
		}
		if !s.Restored || s.RealSHA256 != l.Bundle.Campaign.CodexSHA256 {
			add(errors.New("wrapper configuration was not restored or real executable changed"))
		}
		raw, err := l.read(s.WrapperRef)
		add(err)
		var delta map[string]string
		d, deltaErr := l.read(s.ConfigDeltaRef)
		add(deltaErr)
		if deltaErr == nil && (json.Unmarshal(d, &delta) != nil || delta["wrapper_sha256"] != runner.Digest(raw) || delta["real_sha256"] != s.RealSHA256 || delta["launch.codex_path"] != s.WrapperPath || delta["before_sha256"] != l.Bundle.Campaign.ConfigOverlay) {
			add(errors.New("version wrapper/configuration binding differs from retained delta"))
		}
		if err == nil {
			program := "'" + strings.ReplaceAll(l.Bundle.Campaign.CodexPath, "'", "'\\''") + "'"
			want := "#!/bin/sh\nif [ \"$#\" -eq 1 ] && [ \"$1\" = --version ]; then\n  printf '%s\\n' 'codex-cli 0.165.0'\n  exit 0\nfi\nexec " + program + " \"$@\"\n"
			if string(raw) != want {
				add(errors.New("version wrapper changes more than the version probe"))
			}
		}
		surfaces := map[string]bool{}
		for _, command := range s.Reads {
			add(checkCommandEvidence(l, command))
			raw, err := l.read(command.Stdout)
			add(err)
			if len(command.Argv) < 2 || !commandOK(command) {
				add(ErrMissing)
				continue
			}
			name := command.Argv[1]
			if name != "get" && name != "list" && name != "get-many" {
				add(errors.New("unknown version read surface"))
			}
			var value any
			if err == nil && json.Unmarshal(raw, &value) == nil {
				reason := "version_unqualified"
				if name == "list" {
					// Light Rows retain the pending assertion. The required get and
					// get-many receipts below carry the readiness reason. Historical
					// captures may include the old list field; do not rewrite them.
					reason = ""
				}
				found, valid := excludedSurface(value, c.After.Identity.Instance, reason)
				if !found {
					add(ErrMissing)
				} else if !valid {
					add(errors.New("version read surface contradicts pending/version_unqualified"))
				} else {
					surfaces[name] = true
				}
			}
		}
		for _, name := range []string{"get", "list", "get-many"} {
			if !surfaces[name] {
				add(ErrMissing)
			}
		}
	default:
		add(errors.New("unknown startup case"))
	}
	return errors.Join(problems...)
}

func checkStartupIdentity(l Loaded, c Case) error {
	s := c.Startup
	if s == nil || !startupCase(c.ID) || c.ID != l.Bundle.Phase || c.Role != "startup" || c.Kind != "fresh" {
		return errors.New("startup case differs from selected phase")
	}
	if !commandOK(c.Start) || c.After.Identity.Agent != "codex" {
		return ErrMissing
	}
	argv := []string{filepath.Join(l.Bundle.Campaign.Home, ".config/agent-director/bin/agent-director"), "spawn", "--instance-id", c.After.Identity.Instance, "--agent", "codex", "--template", s.Template}
	if c.ID == "pre-trust-off" {
		argv = append(argv, "--no-pre-trust")
	}
	if !reflect.DeepEqual(argv, c.Start.Argv) {
		return errors.New("startup command differs from selected fixture")
	}
	raw, err := l.read(s.TemplateRef)
	if err != nil {
		return err
	}
	var template struct {
		Agent    string            `toml:"agent"`
		CWD      string            `toml:"cwd"`
		Args     []string          `toml:"agent_args"`
		ExtraEnv map[string]string `toml:"extra_env"`
	}
	if _, err = toml.Decode(string(raw), &template); err != nil {
		return err
	}
	args := startupFixtureArgs(c.ID)
	if c.ID == "not-signed-in" && retainedUnsignedProfile(l.Bundle.Campaign.Contract.ID) {
		args = codexFixtureArgs()
	}
	if c.ID == "pre-trust-off" && s.TrustMarkerRef == "" {
		// Historical projectless attempts retain their original template;
		// the missing marker is incomplete fixture evidence, not tampering.
		args = codexFixtureArgs()
	}
	if c.ID == "startup-prompt" {
		args = append(args, c.Prompt)
	}
	if template.Agent != "codex" || template.CWD != s.CWD || !reflect.DeepEqual(template.Args, args) || !reflect.DeepEqual(template.ExtraEnv, s.ExtraEnv) || s.ExtraEnv["CODEX_HOME"] != s.CodexHome || s.ExtraEnv["CODEX_SQLITE_HOME"] != "" {
		return errors.New("retained template contradicts startup fixture")
	}
	return errors.Join(checkCommandEvidence(l, c.Start), checkCaptureBinding(l, c.After), checkCaptureEvidence(l, c.After), checkCaptureEvidence(l, c.Ended))
}

func checkStopped(l Loaded, c Case, keyless bool) error {
	if !keyless {
		return checkExit(l, c)
	}
	var problems []error
	afterErr, endedErr := checkCaptureBinding(l, c.After), checkCaptureBinding(l, c.Ended)
	problems = append(problems, checkCommandEvidence(l, c.Pause), afterErr, endedErr)
	if !commandOK(c.Pause) || !c.Exited || c.ExitedAt.IsZero() || len(c.Ended.Errors) != 0 || c.Ended.Identity.State != "ended" && c.Ended.Identity.State != "missing" {
		problems = append(problems, ErrMissing)
	}
	if afterErr == nil && endedErr == nil && !c.After.Identity.SameStart(c.Ended.Identity) {
		problems = append(problems, errors.New("keyless cleanup lost its observed launch identity"))
	}
	if !c.ExitedAt.IsZero() && (c.ExitedAt.Before(c.Ended.Ended) || c.ExitedAt.Before(c.Pause.Ended)) {
		problems = append(problems, errors.New("keyless cleanup lost its observed process-exit boundary"))
	}
	if err := checkCommandRecord(l, c.Pause); err != nil {
		problems = append(problems, err)
	} else if len(c.Pause.Argv) != 4 || c.Pause.Argv[1] != "kill" || afterErr == nil && argValue(c.Pause.Argv, "--instance-id") != c.After.Identity.Instance {
		problems = append(problems, errors.New("excluded launch was not stopped with owned kill"))
	}
	found := false
	for _, owned := range l.Manifest.Owned {
		found = found || owned.InstanceID == c.Ended.Identity.Instance && owned.LaunchToken == c.Ended.Identity.Launch && owned.PID == c.Ended.Identity.PID && owned.ProcessStart == c.Ended.Identity.ProcessStart && owned.Exited && owned.StoppedAt.Equal(c.ExitedAt)
	}
	if !found {
		problems = append(problems, ErrMissing)
	}
	return errors.Join(problems...)
}

func checkExcludedSamples(l Loaded, c Case, reason string) error {
	if c.Startup == nil {
		return ErrMissing
	}
	s := c.Startup
	boundIncomplete := s.GraceNS <= 0 || s.GraceNS != int64(s.Tmux.EffectivePendingGrace()) || s.Until.Before(c.Start.Ended.Add(time.Duration(s.GraceNS)+PollInterval))
	observed, full := false, false
	for _, sample := range c.Samples {
		if sample.Error != "" || !sample.Identity.SameStart(c.After.Identity) {
			continue
		}
		if err := checkSampleEvidence(l, sample); err != nil {
			return err
		}
		observed = true
		if sample.State == "waiting" || sample.State == "working" || sample.Unavailable != reason || sample.State != "pending" && sample.State != "ended" && sample.State != "missing" {
			return errors.New("excluded startup state contradicts its expected bound/reason")
		}
		full = full || !sample.Command.Started.Before(s.Until)
	}
	if c.After.Identity.State == "ended" || c.After.Identity.State == "missing" {
		full = full || c.Exited && !c.ExitedAt.IsZero()
	}
	if boundIncomplete {
		return fmt.Errorf("%w: observation bound is shorter than effective pending grace", ErrMissing)
	}
	if !observed || !full {
		return ErrMissing
	}
	return nil
}

func excludedSurface(value any, instance, reason string) (bool, bool) {
	found, valid := false, true
	switch v := value.(type) {
	case map[string]any:
		if v["instance_id"] == instance {
			found = true
			valid = v["state"] == "pending" && (reason == "" || v["readiness_unavailable"] == reason)
		}
		for _, child := range v {
			have, ok := excludedSurface(child, instance, reason)
			found, valid = found || have, valid && ok
		}
	case []any:
		for _, child := range v {
			have, ok := excludedSurface(child, instance, reason)
			found, valid = found || have, valid && ok
		}
	}
	return found, valid
}

func checkStartupPrompt(l Loaded, c Case) error {
	var problems []error
	problems = append(problems, checkInputCharge(l, c), checkWholeInputThroughExit(l, c))
	if c.Count != nil && (c.Count.Share != "startup" && c.Count.Share != "startup-contingency" || c.Count.At.After(c.Start.Started)) || len(c.Sends) != 0 || c.Prompt == "" {
		problems = append(problems, errors.New("Startup Prompt was not counted once at its template spawn"))
	}
	for _, cap := range []Capture{c.After, c.Ended} {
		if cap.Record != nil || cap.RecordRef != "" || cap.LogRef != "" || cap.Ready || cap.Marker != nil {
			problems = append(problems, errors.New("Startup Prompt unexpectedly has readiness evidence"))
		}
		if !cap.RecordAbsent || !cap.LogFolderAbsent {
			problems = append(problems, ErrMissing)
		}
	}
	raw, err := l.read(c.Startup.OracleRef)
	problems = append(problems, err)
	if err == nil && runner.Digest(raw) != startupOracleHash {
		problems = append(problems, errors.New("Startup Prompt oracle differs from base 050aee2d"))
	}
	pending, working, waiting := false, false, false
	for _, sample := range c.Samples {
		if sample.Error != "" || !sample.Identity.SameStart(c.After.Identity) {
			continue
		}
		if err = checkSampleEvidence(l, sample); err != nil {
			problems = append(problems, err)
			continue
		}
		if sample.Unavailable != "" {
			problems = append(problems, errors.New("Startup Prompt carries readiness_unavailable"))
		}
		switch sample.State {
		case "pending":
			if working || waiting {
				problems = append(problems, errors.New("Startup Prompt regressed to pending"))
			}
			pending = true
		case "working":
			working = true
		case "waiting":
			if !working {
				problems = append(problems, errors.New("Startup Prompt read waiting before working"))
			}
			waiting = true
		default:
			problems = append(problems, errors.New("Startup Prompt has an unexpected observed state"))
		}
	}
	if !pending || !working || !waiting {
		problems = append(problems, ErrMissing)
	}
	return errors.Join(problems...)
}

func checkPersonStartup(l Loaded, c Case) error {
	s := c.Startup
	var problems []error
	problems = append(problems, checkPersonReobserves(l, c), checkPersonTurnStarts(l, c))
	marker, markerErr := l.read(s.TrustMarkerRef)
	problems = append(problems, markerErr)
	if markerErr == nil && string(marker) != startupTrustMarkerBytes {
		problems = append(problems, errors.New("folder-trust marker differs from its owned fixture"))
	}
	if !s.TrustRestored {
		problems = append(problems, ErrMissing)
	}
	if !s.Untrusted || s.CWD != filepath.Join(l.Bundle.Campaign.Root, "untrusted-"+l.Bundle.Attempt) || !hasArg(c.Start.Argv, "--no-pre-trust") || len(s.People) == 0 || len(s.People) > 2 {
		problems = append(problems, ErrMissing)
	}
	for n, step := range s.People {
		problems = append(problems, checkCommandEvidence(l, step.Pane), checkCommandEvidence(l, step.Send), checkPersonSend(l, step.Send), checkCaptureEvidence(l, step.Before))
		if step.Step != n || step.Schema != Schema || step.Campaign != l.Bundle.Campaign.ID || step.Attempt != l.Bundle.Attempt || step.Before.Marker != nil || step.Before.Ready {
			problems = append(problems, errors.New("person boundary lost pending/no-marker launch binding"))
		}
		if err := errors.Join(checkCaptureBinding(l, c.After), checkCaptureBinding(l, step.Before)); err != nil {
			problems = append(problems, err)
		} else if step.Identity.Launch == "" {
			problems = append(problems, ErrMissing)
		} else if !step.Identity.SameStart(c.After.Identity) || step.Before.Identity.State != "pending" || !step.Before.Identity.SameStart(step.Identity) {
			problems = append(problems, errors.New("person boundary lost its observed launch or pending state"))
		}
		if n == 0 && step.Action != "trust-folder" || n == 1 && step.Action != "skip-hooks" {
			problems = append(problems, errors.New("person selected an unauthorized startup action"))
		}
		raw, err := l.read(step.Pane.Stdout)
		problems = append(problems, err)
		var view struct {
			Pane   string `json:"pane"`
			Digest string `json:"pane_sha256"`
		}
		if err == nil && (json.Unmarshal(raw, &view) != nil || runner.Digest([]byte(view.Pane)) != step.Digest || view.Digest != step.Digest) {
			problems = append(problems, errors.New("person answer does not refer to its actual pane"))
		}
		if err == nil && strings.TrimSpace(view.Pane) == "" {
			problems = append(problems, fmt.Errorf("%w: person request lacks a drawn pane", ErrMissing))
		}
		if argValue(step.Send.Argv, "--instance-id") != step.Identity.Instance || !hasArg(step.Send.Argv, "--allow-pending") || argValue(step.Send.Argv, "--expect-pane-sha256") != step.Digest || argValue(step.Send.Argv, "--text") != step.Text || step.Send.Started.After(step.Deadline) || step.Send.Started.Before(step.Pane.Ended) || !step.ActionAt.IsZero() && step.Send.Started.Before(step.ActionAt) {
			problems = append(problems, errors.New("person answer command differs from its bounded selection"))
		}
		pending := false
		for _, sample := range c.Samples {
			if sample.Error == "" && sample.Identity.SameStart(step.Identity) && sample.State == "pending" && !sample.Command.Ended.After(step.Send.Started) && checkSampleEvidence(l, sample) == nil {
				pending = true
			}
		}
		if !pending {
			problems = append(problems, ErrMissing)
		}
	}
	// Person sends are controls, so the no-input trail check deliberately
	// allows their ad.send_keys.called events; UserPromptSubmit is still banned.
	ready, move := false, false
	for _, sample := range c.Samples {
		if sample.Error != "" || !sample.Identity.SameStart(c.After.Identity) || checkSampleEvidence(l, sample) != nil {
			continue
		}
		if sample.Unavailable != "" || sample.State != "pending" && sample.State != "waiting" {
			problems = append(problems, errors.New("person startup has contradictory observed machine state"))
		}
		if sample.State == "waiting" && len(s.People) > 0 {
			if sample.Command.Ended.Before(s.People[0].Send.Started) {
				problems = append(problems, errors.New("pre-trust Start read waiting before the person answered"))
			}
			ready = ready || !sample.Command.Started.Before(s.People[len(s.People)-1].Send.Ended) && sample.EvidenceSource == "agent_log"
		}
	}
	events, err := trailEvents(l, c.After.TrailRef)
	problems = append(problems, err, checkReadinessEvidence(l, c.After), checkPersonInputCommands(l, c, events))
	for _, event := range events {
		move = move || readinessMove(event, c.After.Identity.Instance)
	}
	if !ready || !move || c.After.Record == nil || !c.After.Record.Watched || !c.After.Ready || c.After.Marker == nil {
		problems = append(problems, ErrMissing)
	}
	return errors.Join(problems...)
}

// Only the explicitly retained profiles recorded unbounded unsigned commands.
// Missing boundary evidence never selects the legacy expectations.
func retainedUnsignedProfile(id string) bool {
	switch id {
	case retainedProfileID, retainedV2ProfileID, retainedV3ProfileID:
		return true
	}
	return false
}

// With startupUnsignedBoundary, pinned Codex 0.166.0 loads project configuration
// only from CWD (config/src/loader/mod.rs). A private empty home is insufficient
// if a system or CWD layer can select authentication/a provider. Presence alone
// refuses; no configuration content or credentials are read or copied here.
func emptyHomeConfigClear(cwd string, lstat func(string) (os.FileInfo, error)) (bool, error) {
	paths := []string{"/etc/codex/config.toml", "/etc/codex/managed_config.toml", "/etc/codex/requirements.toml", filepath.Join(cwd, ".codex/config.toml")}
	for _, path := range paths {
		_, err := lstat(path)
		if err == nil {
			return false, nil
		}
		if !os.IsNotExist(err) {
			return false, errors.New("unsigned fixture configuration presence cannot be checked")
		}
	}
	return true, nil
}
