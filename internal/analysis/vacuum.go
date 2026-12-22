package analysis

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/pgrundev/pgbot/internal/advice"
	"github.com/pgrundev/pgbot/internal/conn"
	"github.com/pgrundev/pgbot/internal/model"
)

// Thresholds of the vacuum advisor.
const (
	overdueFactor      = 1.5       // past the trigger by this much, not merely at it
	minDeadForAdvice   = 10_000    // below this a late vacuum costs nothing noticeable
	horizonBlockedXIDs = 100_000   // an older snapshot than this is worth naming when tuples pile up
	hugeTrigger        = 1_000_000 // dead tuples allowed to build up before autovacuum starts
	wraparoundLimit    = 2_146_483_647
)

// Trigger is PostgreSQL's own autovacuum decision for one table, computed from
// the same inputs as relation_needs_vacanalyze() in src/backend/postmaster/
// autovacuum.c. Counts are what the statistics system currently holds.
type Trigger struct {
	Dead, DeadLimit       float64
	Inserts, InsertsLimit float64
	Mods, AnalyzeLimit    float64
	InsertsKnown          bool // PG13+, and not disabled with -1
	Capped                bool // PG18+: autovacuum_vacuum_max_threshold decided DeadLimit
	XIDAge, XIDLimit      float64
	MXIDAge, MXIDLimit    float64
	Disabled              bool     // table option or server setting; wraparound still forces a vacuum
	Assumed               []string // settings the snapshot lacks, taken at their documented default
}

func (t Trigger) VacuumDue() bool {
	return t.Dead > t.DeadLimit || t.InsertsKnown && t.Inserts > t.InsertsLimit
}
func (t Trigger) AnalyzeDue() bool { return t.Mods > t.AnalyzeLimit }
func (t Trigger) FreezeDue() bool {
	return t.XIDAge > t.XIDLimit || t.MXIDAge > t.MXIDLimit
}

// TriggerFor evaluates one table. A storage option overrides the server setting;
// for the freeze ages the lower of the two applies, as in the server.
func TriggerFor(c *model.Context, t model.TableStat) Trigger {
	var out Trigger
	v := c.Server.VersionNum
	get := func(name string, def float64, floor float64) float64 {
		// Two early override fields predate storage_options in stored snapshots.
		if s, ok := t.StorageOptions[name]; ok {
			if f, err := strconv.ParseFloat(s, 64); err == nil && f >= floor {
				return f
			}
		}
		for n, old := range map[string]*float64{
			"autovacuum_vacuum_threshold": t.VacuumThresholdOverride, "autovacuum_vacuum_scale_factor": t.VacuumScaleOverride,
			"autovacuum_analyze_threshold": t.AnalyzeThresholdOverride, "autovacuum_analyze_scale_factor": t.AnalyzeScaleOverride,
		} {
			if n == name && old != nil && *old >= floor {
				return *old
			}
		}
		if f, ok := setting(c, name); ok {
			return f
		}
		out.Assumed = append(out.Assumed, name+"="+strconv.FormatFloat(def, 'f', -1, 64))
		return def
	}
	// The planner's row count, not n_live_tup; "never vacuumed" (-1) counts as 0.
	rows := float64(t.LiveTuples)
	if t.RelTuples != nil {
		rows = math.Max(0, *t.RelTuples)
	}
	out.Dead, out.Mods = float64(t.DeadTuples), float64(t.ModsSinceAnalyze)
	out.DeadLimit = get("autovacuum_vacuum_threshold", 50, 0) + get("autovacuum_vacuum_scale_factor", 0.2, 0)*rows
	if v >= 180000 {
		if limit := get("autovacuum_vacuum_max_threshold", 100_000_000, -1); limit >= 0 && out.DeadLimit > limit {
			out.DeadLimit, out.Capped = limit, true
		}
	}
	if v >= 130000 && t.InsertsSinceVacuum != nil {
		out.Inserts = float64(*t.InsertsSinceVacuum)
		base, scale := get("autovacuum_vacuum_insert_threshold", 1000, -1), get("autovacuum_vacuum_insert_scale_factor", 0.2, 0)
		unfrozen := 1.0
		if v >= 180000 && t.RelAllFrozen != nil && t.RelPages != nil && *t.RelPages > 0 {
			unfrozen = 1 - math.Min(1, float64(*t.RelAllFrozen)/float64(*t.RelPages))
		}
		if base >= 0 {
			out.InsertsKnown, out.InsertsLimit = true, base+scale*rows*unfrozen
		}
	}
	out.AnalyzeLimit = get("autovacuum_analyze_threshold", 50, 0) + get("autovacuum_analyze_scale_factor", 0.1, 0)*rows

	lower := func(name string, def float64) float64 {
		server, ok := setting(c, name)
		if !ok {
			server = def
			out.Assumed = append(out.Assumed, name+"="+strconv.FormatFloat(def, 'f', -1, 64))
		}
		if f, err := strconv.ParseFloat(t.StorageOptions[name], 64); err == nil && f >= 0 {
			return math.Min(f, server)
		}
		return server
	}
	out.XIDLimit, out.MXIDLimit = lower("autovacuum_freeze_max_age", 200_000_000), lower("autovacuum_multixact_freeze_max_age", 400_000_000)
	if t.XIDAge != nil {
		out.XIDAge = float64(*t.XIDAge)
	}
	if t.MXIDAge != nil {
		out.MXIDAge = float64(*t.MXIDAge)
	}
	out.Disabled = t.AutovacuumDisabled || param(c, "autovacuum") == "off" || param(c, "track_counts") == "off"
	slices.Sort(out.Assumed)
	return out
}

