## Spawn states

A row is `pending` while its launch is in progress and its agent has not
reported in; it becomes `waiting` once it does. If the agent runs but never
reports in, the shared recovery checks can note it `unreported` (see
[Maintenance](maintenance.md)).

A Codex agent reports in at its first prompt, not when its screen opens, so
its row stays `pending` until someone prompts it. Until then `pause` and
`send-keys` without `allow_pending` (`--allow-pending` on the CLI) are
refused on uncovered agents (once the agent has exited with an end
report, `pause` ends the row instead; see the
[caller contract](caller-contract.md#when-a-codex-agent-exits)). Pass the first prompt in the `spawn`
arguments, or read the pane with `read-pane` and then type with
`allow_pending` (see
[Ordinary text submission](caller-contract.md#ordinary-text-submission)).
After the first prompt the row moves with Codex's own events: a turn's
prompt and tools read `working`, its end (`Stop`, or Esc) reads `waiting`,
and a permission request reads `check_permission`. A turn that ends in an
error sends no event; an eligible read or sweep can move it to `waiting` (see
[The Codex turn](hooks.md#the-codex-turn)). No Codex tool reads `ask_user`.
A session change in the agent (`/clear`, `/new`, `/fork`, `/resume`) shows
from the next prompt, and the `SessionEnd` that `/exit` sends leaves the
row's state as it is, until a recovery check or `pause` sees the agent gone (see
[How a Codex row ends](hooks.md#how-a-codex-row-ends)). After Codex's `/review` the row can
read `working` until the next prompt. The events and the limits are in
[Hooks](hooks.md#hooks-from-a-codex-agent).

`spawn` marks the folder as trusted so the agent does not stop at its
folder-trust prompt, Claude Code's or Codex's. `--no-pre-trust` keeps the
prompt, and holds until the next spawn or reuse of the id. Each `resume`
follows the latest spawn's choice: with pre-trust off, none marks the folder, so the
agent may wait at the prompt. What the mark is for each agent, and what the
reported `pre_trust` outcome means, is in
[Settings](settings.md#pre-trust-for-codex).

`state` is always the agent's own state. Beside it, `displayed_state` reads
`idle_screen` while a `working` Claude or Codex agent's pane looks the same
on successive checks for the
[configured time](configuration.md#idle-screen-timeout-state); `state` stays
`working`. Selected `status`, `get`, `get-many`, `list` and `sweep` checks can
observe it; nothing samples between calls. Its separate
[confirmation record](caller-contract.md#confirmations) reports evidence for
the display actually returned, including no display. The fields, filtering
and what to do are in the
[caller contract](caller-contract.md#needs-intelligence-and-idle-screen-rows).

