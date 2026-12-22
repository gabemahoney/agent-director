package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"strings"

	"github.com/gabemahoney/agent-director/internal/clisetup"
	pkgapi "github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/errnames"

	"github.com/gabemahoney/agent-director/internal/trail"
)

// spawnHandlerWith implements `agent-director spawn`. Called via a closure
// from handlers() so the Client constructed by setupClient is reused.
func spawnHandlerWith(client *pkgapi.Client, args []string) error {
	params, err := parseSpawnFlags(args)
	if err != nil {
		return writeApiErrorAndDispatch("ErrInvalidFlags", err.Error())
	}
	result, err := client.Spawn(params)
	if err != nil {
		return writeVerbError(err)
	}
	if len(result.DroppedArgs) > 0 {
		if _, err := fmt.Fprintf(os.Stderr, "Dropped original arguments %q: switching agents starts fresh and resumes nothing.\n", result.DroppedArgs); err != nil {
			return err
		}
	}
	return writeJSON(os.Stdout, result)
}

// parseSpawnFlags carves argv into SpawnParams. Only words after a real --
// separator become AgentArgs; other leftover words are refused. An empty
// post-separator tail stays omitted so template arguments remain inherited.
func parseSpawnFlags(args []string) (pkgapi.SpawnParams, error) {
	var p pkgapi.SpawnParams
	var (
		labelKVs         map[string]string
		extraEnvKVs      map[string]string
		allow, deny, ask []string
	)
	fs := spawnFlagSet(&p, &labelKVs, &extraEnvKVs, &allow, &deny, &ask)
	parseErr := fs.Parse(args)
	var repeats clisetup.SingleFlagCheck
	fs.VisitAll(repeats.Visit)
	if err := flagErr(fs, repeats.ParseError(parseErr)); err != nil {
		return p, err
	}
	// Parse consumes the separator as well as flag values. Walk only its
	// consumed prefix to distinguish a real -- from a value such as --cwd --.
	separated := false
	for i, consumed := 0, len(args)-fs.NArg(); i < consumed; i++ {
		if args[i] == "--" {
			separated = true
			break
		}
		name, _, hasValue := strings.Cut(strings.TrimLeft(args[i], "-"), "=")
		f := fs.Lookup(name) // successful Parse established this flag exists
		boolFlag, isBool := f.Value.(interface{ IsBoolFlag() bool })
		if !hasValue && (!isBool || !boolFlag.IsBoolFlag()) {
			i++ // skip the required value even when it is --
		}
	}
	if !separated && fs.NArg() > 0 {
		// The unparsed tail may contain Notes in either flag spelling.
		// Refuse it without echoing any caller-supplied values.
		return p, errors.New("unexpected arguments")
	}
	// Distinguish "--tmux-session-name omitted" from
	// "--tmux-session-name=" (explicit empty). Omitted falls through to
	// composeSessionName defaulting; explicit empty must surface
	// ErrTmuxSessionNameEmpty at Validate time.
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "tmux-session-name" {
			p.TmuxSessionNameSupplied = true
		}
	})
	p.AgentDirectorLabels = labelKVs
	p.ExtraEnv = extraEnvKVs
	p.Permissions = buildPermissions(allow, deny, ask)
	// flag.FlagSet.Args() returns a non-nil empty slice when nothing
	// follows the `--` separator. Treat "no trailing args" as "not
	// supplied" so spawn.Resolve's nil-falls-back-to-template branch
	// fires. Non-empty trailing args replace the list but keep the matching
	// pane-only Template's settings listed in docs/experimental.md.
	// Mirrors the TmuxSessionNameSupplied sentinel pattern above.
	if rest := fs.Args(); len(rest) > 0 {
		p.AgentArgs = rest
	}
	return p, nil
}

// statusHandlerWith implements `agent-director status`.
func statusHandlerWith(client *pkgapi.Client, args []string) error {
	var id string
	fs := statusFlagSet(&id)
	parseErr := fs.Parse(args)
	var repeats clisetup.SingleFlagCheck
	fs.VisitAll(repeats.Visit)
	if err := flagErr(fs, repeats.ParseError(parseErr)); err != nil {
		return writeApiErrorAndDispatch("ErrInvalidFlags", err.Error())
	}
	if err := rejectUnexpectedArgs(fs.Args()); err != nil {
		return writeApiErrorAndDispatch("ErrInvalidFlags", err.Error())
	}
	if id == "" {
		return writeApiErrorAndDispatch("ErrInvalidFlags", "--instance-id is required")
	}
	res, err := client.Status(id)
	if err != nil {
		return writeVerbError(err)
	}
	return writeJSON(os.Stdout, res)
}

// sendKeysHandlerWith implements `agent-director send-keys`.
func sendKeysHandlerWith(client *pkgapi.Client, args []string) error {
	params, err := parseSendKeysFlags(args)
	if err != nil {
		return writeApiErrorAndDispatch("ErrInvalidFlags", err.Error())
	}
	res, err := client.SendKeys(params)
	if err != nil {
		return writeVerbError(err)
	}
	return writeJSON(os.Stdout, res)
}

