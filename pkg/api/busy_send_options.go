package api

import (
	"fmt"
	"strings"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/store"
)

// checkSendMode refuses a supplied send_mode other than wait_turn or
// steer_turn (SR-1.4) with ErrInvalidFlags; nil is not supplied. An empty
// supplied value is refused, never read as omitted.
func checkSendMode(verb string, mode *string) error {
	if mode == nil || config.ValidSendMode(*mode) {
		return nil
	}
	return fmt.Errorf("%w: %s: send_mode %q must be wait_turn or steer_turn; nothing was sent or written", ErrInvalidFlags, verb, *mode)
}

// canonicalUUID returns s in SR-1.3's canonical form, the hyphenated
// 8-4-4-4-12 hexadecimal UUID in lowercase, accepting either hex case; ok is
// false for any other form (braces, a urn prefix, no hyphens). Caller UUIDs
// and AD-made force ids take this form.
func canonicalUUID(s string) (string, bool) {
	if len(s) != 36 {
		return "", false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case i == 8 || i == 13 || i == 18 || i == 23:
			if c != '-' {
				return "", false
			}
		case c >= '0' && c <= '9', c >= 'a' && c <= 'f', c >= 'A' && c <= 'F':
		default:
			return "", false
		}
	}
	return strings.ToLower(s), true
}

// checkCallerUUID refuses a supplied caller_uuid not in SR-1.3's form with
// ErrInvalidFlags and returns it canonical; nil is not supplied.
func checkCallerUUID(verb string, id *string) (*string, error) {
	if id == nil {
		return nil, nil
	}
	canonical, ok := canonicalUUID(*id)
	if !ok {
		return nil, fmt.Errorf("%w: %s: caller_uuid %q must be a hyphenated hexadecimal UUID (8-4-4-4-12); nothing was sent or written", ErrInvalidFlags, verb, *id)
	}
	return &canonical, nil
}

// busySendGate decides a call that names a busy-send option from coverage,
// the coverage of a Launch its caller found not covered (SR-9.1, SR-9.2): the
// current Launch's recorded coverage for an uncovered send-keys' options and
// pause's only_if_waiting, and the coverage the new Launch would record for an
// Agent Default (busySendDefaultsGate). It never returns nil: for an agent
// busy send does not cover it is ErrCantSend with reason agent_not_covered,
// and any other value is an invalid coverage error; either way nothing has
// been stored, sent, typed or launched, and the call never falls back to
// today's behaviour. target names what was checked; options names what the
// call set.
func busySendGate(target, options string, coverage store.BusySendCoverage) error {
	if coverage == store.BusySendNotCovered {
		return agentNotCoveredError(target, options)
	}
	return fmt.Errorf("%s: invalid busy-send coverage %q; nothing was stored, sent, typed or launched", target, coverage)
}

// busySendDefaultsGate decides a spawn, reuse or make-template that sets an
// Agent Default or confirm_from_transcripts (named, "" for none) for agent,
// whose Launch would record coverage (SR-1.4, SR-9.2): nil when it sets none;
// ErrCantSend agent_not_covered when busy send would not cover the Launch;
// ErrCantSend steer_unsupported when sendMode is a Send Mode agent's row of
// the capability table does not offer; nil otherwise, so the values are
// stored. Nothing has been written or launched when it refuses.
func busySendDefaultsGate(target, agent string, coverage store.BusySendCoverage, named string, sendMode *string) error {
	switch {
	case named == "":
		return nil
	case coverage != store.BusySendCovered:
		return busySendGate(target, named, coverage)
	case sendMode != nil:
		if _, offered := store.BusySendCapabilitiesFor(agent).Mode(store.BusySendMode(*sendMode)); !offered {
			return steerUnsupportedError(target, *sendMode)
		}
	}
	return nil
}

