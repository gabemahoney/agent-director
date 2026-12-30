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
// NAME="..."; export NAME; or unset NAME;. Newline bytes inside quotes are
// values, not new variable records; decodeEnvironmentValue owns value escapes.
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
		value, end, ok := decodeEnvironmentValue(rest)
		if !ok {
			return nil, false
		}
		var valid bool
		text, valid = strings.CutPrefix(rest[end:], "\"; export "+name+";\n")
		if !valid {
			return nil, false
		}
		if names == nil || wanted[name] {
			result[name] = value
		}
	}
	return result, true
}

// decodeEnvironmentValue decodes one quoted show-environment value and returns
// the index of its closing quote. Every tmux version escapes \ $ ` and ", so a
// real backslash always arrives doubled, but the print path differs: tmux 3.4
// adds a backslash before a $ whose next byte is a letter, _ or { (a real $HOME
// prints as \\$HOME), testing that byte before printing it, so it may follow
// as an octal escape. tmux 3.4 and 3.5 print control and invalid UTF-8
// bytes as vis C-style or octal escapes. Earlier and later versions print those
// bytes raw. Each form decodes one way; a bare $, ` or NUL, or any other
// escape, is not tmux output and fails.
func decodeEnvironmentValue(rest string) (string, int, bool) {
	var value strings.Builder
	for i := 0; i < len(rest); i++ {
		ch := rest[i]
		switch ch {
		case '"':
			return value.String(), i, true
		case '$', '`', 0:
			return "", 0, false
		case '\\':
			var used int
			var ok bool
			if ch, used, ok = decodeEnvironmentEscape(rest[i+1:]); !ok {
				return "", 0, false
			}
			i += used
		}
		value.WriteByte(ch)
	}
	return "", 0, false
}

// decodeEnvironmentEscape decodes the text after one backslash, returning the
// byte and how many bytes after the backslash it used.
func decodeEnvironmentEscape(s string) (byte, int, bool) {
	switch {
	case s == "":
		return 0, 0, false
	case len(s) >= 3 && s[0] == '\\' && s[1] == '$' && tmuxEscapesDollarBefore(s[2:]):
		return '$', 2, true
	case strings.IndexByte("\\$`\"", s[0]) >= 0:
		return s[0], 1, true
	case strings.IndexByte("rbavf", s[0]) >= 0:
		return "\r\b\a\v\f"[strings.IndexByte("rbavf", s[0])], 1, true
	case len(s) >= 3:
		n, err := strconv.ParseUint(s[:3], 8, 8)
		b := byte(n)
		// vis prints tab and newline raw, five controls C-style and never a NUL.
		return b, 3, err == nil && (b >= 0x7f || (b > 0 && b < ' ' && strings.IndexByte("\t\n\r\b\a\v\f", b) < 0))
	}
	return 0, 0, false
}

// tmuxEscapesDollarBefore reports tmux 3.4's isalpha, _ or { test on the byte
// after a $, given that byte's printed form: raw, or octal when it is invalid
// UTF-8. Bytes from 0x80 count in either form because isalpha is
// locale-dependent (true for Latin-1 letters on macOS) and no other printed
// form puts them after \\$. Every other escape prints a control or \ $ ` ",
// which isalpha rejects.
func tmuxEscapesDollarBefore(printed string) bool {
	if c := printed[0]; c != '\\' {
		return c == '_' || c == '{' || (c|0x20 >= 'a' && c|0x20 <= 'z') || c >= 0x80
	}
	if len(printed) < 4 {
		return false
	}
	n, err := strconv.ParseUint(printed[1:4], 8, 8)
	return err == nil && n >= 0x80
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
