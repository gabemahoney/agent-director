package api

import (
	"context"
	"fmt"
	"io"
	"log"
	"path/filepath"
	"sync"
	"time"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/layout"
	"github.com/gabemahoney/agent-director/internal/oplog"
	"github.com/gabemahoney/agent-director/internal/probe"
	"github.com/gabemahoney/agent-director/internal/resumedelegate"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/tmux"
)

// defaultConfigPath is the canonical TOML config location, matching the
// path the CLI uses. A leading "~/" is tilde-expanded at construction time.
const defaultConfigPath = layout.DisplayConfigPath

// defaultReadBudgetForTest is zero in every normal build; only the pkg/api
// test binary's init in export_test.go sets it (b.p85).
var defaultReadBudgetForTest time.Duration

// TmuxClient is the client-level tmux injection point (Options.TmuxClient;
// SRD Appendix F.3). Every socket-taking method takes the socket (SR-3.3)
// and reports a failure as *TmuxCallError; an error of any other type from
// an injected implementation counts as TmuxFailUnrecognized for that call.
// HasSession, the one name-based method, stays (SR-2.1; SR-16.2 item 2) and
// matches by prefix: no verb uses it, and none may.
// *tmux.Client and tmuxfix.Recorder implement it.
type TmuxClient interface {
	// Lookup makes the one-call lookup on socket: the answering server's
	// identity, sessions with labels and the scope reads.
	Lookup(socket string) (TmuxLookupAnswer, error)
	// ListPanes lists every pane of the server at socket, each with its pane
	// label's token (TmuxPane.AdPane).
	ListPanes(socket string) ([]TmuxPane, error)
	// KillPane kills the pane paneID on socket.
	KillPane(socket, paneID string) error
	// KillSessionID kills the session sessionID on socket.
	KillSessionID(socket, sessionID string) error
	// SendKeysPane types text into the pane paneID on socket, then Enter when pressEnter is set.
	SendKeysPane(socket, paneID, text string, pressEnter bool) error
	// SendKeyPane sends one key by its tmux key name to the pane paneID on
	// socket. The CSI-u Enter encoding ("\x1b[13u") is sent literally instead.
	SendKeyPane(socket, paneID, key string) error
	// SendKeyPaneRepeat sends the key count times in one call (a Codex row's
	// pause: 127 C-u).
	SendKeyPaneRepeat(socket, paneID, key string, count int) error
	// CapturePaneID returns the last nLines rows of the pane paneID on
	// socket, counted up from the last row with content: blank rows below it
	// are left out, blank rows between content rows count, and a row is
	// blank when it is whitespace only once ANSI escape sequences are
	// stripped (b.7y8). read-pane returns this text and the expect_pane_sha256
	// checks hash it, so an adapter that returns tmux's raw -S -<n> output
	// (history plus the whole screen) breaks n_lines.
	CapturePaneID(socket, paneID string, nLines int, ansi bool) (string, error)
	// NewSession creates the session name on socket with its chained labels,
	// the session label "ad1 <token> <session id> <instance id> <store id>",
	// storeID being this store's (*store.Store).StoreID(), and the pane label
	// "<token> <pane id>" on its pane, and returns the create reply.
	NewSession(socket, name, cwd string, envs map[string]string, command []string, token, instanceID, storeID string) (TmuxCreateReply, error)
	// SetLabel labels, in one call, the session sessionID on socket by its id
	// with "ad1 <token> <session id> <instance id> <store id>" and its pane
	// paneID by its id with "<token> <pane id>".
	SetLabel(socket, sessionID, paneID, token, instanceID, storeID string) error
	// HasSession reports whether a session whose name begins with name
	// exists (prefix match; stays per SR-2.1). No verb uses it, and none
	// may: a verb finds a session by its label (Lookup).
	HasSession(name string) (bool, error)
}

// The production client satisfies TmuxClient (tmuxfix.Recorder's assertion
// is in a test file: pkg/api must not import tmuxfix).
var _ TmuxClient = (*tmux.Client)(nil)

