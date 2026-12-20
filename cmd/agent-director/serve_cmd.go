package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/gabemahoney/agent-director/internal/clisetup"
	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/cursorhost"
	"github.com/gabemahoney/agent-director/internal/cursormcp"
	"github.com/gabemahoney/agent-director/internal/helptext"
	"github.com/gabemahoney/agent-director/internal/mcp"
	"github.com/gabemahoney/agent-director/internal/store"
	pkgapi "github.com/gabemahoney/agent-director/pkg/api"
)

// serveHandlerWith implements `agent-director serve --stdio`.
// With valid arguments and --stdio unset or false, prints usage.
// The verb is long-lived per SRD §3.3:
// once started, the process loops until stdin EOF (the MCP client
// has hung up) or a fatal stdio error.
//
// Config is loaded ONCE at startup; in-flight edits to
// ~/.config/agent-director/config.toml do not take effect until the next
// `serve` invocation. SRD §3.3 makes this explicit so operators
// don't have to wonder why a tweak to relay.timeout_seconds didn't
// stick. The same holds for the [tmux] table: the MCP dispatcher's Client
// is built through pkgapi.New at startup, which hands the query, action
// and create timeouts and the pipe-close wait to its tmux client then, so
// a changed value applies after a restart (SR-4.1).
//
// Pin H4: the MCP dispatcher uses a SEPARATE *pkgapi.Client constructed
// with Options.Logger: nil, so the verbs that still log WARN lines (Spawn,
// Resume, FindMissing, Expire) stay silent on the MCP path (those warnings
// are most useful to the interactive CLI operator, not a long-lived MCP
// client). Kill has no verb logger (SR-6.3): its errors reach the MCP
// caller in the envelope and its audit is the ad.kill.called trail event.
// Slow store-transaction diagnostics independently use errors.log on both
// surfaces. The two Clients have distinct verb logger ownership.
//
// o is the run's global --store-path, --tmux-command and --create-if-missing
// overrides, the same ones setupClient opened runOrdinary()'s Client with
// (b.32k). The MCP Client is built from them too (mcpClientOptions), so the MCP tools use
// the same store and tmux as setupClient's Client: the store serve opened and
// checked at startup (b.wb7). With no overrides both fall back alike, to the
// config's db_path or the default store (Pin 2) and to the tmux on PATH.
// serve honours --create-if-missing false like every store-backed verb: on a
// missing store setupClient refuses it (ErrStoreOpen) before serve starts, and
// the MCP Client would refuse it alike, so serve never creates it (b.78b).
// --home needs no threading: runOrdinary() set HOME before either Client expands a
// "~/" path.
//
// newClient opens the MCP Client: pkg/api.New in production (handlers()); a
// test passes a stand-in to reach the failure path. A failed open is named
// by clisetup.NewOpenError, as setupClient's Open names its own: a schema
// refusal is ErrSchemaMismatch or ErrSchemaMigrationRequired, an old-layout
// refusal ErrOldLayout, anything else
// ErrStoreOpen (b.uii).
//
// Pin H6: cfg is threaded in directly from runOrdinary() via setupClient() so
// newMCPLogger can receive it without a Client.Config() accessor, which
// would leak internal/config.Config into pkg/api's public surface.
func serveHandlerWith(cfg config.Config, o clisetup.Overrides,
	newClient func(pkgapi.Options) (*pkgapi.Client, error), args []string) error {
	var stdioFlag bool
	fs := serveFlagSet(&stdioFlag)
	parseErr := fs.Parse(args)
	var repeats clisetup.SingleFlagCheck
	fs.VisitAll(repeats.Visit)
	if err := flagErr(fs, repeats.ParseError(parseErr)); err != nil {
		return writeApiErrorAndDispatch("ErrInvalidFlags", err.Error())
	}
	if err := rejectUnexpectedArgs(fs.Args()); err != nil {
		return writeApiErrorAndDispatch("ErrInvalidFlags", err.Error())
	}
	if !stdioFlag {
		fmt.Fprintln(os.Stderr, "usage: agent-director serve --stdio")
		fmt.Fprintln(os.Stderr, "  Run the stdio MCP server. Register with:")
		fmt.Fprintln(os.Stderr, "    claude mcp add agent-director -- <binary-path> serve --stdio")
		return nil
	}
	ctx, stop := newSignalCtx()
	defer stop()
	serverOptions, closeScope, err := cursorMCPOptionsContext(ctx, cfg, o)
	if err != nil {
		return writeApiErrorAndDispatch("ErrInternal", err.Error())
	}
	defer closeScope()

	// Construct a SEPARATE Client for the MCP dispatcher (Pin H4), on the
	// store and tmux command o selects (b.wb7), and name a failed open as
	// clisetup.Open does (b.uii).
	mcpClient, err := newClient(mcpClientOptions(o))
	if err != nil {
		oe := clisetup.NewOpenError(err)
		return writeVerbError(oe)
	}
	defer mcpClient.Close()

	dispatcher := mcp.NewLiveDispatcher(mcpClient)
	// MCP server logs go to the configured error log (or stderr
	// fallback) — NOT stdout, which is reserved for the JSON-RPC
	// transport. cfg is passed directly (Pin H6).
	logger := newMCPLogger(cfg)
	server := mcp.NewWithOptions(dispatcher, logger, serverOptions)

	// Signal-aware ctx so SIGINT / SIGTERM (e.g. Kubernetes graceful
	// shutdown) flow as cancellation instead of killing the process
	// outright — defers (store close, WAL checkpoint) must run.
	// bufio.Scanner inside Serve blocks on stdin, so ctx alone won't
	// unblock it. Close stdin on cancellation so Serve can return.
	stdin := os.Stdin
	go func() {
		<-ctx.Done()
		_ = stdin.Close()
	}()

	return server.Serve(ctx, stdin, os.Stdout)
}

