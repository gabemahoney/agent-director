package qualification

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/gabemahoney/agent-director/test/claude-live/runner"
	"github.com/gabemahoney/agent-director/test/claude-live/signals"
)

const deliveryManagedDirectory = "/etc/claude-code/managed-settings.d"

// These are permission-only projections, not an effective-policy export.
// The behavioral refusal is required even when every local source is clear.
type DeliveryPermissionSource struct {
	Path        string          `json:"path"`
	State       string          `json:"state"` // absent, present, or unreadable
	Permissions json.RawMessage `json:"permissions,omitempty"`
}

// The latest parent user turn carries the session's observed permission mode.
// Keep its identity so sealed analysis can verify the pre-input observation.
type DeliverySessionPermission struct {
	Mode string    `json:"mode"`
	Turn string    `json:"turn"`
	At   time.Time `json:"at"`
}

type DeliveryLocalGuard struct {
	Home         string                     `json:"home"`
	Owner        runner.Owned               `json:"owner"`
	Sources      []DeliveryPermissionSource `json:"sources"`
	ManagedState string                     `json:"managed_directory_state"`
	ManagedFiles []string                   `json:"managed_files"`
	Inline       json.RawMessage            `json:"inline_permissions"`
	Native       map[string][]string        `json:"native_permissions"`
	SessionMode  DeliverySessionPermission  `json:"session_permission_mode"`
	Issue        string                     `json:"issue,omitempty"`
}

func deliverySessionPermission(tr signals.Transcript, session string, before time.Time) (DeliverySessionPermission, error) {
	var latest DeliverySessionPermission
	for _, row := range tr.Rows {
		if row.Sidechain || row.Type != "user" || row.SessionID != session || row.Timestamp.After(before) {
			continue
		}
		texts, err := signals.Texts(row.Message)
		if err != nil {
			return latest, absent("session permission turn content unavailable")
		}
		if len(texts) == 0 {
			continue // Tool results are user rows, but do not carry turn mode.
		}
		if row.Timestamp.IsZero() || row.UUID == "" {
			return latest, absent("session permission turn identity unavailable")
		}
		if !row.Timestamp.Before(latest.At) {
			// Do not skip a latest turn with missing mode and trust an older one.
			latest = DeliverySessionPermission{Mode: row.PermissionMode, Turn: row.UUID, At: row.Timestamp}
		}
	}
	return latest, nil
}

func deliveryLocalPaths(home, cwd string) []string {
	paths := []string{filepath.Join(home, ".claude/settings.json"), filepath.Join(home, ".claude/remote-settings.json"), "/etc/claude-code/managed-settings.json"}
	// Project settings may be inherited from an ancestor of the isolated cwd.
	for dir := cwd; ; dir = filepath.Dir(dir) {
		paths = append(paths, filepath.Join(dir, ".claude/settings.json"), filepath.Join(dir, ".claude/settings.local.json"))
		if dir == filepath.Dir(dir) {
			break
		}
	}
	slices.Sort(paths)
	return slices.Compact(paths)
}

