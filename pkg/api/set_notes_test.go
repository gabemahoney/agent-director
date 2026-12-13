package api_test

import (
	"bytes"
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/testsupport/sqliteobserve"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

type setNotesSpy struct {
	calls    int
	id, text string
	err      error
}

func (s *setNotesSpy) SetNotes(id, text string) error {
	s.calls++
	s.id, s.text = id, text
	return s.err
}

// setNotesQuiet observes only the write, before Get can run Active Checks.
// Serial callers own the shared trail; the FIFO drain contributes one sentinel.
// Future Notes tests must reuse this for quiet-write checks.
func setNotesQuiet(t *testing.T, c *api.Client, rec *tmuxfix.Recorder, logs *bytes.Buffer, p api.SetNotesParams) (api.SetNotesResult, error) {
	t.Helper()
	drainTrail(t)
	mark, calls, socketCalls, logBefore := trailMark(t), len(rec.Calls()), len(rec.SocketCalls()), logs.String()
	result, err := c.SetNotes(p)
	drainTrail(t)
	lines := readAPITrailLines(t)[mark:]
	if len(lines) != 1 || lines[0]["event"] != "ad.test.trail_emitters_drained" {
		t.Error("SetNotes emitted a trail event")
	}
	if len(rec.Calls()) != calls || len(rec.SocketCalls()) != socketCalls || logs.String() != logBefore {
		t.Error("SetNotes made a tmux call or wrote an operational log")
	}
	if strings.Contains(fmt.Sprint(err, api.ErrDetails(err), lines), notesPrivacyMarker) {
		t.Error("SetNotes disclosed Notes in error details or trail")
	}
	if err == nil {
		if result != (api.SetNotesResult{InstanceID: p.InstanceID}) || jsonOf(t, result) != fmt.Sprintf(`{"instance_id":%q}`, p.InstanceID) {
			t.Errorf("SetNotes result = %+v; want only instance_id", result)
		}
	} else if result != (api.SetNotesResult{}) {
		t.Errorf("failed SetNotes returned %+v; want zero result", result)
	}
	return result, err
}

// assertChangedNotes reuses E1's Get checker and adds GetMany agreement.
// Future Notes tests must reuse this for changed-Notes read checks.
func assertChangedNotes(t *testing.T, c *api.Client, id, want string) {
	t.Helper()
	assertSpawnNotes(t, c, id, want)
	many, err := c.GetMany([]string{id})
	if err != nil || len(many.Spawns) != 1 || len(many.NotFound) != 0 || many.Spawns[0].InstanceID != id || many.Spawns[0].Notes == nil || *many.Spawns[0].Notes != want {
		t.Errorf("GetMany did not return exact changed Notes: %v", err)
	}
}

// b.oxn: Go omission, validation order and error identity at the narrow boundary.
func TestSetNotesBoundary(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		p    api.SetNotesParams
	}{
		{"missing both", api.SetNotesParams{}},
		{"missing notes", api.SetNotesParams{InstanceID: "row"}},
		{"empty id precedes invalid notes", api.SetNotesParams{Notes: ptr(invalidSpawnNotes()[0].text)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &setNotesSpy{}
			got, err := api.SetNotes(s, tc.p)
			if !errors.Is(err, api.ErrInvalidFlags) || got != (api.SetNotesResult{}) || s.calls != 0 {
				t.Fatalf("presence: result=%+v error=%v calls=%d; want ErrInvalidFlags, zero, no store access", got, err, s.calls)
			}
		})
	}
	for _, tc := range invalidSpawnNotes()[:3] {
		t.Run(tc.name, func(t *testing.T) {
			s := &setNotesSpy{}
			got, err := api.SetNotes(s, api.SetNotesParams{InstanceID: "row", Notes: &tc.text})
			assertInvalidSpawnNotes(t, err, tc.rule)
			if got != (api.SetNotesResult{}) || s.calls != 0 {
				t.Fatal("invalid Notes reached the store or returned a result")
			}
		})
	}
	for _, text := range []string{"", notesBoundaryText()} {
		s := &setNotesSpy{}
		got, err := api.SetNotes(s, api.SetNotesParams{InstanceID: "row", Notes: &text})
		if err != nil || got != (api.SetNotesResult{InstanceID: "row"}) || s.calls != 1 || s.id != "row" || s.text != text {
			t.Fatal("explicit Notes were not forwarded exactly once, byte for byte")
		}
	}
	for _, want := range []error{api.ErrSpawnNotFound, fmt.Errorf("store failed: %w", api.ErrStoreBusy), errors.New("injected storage failure")} {
		s := &setNotesSpy{err: want}
		got, err := api.SetNotes(s, api.SetNotesParams{InstanceID: "row", Notes: ptr(notesPrivacyMarker)})
		if err != want || got != (api.SetNotesResult{}) || s.calls != 1 {
			t.Fatalf("store error identity/result changed: %+v, %v", got, err)
		}
	}
}

