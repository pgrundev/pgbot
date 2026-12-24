package watch

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/pgrundev/pgbot/internal/history"
	"github.com/pgrundev/pgbot/internal/model"
	"github.com/pgrundev/pgbot/internal/outcome"
	"github.com/pgrundev/pgbot/internal/telemetry"
)

// ChangesFunc returns what changed in the database between two moments. Nil when
// nobody keeps that.
type ChangesFunc func(target string, from, to time.Time) (*outcome.Changes, error)

// followFixes marks proposed fixes as applied when an inspection saw them, and judges
// applied ones when a check is due. Like incidents, it never stops the collection.
func (w *Watcher) followFixes(b *telemetry.Batch) {
	err := func() (err error) {
		defer func() {
			if p := recover(); p != nil {
				err = fmt.Errorf("internal error: %v", p)
			}
		}()
		return w.fixes(b)
	}()
	switch {
	case err != nil && w.fixFailure != err.Error(): // once, not every minute
		w.fixFailure = err.Error()
		w.Logf("fixes are not judged: %v", err)
	case err == nil && w.fixFailure != "":
		w.fixFailure = ""
		w.Logf("fixes are judged again")
	}
}

func (w *Watcher) fixes(b *telemetry.Batch) error {
	target, now := b.Target.Fingerprint, b.End.UTC()
	list, err := w.History.Fixes(target)
	if err != nil || len(list) == 0 || b.Backfill {
		return err
	}
	var errs []error
	for i := range list {
		f := &list[i]
		if err := w.fix(target, f, b, now); err != nil && !errors.Is(err, history.ErrNoFix) {
			errs = append(errs, fmt.Errorf("%s: %w", f.ID, err))
		}
	}
	return errors.Join(errs...)
}

func (w *Watcher) fix(target string, f *history.Fix, b *telemetry.Batch, now time.Time) error {
	if f.AppliedAt == nil {
		if len(b.Snapshot) == 0 {
			return nil // only an inspection sees changes
		}
		changes, err := w.changes(target, f.CreatedAt, now)
		if err != nil {
			return err
		}
		q := outcome.Request{Now: now, Fix: f.Fix, Changes: changes}
		q.Fix.ProposedAt = &f.CreatedAt
		r, err := outcome.Evaluate(q)
		if err != nil || r.Applied == nil {
			return err
		}
		a := r.Applied
		done, err := w.History.ChangeFix(target, f.ID, func(x *history.Fix) error {
			if x.AppliedAt != nil {
				return nil // somebody was faster
			}
			x.State, x.AppliedAt, x.BeganAt, x.AppliedSource, x.Object = r.State, &a.At, &a.BeganAt, a.Source, a.Object
			if a.Table != "" {
				x.Table = a.Table
			}
			return nil
		})
		if err != nil {
			return err
		}
		*f = *done
		if f.AppliedSource == outcome.SourceEvent {
			w.Logf("fix %s applied: %s %s, seen by the inspection", f.ID, f.Kind, f.Object)
		}
	}
	if f.Kind == outcome.CreateIndex {
		if at, table, scans, bytes, ok := readIndex(f, b.Snapshot); ok {
			if err := w.History.AddIndexReading(target, f.ID, at, scans, bytes); err != nil {
				return err
			}
			if f.Table == "" && table != "" { // to know which statements pay for it
				done, err := w.History.ChangeFix(target, f.ID, func(x *history.Fix) error { x.Table = table; return nil })
				if err != nil {
					return err
				}
				f.Table, f.UpdatedAt = done.Table, done.UpdatedAt
			}
		}
	}
	made := map[string]bool{}
	for _, c := range f.Checks {
		made[c.Name] = true
	}
	for _, c := range outcome.Defaults.Checks {
		if made[c.Name] || now.Before(c.Due(&f.Fix)) {
			continue
		}
		back := time.Duration(c.BackSeconds) * time.Second
		changes, err := w.changes(target, f.AppliedAt.Add(-back), c.Due(&f.Fix))
		if err != nil {
			return err
		}
		r, err := w.History.JudgeFix(target, f, c.Name, now, changes)
		if err != nil {
			return err
		}
		kept, err := w.History.SaveCheck(target, f, now, r)
		if err != nil || !kept {
			return err // the next batch sees what somebody else changed
		}
		if r.Verdict != f.Verdict || r.State != f.State {
			w.Logf("%s", fixLine(f, r))
		}
		after, err := w.History.Fix(target, f.ID)
		if err != nil {
			return err
		}
		*f = *after
	}
	return nil
}

func (w *Watcher) changes(target string, from, to time.Time) (*outcome.Changes, error) {
	if w.Changes == nil {
		return nil, nil
	}
	return w.Changes(target, from, to)
}

// readIndex finds the index of a fix in an inspection.
func readIndex(f *history.Fix, snapshot json.RawMessage) (at time.Time, table string, scans, bytes int64, ok bool) {
	if len(snapshot) == 0 {
		return
	}
	var c struct {
		CollectedAt time.Time      `json:"collected_at"`
		Indexes     *model.Indexes `json:"indexes"`
	}
	if json.Unmarshal(snapshot, &c) != nil || c.Indexes == nil || c.Indexes.Exactness == model.ExactnessUnavailable {
		return
	}
	for _, x := range c.Indexes.Catalog {
		if f.IsIndex(x.Schema, x.Table, x.Name) {
			return c.CollectedAt, x.Schema + "." + x.Table, x.Scans, x.Bytes, true
		}
	}
	for _, list := range [][]model.IndexStat{c.Indexes.Unused, c.Indexes.Largest} { // the catalog has only the largest tables
		for _, x := range list {
			if f.IsIndex(x.Schema, x.Table, x.Name) {
				return c.CollectedAt, x.Schema + "." + x.Table, x.Scans, x.Bytes, true
			}
		}
	}
	return
}

// fixLine is what the log says when a verdict changes.
func fixLine(f *history.Fix, r *outcome.Report) string {
	s := fmt.Sprintf("fix %s [%s] after %s: %s", f.ID, r.State, r.Check, r.Verdict)
	for _, x := range r.Reasons {
		switch x.Code {
		case "coverage_before", "coverage_after", "index_used", "index_size", "other_change", "other_time_of_day":
			continue // the sentence that decides comes later
		}
		return s + ": " + x.Text
	}
	if len(r.Reasons) > 0 {
		s += ": " + r.Reasons[0].Text
	}
	return s
}
