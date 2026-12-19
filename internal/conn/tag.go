package conn

import "strings"

// Marker identifies pgbot's own statements in pg_stat_statements and
// pg_stat_activity, so PGBot (this engine, the macOS app, a teammate's copy)
// never ranks its own monitoring as the application's workload. Every PGBot
// client marks with the same "/* pgbot:" family.
//
// Placed right after the first keyword: PostgreSQL 18+ drops a LEADING comment
// from pg_stat_statements' stored text, and a TRAILING one falls past
// track_activity_query_size (1,024 bytes by default) in pg_stat_activity.
// Statement ids ignore comments, so the marker never splits a statement's
// statistics.
const Marker = "/* pgbot:engine */"

// OwnRow is a one-row source that makes a short statement structurally pgbot's.
// pg_stat_statements ignores comments when it assigns statement ids, so a bare
// "SELECT pg_is_in_recovery()" would share its id — and its stored text — with
// an HA health check or an exporter running the same line, and the marker would
// hide that tool's statement too. Joining this row gives pgbot's own id.
const OwnRow = "(VALUES (0)) AS pgbot(probe)"

// MarkerFamily is what every PGBot marker starts with.
const MarkerFamily = "/* pgbot:"

// Tag inserts Marker after the statement's first keyword (past leading
// whitespace and comments). Idempotent; text with no keyword is returned as is.
func Tag(sql string) string {
	i := 0
	for i < len(sql) {
		switch {
		case sql[i] == ' ' || sql[i] == '\t' || sql[i] == '\n' || sql[i] == '\r':
			i++
		case strings.HasPrefix(sql[i:], "--"):
			if j := strings.IndexByte(sql[i:], '\n'); j >= 0 {
				i += j + 1
			} else {
				return sql
			}
		case strings.HasPrefix(sql[i:], "/*"):
			if j := strings.Index(sql[i:], "*/"); j >= 0 {
				i += j + 2
			} else {
				return sql
			}
		default:
			j := i
			for j < len(sql) && (sql[j] >= 'a' && sql[j] <= 'z' || sql[j] >= 'A' && sql[j] <= 'Z' || sql[j] == '_') {
				j++
			}
			if j == i {
				return sql
			}
			// Already tagged only when a marker sits right here: a filter that
			// mentions the marker text (see otherPGBots) is not a tag.
			if strings.HasPrefix(strings.TrimLeft(sql[j:], " "), MarkerFamily) {
				return sql
			}
			return sql[:j] + " " + Marker + sql[j:]
		}
	}
	return sql
}