// parseSendKeysFlags carves argv into a SendKeysParams. `--text` may contain
// literal `\n` / `\r` from the caller — the verb strips `\r` and preserves
// `\n` per SRD §4.3 and appends a single trailing Enter unless --no-enter.
// The pane-answer flags (b.146 rule 8) are --request-token, --as, --key and
// --expect-pane-sha256, with --n-lines; their combinations are checked by
// the verb (ErrInvalidFlags), as for an MCP caller.
func parseSendKeysFlags(args []string) (pkgapi.SendKeysParams, error) {
	var p pkgapi.SendKeysParams
	fs := sendKeysFlagSet(&p)
	parseErr := fs.Parse(args)
	var repeats clisetup.SingleFlagCheck
	fs.VisitAll(repeats.Visit)
	if err := flagErr(fs, repeats.ParseError(parseErr)); err != nil {
		return p, err
	}
	if err := rejectUnexpectedArgs(fs.Args()); err != nil {
		return p, err
	}
	if p.InstanceID == "" {
		return p, fmt.Errorf("--instance-id is required")
	}
	// A raw-key flag given even at its zero value (--no-enter=false, --n-lines
	// 0) counts as supplied, which a Covered Agent's send refuses. An omitted
	// --n-lines is 0, which the verb reads as its default, so the flag's
	// displayed default never counts as supplied.
	// A --delivery-request-id given empty is supplied too, which a Covered
	// Agent's send refuses rather than making an id.
	nLinesGiven := false
	fs.Visit(func(f *flag.Flag) {
		if name, raw := sendKeysRawKeyFlags[f.Name]; raw {
			p.RawKeysSupplied = append(p.RawKeysSupplied, name)
			nLinesGiven = nLinesGiven || name == "n_lines"
		}
		p.DeliveryRequestIDSupplied = p.DeliveryRequestIDSupplied || f.Name == "delivery-request-id"
	})
	if !nLinesGiven {
		p.NLines = 0
	}
	// Empty --text is allowed (a press-Enter-only call has no body); the
	// verb-layer state guard still applies.
	return p, nil
}

// sendKeysRawKeyFlags maps send-keys' raw-key flags to their parameter names.
var sendKeysRawKeyFlags = map[string]string{
	"no-enter": "no_enter", "key": "key", "expect-pane-sha256": "expect_pane_sha256",
	"n-lines": "n_lines", "request-token": "request_token", "as": "as",
}

// recordPaneAnswerHandlerWith implements `agent-director record-pane-answer`
// (b.146 rule 13): it records that a fallen-back permission request was
// answered outside agent-director. The verb checks --as and the hash
// (ErrInvalidFlags), as for an MCP caller.
func recordPaneAnswerHandlerWith(client *pkgapi.Client, args []string) error {
	var p pkgapi.RecordPaneAnswerParams
	fs := recordPaneAnswerFlagSet(&p)
	parseErr := fs.Parse(args)
	var repeats clisetup.SingleFlagCheck
	fs.VisitAll(repeats.Visit)
	if err := flagErr(fs, repeats.ParseError(parseErr)); err != nil {
		return writeApiErrorAndDispatch("ErrInvalidFlags", err.Error())
	}
	if err := rejectUnexpectedArgs(fs.Args()); err != nil {
		return writeApiErrorAndDispatch("ErrInvalidFlags", err.Error())
	}
	if p.RequestToken == "" {
		return writeApiErrorAndDispatch("ErrInvalidFlags", "--request-token is required")
	}
	result, err := client.RecordPaneAnswer(p)
	if err != nil {
		return writeVerbError(err)
	}
	return writeJSON(os.Stdout, result)
}

// setNotesHandlerWith translates flags only; Client.SetNotes owns validation
// and mutation without interacting with the agent or emitting a trail event.
func setNotesHandlerWith(client *pkgapi.Client, args []string) error {
	params, err := parseSetNotesFlags(args)
	if err != nil {
		return writeApiErrorAndDispatch("ErrInvalidFlags", err.Error())
	}
	result, err := client.SetNotes(params)
	if err != nil {
		return writeVerbError(err)
	}
	return writeJSON(os.Stdout, result)
}

func parseSetNotesFlags(args []string) (pkgapi.SetNotesParams, error) {
	var p pkgapi.SetNotesParams
	var notes string
	fs := setNotesFlagSet(&p, &notes)
	parseErr := fs.Parse(args)
	var repeats clisetup.SingleFlagCheck
	fs.VisitAll(repeats.Visit)
	if err := flagErr(fs, repeats.ParseError(parseErr)); err != nil {
		return p, err
	}
	if fs.NArg() > 0 {
		// The tail may contain Notes; never echo caller-supplied values.
		return p, errors.New("unexpected arguments")
	}
	if p.InstanceID == "" {
		return p, errors.New("--instance-id is required")
	}
	// Only a supplied flag creates a pointer: the default empty string must
	// never turn an omitted Notes value into a clear.
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "notes" {
			p.Notes = &notes
		}
	})
	return p, nil
}

// readPaneHandlerWith implements `agent-director read-pane`. The handler
// trusts the api layer for ANSI handling and default-lines fallback;
// argv parsing here is purely flag-to-params translation.
func readPaneHandlerWith(client *pkgapi.Client, args []string) error {
	params, err := parseReadPaneFlags(args)
	if err != nil {
		return writeApiErrorAndDispatch("ErrInvalidFlags", err.Error())
	}
	result, err := client.ReadPane(params)
	if err != nil {
		return writeVerbError(err)
	}
	return writeJSON(os.Stdout, result)
}

// parseReadPaneFlags carves argv into a ReadPaneParams. The default for
// --n-lines is the same package-level constant the verb uses, so a CLI
// caller omitting the flag and an MCP caller passing 0 land on the same
// number.
func parseReadPaneFlags(args []string) (pkgapi.ReadPaneParams, error) {
	var p pkgapi.ReadPaneParams
	fs := readPaneFlagSet(&p)
	parseErr := fs.Parse(args)
	var repeats clisetup.SingleFlagCheck
	fs.VisitAll(repeats.Visit)
	if err := flagErr(fs, repeats.ParseError(parseErr)); err != nil {
		return p, err
	}
	if err := rejectUnexpectedArgs(fs.Args()); err != nil {
		return p, err
	}
	if p.InstanceID == "" {
		return p, fmt.Errorf("--instance-id is required")
	}
	return p, nil
}