// cursorMCPOptions accepts only the explicitly scoped owned invocation. The
// ordinary serve path performs no guidance work and omits instructions. Scope
// does not grant tools any new permissions; dispatch still uses pkg/api.
func cursorMCPOptions(cfg config.Config, o clisetup.Overrides) (mcp.Options, func(), error) {
	return cursorMCPOptionsContext(context.Background(), cfg, o)
}

func cursorMCPOptionsContext(ctx context.Context, cfg config.Config, o clisetup.Overrides) (mcp.Options, func(), error) {
	noClose := func() {}
	scope, err := cursorMCPScope(o)
	if err != nil {
		return mcp.Options{}, noClose, err
	}
	if scope == nil {
		return mcp.Options{}, noClose, nil
	}
	if !cfg.Defaults.InjectHelpHook {
		return mcp.Options{}, noClose, fmt.Errorf("Cursor MCP scope invalid")
	}
	// Capture the mode once: an unfinished setup cannot gain replacement
	// authority merely by running past its original observation deadline.
	replacement := !time.Now().Before(scope.Until)
	s, err := store.OpenWithBusyTimeout(scope.StorePath, cfg.Store.EffectiveBusyTimeoutMs())
	if err != nil {
		return mcp.Options{}, noClose, fmt.Errorf("Cursor MCP store unavailable")
	}
	var verifierAbandoned atomic.Bool
	closeStore := func() {
		if verifierAbandoned.Load() {
			// Close may wait for an in-flight SQL read. Reap this private
			// handle after the bounded caller has returned.
			go s.Close()
			return
		}
		s.Close()
	}
	binding := func() (store.Spawn, store.CursorRuntime, error) {
		row, b, err := scope.Binding(s)
		if err == nil && replacement && (b.SessionID == "" || row.SessionID != b.SessionID) {
			return store.Spawn{}, store.CursorRuntime{}, fmt.Errorf("Cursor MCP session unpublished")
		}
		return row, b, err
	}
	verifyOnce := func() error {
		row, b, err := binding()
		if err != nil {
			return err
		}
		if err = cursorhost.VerifyRuntime(b, false); err != nil {
			return err
		}
		if err = cursorhost.VerifyPane(s, row, cfg); err != nil {
			return err
		}
		_, b, err = binding()
		if err != nil {
			return err
		}
		return cursorhost.VerifyRuntime(b, false)
	}
	// Published replacement checks have only the existing two-query work
	// allowance. Each protocol check is independently bounded; the original
	// observation and its acknowledgement deadline are never renewed.
	verify := func() error {
		until := scope.Until
		if replacement {
			until = time.Now().Add(2 * (cfg.Tmux.EffectiveQueryTimeout() + cfg.Tmux.EffectivePipeCloseWait()))
		}
		err := cursorhost.VerifyGuidanceOwnership(ctx, until, verifyOnce)
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			verifierAbandoned.Store(true)
		}
		return err
	}
	if err = verify(); err != nil {
		closeStore()
		return mcp.Options{}, noClose, fmt.Errorf("Cursor MCP ownership unavailable")
	}
	instructions, err := helptext.Plain()
	if err != nil {
		closeStore()
		return mcp.Options{}, noClose, fmt.Errorf("Cursor MCP guidance unavailable")
	}
	return mcp.Options{Instructions: instructions, Initialized: func() error {
		if err := verify(); err != nil {
			return fmt.Errorf("Cursor MCP ownership retired")
		}
		return scope.AcknowledgeContext(ctx)
	}}, closeStore, nil
}

