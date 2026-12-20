package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"

	"github.com/google/uuid"
)

// b.xdb: seed only the shared stand-in app-server response, never Codex SQL.
// Callers pass the returned path as AD_CODEX_GOAL_FILE before spawn/resume.
func cmdSeedCodexGoal(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("seed-codex-goal", flag.ContinueOnError)
	fs.SetOutput(stderr)
	home := fs.String("codex-home", "", "absolute caller-owned temporary fixture folder (required)")
	thread := fs.String("thread-id", "", "canonical thread UUID (required)")
	status := fs.String("status", "", "none|active|paused|blocked|usageLimited|budgetLimited|complete (required)")
	if err := fs.Parse(args); err != nil {
		return 1
	}
	fail := func(err error) int { printError(stderr, err); return 1 }
	if *home == "" || *thread == "" || *status == "" || fs.NArg() != 0 {
		return fail(errors.New("--codex-home, --thread-id and --status are required; no positional arguments"))
	}
	if !filepath.IsAbs(*home) {
		return fail(errors.New("codex home must be absolute"))
	}
	id, err := uuid.Parse(*thread)
	if err != nil || id.String() != *thread {
		return fail(errors.New("thread ID must be a canonical UUID"))
	}
	if !slices.Contains([]string{"none", "active", "paused", "blocked", "usageLimited", "budgetLimited", "complete"}, *status) {
		return fail(fmt.Errorf("invalid goal status %q", *status))
	}
	var goal any
	if *status != "none" {
		goal = map[string]string{"threadId": *thread, "status": *status, "objective": "Synthetic readiness fixture"}
	}
	data, err := json.Marshal(map[string]any{"threadId": *thread, "goal": goal})
	if err != nil {
		return fail(err)
	}
	if err = os.MkdirAll(*home, 0700); err != nil {
		return fail(err)
	}
	path := filepath.Join(*home, "ad-stand-in-goal.json")
	if err = os.WriteFile(path, append(data, '\n'), 0600); err != nil {
		return fail(err)
	}
	if err = printResult(stdout, map[string]string{"path": path}); err != nil {
		return fail(err)
	}
	return 0
}