// makeTemplateHandlerWith implements `agent-director make-template`.
// Flags mirror the per-call spawn surface minus the four reserved
// per-invocation params (template, instance-id, tmux-session-name,
// reuse-finished, which applies to one spawn call only).
func makeTemplateHandlerWith(client *pkgapi.Client, args []string) error {
	var (
		labelKVs    map[string]string
		extraEnvKVs map[string]string
		allow       []string
		deny        []string
		ask         []string
		agentArgs   []string
	)
	var p pkgapi.MakeTemplateParams
	fs := makeTemplateFlagSet(&p, &labelKVs, &extraEnvKVs, &allow, &deny, &ask, &agentArgs)
	parseErr := fs.Parse(args)
	var repeats clisetup.SingleFlagCheck
	fs.VisitAll(repeats.Visit)
	if err := flagErr(fs, repeats.ParseError(parseErr)); err != nil {
		return writeApiErrorAndDispatch("ErrInvalidFlags", err.Error())
	}
	if err := rejectUnexpectedArgs(fs.Args()); err != nil {
		return writeApiErrorAndDispatch("ErrInvalidFlags", err.Error())
	}
	if p.Name == "" {
		return writeApiErrorAndDispatch("ErrInvalidFlags", "--name is required")
	}
	p.AgentDirectorLabels = labelKVs
	p.ExtraEnv = extraEnvKVs
	p.AgentArgs = agentArgs
	if len(allow) > 0 || len(deny) > 0 || len(ask) > 0 {
		p.Permissions = &pkgapi.MakeTemplatePermissions{Allow: allow, Deny: deny, Ask: ask}
	}
	result, err := client.MakeTemplate(p)
	if err != nil {
		return writeVerbError(err)
	}
	return writeJSON(os.Stdout, result)
}

// listHandlerWith implements `agent-director list`. Each filter flag
// corresponds 1:1 with a ListParams field; the API layer enforces the
// label key=value form.
func listHandlerWith(client *pkgapi.Client, args []string) error {
	var (
		stateRaw string
		labels   []string
	)
	var p pkgapi.ListParams
	fs := listFlagSet(&p, &stateRaw, &labels)
	parseErr := fs.Parse(args)
	var repeats clisetup.SingleFlagCheck
	fs.VisitAll(repeats.Visit)
	if err := flagErr(fs, repeats.ParseError(parseErr)); err != nil {
		return writeApiErrorAndDispatch("ErrInvalidFlags", err.Error())
	}
	if err := rejectUnexpectedArgs(fs.Args()); err != nil {
		return writeApiErrorAndDispatch("ErrInvalidFlags", err.Error())
	}
	if stateRaw != "" {
		for _, s := range strings.Split(stateRaw, ",") {
			s = strings.TrimSpace(s)
			if s != "" {
				p.State = append(p.State, s)
			}
		}
	}
	p.Labels = labels
	result, err := client.List(p)
	if err != nil {
		return writeVerbError(err)
	}
	return writeJSON(os.Stdout, result)
}

// pauseHandlerWith implements `agent-director pause`. The verb's
// timeout is configurable but the polling cadence is fixed in the API
// layer; the CLI is intentionally a thin flag-to-params translator.
//
// ctx is rooted at context.Background() — the CLI process is short-
// lived and an OS signal terminates it directly. The MCP server (Epic
// 11) will wire request-scoped cancellation here.
func pauseHandlerWith(client *pkgapi.Client, args []string) error {
	var p pkgapi.PauseParams
	fs := pauseFlagSet(&p)
	parseErr := fs.Parse(args)
	var repeats clisetup.SingleFlagCheck
	fs.VisitAll(repeats.Visit)
	if err := flagErr(fs, repeats.ParseError(parseErr)); err != nil {
		return writeApiErrorAndDispatch("ErrInvalidFlags", err.Error())
	}
	if err := rejectUnexpectedArgs(fs.Args()); err != nil {
		return writeApiErrorAndDispatch("ErrInvalidFlags", err.Error())
	}
	if p.InstanceID == "" {
		return writeApiErrorAndDispatch("ErrInvalidFlags", "--instance-id is required")
	}
	result, err := client.Pause(context.Background(), p)
	if err != nil {
		return writeVerbError(err)
	}
	return writeJSON(os.Stdout, result)
}

