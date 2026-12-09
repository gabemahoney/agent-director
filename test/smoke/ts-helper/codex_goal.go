package main

import (
	"errors"
	"flag"
	"io"

	"github.com/gabemahoney/agent-director/internal/testsupport/codexfix"
)

// cmdSeedCodexGoal shares the qualified fixture with Go tests. Docker callers
// use /work/source/bin/ts-helper; no live Codex home or default is permitted.
func cmdSeedCodexGoal(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("seed-codex-goal", flag.ContinueOnError)
	fs.SetOutput(stderr)
	home := fs.String("codex-home", "", "absolute caller-owned temporary Codex home (required)")
	thread := fs.String("thread-id", "", "canonical thread UUID (required)")
	status := fs.String("status", "", "active|paused|blocked|usage_limited|budget_limited|complete|none (required; none creates no row)")
	if err := fs.Parse(args); err != nil {
		return 1
	}
	if *home == "" || *thread == "" || *status == "" || fs.NArg() != 0 {
		printError(stderr, errors.New("--codex-home, --thread-id and --status are required; no positional arguments"))
		return 1
	}
	path, err := codexfix.SeedGoalStore(*home, *thread, *status)
	if err != nil {
		printError(stderr, err)
		return 1
	}
	if err := printResult(stdout, map[string]string{"path": path}); err != nil {
		printError(stderr, err)
		return 1
	}
	return 0
}
