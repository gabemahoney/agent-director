package qualification

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/test/claude-live/runner"
	"github.com/gabemahoney/agent-director/test/claude-live/signals"
)

// DeliverySwitchRawMode records an OS observation, not a provider readiness or
// submission claim. The MI's option E requires this fact with no timed settle.
type DeliverySwitchRawMode struct {
	Owner          runner.Owned    `json:"owner"`
	Store          runner.Snapshot `json:"store"`
	StoreRef       string          `json:"store_ref"`
	Get            runner.Command  `json:"get"`
	GetOutput      string          `json:"get_output"`
	Pane           string          `json:"pane"`
	TTY            string          `json:"tty"`
	Canonical      bool            `json:"canonical"`
	Echo           bool            `json:"echo"`
	CRToNL         bool            `json:"cr_to_nl"`
	Raw            bool            `json:"raw"`
	At             time.Time       `json:"at"`
	Lookup         runner.Command  `json:"lookup"`
	LookupOutput   string          `json:"lookup_output"`
	Terminal       runner.Command  `json:"terminal"`
	TerminalOutput string          `json:"terminal_output"`
	Error          string          `json:"error,omitempty"`
}

const deliveryPaneIdentity = "#{pane_id}\t#{pane_pid}\t#{@ad_pane}"
const deliveryPaneTerminal = deliveryPaneIdentity + "\t#{pane_tty}"

// The public row supplies the address; the scoped store read binds it to the
// Launch and its pane process, which need not equal the agent process.
func deliveryPaneTarget(raw []byte, s runner.Snapshot, owner runner.Owned) (string, error) {
	row, err := deliveryPublicRow(raw, "get", owner.InstanceID)
	if err != nil {
		return "", err
	}
	if err = validateSnapshot(s, owner); err != nil {
		return "", err
	}
	spawn := s.Tables["spawns"][0]
	name := runner.Text(row, "tmux_session_name")
	if tmux.Unusable(name) != tmux.UnusableNone || name != runner.Text(spawn, "tmux_session_name") || owner.Socket == "" || runner.Text(row, "tmux_socket") != owner.Socket || runner.Text(spawn, "tmux_socket") != owner.Socket || owner.SessionID == "" || runner.Text(row, "session_id") != owner.SessionID || runner.Text(row, "cwd") != owner.CWD || runner.Text(row, "agent") != "claude" || runner.Text(row, "state") != "waiting" || runner.Text(spawn, "state") != "waiting" || owner.PID <= 0 || runner.Number(spawn, "pid") != int64(owner.PID) || owner.ProcessStart == "" || runner.Text(spawn, "proc_starttime") != owner.ProcessStart || owner.Exited {
		return "", errors.New("typed readiness address does not belong to the live owned Launch")
	}
	return "=" + name + ":", nil
}

func deliveryOwnedPane(output string, owner runner.Owned, spawn runner.Row) (string, error) {
	fields := strings.Split(strings.TrimSuffix(output, "\n"), "\t")
	if len(fields) != 3 || len(fields[0]) < 2 || fields[0][0] != '%' {
		return "", errors.New("typed readiness lacks an owned pane identity")
	}
	if _, err := strconv.ParseUint(fields[0][1:], 10, 64); err != nil {
		return "", err
	}
	pid, err := strconv.Atoi(fields[1])
	if err != nil || pid <= 0 || owner.PID <= 0 || owner.LaunchToken == "" || fields[0] != runner.Text(spawn, "pane_id") || int64(pid) != runner.Number(spawn, "pane_pid") || fields[2] != owner.LaunchToken+" "+fields[0] {
		return "", errors.New("typed readiness pane does not belong to the exact Launch")
	}
	return fields[0], nil
}

func deliveryOwnedTTY(output string, owner runner.Owned, spawn runner.Row, pane string) (string, error) {
	fields := strings.Split(strings.TrimSuffix(output, "\n"), "\t")
	if len(fields) != 4 {
		return "", errors.New("typed readiness lacks an owned terminal identity")
	}
	got, err := deliveryOwnedPane(strings.Join(fields[:3], "\t"), owner, spawn)
	if err != nil || got != pane {
		return "", errors.New("typed readiness terminal changed its owned pane")
	}
	return deliveryTTY(fields[3])
}

func deliveryTTY(output string) (string, error) {
	// Mirror internal/tmux/terminal.go: PaneTerminalRaw's path validation.
	tty := strings.TrimSuffix(output, "\n")
	if !strings.HasPrefix(tty, "/dev/") || filepath.Clean(tty) != tty {
		return "", errors.New("pane terminal is not an absolute /dev/ path")
	}
	return tty, nil
}

