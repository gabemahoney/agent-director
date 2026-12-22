package errnames_test

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/internal/adminapi"
	"github.com/gabemahoney/agent-director/internal/clisetup"
	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
	"github.com/gabemahoney/agent-director/pkg/api/errnames"
	"github.com/gabemahoney/agent-director/pkg/api/manifest"
)

// TestClassifyKnown verifies that Classify correctly identifies every
// entry in Catalog when the sentinel is wrapped with %w.
func TestClassifyKnown(t *testing.T) {
	for _, entry := range errnames.Catalog {
		entry := entry // capture loop var
		t.Run(entry.Name, func(t *testing.T) {
			wrapped := fmt.Errorf("%w: some context", entry.Err)
			name, desc := errnames.Classify(wrapped)
			if name != entry.Name {
				t.Errorf("Classify(%q wrapped): name = %q, want %q", entry.Name, name, entry.Name)
			}
			if desc != wrapped.Error() {
				t.Errorf("Classify(%q wrapped): description = %q, want %q", entry.Name, desc, wrapped.Error())
			}
			if entry.Name == "ErrPermissionRulesRefused" && !strings.Contains(entry.Description, "A configuration error: retrying without an operator change gives the same result.") {
				t.Errorf("catalog lost the operator configuration refusal: %q", entry.Description)
			}
			// b.tnw: keep the repair advice pinned beside the API recovery follows.
			if entry.Name == "ErrTemplateUnreadable" && !strings.Contains(entry.Description, "fix the file and retry") {
				t.Errorf("catalog lost the Template read-repair advice: %q", entry.Description)
			}
			if entry.Name == "ErrAgentSettingRefused" {
				const want = "A Template setting was refused. err_details gives the setting and reason. For unknown_value, fix the setting in the Template. For not_accepted_by_model or acceptance_unknown, choose a model known to accept the setting or change the Template. An unchanged retry is refused again. Nothing was written or launched."
				if entry.Description != want {
					t.Errorf("catalog setting contract = %q; want %q", entry.Description, want)
				}
			}
			if entry.Name == "ErrLaunchGuardRefused" {
				const want = "The required launch guard could not be checked; the description names the problem kind and, where known, a source line number, never file content, paths or child output. A configuration error: retrying without an operator change gives the same result. No row, session, trust entry or launch file was written and nothing launched."
				if entry.Description != want {
					t.Errorf("catalog launch guard contract = %q; want %q", entry.Description, want)
				}
			}
			if entry.Name == "ErrDeliveryMissing" {
				const want = "Claude requires delivery: state busy_send or typed in the Template or on the call; a resume with no Template on record needs it on the call. Nothing was written or launched; no err_details."
				if entry.Description != want {
					t.Errorf("catalog delivery contract = %q; want %q", entry.Description, want)
				}
			}
		})
	}
}

// TestClassifyAgentErrors: the agent errors pkg/api re-exports classify
// under their own names, wrapped as callers meet them (SR-1.6).
func TestClassifyAgentErrors(t *testing.T) {
	for name, sentinel := range map[string]error{
		"ErrDeliveryUnsupported":    api.ErrDeliveryUnsupported,
		"ErrDeliveryMissing":        api.ErrDeliveryMissing,
		"ErrAgentMissing":           api.ErrAgentMissing,
		"ErrAgentInvalid":           api.ErrAgentInvalid,
		"ErrAgentArgsMismatch":      api.ErrAgentArgsMismatch,
		"ErrAgentSettingRefused":    api.ErrAgentSettingRefused,
		"ErrPermissionsUnsupported": api.ErrPermissionsUnsupported,
		"ErrTemplateAgentMissing":   api.ErrTemplateAgentMissing,
		"ErrHostCredentialMissing":  api.ErrHostCredentialMissing,
		"ErrPermissionRulesRefused": api.ErrPermissionRulesRefused,
		"ErrLaunchGuardRefused":     api.ErrLaunchGuardRefused,
	} {
		t.Run(name, func(t *testing.T) {
			if got, _ := errnames.Classify(fmt.Errorf("%w: context", sentinel)); got != name {
				t.Errorf("Classify(%s) = %q, want %q", name, got, name)
			}
		})
	}
}

// TestClassifyUnknown verifies that an unrecognized error collapses to
// "ErrInternal" with the original error message as description.
func TestClassifyUnknown(t *testing.T) {
	err := errors.New("something completely unexpected")
	if name, desc := errnames.Classify(err); name != "ErrInternal" || desc != err.Error() {
		t.Errorf("Classify(%q) = (%q, %q), want (%q, %q)", err, name, desc, "ErrInternal", err.Error())
	}
}