// Client is the opaque handle through which callers interact with
// agent-director. Obtain one via New; release resources with Close.
// Library callers must use a process umask with its owner bits clear (unmasked);
// Client does not change the umask.
//
// Client is safe for concurrent use: the closed flag is mutex-guarded so
// concurrent Close calls and (Task 2+) verb method calls from multiple
// goroutines are race-free.
type Client struct {
	// Invocation views share the owner's close state and resources.
	owner      *Client
	st         *store.Store
	tmuxClient TmuxClient
	cfg        config.Config
	logger     *log.Logger
	// Immutable construction references for cross-version resume. The child
	// reloads this config path; it never receives this version's parsed cfg.
	home            string
	homeErr         error
	configPath      string
	tmuxCommand     string
	resumeRunner    resumeDelegateRunner
	resumeVersions  resumeDelegateDiscovery
	delegatedResume *resumedelegate.Request
	// now is the Client's clock, time.Now in production (Appendix F.5); the
	// spawn's launch start, kill's process wait, find-missing's pending
	// grace period and the relay verdicts of send-keys and decide read it.
	// Tests replace it per Client.
	now func() time.Time
	// procChecker is the start-time reader (SR-3.8), probe.NewProcChecker in
	// production; the spawn's identity write reads the server's and the
	// pane's start times through it, kill judges processes with it, and
	// read-pane's lookup checks the server with it.
	// Tests replace it per Client.
	procChecker ProcChecker
	// sleep pauses kill's process wait between two readings (SR-6.1),
	// decide's wait for its verdict's ack (b.146 rule 16) and its wait for a
	// pre-v7 request's relay hook to settle (b.pzy), time.Sleep in
	// production. Tests replace it per Client, so the shared test clock
	// advances in virtual time (Appendix F.5).
	sleep func(time.Duration)
	// selfPIDNS reads this process's own pid namespace, in which a recorded
	// relay hook is judged (b.146 rule 14): probe.SelfPIDNamespace in
	// production. Tests replace it per Client. nil reads an unknown
	// namespace, so every hook is judged "can't tell".
	selfPIDNS func() (string, bool)
	// paneSelf reads this process's own identity (pid, start time, pid
	// namespace), which a pane answer records as its sender (b.146 rule 8,
	// problem 2): selfIdentity through the Client's start-time reader and pid
	// namespace reader in production. Tests replace it per Client. nil
	// records no sender, and the intent is then judged by its time.
	paneSelf func() ProcessIdentity
	// readBudgetForTest is test-only, captured at New and immutable while
	// the Client is in use (b.p85).
	readBudgetForTest time.Duration
	// cursorMissingDeferred observes each lost Cursor launch's missing-row
	// save that a status, get, get-many, list or find-missing check defers
	// (activeReadStore.finish), with the launch's instance id and the deferred
	// error: nil in production. Tests
	// set it per Client, so a test can tell a documented deferral from a save
	// that never ran (b.6uf). It changes nothing: the read still returns its
	// guarded result and nothing retries the save.
	cursorMissingDeferred func(instanceID string, err error)
	mu                    sync.Mutex
	closed                bool
}

// readStore returns the Store for Client Get, GetMany, List, Status and GetPermission reads:
// c.st itself unless a test set a positive incidental read budget (b.p85).
// See docs/architecture-test-harness.md "Zero-wait execution budget views".
func (c *Client) readStore() *store.Store {
	if c.readBudgetForTest <= 0 {
		return c.st
	}
	return c.st.WithImmediateWorkBudgetForTest(c.readBudgetForTest)
}

// relayView is the RelayView of the Client's reads, find-missing and decide:
// its start-time reader, its pid namespace reader, its clock, the configured
// effective relay window and idle_screen timeout, and the check providers
// (tmux client, pending grace, sweep budget, logger and Cursor deferral
// observer) from which each check pass builds its own pane sampler. Each call
// is a fresh view for one read, including each id of get-many, whose views
// carry only the call's record of stopped sockets between them.
func (c *Client) relayView() RelayView {
	return RelayView{
		active:            &activeCheckProviders{tmux: c.tmuxClient, pendingGrace: c.cfg.Tmux.EffectivePendingGrace(), budget: c.cfg.Tmux.EffectiveSweepBudget(), logger: c.logger, deferred: c.cursorMissingDeferred},
		Procs:             c.procChecker,
		PIDNamespace:      c.selfPIDNS,
		Now:               c.now,
		Window:            config.BoundedSeconds(int64(c.cfg.Relay.EffectiveTimeoutSeconds()), config.MaxRelayTimeoutSeconds),
		idleScreenTimeout: config.BoundedSeconds(int64(c.cfg.State.EffectiveIdleScreenTimeoutSeconds()), config.MaxIdleScreenTimeoutSeconds),
	}
}