const deadNotBloat = "dead-tuple counts are the statistics system's estimate; they are not a measurement of bloat, and vacuum makes space reusable without shrinking the file"

// Vacuum reviews every collected table against PostgreSQL's own trigger rules
// and names what is stopping autovacuum when something is.
func Vacuum(c *model.Context) (out []advice.Advice, notes []string) {
	if c.Tables == nil || c.Tables.Exactness == model.ExactnessUnavailable {
		return nil, nil // reported by NotChecked
	}
	running := map[string]model.ProgressOp{}
	if c.Progress != nil {
		for _, op := range c.Progress.Operations {
			if op.Operation == "vacuum" {
				running[op.Relation] = op
			}
		}
	}
	add := func(a advice.Advice) {
		a.Advisor, a.Basis = advice.AdvisorVacuum, advice.BasisWorkload
		if a.Window == nil {
			a.Window = statsWindow(c)
		}
		out = append(out, finish(a))
	}

	holder, piledUp := oldestHolder(c), 0.0
	var worst []string
	standby := c.Server.InRecovery
	if standby {
		return nil, []string{"vacuum: this is a standby; vacuum runs on the primary, so analyze that instead"}
	}
	for _, t := range allTables(c) {
		name, tr := t.Schema+"."+t.Name, TriggerFor(c, t)
		q := quoted(t.Schema, t.Name)
		op, busy := running[name]
		if !busy {
			op, busy = running[t.Name]
		}

		if a, ok := freezeAdvice(c, t, tr); ok {
			if busy {
				a.Evidence = append(a.Evidence, text("vacuum in progress", progressText(op)))
				a.Action = "A vacuum is running on this table now; let it finish, then check the age again."
				a.SQL, a.Rollback = "", ""
			}
			add(a)
		}
		if t.AutovacuumDisabled {
			sev := model.SeverityWarn
			add(advice.Advice{
				Rule: "vacuum.autovacuum_disabled", Severity: sev, Object: name, Confidence: 0.8,
				Title:    fmt.Sprintf("Autovacuum is switched off for %s", name),
				Evidence: triggerEvidence(tr),
				Action:   "Remove the table's autovacuum_enabled=false option unless a scheduled job vacuums it; then let autovacuum catch up, or run VACUUM once off-peak.",
				SQL:      fmt.Sprintf("ALTER TABLE %s RESET (autovacuum_enabled);", q),
				Risks:    []string{"takes a brief SHARE UPDATE EXCLUSIVE lock; the first autovacuum afterwards may be long and read the whole table"},
				Rollback: fmt.Sprintf("ALTER TABLE %s SET (autovacuum_enabled = false);", q),
				Verify:   advice.Verify{Reason: "a branch cannot show autovacuum keeping up over time"},
				Limitations: []string{deadNotBloat,
					"a scheduled VACUUM job outside PostgreSQL is not visible here"},
			})
			continue
		}
		if tr.Disabled || busy {
			continue
		}
		if tr.Dead > tr.DeadLimit && tr.Dead >= minDeadForAdvice && holder != nil {
			piledUp += tr.Dead
			worst = append(worst, fmt.Sprintf("%s (%s dead)", name, count(tr.Dead)))
			continue // vacuum cannot remove these; see the blocked-horizon advice
		}
		if a, ok := overdueAdvice(c, t, tr); ok {
			add(a)
			continue
		}
		if a, ok := lateTriggerAdvice(c, t, tr); ok {
			add(a)
		}
		if tr.AnalyzeDue() && tr.Mods >= overdueFactor*tr.AnalyzeLimit && tr.Mods >= minDeadForAdvice {
			add(advice.Advice{
				Rule: "vacuum.analyze_overdue", Severity: model.SeverityInfo, Object: name, Confidence: 0.6,
				Title: fmt.Sprintf("Planner statistics for %s are %.1f times past their refresh point", name, tr.Mods/tr.AnalyzeLimit),
				Evidence: append([]advice.Evidence{
					num("rows changed since analyze", tr.Mods, "rows", model.ExactnessCumulative),
					num("auto-analyze trigger", tr.AnalyzeLimit, "rows", model.ExactnessScraped),
				}, overrides(t)...),
				Action:   "Refresh the statistics, then find out why auto-analyze has not: all workers busy, or the table is changing faster than one pass.",
				SQL:      fmt.Sprintf("ANALYZE %s;", q),
				Risks:    []string{"samples the table (some read I/O); plans may change once statistics are fresh"},
				Rollback: "none needed; ANALYZE only replaces statistics",
				Verify:   advice.Verify{Reason: "a branch cannot reproduce the timing of auto-analyze"},
			})
		}
	}
	if holder != nil && piledUp > 0 {
		add(horizonAdvice(c, *holder, piledUp, worst))
	}
	if v := param(c, "autovacuum"); v == "off" {
		notes = append(notes, "vacuum: autovacuum is off for the whole server; only wraparound protection still runs (see the autovacuum_off finding)")
	}
	return out, notes
}

