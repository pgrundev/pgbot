package advice

// Rules are all recommendations the advisors can give, with what each one says.
// TestRules_areAllListed compares them with the code.
var Rules = map[string]string{
	"index.missing":     "An index that a query filtering or sorting this way would use; planner-checked where HypoPG is installed.",
	"index.foreign_key": "A foreign key without an index on the referencing side.",
	"index.duplicate":   "Two indexes with the same definition.",
	"index.overlapping": "An index whose work another one already does.",
	"index.unused":      "An index without a scan in a long enough window.",
	"index.low_use":     "An index with very few scans for what it costs.",
	"index.invalid":     "An index left invalid by a failed concurrent build.",

	"query.slower_per_call":   "A statement that takes longer per call than in the period before, with the likely cause.",
	"query.more_calls":        "A statement that costs more because it runs more often.",
	"query.new_load":          "A statement that was not there before and takes a noticeable share.",
	"query.spills_every_call": "A statement that writes temporary files at every call.",

	"vacuum.overdue":             "A table past its autovacuum threshold.",
	"vacuum.trigger_too_late":    "A table whose settings start autovacuum late for its size.",
	"vacuum.autovacuum_disabled": "Autovacuum turned off, for a table or everywhere.",
	"vacuum.analyze_overdue":     "Planner statistics older than the table's changes allow.",
	"vacuum.freeze_overdue":      "A table close to a forced anti-wraparound vacuum.",
	"vacuum.horizon_blocked":     "Something old keeps vacuum from removing dead rows.",

	"plan.estimate_miss":  "A step whose row estimate is far off, where the error starts.",
	"plan.spill":          "A sort or hash that did not fit in work_mem.",
	"plan.filter_discard": "A scan that reads many rows only to discard them.",
	"plan.repeated_step":  "A step that runs very many times.",
}
