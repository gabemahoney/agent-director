package codexreadiness

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/gabemahoney/agent-director/test/claude-live/runner"
)

// CLI is dispatched by the existing claude-live binary; there is no separate
// host/SSH driver. Live verbs are only called under ad-shell with MI authority.
func CLI(args []string, out, errout io.Writer) int {
	if len(args) == 0 {
		return 2
	}
	if args[0] == "codex-readiness-registry" {
		if len(args) != 1 {
			return 2
		}
		if json.NewEncoder(out).Encode(Registry()) != nil {
			return 1
		}
		return 0
	}
	f := flag.NewFlagSet(args[0], flag.ContinueOnError)
	f.SetOutput(errout)
	var o Options
	f.StringVar(&o.Root, "run-root", "", "persistent private run root under the VM test root")
	f.StringVar(&o.Backup, "backup", "", "new runner backup directory")
	f.StringVar(&o.CodexSource, "codex-source", "", "explicit native 0.166.0 payload under the VM test root")
	f.StringVar(&o.CodexSHA256, "codex-sha256", "", "expected native payload SHA256")
	f.BoolVar(&o.Maintenance, "maintenance-window", false, "operator excluded retained-store writers")
	f.StringVar(&o.Phase, "phase", "", "bounded phase from codex-readiness-registry")
	f.StringVar(&o.Attempt, "attempt", "", "fresh immutable attempt identifier")
	f.BoolVar(&o.Repair, "repair", false, "explicit matrix repair, or one verdict-gated startup/paused-goal contingency; all campaign sends share the 18 Codex cap")
	personStep := f.Int("person-step", 0, "logical startup answer step: 0 folder trust, 1 hook decline")
	personRepublish := f.Int("person-republish", 0, "current request republish counter; re-observation does not advance person-step")
	personAction := f.String("person-action", "", "trust-folder, skip-hooks or observe-again, selected by an intelligence reading the retained pane")
	personText := f.String("person-text", "", "actual startup selection from that pane; empty for observe-again")
	personDigest := f.String("pane-sha256", "", "digest of the pane the intelligence judged")
	root := f.String("evidence", "", "fresh direct child of the VM test root")
	kit := f.String("kit", "", "verified extracted scheduler-built kit")
	imports := f.String("imports", "", "comma-separated immediate phase evidence for waiting-path")
	sourceRoots := f.String("source-kits", "", "comma-separated immutable kit/source receipt directories, each with kit.json, qualification/source-inventory.json, qualification/source.diff and original qualification/source-tree.records for differing trees")
	matrixCampaign := f.String("matrix-campaign", "", "explicit items-1-5 campaign when imports are ambiguous")
	otherCampaign := f.String("other-campaign", "", "explicit other-case campaign when imports are ambiguous")
	captures := f.String("captures", "", "comma-separated immutable phase directories for offline analysis")
	destination := f.String("out", "", "fresh derived report directory")
	complete := f.Bool("complete", true, "require the complete items-1–5 matrix")
	if f.Parse(args[1:]) != nil || f.NArg() != 0 {
		return 2
	}
	split := func(s string) []string { return strings.FieldsFunc(s, func(c rune) bool { return c == ',' }) }
	o.Imports = split(*imports)
	if args[0] == "codex-readiness-person" {
		if err := AnswerPersonRevision(o.Root, o.Attempt, *personStep, *personRepublish, *personAction, *personText, *personDigest); err != nil {
			fmt.Fprintln(errout, err)
			return 1
		}
		fmt.Fprintln(out, "{}")
		return 0
	}
	if args[0] == "codex-readiness-qualify" {
		if *captures == "" || *destination == "" {
			fmt.Fprintln(errout, "qualify requires --captures and --out; source comparison also needs --source-kits")
			return 2
		}
		report := Qualify(split(*captures), split(*sourceRoots), *matrixCampaign, *otherCampaign)
		if err := WriteQualification(*destination, report); err != nil {
			fmt.Fprintln(errout, err)
			return 1
		}
		if json.NewEncoder(out).Encode(report.Verdict) != nil || report.Verdict.Status != "pass" {
			return 1
		}
		return 0
	}
	if args[0] == "codex-readiness-analyze" {
		if *captures == "" || *destination == "" {
			fmt.Fprintln(errout, "analyze requires --captures and --out")
			return 2
		}
		report := Analyze(split(*captures), *complete)
		if err := WriteReport(*destination, report); err != nil {
			fmt.Fprintln(errout, err)
			return 1
		}
		if json.NewEncoder(out).Encode(report.Verdict) != nil || report.Verdict.Status != "pass" {
			return 1
		}
		return 0
	}
	if args[0] != "codex-readiness-setup" && args[0] != "codex-readiness-run" {
		fmt.Fprintln(errout, "unknown readiness operation")
		return 2
	}
	phase := o.Phase
	if args[0] == "codex-readiness-setup" {
		phase = "setup"
	} else if _, err := FindPhase(phase); err != nil {
		fmt.Fprintln(errout, err)
		return 2
	}
	if o.Attempt == "" {
		fmt.Fprintln(errout, "live phase requires --attempt")
		return 2
	}
	r, err := runner.NewRun(runner.TestHome, *kit, *root, "codex-readiness-"+phase, 0)
	if err != nil {
		fmt.Fprintln(errout, err)
		return 1
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	var verdict runner.Verdict
	if phase == "setup" {
		verdict, err = RunSetup(ctx, r, o)
	} else {
		verdict, err = RunPhase(ctx, r, o)
	}
	if err != nil {
		fmt.Fprintln(errout, err)
		return 1
	}
	report := Analyze(append(append([]string{}, o.Imports...), r.Evidence.Root), false)
	if err = WriteReport(filepath.Join(r.Evidence.Root, "derived"), report); err != nil {
		fmt.Fprintln(errout, err)
		return 1
	}
	if json.NewEncoder(out).Encode(verdict) != nil || verdict.Status != "pass" {
		return 1
	}
	return 0
}