// steerUnsupportedError is ErrCantSend with reason steer_unsupported: the
// agent's capability table does not offer mode. The same call with send_mode
// wait_turn can succeed.
func steerUnsupportedError(target, mode string) error {
	return &DetailedError{
		Err: fmt.Errorf("%w: %s: send_mode %s is not offered for this agent (steer_unsupported); nothing was stored, sent, typed or launched; use wait_turn",
			ErrCantSend, target, mode),
		Details: CantSendDetails{Class: cantSendClass, Reason: string(store.BusySendRefuseSteerUnsupported), ResendSafe: true, RetryWith: retryWithNewSend},
	}
}

// agentNotCoveredError is SR-9.2's refusal: ErrCantSend with reason
// agent_not_covered, resend_safe true and retry_with new_send.
func agentNotCoveredError(target, options string) error {
	return &DetailedError{
		Err: fmt.Errorf("%w: %s: busy send does not cover this agent, so %s cannot apply; nothing was stored, sent, typed or launched; make the same call without them",
			ErrCantSend, target, options),
		Details: CantSendDetails{Class: cantSendClass, Reason: reasonAgentNotCovered, ResendSafe: true, RetryWith: retryWithNewSend},
	}
}

// launchNotCoveredError is the spawn and reuse Agent Default gate's
// agent_not_covered refusal (SR-9.2; b.7ff SR-3.3): agentNotCoveredError's
// err_name, reason and details, with advice the caller can follow whichever
// source set each Agent Default, since a value the call omits is inherited
// from its Template. named lists every Agent Default the launch resolved
// (agentDefaultsNamed); call those the call states; template those Template
// templateName states, whether or not the call overrides them. With only the
// call as a source the advice is agentNotCoveredError's. typed is a Claude
// launch whose Delivery Setting is typed, which the same call with delivery
// busy_send would cover, so that is offered too.
func launchNotCoveredError(target, named string, call, template []string, templateName string, typed bool) error {
	why, advice := "busy send does not cover this agent", "make the same call without them"
	if typed {
		why = "busy send does not cover this launch"
	}
	if len(template) > 0 {
		advice = fmt.Sprintf("name a Template without %s, remove %s from Template %q, or launch without the Template",
			joinNames(template, "or"), joinNames(template, "and"), templateName)
		if len(call) > 0 {
			advice = "leave " + joinNames(call, "and") + " off the call and " + advice
		}
		if typed {
			advice += "; or make the same call with delivery busy_send"
		}
	} else if typed {
		advice += ", or with delivery busy_send"
	}
	return &DetailedError{
		Err: fmt.Errorf("%w: %s: %s, so %s cannot apply; nothing was stored, sent, typed or launched; %s",
			ErrCantSend, target, why, named, advice),
		Details: CantSendDetails{Class: cantSendClass, Reason: reasonAgentNotCovered, ResendSafe: true, RetryWith: retryWithNewSend},
	}
}

// joinNames joins names for advice text: "a", "a or b", "a, b or c" (with
// conjunction "or"; likewise "and").
func joinNames(names []string, conjunction string) string {
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " " + conjunction + " " + names[len(names)-1]
}

// agentDefaultsNamed lists the Agent Defaults and confirm_from_transcripts a
// launch or template sets, in parameter order, for busySendGate's refusal;
// "" when it sets none.
func agentDefaultsNamed(sendMode *string, confirmed, fromTranscripts *bool) string {
	return strings.Join(agentDefaultsList(sendMode, confirmed, fromTranscripts), ", ")
}

// agentDefaultsList is agentDefaultsNamed's names, one per element, in
// parameter order; nil when none is set.
func agentDefaultsList(sendMode *string, confirmed, fromTranscripts *bool) []string {
	var named []string
	if sendMode != nil {
		named = append(named, "send_mode")
	}
	if confirmed != nil {
		named = append(named, "confirmed_delivery")
	}
	if fromTranscripts != nil {
		named = append(named, "confirm_from_transcripts")
	}
	return named
}
