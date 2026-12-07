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
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/gabemahoney/agent-director/test/claude-live/runner"
)

const startupTrustMarker = ".readiness-trust-root"
const startupTrustMarkerBytes = "run-owned folder-trust fixture\n"
const startupUnsignedBoundary = "project_root_markers=[]"

const personLimit = 60 * time.Second
const personStable = time.Second
const personReobserveLimit = 8

var errPersonReady = errors.New("person startup already waiting")

// startupFixtureArgs keeps read-only/never safety, bounds unsigned project
// configuration to CWD, and supplies a real, isolated project root for the
// pinned TUI's folder-consent check. Future trust cases must reuse this fixture
// rather than relying on a projectless empty directory.
func startupFixtureArgs(id string) []string {
	args := codexFixtureArgs()
	if id == "pre-trust-off" {
		args = append(args, "-c", "project_root_markers=[\""+startupTrustMarker+"\"]")
	} else if id == "not-signed-in" {
		args = append(args, "-c", startupUnsignedBoundary)
	}
	return args
}

// personCurrent revokes answer authority as soon as the launch changes or
// reaches waiting. It never interprets the pane's text or submits input.
func (e *exercise) personCurrent(ctx context.Context, c *Case, campaign Campaign, i Identity, step int) (runner.Snapshot, error) {
	current, snapshot, err := ReadIdentity(ctx, campaign, i.Instance)
	if err != nil {
		return snapshot, err
	}
	if !i.SameStart(current) {
		return snapshot, errors.New("person handoff lost its owned launch before answer")
	}
	if current.State == "waiting" {
		if step > 0 {
			return snapshot, errPersonReady
		}
		c.Startup.PersonOutcome = "trust-screen-not-shown"
		c.Startup.PersonOutcomeRef = fmt.Sprintf("raw/person-%d-waiting-without-trust.json", step)
		err = e.r.Evidence.JSON(c.Startup.PersonOutcomeRef, snapshot)
		return snapshot, errors.Join(err, fmt.Errorf("%w: trust-screen-not-shown: waiting before a person trust answer", ErrMissing))
	}
	if current.State != "pending" {
		return snapshot, fmt.Errorf("%w: person handoff no longer pending", ErrMissing)
	}
	return snapshot, nil
}

// awaitPersonPane uses digest equality only: an early composer draft must
// remain unchanged for a second before it can become a person's first request.
func (e *exercise) awaitPersonPane(ctx context.Context, c *Case, campaign Campaign, i Identity, step int, deadline time.Time) (Capture, runner.Command, string, error) {
	var boundary Capture
	var pane runner.Command
	var digest, previous string
	var since time.Time
	observation := 0
	err := e.r.AwaitEvidence(ctx, deadline.Sub(e.r.Now()), func(ctx context.Context) (bool, error) {
		if !e.r.Now().Before(deadline) {
			return false, fmt.Errorf("%w: person deadline exhausted before a stable pane", ErrMissing)
		}
		observation++
		draw := fmt.Sprintf("person-%d-draw-%d", step, observation)
		var err error
		boundary, pane, digest, err = e.readPersonPane(ctx, c, campaign, i, step, draw)
		if err != nil {
			return false, err
		}
		if digest == "" {
			previous, since = "", time.Time{}
			return false, nil
		}
		if digest != previous {
			previous, since = digest, pane.Ended
		}
		return !pane.Ended.Before(since.Add(personStable)), nil
	})
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		err = fmt.Errorf("%w: stable person pane unavailable: %v", ErrMissing, err)
	}
	return boundary, pane, digest, err
}

// readPersonPane retains each draw separately. A blank or not-yet-bound pane
// has an empty digest and never grants answer authority.
func (e *exercise) readPersonPane(ctx context.Context, c *Case, campaign Campaign, i Identity, step int, draw string) (Capture, runner.Command, string, error) {
	var boundary Capture
	var pane runner.Command
	snapshot, err := e.personCurrent(ctx, c, campaign, i, step)
	if err != nil {
		return boundary, pane, "", err
	}
	row := snapshot.Tables["spawns"][0]
	if runner.Number(row, "pane_pid") <= 0 || runner.Text(row, "pane_starttime") == "" {
		return boundary, pane, "", nil
	}
	boundary = e.collect(ctx, campaign, i, draw, c.Start.Started)
	if len(boundary.Errors) != 0 || boundary.Record == nil || !boundary.Record.Watched || boundary.Marker != nil || boundary.Ready || boundary.Identity.State != "pending" {
		return boundary, pane, "", nil
	}
	var raw []byte
	pane, raw, err = e.r.AD(ctx, "person-observe", "read-pane", "--instance-id", i.Instance, "--n-lines", "80")
	if err != nil {
		return boundary, pane, "", err
	}
	var view struct {
		Pane   string `json:"pane"`
		Digest string `json:"pane_sha256"`
	}
	if json.Unmarshal(raw, &view) != nil || view.Digest != runner.Digest([]byte(view.Pane)) {
		return boundary, pane, "", errors.New("person observation lacks its actual pane digest")
	}
	if strings.TrimSpace(view.Pane) == "" {
		return boundary, pane, "", nil
	}
	if _, err = e.personCurrent(ctx, c, campaign, i, step); err != nil {
		return boundary, pane, "", err
	}
	return boundary, pane, view.Digest, nil
}