func TestSetNotesClientStates(t *testing.T) {
	// Serial: HOME, caller identity, logs and the entire trail are observed.
	e := newSpawnEnv(t)
	for _, tc := range []struct{ state, agent string }{
		{"pending", "claude"}, {"waiting", "codex"}, {"working", "droid"},
		{"check_permission", "opencode"}, {"ended", "cursor"}, {"missing", "claude"},
	} {
		t.Run(tc.state+"/"+tc.agent, func(t *testing.T) {
			id := "notes-" + tc.state
			if _, err := apitest.SeedSpawn(e.dbPath, id, tc.state, t.TempDir(), "off", "", false,
				apitest.WithAgent(tc.agent), apitest.WithNoPane(), apitest.WithNotes("prior")); err != nil {
				t.Fatal(err)
			}
			for _, text := range []string{notesBoundaryText(), notesBoundaryText(), ""} {
				if _, err := setNotesQuiet(t, e.c, e.rec, e.logs, api.SetNotesParams{InstanceID: id, Notes: &text}); err != nil {
					t.Fatal(err)
				}
				assertChangedNotes(t, e.c, id, text)
			}
		})
	}
}

func TestSetNotesClientRefusals(t *testing.T) {
	// Serial: it sets HOME and checks the entire trail and captured log.
	e := newSpawnEnv(t)
	const id = "notes-refused"
	if _, err := apitest.SeedSpawn(e.dbPath, id, "ended", t.TempDir(), "off", "", false, apitest.WithNotes("prior")); err != nil {
		t.Fatal(err)
	}
	for _, tc := range invalidSpawnNotes()[:3] {
		t.Run(tc.name, func(t *testing.T) {
			_, err := setNotesQuiet(t, e.c, e.rec, e.logs, api.SetNotesParams{InstanceID: id, Notes: &tc.text})
			assertInvalidSpawnNotes(t, err, tc.rule)
			assertChangedNotes(t, e.c, id, "prior")
		})
	}
	for _, p := range []api.SetNotesParams{{}, {InstanceID: id}, {Notes: ptr(invalidSpawnNotes()[0].text)}} {
		_, err := setNotesQuiet(t, e.c, e.rec, e.logs, p)
		assertOneSentinel(t, err, api.ErrInvalidFlags)
	}
	_, err := setNotesQuiet(t, e.c, e.rec, e.logs, api.SetNotesParams{InstanceID: "absent", Notes: ptr(notesPrivacyMarker)})
	assertOneSentinel(t, err, api.ErrSpawnNotFound)
	assertChangedNotes(t, e.c, id, "prior")
	if err := e.c.Close(); err != nil {
		t.Fatal(err)
	}
	for _, p := range []api.SetNotesParams{{}, {InstanceID: id, Notes: ptr(invalidSpawnNotes()[0].text)}, {InstanceID: id, Notes: ptr("")}} {
		_, err := setNotesQuiet(t, e.c, e.rec, e.logs, p)
		if !errors.Is(err, api.ErrClientClosed) {
			t.Fatalf("closed Client: %v; want ErrClientClosed", err)
		}
	}
}