// settleRead is the settle time and clock of one status, get or list call, or
// one get-many id (b.3ie): the loaded config's [state] settle_ms, read once at New (a
// long-lived Client, such as the MCP server's, keeps the value it started
// with), and the Client's clock, read now, before the call's store read. With
// no settle time it is the zero store.SettleRead and reads no clock, so the
// call is exactly the one without settling.
func (c *Client) settleRead() store.SettleRead {
	ms := int64(c.cfg.State.EffectiveSettleMs())
	if ms <= 0 {
		return store.SettleRead{}
	}
	return store.SettleRead{SettleMs: ms, NowMs: c.now().UnixMilli()}
}

// New constructs a Client from opts, wiring config, store, and tmux.
// The caller's process umask must leave its owner bits clear (unmasked) so
// newly created files and directories remain usable. New does not change it.
//
// Startup sequence:
//  1. Apply defaults (ConfigPath, Logger).
//  2. Load config from the resolved ConfigPath.
//  3. Resolve StorePath via three-tier precedence.
//  4. Open (or init) the store according to opts.CreateIfMissing, with the
//     loaded config's [store] busy timeout (Store.EffectiveBusyTimeoutMs),
//     and hand it the loaded config's [state] settle time
//     (State.EffectiveSettleMs, b.3ie), which status, get, get-many and list also read
//     from the loaded config.
//  5. Construct the tmux client: an injected Options.TmuxClient as given,
//     otherwise the production client for Options.TmuxCommand with the
//     query, action and create timeouts and the pipe-close wait taken from
//     the loaded config's [tmux] table at construction (SR-2.4, SR-4.1), so
//     a changed value applies to the next Client built.
//  6. Set the Client's clock (time.Now), its sleep (time.Sleep), the
//     production start-time reader (probe.NewProcChecker), its own pid
//     namespace reader (probe.SelfPIDNamespace) and the reader of its own
//     identity a pane answer records as its sender (through those two). This
//     store's id is read once by the store's open (Store.StoreID) and used
//     from there.
//
// On any error a nil *Client is returned with a descriptive error. The
// sentinels listed below match through errors.Is; config refusals use the
// classifier instead. The constructor never leaves partially opened resources.
//
// # Construction errors
//
// A refused config classifies as ErrConfigMalformed through errnames.Classify,
// including after wrapping with %w; it has no public sentinel.
//
// Common typed construction errors are:
//
//   - [ErrStoreNotInitialized]: returned when opts.CreateIfMissing is false
//     (the library default) and the database file does not exist. Either set
//     CreateIfMissing: true or initialize the store out-of-band before calling
//     New.
//
//   - [ErrSchemaMismatch]: returned when this binary cannot use the store.
//     For a store newer than the binary, install the matching binary. For a
//     store at the current version without a valid store id (only a hand
//     edit causes this), restore the copy of state.db taken before the
//     install. Never delete state.db. See docs/architecture.md
//     "ErrSchemaMismatch recovery".
//
//   - [ErrOldLayout]: returned when the default store is about to be opened
//     (no StorePath, no [store] db_path in the config file), none exists
//     there and the old directory is present. Nothing is created. Run the
//     this release's install.sh, which moves the old directory.
//
//   - [ErrSchemaMigrationRequired]: returned when the database is older than
//     the schema version this binary understands and no valid administrator
//     authorization was presented. The store never auto-migrates on open; the
//     upgrade must be performed by an administrator via the agent-director
//     install process.
//
// Required HOME-relative paths refuse unset, empty or relative HOME. These
// failures classify as ErrStoreOpen with ErrDetails returning {reason: no_home};
// a [launch] tilde-value refusal retains ErrConfigMalformed. Absolute ConfigPath
// and StorePath work without usable HOME when no loaded field needs it.
//
// The sentinels above are detectable via errors.Is:
//
//	client, err := api.New(api.Options{})
//	if errors.Is(err, api.ErrStoreNotInitialized)     { /* ... */ }
//	if errors.Is(err, api.ErrSchemaMismatch)          { /* ... */ }
//	if errors.Is(err, api.ErrSchemaMigrationRequired) { /* ... */ }
//	if errors.Is(err, api.ErrOldLayout)               { /* ... */ }
//
// # Lifecycle guarantee
//
// [Client.Close] is safe to call exactly once after New succeeds. It releases
// the store connection and any tmux-client resources. The idempotent close
// contract means a deferred Close is always safe even if the caller also calls
// Close explicitly on an early return path.
func New(opts Options) (_ *Client, err error) {
	return NewWithOperationalContext(context.Background(), opts, "api", "open")
}

