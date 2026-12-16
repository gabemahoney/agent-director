package adminapi

import (
	"context"
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/layout"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/trail"
)

// PIDNamespaceForgetRefusal is the operator-only namespace safety refusal.
// It does not change any lifecycle verb's error category or cause.
type PIDNamespaceForgetRefusal struct {
	Reason string `json:"reason"`
}

func (r *PIDNamespaceForgetRefusal) Error() string {
	return "pid namespace forget refused: " + r.Reason + "; see docs/operator-actions.md \"After a container or pod restart\""
}

// Is identifies this administrator-only category through wrapped errors.
func (r *PIDNamespaceForgetRefusal) Is(target error) bool {
	_, ok := target.(*PIDNamespaceForgetRefusal)
	return ok
}

// ForgetPIDNamespaceOptions selects the operator's namespace repair (b.fcp).
type ForgetPIDNamespaceOptions struct {
	PIDNamespace string
	CheckOnly    bool
}

// ForgetPIDNamespaceResult separates the rows matched from those changed:
// check-only reports matches but clears no rows. CountsByRole and InstanceIDs
// describe matches; collections are never null.
type ForgetPIDNamespaceResult struct {
	PIDNamespace      string         `json:"pid_namespace"`
	CheckOnly         bool           `json:"check_only"`
	MatchedRows       int            `json:"matched_rows"`
	ClearedRows       int            `json:"cleared_rows"`
	CountsByRole      map[string]int `json:"counts_by_role"`
	InstanceIDs       []string       `json:"instance_ids"`
	SkippedOtherUsers int            `json:"skipped_other_users"`
}

// CheckPIDNamespaceSyntax checks the lexical flag value without reading any
// process or filesystem fact. The CLI maps this error to ErrInvalidFlags.
func CheckPIDNamespaceSyntax(namespace string) error {
	if strings.HasPrefix(namespace, "pid:[") && strings.HasSuffix(namespace, "]") {
		digits := namespace[len("pid:[") : len(namespace)-1]
		if digits != "" {
			valid := true
			for i := range digits {
				valid = valid && digits[i] >= '0' && digits[i] <= '9'
			}
			if valid {
				return nil
			}
		}
	}
	return errors.New("--pid-namespace is required in the form pid:[<digits>]")
}

// ForgetPIDNamespace performs an operator-authorized repair only after the
// namespace and visible process inventory pass. Check-only reads a disposable
// snapshot; the real repair requires an existing store and clears all roles.
// Every admitted real attempt is audited, fail-soft, including refusals.
func ForgetPIDNamespace(ctx context.Context, dbPath string, options ForgetPIDNamespaceOptions) (result ForgetPIDNamespaceResult, resultErr error) {
	result = ForgetPIDNamespaceResult{
		PIDNamespace: options.PIDNamespace,
		CheckOnly:    options.CheckOnly,
		CountsByRole: map[string]int{},
		InstanceIDs:  []string{},
	}
	if err := CheckPIDNamespaceSyntax(options.PIDNamespace); err != nil {
		return result, err
	}
	if !options.CheckOnly {
		defer func() { emitPIDNamespaceForget(result, resultErr) }()
	}
	refuse := func(reason string) (ForgetPIDNamespaceResult, error) {
		return result, &PIDNamespaceForgetRefusal{Reason: reason}
	}
	if runtime.GOOS != "linux" {
		return refuse("unsupported_platform")
	}
	self, known := pidNamespaceSelf()
	if !known || self == "" {
		return refuse("own_namespace_unreadable")
	}
	if self == options.PIDNamespace {
		return refuse("own_namespace")
	}
	scan, err := pidNamespaceScanner(ctx, options.PIDNamespace)
	if err != nil {
		return refuse("inventory_unreadable")
	}
	result.SkippedOtherUsers = scan.SkippedOtherUsers
	if len(scan.LivePIDs) > 0 {
		return refuse("namespace_live")
	}
	if len(scan.UnverifiablePIDs) > 0 {
		return refuse("process_namespace_unreadable")
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	// Configuration and all store access follow the safety checks. No Client
	// is constructed: even its open could create state or alter source mode.
	cfg, err := config.LoadForClient(layout.DisplayConfigPath, dbPath != "")
	if err != nil {
		return result, err
	}
	if dbPath == "" {
		if !cfg.Store.DbPathSet {
			if err := store.CheckOldLayout(); err != nil {
				return result, err
			}
		}
		dbPath, err = cfg.Store.EffectiveDbPath()
		if err != nil {
			return result, err
		}
	}
	dbPath, err = layout.ExpandTilde(dbPath)
	if err != nil {
		return result, err
	}
	dbPath, err = filepath.Abs(dbPath)
	if err != nil {
		return result, err
	}
	var counts store.BusySendPIDNamespaceCounts
	if options.CheckOnly {
		counts, err = store.CountBusySendPIDNamespaceSnapshot(ctx, dbPath, options.PIDNamespace, cfg.Store.EffectiveBusyTimeoutMs())
	} else {
		var st *store.Store
		st, err = store.OpenWithBusyTimeout(dbPath, cfg.Store.EffectiveBusyTimeoutMs())
		if err == nil {
			counts, err = st.ForgetBusySendPIDNamespace(ctx, options.PIDNamespace)
			err = errors.Join(err, st.Close())
		}
	}
	if errors.Is(err, store.ErrBusySendPIDNamespaceLeaseHeld) {
		return refuse("namespace_live")
	}
	if counts.CountsByRole != nil {
		result.MatchedRows, result.ClearedRows = counts.MatchedRows, counts.ClearedRows
		result.CountsByRole, result.InstanceIDs = counts.CountsByRole, counts.InstanceIDs
	}
	return result, err
}

// emitPIDNamespaceForget collects caller identity inside AD, never from
// request parameters. Audit failure does not change the repair's outcome.
func emitPIDNamespaceForget(result ForgetPIDNamespaceResult, err error) {
	outcome, reason := "cleared", ""
	if err != nil {
		outcome, reason = "failed", "store_failed"
		var refusal *PIDNamespaceForgetRefusal
		if errors.As(err, &refusal) {
			outcome, reason = "refused", refusal.Reason
		}
	}
	hostname, _ := os.Hostname()
	username := ""
	if u, err := user.Current(); err == nil {
		username = u.Username
	}
	_ = trail.Emit(context.Background(), "ad.admin.forget_pid_namespace", map[string]any{
		"source":              "ad_admin",
		"pid_namespace":       result.PIDNamespace,
		"outcome":             outcome,
		"reason":              reason,
		"matched_rows":        result.MatchedRows,
		"cleared_rows":        result.ClearedRows,
		"counts_by_role":      result.CountsByRole,
		"instance_ids":        result.InstanceIDs,
		"skipped_other_users": result.SkippedOtherUsers,
		"caller_process":      filepath.Base(os.Args[0]),
		"pid":                 os.Getpid(),
		"hostname":            hostname,
		"user":                username,
	})
}
