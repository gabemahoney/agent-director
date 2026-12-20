package cursorhost

import (
	"context"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/oplog"
	"github.com/gabemahoney/agent-director/internal/store"
)

// The gateway is a separate store-owning process from its hook subprocesses.
// Its verification-under-lock writes need their own best-effort attribution.
func openGatewayStore(path string, cfg config.Config) (*store.Store, error) {
	ctx := oplog.WithInvocation(context.Background(), oplog.NewLogger(cfg.Log.ErrorLogPath), "cursor_gateway", "runtime")
	return store.OpenWithDiagnostics(ctx, path, cfg.Store.EffectiveBusyTimeoutMs(), false)
}
