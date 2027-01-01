package store

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pgrundev/pgbot/internal/advice"
	"github.com/pgrundev/pgbot/internal/model"
	"github.com/pgrundev/pgbot/internal/plan"
	"github.com/pgrundev/pgbot/internal/workbook"
)

func TestAdviceLifecycle(t *testing.T) {
	st, now := openTemp(t), time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	mk := func(sev, title string) advice.Advice {
		return advice.Advice{ID: advice.StableID("index.missing", "public.t(a)", ""), Rule: "index.missing", Advisor: advice.AdvisorIndex,
			Title: title, Severity: sev, Object: "public.t(a)"}
	}
	id := mk("", "").ID
	ran, blind := map[string]bool{advice.AdvisorIndex: true}, map[string]bool{}
	sync := func(evaluated map[string]bool, as ...advice.Advice) string {
		t.Helper()
		now = now.Add(time.Hour)
		if _, err := st.SyncAdvice("fp", now, as, evaluated); err != nil {
			t.Fatal(err)
		}
		r, err := st.GetAdvice("fp", id)
		if err != nil {
			t.Fatal(err)
		}
		return r.State
	}
	want := func(got, state, when string) {
		t.Helper()
		if got != state {
			t.Fatalf("%s: state %q, want %q", when, got, state)
		}
	}
	info := mk(model.SeverityInfo, "a")
	want(sync(ran, info), advice.StateNew, "first seen")
	want(sync(ran, info), advice.StateOpen, "seen again")
	want(sync(ran, mk(model.SeverityWarn, "a")), advice.StateChanged, "more severe")
	want(sync(blind), advice.StateChanged, "silence without evidence is not a fix")
	want(sync(ran), advice.StateResolved, "gone with evidence")
	want(sync(ran, info), advice.StateReopened, "back again")
	if _, err := st.SetAdviceState("fp", id, advice.StateDismissed, "no", now); err != nil {
		t.Fatal(err)
	}
	want(sync(ran, info), advice.StateDismissed, "a dismissal holds")
	if d, err := st.DismissedAdvice("fp"); err != nil || !d[id] {
		t.Fatalf("dismissed = %v, %v", d, err)
	}
	if rs, _ := st.ListAdvice("fp", false, 10); len(rs) != 0 {
		t.Errorf("a dismissed recommendation is not in the default list: %v", rs)
	}
	want(sync(ran, mk(model.SeverityCritical, "a")), advice.StateReopened, "worse than when it was dismissed")
	if _, err := st.GetAdvice("fp", "adv_none"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown id: %v", err)
	}
}

func TestPlansAndWorkbooks(t *testing.T) {
	st, now := openTemp(t), time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	d, err := plan.Import([]byte(`[{"Plan":{"Node Type":"Seq Scan","Relation Name":"t","Filter":"(email = 'a@example.com'::text)","Total Cost":10}}]`),
		plan.ImportOptions{ObservedAt: now, QueryID: "7"})
	if err != nil {
		t.Fatal(err)
	}
	for i, fresh := range []bool{true, false} {
		if got, err := st.SavePlan("fp", d, now); err != nil || got != fresh {
			t.Fatalf("import %d: fresh=%v err=%v", i+1, got, err)
		}
	}
	got, err := st.GetPlan(d.PlanID[:12])
	if err != nil || got.PlanID != d.PlanID {
		t.Fatalf("by prefix: %+v %v", got, err)
	}
	if ps, err := st.PlansFor("fp"); err != nil || len(ps) != 1 {
		t.Errorf("PlansFor: %v %v", ps, err)
	}
	if ps, err := st.ListPlans("other", "", 10); err != nil || len(ps) != 0 {
		t.Errorf("another target sees %v %v", ps, err)
	}
	var raw string
	if err := st.db.QueryRow(`SELECT doc FROM plans`).Scan(&raw); err != nil || strings.Contains(raw, "example.com") {
		t.Errorf("a constant reached the store: %s %v", raw, err)
	}

	w, err := workbook.New("lookup", workbook.Query{QueryID: "7"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SaveWorkbook(w, now); err != nil {
		t.Fatal(err)
	}
	if back, err := st.GetWorkbook(w.ID); err != nil || back.Title != "lookup" {
		t.Errorf("workbook: %+v %v", back, err)
	}
	if _, err := st.Prune("fp"); err != nil {
		t.Fatal(err)
	}
	if ps, _ := st.ListPlans("fp", "", 10); len(ps) != 0 {
		t.Error("prune must delete the target's plans")
	}
}
