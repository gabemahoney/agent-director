// Package codexreadiness is the shared Codex live qualification phase family.
// Task 2 and future readiness qualifications must reuse its campaign, collectors,
// budget and file-only analyzer on the existing claude-live runner.
package codexreadiness

import (
	"strings"
	"time"

	"github.com/gabemahoney/agent-director/internal/spawn"
	"github.com/gabemahoney/agent-director/test/claude-live/qualification"
	"github.com/gabemahoney/agent-director/test/claude-live/runner"
)

const Schema = 1

// Historical capture version and synthetic fixture default; current setup records its selected program.
const CodexVersion = "codex-cli 0.166.0"
const PollInterval = 250 * time.Millisecond
const CaseLimit = 100 * time.Second

type Campaign struct {
	Schema             int                         `json:"schema"`
	ID                 string                      `json:"id"`
	Home               string                      `json:"home"`
	Root               string                      `json:"root"`
	Backup             string                      `json:"backup"`
	CWD                string                      `json:"cwd"`
	Store              string                      `json:"store"`
	StoreSchema        int                         `json:"store_schema"`
	CodexPath          string                      `json:"codex_path"`
	CodexHome          string                      `json:"codex_home"`
	CodexSHA256        string                      `json:"codex_sha256"`
	CodexVersion       string                      `json:"codex_version"`
	ClaudeVersion      string                      `json:"claude_version"`
	Kit                runner.Kit                  `json:"kit"`
	Product            qualification.ProductSource `json:"product"`
	Contract           Profile                     `json:"contract"`
	ConfigBefore       string                      `json:"config_before_sha256"`
	ConfigOverlay      string                      `json:"config_overlay_sha256"`
	ConfigAbsentBefore bool                        `json:"config_absent_before,omitempty"`
	CodexTemplate      string                      `json:"codex_template"`
	ClaudeTemplate     string                      `json:"claude_template"`
	Templates          map[string]string           `json:"templates"`
}

type Identity struct {
	Store        string `json:"store"`
	Instance     string `json:"instance"`
	Life         int64  `json:"life"`
	Launch       string `json:"launch"`
	Agent        string `json:"agent"`
	Socket       string `json:"socket"`
	Pane         string `json:"pane"`
	PID          int    `json:"pid"`
	ProcessStart string `json:"process_start"`
	Session      string `json:"session"`
	Transcript   string `json:"transcript"`
	State        string `json:"state"`
	EndReported  int64  `json:"end_reported"`
}

func (i Identity) SameStart(j Identity) bool {
	return i.Store != "" && i.Store == j.Store && i.Instance == j.Instance && i.Life == j.Life && i.Launch != "" && i.Launch == j.Launch && i.Socket == j.Socket
}

type Capture struct {
	Identity              Identity                    `json:"identity"`
	IdentityRef           string                      `json:"identity_ref,omitempty"`
	Started               time.Time                   `json:"started"`
	Ended                 time.Time                   `json:"ended"`
	RecordAbsent          bool                        `json:"record_absent,omitempty"`
	LogFolderAbsent       bool                        `json:"log_folder_absent,omitempty"`
	Record                *spawn.CodexReadinessRecord `json:"record,omitempty"`
	RecordRef             string                      `json:"record_ref,omitempty"`
	LogRef                string                      `json:"log_ref,omitempty"`
	Marker                *time.Time                  `json:"marker,omitempty"`
	MarkerLine            string                      `json:"marker_line,omitempty"`
	Ready                 bool                        `json:"ready"`
	TrailRef              string                      `json:"trail_ref,omitempty"`
	RolloutRef            string                      `json:"rollout_ref,omitempty"`
	RolloutBytes          int64                       `json:"rollout_bytes"`
	RolloutAbsent         bool                        `json:"rollout_absent"`
	RolloutObservation    *RolloutObservation         `json:"rollout_observation,omitempty"`
	RolloutObservationRef string                      `json:"rollout_observation_ref,omitempty"`
	Errors                []string                    `json:"errors,omitempty"`
}

type Sample struct {
	Scheduled         time.Time      `json:"scheduled"`
	Command           runner.Command `json:"command"`
	Identity          Identity       `json:"identity"`
	BeforeIdentityRef string         `json:"before_identity_ref,omitempty"`
	AfterIdentityRef  string         `json:"after_identity_ref,omitempty"`
	State             string         `json:"state"`
	Unavailable       string         `json:"readiness_unavailable,omitempty"`
	EvidenceSource    string         `json:"evidence_source,omitempty"`
	Error             string         `json:"error,omitempty"`
}

