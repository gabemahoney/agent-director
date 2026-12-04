package api

import (
	"fmt"

	"github.com/gabemahoney/agent-director/internal/config"
)

// checkDelivery distinguishes omission from an explicitly empty call value.
func checkDelivery(verb string, delivery *string) error {
	if delivery == nil || config.ValidDelivery(*delivery) {
		return nil
	}
	return fmt.Errorf("%w: %s: delivery %q must be busy_send or typed; nothing was written or launched", ErrInvalidFlags, verb, *delivery)
}

// deliveryUnsupportedError names every contributing source, including a
// Template overridden by the call: omitting the call cannot suppress inheritance.
func deliveryUnsupportedError(target string, call bool, template string) error {
	sources, recovery := "the call", "leave delivery off the call"
	if template != "" {
		sources = fmt.Sprintf("Template %q", template)
		recovery = "name a Template without delivery, remove delivery from that Template, or launch without the Template"
		if call {
			sources = "the call and " + sources
			recovery = "leave delivery off the call and " + recovery
		}
	}
	return fmt.Errorf("%w: %s: delivery (busy_send or typed) from %s requires Claude; %s; nothing was written or launched", ErrDeliveryUnsupported, target, sources, recovery)
}
