package api

import (
	"cmp"
	"errors"
	"fmt"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/spawn"
	"github.com/gabemahoney/agent-director/internal/store"
)

// resumeBusySend is a resume's busy-send decision, made once, before any
// write, from the row and its published Busy-Send Record (b.7ff SR-3.4,
// SR-4.1, SR-5.1). The Agent Default gate (resumeDefaultsGate), the
// composition (spawn.ComposeRelaunch's coverage, so the owned hooks) and the
// move (store.BusySendResumeLaunch) all use it, so they agree.
type resumeBusySend struct {
	// coverage is the coverage the resumed Launch records: a Claude resume's
	// Delivery Setting's (spawn.LaunchCoverage); with no setting, and for
	// every other agent, store.ResumeLaunchCoverage of the published record's
	// coverage and the row's agent. "" when no setting applies and the store
	// cannot read the published record: the launch then composes the agent's
	// own coverage, a call's Agent Default is refused, and the move applies
	// its own rule.
	coverage store.BusySendCoverage
	// delivery is the Delivery Setting a Claude resume uses; "" with none
	// (resumeDelivery's missing-setting paths) and for every other agent.
	delivery string
	// launch is what the move stages: the coverage when a Delivery Setting
	// decided it ("" otherwise), and the Agent Default choice.
	launch store.BusySendResumeLaunch
}

// planResumeBusySend decides a resume's busy-send Launch (resumeBusySend),
// after the row's binding read (binding; nil when the store cannot read it)
// and its delegation, and before resumeDefaultsGate and every later check.
//
// A row that is not a Claude row (its recorded agent is claude, or empty for a
// legacy row) reads no Template: its Launch keeps ResumeLaunchCoverage of the
// published record, with the call's Agent Defaults staged as overrides. So
// does a Claude resume with no Delivery Setting (resumeDelivery).
//
// A Claude resume with one compares its coverage with the published record's
// (SR-5.1). Equal, it is today's resume (SR-4.4): the published record, its
// Held Messages and its saved Agent Defaults stay, with the call's overrides
// staged. Different, it is a Switching Resume (SR-5.2), staged on a fresh
// record whose Agent Defaults SR-5.3 gives: none to typed, so saved ones are
// dropped; to busy_send, the call's over the Template on record's, which the
// store resolves over store.BusySendOutOfBoxDefaults. The Template is read
// for them only if the ladder did not already read it; a Template on record
// that no longer exists, or none on record, gives none, and any other load
// error refuses the resume, nothing written. A store that cannot read the
// published record, or cannot stage the decided coverage with the move
// (busySendLaunchResumeMover), refuses it before any write rather than fall
// back to the agent-derived coverage.
func planResumeBusySend(s ResumeStore, row Spawn, params ResumeParams, binding *store.BusySendConversationBinding) (resumeBusySend, error) {
	call := resumeDefaultsChoice(params.SendMode, params.ConfirmedDelivery, params.ConfirmFromTranscripts)
	plan := resumeBusySend{launch: store.BusySendResumeLaunch{Defaults: call}}
	if binding != nil {
		plan.coverage = store.ResumeLaunchCoverage(binding.Coverage, row.Agent)
	}
	if row.Agent != "" && row.Agent != config.AgentClaude {
		return plan, nil
	}
	delivery, tmpl, err := resumeDelivery(row, params.Delivery)
	if err != nil || delivery == "" {
		return plan, err
	}
	if binding == nil {
		return resumeBusySend{}, fmt.Errorf("resume %s: the store cannot read the published busy-send record, so delivery %s cannot be decided; nothing was written or launched", row.InstanceID, delivery)
	}
	if _, ok := s.(busySendLaunchResumeMover); !ok {
		return resumeBusySend{}, fmt.Errorf("resume %s: the store cannot stage delivery %s with the resumed Launch; nothing was written or launched", row.InstanceID, delivery)
	}
	coverage := spawn.LaunchCoverage(row.Agent, &delivery)
	plan = resumeBusySend{coverage: coverage, delivery: delivery,
		launch: store.BusySendResumeLaunch{Coverage: coverage, Defaults: call}}
	switch {
	case coverage == binding.Coverage:
		// No switch: the call's overrides of the published record's values.
	case coverage != store.BusySendCovered:
		// To typed: the fresh record has no Agent Defaults to choose.
		plan.launch.Defaults = store.BusySendDefaultsChoice{}
	default:
		// To busy_send: the call's values over the Template on record's.
		if tmpl == nil && row.TemplateName != "" {
			loaded, err := config.LoadTemplate(row.TemplateName)
			if err != nil && !errors.Is(err, config.ErrTemplateNotFound) {
				return resumeBusySend{}, err
			}
			if err == nil {
				tmpl = &loaded
			}
		}
		if tmpl != nil {
			// cmp.Or keeps the first non-nil pointer: an explicit false or
			// wait_turn on the call wins over the Template's value.
			plan.launch.Defaults = resumeDefaultsChoice(cmp.Or(params.SendMode, tmpl.SendMode),
				cmp.Or(params.ConfirmedDelivery, tmpl.ConfirmedDelivery),
				cmp.Or(params.ConfirmFromTranscripts, tmpl.ConfirmFromTranscripts))
		}
	}
	return plan, nil
}

// resumeDelivery is the Delivery Setting a Claude resume uses (b.7ff SR-1.3,
// SR-3.4): the call's; else the current delivery of the Template on record
// (Spawn.TemplateName, the one the row's latest spawn or reuse named), read
// with config.LoadTemplate as a spawn naming it reads it. tmpl is that
// Template when this read it and it states delivery, so a Switching Resume to
// busy_send reads it once (SR-3.5). Only delivery is taken from it; every
// other launch setting is the row's. The call's value is never saved.
//
// Any load error other than ErrTemplateNotFound is returned as a spawn naming
// the Template gets it, before anything is written. The three missing-setting
// branches below return "" with no error: today's path, the published
// record's ResumeLaunchCoverage with no switch. They are kept together so
// that requiring the setting replaces exactly them.
func resumeDelivery(row Spawn, call *string) (delivery string, tmpl *config.TemplateFile, err error) {
	if call != nil {
		return *call, nil, nil
	}
	if row.TemplateName == "" {
		return "", nil, nil // missing setting: no Template on record
	}
	tf, err := config.LoadTemplate(row.TemplateName)
	if errors.Is(err, config.ErrTemplateNotFound) {
		return "", nil, nil // missing setting: the Template was deleted or renamed
	}
	if err != nil {
		return "", nil, err
	}
	if tf.Delivery == nil {
		return "", nil, nil // missing setting: the Template states none
	}
	return *tf.Delivery, &tf, nil
}

// resumeDefaultsChoice is a resume's Agent Default choice from its values; nil
// chooses nothing.
func resumeDefaultsChoice(sendMode *string, confirmed, fromTranscripts *bool) store.BusySendDefaultsChoice {
	c := store.BusySendDefaultsChoice{Confirmed: confirmed, ConfirmFromTranscripts: fromTranscripts}
	if sendMode != nil {
		mode := store.BusySendMode(*sendMode)
		c.SendMode = &mode
	}
	return c
}
