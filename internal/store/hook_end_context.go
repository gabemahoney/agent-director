package store

import "context"

// WithWriteContext carries a main Stop's remaining lifetime through delegating
// stores. It changes no gate predicate or sampled identity. A nil context clears
// only this invocation budget; uncertain COMMIT never becomes retry authority.
func (g HookGate) WithWriteContext(ctx context.Context) HookGate {
	g.writeContext = ctx
	return g
}
