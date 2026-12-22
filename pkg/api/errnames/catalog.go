package errnames

import (
	"errors"
	"strings"

	"github.com/gabemahoney/agent-director/internal/adminapi"
	"github.com/gabemahoney/agent-director/internal/clisetup"
	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/probe"
	"github.com/gabemahoney/agent-director/internal/spawn"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/tmux"
	api "github.com/gabemahoney/agent-director/pkg/api"
)

// Entry pairs an err_name string with its sentinel or typed error category.
// Catalog is walked via errors.Is, so %w-wrapped errors are matched
// correctly.
type Entry struct {
	Name string
	Err  error
	// Description is optional agent-neutral text for the generated catalog.
	Description string
}

// errInternal is the sentinel Catalog pairs with ErrInternal (b.cm7). No error
// wraps it: an error is ErrInternal because it matches no other entry
// (Classify's fallback), never through errors.Is.
var errInternal = errors.New("ErrInternal")

// Catalog is the canonical err_name lookup table for all agent-director
// error paths. The CLI's Classify and the MCP server's classifyDispatchError
// consume this table — there is exactly one source of truth.
//
// Ordering is preserved from the original cmd/agent-director/errnames.go
// errCatalog for diff hygiene; no current entry wraps another, so
// first-match order is not load-bearing today.
//
// Entries MUST match the declared errors in pkg/api and internal/* packages,
// including the separate administrator's typed refusals. No admin-only entry
// adds an error to a public verb. There is intentionally no parallel list:
// this Catalog IS the single declaration point for err_name strings.
// Coherence with pkg/api sentinel variables is enforced by
// pkg/api/errnames/catalog_test.go and the full test suite (Task 6, ib).
// See also the cross-reference comment in pkg/api/errors.go.
//
// Design note (Task 6, subtask 9f): Option 1 (declare sentinels directly
// from Catalog rows) was evaluated and rejected — pkg/api/errnames imports
// pkg/api for the API-level sentinels; if pkg/api also imported
// pkg/api/errnames to re-export from the Catalog, the import cycle would be
// unresolvable. Option 2 (annotation + coherence test) is used instead.
var Catalog = []Entry{
	{Name: "ErrCwdMissing", Err: spawn.ErrCwdMissing},
	{Name: "ErrCwdNotAPath", Err: spawn.ErrCwdNotAPath},
	{Name: "ErrCwdNotFound", Err: spawn.ErrCwdNotFound},
	{Name: "ErrCwdNotADirectory", Err: spawn.ErrCwdNotADirectory},
	{Name: "ErrRelayModeInvalid", Err: spawn.ErrRelayModeInvalid},
	{Name: "ErrSpawnDeniedFlag", Err: spawn.ErrSpawnDeniedFlag},
	{Name: "ErrReservedEnvKey", Err: spawn.ErrReservedEnvKey},
	{Name: "ErrExperimentalAgentDisabled", Err: spawn.ErrExperimentalAgentDisabled},
	{Name: "ErrAgentCapabilityUnsupported", Err: spawn.ErrAgentCapabilityUnsupported},
	{Name: "ErrModelMissing", Err: spawn.ErrModelMissing},
	{Name: "ErrAgentSettingRefused", Err: spawn.ErrAgentSettingRefused, Description: "A Template setting was refused. err_details gives the setting and reason. For unknown_value, fix the setting in the Template. For not_accepted_by_model or acceptance_unknown, choose a model known to accept the setting or change the Template. An unchanged retry is refused again. Nothing was written or launched."},
	{Name: "ErrHostCredentialMissing", Err: spawn.ErrHostCredentialMissing, Description: "A required host credential is unset or empty in agent-director's own environment; the launch refuses before mutation."},
	{Name: "ErrPermissionRulesRefused", Err: spawn.ErrPermissionRulesRefused, Description: "The operator's configured permission rules for this launch were refused; the description names the problem kind and, where known, the rule's position, never the rules. A configuration error: retrying without an operator change gives the same result. Refusal writes none of agent-director's launch resources: no row, session, trust entry or launch file."},
	{Name: "ErrLaunchGuardRefused", Err: spawn.ErrLaunchGuardRefused, Description: "The required launch guard could not be checked; the description names the problem kind and, where known, a source line number, never file content, paths or child output. A configuration error: retrying without an operator change gives the same result. No row, session, trust entry or launch file was written and nothing launched."},
	{Name: "ErrAgentMissing", Err: spawn.ErrAgentMissing},
	{Name: "ErrAgentInvalid", Err: spawn.ErrAgentInvalid},
	{Name: "ErrAgentArgsMismatch", Err: spawn.ErrAgentArgsMismatch},
	{Name: "ErrPermissionsUnsupported", Err: spawn.ErrPermissionsUnsupported},
	{Name: "ErrInstanceIdCollision", Err: spawn.ErrInstanceIdCollision},
	{Name: "ErrTmuxSessionNameEmpty", Err: spawn.ErrTmuxSessionNameEmpty},
	{Name: "ErrTmuxSessionNameInvalid", Err: spawn.ErrTmuxSessionNameInvalid},
	{Name: "ErrTmuxSessionNameTooLong", Err: spawn.ErrTmuxSessionNameTooLong},
	{Name: "ErrSpawnNotFound", Err: store.ErrSpawnNotFound},
	{Name: "ErrTmuxNotAvailable", Err: tmux.ErrTmuxNotAvailable},
	{Name: "ErrTmuxSessionCreate", Err: tmux.ErrTmuxSessionCreate},
	// ErrTmuxListPanesFailed is intentionally absent: the pane listing is
	// called (SR-3.7), but its failures are always converted to a lookup
	// outcome and never reach callers (SR-1.1).
	{Name: "ErrTmuxSendKeys", Err: tmux.ErrTmuxSendKeys},
	{Name: "ErrTmuxCaptureFailed", Err: tmux.ErrTmuxCaptureFailed},
	{Name: "ErrTmuxUnresponsive", Err: tmux.ErrTmuxUnresponsive},
	{Name: "ErrTmuxSessionConflict", Err: tmux.ErrTmuxSessionConflict},
	{Name: "ErrTmuxKillFailed", Err: tmux.ErrTmuxKillFailed},
	{Name: "ErrSpawnNotInteractive", Err: api.ErrSpawnNotInteractive},
	{Name: "ErrRowChanged", Err: api.ErrRowChanged, Description: "if_row_version differs from the current row version; nothing was sent or killed. err_details carries the current row_version and raw state, including for a finished row."},
	{Name: "ErrSendKeysWhileRelayed", Err: api.ErrSendKeysWhileRelayed},
	{Name: "ErrSpawnNotPausable", Err: api.ErrSpawnNotPausable},
	{Name: "ErrPauseTimeout", Err: api.ErrPauseTimeout},
	{Name: "ErrSubmissionUnconfirmed", Err: api.ErrSubmissionUnconfirmed},
	{Name: "ErrDeliveryUnsupported", Err: api.ErrDeliveryUnsupported},
	{Name: "ErrDeliveryMissing", Err: api.ErrDeliveryMissing, Description: "Claude requires delivery: state busy_send or typed in the Template or on the call; a resume with no Template on record needs it on the call. Nothing was written or launched; no err_details."},
	{Name: "ErrCantSend", Err: api.ErrCantSend},
	{Name: "ErrSendAcceptedForceFailed", Err: api.ErrSendAcceptedForceFailed},
	{Name: "ErrListInvalidLabel", Err: api.ErrListInvalidLabel},
	{Name: "ErrTemplateNameUnsafe", Err: config.ErrTemplateNameUnsafe},
	{Name: "ErrTemplateNotFound", Err: config.ErrTemplateNotFound},
	{Name: "ErrTemplateUnreadable", Err: config.ErrTemplateUnreadable, Description: "The named Template exists but cannot be read (for example, because of its permissions). Nothing was written or launched; fix the file and retry."},
	{Name: "ErrTemplateMalformed", Err: config.ErrTemplateMalformed},
	{Name: "ErrTemplateExists", Err: config.ErrTemplateExists},
	{Name: "ErrTemplateAgentMissing", Err: config.ErrTemplateAgentMissing},
	{Name: "ErrProbeUnsupported", Err: probe.ErrProbeUnsupported},
	{Name: "ErrSpawnNotResumable", Err: api.ErrSpawnNotResumable},
	{Name: "ErrResumeFromMismatch", Err: api.ErrResumeFromMismatch},
	{Name: "ErrSessionInUse", Err: api.ErrSessionInUse},
	{Name: "ErrNoSessionId", Err: api.ErrNoSessionId},
	{Name: "ErrJsonlMissing", Err: api.ErrJsonlMissing, Description: "The current transcript is unavailable. For Resume From, the Source's current transcript is unavailable, or empty with err_details.cause transcript_empty."},
	{Name: "ErrJsonlNeverWritten", Err: api.ErrJsonlNeverWritten},
	{Name: "ErrRelayModeOff", Err: api.ErrRelayModeOff},
	{Name: "ErrRelayFallenBack", Err: api.ErrRelayFallenBack},
	{Name: "ErrPaneChanged", Err: api.ErrPaneChanged},
	{Name: "ErrPaneAnswerInProgress", Err: api.ErrPaneAnswerInProgress},
	{Name: "ErrClaimTooSoon", Err: api.ErrClaimTooSoon},
	{Name: "ErrDialogMaybeOpen", Err: api.ErrDialogMaybeOpen},
	{Name: "ErrCodexTurnErrored", Err: api.ErrCodexTurnErrored},
	{Name: "ErrInvalidDecision", Err: api.ErrInvalidDecision},
	{Name: "ErrInvalidFlags", Err: api.ErrInvalidFlags},
	{Name: "ErrInvalidNotes", Err: api.ErrInvalidNotes},
	{Name: "ErrTooManyIds", Err: api.ErrTooManyIds},
	{Name: "ErrMissingRequestToken", Err: api.ErrMissingRequestToken},
	{Name: "ErrNoOpenPermissionRequest", Err: store.ErrNoOpenPermissionRequest},
	{Name: "ErrAlreadyDecided", Err: store.ErrAlreadyDecided},
	{Name: "ErrPermissionRequestNotFound", Err: store.ErrPermissionRequestNotFound},
	{Name: "ErrAmbiguousRequest", Err: store.ErrAmbiguousRequest},
	{Name: "ErrStoreBusy", Err: store.ErrStoreBusy},
	// ErrStoreOpen names required HOME-path failures from spawn (reuse included),
	// resume and make-template, as well as Client setup failures. Both use
	// store.ErrStoreOpen, aliased by clisetup, and retain layout.ErrNoHome.
	// ErrConfigMalformed, ErrSchemaMismatch, ErrSchemaMigrationRequired and
	// ErrOldLayout come only from setup: clisetup.Open names them before a
	// verb runs. NewOpenError also names store-open, schema and old-layout
	// failures when serve cannot open its MCP Client. OpenError.Is matches
	// the sentinel its Name names. The schema and old-layout sentinels are
	// the store's own, so a direct api.New refusal classifies identically.
	// A direct api.New config refusal carries ErrorName instead of matching
	// clisetup's sentinel; executable setup retains its own explicit category.
	{Name: "ErrConfigMalformed", Err: clisetup.ErrConfigMalformed},
	{Name: "ErrStoreOpen", Err: clisetup.ErrStoreOpen},
	{Name: "ErrSchemaMismatch", Err: clisetup.ErrSchemaMismatch},
	{Name: "ErrSchemaMigrationRequired", Err: clisetup.ErrSchemaMigrationRequired},
	{Name: "ErrOldLayout", Err: clisetup.ErrOldLayout},
	// The separate administrator command emits this existing typed category.
	// It is not a public Client/MCP verb error or an additional API sentinel.
	{Name: "ErrJournalMigrationRefused", Err: &adminapi.JournalRefusal{}},
	{Name: "ErrVersionInstallRefused", Err: &adminapi.VersionInstallRefusal{}},
	{Name: "ErrPIDNamespaceForgetRefused", Err: &adminapi.PIDNamespaceForgetRefusal{}},
	// ErrUnknownVerb, ErrJSONMarshal and ErrTrailWrite come from no verb
	// handler either: the command binaries write them themselves (a verb the
	// binary does not know; a JSON result the binary cannot write; a trail
	// event agent-director trail-emit cannot write). No error wraps their
	// sentinels, so Classify never gives them; they are catalogued so the TS
	// client knows them (b.cm7).
	{Name: "ErrUnknownVerb", Err: clisetup.ErrUnknownVerb},
	{Name: "ErrJSONMarshal", Err: clisetup.ErrJSONMarshal},
	{Name: "ErrTrailWrite", Err: clisetup.ErrTrailWrite},
	// ErrInternal is the name Classify gives an error that matches no other
	// entry. No error wraps its sentinel, errInternal, so it changes no
	// error's name; it is catalogued so the TS client knows it (b.cm7).
	{Name: "ErrInternal", Err: errInternal},
	// ErrUnknownTool is intentionally absent from this Catalog: it is a
	// dispatch-level MCP error (not a verb-surface error) declared and handled
	// directly in internal/mcp. internal/mcp.classifyDispatchError checks for
	// it before falling back to errnames.Classify, so no catalog entry is
	// needed. Keeping it here would require a catalog entry not backed by any
	// callable verb's ErrorNames, violating the five-way coherence invariant.
}

