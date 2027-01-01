package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/pgrundev/pgbot/internal/analysis"
	"github.com/pgrundev/pgbot/internal/findings"
	"github.com/pgrundev/pgbot/internal/history"
	"github.com/pgrundev/pgbot/internal/incident"
	"github.com/pgrundev/pgbot/internal/mask"
	"github.com/pgrundev/pgbot/internal/model"
	"github.com/pgrundev/pgbot/internal/plan"
	"github.com/pgrundev/pgbot/internal/reviewprompt"
	"github.com/pgrundev/pgbot/internal/store"
)

// briefHistory is how far back a brief looks for incidents and plans, briefIncidents
// how many incidents it looks through.
const (
	briefHistory   = 30 * 24 * time.Hour
	briefIncidents = 500
)

// reviewBrief finds the recommendation, finding or incident in the local files and
// writes its brief. Shared by the command and the MCP tool; the text itself is that of
// the evaluate kind brief.
func reviewBrief(storePath, historyPath, fingerprint, id, object string) (string, error) {
	st, err := store.Open(storePath)
	if err != nil {
		return "", err
	}
	defer st.Close()
	kind, key, exact := strings.Cut(id, "/")
	_, isIncident := incident.RuleOf(kind)
	fp, err := st.ResolveFingerprint(fingerprint)
	if err != nil && isIncident && errors.Is(err, store.ErrNotFound) {
		fp, err = fingerprint, nil // an incident may be of a database that only the history has
	}
	if err != nil {
		return "", err
	}
	var in reviewprompt.Input
	if strings.HasPrefix(id, "adv_") {
		rec, err := st.GetAdvice(fp, id)
		if err != nil {
			return "", err
		}
		fp, in.Advice, isIncident = rec.Fingerprint, &rec.Advice, false
		if in.Snapshot, err = latestSnapshot(st, fp); err != nil {
			return "", err
		}
	} else {
		c, err := latestSnapshot(st, fp)
		switch {
		case isIncident && err != nil: // the history names the target, or says which there are
		case err != nil:
			return "", err
		case c == nil && !isIncident:
			return "", errors.New("no stored run for this database — run `pgbot inspect` first")
		case c != nil:
			fp, in.Snapshot = c.Fingerprint, c
			storedFindings(st, c)
			if !exact {
				in.Finding, err = pickFinding(c, id, object)
			}
			if err != nil && !isIncident || errors.Is(err, errSeveral) {
				return "", err
			}
		}
		isIncident = in.Finding == nil
	}
	mask.Context(in.Snapshot) // that store keeps originals; a brief leaves the machine

	err = fromHistory(&in, st, historyPath, fp, func(x history.Incident) bool {
		if isIncident {
			return x.Kind == kind && (key == "" || x.Key == key)
		}
		return x.ResolvedAt == nil && about(&in, x)
	})
	switch {
	case isIncident && err != nil:
		return "", err
	case isIncident && in.Incident == nil:
		return "", fmt.Errorf("neither the latest stored run nor the last %d days of the history have %q", int(briefHistory.Hours()/24), id)
	case errors.Is(err, history.ErrNoHistory):
		in.Unknown = append(in.Unknown, "incidents, statements over time and fixes on record: there is no history of this database on this machine, `pgbot monitor run` writes it")
	case err != nil:
		in.Unknown = append(in.Unknown, "incidents, statements over time and fixes on record: the local history could not be read")
	}
	b, err := reviewprompt.Build(in)
	if err != nil {
		return "", err
	}
	return b.Text, nil
}

// storedFindings computes the findings of a stored run: it keeps the evidence, not the
// findings, and the schema apart.
func storedFindings(st *store.Store, c *model.Context) {
	if objs, err := st.LoadLatestSchema(c.Fingerprint); err == nil && objs != nil {
		c.Schema = &model.SchemaFingerprint{Objects: objs}
	}
	if p, err := st.Previous(c.Fingerprint, c.CollectedAt, 15*time.Minute); err == nil && p != nil && c.DeltaSuppressedReason == "" {
		c.Baseline = p.Context
	}
	mask.Context(c) // before the findings, which quote it
	c.Findings = findings.Compute(c)
	c.NotChecked = analysis.NotChecked(c)
}

var errSeveral = errors.New("was reported for several objects")