func TestSetNotesCallerOrdering(t *testing.T) {
	// Serial: it changes caller identity and checks the entire trail.
	e := newSpawnEnv(t)
	id, err := apitest.SeedSpawn(e.dbPath, "notes-callers", "ended", t.TempDir(), "off", "", false, apitest.WithNotes("prior"))
	if err != nil {
		t.Fatal(err)
	}
	for i, caller := range []string{"", "another-caller", id} {
		t.Setenv("AGENT_DIRECTOR_INSTANCE_ID", caller)
		if caller == "" {
			if err := os.Unsetenv("AGENT_DIRECTOR_INSTANCE_ID"); err != nil {
				t.Fatal(err)
			}
		}
		text := fmt.Sprintf("%s caller %d", notesPrivacyMarker, i)
		if _, err := setNotesQuiet(t, e.c, e.rec, e.logs, api.SetNotesParams{InstanceID: id, Notes: &text}); err != nil {
			t.Fatal(err)
		}
		assertChangedNotes(t, e.c, id, text)
	}
}

func TestSetNotesOverlappingClients(t *testing.T) {
	t.Parallel()
	e := newKillEnv(t)
	r := e.seedFinished(t, time.Hour, agentGone, apitest.WithNotes("prior"))
	first, _ := e.client(t)
	second, _ := e.client(t)
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, c := range []*api.Client{first, second} {
		var admitted atomic.Bool
		stop, err := api.ObserveClientSQLiteForTest(c, func(d driver.Driver) driver.Driver {
			return sqliteobserve.Wrap(d, sqliteobserve.Hooks{Before: func(_ context.Context, q string) error {
				if q != "BEGIN IMMEDIATE" || admitted.Swap(true) {
					return nil
				}
				select {
				case entered <- struct{}{}:
				case <-ctx.Done():
					return ctx.Err()
				}
				select {
				case <-release:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}})
		})
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := stop(context.Background()); err != nil {
				t.Error(err)
			}
		}()
	}
	texts := []string{notesBoundaryText(), notesPrivacyMarker + strings.Repeat("B", 800)}
	results := make(chan error, 2)
	for i, c := range []*api.Client{first, second} {
		go func() {
			got, err := c.SetNotes(api.SetNotesParams{InstanceID: r.ID, Notes: &texts[i]})
			if err == nil && got != (api.SetNotesResult{InstanceID: r.ID}) {
				err = errors.New("wrong SetNotes result")
			}
			results <- err
		}()
	}
	for range 2 {
		select {
		case <-entered:
		case <-ctx.Done():
			t.Fatal("both SetNotes calls did not overlap before their write transactions")
		}
	}
	close(release)
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	row, err := first.Get(r.ID)
	if err != nil || row.Notes == nil || (*row.Notes != texts[0] && *row.Notes != texts[1]) {
		t.Fatal("overlapping SetNotes did not leave one complete submitted value")
	}
}

func TestSetNotesBusyRetry(t *testing.T) {
	// Serial: it checks every new trail record around each Notes call.
	e := newKillEnv(t)
	r := e.seedFinished(t, time.Hour, agentGone, apitest.WithNotes("prior"))
	cfg := filepath.Join(t.TempDir(), "config.toml")
	apitest.WriteKeysConfig(t, cfg, apitest.ConfigKeys{StoreBusyTimeoutMs: 100})
	c, logs, err := e.clientFor(t, cfg)
	if err != nil {
		t.Fatal(err)
	}
	p := api.SetNotesParams{InstanceID: r.ID, Notes: ptr(notesPrivacyMarker + " retry")}
	release := apitest.HoldWriteLock(t, e.dbPath, time.Minute)
	_, err = setNotesQuiet(t, c, e.rec, logs, p)
	release()
	assertOneSentinel(t, err, api.ErrStoreBusy)
	assertChangedNotes(t, c, r.ID, "prior")
	// Literally retry the same request and read, as the caller contract requires.
	if _, err := setNotesQuiet(t, c, e.rec, logs, p); err != nil {
		t.Fatal(err)
	}
	assertChangedNotes(t, c, r.ID, *p.Notes)
}