// decideHandlerWith implements `agent-director decide`. The handler
// rejects empty flags up front; the API layer guards the
// allow|deny enum (ErrInvalidDecision) as defense in depth for MCP
// callers that bypass the CLI flag parser.
//
// SR-A-2.4: flag-validation rejections that short-circuit before
// client.Decide is called emit their own ad.decide.called with
// outcome="ErrInvalidFlags". client.Decide handles emission for all
// outcomes that reach the API layer.
func decideHandlerWith(client *pkgapi.Client, args []string) error {
	// Collect caller identity at entry — must come from inside AD, not from
	// caller-asserted params (SR-A-2.4).
	cliCallerProcess := filepath.Base(os.Args[0])
	cliCallerPID := os.Getpid()
	cliCallerHostname, _ := os.Hostname()
	cliCallerUser := ""
	if u, uerr := user.Current(); uerr == nil {
		cliCallerUser = u.Username
	}

	var p pkgapi.DecideParams
	// cliOutcome is set to "ErrInvalidFlags" on any CLI-layer rejection that
	// fires before client.Decide is reached. An empty string means either the
	// flag-parse phase succeeded (client.Decide will emit) or the defer fires
	// before flag parsing completes.
	var cliOutcome string
	defer func() {
		if cliOutcome == "" {
			return // client.Decide owns the emit for all API-layer outcomes.
		}
		_ = trail.Emit(context.Background(), "ad.decide.called", map[string]any{
			"instance_id":               p.InstanceID,
			"request_token":             p.RequestToken,
			"submitted_decision":        p.Decision,
			"submitted_decision_reason": p.Reason,
			"outcome":                   cliOutcome,
			"caller_process":            cliCallerProcess,
			"caller_pid":                cliCallerPID,
			"caller_hostname":           cliCallerHostname,
			"caller_user":               cliCallerUser,
			"source":                    "ad_decide",
		})
	}()

	fs := decideFlagSet(&p)
	parseErr := fs.Parse(args)
	var repeats clisetup.SingleFlagCheck
	fs.VisitAll(repeats.Visit)
	if err := flagErr(fs, repeats.ParseError(parseErr)); err != nil {
		cliOutcome = "ErrInvalidFlags"
		return writeApiErrorAndDispatch("ErrInvalidFlags", err.Error())
	}
	if err := rejectUnexpectedArgs(fs.Args()); err != nil {
		cliOutcome = "ErrInvalidFlags"
		return writeApiErrorAndDispatch("ErrInvalidFlags", err.Error())
	}
	if p.MaxWaitMs != nil && *p.MaxWaitMs < 0 {
		cliOutcome = "ErrInvalidFlags"
		return writeApiErrorAndDispatch("ErrInvalidFlags", "--max-wait-ms must not be negative")
	}
	if p.InstanceID == "" {
		cliOutcome = "ErrInvalidFlags"
		return writeApiErrorAndDispatch("ErrInvalidFlags", "--instance-id is required")
	}
	if p.RequestToken == "" {
		cliOutcome = "ErrInvalidFlags"
		return writeApiErrorAndDispatch("ErrInvalidFlags", "--request-token is required")
	}
	if p.Decision == "" {
		cliOutcome = "ErrInvalidFlags"
		return writeApiErrorAndDispatch("ErrInvalidFlags", "--decision is required (allow|deny)")
	}
	result, err := client.Decide(p)
	if err != nil {
		return writeVerbError(err)
	}
	return writeJSON(os.Stdout, result)
}

// resumeHandlerWith implements `agent-director resume`. The verb
// reads the spawn-time row out of the store and restarts claude via
// tmux with `--resume <session_id>`. Same id, fresh tmux session.
func resumeHandlerWith(client *pkgapi.Client, args []string) error {
	var p pkgapi.ResumeParams
	fs := resumeFlagSet(&p)
	parseErr := fs.Parse(args)
	var repeats clisetup.SingleFlagCheck
	fs.VisitAll(repeats.Visit)
	if err := flagErr(fs, repeats.ParseError(parseErr)); err != nil {
		return writeApiErrorAndDispatch("ErrInvalidFlags", err.Error())
	}
	if err := rejectUnexpectedArgs(fs.Args()); err != nil {
		return writeApiErrorAndDispatch("ErrInvalidFlags", err.Error())
	}
	if p.InstanceID == "" {
		return writeApiErrorAndDispatch("ErrInvalidFlags", "--instance-id is required")
	}
	result, err := client.Resume(p)
	if err != nil {
		return writeVerbError(err)
	}
	return writeJSON(os.Stdout, result)
}

// killHandlerWith implements the kill verb: it parses the instance id,
// calls Client.Kill and prints the result (with kill_sent) or the named
// error. Kill succeeds only once the agent process is gone and returns a
// named error otherwise; it writes no log lines (the error is the report and
// the ad.kill.called trail event the audit). The caller must run as the same
// user and in the same tmux environment as the agents (see api.Client.Kill).
func killHandlerWith(client *pkgapi.Client, args []string) error {
	var p pkgapi.KillParams
	fs := killFlagSet(&p)
	parseErr := fs.Parse(args)
	var repeats clisetup.SingleFlagCheck
	fs.VisitAll(repeats.Visit)
	if err := flagErr(fs, repeats.ParseError(parseErr)); err != nil {
		return writeApiErrorAndDispatch("ErrInvalidFlags", err.Error())
	}
	if err := rejectUnexpectedArgs(fs.Args()); err != nil {
		return writeApiErrorAndDispatch("ErrInvalidFlags", err.Error())
	}
	if p.InstanceID == "" {
		return writeApiErrorAndDispatch("ErrInvalidFlags", "--instance-id is required")
	}
	result, err := client.Kill(p)
	if err != nil {
		return writeVerbError(err)
	}
	return writeJSON(os.Stdout, result)
}

// getHandlerWith implements `agent-director get`.
func getHandlerWith(client *pkgapi.Client, args []string) error {
	var id string
	fs := getFlagSet(&id)
	parseErr := fs.Parse(args)
	var repeats clisetup.SingleFlagCheck
	fs.VisitAll(repeats.Visit)
	if err := flagErr(fs, repeats.ParseError(parseErr)); err != nil {
		return writeApiErrorAndDispatch("ErrInvalidFlags", err.Error())
	}
	if err := rejectUnexpectedArgs(fs.Args()); err != nil {
		return writeApiErrorAndDispatch("ErrInvalidFlags", err.Error())
	}
	if id == "" {
		return writeApiErrorAndDispatch("ErrInvalidFlags", "--instance-id is required")
	}
	res, err := client.Get(id)
	if err != nil {
		return writeVerbError(err)
	}
	return writeJSON(os.Stdout, res)
}

