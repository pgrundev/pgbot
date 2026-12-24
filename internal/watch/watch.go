// Package watch evaluates the batches of `pgbot monitor run` as they come and
// keeps the incidents in the local history.
package watch

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/pgrundev/pgbot/internal/history"
	"github.com/pgrundev/pgbot/internal/incident"
	"github.com/pgrundev/pgbot/internal/sampler"
	"github.com/pgrundev/pgbot/internal/telemetry"
)

// Watcher is a sampler.Sink that stands behind the history.
type Watcher struct {
	History *history.Store
	Rules   []incident.Override
	Logf    func(format string, a ...any)

	failure string
}

// Write evaluates one batch. It never fails: collecting goes on without alerts
// rather than not at all.
func (w *Watcher) Write(_ context.Context, e sampler.Envelope) error {
	var news []incident.Transition
	err := func() (err error) {
		defer func() {
			if p := recover(); p != nil {
				err = fmt.Errorf("internal error: %v", p)
			}
		}()
		return w.History.Follow(e.Target.Fingerprint, func(step *history.IncidentStep) (err error) {
			news, err = w.evaluate(e.Batch, step)
			return err
		})
	}()
	if err != nil {
		if w.failure != err.Error() { // once, not every minute
			w.Logf("incidents are not evaluated: %v", err)
		}
		w.failure = err.Error()
		return nil
	}
	if w.failure != "" {
		w.Logf("incidents are evaluated again")
		w.failure = ""
	}
	for _, t := range news {
		if t.Action != incident.Updated {
			w.Logf("%s", line(t))
		}
	}
	return nil
}

func (w *Watcher) evaluate(b *telemetry.Batch, step *history.IncidentStep) ([]incident.Transition, error) {
	in := incident.Input{Now: time.Now(), Batch: b, Rules: w.Rules}
	in.Findings, in.FollowFindings = findings(b.Snapshot)
	if step.State != nil {
		in.State = new(incident.State)
		if err := json.Unmarshal(step.State, in.State); err != nil {
			return nil, fmt.Errorf("stored state: %w", err)
		}
	}
	for key, doc := range step.Baselines {
		var x incident.Baseline
		if err := json.Unmarshal([]byte(doc), &x); err != nil {
			return nil, fmt.Errorf("stored baseline %s: %w", key, err)
		}
		if in.State == nil {
			in.State = new(incident.State)
		}
		in.State.Baselines = append(in.State.Baselines, x)
	}
	out, err := incident.Evaluate(in)
	if err != nil {
		return nil, err
	}
	step.Baselines = map[string]string{}
	for _, x := range out.State.Baselines {
		doc, err := json.Marshal(x)
		if err != nil {
			return nil, err
		}
		step.Baselines[x.Key] = string(doc)
	}
	out.State.Baselines = nil // they have rows of their own
	if step.State, err = json.Marshal(out.State); err != nil {
		return nil, err
	}
	for _, t := range out.Transitions {
		x := history.Incident{Kind: t.Kind, Key: t.Key, Episode: t.Episode, Severity: t.Severity, Title: t.Title, Unit: t.Unit, OpenedAt: t.OpenedAt, SeenAt: t.At,
			Observed: t.Observed, Peak: t.Peak, Expected: t.Expected, ObservedText: t.ObservedText, ExpectedText: t.ExpectedText, Quality: t.Quality, NextStep: t.NextStep}
		if t.Action == incident.Resolved {
			x.ResolvedAt, x.ResolvedReason = &t.At, t.Reason
		}
		if t.Evidence != nil {
			if x.Evidence, err = json.Marshal(t.Evidence); err != nil {
				return nil, err
			}
		}
		step.Changed = append(step.Changed, x)
	}
	return out.Transitions, nil
}

// findings are those of the batch's inspection; ok when it has one that can be read.
func findings(snapshot json.RawMessage) (list []incident.Finding, ok bool) {
	var c struct {
		Findings []incident.Finding `json:"findings"`
	}
	if json.Unmarshal(snapshot, &c) != nil {
		return nil, false
	}
	return c.Findings, c.Findings != nil
}

func line(t incident.Transition) string {
	s := fmt.Sprintf("incident %s [%s] %s: %s", t.Action, t.Severity, t.Title, t.ObservedText)
	switch {
	case t.Action == incident.Resolved:
		return s + " (" + strings.ReplaceAll(t.Reason, "_", " ") + ")"
	case t.ExpectedText != "":
		s += ", expected " + t.ExpectedText
	}
	return s
}
