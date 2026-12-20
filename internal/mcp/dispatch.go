package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/gabemahoney/agent-director/internal/oldnames"
	api "github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/manifest"
)

// LiveDispatcher routes MCP tool calls to pkg/api.Client methods.
// One instance per MCP server process; the Client is opened once at
// startup per SRD §3.3.
type LiveDispatcher struct {
	client *api.Client
}

// NewLiveDispatcher constructs the dispatcher with the supplied Client.
// The caller (cmd/-side) opens the Client; this type is a thin facade
// that owns the tool-name → Client method map.
func NewLiveDispatcher(client *api.Client) *LiveDispatcher {
	return &LiveDispatcher{client: client}
}

// Call routes one tool call. The tool name comes in as the MCP form
// (underscores); we convert to the verb form (hyphens) before
// dispatching to the Client.
//
// Every exposed tool first checks the top-level keys of its arguments
// against its verb's manifest params (checkParamNames): any other key is
// refused with ErrInvalidFlags before anything is decoded or run (b.c4u).
// Each tool then decodes the arguments into its typed params struct
// (decodeParams): every manifest param has a typed field tagged with its
// manifest name (b.7or), so a wrong-typed value is refused with
// ErrInvalidFlags naming the param and its expected type, and nothing runs
// (b.ewa).
func (d *LiveDispatcher) Call(ctx context.Context, toolName string, args json.RawMessage) (any, error) {
	verbName := VerbNameFromTool(toolName)
	client := d.client.WithOperationalContext(ctx, "mcp", verbName)
	if args == nil || len(args) == 0 {
		args = json.RawMessage("{}")
	}
	v, inManifest := manifest.Lookup(verbName)
	if inManifest && ExposedVerb(verbName) {
		if err := checkParamNames(v, args); err != nil {
			return nil, err
		}
		if err := refuseNullBusySendOptions(v, args); err != nil {
			return nil, err
		}
	}

	switch verbName {
	case "help":
		out := make([]api.VerbSummary, 0, len(manifest.Verbs))
		for _, v := range manifest.Verbs {
			out = append(out, api.VerbSummary{
				Name:        v.Name,
				Description: v.Description,
			})
		}
		return map[string]any{"verbs": out}, nil

	case "version":
		return client.Version()

	case "spawn":
		if err := validateRawNotes(v, args); err != nil {
			return nil, err
		}
		// Field names match what the manifest publishes via tools/list
		// (and what docs/mcp-reference.md advertises). Labels arrive as
		// a []string of "k=v" entries; permissions arrive as three
		// independent allow/deny/ask arrays, not a nested object.
		// tmux_session_name is a pointer so a present key is supplied,
		// even when empty (ErrTmuxSessionNameEmpty), while an absent or
		// null one is not, as with the CLI's --tmux-session-name. An
		// absent or null idle_screen_timeout_seconds is no override, as 0
		// is; Spawn refuses an out-of-range one.
		var raw struct {
			CWD                      string            `json:"cwd"`
			Template                 string            `json:"template"`
			Agent                    string            `json:"agent"`
			InstanceID               string            `json:"instance_id"`
			Label                    []string          `json:"label"`
			Notes                    string            `json:"notes"`
			Allow                    []string          `json:"allow"`
			Deny                     []string          `json:"deny"`
			Ask                      []string          `json:"ask"`
			RelayMode                string            `json:"relay_mode"`
			ExtraEnv                 map[string]string `json:"extra_env"`
			AgentArgs                []string          `json:"agent_args"`
			NoPreTrust               bool              `json:"no_pre_trust"`
			TmuxSessionName          *string           `json:"tmux_session_name"`
			ReuseFinished            bool              `json:"reuse_finished"`
			IdleScreenTimeoutSeconds int               `json:"idle_screen_timeout_seconds"`
			Delivery                 *string           `json:"delivery"`
			SendMode                 *string           `json:"send_mode"`
			ConfirmedDelivery        *bool             `json:"confirmed_delivery"`
			ConfirmFromTranscripts   *bool             `json:"confirm_from_transcripts"`
		}
		if err := decodeParams(v, args, &raw); err != nil {
			return nil, err
		}
		labels, err := labelMap(v, raw.Label)
		if err != nil {
			return nil, err
		}
		p := api.SpawnParams{
			CWD:                 raw.CWD,
			Template:            raw.Template,
			Agent:               raw.Agent,
			InstanceID:          raw.InstanceID,
			ExtraEnv:            raw.ExtraEnv,
			AgentDirectorLabels: labels,
			Notes:               raw.Notes,
			AgentArgs:           raw.AgentArgs,
			RelayMode:           raw.RelayMode,
			NoPreTrust:          raw.NoPreTrust,
			ReuseFinished:       raw.ReuseFinished,

			IdleScreenTimeoutSeconds: raw.IdleScreenTimeoutSeconds,

			Delivery:               raw.Delivery,
			SendMode:               raw.SendMode,
			ConfirmedDelivery:      raw.ConfirmedDelivery,
			ConfirmFromTranscripts: raw.ConfirmFromTranscripts,
		}
		if raw.TmuxSessionName != nil {
			p.TmuxSessionName = *raw.TmuxSessionName
			p.TmuxSessionNameSupplied = true
		}
		if len(raw.Allow) > 0 || len(raw.Deny) > 0 || len(raw.Ask) > 0 {
			p.Permissions = &api.Permissions{
				Allow: raw.Allow,
				Deny:  raw.Deny,
				Ask:   raw.Ask,
			}
		}
		return client.Spawn(p)

	case "status":
		var p struct {
			InstanceID string `json:"instance_id"`
		}
		if err := decodeParams(v, args, &p); err != nil {
			return nil, err
		}
		return client.Status(p.InstanceID)

	case "get":
		var p struct {
			InstanceID string `json:"instance_id"`
		}
		if err := decodeParams(v, args, &p); err != nil {
			return nil, err
		}
		return client.Get(p.InstanceID)

	case "get-many":
		var p struct {
			InstanceIDs []string `json:"instance_ids"`
		}
		if err := decodeParams(v, args, &p); err != nil {
			return nil, err
		}
		return client.GetMany(p.InstanceIDs)

	case "list-subagents":
		var p struct {
			InstanceID string `json:"instance_id"`
		}
		if err := decodeParams(v, args, &p); err != nil {
			return nil, err
		}
		return client.ListSubagents(p.InstanceID)

	case "send-keys":
		var p api.SendKeysParams
		if err := decodeParams(v, args, &p); err != nil {
			return nil, err
		}
		// A raw-key parameter present even at its zero value, or null,
		// counts as supplied, which a Covered Agent's send refuses; so does
		// a present delivery_request_id, empty or null. encoding/json has
		// replaced invalid UTF-8 and unpaired surrogate escapes with U+FFFD,
		// so the raw values say which strings a Covered Agent's send must
		// refuse instead of storing the replacement (MalformedUTF8).
		var keys map[string]json.RawMessage
		if err := json.Unmarshal(args, &keys); err != nil {
			return nil, paramDecodeError(v, err)
		}
		for _, name := range []string{"no_enter", "key", "expect_pane_sha256", "n_lines", "request_token", "as"} {
			if _, present := keys[name]; present {
				p.RawKeysSupplied = append(p.RawKeysSupplied, name)
			}
		}
		_, p.DeliveryRequestIDSupplied = keys["delivery_request_id"]
		for _, name := range []string{"text", "delivery_request_id"} {
			if raw, present := keys[name]; present && !jsonStringValid(raw) {
				p.MalformedUTF8 = append(p.MalformedUTF8, name)
			}
		}
		return client.SendKeysContext(ctx, p)

	case "force-delivery":
		var p api.ForceDeliveryParams
		if err := decodeParams(v, args, &p); err != nil {
			return nil, err
		}
		return client.ForceDelivery(p)

	case "get-force":
		var p api.GetForceParams
		if err := decodeParams(v, args, &p); err != nil {
			return nil, err
		}
		return client.GetForce(p)

	case "get-delivery":
		var p api.GetDeliveryParams
		if err := decodeParams(v, args, &p); err != nil {
			return nil, err
		}
		var keys map[string]json.RawMessage
		if err := json.Unmarshal(args, &keys); err != nil {
			return nil, paramDecodeError(v, err)
		}
		p.MalformedUTF8 = !jsonStringValid(keys["delivery_request_id"])
		return client.GetDelivery(p)

	case "read-pane":
		var p api.ReadPaneParams
		if err := decodeParams(v, args, &p); err != nil {
			return nil, err
		}
		return client.ReadPane(p)

	case "kill":
		var p api.KillParams
		if err := decodeParams(v, args, &p); err != nil {
			return nil, err
		}
		// The MCP caller gets kill's result or named error through the envelope;
		// kill has no verb logger (SR-6.3). Store diagnostics are independent.
		return client.Kill(p)

	case "pause":
		var p api.PauseParams
		if err := decodeParams(v, args, &p); err != nil {
			return nil, err
		}
		return client.Pause(ctx, p)

	case "resume":
		var p api.ResumeParams
		if err := decodeParams(v, args, &p); err != nil {
			return nil, err
		}
		return client.Resume(p)

	case "list":
		var raw struct {
			State           []string `json:"state"`
			Label           []string `json:"label"`
			Parent          string   `json:"parent"`
			Cwd             string   `json:"cwd"`
			TmuxSessionName string   `json:"tmux_session_name"`
			Limit           int      `json:"limit"`
		}
		if err := decodeParams(v, args, &raw); err != nil {
			return nil, err
		}
		return client.List(api.ListParams{
			State:           raw.State,
			Labels:          raw.Label,
			Parent:          raw.Parent,
			Cwd:             raw.Cwd,
			TmuxSessionName: raw.TmuxSessionName,
			Limit:           raw.Limit,
		})

	case "make-template":
		var raw struct {
			Name      string            `json:"name"`
			CWD       string            `json:"cwd"`
			Agent     string            `json:"agent"`
			RelayMode string            `json:"relay_mode"`
			AgentArgs []string          `json:"agent_args"`
			ExtraEnv  map[string]string `json:"extra_env"`
			Label     []string          `json:"label"`
			Allow     []string          `json:"allow"`
			Deny      []string          `json:"deny"`
			Ask       []string          `json:"ask"`
			Overwrite bool              `json:"overwrite"`

			Delivery               *string `json:"delivery"`
			SendMode               *string `json:"send_mode"`
			ConfirmedDelivery      *bool   `json:"confirmed_delivery"`
			ConfirmFromTranscripts *bool   `json:"confirm_from_transcripts"`
		}
		if err := decodeParams(v, args, &raw); err != nil {
			return nil, err
		}
		labels, err := labelMap(v, raw.Label)
		if err != nil {
			return nil, err
		}
		p := api.MakeTemplateParams{
			Name:                raw.Name,
			CWD:                 raw.CWD,
			Agent:               raw.Agent,
			RelayMode:           raw.RelayMode,
			AgentArgs:           raw.AgentArgs,
			ExtraEnv:            raw.ExtraEnv,
			AgentDirectorLabels: labels,
			Overwrite:           raw.Overwrite,

			Delivery:               raw.Delivery,
			SendMode:               raw.SendMode,
			ConfirmedDelivery:      raw.ConfirmedDelivery,
			ConfirmFromTranscripts: raw.ConfirmFromTranscripts,
		}
		if len(raw.Allow) > 0 || len(raw.Deny) > 0 || len(raw.Ask) > 0 {
			p.Permissions = &api.MakeTemplatePermissions{
				Allow: raw.Allow,
				Deny:  raw.Deny,
				Ask:   raw.Ask,
			}
		}
		return client.MakeTemplate(p)

	case "sweep", "find-missing":
		return client.Sweep(ctx)

	case "expire":
		var raw struct {
			OlderThan string `json:"older_than"`
		}
		if err := decodeParams(v, args, &raw); err != nil {
			return nil, err
		}
		// older_than goes through api.ParseOlderThan, the parser the CLI's
		// --older-than shares, so a value it rejects (neither form,
		// a leading + or -, b.hxn, b.c4n, or a day count above
		// config.MaxExpireRetentionDays, 106751, b.sgw) is refused here
		// and Expire never runs.
		var older *time.Duration
		if raw.OlderThan != "" {
			dur, ok := api.ParseOlderThan(raw.OlderThan)
			if !ok {
				return nil, fmt.Errorf("%w: %s: parameter \"older_than\" value %q must be %s",
					api.ErrInvalidFlags, v.Name, raw.OlderThan, api.OlderThanForm)
			}
			older = &dur
		}
		return client.Expire(older)

	case "decide":
		var p api.DecideParams
		if err := decodeParams(v, args, &p); err != nil {
			return nil, err
		}
		return client.Decide(p)

	case "get-permission":
		var p api.GetPermissionParams
		if err := decodeParams(v, args, &p); err != nil {
			return nil, err
		}
		return client.GetPermission(p)

	case "record-pane-answer":
		var p api.RecordPaneAnswerParams
		if err := decodeParams(v, args, &p); err != nil {
			return nil, err
		}
		return client.RecordPaneAnswer(p)

	case "set-notes":
		if err := validateRawNotes(v, args); err != nil {
			return nil, err
		}
		// A pointer preserves missing/null versus an explicitly empty clear.
		// The shared Client owns all mutation and remaining Notes validation.
		var p api.SetNotesParams
		if err := decodeParams(v, args, &p); err != nil {
			return nil, err
		}
		return client.SetNotes(p)

	default:
		return nil, fmt.Errorf("%w: %s", ErrUnknownTool, toolName)
	}
}