func (e *Exercise) deliveryRawMode(ctx context.Context, iid, id string) (bool, error) {
	r := e.Run
	o, err := e.owner(iid)
	if err != nil {
		return false, err
	}
	p := DeliverySwitchRawMode{Owner: o}
	if o.Socket != r.Socket || o.Exited {
		return false, errors.New("typed readiness requires the live owned kit socket")
	}
	e.sequence++
	label := fmt.Sprintf("%s-raw-%04d", id, e.sequence)
	var b []byte
	p.Get, b, err = e.deliveryCommand(ctx, iid, label+"-get", "get", "--instance-id", iid)
	p.GetOutput = string(b)
	if err == nil {
		p.Store, err = e.observe(ctx, iid, label+"-store")
		if err == nil {
			p.StoreRef = e.Observations[len(e.Observations)-1].Snapshot
		}
	}
	var target string
	if err == nil {
		target, err = deliveryPaneTarget([]byte(p.GetOutput), p.Store, o)
	}
	if err == nil {
		p.Lookup, b, err = r.Commands.Run(ctx, label+"-owner", 5*time.Second, "tmux", "-S", o.Socket, "display-message", "-p", "-t", target, deliveryPaneIdentity)
		p.LookupOutput = string(b)
	}
	if err == nil {
		p.Pane, err = deliveryOwnedPane(p.LookupOutput, o, p.Store.Tables["spawns"][0])
	}
	if err == nil {
		p.Terminal, b, err = r.Commands.Run(ctx, label+"-tty", 5*time.Second, "tmux", "-S", o.Socket, "display-message", "-p", "-t", target, deliveryPaneTerminal)
		p.TerminalOutput = string(b)
	}
	if err == nil {
		p.TTY, err = deliveryOwnedTTY(p.TerminalOutput, o, p.Store.Tables["spawns"][0], p.Pane)
	}
	if err == nil {
		p.Canonical, p.Echo, p.CRToNL, err = deliveryTerminalFlags(p.TTY)
	}
	if err == nil {
		err = ctx.Err()
	}
	p.At = r.Now().UTC()
	p.Raw = err == nil && !p.Canonical && !p.Echo && !p.CRToNL
	if err != nil {
		p.Error = err.Error()
	}
	data, encodeErr := json.Marshal(p)
	if encodeErr != nil {
		return false, errors.Join(err, encodeErr)
	}
	e.Observations = append(e.Observations, Observation{Case: id, Instance: iid, Kind: "delivery-switch-raw-mode", Started: p.Get.Started, Ended: p.At, Command: p.Terminal.Stdout, Data: string(data)})
	return p.Raw, err
}

func (e *Exercise) deliveryTypedReady(ctx context.Context, iid, id string) error {
	// The shared wait retains the phase deadline, ownership, provider, dialog
	// and budget guards. Polling raw mode adds no fixed settling interval.
	ctx, cancel := context.WithTimeout(ctx, 75*time.Second)
	defer cancel()
	var probeErr error
	err := e.deliveryWait(ctx, iid, func(s runner.Snapshot) bool {
		if !deliveryIdle(s) {
			return false
		}
		var raw bool
		raw, probeErr = e.deliveryRawMode(ctx, iid, id)
		return raw || probeErr != nil
	})
	// A provider, ownership, dialog or accounting guard can stop the shared
	// wait before the raw probe. Preserve that cause, without relabelling it.
	if err != nil && !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	err = errors.Join(err, probeErr)
	if err != nil {
		code := "typed-readiness-unavailable"
		if errors.Is(err, context.DeadlineExceeded) {
			code = "typed-readiness-timeout"
		}
		return errors.Join(e.workload(code, iid, id, "owned pane did not establish raw mode; no input sent"), err)
	}
	return e.deliveryInputGuard(ctx)
}

// Only the last composer box can supply negative pane evidence. Historical
// echoes of the same prompt above that box do not make a submitted turn fail.
// An absent/unrecognized box NEVER establishes submission or readiness.
func deliveryPendingInput(pane, text string) bool {
	lines := strings.Split(pane, "\n")
	var bars []int
	for i, line := range lines {
		line = strings.TrimSpace(line)
		if len([]rune(line)) >= 3 && strings.Trim(line, "─") == "" {
			bars = append(bars, i)
		}
	}
	if len(bars) < 2 {
		return false
	}
	box := strings.TrimSpace(strings.Join(lines[bars[len(bars)-2]+1:bars[len(bars)-1]], "\n"))
	input, ok := strings.CutPrefix(box, "❯")
	return ok && strings.Join(strings.Fields(input), " ") == strings.Join(strings.Fields(text), " ")
}