// getManyHandlerWith takes every remaining word as an id, unchanged.
// Only globals before the verb were removed; post-verb flag names are IDs.
func getManyHandlerWith(client *pkgapi.Client, args []string) error {
	res, err := client.GetMany(args)
	if err != nil {
		return writeVerbError(err)
	}
	return writeJSON(os.Stdout, res)
}

// listSubagentsHandlerWith implements `agent-director list-subagents`.
func listSubagentsHandlerWith(client *pkgapi.Client, args []string) error {
	var id string
	fs := listSubagentsFlagSet(&id)
	parseErr := fs.Parse(args)
	var repeats clisetup.SingleFlagCheck
	fs.VisitAll(repeats.Visit)
	if err := flagErr(fs, repeats.ParseError(parseErr)); err != nil {
		return writeApiErrorAndDispatch("ErrInvalidFlags", err.Error())
	}
	if err := rejectUnexpectedArgs(fs.Args()); err != nil {
		return writeApiErrorAndDispatch("ErrInvalidFlags", err.Error())
	}
	if id == "" {
		return writeApiErrorAndDispatch("ErrInvalidFlags", "--instance-id is required")
	}
	res, err := client.ListSubagents(id)
	if err != nil {
		return writeVerbError(err)
	}
	return writeJSON(os.Stdout, res)
}

// getPermissionHandlerWith implements `agent-director get-permission`. The
// lookup is token-only per SR-3.5 (UUIDv4 is globally selective). Missing
// rows surface store.ErrPermissionRequestNotFound, which the Catalog maps to
// the canonical err_name string on the stderr envelope.
func getPermissionHandlerWith(client *pkgapi.Client, args []string) error {
	var p pkgapi.GetPermissionParams
	fs := getPermissionFlagSet(&p)
	parseErr := fs.Parse(args)
	var repeats clisetup.SingleFlagCheck
	fs.VisitAll(repeats.Visit)
	if err := flagErr(fs, repeats.ParseError(parseErr)); err != nil {
		return writeApiErrorAndDispatch("ErrInvalidFlags", err.Error())
	}
	if err := rejectUnexpectedArgs(fs.Args()); err != nil {
		return writeApiErrorAndDispatch("ErrInvalidFlags", err.Error())
	}
	if p.RequestToken == "" {
		return writeApiErrorAndDispatch("ErrInvalidFlags", "--request-token is required")
	}
	result, err := client.GetPermission(p)
	if err != nil {
		return writeVerbError(err)
	}
	return writeJSON(os.Stdout, result)
}

// writeJSON marshals v and writes it to w as a single line with a trailing
// newline. Used by every verb handler that succeeds.
func writeJSON(w io.Writer, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return writeApiErrorAndDispatch(errJSONMarshal, err.Error())
	}
	if _, err := fmt.Fprintln(w, string(b)); err != nil {
		return err
	}
	return nil
}

// writeApiErrorAndDispatch writes the SRD §13.1 envelope to stderr and
// returns errDispatch so the runOrdinary() exit code is non-zero without
// re-printing.
func writeApiErrorAndDispatch(name, description string) error {
	if werr := writeError(os.Stderr, name, description); werr != nil {
		return werr
	}
	return errDispatch
}

// writeVerbError writes a verb error's envelope to stderr and returns
// errDispatch: its err_name and err_description as errnames.Classify gives
// them, and its err_details (pkgapi.ErrDetails; b.146 rule 15) when present.
// Descriptions supplied by the selected named outcome remain verbatim;
// other errors have the redundant "ErrName: " prefix trimmed.
func writeVerbError(err error) error {
	name, desc := errnames.Classify(err)
	var named interface{ ErrorName() string }
	if !errors.As(err, &named) || name != named.ErrorName() {
		desc = errnames.TrimNamePrefix(name, desc)
	}
	env := errorEnvelope{ErrName: name, ErrDescription: desc, ErrDetails: pkgapi.ErrDetails(err)}
	if werr := writeEnvelope(os.Stderr, env); werr != nil {
		return werr
	}
	return errDispatch
}