// checkParamNames refuses an arguments object with a top-level key that is
// not one of v's manifest param names (b.c4u). Keys match exactly, case
// included: Go's decoder would match a key case-insensitively, and MCP
// would otherwise silently ignore an unknown or misspelt key, such as an old
// dashed name. The refusal wraps api.ErrInvalidFlags (the CLI's error for a
// flag that is not defined), names every unknown key as the caller sent it,
// sorted, and lists v's valid param names in manifest order. It runs before
// any decode, so nothing runs on a refusal. An old name this verb replaced
// (internal/oldnames) is named with its new name in the refusal. Arguments
// that are not a JSON object are refused with ErrInvalidFlags too
// (paramDecodeError, b.ewa).
// Duplicate parameter names are refused before typed decoding: a raw map
// keeps only the last value, while decoding into typed fields can retain an
// earlier string across null or merge objects, bypassing raw-string checks.
func checkParamNames(v manifest.VerbDef, args json.RawMessage) error {
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(args, &keys); err != nil {
		return paramDecodeError(v, err)
	}
	decoder := json.NewDecoder(bytes.NewReader(args))
	if _, err := decoder.Token(); err != nil { // opening object, or null
		return paramDecodeError(v, err)
	}
	seen := make(map[string]bool, len(keys))
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return paramDecodeError(v, err)
		}
		name := token.(string) // Unmarshal above established a valid object.
		if seen[name] {
			return fmt.Errorf("%w: %s: duplicate parameter %q", api.ErrInvalidFlags, v.Name, name)
		}
		seen[name] = true
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return paramDecodeError(v, err)
		}
	}
	valid := make([]string, 0, len(v.Params))
	known := make(map[string]bool, len(v.Params))
	for _, p := range v.Params {
		valid = append(valid, p.Name)
		known[p.Name] = true
	}
	var unknown []string
	for k := range keys {
		if !known[k] {
			q := strconv.Quote(k)
			// An old name (internal/oldnames' table) whose new name this verb
			// takes is refused naming the new one (SR-4.3).
			if e, ok := oldnames.Find(oldnames.MCP, k); ok && known[e.New] {
				q += " (no longer accepted; use " + strconv.Quote(e.New) + ")"
			}
			unknown = append(unknown, q)
		}
	}
	if len(unknown) == 0 {
		return nil
	}
	sort.Strings(unknown)
	noun := "parameter"
	if len(unknown) > 1 {
		noun = "parameters"
	}
	list := "none"
	if len(valid) > 0 {
		list = strings.Join(valid, ", ")
	}
	return fmt.Errorf("%w: %s: unknown %s %s; valid parameters: %s",
		api.ErrInvalidFlags, v.Name, noun, strings.Join(unknown, ", "), list)
}