// triggerEvidence shows both sides of each comparison the server makes.
func triggerEvidence(tr Trigger) []advice.Evidence {
	limit := num("vacuum trigger", tr.DeadLimit, "rows", model.ExactnessScraped)
	if tr.Capped {
		limit.Text = "capped by autovacuum_vacuum_max_threshold"
	}
	ev := []advice.Evidence{num("dead rows", tr.Dead, "rows", exactEstimated), limit}
	if tr.InsertsKnown {
		ev = append(ev, num("rows inserted since vacuum", tr.Inserts, "rows", model.ExactnessCumulative),
			num("insert vacuum trigger", tr.InsertsLimit, "rows", model.ExactnessScraped))
	}
	return ev
}

func overrides(t model.TableStat) []advice.Evidence {
	if len(t.StorageOptions) == 0 {
		return nil
	}
	var kv []string
	for k, v := range t.StorageOptions {
		kv = append(kv, k+"="+v)
	}
	slices.Sort(kv)
	return []advice.Evidence{text("table overrides", strings.Join(kv, ", "))}
}

func assumed(tr Trigger) []string {
	if len(tr.Assumed) == 0 {
		return nil
	}
	return []string{"the snapshot lacks these settings, so PostgreSQL's defaults were used: " + strings.Join(tr.Assumed, ", ")}
}

func progressText(op model.ProgressOp) string {
	s := op.Phase
	if op.Pct != nil {
		s += fmt.Sprintf(" (%.0f%%)", *op.Pct)
	}
	return s
}

// oldestHolder is what keeps vacuum from removing recent dead rows, when it is
// old enough to matter.
func oldestHolder(c *model.Context) *model.HorizonHolder {
	if c.Horizon == nil {
		return nil
	}
	var oldest *model.HorizonHolder
	for _, h := range c.Horizon.Holders {
		if h.XminAge = userRowAge(c, h); h.XminAge >= horizonBlockedXIDs && (oldest == nil || h.XminAge > oldest.XminAge) {
			oldest = &h
		}
	}
	return oldest
}