func deliveryPermissionProjection(data []byte) (json.RawMessage, error) {
	var settings map[string]json.RawMessage
	if json.Unmarshal(data, &settings) != nil || settings == nil {
		return nil, absent("settings are not a JSON object")
	}
	p := settings["permissions"]
	if len(p) == 0 {
		p = json.RawMessage("{}")
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(p, &object) != nil || object == nil {
		return nil, absent("permissions are not a JSON object")
	}
	return p, nil
}

func deliveryLocalSource(path string) DeliveryPermissionSource {
	s := DeliveryPermissionSource{Path: path, State: "unreadable"}
	data, err := runner.Read("/", strings.TrimPrefix(path, "/"))
	if os.IsNotExist(err) {
		s.State = "absent"
		return s
	}
	if err != nil {
		return s
	}
	s.Permissions, err = deliveryPermissionProjection(data)
	if err == nil {
		s.State = "present"
	}
	return s
}

func (e *Exercise) deliveryLocal(ctx context.Context, iid, label, addedRule string) (DeliveryLocalGuard, error) {
	g := DeliveryLocalGuard{Home: e.Run.Home, Native: map[string][]string{}}
	if err := ctx.Err(); err != nil {
		return g, err
	}
	o, err := e.owner(iid)
	if err != nil {
		return g, err
	}
	g.Owner = o
	start := e.Run.Now().UTC()
	paths := deliveryLocalPaths(g.Home, o.CWD)
	dir, dirErr := runner.Confined("/", strings.TrimPrefix(deliveryManagedDirectory, "/"))
	if dirErr == nil {
		entries, readErr := os.ReadDir(dir)
		dirErr = readErr
		if readErr == nil {
			g.ManagedState = "present"
			for _, entry := range entries {
				if strings.HasSuffix(entry.Name(), ".json") {
					g.ManagedFiles = append(g.ManagedFiles, entry.Name())
					paths = append(paths, filepath.Join(dir, entry.Name()))
				}
			}
		}
	}
	if os.IsNotExist(dirErr) {
		g.ManagedState = "absent"
	} else if dirErr != nil {
		g.ManagedState = "unreadable"
	}
	for _, path := range paths {
		g.Sources = append(g.Sources, deliveryLocalSource(path))
	}
	args, err := deliveryPermissionArgs(o)
	if err != nil {
		g.Issue = "owned process permission arguments unavailable"
	} else {
		// Only known permission options are retained. Values of prompts, env,
		// hooks and unrelated settings must never enter this projection.
		for i := 0; i < len(args); i++ {
			key, value, equal := strings.Cut(args[i], "=")
			if key == "--dangerously-skip-permissions" || key == "--allow-dangerously-skip-permissions" {
				g.Native[key] = append(g.Native[key], "true")
				continue
			}
			if !slices.Contains([]string{"--settings", "--allowedTools", "--allowed-tools", "--permission-mode", "--inherit-permission-mode", "--add-dir", "--managed-settings", "--project-config-root", "--permission-prompt-tool", "--permission-prompts"}, key) {
				continue
			}
			if !equal {
				if i+1 == len(args) {
					g.Issue = "permission option lacks a value"
					break
				}
				i++
				value = args[i]
			}
			if key == "--settings" {
				if g.Inline != nil {
					g.Issue = "multiple inline settings inputs"
					continue
				}
				g.Inline, err = deliveryPermissionProjection([]byte(value))
				if err != nil {
					g.Issue = "inline settings unavailable or unsupported"
				}
			} else {
				// Modes and tool allowlists are bounded public policy inputs;
				// unsupported overrides need no potentially private value.
				if key != "--allowedTools" && key != "--allowed-tools" && key != "--permission-mode" {
					value = "unsupported"
				}
				g.Native[key] = append(g.Native[key], value)
				if (key == "--allowedTools" || key == "--allowed-tools") && !equal {
					for i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
						i++
						g.Native[key] = append(g.Native[key], args[i])
					}
				}
			}
		}
	}
	data, err := e.Run.ReadTranscript(o)
	if err != nil {
		g.Issue = "session permission transcript unavailable"
	} else if tr, er := signals.ParseSessionTranscript(data, o.SessionID); er != nil {
		g.Issue = "session permission transcript invalid"
	} else if g.SessionMode, er = deliverySessionPermission(tr, o.SessionID, start); er != nil {
		g.Issue = er.Error()
	}
	if gone, er := runner.ProcessGone(o.PID, o.ProcessStart); er != nil || gone {
		g.Issue = "permission owner exited during local scan"
	}
	data, err = json.Marshal(g)
	if err != nil {
		return g, err
	}
	e.Observations = append(e.Observations, Observation{Case: label, Instance: iid, Kind: "delivery-switch-local", Started: start, Ended: e.Run.Now().UTC(), Data: string(data)})
	return g, deliveryLocalValid(g, addedRule)
}

// Reject every Read-type allow, regardless of its path scope, and every
// additional directory. This is deliberately not a permission-rule matcher.
func deliveryReadAllow(rule string) bool {
	tool, _, _ := strings.Cut(strings.TrimSpace(rule), "(")
	return tool == "" || strings.EqualFold(tool, "Read") || strings.ContainsAny(tool, "*?[], \t\r\n")
}

func deliveryRestrictivePermissions(raw json.RawMessage, addedRule string) error {
	var p map[string]json.RawMessage
	if json.Unmarshal(raw, &p) != nil || p == nil {
		return absent("local permission projection missing/invalid")
	}
	var allow, directories []string
	var mode string
	if v, ok := p["allow"]; ok && json.Unmarshal(v, &allow) != nil {
		return absent("invalid local allow list")
	}
	if v, ok := p["additionalDirectories"]; ok && json.Unmarshal(v, &directories) != nil {
		return absent("invalid additional directories")
	}
	if v, ok := p["defaultMode"]; ok && json.Unmarshal(v, &mode) != nil {
		return absent("invalid permission mode")
	}
	if len(directories) != 0 || (mode != "" && mode != "default") {
		return absent("local directory grant or non-default permission mode; no refusal request authorized")
	}
	added := 0
	for _, rule := range allow {
		if addedRule != "" && rule == addedRule {
			added++
			continue
		}
		if deliveryReadAllow(rule) {
			return absent("local Read-type allow; no refusal request authorized")
		}
	}
	if addedRule != "" && added != 1 {
		return absent("resumed inline permissions lack the single exact new rule")
	}
	return nil
}