// busySendOptionParams are delivery and the busy-send settings whose null
// must not read as omitted: an explicit null would otherwise decode as absent (or, for
// only_if_waiting, as today's pause), silently dropping a setting the caller
// named (SR-8.1). Only an optional param of these names is such a setting: a
// required one (get-delivery's caller_uuid) is a lookup key, whose null
// decodes as empty and is refused by the verb's own check, asking for a valid
// value. Each setting maps to what its refusal adds: omitting a send or
// launch setting leaves it unset, but omitting only_if_waiting is today's
// pause, and no error description advises running pause, so its refusal says
// only that nothing was ended.
var busySendOptionParams = map[string]string{
	"delivery":  "omit it to inherit delivery where applicable",
	"send_mode": omitToUnset, "confirmed_delivery": omitToUnset, "caller_uuid": omitToUnset, "force": omitToUnset,
	"confirm_from_transcripts": omitToUnset, "only_if_waiting": "nothing was ended",
}

// omitToUnset is the null refusal's advice for a setting omission leaves unset.
const omitToUnset = "omit it to leave it unset"

// refuseNullBusySendOptions refuses an optional busy-send setting or row guard given
// as JSON null with api.ErrInvalidFlags, naming the param and its expected
// type and adding busySendOptionParams' text, before anything is decoded or
// run. checkParamNames has already refused arguments that are not a JSON
// object.
func refuseNullBusySendOptions(v manifest.VerbDef, args json.RawMessage) error {
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(args, &keys); err != nil {
		return paramDecodeError(v, err)
	}
	for _, p := range v.Params {
		added, setting := busySendOptionParams[p.Name]
		if p.Name == "if_row_version" {
			added, setting = "omit it to leave the call unguarded", true
		}
		if p.Required || !setting {
			continue
		}
		if raw, ok := keys[p.Name]; ok && strings.TrimSpace(string(raw)) == "null" {
			return fmt.Errorf("%w: %s: parameter %q must be %s, not null; %s",
				api.ErrInvalidFlags, v.Name, p.Name, expectedValue(p.Type), added)
		}
	}
	return nil
}