// userRowAge is how far a holder keeps back the rows of ordinary tables. A slot's
// catalog_xmin, all that a logical slot normally has, protects system catalogs only.
func userRowAge(c *model.Context, h model.HorizonHolder) int64 {
	if h.Source == "replication_slot" && c.Replication != nil {
		for _, s := range c.Replication.Slots {
			switch {
			case s.Name != h.Holder:
			case s.XminAge != nil:
				return *s.XminAge
			case s.CatalogXminAge != nil:
				return 0
			}
		}
	}
	return h.XminAge
}

func overdueAdvice(c *model.Context, t model.TableStat, tr Trigger) (advice.Advice, bool) {
	name := t.Schema + "." + t.Name
	dead := tr.Dead >= overdueFactor*tr.DeadLimit && tr.Dead >= minDeadForAdvice
	ins := tr.InsertsKnown && tr.Inserts >= overdueFactor*tr.InsertsLimit && tr.Inserts >= 10*minDeadForAdvice
	if !dead && !ins {
		return advice.Advice{}, false
	}
	what, sev, conf := "dead rows", model.SeverityWarn, 0.65
	if !dead {
		// Inserts only delay freezing and index-only scans; nothing is wasted yet.
		what, sev, conf = "inserted rows", model.SeverityInfo, 0.5
	}
	ev := append(triggerEvidence(tr), overrides(t)...)
	last := "never since statistics began"
	if t.LastAutovac != nil {
		last = t.LastAutovac.UTC().Format("2006-01-02 15:04 MST")
		if c.CollectedAt.Sub(*t.LastAutovac) < naptime(c)*3 {
			conf -= 0.25 // one just ran: the counters may simply not have caught up
		}
	}
	ev = append(ev, text("last autovacuum", last))
	workers, _ := setting(c, "autovacuum_max_workers")
	cause := "Check that workers are free (autovacuum_max_workers) and not throttled to a crawl (autovacuum_vacuum_cost_limit, autovacuum_vacuum_cost_delay)."
	if c.Activity != nil && workers > 0 && float64(c.Activity.AutovacuumWorkers) >= workers {
		ev = append(ev, text("autovacuum workers", fmt.Sprintf("%d of %.0f busy", c.Activity.AutovacuumWorkers, workers)))
		cause = "Every autovacuum worker is busy, so this table is waiting its turn. Raising autovacuum_vacuum_cost_limit helps more than adding workers: they share one budget."
	}
	return advice.Advice{
		Rule: "vacuum.overdue", Severity: sev, Object: name, Confidence: conf,
		Title:       fmt.Sprintf("Autovacuum is behind on %s: %s are past the trigger", name, what),
		Evidence:    ev,
		Assumptions: assumed(tr),
		Limitations: []string{deadNotBloat, "one snapshot cannot tell a table that crossed the trigger a minute ago from one that has waited for hours"},
		Action:      "Run one manual vacuum off-peak to catch up. " + cause,
		SQL:         fmt.Sprintf("VACUUM (ANALYZE) %s;", quoted(t.Schema, t.Name)),
		Risks:       []string{"reads much of the table and its indexes; a manual VACUUM is not throttled unless vacuum_cost_delay is set", "cannot run inside a transaction block"},
		Rollback:    "none needed; a VACUUM can be cancelled at any time",
		Verify:      advice.Verify{Reason: "a branch cannot show autovacuum keeping up under the real write load"},
	}, true
}

