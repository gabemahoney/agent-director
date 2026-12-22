# agent-director

Supervise long-running Claude Code, Codex and Cursor sessions ("Spawns") from a
script, another agent, or an MCP-capable LLM client. One Go binary, one SQLite
file, and tmux.

## What you get

- A **CLI** with one verb per supervision action: JSON on stdout, typed
  errors on stderr.
- An **MCP server** (`serve --stdio`) that gives the same verbs to an LLM
  client.
- A **Go library** and a **TypeScript/Bun client** with the same API.
- A **permission relay**: answer a Spawn's permission prompts allow/deny
  from outside, and learn whether the answer reached the agent.
- **Pause and resume**: a Claude agent can resume another agent's conversation.
- **One-shot recovery**, `sweep`, and separate retention cleanup, `expire`.
  The install can schedule them for you.

## Prerequisites

- Linux on x86_64 or arm64 (aarch64), or macOS 13 or later on arm64 (Apple Silicon).
- At least one of Claude Code, Codex and Cursor, each on PATH or named by
  `[launch] claude_path` / `codex_path` / `cursor_path` in `config.toml`.
  Cursor needs its standalone `agent` program, not the editor's `cursor`
  command; its gateway currently supports Linux only, with no established
  minimum Cursor version. For Claude Code, `claude` (Claude
  Code) 2.1.280 or later: the native binary, or a wrapper that `exec`s it.
  Claude Code's `feedbackDrafts` user setting ("Claude-drafted feedback" in
  `/config`) defaults to "notify", which can put a feedback-draft menu in a
  driven agent's pane that may stop agent-director's input reaching the agent;
  we suggest setting it to "off". For Codex, `codex` (Codex) 0.159.2 or later:
  its native program, or a wrapper that `exec`s it.
- `tmux` 3.2 or later on PATH.
- `jq`, `sqlite3` and `file` on PATH.

## Install

Find the latest release tag with this read-only command, then replace both
`<tag>`s in the install command with the tag at the end of its URL:

```sh
curl -fsSLI -o /dev/null -w '%{url_effective}\n' https://github.com/gabemahoney/agent-director/releases/latest
curl -fsSL https://raw.githubusercontent.com/gabemahoney/agent-director/<tag>/skills/install-agent-director/install.sh | bash -s -- --from-release <tag>
```

This installs `agent-director` on your PATH and creates
`~/.config/agent-director/`. Add `--register-mcp` to also register the MCP server
with Claude Code, and `--schedule` to also schedule the two sweeps (see
"Keep it healthy"). The install registers nothing with Codex or Cursor.

## First spawn

```sh
agent=claude   # or codex; cursor on Linux
if [ "$agent" = claude ]; then
    id=$(agent-director spawn --cwd "$PWD" --agent "$agent" --delivery busy_send -- "what is 2+2?" | jq -r '.instance_id')
else
    id=$(agent-director spawn --cwd "$PWD" --agent "$agent" -- "what is 2+2?" | jq -r '.instance_id')
fi

agent-director list --state waiting

agent-director read-pane --instance-id "$id"

agent-director pause --instance-id "$id"
```

The first prompt is one argument after `--`. The row is `pending` until the
agent reports in (a Codex agent does at its first prompt), `working` while it
answers, and `waiting` once it has answered.

## Keep it healthy

Choose a cadence for recovery and retention cleanup, as the agents' user.
Opt in with `--schedule` for these defaults:

```sh
agent-director sweep    # every 2 minutes
agent-director expire   # daily
```

`sweep` checks all agents once, recovering missed state changes and refreshing
observations even when no caller reads them. State reads run the same checks
for the agents they return.

`expire` deletes finished rows older than the retention window (31 days by
default), so the store does not grow forever. Running it daily is enough.