// spawnFlagSet defines spawn's flags for both global scanning and the handler.
func spawnFlagSet(p *pkgapi.SpawnParams, labelKVs *map[string]string, extraEnvKVs *map[string]string, allow *[]string, deny *[]string, ask *[]string) *flag.FlagSet {
	fs := flag.NewFlagSet("spawn", flag.ContinueOnError)
	fs.SetOutput(io.Discard) // we surface errors via the JSON envelope
	fs.StringVar(&p.CWD, "cwd", "", "absolute / ~-prefixed cwd for the Spawn")
	fs.StringVar(&p.Template, "template", "", "named template stored under ~/.config/agent-director/templates/<name>.toml")
	fs.StringVar(&p.Agent, "agent", "", "claude, codex or cursor (case-sensitive; default: the template's agent; neither gives ErrAgentMissing)")
	fs.StringVar(&p.InstanceID, "instance-id", "", "explicit instance id (default: minted UUID4)")
	// A value-taking flag lets the shared verb-global scanner preserve either
	// spelling, including global-looking values. set-notes must register its
	// Notes flag the same way and reuse that scanner.
	fs.StringVar(&p.Notes, "notes", "", "optional caller-supplied text for the row")
	fs.StringVar(&p.TmuxSessionName, "tmux-session-name", "", "explicit tmux session name (default: <basename(cwd)>-<id[:8]>); rejects ':' '.' '#' '$' '\\' (backslash), control chars, and >64 bytes; no DB uniqueness check, name reuse across ended spawns supported")
	fs.StringVar(&p.RelayMode, "relay-mode", "", "on / off (after template resolution, default: off for pane-only agents, config defaults.relay_mode for others; pane-only agents refuse on)")
	fs.BoolVar(&p.NoPreTrust, "no-pre-trust", false, "skip the folder pre-trust: for claude, pre-writing the cwd's folder-trust key into .claude.json (<CLAUDE_CONFIG_DIR>/.claude.json, CLAUDE_CONFIG_DIR from extra-env, otherwise from agent-director's own environment; ~/.claude.json if neither sets it); for codex, putting the cwd's trust and the hook-trust bypass on the launch's command line (no file is written); Cursor grants no trust: failed by default, skipped with this option; default off (best-effort pre-trust for Claude/Codex); pane-only agents always report skipped with no trust grant or trust-file write, regardless of this option; the choice is recorded on the row until the next spawn or reuse and agents that support resume follow it")
	fs.BoolVar(&p.ReuseFinished, "reuse-finished", false, "reuse an explicit --instance-id whose row is finished (ended or missing); a live row, pending included, still collides; no effect without --instance-id; this call only; default off (any existing row collides with ErrInstanceIdCollision); success without dropped arguments does not say whether a row was reset; nonempty dropped_args identifies a finished-agent switch and prints a notice")
	fs.Var(newDecimalInt(&p.IdleScreenTimeoutSeconds, 0), "idle-screen-timeout-seconds", "this row's idle_screen timeout in whole seconds, 1 to 9223372036, in place of [state] idle_screen_timeout_seconds (default 0: none, use the config); recorded on the row, kept by resume, replaced by the next spawn or reuse; a negative or larger value is refused")
	fs.Var(newKVSlice(labelKVs, "--label"), "label", "k=v (repeatable)")
	fs.Var(newKVSlice(extraEnvKVs, "--extra-env"), "extra-env", "K=V (repeatable, split at the first '='); AGENT_DIRECTOR_* keys, HOME (any value) and a template's key that is empty or holds '=' or a NUL byte are refused with ErrReservedEnvKey, a template's included; set an absolute CLAUDE_CONFIG_DIR (Claude Code) or CODEX_HOME (Codex) to give the agent its own config; pane-only agents additionally refuse their credential, configuration and home selectors, even empty, and keep the invoking HOME; inherited entries are checked when spawn resolves the effective agent")
	fs.Var(newStringSlice(allow), "allow", "permissions.allow entry (repeatable)")
	fs.Var(newStringSlice(deny), "deny", "permissions.deny entry (repeatable)")
	fs.Var(newStringSlice(ask), "ask", "permissions.ask entry (repeatable)")
	fs.Var(optionalStringValue{&p.Delivery}, "delivery", "Claude requires delivery busy_send or typed on the call or in the template; other agents leave it out")
	fs.Var(optionalStringValue{&p.SendMode}, "send-mode", sendModeUsage)
	fs.Var(optionalBoolValue{&p.ConfirmedDelivery}, "confirmed-delivery", confirmedDeliveryUsage)
	fs.Var(optionalBoolValue{&p.ConfirmFromTranscripts}, "confirm-from-transcripts", confirmFromTranscriptsUsage)
	fs.VisitAll(clisetup.TrackSingleFlag)
	return fs
}

// setNotesFlagSet defines ordinary value-taking flags for both global scanning
// and the handler; the shared scanner keeps global-looking Notes as data.
func setNotesFlagSet(p *pkgapi.SetNotesParams, notes *string) *flag.FlagSet {
	fs := flag.NewFlagSet("set-notes", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&p.InstanceID, "instance-id", "", "id of the row whose Notes will change")
	fs.StringVar(notes, "notes", "", "replacement Notes text; empty clears")
	fs.VisitAll(clisetup.TrackSingleFlag)
	return fs
}

// statusFlagSet defines status's flags for both global scanning and the handler.
func statusFlagSet(id *string) *flag.FlagSet {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(id, "instance-id", "", "id to inspect")
	fs.VisitAll(clisetup.TrackSingleFlag)
	return fs
}

// sendKeysFlagSet defines send-keys's flags for both global scanning and the handler.
func sendKeysFlagSet(p *pkgapi.SendKeysParams) *flag.FlagSet {
	fs := flag.NewFlagSet("send-keys", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&p.InstanceID, "instance-id", "", "id of the Spawn to drive")
	fs.Var(optionalInt64Value{&p.IfRowVersion}, "if-row-version", "require the row_version from get or get-many; a mismatch is ErrRowChanged, with nothing sent")
	fs.StringVar(&p.Text, "text", "", "text to type into the Spawn's input (default empty: Enter only)")
	fs.BoolVar(&p.AllowPending, "allow-pending", false, "also allow a pending row (a spawn, reuse or resume whose agent has not reported in yet); keys go only to a session started by the row's current launch; ended and missing rows are still rejected")
	fs.BoolVar(&p.NoEnter, "no-enter", false, "type --text with no Enter after it")
	fs.StringVar(&p.DeliveryRequestID, "delivery-request-id", "", "own a native ordinary text attempt; retry the same id and text to observe without replay after state, relay and dialog guards pass; use a fresh id for an intentional identical native turn; fallback pane input has no native deduplication guarantee")
	fs.StringVar(&p.Key, "key", "", "send this one key instead of text, no Enter: Escape, Enter, Up, Down, Tab, or one character")
	fs.StringVar(&p.ExpectPaneSHA256, "expect-pane-sha256", "", "pane_sha256 of the read-pane the keys were chosen from; refused with ErrPaneChanged if the pane changed; on a plain call a match also passes the hold of a permission request not proven gone (ErrDialogMaybeOpen); pass it only for a pane a person or LLM judged")
	fs.Var(newDecimalInt(&p.NLines, pkgapi.DefaultReadPaneLines), "n-lines", "lines --expect-pane-sha256 is over (read-pane's --n-lines)")
	fs.StringVar(&p.RequestToken, "request-token", "", "make the call a pane answer to this fallen-back permission request: needs --as, --key and --expect-pane-sha256; sends exactly one key, no Enter")
	fs.StringVar(&p.As, "as", "", "a pane answer's claimed verdict, allow or deny, recorded as its decision")
	fs.Var(optionalStringValue{&p.SendMode}, "send-mode", "this Message's Send Mode, wait_turn or steer_turn; Covered Agents only, else ErrCantSend agent_not_covered")
	fs.Var(optionalBoolValue{&p.ConfirmedDelivery}, "confirmed-delivery", "this Message's Confirmed Delivery (--confirmed-delivery=false is explicit); Covered Agents only, else ErrCantSend agent_not_covered")
	fs.Var(optionalStringValue{&p.CallerUUID}, "caller-uuid", "Caller UUID, hyphenated hexadecimal; Covered Agents only, else ErrCantSend agent_not_covered")
	fs.Var(optionalBoolValue{&p.Force}, "force", "also force Held Messages (--force=false is explicit); Covered Agents only, else ErrCantSend agent_not_covered")
	fs.VisitAll(clisetup.TrackSingleFlag)
	return fs
}

