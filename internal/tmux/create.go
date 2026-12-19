package tmux

import (
	"errors"
	"strings"

	"github.com/gabemahoney/agent-director/internal/cursorenv"
	"github.com/gabemahoney/agent-director/internal/launchenv"
)

// createReplyFormat is the create's -P -F reply format (SR-2.1).
const createReplyFormat = "#{session_id} #{pid} #{start_time} #{pane_id} #{pane_pid}"

// instanceIDEnv is the one AGENT_DIRECTOR_* variable the create sets in the
// new session, through its -e entry (SR-3.12).
const instanceIDEnv = "AGENT_DIRECTOR_INSTANCE_ID"

// NeedsLabelByID reports whether a session named name must be labelled by id
// rather than by the create's chained set-option: a name containing $ or \.
// tmux stores such a name escaped, and '=$7:' is read as session id $7, so a
// chain would label another session (SR-3.5, provenance-fresh.md F3).
func NeedsLabelByID(name string) bool { return strings.ContainsAny(name, `$\`) }

// NewSession runs the one create invocation of SR-2.1 and SR-3.5 on socket,
// with the create timeout:
//
//	new-session -d -s <name> -c <cwd, format-escaped> -e AGENT_DIRECTOR_INSTANCE_ID=<id>
//	  [-e KEY=VAL ...] -P -F '<reply format>' -- <command>
//	  ; set-option -F -t =<name>: @ad_owner 'ad1 <token> #{session_id} <id, format-escaped> <store id>'
//	  ; set-option -p -F -t =<name>: @ad_pane '<token> #{pane_id}'
//
// tmux expands formats in the -c value, where "#(...)" would run a shell
// command, so the cwd goes through escapeFormat and the agent starts in cwd
// exactly as given, at spawn and at resume alike (b.dsx); the cwd stored on
// the row and reported by agent-director is the unescaped one.
//
// The session label is five fields (WD 2026-09-29 STORE): the store id,
// storeID, is the writing store's store_meta.store_id and goes last,
// unchanged; only the instance id goes through escapeFormat, so that -F
// keeps it literal. The client does not validate storeID: callers pass
// (*store.Store).StoreID(), which the store's open has already validated
// (SR-5.1). The pane label @ad_pane, "<token> <pane id>", is a per-pane
// option set on the new session's one pane, so a pane split from it later
// does not carry it; it is read only through ListPanes (Pane.AdPane) to find
// a launch's pane after a lost reply (SR-3.5, SR-3.6; WD 2026-09-29c).
//
// Both chained targets are exactly =<name>: (never untargeted, never
// colon-less). For a name for which NeedsLabelByID holds there is no chain:
// NewSession makes that one invocation, never calls SetLabel, and returns the
// parsed reply with a nil error whatever the exit status; the caller then
// makes the one label-by-id call, which sets both labels (SR-3.5).
//
// envs entries other than AGENT_DIRECTOR_INSTANCE_ID follow in key order and
// are passed as given (other AGENT_DIRECTOR_* keys included); an
// AGENT_DIRECTOR_INSTANCE_ID key in envs is dropped, the -e entry from
// instanceID being the only one. The client's own environment has every
// AGENT_DIRECTOR_* variable removed, as for every call. A Cursor create also
// excludes ambient Cursor selection from the client; its gateway filters the
// runtime's selection before starting it.
//
// name, cwd, every -e entry and every command element are passed literally,
// final semicolons included: argv elements use escapeFinalSemicolon and stdin
// elements use quoteConfigArg, so values cannot start another tmux command.
//
// The reply is parsed from standard output whatever the exit status: a reply
// means the session was created. A reply with exit 0 is returned with a nil
// error; a reply with a non-zero exit and a chain is returned with FailLabel
// (a chained label step failed: the session label's or the pane label's; tmux
// stops the chain at the first failure). With no parseable reply, a non-zero exit
// is recognised from the first line of standard error (FailDuplicate,
// FailSocketDenied, FailNoServer, FailNoSocket, else FailUnrecognized), and
// an exit 0, or a reply cut short by the pipe-close wait, is
// FailUnrecognized. The *CallError's ExitStatus and HadStdout tell these
// apart for the caller.
func (c *Client) NewSession(socket, name, cwd string, envs map[string]string, command []string, token, instanceID, storeID string) (CreateReply, error) {
	return c.NewSessionWithEnvExclusions(socket, name, cwd, envs, command, token, instanceID, storeID, nil)
}

// NewSessionWithEnvExclusions preserves the create-and-label invocation while
// excluding keys from its client and session environment and clearing any
// server-global copies before exec of the pane command. The command remains
// the pane's root process. An existing server's globals are never changed.
func (c *Client) NewSessionWithEnvExclusions(socket, name, cwd string, envs map[string]string, command []string, token, instanceID, storeID string, exclude []string) (CreateReply, error) {
	return c.NewSessionWithEnvPolicy(socket, name, cwd, envs, command, token, instanceID, storeID, exclude, exclude, nil)
}

// NewSessionWithEnvPolicy separates client exclusions, session unsets and host
// forwarding. Forwarded values are read only within this package for preflight
// and create, and carried only on stdin; callers and recorders pass names,
// never copied credential values.
// Explicit session values take precedence over unsets. Non-forwarding creates
// retain argv only up to 8192 packed command-list bytes (including labels and
// NULs); larger creates use the same private stdin route. Route selection happens
// once, before invoking tmux, without retrying a possibly created session.
func (c *Client) NewSessionWithEnvPolicy(socket, name, cwd string, envs map[string]string, command []string, token, instanceID, storeID string, exclude, unset, forward []string) (CreateReply, error) {
	return c.newSessionWithEnvPolicy(socket, name, cwd, envs, command, "", token, instanceID, storeID, exclude, unset, forward)
}

// NewSessionWithPinnedEnvironment carries selected values only as private
// stdin aliases. The adapter rebuilds provider envp after tmux startup changes,
// without placing the values in either exec argv or pane_start_command.
func (c *Client) NewSessionWithPinnedEnvironment(socket, name, cwd string, envs map[string]string, command []string, adapter, token, instanceID, storeID string, exclude, unset, forward []string) (CreateReply, error) {
	if adapter == "" {
		return CreateReply{}, &launchenv.UnavailableError{}
	}
	return c.newSessionWithEnvPolicy(socket, name, cwd, envs, command, adapter, token, instanceID, storeID, exclude, unset, forward)
}

func (c *Client) newSessionWithEnvPolicy(socket, name, cwd string, envs map[string]string, command []string, adapter, token, instanceID, storeID string, exclude, unset, forward []string) (CreateReply, error) {
	chained := !NeedsLabelByID(name)
	// Native preparation can add argv/env after the caller's preflight. Reject
	// that final vector before tmux can return a reply for a dead pane.
	prepared, err := c.prepareSessionCreate(socket, name, cwd, envs, command, adapter, token, instanceID, storeID, exclude, unset, forward, 0)
	if err != nil {
		var adapter *launchenv.UnavailableError
		if errors.As(err, &adapter) {
			return CreateReply{}, err
		}
		return CreateReply{}, createRefusal(err.Error())
	}
	var res RunResult
	if prepared.input == nil {
		res = c.invokeEnv(CallCreate, socket, prepared.environ, prepared.commands...)
	} else {
		res = c.invokeInput(CallCreate, socket, prepared.environ, prepared.input, []string{"start-server"}, []string{"source-file", "-"})
		// source-file prefixes command failures with its input location. Only
		// this transport accepts that prefix; no arbitrary diagnostic survives.
		res = privateCreateResult(res, socket)
	}
	if res.Status == RunNotStarted || res.Status == RunTimedOut {
		return CreateReply{}, c.runFailure(CallCreate, res)
	}
	if reply, ok := parseCreateReply(res.Stdout); ok {
		if res.ExitStatus == 0 || !chained {
			return reply, nil
		}
		return reply, &CallError{Call: CallCreate, Failure: FailLabel,
			ExitStatus: res.ExitStatus, HadStdout: true}
	}
	if e := c.runFailure(CallCreate, res); e != nil {
		return CreateReply{}, e
	}
	firstLine := firstLineOf(res.Stdout)
	if res.Status == RunPipesCut {
		firstLine = firstLineOutputCut
	}
	return CreateReply{}, &CallError{Call: CallCreate, Failure: FailUnrecognized, FirstLine: firstLine,
		ExitStatus: res.ExitStatus, HadStdout: len(res.Stdout) > 0}
}

// createCommands composes the logical create command list, serialized either
// as argv (commandArgv) or as config text (createConfig): new-session, its -c
// value the cwd through escapeFormat (b.dsx), then, when chained, two
// set-options, each after a standalone ";" element: the session label
// "ad1 <token> #{session_id} <instance id through escapeFormat> <store id>"
// and the pane label "<token> #{pane_id}" with -p (SR-2.1, SR-3.5; WD
// 2026-09-29 STORE, WD 2026-09-29c). On the argv route every element other
// than those separators goes through escapeFinalSemicolon, so a name, cwd, -e entry
// or command element ending in ";" (a claude argument "x;", say) reaches tmux
// as written and never ends the new-session to start a command of the
// caller's choosing (b.ukw). The two escapes compose: escapeFormat neither
// adds nor removes a ";", and tmux's command parser drops the backslash
// escapeFinalSemicolon adds before new-session expands the format, so a cwd
// "/a#;" is sent as "/a##\;" and expands to "/a#;". The chained target
// =<name>: always ends in ":", so it is never escaped, and tmux matches it
// against the name it stores, which is the unescaped name. The stdin route
// quotes each logical element directly, without argv semicolon escaping.
func createCommands(name, cwd string, envs map[string]string, command []string, token, instanceID, storeID string, chained bool) [][]string {
	return createCommandsWithExclusions(name, cwd, envs, command, token, instanceID, storeID, chained, nil)
}

func createCommandsWithExclusions(name, cwd string, envs map[string]string, command []string, token, instanceID, storeID string, chained bool, exclude []string) [][]string {
	create := []string{"new-session", "-d", "-s", name, "-c", escapeFormat(cwd), "-e", instanceIDEnv + "=" + instanceID}
	if envs["AGENT_DIRECTOR_AGENT"] == "cursor" {
		// Preserve Cursor's session exclusions. Its gateway filters the runtime
		// environment, including values inherited from an existing server.
		for _, key := range cursorenv.Selectors() {
			if _, explicit := envs[key]; !explicit {
				create = append(create, "-e", key)
			}
		}
	}
	rest := make(map[string]string, len(envs))
	for k, v := range envs {
		if k != instanceIDEnv {
			rest[k] = v
		}
	}
	for _, kv := range sortedEnvFlags(rest) {
		create = append(create, "-e", kv)
	}
	create = append(create, "-P", "-F", createReplyFormat, "--")
	create = append(create, createPaneCommand(command, envs, exclude)...)
	if !chained {
		return [][]string{create}
	}
	value := labelPrefix + token + " #{session_id} " + escapeFormat(instanceID) + " " + storeID
	target := "=" + name + ":"
	return [][]string{create,
		{"set-option", "-F", "-t", target, ownerOption, value},
		{"set-option", "-p", "-F", "-t", target, paneOption, token + " #{pane_id}"}}
}

// escapeFormat returns text escaped for tmux's format expansion, so that the
// expansion gives text back exactly: each run of "#" is doubled ("##"
// expands to "#"), except a run directly before "[", which is left as
// written. Once escaped, no "#(...)" in text runs a shell command and no
// "#{...}" or "#S"-style alias is replaced (b.dsx). A run of "#" before "["
// starts a style, which the expansion copies through unchanged whether
// doubled or not, so doubling it would add "#" to the result (tmux 3.2a to
// 3.5a, format_expand1). Used for the create's -c cwd and for the instance
// id in its -F label; the create's -s name is expanded too, but spawn never
// stores a name holding "#".
func escapeFormat(text string) string {
	if !strings.Contains(text, "#") {
		return text
	}
	var b strings.Builder
	b.Grow(len(text) + strings.Count(text, "#"))
	for i := 0; i < len(text); {
		j := i
		for j < len(text) && text[j] == '#' {
			j++
		}
		if j == i {
			b.WriteByte(text[i])
			i++
			continue
		}
		run := text[i:j]
		b.WriteString(run)
		if j == len(text) || text[j] != '[' {
			b.WriteString(run)
		}
		i = j
	}
	return b.String()
}
