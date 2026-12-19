package tmux

import (
	"errors"
	"maps"
	"strconv"
	"strings"
)

// LaunchEnvironment reads the launch socket's global environment and global
// update-environment array, then composes only names for a prospective ordinary
// new-session. Extra values win; selected names use the filtered client value
// (or are unset); other names inherit globals. It creates no server or session.
// The same clientEnv filter serves create and this read. Neither input is
// changed. Values are private path-selection inputs: never log the returned map.
// Nonliteral update selectors are conservatively unsupported, since tmux
// versions differ in how glob selectors update multiple matches.
// Launch-environment consumers must reuse this method for reads, filtering
// and precedence.
func (c *Client) LaunchEnvironment(socket string, environ []string, extra map[string]string, names []string) (map[string]string, error) {
	options, err := c.readEnvironmentData(socket, []string{"show-options", "-g", "update-environment"})
	if err != nil {
		// A full prospective snapshot also supports the first create on a cold
		// socket. Never confuse denied, timed-out or unreadable with absent.
		var failure *CallError
		if names == nil && errors.As(err, &failure) && failure.Socket == socket &&
			(failure.Failure == FailNoServer || failure.Failure == FailNoSocket) {
			out := FilterCreateEnvironment(environ)
			maps.Copy(out, extra)
			return out, nil
		}
		return nil, err
	}
	selected, ok := parseUpdateEnvironment(string(options))
	if !ok {
		return nil, unparseable(CallEnvironment, options, "invalid update-environment array")
	}
	// -s provides quoted record boundaries, even when a value contains newlines.
	// Parse that encoding as data, never as shell text.
	raw, err := c.readEnvironmentData(socket, []string{"show-environment", "-gs"})
	if err != nil {
		var failure *CallError
		if names == nil && errors.As(err, &failure) && failure.Socket == socket &&
			(failure.Failure == FailNoServer || failure.Failure == FailNoSocket) {
			out := FilterCreateEnvironment(environ)
			maps.Copy(out, extra)
			return out, nil
		}
		return nil, err
	}
	globals, ok := parseGlobalEnvironment(string(raw), names)
	if !ok {
		return nil, unparseable(CallEnvironment, raw, "invalid global environment")
	}
	client := make(map[string]string)
	for _, kv := range clientEnv(environ) {
		key, value, found := strings.Cut(kv, "=")
		if found {
			client[key] = value
		}
	}
	for _, key := range names {
		if selected[key] {
			delete(globals, key)
			if value, set := client[key]; set {
				globals[key] = value
			}
		}
		if value, set := extra[key]; set {
			globals[key] = value
		}
	}
	if names == nil {
		for key := range selected {
			delete(globals, key)
			if value, set := client[key]; set {
				globals[key] = value
			}
		}
		maps.Copy(globals, extra)
	}
	return globals, nil
}

// FilterCreateEnvironment applies the creating client's shared environment
// policy without consulting tmux. A returned map is private, invocation-owned
// data: never persist or log it. Use for cold-server prospective environments.
func FilterCreateEnvironment(environ []string) map[string]string {
	out := make(map[string]string)
	for _, entry := range clientEnv(environ) {
		key, value, ok := strings.Cut(entry, "=")
		if ok {
			out[key] = value
		}
	}
	return out
}

func (c *Client) readEnvironmentData(socket string, command []string) ([]byte, error) {
	out, err := c.runData(CallEnvironment, socket, command)
	if e, ok := err.(*CallError); ok {
		// A failed command can echo arbitrary output. Preserve its typed class,
		// but never let environment contents reach a caller's error logger.
		copy := *e
		copy.FirstLine = "environment read failed"
		return nil, &copy
	}
	return out, err
}

func parseUpdateEnvironment(text string) (map[string]bool, bool) {
	selected := make(map[string]bool)
	if text == "update-environment\n" {
		return selected, true // the empty array is a named line without a value
	}
	if !strings.HasSuffix(text, "\n") {
		return nil, false
	}
	last := -1
	for _, line := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		head, value, found := strings.Cut(line, " ")
		if !found || !strings.HasPrefix(head, "update-environment[") || !strings.HasSuffix(head, "]") {
			return nil, false
		}
		index := strings.TrimSuffix(strings.TrimPrefix(head, "update-environment["), "]")
		n, err := strconv.Atoi(index)
		if err != nil || n <= last || strconv.Itoa(n) != index {
			return nil, false
		}
		last = n
		// Literal names need no args_escape escapes. Accept quoted literal
		// names too, but never evaluate or guess at other tmux argument syntax.
		if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
			value = value[1 : len(value)-1]
		}
		if !environmentName(value) {
			return nil, false
		}
		selected[value] = true
	}
	return selected, true
}

// parseGlobalEnvironment decodes tmux show-environment -gs's exact encoding:
// NAME="..."; export NAME; or unset NAME;. Only \ $, ` and " are escaped;
// newline bytes inside quotes are values, not new variable records.
func parseGlobalEnvironment(text string, names []string) (map[string]string, bool) {
	result := make(map[string]string)
	wanted, seen := make(map[string]bool), make(map[string]bool)
	for _, name := range names {
		wanted[name] = true
	}
	for text != "" {
		if rest, unset := strings.CutPrefix(text, "unset "); unset {
			name, tail, found := strings.Cut(rest, ";\n")
			if !found || !environmentName(name) || seen[name] {
				return nil, false
			}
			seen[name], text = true, tail
			continue
		}
		name, rest, found := strings.Cut(text, "=\"")
		if !found || !environmentName(name) || seen[name] {
			return nil, false
		}
		seen[name] = true
		var value strings.Builder
		i := 0
		for ; i < len(rest) && rest[i] != '"'; i++ {
			ch := rest[i]
			if ch == '\\' {
				i++
				if i == len(rest) || !strings.ContainsRune("\\$`\"", rune(rest[i])) {
					return nil, false
				}
				ch = rest[i]
			} else if ch == '$' || ch == '`' || ch == 0 {
				return nil, false
			}
			if names == nil || wanted[name] {
				value.WriteByte(ch)
			}
		}
		if i == len(rest) {
			return nil, false
		}
		var valid bool
		text, valid = strings.CutPrefix(rest[i:], "\"; export "+name+";\n")
		if !valid {
			return nil, false
		}
		if names == nil || wanted[name] {
			result[name] = value.String()
		}
	}
	return result, true
}

func environmentName(name string) bool {
	if name == "" {
		return false
	}
	for i, c := range []byte(name) {
		if c != '_' && !(c >= 'a' && c <= 'z') && !(c >= 'A' && c <= 'Z') && !(i > 0 && c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}