func deliveryLocalValid(g DeliveryLocalGuard, addedRule string) error {
	if g.Issue != "" {
		return absent("local permission scan incomplete: %s", g.Issue)
	}
	if g.SessionMode.Mode != "default" || g.SessionMode.Turn == "" || g.SessionMode.At.IsZero() {
		return absent("session permission mode is missing or not default; no memory request authorized")
	}
	if !filepath.IsAbs(g.Home) || filepath.Clean(g.Home) != g.Home || !filepath.IsAbs(g.Owner.CWD) || g.Owner.CWD != filepath.Clean(g.Owner.CWD) || !strings.HasPrefix(g.Owner.Transcript, filepath.Join(g.Home, ".claude/projects")+"/") {
		return absent("local scan lacks the owned test HOME/cwd identity")
	}
	paths := deliveryLocalPaths(g.Home, g.Owner.CWD)
	if g.ManagedState != "present" && g.ManagedState != "absent" || g.ManagedState == "absent" && len(g.ManagedFiles) != 0 {
		return absent("managed settings directory was not inspected")
	}
	for _, name := range g.ManagedFiles {
		if name != filepath.Base(name) || !strings.HasSuffix(name, ".json") {
			return absent("invalid managed settings source")
		}
		paths = append(paths, filepath.Join(deliveryManagedDirectory, name))
	}
	seen := map[string]bool{}
	for _, s := range g.Sources {
		if seen[s.Path] || !slices.Contains(paths, s.Path) {
			return absent("duplicate or unexpected local settings source")
		}
		seen[s.Path] = true
		if s.State == "absent" && len(s.Permissions) == 0 {
			continue
		}
		if s.State != "present" {
			return absent("local settings source cannot be read: %s", s.Path)
		}
		if err := deliveryRestrictivePermissions(s.Permissions, ""); err != nil {
			return err
		}
	}
	if len(seen) != len(paths) {
		return absent("required local settings source missing")
	}
	if g.Native == nil {
		return absent("native permission options not inspected")
	}
	if !slices.Equal(g.Native["--permission-mode"], []string{"default"}) {
		return absent("owned launch lacks one explicit default permission mode")
	}
	for key, values := range g.Native {
		if len(values) == 0 {
			return absent("native permission option lacks its observed value")
		}
		for _, value := range values {
			switch key {
			case "--allowedTools", "--allowed-tools":
				for _, rule := range strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == ' ' }) {
					if deliveryReadAllow(rule) {
						return absent("native Read-type allow")
					}
				}
			case "--permission-mode":
				if value != "default" {
					return absent("native permission mode is not default")
				}
			default:
				return absent("unsupported or permissive native permission option: %s", key)
			}
		}
	}
	return deliveryRestrictivePermissions(g.Inline, addedRule)
}

func deliveryLocalCheck(c Capture, p DeliverySwitchMemory) runner.Result {
	var guards []DeliveryLocalGuard
	var errs []error
	for i, label := range []string{"DS-memory-local-before", "DS-memory-local-after"} {
		if deliveryObservationCount(c, label, "delivery-switch-local") != 1 {
			errs = append(errs, absent("local permission scan missing or duplicated: %s", label))
		}
		ob, ok := c.observation(label, "delivery-switch-local")
		var g DeliveryLocalGuard
		if !ok || json.Unmarshal([]byte(ob.Data), &g) != nil {
			errs = append(errs, absent("required local permission scan missing: %s", label))
			continue
		}
		id, rule, inline := "DS5", "", p.Before
		if i == 1 {
			id, rule, inline = "DS6", p.Rule, p.After
		}
		x, inputOK := c.caseByID(id)
		o, ownerOK := c.ownerDuring(ob.Instance, ob.Started, ob.Ended)
		if !inputOK || !ownerOK || x.InstanceID != ob.Instance || !ob.Ended.Before(x.Started) || g.Owner.InstanceID != o.Owner.InstanceID || g.Owner.LaunchToken != o.Owner.LaunchToken || g.Owner.SessionID != o.Owner.SessionID || g.Owner.PID != o.Owner.PID || g.Owner.ProcessStart != o.Owner.ProcessStart || g.Owner.CWD != o.Owner.CWD || g.Owner.Transcript != o.Owner.Transcript {
			errs = append(errs, absent("local scan is not bound before its owned memory input"))
		}
		if !reflect.DeepEqual(g.Inline, inline) {
			errs = append(errs, absent("local inline projection differs from memory evidence"))
		}
		mode, err := deliverySessionPermission(o.Transcript, o.Owner.SessionID, ob.Started)
		if err != nil || o.TranscriptError != nil || !reflect.DeepEqual(g.SessionMode, mode) {
			errs = append(errs, absent("local session permission mode differs from the pre-input transcript"))
		}
		errs = append(errs, deliveryLocalValid(g, rule))
		guards = append(guards, g)
	}
	if len(guards) == 2 {
		errs = append(errs, deliveryLocalUnchanged(guards[0], guards[1]))
	}
	return deliveryJudgment("memory-local-guard", deliveryErrors(errs...), guards, "raw/qualification-observations.json")
}

func deliveryLocalUnchanged(before, after DeliveryLocalGuard) error {
	if !reflect.DeepEqual(before.Sources, after.Sources) || !reflect.DeepEqual(before.Native, after.Native) || before.Home != after.Home || before.ManagedState != after.ManagedState || !slices.Equal(before.ManagedFiles, after.ManagedFiles) {
		return absent("inherited local permission inputs changed across resume")
	}
	return nil
}