// TestClassifyTemplateUnreadable covers b.tnw: a Template read refusal must
// remain actionable to CLI and MCP callers instead of becoming ErrInternal.
func TestClassifyTemplateUnreadable(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir, err := config.EnsureTemplatesDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "UNREADABLE.toml"), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err = config.LoadTemplate("UNREADABLE")
	if err == nil {
		t.Fatal("LoadTemplate accepted a directory; want a read refusal")
	}
	if name, desc := errnames.Classify(err); name != "ErrTemplateUnreadable" || desc != err.Error() {
		t.Errorf("Classify = (%q, %q); want (ErrTemplateUnreadable, %q)", name, desc, err)
	}
}

// TestClassifyNewSchemaRefusal is the b.x8s regression: api.New's refusal of a
// newer or older store schema classifies as the CLI names it, not ErrInternal.
func TestClassifyNewSchemaRefusal(t *testing.T) {
	for _, tc := range []struct {
		want        string
		userVersion int
	}{
		{"ErrSchemaMismatch", 99},
		{"ErrSchemaMigrationRequired", 1},
	} {
		t.Run(tc.want, func(t *testing.T) {
			dir := t.TempDir()
			dbPath := filepath.Join(dir, "state.db")
			apitest.SeedStore(t, dbPath)
			db, err := sql.Open("sqlite", dbPath)
			if err != nil {
				t.Fatalf("sql.Open: %v", err)
			}
			if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version = %d", tc.userVersion)); err != nil {
				t.Fatalf("stamp user_version: %v", err)
			}
			_ = db.Close()

			c, err := api.New(api.Options{StorePath: dbPath, ConfigPath: filepath.Join(dir, "absent.toml")})
			if c != nil {
				_ = c.Close()
				t.Fatalf("api.New on a user_version %d store succeeded; want a schema refusal", tc.userVersion)
			}
			if name, desc := errnames.Classify(err); name != tc.want || desc != err.Error() {
				t.Errorf("Classify(%q) = (%q, %q), want (%q, %q)", err, name, desc, tc.want, err.Error())
			}
		})
	}
}

// TestClassifyOldLayout: ErrOldLayout resolves from the store's sentinel, bare
// or wrapped, from clisetup's and from pkg/api's re-export of it, all the same
// value, as the schema errors do (P-88).
func TestClassifyOldLayout(t *testing.T) {
	if clisetup.ErrOldLayout != store.ErrOldLayout || api.ErrOldLayout != store.ErrOldLayout {
		t.Fatalf("ErrOldLayout sentinels differ: clisetup %p, api %p, store %p",
			clisetup.ErrOldLayout, api.ErrOldLayout, store.ErrOldLayout)
	}
	for name, err := range map[string]error{
		"store bare":          store.ErrOldLayout,
		"store wrapped":       fmt.Errorf("open: %w", fmt.Errorf("%w: detail", store.ErrOldLayout)),
		"clisetup":            clisetup.ErrOldLayout,
		"api":                 api.ErrOldLayout,
		"NewOpenError":        clisetup.NewOpenError(fmt.Errorf("%w: detail", store.ErrOldLayout)),
		"NewOpenError of api": clisetup.NewOpenError(fmt.Errorf("%w: detail", api.ErrOldLayout)),
	} {
		t.Run(name, func(t *testing.T) {
			if got, desc := errnames.Classify(err); got != "ErrOldLayout" || desc != err.Error() {
				t.Errorf("Classify(%q) = (%q, %q), want (%q, %q)", err, got, desc, "ErrOldLayout", err.Error())
			}
		})
	}
}

