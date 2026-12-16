package config

import (
	"fmt"
	"os"

	"github.com/BurntSushi/toml"

	"github.com/gabemahoney/agent-director/internal/oldnames"
)

// LoadTemplate reads ~/.config/agent-director/templates/<name>.toml and
// decodes it into a TemplateFile.
//
// Behavior (SRD §10.2):
//
//   - Name safety is enforced via ValidateTemplateName + TemplatePath.
//   - Missing file → ErrTemplateNotFound.
//   - Other file read failure → ErrTemplateUnreadable, naming the Template
//     and retaining the OS error text.
//   - Decode failure → ErrTemplateMalformed, with the duplicate-spelling
//     refusal below taking precedence over a type error. Without a duplicate,
//     the original decode error is kept; syntax errors always keep theirs.
//   - One key set under two or more names differing only in letter case
//     (RELAY_MODE and relay_mode, or allow under both [permissions] and
//     [Permissions]) → ErrTemplateMalformed naming them all
//     (caseVariantRefusal, b.2u1, as Load refuses it in config.toml): the
//     decoder reads each into the one field, keeping one of the values at
//     random on each load. The names of keys in [extra_env] and [labels]
//     are kept as written, so FOO and foo there are two keys and load
//     (templateMapTables). A single spelling (RELAY_MODE alone) loads as
//     relay_mode. This check comes first after a successful decode, and
//     uses a map reparse and the destination's TOML fields after a failed
//     decode, so either spelling's wrong type still gets this refusal. Neither
//     its text nor whether a later check refuses depends on which value
//     the decoder kept.
//   - An old key (claude_args, in any letter case) → ErrTemplateMalformed
//     naming the key that replaced it (internal/oldnames, SR-4.3), at the
//     unknown-key check's place in this order.
//   - Unknown top-level keys → ErrTemplateMalformed (the BurntSushi
//     decoder accepts unknown keys by default; we walk the
//     MetaData.Undecoded() result and reject if any survive).
//   - relay_mode validation: must be "" / "on" / "off" — anything else
//     is ErrTemplateMalformed at load time, before merge. A present
//     send_mode must be wait_turn or steer_turn, an empty one included;
//     ErrTemplateMalformed otherwise.
//   - agent validation, after relay_mode: a value other than claude, codex or cursor
//     (case-sensitive) → ErrTemplateMalformed, whatever agent the spawn
//     names; then a non-empty agent_args with no agent →
//     ErrTemplateAgentMissing (SR-1.3, SR-2.1).
//   - delivery validation follows: only busy_send or typed, and only with
//     agent claude or no agent; otherwise ErrTemplateMalformed.
//
// LoadTemplate is read-only; it never creates or modifies the
// templates dir. The merge step (spawn.Resolve) consumes the returned
// TemplateFile and folds it into the per-call params per SRD §7.1.
func LoadTemplate(name string) (TemplateFile, error) {
	path, err := TemplatePath(name)
	if err != nil {
		return TemplateFile{}, err
	}

	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return TemplateFile{}, fmt.Errorf("%w: %s", ErrTemplateNotFound, name)
		}
		return TemplateFile{}, fmt.Errorf("%w: %s: %v", ErrTemplateUnreadable, name, err)
	}

	var tf TemplateFile
	meta, err := toml.Decode(string(data), &tf)
	if err != nil {
		if refusal := caseVariantDecodeRefusal(string(data), tf, templateMapTables...); refusal != nil {
			return TemplateFile{}, fmt.Errorf("%w: %s: %v", ErrTemplateMalformed, name, refusal)
		}
		return TemplateFile{}, fmt.Errorf("%w: %s: %v", ErrTemplateMalformed, name, err)
	}

	// Before the relay_mode check, which would check whichever value of a
	// key set twice the decoder happened to keep (b.2u1).
	if err := caseVariantRefusal(meta, templateMapTables...); err != nil {
		return TemplateFile{}, fmt.Errorf("%w: %s: %v", ErrTemplateMalformed, name, err)
	}

	// Reject unknown top-level keys. BurntSushi reports them via
	// meta.Undecoded(); a non-empty slice means the file carries
	// fields our struct doesn't know about, which is almost certainly
	// a typo or a forward-compat mismatch we want to surface loudly.
	if extras := meta.Undecoded(); len(extras) > 0 {
		// An old key (internal/oldnames) is refused naming the key that
		// replaced it, in any letter case (SR-4.3); other unknown keys keep
		// the text below.
		for _, k := range extras {
			if e, ok := oldnames.Find(oldnames.Template, k[0]); ok {
				return TemplateFile{}, fmt.Errorf("%w: %s: %s", ErrTemplateMalformed, name, e.KeyText())
			}
		}
		return TemplateFile{}, fmt.Errorf("%w: %s: unknown key(s): %v",
			ErrTemplateMalformed, name, extras)
	}

	if tf.RelayMode != "" && tf.RelayMode != "on" && tf.RelayMode != "off" {
		return TemplateFile{}, fmt.Errorf("%w: %s: relay_mode=%q (want on/off)",
			ErrTemplateMalformed, name, tf.RelayMode)
	}
	if tf.SendMode != nil && !ValidSendMode(*tf.SendMode) {
		return TemplateFile{}, fmt.Errorf("%w: %s: send_mode=%q (want wait_turn/steer_turn)",
			ErrTemplateMalformed, name, *tf.SendMode)
	}

	if tf.Agent != "" && !ValidAgent(tf.Agent) {
		return TemplateFile{}, fmt.Errorf("%w: %s: agent=%q (want %s, %s or %s); for a Claude launch, also state delivery as busy_send or typed in the template or on the call",
			ErrTemplateMalformed, name, tf.Agent, AgentClaude, AgentCodex, AgentCursor)
	}
	if tf.Agent == "" && len(tf.AgentArgs) > 0 {
		return TemplateFile{}, fmt.Errorf("%w: %s: agent_args are set but the template names no agent; "+
			"add agent = %q, %q or %q, or remove agent_args; for a Claude launch, also state delivery as busy_send or typed in the template or on the call",
			ErrTemplateAgentMissing, name, AgentClaude, AgentCodex, AgentCursor)
	}

	if tf.Delivery != nil {
		if !ValidDelivery(*tf.Delivery) {
			return TemplateFile{}, fmt.Errorf("%w: %s: delivery=%q (want busy_send/typed)", ErrTemplateMalformed, name, *tf.Delivery)
		}
		if tf.Agent != "" && tf.Agent != AgentClaude {
			return TemplateFile{}, fmt.Errorf("%w: %s: delivery (busy_send or typed) requires agent claude or no agent", ErrTemplateMalformed, name)
		}
	}

	return tf, nil
}