type Operation struct {
	Kind    string `json:"kind"`
	Command string `json:"command,omitempty"`
}

type Charge struct {
	ID      string    `json:"id"`
	Case    string    `json:"case"`
	Attempt string    `json:"attempt"`
	Share   string    `json:"share"`
	At      time.Time `json:"at"`
}

type Counts struct {
	Schema             int      `json:"schema"`
	Campaign           string   `json:"campaign"`
	Planned            int      `json:"planned"`
	Waiting            int      `json:"waiting"`
	Repair             int      `json:"repair"`
	Startup            int      `json:"startup_prompt,omitempty"`
	Paused             int      `json:"paused_goal_prompt,omitempty"`
	Complete           int      `json:"completed_goal_prompt,omitempty"`
	StartupContingency int      `json:"startup_contingency,omitempty"`
	PausedContingency  int      `json:"paused_goal_contingency,omitempty"`
	Codex              int      `json:"codex"`
	Claude             int      `json:"claude"`
	Charges            []Charge `json:"charges"`
}

// LaunchProcess binds pane-root argv to indexed launch snapshots without
// claiming an agent PID. Future no-input goal cases/tests must reuse this proof.
type LaunchProcess struct {
	Source            string `json:"source"`
	PID               int    `json:"pid"`
	ProcessStart      string `json:"process_start"`
	BeforeIdentityRef string `json:"before_identity_ref"`
	AfterIdentityRef  string `json:"after_identity_ref"`
}

type Case struct {
	ID            string           `json:"id"`
	Kind          string           `json:"kind"`
	Form          string           `json:"form"`
	Role          string           `json:"role"`
	Prompt        string           `json:"prompt"`
	Nonce         string           `json:"nonce"`
	Start         runner.Command   `json:"start"`
	Sends         []runner.Command `json:"sends"`
	Operations    []Operation      `json:"operations"`
	Samples       []Sample         `json:"samples"`
	Baseline      *Capture         `json:"baseline,omitempty"`
	Before        *Capture         `json:"before,omitempty"`
	AfterText     *Capture         `json:"after_text,omitempty"`
	BeforeAgent   *Capture         `json:"before_agent,omitempty"`
	After         Capture          `json:"after"`
	Pause         runner.Command   `json:"pause"`
	Ended         Capture          `json:"ended"`
	Exited        bool             `json:"exited"`
	ExitedAt      time.Time        `json:"exited_at,omitempty"`
	Count         *Charge          `json:"count,omitempty"`
	Size          *Inventory       `json:"size,omitempty"`
	Problem       string           `json:"problem,omitempty"`
	LaunchArgvRef string           `json:"launch_argv_ref,omitempty"`
	LaunchProcess *LaunchProcess   `json:"launch_process,omitempty"`
	Startup       *StartupEvidence `json:"startup,omitempty"`
}

type Lifecycle struct {
	Kind      string          `json:"kind"`
	Start     string          `json:"start"`
	Resume    string          `json:"resume"`
	Reuse     string          `json:"reuse"`
	NoSession *runner.Command `json:"no_session,omitempty"`
}

type Bundle struct {
	Schema           int                         `json:"schema"`
	RunID            string                      `json:"run_id"`
	Attempt          string                      `json:"attempt"`
	Phase            string                      `json:"phase"`
	Campaign         Campaign                    `json:"campaign"`
	Kit              runner.Kit                  `json:"execution_kit"`
	Product          qualification.ProductSource `json:"execution_product"`
	PollMilliseconds int                         `json:"poll_milliseconds"`
	Cases            []Case                      `json:"cases"`
	Lifecycles       []Lifecycle                 `json:"lifecycles,omitempty"`
	Counts           Counts                      `json:"counts"`
	Skipped          string                      `json:"skipped,omitempty"`
	Goal             *GoalEvidence               `json:"goal,omitempty"`
	Cleanup          bool                        `json:"cleanup"`
}

type Provenance struct {
	Attempt  string                      `json:"attempt"`
	Evidence string                      `json:"evidence"`
	Kit      runner.Kit                  `json:"kit"`
	Product  qualification.ProductSource `json:"product"`
}

// b.xdb: v41 and later reviewed profiles record the selected provider.
// Earlier profiles retain their provider pin when loaded offline.
func providerVersionAllowed(profile Profile, version string) bool {
	return version != "" && (profile.capabilities().providerVersionIndependent || version == CodexVersion)
}

func codexRelease(c Campaign) string { return strings.TrimPrefix(c.CodexVersion, "codex-cli ") }