func personVersionBase(attempt string, step, republish int) string {
	base := fmt.Sprintf("person-%s-%d", attempt, step)
	if republish > 0 {
		base += fmt.Sprintf("-r%d", republish)
	}
	return base
}

// writePersonJSON exposes a complete, synced file without replacing a winner.
// Unlike setup records, person requests and answers have concurrent readers.
func writePersonJSON(path string, value any) error {
	return writePersonJSONUsing(path, value, nil)
}

// writePersonJSONUsing offers a causal barrier after close and before publish.
// Production and tests retain the real temp write, sync and no-clobber link.
func writePersonJSONUsing(path string, value any, beforePublish func(string) error) (err error) {
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".person-*.json")
	if err != nil {
		return err
	}
	defer func() {
		if removeErr := os.Remove(f.Name()); removeErr != nil {
			err = errors.Join(err, removeErr)
		}
	}()
	_, writeErr := f.Write(append(raw, '\n'))
	if err = errors.Join(writeErr, f.Sync(), f.Close()); err != nil {
		return err
	}
	if beforePublish != nil {
		if err = beforePublish(f.Name()); err != nil {
			return err
		}
	}
	if err = os.Link(f.Name(), path); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}

// publishPerson retains an immutable version before exposing the latest request.
// Answers use versioned names, so an old answer cannot block or answer a re-read.
func (e *exercise) publishPerson(request PersonStep) error {
	if !e.r.Now().Before(request.Deadline) {
		return fmt.Errorf("%w: person deadline exhausted before publication", ErrMissing)
	}
	ref := "raw/" + personVersionBase(request.Attempt, request.Step, request.Republish) + "-request.json"
	if err := e.r.Evidence.JSON(ref, request); err != nil {
		return err
	}
	path := filepath.Join(e.c.Root, personVersionBase(request.Attempt, request.Step, 0)+"-request.json")
	if request.Republish == 0 {
		return writePersonJSONUsing(path, request, e.personBeforePublish)
	}
	var previous PersonStep
	if err := readJSON(e.c.Root, filepath.Base(path), &previous); err != nil {
		return err
	}
	if previous.Republish+1 != request.Republish || previous.Step != request.Step || previous.Campaign != request.Campaign || previous.Attempt != request.Attempt || !previous.Identity.SameStart(request.Identity) || !previous.Deadline.Equal(request.Deadline) {
		return errors.New("person publication lost its previous owned request")
	}
	raw, err := json.MarshalIndent(request, "", "  ")
	if err != nil {
		return err
	}
	return atomicReplace(path, append(raw, '\n'))
}

// checkPersonRequest validates new publications against their immutable receipt.
// Earlier captures have neither a revision nor a draw ref and retain their rules.
func checkPersonRequest(l Loaded, person PersonStep) error {
	if person.DrawRef == "" && person.Republish == 0 {
		return nil
	}
	raw, err := l.read("raw/" + personVersionBase(person.Attempt, person.Step, person.Republish) + "-request.json")
	if err != nil {
		return err
	}
	var request PersonStep
	if json.Unmarshal(raw, &request) != nil || request.DrawRef != request.Before.IdentityRef || request.Action != "" || request.Text != "" || !request.ActionAt.IsZero() || !reflect.DeepEqual(request.Send, runner.Command{}) {
		return errors.New("person publication differs from its retained draw")
	}
	at := person.ActionAt
	if at.IsZero() {
		return ErrMissing
	}
	if at.Before(person.Pane.Ended) || at.After(person.Deadline) {
		return errors.New("person action is outside its observed handoff")
	}
	raw, err = l.read("raw/" + personVersionBase(person.Attempt, person.Step, person.Republish) + "-answer.json")
	if err != nil {
		return err
	}
	var answer PersonStep
	selection := person
	selection.Send = runner.Command{}
	if json.Unmarshal(raw, &answer) != nil || !reflect.DeepEqual(answer, selection) {
		return errors.New("person action differs from its retained selection")
	}
	return validatePerson(request, person, at)
}