// NewWithOperationalContext attributes initialization writes too. The context
// supplies diagnostic labels only; construction retains New's wait policy.
func NewWithOperationalContext(ctx context.Context, opts Options, role, verb string) (_ *Client, err error) {
	defer func() {
		err = normalizeHomeError(err)
	}()
	// Step 1 — resolve ConfigPath default.
	cfgPath := opts.ConfigPath
	if cfgPath == "" {
		cfgPath = defaultConfigPath
	}
	cfgPath, err = expandTilde(cfgPath)
	if err != nil {
		return nil, fmt.Errorf("api: expand config path: %w", err)
	}
	cfgPath, err = filepath.Abs(cfgPath)
	if err != nil {
		return nil, fmt.Errorf("api: resolve config path: %w", err)
	}
	// Explicit config/store paths work without HOME. Retain any failure for
	// delegation, the only path that needs this additional home reference.
	home, homeErr := layout.HomeDir()

	// Step 1b — resolve Logger default.
	logger := opts.Logger
	if logger == nil {
		logger = log.New(io.Discard, "", 0)
	}

	// Step 2 — load config.
	cfg, err := config.LoadForClient(cfgPath, opts.StorePath != "")
	if err != nil {
		return nil, fmt.Errorf("api: load config: %w", err)
	}

	// Step 2b — the old-layout refusal: about to open the default store (no
	// opts.StorePath, no [store] db_path set in the file) with no store
	// there and the old directory present. Nothing has been created yet.
	if opts.StorePath == "" && !cfg.Store.DbPathSet {
		if err := store.CheckOldLayout(); err != nil {
			return nil, fmt.Errorf("api: open store: %w", err)
		}
	}

	// Step 3 — resolve StorePath via three-tier precedence.
	storePath, err := resolveStorePath(opts.StorePath, cfg)
	if err != nil {
		return nil, fmt.Errorf("api: resolve store path: %w", err)
	}

	// Step 4 — open the store, with the configured busy timeout whichever
	// tier gave its path (b.c7f).
	var st *store.Store
	busyTimeoutMs := cfg.Store.EffectiveBusyTimeoutMs()
	diagnosticLogger := oplog.NewLogger(cfg.Log.ErrorLogPath)
	diagnosticCtx := oplog.WithInvocation(context.WithoutCancel(ctx), diagnosticLogger, role, verb)
	st, err = store.OpenWithDiagnostics(diagnosticCtx, storePath, busyTimeoutMs, opts.CreateIfMissing)
	if err != nil {
		// Wrap unconditionally; errors.Is(err, store.ErrStoreNotInitialized)
		// and errors.Is(err, store.ErrSchemaMismatch) still work on callers
		// because %w preserves the chain.
		return nil, fmt.Errorf("api: open store: %w", err)
	}
	// The configured settle time (b.3ie), handed to the store as every opener
	// that loads the config hands it; the Client's reads take theirs from
	// settleRead.
	st.SetSettleMs(int64(cfg.State.EffectiveSettleMs()))

	// Step 5 — resolve tmux client.
	// opts.TmuxClient is an opt-in injection seam for tests (e.g. a
	// *tmuxfix.Recorder), used exactly as given. When nil (the production
	// default), a real *tmux.Client is constructed from TmuxCommand or the
	// PATH default, with the [tmux] timeouts and pipe-close wait from cfg.
	var tc TmuxClient
	if opts.TmuxClient != nil {
		tc = opts.TmuxClient
	} else {
		tc = tmux.New(opts.TmuxCommand, tmuxTimeouts(cfg.Tmux))
	}

	c := &Client{
		home:              home,
		homeErr:           homeErr,
		configPath:        cfgPath,
		tmuxCommand:       opts.TmuxCommand,
		resumeRunner:      runResumeDelegate,
		st:                st,
		readBudgetForTest: defaultReadBudgetForTest,
		tmuxClient:        tc,
		cfg:               cfg,
		logger:            logger,
		now:               time.Now,
		procChecker:       probe.NewProcChecker(),
		sleep:             time.Sleep,
		selfPIDNS:         probe.SelfPIDNamespace,
	}
	c.paneSelf = func() ProcessIdentity { return selfIdentity(c.procChecker, c.selfPIDNS) }
	return c, nil
}