// lateTriggerAdvice: on a big table the default 20% means millions of dead rows
// before anything happens. Only worth raising when the table really churns.
func lateTriggerAdvice(c *model.Context, t model.TableStat, tr Trigger) (advice.Advice, bool) {
	if tr.DeadLimit < hugeTrigger || tr.Dead < 0.25*tr.DeadLimit || t.RelTuples == nil {
		return advice.Advice{}, false
	}
	const scale = 0.02
	base, _ := setting(c, "autovacuum_vacuum_threshold")
	next := base + scale**t.RelTuples
	if next >= tr.DeadLimit/2 {
		return advice.Advice{}, false
	}
	q := quoted(t.Schema, t.Name)
	a := advice.Advice{
		Rule: "vacuum.trigger_too_late", Severity: model.SeverityInfo, Object: t.Schema + "." + t.Name, Confidence: 0.55,
		Title: fmt.Sprintf("Autovacuum waits for %s dead rows on %s.%s before it starts", count(tr.DeadLimit), t.Schema, t.Name),
		Evidence: append(append(triggerEvidence(tr), num("rows", *t.RelTuples, "rows", exactEstimated),
			num("trigger after the change", next, "rows", exactEstimated)), overrides(t)...),
		Assumptions: append(assumed(tr), "the table keeps changing at a similar pace"),
		Limitations: []string{deadNotBloat},
		Action:      "Lower the scale factor for this table only, so vacuums come more often and each has less to do.",
		SQL:         fmt.Sprintf("ALTER TABLE %s SET (autovacuum_vacuum_scale_factor = %g);", q, scale),
		Risks: []string{"more frequent vacuums: more steady read I/O and a worker busy more often; every run scans all indexes when it removes rows",
			"takes a brief SHARE UPDATE EXCLUSIVE lock"},
		Rollback: fmt.Sprintf("ALTER TABLE %s RESET (autovacuum_vacuum_scale_factor);", q),
		Verify:   advice.Verify{Reason: "a branch cannot reproduce the write load that decides this"},
	}
	if old, ok := t.StorageOptions["autovacuum_vacuum_scale_factor"]; ok {
		a.Rollback = fmt.Sprintf("ALTER TABLE %s SET (autovacuum_vacuum_scale_factor = %s);", q, old)
	}
	if changes, days := churn(t), statsDays(c); days >= 1 && changes > 0 {
		a.Evidence = append(a.Evidence, num("rows updated or deleted per day", changes/days, "rows/day", model.ExactnessCumulative))
	}
	return a, true
}

func churn(t model.TableStat) float64 {
	n := float64(t.Updates)
	if t.Deletes != nil {
		n += float64(*t.Deletes)
	}
	return n
}

// freezeAdvice covers transaction-id and multixact age. Passing
// autovacuum_freeze_max_age is routine — it starts a forced vacuum. Being far
// past it means that vacuum is not finishing.
func freezeAdvice(c *model.Context, t model.TableStat, tr Trigger) (advice.Advice, bool) {
	kind, age, limit := "transaction IDs", tr.XIDAge, tr.XIDLimit
	if limit <= 0 || tr.MXIDLimit > 0 && tr.MXIDAge/tr.MXIDLimit > age/limit {
		kind, age, limit = "multixact IDs", tr.MXIDAge, tr.MXIDLimit
	}
	if limit <= 0 || age < overdueFactor*limit {
		return advice.Advice{}, false
	}
	failsafe, ok := setting(c, "vacuum_failsafe_age")
	if !ok {
		failsafe = 1_600_000_000
	}
	sev := model.SeverityWarn
	if age >= failsafe || age >= 0.6*wraparoundLimit {
		sev = model.SeverityCritical
	}
	name := t.Schema + "." + t.Name
	a := advice.Advice{
		Rule: "vacuum.freeze_overdue", Severity: sev, Object: name, Confidence: 0.8,
		Title: fmt.Sprintf("%s holds %s %s old, %.1f times past the forced-vacuum age", name, count(age), kind, age/limit),
		Evidence: append([]advice.Evidence{
			num("oldest unfrozen "+kind, age, "transactions", model.ExactnessScraped),
			num("forced vacuum age", limit, "transactions", model.ExactnessScraped),
			num("share of the wraparound limit", age/wraparoundLimit, "ratio", model.ExactnessScraped),
		}, overrides(t)...),
		Assumptions: assumed(tr),
		Limitations: []string{"the table's TOAST relation has its own age, which is not shown here"},
		Action:      "A forced vacuum should have fixed this already. Find what stops it (a long transaction, repeated cancellations by DDL, throttling), then freeze the table.",
		SQL:         fmt.Sprintf("VACUUM (FREEZE, VERBOSE) %s;", quoted(t.Schema, t.Name)),
		Risks:       []string{"reads every page that is not already frozen and writes WAL for the ones it freezes", "cannot run inside a transaction block"},
		Rollback:    "none needed; a VACUUM can be cancelled at any time",
		Verify:      advice.Verify{Reason: "a branch cannot show whether the production vacuum completes"},
	}
	if h := oldestHolder(c); h != nil {
		a.Evidence = append(a.Evidence, text("oldest snapshot", holderText(*h)))
		a.Action = "First release the old snapshot named in the evidence: until then a vacuum cannot freeze rows newer than it. Then freeze the table."
	}
	if t.AutovacuumDisabled {
		a.Limitations = append(a.Limitations, "autovacuum_enabled=false does not stop the forced vacuum, so its absence has another cause")
	}
	return a, true
}