// checkPersonReobserves keeps re-reads separate from the two input selections.
// Every revision is attributable to a no-input action on the preceding request.
func checkPersonReobserves(l Loaded, c Case) error {
	var problems []error
	var counts [2]int
	var previous [2]PersonStep
	lastStep := 0
	for _, person := range c.Startup.Reobserves {
		if person.Step < 0 || person.Step > 1 {
			problems = append(problems, errors.New("re-observation changed the logical person step"))
			continue
		}
		n := person.Step
		if n < lastStep || person.Republish != counts[n] || counts[n] >= personReobserveLimit || person.Action != "observe-again" || person.Text != "" || !reflect.DeepEqual(person.Send, runner.Command{}) {
			problems = append(problems, errors.New("re-observation carries input or an invalid revision chain"))
		}
		problems = append(problems, checkPersonRequest(l, person), checkCommandEvidence(l, person.Pane), checkCaptureEvidence(l, person.Before), noSubmittedInput(l, c, person.Before))
		if person.DrawRef == "" || person.DrawRef != person.Before.IdentityRef || person.ActionAt.IsZero() {
			problems = append(problems, ErrMissing)
		}
		if err := errors.Join(checkCaptureBinding(l, c.After), checkCaptureBinding(l, person.Before)); err != nil {
			problems = append(problems, err)
		} else if !person.Identity.SameStart(c.After.Identity) || !person.Before.Identity.SameStart(person.Identity) || person.Before.Identity.State != "pending" || person.Before.Marker != nil || person.Before.Ready {
			problems = append(problems, errors.New("re-observation lost its pending/no-marker Start"))
		}
		raw, err := l.read(person.Pane.Stdout)
		problems = append(problems, err)
		var view struct {
			Pane   string `json:"pane"`
			Digest string `json:"pane_sha256"`
		}
		if err == nil && (json.Unmarshal(raw, &view) != nil || runner.Digest([]byte(view.Pane)) != person.Digest || view.Digest != person.Digest) {
			problems = append(problems, errors.New("re-observation differs from its actual pane"))
		} else if err == nil && strings.TrimSpace(view.Pane) == "" {
			problems = append(problems, ErrMissing)
		}
		if n == 1 && (len(c.Startup.People) == 0 || person.Pane.Started.Before(c.Startup.People[0].Send.Ended)) {
			problems = append(problems, errors.New("hook re-observation preceded the folder answer"))
		}
		if counts[n] > 0 {
			problems = append(problems, checkPersonRevision(previous[n], person))
		}
		previous[n], lastStep = person, n
		counts[n]++
	}
	for n, person := range c.Startup.People {
		if n >= len(counts) {
			problems = append(problems, errors.New("too many person input selections"))
			break
		}
		problems = append(problems, checkPersonRequest(l, person))
		if person.Republish != counts[n] {
			problems = append(problems, errors.New("person answer skipped or replayed a publication"))
		}
		if counts[n] > 0 {
			problems = append(problems, checkPersonRevision(previous[n], person))
		}
	}
	return errors.Join(problems...)
}

func checkPersonRevision(previous, current PersonStep) error {
	if !current.Deadline.Equal(previous.Deadline) || current.Pane.Started.Before(previous.ActionAt) || current.Pane.Stdout == previous.Pane.Stdout || current.DrawRef == previous.DrawRef {
		return errors.New("person re-publication reused its old draw or extended its deadline")
	}
	return nil
}

// checkPersonInputCommands admits only the recorded selections and later pause.
// A re-observation never supplies a send command or permits input before trust.
func checkPersonInputCommands(l Loaded, c Case, events []TrailEvent) error {
	allowed := map[string]bool{}
	for _, person := range c.Startup.People {
		allowed[person.Send.Stdout] = true
	}
	for _, command := range l.Commands {
		if len(command.Argv) > 1 && command.Argv[1] == "send-keys" && argValue(command.Argv, "--instance-id") == c.After.Identity.Instance && !allowed[command.Stdout] {
			return errors.New("unrecorded person input, including during re-observation")
		}
	}
	for _, event := range events {
		if event.Event != "ad.send_keys.called" || event.Instance != c.After.Identity.Instance {
			continue
		}
		if len(c.Startup.People) == 0 || event.Time.Before(c.Startup.People[0].Send.Started.Add(-time.Millisecond)) {
			return errors.New("pre-trust Start received input before the person answered")
		}
		authorized := false
		for _, person := range c.Startup.People {
			authorized = authorized || event.PID == person.Send.PID && !event.Time.Before(person.Send.Started.Add(-time.Millisecond)) && !event.Time.After(person.Send.Ended)
		}
		authorized = authorized || event.PID == c.Pause.PID && !event.Time.Before(c.Pause.Started.Add(-time.Millisecond)) && !event.Time.After(c.Pause.Ended)
		if !authorized {
			return errors.New("person input has no recorded answer or pause command")
		}
	}
	return nil
}