// validateRawNotes refuses encoding loss before Notes is decoded to a Go
// string. All Notes entry points, including set-notes, must reuse this guard;
// wrong types stay with decodeParams and the API checks the remaining rules.
func validateRawNotes(v manifest.VerbDef, args json.RawMessage) error {
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(args, &keys); err != nil {
		return paramDecodeError(v, err)
	}
	if !jsonStringValid(keys["notes"]) {
		return &api.DetailedError{
			Err:     fmt.Errorf("%w: rule invalid_utf8 (limit 1024 bytes)", api.ErrInvalidNotes),
			Details: api.InvalidNotesDetails{Rule: "invalid_utf8", LimitBytes: 1024},
		}
	}
	return nil
}

// jsonStringValid reports whether raw, a JSON value, decodes to exactly the
// string it spells: it is not a string (decodeParams judges its type), or it
// holds only valid UTF-8 and only paired UTF-16 surrogate escapes, which are
// what encoding/json would otherwise replace with U+FFFD. A literal U+FFFD, or
// its � escape, is valid.
func jsonStringValid(raw json.RawMessage) bool {
	if len(raw) == 0 || raw[0] != '"' {
		return true
	}
	if !utf8.Valid(raw) {
		return false
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' {
			continue
		}
		i++ // the escaped character
		if i >= len(raw) || raw[i] != 'u' {
			continue
		}
		r, ok := jsonHex4(raw, i+1)
		if !ok {
			return false
		}
		i += 4 // the escape's last hex digit
		if !utf16.IsSurrogate(r) {
			continue
		}
		if r >= 0xDC00 { // a low surrogate with no high one before it
			return false
		}
		if i+2 >= len(raw) || raw[i+1] != '\\' || raw[i+2] != 'u' {
			return false
		}
		if lo, ok := jsonHex4(raw, i+3); !ok || lo < 0xDC00 || lo > 0xDFFF {
			return false
		}
		i += 6 // the low surrogate escape's last hex digit
	}
	return true
}