// Classify returns the canonical err_name and err_description for an error
// returned by a verb handler or api.New. An explicit OpenError category
// takes precedence over a named cause; an outer delegated name is retained.
// It traverses single and joined wrappers in errors.As order, honoring explicit
// setup categories shielding named causes and ErrorName() string, including
// config refusals, then walks Catalog using errors.Is. It returns the first match's name and
// err.Error() as the description.
// Unrecognized errors collapse to "ErrInternal", which Catalog lists with a
// sentinel no error wraps. Production paths do reach this fallback on
// purpose: an error that wraps no catalogued sentinel, such as spawn's
// failed collision pre-check store read
// (spawn.PreCheckReadError), is reported as ErrInternal. ErrInternal is
// listed in no verb's error list; its triggers are stated in the verb's
// description text instead.
func Classify(err error) (name, description string) {
	if err == nil {
		return "", ""
	}
	// A retained newer version can return a name this binary predates. Keep
	// that structured outcome intact instead of classifying it as internal.
	if name, ok := explicitName(err); ok {
		return name, err.Error()
	}
	for _, ec := range Catalog {
		if errors.Is(err, ec.Err) {
			return ec.Name, err.Error()
		}
	}
	return "ErrInternal", err.Error()
}

// explicitName follows errors.As traversal order so setup categories and named
// outcomes have the same precedence through single and multi-error wrappers.
// A setup category only overrides its own named cause; plain setup errors
// remain eligible for the catalog fallback after all forwarded names.
func explicitName(err error) (string, bool) {
	var named interface{ ErrorName() string }
	// Search a setup error's cause once: a named cause keeps the outer category,
	// and a miss lets the next joined branch and the catalog fallback decide.
	if open, ok := err.(*clisetup.OpenError); ok {
		return open.Name, errors.As(open.Err, &named)
	}
	if n, ok := err.(interface{ ErrorName() string }); ok {
		return n.ErrorName(), true
	}
	if as, ok := err.(interface{ As(any) bool }); ok && as.As(&named) {
		return named.ErrorName(), true
	}
	switch e := err.(type) {
	case interface{ Unwrap() error }:
		return explicitName(e.Unwrap())
	case interface{ Unwrap() []error }:
		for _, cause := range e.Unwrap() {
			if name, ok := explicitName(cause); ok {
				return name, true
			}
		}
	}
	return "", false
}

// TrimNamePrefix strips the redundant "ErrName: " prefix from description
// when present, returning the human-readable remainder. Used by the CLI's
// writeApiError so the envelope reads cleanly instead of carrying the
// err_name in both fields.
func TrimNamePrefix(name, description string) string {
	prefix := name + ":"
	if strings.HasPrefix(description, prefix) {
		return strings.TrimSpace(strings.TrimPrefix(description, prefix))
	}
	return description
}
