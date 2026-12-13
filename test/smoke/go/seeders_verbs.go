package smoke_test

// Seeder entries for the verbs that need no tmux session: the launch,
// read, permission and housekeeping verbs (see seeders.go for the spec).

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/pkg/api"
)

func init() {
	busySend := "busy_send"
	seeders["set-notes"] = seederSpec{
		Manifest: mustVerb("set-notes"), SeedKind: seedResumable, SeedID: "smoke-set-notes-id",
		Happy: func(c *api.Client, id string, _ context.Context) (any, error) {
			text := "smoke Notes\n雪"
			return c.SetNotes(api.SetNotesParams{InstanceID: id, Notes: &text})
		},
		Error: func(c *api.Client, _ context.Context) error {
			_, err := c.SetNotes(api.SetNotesParams{})
			return err
		},
	}
	// ── spawn ─────────────────────────────────────────────────────────────
	seeders["spawn"] = seederSpec{
		Manifest: mustVerb("spawn"),
		SeedKind: seedNone, // spawn creates its own row
		SeedID:   "smoke-spawn-id",
		Happy: func(c *api.Client, id string, _ context.Context) (any, error) {
			return c.Spawn(api.SpawnParams{
				InstanceID: id,
				CWD:        "/tmp",
				Agent:      "claude",
				RelayMode:  "off",
				Delivery:   &busySend,
			})
		},
		Error: func(c *api.Client, _ context.Context) error {
			// ErrCwdMissing — empty CWD violates the spawn precondition.
			_, err := c.Spawn(api.SpawnParams{})
			return err
		},
		PreTrust: func(result any) string {
			return result.(api.SpawnResult).PreTrust
		},
	}

	// ── status ────────────────────────────────────────────────────────────
	seeders["status"] = seederSpec{
		Manifest: mustVerb("status"),
		SeedKind: seedPendingLaunch,
		SeedID:   "smoke-status-id",
		Happy: func(c *api.Client, id string, _ context.Context) (any, error) {
			return c.Status(id)
		},
		Error: func(c *api.Client, _ context.Context) error {
			_, err := c.Status(bogusID)
			return err
		},
		LaunchStartedAt: func(result any, _ string) *time.Time {
			return result.(api.StatusResult).LaunchStartedAt
		},
	}

	// ── get ───────────────────────────────────────────────────────────────
	seeders["get"] = seederSpec{
		Manifest: mustVerb("get"),
		SeedKind: seedPendingLaunch,
		SeedID:   "smoke-get-id",
		Happy: func(c *api.Client, id string, _ context.Context) (any, error) {
			return c.Get(id)
		},
		Error: func(c *api.Client, _ context.Context) error {
			_, err := c.Get(bogusID)
			return err
		},
		LaunchStartedAt: func(result any, _ string) *time.Time {
			return result.(api.SpawnRow).LaunchStartedAt
		},
		TmuxSocket: func(result any) string {
			return result.(api.SpawnRow).TmuxSocket
		},
	}

	seeders["get-many"] = seederSpec{
		Manifest: mustVerb("get-many"), SeedKind: seedPendingLaunch, SeedID: "smoke-get-many-id",
		Happy: func(c *api.Client, id string, _ context.Context) (any, error) { return c.GetMany([]string{id}) },
		Error: func(c *api.Client, _ context.Context) error {
			ids := make([]string, 21)
			for i := range ids {
				ids[i] = fmt.Sprintf("many-%02d", i)
			}
			_, err := c.GetMany(ids)
			return err
		},
	}

	// ── list-subagents ────────────────────────────────────────────────────
	seeders["list-subagents"] = seederSpec{
		Manifest: mustVerb("list-subagents"),
		SeedKind: seedSubagentRecord,
		SeedID:   "smoke-list-subagents-id",
		Happy: func(c *api.Client, id string, _ context.Context) (any, error) {
			return c.ListSubagents(id)
		},
		Error: func(c *api.Client, _ context.Context) error {
			_, err := c.ListSubagents(bogusID)
			return err
		},
	}

	// ── decide ────────────────────────────────────────────────────────────
	seeders["decide"] = seederSpec{
		Manifest: mustVerb("decide"),
		SeedKind: seedCheckPermission,
		SeedID:   "smoke-decide-id",
		Happy: func(c *api.Client, id string, _ context.Context) (any, error) {
			// SeedCheckPermission seeds the open row using storefix.TestRequestTokenA.
			return c.Decide(api.DecideParams{
				InstanceID:   id,
				RequestToken: storefix.TestRequestTokenA,
				Decision:     "allow",
			})
		},
		Error: func(c *api.Client, _ context.Context) error {
			// Invalid decision string — triggers ErrInvalidDecision
			// before the store is even hit. Robust against the seeded
			// row's state.
			_, err := c.Decide(api.DecideParams{
				InstanceID: bogusID,
				Decision:   "maybe",
			})
			return err
		},
	}

	// ── get-permission ────────────────────────────────────────────────────
	seeders["get-permission"] = seederSpec{
		Manifest: mustVerb("get-permission"),
		// Reuse the check_permission fixture: it seeds an open row keyed
		// under storefix.TestRequestTokenA, which is exactly what the
		// happy-path GetPermission call resolves.
		SeedKind: seedCheckPermission,
		SeedID:   "smoke-get-permission-id",
		Happy: func(c *api.Client, _ string, _ context.Context) (any, error) {
			return c.GetPermission(api.GetPermissionParams{
				RequestToken: storefix.TestRequestTokenA,
			})
		},
		Error: func(c *api.Client, _ context.Context) error {
			// Token never written → ErrPermissionRequestNotFound.
			_, err := c.GetPermission(api.GetPermissionParams{
				RequestToken: "deadbeef-dead-4dea-adea-deadbeefdead",
			})
			return err
		},
	}

	// ── resume ────────────────────────────────────────────────────────────
	seeders["resume"] = seederSpec{
		Manifest: mustVerb("resume"),
		SeedKind: seedResumable,
		SeedID:   "smoke-resume-id",
		Happy: func(c *api.Client, id string, _ context.Context) (any, error) {
			return c.Resume(api.ResumeParams{InstanceID: id, Delivery: &busySend})
		},
		Error: func(c *api.Client, _ context.Context) error {
			_, err := c.Resume(api.ResumeParams{InstanceID: bogusID})
			return err
		},
		PreTrust: func(result any) string {
			return result.(api.ResumeResult).PreTrust
		},
	}

	// ── force-delivery, get-force, get-delivery ───────────────────────────
	// Busy send covers Claude only, so a force of the seeded ended Codex row
	// succeeds, refused agent_not_covered, and is stored (SR-9.2), with no
	// wait; a Claude row's force runs a finite call of up to 15 seconds.
	// get-force reads the attempt force-delivery stores, its only
	// public writer; a lookup other than found fails the happy path.
	// get-delivery has no public writer, so it reads a pair no Message holds:
	// unknown with a null result.
	seeders["force-delivery"] = seederSpec{
		Manifest: mustVerb("force-delivery"),
		SeedKind: seedResumable, // an ended row
		SeedID:   "smoke-force-delivery-id",
		RowAgent: "codex",
		Happy: func(c *api.Client, id string, _ context.Context) (any, error) {
			return c.ForceDelivery(api.ForceDeliveryParams{InstanceID: id})
		},
		Error: func(c *api.Client, _ context.Context) error {
			_, err := c.ForceDelivery(api.ForceDeliveryParams{InstanceID: bogusID})
			return err
		},
	}
	seeders["get-force"] = seederSpec{
		Manifest: mustVerb("get-force"),
		SeedKind: seedResumable,
		SeedID:   "smoke-get-force-id",
		RowAgent: "codex",
		Happy: func(c *api.Client, id string, _ context.Context) (any, error) {
			forced, err := c.ForceDelivery(api.ForceDeliveryParams{InstanceID: id})
			if err != nil {
				return nil, err
			}
			res, err := c.GetForce(api.GetForceParams{ForceID: forced.ForceResult.ForceID})
			if err == nil && res.Lookup != "found" {
				err = fmt.Errorf("get-force of the stored attempt: lookup %q; want found", res.Lookup)
			}
			return res, err
		},
		Error: func(c *api.Client, _ context.Context) error {
			// A force_id that is not a UUID: ErrInvalidFlags.
			_, err := c.GetForce(api.GetForceParams{ForceID: "not-a-uuid"})
			return err
		},
	}
	seeders["get-delivery"] = seederSpec{
		Manifest: mustVerb("get-delivery"),
		SeedKind: seedNone,
		Happy: func(c *api.Client, _ string, _ context.Context) (any, error) {
			return c.GetDelivery(api.GetDeliveryParams{CallerUUID: "deadbeef-dead-4dea-adea-deadbeefdead", DeliveryRequestID: "smoke-request"})
		},
		Error: func(c *api.Client, _ context.Context) error {
			// A caller_uuid that is not a UUID: ErrInvalidFlags.
			_, err := c.GetDelivery(api.GetDeliveryParams{CallerUUID: "not-a-uuid", DeliveryRequestID: "smoke-request"})
			return err
		},
	}

	// ── find-missing ──────────────────────────────────────────────────────
	seeders["find-missing"] = seederSpec{
		Manifest: mustVerb("find-missing"),
		SeedKind: seedNone, // no row needed; sweeps an empty live set
		SeedID:   "",
		Happy: func(c *api.Client, _ string, ctx context.Context) (any, error) {
			return c.FindMissing(ctx)
		},
		// b.hb2 S1: CLI argument and MCP parameter validation can return
		// ErrInvalidFlags; this direct Go call has no string/JSON params.
		// ErrProbeUnsupported is retained but never returned, and this
		// fixture does not inject ErrStoreBusy. Nil Error skips that check.
		Error: nil,
	}

	// b.x9o: canonical sweep uses the existing empty-store smoke fixture.
	sweep := seeders["find-missing"]
	sweep.Manifest = mustVerb("sweep")
	sweep.Happy = func(c *api.Client, _ string, ctx context.Context) (any, error) {
		return c.Sweep(ctx)
	}
	seeders["sweep"] = sweep

	// ── expire ────────────────────────────────────────────────────────────
	seeders["expire"] = seederSpec{
		Manifest: mustVerb("expire"),
		SeedKind: seedExpired,
		SeedID:   "smoke-expire-id",
		Happy: func(c *api.Client, _ string, _ context.Context) (any, error) {
			// Override retention to zero so the ended row is selected
			// regardless of config defaults.
			d := time.Duration(0)
			return c.Expire(&d)
		},
		// b.hb2 S1: CLI/MCP duration text and the TS subprocess client can
		// produce ErrInvalidFlags. This direct Go fixture takes a typed
		// *time.Duration; rows it does not delete are listed in kept_ids.
		Error: nil,
		Expired: func(result any) api.ExpireResult {
			return result.(api.ExpireResult)
		},
	}

	// ── make-template ─────────────────────────────────────────────────────
	seeders["make-template"] = seederSpec{
		Manifest: mustVerb("make-template"),
		SeedKind: seedNone, // template is created on disk under HOME
		SeedID:   "",
		Happy: func(c *api.Client, _ string, _ context.Context) (any, error) {
			return c.MakeTemplate(api.MakeTemplateParams{
				Name:     "smoke-template",
				CWD:      "/tmp",
				Agent:    "claude",
				Delivery: &busySend,
			})
		},
		Error: func(c *api.Client, _ context.Context) error {
			// Unsafe name (path separator) — triggers ErrTemplateNameUnsafe.
			_, err := c.MakeTemplate(api.MakeTemplateParams{
				Name: "a/b",
			})
			return err
		},
	}

	// ── list ──────────────────────────────────────────────────────────────
	seeders["list"] = seederSpec{
		Manifest: mustVerb("list"),
		SeedKind: seedPendingLaunch,
		SeedID:   "smoke-list-id",
		Happy: func(c *api.Client, id string, _ context.Context) (any, error) {
			result, err := c.List(api.ListParams{})
			if err != nil {
				return result, err
			}
			if len(result.Spawns) != 1 || result.Spawns[0].InstanceID != id {
				return result, fmt.Errorf("list membership: got %v; want only %s", result.Spawns, id)
			}
			// The manifest checks the outer result. Independently pin the root
			// pending Light Row, including absence of launch_started_at.
			raw, err := json.Marshal(result.Spawns[0])
			if err != nil {
				return result, err
			}
			var row map[string]json.RawMessage
			if err := json.Unmarshal(raw, &row); err != nil {
				return result, err
			}
			keys := []string{"agent", "family_state", "instance_id", "labels", "prompt_marker", "state", "state_changed_at"}
			if len(row) != len(keys) {
				return result, fmt.Errorf("list Light Row keys: got %s; want %v", raw, keys)
			}
			for _, key := range keys {
				if _, ok := row[key]; !ok {
					return result, fmt.Errorf("list Light Row missing %s: %s", key, raw)
				}
			}
			return result, nil
		},
		Error: func(c *api.Client, _ context.Context) error {
			// Invalid label format triggers ErrListInvalidLabel before
			// the store is reached.
			_, err := c.List(api.ListParams{Labels: []string{"no-equals-sign"}})
			return err
		},
	}

	// ── version ───────────────────────────────────────────────────────────
	seeders["version"] = seederSpec{
		Manifest: mustVerb("version"),
		SeedKind: seedNone,
		SeedID:   "",
		Happy: func(c *api.Client, _ string, _ context.Context) (any, error) {
			return c.Version()
		},
		// version declares no ErrorNames.
		Error: nil,
	}
}