// removeOwnedTrust removes only the fresh fixture's exact trusted project entry.
// All unrelated configuration bytes remain untouched; an unfamiliar encoding or
// another setting under that entry fails closed instead of rewriting the file.
func removeOwnedTrust(c Campaign, cwd string) error {
	return removeOwnedTrustUsing(c, cwd, readNoFollow)
}

// removeOwnedTrustUsing lets caller tests change their temporary file between
// real reads. The transform, comparison and atomic replacement remain shared.
func removeOwnedTrustUsing(c Campaign, cwd string, read func(string, int64) ([]byte, error)) error {
	if filepath.Dir(cwd) != c.Root || !strings.HasPrefix(filepath.Base(cwd), "untrusted-") {
		return errors.New("trust cleanup requires the owned startup folder")
	}
	path := filepath.Join(c.CodexHome, "config.toml")
	raw, err := read(path, 1<<20)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	out, err := withoutOwnedTrust(raw, cwd)
	if err != nil || bytes.Equal(raw, out) {
		return err
	}
	current, err := read(path, 1<<20)
	if err != nil || !bytes.Equal(current, raw) {
		return errors.Join(err, errors.New("Codex config changed during owned trust cleanup"))
	}
	return atomicReplace(path, out)
}

func withoutOwnedTrust(raw []byte, cwd string) ([]byte, error) {
	var before map[string]any
	if _, err := toml.Decode(string(raw), &before); err != nil {
		return nil, err
	}
	projects, _ := before["projects"].(map[string]any)
	value, exists := projects[cwd]
	if !exists {
		return raw, nil
	}
	entry, ok := value.(map[string]any)
	if !ok || len(entry) != 1 || entry["trust_level"] != "trusted" {
		return nil, errors.New("owned trust entry contains unexpected settings; retained")
	}
	lines := bytes.SplitAfter(raw, []byte{'\n'})
	start, end := -1, len(lines)
	headers := []string{"[projects." + strconv.Quote(cwd) + "]", "[projects.'" + cwd + "']"}
	for n, line := range lines {
		text := strings.TrimSpace(string(line))
		if start >= 0 && strings.HasPrefix(text, "[") {
			end = n
			break
		}
		for _, header := range headers {
			if strings.HasPrefix(text, header) {
				tail := strings.TrimSpace(strings.TrimPrefix(text, header))
				if tail == "" || strings.HasPrefix(tail, "#") {
					start = n
				}
			}
		}
	}
	if start < 0 {
		return nil, errors.New("owned trust entry has an unfamiliar table encoding; retained")
	}
	var kept [][]byte
	for n, line := range lines {
		if n == start {
			continue
		}
		text := strings.TrimSpace(string(line))
		if n > start && n < end && text != "" && !strings.HasPrefix(text, "#") {
			continue
		}
		kept = append(kept, line)
	}
	out := bytes.Join(kept, nil)
	delete(projects, cwd)
	if len(projects) == 0 {
		delete(before, "projects")
	}
	var after map[string]any
	if _, err := toml.Decode(string(out), &after); err != nil {
		return nil, err
	}
	if p, ok := after["projects"].(map[string]any); ok && len(p) == 0 {
		delete(after, "projects")
	}
	if !reflect.DeepEqual(before, after) {
		return nil, errors.New("trust cleanup would change unrelated config; retained")
	}
	return out, nil
}

// checkPersonOutcome keeps a missing fixture distinct from a product failure:
// no trust question was exercised, so waiting without an answer is incomplete.
func checkPersonOutcome(l Loaded, c Case) error {
	if c.ID != "pre-trust-off" || c.Startup == nil || c.Startup.PersonOutcome != "trust-screen-not-shown" || len(c.Startup.People) != 0 {
		return errors.New("invalid startup person outcome")
	}
	if err := checkCaptureBinding(l, c.After); err != nil {
		return err
	}
	raw, err := l.read(c.Startup.PersonOutcomeRef)
	if err != nil {
		return err
	}
	var snapshot runner.Snapshot
	if json.Unmarshal(raw, &snapshot) != nil || snapshot.StoreID != l.Bundle.Campaign.Store || snapshot.InstanceID != c.After.Identity.Instance || len(snapshot.Tables["spawns"]) != 1 {
		return errors.New("trust-screen outcome lacks its retained waiting identity")
	}
	identity := identityFrom(snapshot.StoreID, snapshot)
	if identity.State != "waiting" || !identity.SameStart(c.After.Identity) {
		return errors.New("trust-screen outcome contradicts the observed Start/state")
	}
	return fmt.Errorf("%w: trust-screen-not-shown: required folder-trust question was not exercised", ErrMissing)
}