// tmuxTimeouts returns the production tmux client's per-class timeouts and
// pipe-close wait from the [tmux] table, through config.Tmux's accessors only
// (missing or 0 gives the default there; SR-2.4, SR-4.1). internal/tmux
// defines no default and never imports internal/config, so this is the one
// place the values are handed over.
func tmuxTimeouts(t config.Tmux) tmux.Timeouts {
	return tmux.Timeouts{
		Query:     t.EffectiveQueryTimeout(),
		Action:    t.EffectiveActionTimeout(),
		Create:    t.EffectiveCreateTimeout(),
		WaitDelay: t.EffectivePipeCloseWait(),
	}
}

// Close releases the resources held by the Client. It is idempotent: a
// second call returns nil without double-closing the underlying store.
//
// After Close returns, any subsequent verb method calls on the Client will
// return ErrClientClosed.
func (c *Client) Close() error {
	if c.owner != nil {
		return c.owner.Close()
	}
	c.mu.Lock()

	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	// checkClosed must not wait behind database/file cleanup. New calls see
	// the closed flag while the owner releases its resources.
	c.mu.Unlock()
	return c.st.Close()
}

// checkClosed is a mutex-guarded helper used by every verb method. It acquires
// the Client's mutex, checks the closed flag, and returns ErrClientClosed if
// the Client has been closed. The lock is released before returning so the
// caller holds no lock when it invokes the underlying handler function.
//
// Correct usage:
//
//	if err := c.checkClosed(); err != nil {
//	    return ZeroResult{}, err
//	}
func (c *Client) checkClosed() error {
	if c.owner != nil {
		return c.owner.checkClosed()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return ErrClientClosed
	}
	return nil
}

// resolveStorePath applies the three-tier StorePath precedence rule:
//  1. opts.StorePath if non-empty (tilde-expanded).
//  2. cfg.Store.DbPath if non-empty (already expanded by config.Load).
//  3. config.DefaultDbPath (tilde-expanded).
//
// Tiers 2 and 3 are config.Store.EffectiveDbPath, which the hook handler
// also uses, so the verbs and the hook open the same store (b.8up).
func resolveStorePath(optsStorePath string, cfg config.Config) (string, error) {
	if optsStorePath != "" {
		if err := layout.ValidateStorePath(optsStorePath); err != nil {
			return "", fmt.Errorf("%w: %v", ErrInvalidFlags, err)
		}
		return expandTilde(optsStorePath)
	}
	return cfg.Store.EffectiveDbPath()
}

// expandTilde wraps the shared HOME expansion with the API error context.
func expandTilde(path string) (string, error) {
	expanded, err := layout.ExpandTilde(path)
	if err != nil {
		return "", fmt.Errorf("expand tilde: %w", err)
	}
	if expanded != path {
		expanded = filepath.Clean(expanded)
	}
	return expanded, nil
}