func pickFinding(c *model.Context, id, object string) (*model.Finding, error) {
	var hits []model.Finding
	var objects []string
	for _, f := range c.Findings {
		if f.ID == id && (object == "" || object == f.Object) {
			hits, objects = append(hits, f), append(objects, f.Object)
		}
	}
	switch len(hits) {
	case 0:
		return nil, fmt.Errorf("the latest stored run (%s) has no finding %q", c.CollectedAt.Format("2006-01-02 15:04"), id)
	case 1:
		return &hits[0], nil
	}
	return nil, fmt.Errorf("%s %w; choose one with --object: %s", id, errSeveral, strings.Join(objects, ", "))
}

// about reports whether an incident is the same problem as the finding or the
// recommendation: followed by the finding's rule, or of the same statement.
func about(in *reviewprompt.Input, x history.Incident) bool {
	query := ""
	if a := in.Advice; a != nil {
		query = a.QueryID
	}
	if f := in.Finding; f != nil {
		if q, ok := strings.CutPrefix(f.Object, "q:"); ok {
			query = q
		} else if x.Kind == incident.KindOf(f.ID) {
			return x.Kind != incident.CriticalFinding || x.Key == f.ID || x.Key == f.ID+":"+f.Object
		}
	}
	return query != "" && strings.HasPrefix(x.Key, query+"/")
}

// fromHistory adds what `pgbot monitor run` kept: the newest incident that is wanted and
// those it links to, the statements, the newest plan and the fix on record.
func fromHistory(in *reviewprompt.Input, st *store.Store, path, fp string, wanted func(history.Incident) bool) error {
	kept, err := st.PlansFor(fp)
	if err != nil {
		return err
	}
	h, herr := history.OpenExisting(path)
	if herr == nil {
		defer h.Close() //nolint:errcheck // nothing was written
		herr = historyParts(in, h, fp, wanted)
	}
	ids := reviewprompt.QueryIDs(*in)
	for _, d := range kept { // newest first
		if slices.Contains(ids, d.QueryID) {
			if in.Plan == nil || d.ObservedAt.After(in.PlanAt) {
				in.Plan, err = json.Marshal(d)
			}
			break
		}
	}
	return errors.Join(herr, err)
}

func historyParts(in *reviewprompt.Input, h *history.Store, fp string, wanted func(history.Incident) bool) error {
	t, err := h.Target(fp)
	if err != nil {
		return err
	}
	now := time.Now()
	o := history.Options{Target: t.Fingerprint, From: now.Add(-briefHistory), To: now, Section: "incidents", Limit: briefIncidents}
	r, err := h.Report(o)
	if err != nil {
		return err
	}
	if i := slices.IndexFunc(r.Incidents, wanted); i >= 0 {
		in.Incident = &reviewprompt.Incident{}
		if err := recast(r.Incidents[i], in.Incident); err != nil {
			return err
		}
		for _, l := range in.Incident.Links {
			j := slices.IndexFunc(r.Incidents, func(x history.Incident) bool { return x.Kind == l.Kind && x.Key == l.Key && x.Episode == l.Episode })
			if j < 0 {
				continue
			}
			var x reviewprompt.Incident
			if err := recast(r.Incidents[j], &x); err != nil {
				return err
			}
			in.Related = append(in.Related, x)
		}
	}
	fixes, err := h.Fixes(t.Fingerprint)
	if err != nil {
		return err
	}
	for _, f := range fixes { // newest first
		ref, i := f.Incident, in.Incident
		if in.Advice != nil && f.RecommendationID == in.Advice.ID || ref != nil && i != nil && ref.Kind == i.Kind && ref.Key == i.Key && ref.Episode == i.Episode {
			in.Fix = &f.Fix
			for _, c := range f.Checks {
				in.Outcomes = append(in.Outcomes, *c.Report)
			}
			break
		}
	}
	if in.Statements, err = h.Statements(t.Fingerprint); err != nil {
		return err
	}
	o.Section, o.Limit = "plans", 1
	for _, id := range reviewprompt.QueryIDs(*in) {
		o.QueryID = id
		if r, err = h.Report(o); err != nil {
			return err
		}
		if len(r.Plans) == 0 || in.Plan != nil && !r.Plans[0].ObservedAt.After(in.PlanAt) {
			continue
		}
		p, err := h.Plan(r.Plans[0].PlanID)
		if err != nil {
			return err
		}
		if p == nil {
			continue
		}
		if _, err := plan.DecodeDocument(p.Plan); err != nil { // one damaged plan must not cost the brief
			in.Unknown = append(in.Unknown, "the newest plan of statement "+id+": the stored one cannot be read")
			continue
		}
		in.Plan, in.PlanAt = p.Plan, p.ObservedAt
	}
	return nil
}

// recast reads a document of the history as the one of a brief; they share their names.
func recast(from, to any) error {
	raw, err := json.Marshal(from)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, to)
}