// jsonHex4 reads the four hexadecimal digits of a \u escape at raw[at:].
func jsonHex4(raw []byte, at int) (rune, bool) {
	if at+4 > len(raw) {
		return 0, false
	}
	v, err := strconv.ParseUint(string(raw[at:at+4]), 16, 32)
	return rune(v), err == nil
}

// decodeParams decodes args into into, verb v's typed params struct, whose
// json tags are v's manifest param names. A decode failure is refused per
// paramDecodeError.
func decodeParams(v manifest.VerbDef, args json.RawMessage, into any) error {
	if err := json.Unmarshal(args, into); err != nil {
		return paramDecodeError(v, err)
	}
	// These free-text identities and values can reach durable storage or its
	// lookups. Refuse JSON replacement before calling the verb, including array
	// entries and extra_env's keys. text/delivery_request_id instead use their
	// verb's malformed-input path to retain the shared API error and ordering.
	// UUIDs, hashes and enums already reject every U+FFFD-rewritten value.
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(args, &keys); err != nil {
		return paramDecodeError(v, err)
	}
	for _, name := range []string{"instance_id", "instance_ids", "parent", "request_token", "reason", "label", "cwd", "tmux_session_name", "extra_env", "agent_args", "allow", "deny", "ask", "template", "name", "key"} {
		if !jsonStringsValid(keys[name]) {
			return fmt.Errorf("%w: %s: %s must be valid UTF-8; nothing was read or written", api.ErrInvalidFlags, v.Name, name)
		}
	}
	return nil
}

