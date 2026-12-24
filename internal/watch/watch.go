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
	Changes ChangesFunc // for the fixes; see fixes.go

	failure, fixFailure string
}

// Write evaluates one batch. It never fails: collecting goes on without alerts
// rather than not at all.
func (w *Watcher) Write(_ context.Context, e sampler.Envelope) error {
	defer w.followFixes(e.Batch)
	var news []incident.Notice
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
	for _, n := range news {
		if n.Action != incident.NoticeUpdated || n.CauseFound {
			w.Logf("%s", line(n))
		}
	}
	return nil
}

func (w *Watcher) evaluate(b *telemetry.Batch, step *history.IncidentStep) ([]incident.Notice, error) {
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
			Observed: t.Observed, Peak: t.Peak, Expected: t.Expected, ObservedText: t.ObservedText, ExpectedText: t.ExpectedText, Quality: t.Quality, NextStep: t.NextStep,
			Role: t.Role, Message: t.Message}
		if len(t.Links) > 0 {
			if x.Links, err = json.Marshal(t.Links); err != nil {
				return nil, err
			}
		}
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
	return out.Notices, nil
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

// line writes one problem: its cause first, then what follows from it.
func line(n incident.Notice) string {
	what := map[string]string{incident.NoticeNew: "opened", incident.NoticeUpdated: "explained"}[n.Action]
	if what == "" {
		what = n.Action
	}
	if n.Action == incident.NoticeNew && n.Lead.Episode > 1 {
		what = "recurred"
	}
	s := fmt.Sprintf("incident %s [%s] %s: %s", what, n.Severity, n.Lead.Title, n.Lead.ObservedText)
	switch {
	case n.Lead.Reason != "":
		s += " (" + strings.ReplaceAll(n.Lead.Reason, "_", " ") + ")"
	case n.Lead.ExpectedText != "":
		s += ", expected " + n.Lead.ExpectedText
	}
	var follows []string
	for _, m := range n.Symptoms {
		if m.Active || n.Action == incident.NoticeResolved {
			follows = append(follows, m.Title)
		}
	}
	if len(follows) > 0 {
		s += "; it explains: " + strings.Join(follows, ", ")
	}
	return s
}