// recordPaneAnswerFlagSet defines record-pane-answer's flags for both global scanning and the handler.
func recordPaneAnswerFlagSet(p *pkgapi.RecordPaneAnswerParams) *flag.FlagSet {
	fs := flag.NewFlagSet("record-pane-answer", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&p.RequestToken, "request-token", "", "token of the permission request answered outside agent-director")
	fs.StringVar(&p.As, "as", "", "how it was answered: allow, deny, or unknown when not seen (stored as the caller's claim)")
	fs.StringVar(&p.ExpectPaneSHA256, "expect-pane-sha256", "", "pane_sha256 of the read-pane that showed it answered")
	fs.Var(newDecimalInt(&p.NLines, pkgapi.DefaultReadPaneLines), "n-lines", "lines --expect-pane-sha256 is over (read-pane's --n-lines)")
	fs.VisitAll(clisetup.TrackSingleFlag)
	return fs
}

// readPaneFlagSet defines read-pane's flags for both global scanning and the handler.
func readPaneFlagSet(p *pkgapi.ReadPaneParams) *flag.FlagSet {
	fs := flag.NewFlagSet("read-pane", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&p.InstanceID, "instance-id", "", "id of the Spawn to read")
	fs.Var(newDecimalInt(&p.NLines, pkgapi.DefaultReadPaneLines), "n-lines", "number of trailing pane lines to return, counted up from the last line with content (a negative value is refused)")
	fs.BoolVar(&p.ANSI, "ansi", false, "return raw bytes (escape codes preserved); default strips ANSI but preserves unicode glyphs")
	fs.BoolVar(&p.AllowPending, "allow-pending", false, "accepted for surface symmetry with send-keys; read-pane has no state guard so this flag has no effect")
	fs.VisitAll(clisetup.TrackSingleFlag)
	return fs
}

// makeTemplateFlagSet defines make-template's flags for both global scanning and the handler.
func makeTemplateFlagSet(p *pkgapi.MakeTemplateParams, labelKVs *map[string]string, extraEnvKVs *map[string]string, allow *[]string, deny *[]string, ask *[]string, agentArgs *[]string) *flag.FlagSet {
	fs := flag.NewFlagSet("make-template", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&p.Name, "name", "", "template name (filename-safe; required)")
	fs.StringVar(&p.CWD, "cwd", "", "bake a default cwd")
	fs.StringVar(&p.Agent, "agent", "", "bake the template's agent: claude, codex or cursor (case-sensitive; default: none, no agent key stored)")
	fs.StringVar(&p.RelayMode, "relay-mode", "", "bake a default relay_mode (on/off); pane-only templates refuse on; an empty resolved spawn value defaults to off for pane-only agents")
	fs.Var(newKVSlice(labelKVs, "--label"), "label", "k=v (repeatable)")
	fs.Var(newKVSlice(extraEnvKVs, "--extra-env"), "extra-env", "K=V (repeatable, split at the first '='); AGENT_DIRECTOR_* keys and HOME (any value) are refused with ErrReservedEnvKey, as spawn refuses them, and no template is written; set an absolute CLAUDE_CONFIG_DIR (Claude Code) or CODEX_HOME (Codex) to give the agent its own config; pane-only agents additionally refuse their credential, configuration and home selectors, even empty, and keep the invoking HOME; inherited entries are checked when spawn resolves the effective agent")
	fs.Var(newStringSlice(allow), "allow", "permissions.allow entry (repeatable)")
	fs.Var(newStringSlice(deny), "deny", "permissions.deny entry (repeatable)")
	fs.Var(newStringSlice(ask), "ask", "permissions.ask entry (repeatable)")
	fs.Var(newStringSlice(agentArgs), "agent-args", "one default agent argument (repeatable). Spawn arguments replace the list but keep a matching pane-only Template's settings listed in docs/experimental.md")
	fs.BoolVar(&p.Overwrite, "overwrite", false, "replace any existing template atomically (default false preserves O_EXCL create-only)")
	fs.Var(optionalStringValue{&p.Delivery}, "delivery", "A Template naming claude requires delivery busy_send or typed on this call; other named agents leave it out")
	fs.Var(optionalStringValue{&p.SendMode}, "send-mode", sendModeUsage)
	fs.Var(optionalBoolValue{&p.ConfirmedDelivery}, "confirmed-delivery", confirmedDeliveryUsage)
	fs.Var(optionalBoolValue{&p.ConfirmFromTranscripts}, "confirm-from-transcripts", confirmFromTranscriptsUsage)
	fs.VisitAll(clisetup.TrackSingleFlag)
	return fs
}

