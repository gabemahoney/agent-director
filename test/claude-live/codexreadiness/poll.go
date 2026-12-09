package codexreadiness

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/gabemahoney/agent-director/test/claude-live/runner"
)

type poller struct {
	mu      sync.Mutex
	samples []Sample
	cancel  context.CancelFunc
	done    chan struct{}
}

func startPoller(parent context.Context, r *runner.Run, c Campaign, id, label string) *poller {
	ctx, cancel := context.WithCancel(parent)
	p := &poller{cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(p.done)
		next := r.Now()
		for ctx.Err() == nil {
			if delay := next.Sub(r.Now()); delay > 0 {
				if r.Sleep(ctx, delay) != nil {
					return
				}
			}
			s := Sample{Scheduled: next.UTC()}
			before, beforeSnapshot, beforeErr := ReadIdentity(ctx, c, id)
			command, b, err := r.AD(ctx, label+"-poll", "status", "--instance-id", id)
			s.Command = command
			after, afterSnapshot, afterErr := ReadIdentity(ctx, c, id)
			var result struct {
				State         string `json:"state"`
				Unavailable   string `json:"readiness_unavailable"`
				Confirmations struct {
					State struct {
						Source string `json:"source"`
					} `json:"state"`
				} `json:"confirmations"`
			}
			if err == nil {
				err = json.Unmarshal(b, &result)
			}
			if beforeErr == nil && afterErr == nil && before.SameStart(after) {
				s.Identity = after
			} else {
				err = errors.Join(err, errors.New("poll straddled launch change or absence"))
			}
			if beforeErr == nil {
				s.BeforeIdentityRef = command.Stdout + ".identity-before.json"
				err = errors.Join(err, r.Evidence.JSON(s.BeforeIdentityRef, beforeSnapshot))
			}
			if afterErr == nil {
				s.AfterIdentityRef = command.Stdout + ".identity-after.json"
				err = errors.Join(err, r.Evidence.JSON(s.AfterIdentityRef, afterSnapshot))
			}
			s.State, s.Unavailable, s.EvidenceSource = result.State, result.Unavailable, result.Confirmations.State.Source
			if err != nil {
				s.Error = err.Error()
			}
			p.mu.Lock()
			p.samples = append(p.samples, s)
			p.mu.Unlock()
			next = next.Add(PollInterval)
			// Keep the original fixed schedule; record actual gaps, without
			// issuing a burst of synthetic catch-up observations after an overrun.
			for !next.After(r.Now()) {
				next = next.Add(PollInterval)
			}
		}
	}()
	return p
}

func (p *poller) snapshot() []Sample {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]Sample(nil), p.samples...)
}
func (p *poller) stop() []Sample { p.cancel(); <-p.done; return p.snapshot() }

func awaitSamples(ctx context.Context, r *runner.Run, p *poller, identity Identity, after time.Time, turn bool) error {
	for {
		working := false
		for _, s := range p.snapshot() {
			if s.Error != "" || !s.Identity.SameStart(identity) || s.Command.Started.Before(after) {
				continue
			}
			if s.Unavailable != "" || s.State == "ask_user" || s.State == "check_permission" || s.State == "ended" || s.State == "missing" {
				return errors.New("unexpected state or readiness exclusion; no recovery input")
			}
			if s.State == "working" {
				working = true
			}
			if s.State == "waiting" && (!turn || working) {
				return nil
			}
		}
		if err := r.Sleep(ctx, PollInterval); err != nil {
			return err
		}
	}
}