// Exact parent UPS or a physical user transcript row proves submission. Model
// intake/completion remains the independent deliveryComplete requirement.
func deliverySubmission(c Capture, x runner.Case, until time.Time) ([]string, error) {
	o, ok := c.ownerDuring(x.InstanceID, x.Started, x.Ended)
	if !ok {
		return nil, absent("typed-submission-unconfirmed: %s has no owned Launch", x.ID)
	}
	within := func(t time.Time) bool {
		return !t.Before(x.Started) && !t.After(until) && (o.Owner.StoppedAt.IsZero() || !t.After(o.Owner.StoppedAt))
	}
	var refs []string
	for _, h := range c.Hooks {
		if h.Receipt.Event == "UserPromptSubmit" && runner.Text(h.Payload, "agent_id") == "" && runner.Text(h.Payload, "session_id") == o.Owner.SessionID && runner.Text(h.Payload, "cwd") == o.Owner.CWD && runner.Text(h.Payload, "prompt_id") != "" && within(h.Receipt.Received) && signals.ParseTypedInput(runner.Text(h.Payload, "prompt")).Text == x.Text {
			refs = append(refs, h.Reference)
		}
	}
	if len(refs) > 1 {
		return nil, corrupt("typed input %s has multiple parent starts", x.ID)
	}
	physical := 0
	for _, row := range o.Transcript.Rows {
		if row.Type != "user" || row.Sidechain || !within(row.Timestamp) {
			continue
		}
		texts, err := signals.Texts(row.Message)
		if err != nil {
			return nil, err
		}
		for _, text := range texts {
			if signals.ParseTypedInput(text).Text == x.Text {
				physical++
			}
		}
	}
	if physical > 1 {
		return nil, corrupt("typed input %s has multiple physical transcript rows", x.ID)
	}
	if physical == 1 {
		refs = append(refs, o.TranscriptRef)
	}
	if len(refs) == 0 {
		return nil, absent("typed-submission-unconfirmed: %s has no exact parent start or user record", x.ID)
	}
	return refs, nil
}

func (e *Exercise) deliverySubmissionPane(ctx context.Context, iid, id, text string) error {
	c, b, err := e.deliveryCommand(ctx, iid, id+"-submission-pane", "read-pane", "--instance-id", iid, "--n-lines", "80")
	var pane struct {
		Pane *string `json:"pane"`
	}
	if err == nil {
		err = json.Unmarshal(b, &pane)
	}
	if err != nil || pane.Pane == nil {
		return errors.Join(e.workload("typed-submission-unconfirmed", iid, id, "post-input pane unavailable; no retry", c.Stdout), err)
	}
	if deliveryPendingInput(*pane.Pane, text) {
		return e.workload("typed-input-pending", iid, id, "sent text remains in the input box; no retry or extra Enter", c.Stdout)
	}
	return nil
}

func (e *Exercise) deliveryTypedSubmission(ctx context.Context, iid, id string) error {
	var x runner.Case
	for _, candidate := range e.Run.Manifest.Cases {
		if candidate.ID == id {
			x = candidate
		}
	}
	var refs []string
	var proofAt time.Time
	var proofErr error
	err := e.deliveryWait(ctx, iid, func(s runner.Snapshot) bool {
		o, er := e.owner(iid)
		if er != nil {
			proofErr = er
			return true
		}
		facts, er := LiveHookFacts(e.Run.Evidence.Root, e.Run.Manifest.RunID, e.Run.Manifest.RecordingHook.Events)
		if er != nil {
			proofErr = er
			return true
		}
		var tr signals.Transcript
		data, er := e.Run.ReadTranscript(o)
		if er == nil {
			// As in checkProviderProgress, a live append may end mid-row.
			// Parse only complete lines; still evaluate exact hook proof when
			// the prefix is empty. Sealed transcript parsing remains strict.
			end := bytes.LastIndexByte(data, '\n') + 1
			tr, er = signals.ParseSessionTranscript(data[:end], o.SessionID)
		}
		if er != nil && !errors.Is(er, fs.ErrNotExist) {
			proofErr = er
			return true
		}
		capture := Capture{Manifest: e.Run.Manifest, Hooks: facts, Owners: []OwnerEvidence{{Owner: o, Snapshot: s, Transcript: tr, TranscriptRef: "raw/" + e.Run.OwnedPrefix(o) + "-transcript.jsonl"}}}
		proofAt = e.Run.Now().UTC()
		refs, er = deliverySubmission(capture, x, proofAt)
		if er != nil && evidenceStatus(er) == "fail" {
			proofErr = er
			return true
		}
		return er == nil
	})
	// Guard failures are independent of submission. In particular a provider
	// refusal may follow a proven start; it is not unsubmitted input.
	if err != nil && !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if proofErr != nil {
		return proofErr
	}
	// The child wait may expire before the phase deadline. Capture its pane
	// using only the remaining parent budget; never extend a phase deadline.
	paneErr := e.deliverySubmissionPane(ctx, iid, id, x.Text)
	if err != nil || paneErr != nil {
		if paneErr != nil {
			return errors.Join(paneErr, err)
		}
		return errors.Join(e.workload("typed-submission-unconfirmed", iid, id, "no exact submission proof before the bounded wait ended; no retry"), err)
	}
	data, err := json.Marshal(refs)
	if err != nil {
		return err
	}
	e.Observations = append(e.Observations, Observation{Case: id, Instance: iid, Kind: "delivery-switch-submission", Started: proofAt, Ended: proofAt, Data: string(data)})
	for i := range e.Run.Manifest.Cases {
		if e.Run.Manifest.Cases[i].ID == id {
			e.Run.Manifest.Cases[i].Ready = true
		}
	}
	return nil
}