// cursorMCPScope checks private routing before run opens any client, so a
// malformed scoped invocation cannot create or fall back to an ambient store.
// The handler reuses it before checking protected launch and kernel evidence.
func cursorMCPScope(o clisetup.Overrides) (*cursormcp.Scope, error) {
	raw, present := os.LookupEnv(cursormcp.ScopeEnv)
	if !present {
		return nil, nil
	}
	scope, err := cursormcp.Parse(raw)
	if err != nil || o.StorePath != scope.StorePath || !o.CreateIfMissingSet || o.CreateIfMissing || os.Getenv("HOME") != scope.Home || os.Getenv("AGENT_DIRECTOR_INSTANCE_ID") != scope.Parent || os.Getenv("AGENT_DIRECTOR_AGENT") != "cursor" {
		return nil, fmt.Errorf("Cursor MCP scope invalid")
	}
	selected, _, _ := strings.Cut(os.Getenv("TMUX"), ",")
	if selected != scope.Socket {
		return nil, fmt.Errorf("Cursor MCP route invalid")
	}
	return &scope, nil
}

// mcpClientOptions returns the pkg/api.Options of the MCP dispatcher's Client:
// clisetup.APIOptions(o), the options setupClient's Client is built from, so
// the --store-path, --tmux-command and --create-if-missing overrides in o
// reach the MCP tools (b.wb7, b.78b), and CreateIfMissing is true unless o
// turns it off, so serve can create the store on first run. Logger stays nil
// so the verbs that still log (Spawn, Resume, FindMissing, Expire) are silent
// for MCP; Kill has no logger path at all (SR-6.3).
func mcpClientOptions(o clisetup.Overrides) pkgapi.Options {
	opts := clisetup.APIOptions(o)
	opts.Logger = nil // intentional: logging verbs are silent on MCP; kill has no logger path (Pin H4)
	return opts
}

// newSignalCtx returns a context that is canceled when the process
// receives SIGINT or SIGTERM. Callers MUST defer the returned stop so
// the ctx is canceled (and signal handlers removed) on normal exit too.
//
// Extracted as a package-level helper so the signal wiring is unit-
// testable without spawning a subprocess.
func newSignalCtx() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

// newMCPLogger routes MCP operational diagnostics to the configured
// error log. Stdout is reserved for the JSON-RPC transport, so the
// log destination must NOT be stdout.
//
// cfg is passed directly from runOrdinary() (Pin H6 — no Client.Config() accessor).
func newMCPLogger(cfg config.Config) *log.Logger {
	dest := io.Writer(os.Stderr)
	if cfg.Log.ErrorLogPath != "" {
		if f, err := os.OpenFile(cfg.Log.ErrorLogPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
			dest = f
		}
	}
	return log.New(dest, "agent-director-mcp ", log.LstdFlags)
}

// serveFlagSet defines serve's flags for both global scanning and the handler.
func serveFlagSet(stdioFlag *bool) *flag.FlagSet {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.BoolVar(stdioFlag, "stdio", false, "enter the stdio MCP loop")
	fs.VisitAll(clisetup.TrackSingleFlag)
	return fs
}