// jsonStringsValid applies jsonStringValid to every string token in an
// already syntax-checked JSON value, including object keys and array entries.
func jsonStringsValid(raw json.RawMessage) bool {
	for i := 0; i < len(raw); i++ {
		if raw[i] != '"' {
			continue
		}
		start := i
		for i++; i < len(raw); i++ {
			if raw[i] == '\\' {
				i++
			} else if raw[i] == '"' {
				break
			}
		}
		if i >= len(raw) || !jsonStringValid(raw[start:i+1]) {
			return false
		}
	}
	return true
}

// paramDecodeError classifies a failure to decode verb v's arguments
// (b.ewa). A value of the wrong JSON type is the caller's error: it wraps
// api.ErrInvalidFlags, names the verb as checkParamNames does, names the
// param as sent (checkParamNames has refused any key that is not exactly a
// manifest param name) and states the param's expected type in the JSON
// Schema terms tools/list declares, never a Go type. Arguments that are not
// a JSON object (or not JSON) are ErrInvalidFlags too. Any other failure is
// agent-director's own fault and stays unclassified (ErrInternal).
func paramDecodeError(v manifest.VerbDef, err error) error {
	var typeErr *json.UnmarshalTypeError
	var syntaxErr *json.SyntaxError
	switch {
	case errors.As(err, &typeErr) && typeErr.Field != "":
		// Field is the dotted path to the bad value; its first segment is
		// the top-level key, which is the param.
		name, _, _ := strings.Cut(typeErr.Field, ".")
		if want := expectedParamValue(v, name); want != "" {
			return fmt.Errorf("%w: %s: parameter %q must be %s", api.ErrInvalidFlags, v.Name, name, want)
		}
		return fmt.Errorf("%w: %s: parameter %q has the wrong type", api.ErrInvalidFlags, v.Name, name)
	case errors.As(err, &typeErr), errors.As(err, &syntaxErr):
		// A type error with no field is the arguments value itself.
		return fmt.Errorf("%w: %s: arguments must be a JSON object", api.ErrInvalidFlags, v.Name)
	default:
		return fmt.Errorf("decode %s params: %w", v.Name, err)
	}
}

// expectedParamValue is expectedValue for v's param name, or "" when v has
// no such param or its type has no JSON Schema constraint.
func expectedParamValue(v manifest.VerbDef, name string) string {
	for _, p := range v.Params {
		if p.Name == name {
			return expectedValue(p.Type)
		}
	}
	return ""
}

// labelMap parses verb v's `label` entries, each "key=value", into a map.
// An entry with no "=" or an empty key is refused with api.ErrInvalidFlags
// naming the verb, the param and the entry, as the CLI refuses the same
// --label value (b.anw).
func labelMap(v manifest.VerbDef, entries []string) (map[string]string, error) {
	labels := make(map[string]string, len(entries))
	for _, kv := range entries {
		k, val, ok := splitKV(kv)
		if !ok {
			return nil, fmt.Errorf("%w: %s: parameter \"label\" entry %q must be key=value",
				api.ErrInvalidFlags, v.Name, kv)
		}
		labels[k] = val
	}
	return labels, nil
}

// splitKV parses a "key=value" string. Returns ok=false when there is
// no `=` separator.
func splitKV(kv string) (k, v string, ok bool) {
	i := strings.IndexByte(kv, '=')
	if i <= 0 {
		return "", "", false
	}
	return kv[:i], kv[i+1:], true
}