// TestClassifyOpenError: setup names shield named causes through single and
// joined wrappers without preempting unrelated names (b.vma, b.cm7, b.j8z).
func TestClassifyOpenError(t *testing.T) {
	// b.j8z: a real reload failure has its own direct Go name, while setup
	// owns the outer category and a retained delegated outcome owns its name.
	path := filepath.Join(t.TempDir(), "config.toml")
	apitest.WriteKeysConfig(t, path, apitest.ConfigKeys{RelayTimeoutSeconds: -1})
	client, reloadErr := api.New(api.Options{ConfigPath: path, StorePath: filepath.Join(t.TempDir(), "absent.db")})
	if client != nil {
		_ = client.Close()
		t.Fatal("refused config returned a Client")
	}
	for _, err := range []error{reloadErr, fmt.Errorf("caller: %w", reloadErr)} {
		if name, desc := errnames.Classify(err); name != "ErrConfigMalformed" || desc != err.Error() {
			t.Fatalf("config refusal = (%q, %q); want (ErrConfigMalformed, %q)", name, desc, err.Error())
		}
	}
	for _, tc := range []struct {
		want string
		open error
	}{
		{"ErrConfigMalformed", &clisetup.OpenError{Name: "ErrConfigMalformed", Err: errors.New("the cause")}},
		{"ErrStoreOpen", &clisetup.OpenError{Name: "ErrStoreOpen", Err: errors.New("the cause")}},
		{"ErrStoreOpen", clisetup.NewOpenError(reloadErr)},
		{"ErrSchemaMismatch", clisetup.NewOpenError(fmt.Errorf("%w: found user_version=99, want 7", store.ErrSchemaMismatch))},
		{"ErrSchemaMigrationRequired", clisetup.NewOpenError(fmt.Errorf("%w: state.db is schema v1", store.ErrSchemaMigrationRequired))},
		{"ErrOldLayout", clisetup.NewOpenError(fmt.Errorf("%w: ~/.agent-director is present, ~/.config/agent-director is not", store.ErrOldLayout))},
	} {
		t.Run(tc.want, func(t *testing.T) {
			for _, wrapped := range []error{tc.open, fmt.Errorf("caller: %w", tc.open), errors.Join(tc.open, nil), errors.Join(errors.New("other failure"), tc.open)} {
				name, desc := errnames.Classify(wrapped)
				if name != tc.want || desc != wrapped.Error() {
					t.Errorf("Classify = (%q, %q), want (%q, %q)", name, desc, tc.want, wrapped.Error())
				}
				retained := retainedSetupError{wrapped}
				if name, desc := errnames.Classify(retained); name != retained.ErrorName() || desc != retained.Error() {
					t.Errorf("delegated outcome = (%q, %q); want (%q, %q)", name, desc, retained.ErrorName(), retained.Error())
				}
			}
		})
	}
	// Joins visit each branch in order; a later setup error must not override
	// an earlier config or delegated name.
	open := clisetup.NewOpenError(reloadErr)
	for _, cause := range []error{reloadErr, retainedSetupError{open}} {
		joined := errors.Join(cause, open)
		want, _ := errnames.Classify(cause)
		if name, desc := errnames.Classify(joined); name != want || desc != joined.Error() {
			t.Errorf("joined outcome = (%q, %q); want (%q, %q)", name, desc, want, joined.Error())
		}
	}
	// Plain setup errors must not preempt independent forwarded names or
	// change the catalog's ordering when no branch supplies a name.
	plainOpen := clisetup.NewOpenError(errors.New("disk"))
	for _, tc := range []struct {
		label string
		err   error
		name  string
		desc  string
	}{
		{"forwarded name", errors.Join(plainOpen, retainedSetupError{errors.New("remote")}), "ErrRetainedOutcome", "disk\nremote"},
		{"custom As name", errors.Join(plainOpen, retainedSetupAsError{errors.New("remote")}), "ErrRetainedOutcome", "disk\nremote"},
		{"catalog ordering", errors.Join(api.ErrInvalidFlags, plainOpen), "ErrInvalidFlags", "ErrInvalidFlags\ndisk"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			if name, desc := errnames.Classify(tc.err); name != tc.name || desc != tc.desc {
				t.Errorf("Classify = (%q, %q); want (%q, %q)", name, desc, tc.name, tc.desc)
			}
		})
	}
	// A setup error's cause is searched for a name once, like errors.As does,
	// before the next joined branch gets its turn.
	probe := &nameProbe{error: errors.New("probe")}
	joined := errors.Join(clisetup.NewOpenError(probe), retainedSetupError{errors.New("remote")})
	if name, _ := errnames.Classify(joined); name != "ErrRetainedOutcome" || probe.nameAsks != 1 {
		t.Errorf("Classify = %q after %d name lookups in the setup cause; want ErrRetainedOutcome after 1", name, probe.nameAsks)
	}
}

// nameProbe counts how often a name lookup reaches it and supplies none.
type nameProbe struct {
	error
	nameAsks int
}

func (p *nameProbe) As(target any) bool {
	if _, ok := target.(*interface{ ErrorName() string }); ok {
		p.nameAsks++
	}
	return false
}

type retainedSetupError struct{ error }

func (retainedSetupError) ErrorName() string { return "ErrRetainedOutcome" }
func (e retainedSetupError) Unwrap() error   { return e.error }