func holderText(h model.HorizonHolder) string {
	s := fmt.Sprintf("%s %s, %s transactions behind", strings.ReplaceAll(h.Source, "_", " "), h.Holder, count(float64(h.XminAge)))
	if h.AgeSec > 0 {
		s += fmt.Sprintf(", open for %.0fs", h.AgeSec)
	}
	return s
}

func horizonAdvice(c *model.Context, h model.HorizonHolder, dead float64, tables []string) advice.Advice {
	a := advice.Advice{
		Rule: "vacuum.horizon_blocked", Severity: model.SeverityWarn, Object: h.Source, Confidence: 0.8,
		Title: fmt.Sprintf("Vacuum cannot remove %s dead rows: %s is holding an old snapshot", count(dead), describeHolder(h)),
		Evidence: []advice.Evidence{
			text("holder", holderText(h)),
			num("snapshot age", float64(h.XminAge), "transactions", model.ExactnessScraped),
			num("dead rows waiting", dead, "rows", exactEstimated),
			text("tables", strings.Join(tables[:min(len(tables), 5)], ", ")),
		},
		Window:      &advice.Window{From: c.CollectedAt.UTC(), To: c.CollectedAt.UTC()},
		Limitations: []string{deadNotBloat, "part of the dead rows may be older than the snapshot and removable; only the vacuum log says how many"},
		Risks:       []string{"more vacuums or lower thresholds will not help while the snapshot is held; they only repeat the same scan"},
		Verify:      advice.Verify{Reason: "the holder exists only on this server"},
	}
	switch h.Source {
	case "backend":
		a.Action = "Find out what this session is doing and end its transaction. If it is abandoned, terminate it, and set idle_in_transaction_session_timeout so it cannot happen again."
		a.SQL = fmt.Sprintf("SELECT pid, state, application_name, xact_start, backend_xmin FROM pg_stat_activity WHERE pid = %d;", safePID(h.Holder))
		a.Rollback = "none; ending a session rolls its open transaction back"
	case "replication_slot":
		a.Action = "Check the slot's consumer. Restart it if it should be running; drop the slot only after confirming nothing depends on it."
		a.SQL = "SELECT slot_name, slot_type, active, xmin, catalog_xmin, restart_lsn FROM pg_replication_slots;"
		a.Rollback = "none; a dropped slot cannot be restored and its consumer must be rebuilt"
	case "standby_feedback":
		a.Action = "A query on the standby is holding the primary's cleanup back through hot_standby_feedback. Shorten that query, or accept recovery conflicts by turning the feedback off on that standby."
		a.SQL = "SELECT application_name, state, backend_xmin, age(backend_xmin) FROM pg_stat_replication;"
		a.Rollback = "set hot_standby_feedback back to its former value on the standby and reload"
	case "prepared_xact":
		a.Action = "A prepared transaction was never finished. Ask its transaction manager for the outcome, then COMMIT PREPARED or ROLLBACK PREPARED it by its gid."
		a.SQL = "SELECT gid, prepared, owner, database FROM pg_prepared_xacts ORDER BY prepared;"
		a.Rollback = "none; finishing a prepared transaction is final"
	default:
		a.Action = "Release the holder named in the evidence."
	}
	return a
}

func describeHolder(h model.HorizonHolder) string {
	switch h.Source {
	case "backend":
		return "session " + h.Holder
	case "replication_slot":
		return "replication slot " + conn.QuoteIdent(h.Holder)
	case "standby_feedback":
		return "a standby query"
	case "prepared_xact":
		return "an unfinished prepared transaction"
	}
	return h.Source
}

func safePID(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}
