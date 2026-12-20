package api

import "context"

// WithOperationalContext returns an invocation view with diagnostic attribution
// only. It does not change cancellation, authorization, results or the shared
// Client's current verb. The owner retains the resources and close state.
func (c *Client) WithOperationalContext(ctx context.Context, role, verb string) *Client {
	if c == nil || c.st == nil {
		return c // help/version need no store or diagnostic resources
	}
	owner := c
	if c.owner != nil {
		owner = c.owner
	}
	return &Client{
		owner:      owner,
		st:         c.st.WithDiagnosticInvocation(context.WithoutCancel(ctx), role, verb),
		tmuxClient: c.tmuxClient, cfg: c.cfg, logger: c.logger,
		home: c.home, homeErr: c.homeErr, configPath: c.configPath,
		tmuxCommand: c.tmuxCommand, resumeRunner: c.resumeRunner,
		resumeVersions: c.resumeVersions, delegatedResume: c.delegatedResume,
		now: c.now, procChecker: c.procChecker, sleep: c.sleep,
		selfPIDNS: c.selfPIDNS, paneSelf: c.paneSelf,
		cursorMissingDeferred: c.cursorMissingDeferred,
	}
}