type retainedSetupAsError struct{ error }

func (e retainedSetupAsError) As(target any) bool {
	if named, ok := target.(*interface{ ErrorName() string }); ok {
		*named = retainedSetupError{e.error}
		return true
	}
	return false
}

// TestClassifyNil verifies that Classify(nil) returns empty strings.
func TestClassifyNil(t *testing.T) {
	name, desc := errnames.Classify(nil)
	if name != "" || desc != "" {
		t.Errorf("Classify(nil) = (%q, %q), want (\"\", \"\")", name, desc)
	}
}

// TestTrimNamePrefix is table-driven, covering the four documented cases.
func TestTrimNamePrefix(t *testing.T) {
	cases := []struct {
		desc        string
		name        string
		description string
		want        string
	}{
		{
			desc:        "with prefix",
			name:        "ErrCwdMissing",
			description: "ErrCwdMissing: cwd is required",
			want:        "cwd is required",
		},
		{
			desc:        "without prefix",
			name:        "ErrCwdMissing",
			description: "cwd is required",
			want:        "cwd is required",
		},
		{
			desc:        "prefix only (no remainder)",
			name:        "ErrFoo",
			description: "ErrFoo:",
			want:        "",
		},
		{
			desc:        "empty description",
			name:        "ErrFoo",
			description: "",
			want:        "",
		},
		{
			desc:        "prefix with leading space in remainder",
			name:        "ErrCwdNotAPath",
			description: "ErrCwdNotAPath:   extra spaces",
			want:        "extra spaces",
		},
		{
			desc:        "different name does not strip",
			name:        "ErrFoo",
			description: "ErrBar: some message",
			want:        "ErrBar: some message",
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.desc, func(t *testing.T) {
			got := errnames.TrimNamePrefix(tc.name, tc.description)
			if got != tc.want {
				t.Errorf("TrimNamePrefix(%q, %q) = %q, want %q", tc.name, tc.description, got, tc.want)
			}
		})
	}
}

// TestCatalogNonEmpty ensures the Catalog has at least one entry
// (guards against an accidental empty initialization).
func TestCatalogNonEmpty(t *testing.T) {
	if len(errnames.Catalog) == 0 {
		t.Fatal("errnames.Catalog is empty")
	}
}

// The administrator's existing typed refusal is catalogued without adding
// a public sentinel or a callable Client/MCP verb error.
func TestClassifyJournalRefusalAdministratorOnly(t *testing.T) {
	const name = "ErrJournalMigrationRefused"
	refusal := &adminapi.JournalRefusal{Reason: "owned mutator still live", Action: "retain maintenance boundary"}
	for _, err := range []error{refusal, fmt.Errorf("administrator: %w", refusal)} {
		got, description := errnames.Classify(err)
		if got != name || description != err.Error() {
			t.Errorf("Classify(%v) = (%q, %q); want %q with original detail", err, got, description, name)
		}
		var detail *adminapi.JournalRefusal
		if !errors.As(err, &detail) || detail != refusal {
			t.Errorf("typed refusal detail lost: %v", err)
		}
	}
	for _, verb := range manifest.CallableVerbs() {
		if slices.Contains(verb.ErrorNames, name) {
			t.Errorf("administrator refusal leaked into callable verb %s", verb.Name)
		}
	}
	exported, err := errnames.ScanExportedSentinels("../")
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(exported, name) {
		t.Fatal("administrator refusal gained a public API sentinel")
	}
}

// b.fcp: the repair's typed refusal is catalogued for admin JSON envelopes,
// without becoming a public lifecycle error or manifest capability.
func TestClassifyPIDNamespaceForgetRefusalAdministratorOnly(t *testing.T) {
	const name = "ErrPIDNamespaceForgetRefused"
	refusal := &adminapi.PIDNamespaceForgetRefusal{Reason: "namespace_live"}
	for _, err := range []error{refusal, fmt.Errorf("administrator: %w", refusal)} {
		got, description := errnames.Classify(err)
		if got != name || description != err.Error() {
			t.Errorf("Classify(%v) = (%q, %q); want %q with original detail", err, got, description, name)
		}
	}
	for _, verb := range manifest.CallableVerbs() {
		if verb.Name == "forget-pid-namespace" || slices.Contains(verb.ErrorNames, name) {
			t.Errorf("namespace repair leaked into callable verb %s", verb.Name)
		}
	}
	exported, err := errnames.ScanExportedSentinels("../")
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(exported, name) {
		t.Fatal("admin refusal gained a public API sentinel")
	}
}
