package model

// SchemaVersion is the semver of the Context JSON contract. Agents and scripts
// pin against it, so bump the MAJOR on any breaking field change (removed or
// renamed field, changed type or units), the MINOR on additive fields.
//
// 1.1.0 (Phase 1): additive only — Events, WaitProfile, the T2 window/suppression
// fields, and Finding.Impact/Confidence/Caveats. No v1.0.0 field changed type or
// meaning, so a 1.0.0 consumer still parses 1.1.0 output (it ignores the new keys).
//
// 1.2.0: additive only — IndexStat gains columns/method/unique/primary (feeding
// index/code correlation). A 1.1.0 consumer still parses 1.2.0 output.
//
// 1.3.0: additive only — Context gains the `collation` section (collation version
// drift, PG15+). A 1.2.0 consumer still parses 1.3.0 output.
//
// 1.4.0: additive only — ServerInfo gains instance/instance_role, naming the
// cluster member a report came from under --all-instances. Both are omitted on a
// single-instance run, so a 1.3.0 consumer still parses 1.4.0 output.
//
// 1.5.0: additive only — Context gains the `replica_identity` section (published
// tables with no usable replica identity). A 1.4.0 consumer still parses it.
//
// 1.6.0: additive only — Activity gains longest_idle_xact_sec (idle-in-transaction
// age measured on idle sessions only); SequenceUsage gains optional floor,
// increment, cycle and column_limited (direction- and column-aware bounds); a
// collation mismatch gains `unreferenced` (nothing uses that collation). New keys
// are omitted when unset, so a 1.5.0 consumer still parses 1.6.0 output.
//
// 1.7.0: additive only — Context gains `provider_expected`: checks that tripped on
// something the detected provider does by design, moved out of `findings`. Omitted
// when empty, so a 1.6.0 consumer still parses 1.7.0 output.
const SchemaVersion = "1.7.0"