// listFlagSet defines list's flags for both global scanning and the handler.
func listFlagSet(p *pkgapi.ListParams, stateRaw *string, labels *[]string) *flag.FlagSet {
	fs := flag.NewFlagSet("list", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(stateRaw, "state", "", "comma-separated states to filter (case-sensitive; unknown values refuse the call with ErrInvalidFlags)")
	fs.Var(newStringSlice(labels), "label", "label k=v filter (repeatable; multiple AND together)")
	fs.StringVar(&p.Parent, "parent", "", "filter by parent_id exact match")
	fs.StringVar(&p.Cwd, "cwd", "", "filter by canonicalized cwd exact match")
	fs.StringVar(&p.TmuxSessionName, "tmux-session-name", "", "filter by tmux session name exact match")
	fs.Var(newDecimalInt(&p.Limit, 0), "limit", "cap result count (0 = no cap; a negative value is refused)")
	fs.VisitAll(clisetup.TrackSingleFlag)
	return fs
}

// pauseFlagSet defines pause's flags for both global scanning and the handler.
func pauseFlagSet(p *pkgapi.PauseParams) *flag.FlagSet {
	fs := flag.NewFlagSet("pause", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&p.InstanceID, "instance-id", "", "id of the Spawn to pause")
	fs.BoolVar(&p.OnlyIfWaiting, "only-if-waiting", false, "pause only an agent proven waiting with no turn pending; Covered Agents only, else ErrSpawnNotPausable cause agent_not_covered")
	fs.VisitAll(clisetup.TrackSingleFlag)
	return fs
}

// decideFlagSet defines decide's flags for both global scanning and the handler.
func decideFlagSet(p *pkgapi.DecideParams) *flag.FlagSet {
	fs := flag.NewFlagSet("decide", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&p.InstanceID, "instance-id", "", "id of the Spawn awaiting a decision")
	fs.StringVar(&p.RequestToken, "request-token", "", "UUIDv4 token identifying the specific permission request to decide")
	fs.StringVar(&p.Decision, "decision", "", "allow or deny")
	fs.StringVar(&p.Reason, "reason", "", "deprecated; currently ignored — the canonical operator reason is persisted")
	fs.Var(optionalInt64Value{&p.MaxWaitMs}, "max-wait-ms", "bound on the whole call in milliseconds (no default); a required wait cannot fit before recording the verdict: ErrStoreBusy, nothing recorded")
	fs.VisitAll(clisetup.TrackSingleFlag)
	return fs
}

// resumeFlagSet defines resume's flags for both global scanning and the handler.
func resumeFlagSet(p *pkgapi.ResumeParams) *flag.FlagSet {
	fs := flag.NewFlagSet("resume", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&p.InstanceID, "instance-id", "", "id of the finished (ended or missing) row to resume")
	fs.StringVar(&p.ResumeFrom, "resume-from", "", "row id whose current session to adopt (empty or same id resumes this row's own session)")
	fs.Var(newStringSlice(&p.Allow), "allow", "permissions.allow entry for this Claude launch only (repeatable; Codex/Cursor refuse entries)")
	fs.Var(optionalStringValue{&p.Delivery}, "delivery", "Claude requires delivery busy_send or typed on the call or in the template; other agents leave it out")
	fs.Var(optionalStringValue{&p.SendMode}, "send-mode", sendModeUsage)
	fs.Var(optionalBoolValue{&p.ConfirmedDelivery}, "confirmed-delivery", confirmedDeliveryUsage)
	fs.Var(optionalBoolValue{&p.ConfirmFromTranscripts}, "confirm-from-transcripts", confirmFromTranscriptsUsage)
	fs.VisitAll(clisetup.TrackSingleFlag)
	return fs
}

// killFlagSet defines kill's flags for both global scanning and the handler.
func killFlagSet(p *pkgapi.KillParams) *flag.FlagSet {
	fs := flag.NewFlagSet("kill", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&p.InstanceID, "instance-id", "", "id of the Spawn to kill")
	fs.Var(optionalInt64Value{&p.IfRowVersion}, "if-row-version", "require the row_version from get or get-many; a mismatch is ErrRowChanged, with nothing killed")
	fs.VisitAll(clisetup.TrackSingleFlag)
	return fs
}

// getFlagSet defines get's flags for both global scanning and the handler.
func getFlagSet(id *string) *flag.FlagSet {
	fs := flag.NewFlagSet("get", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(id, "instance-id", "", "id to fetch")
	fs.VisitAll(clisetup.TrackSingleFlag)
	return fs
}

// listSubagentsFlagSet defines list-subagents's flags for both global scanning and the handler.
func listSubagentsFlagSet(id *string) *flag.FlagSet {
	fs := flag.NewFlagSet("list-subagents", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(id, "instance-id", "", "id of the row whose subagents to list")
	fs.VisitAll(clisetup.TrackSingleFlag)
	return fs
}

// getPermissionFlagSet defines get-permission's flags for both global scanning and the handler.
func getPermissionFlagSet(p *pkgapi.GetPermissionParams) *flag.FlagSet {
	fs := flag.NewFlagSet("get-permission", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&p.RequestToken, "request-token", "", "UUIDv4 token identifying the permission_requests row to fetch")
	fs.VisitAll(clisetup.TrackSingleFlag)
	return fs
}
