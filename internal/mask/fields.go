package mask

import "strings"

// A rule says what may stand in a string field.
type rule string

const (
	keep        rule = "keep"        // PostgreSQL's or PGBot's own words, versions, or the name of a database object
	derived     rule = "derived"     // text PGBot writes from other, masked fields
	byRow       rule = "by row"      // decided in masker.special
	role        rule = "role"        // numbered
	application rule = "application" // numbered
	address     rule = "address"     // numbered
	statement   rule = "statement"   // conn.ScrubStatement
	expression  rule = "expression"  // SQL from the catalog, constants numbered
	reason      rule = "reason"      // Reason
	operator    rule = "operator"    // text from the local configuration file: dropped
)

var rules = func() map[string]rule {
	out := map[string]rule{}
	for r, list := range map[rule]string{
		keep: `
			Context: SchemaVersion Profile Fingerprint DeltaSuppressedReason
			ServerInfo: VersionText Database Provider InstanceRole Extensions Capabilities
			Section: Exactness
			Activity: ByState WaitEvents
			ConnGroup: State
			BlockingRow: WaitEvent
			BlockingRoot: State
			LockTypeTotal: LockType
			TableStat: Schema Name
			PartitionRollup: Schema Name
			IndexStat: Schema Table Name Columns Method
			RedundantIndex: Schema Table Name CoveredBy
			UnindexedFK: Schema Table Constraint Columns ColumnNames
			IndexDetail: Schema Table Name Method Options Collations Include Constraint
			Replication: ReceiverStatus Unavailable
			ReplicaRow: State SyncState
			ReplicationSlot: Name Type Database WALStatus Invalidation
			Subscription: Name
			HorizonHolder: Source Detail
			SequenceUsage: Schema Name OwnedBy
			NarrowIdentityColumn: Schema Table Column Type
			ProgressOp: Operation Relation Phase
			Archiver: LastArchivedWAL LastFailedWAL
			ChecksumFailure: Database
			CollationMismatch: Kind Name Provider Recorded Actual
			PublishedTable: Schema Name Identity Publications
			Security: APIRoles
			SecurityCheck: Finding State Reason
			SecuredRelation: Schema Name Kind Anon Authenticated
			DefinerFunction: Schema Name Arguments
			Delta: ID Severity Note
			Event: Kind Object
			ActivePeak: Source
			HostMemory: Scope
			WaitBucket: Type
			WaitEvent: Event
			QueryWaits: TopType TopEvent
			ComparedPeriods: Source
			SequenceOutlook: Sequence`,
		derived: `
			HealthScore: State Completeness Gaps Other
			CategoryScore: Category State IDs
			Finding: ID Object Category Severity Title Detail Evidence Objects Remediation Caveats Related SuppressionRule SeverityRemapped NewObjects RowKeys
			Fix: SQL Risk Notes
			Impact: Dimension Estimate Basis
			SafetyGuard: ID Kind Action Text Verify
			AdviceRef: ID Advisor Rule Severity Title Object QueryID Basis
			Unchecked: Area Missing Next`,
		byRow: `
			Settings: Overrides Params
			TableStat: StorageOptions
			HorizonHolder: Holder
			Delta: Subject
			Event: Before After`,
		role:        `ConnGroup: User`,
		application: "ConnGroup: AppName\nBlockingRoot: AppName\nReplicaRow: AppName",
		address:     "ReplicaRow: ClientAddr\nServerInfo: Instance",
		statement:   "BlockingRow: BlockedQuery\nQueryStat: Query\nQueryWaits: SampleText",
		expression:  "IndexStat: Definition\nIndexDetail: Keys Opclasses Predicate Definition",
		reason:      "Section: Reason\nWaitProfile: Reason",
		operator:    "Context: ConfigWarnings\nFinding: SuppressionReason",
	} {
		for line := range strings.SplitSeq(list, "\n") {
			typ, fields, _ := strings.Cut(strings.TrimSpace(line), ":")
			for f := range strings.FieldsSeq(fields) {
				out[typ+"."+f] = r
			}
		}
	}
	return out
}()

func words(s string) map[string]bool {
	out := map[string]bool{}
	for w := range strings.FieldsSeq(s) {
		out[w] = true
	}
	return out
}

var (
	// Settings that take one of PostgreSQL's own words (vartype enum up to
	// PostgreSQL 19), and text settings without a private meaning.
	wordSettings = words(`archive_mode backslash_quote bytea_output client_min_messages composite_type_mismatch compute_query_id
		constraint_exclusion debug_logical_replication_streaming debug_parallel_query default_toast_compression
		default_transaction_isolation dynamic_shared_memory_type file_copy_method file_extend_method force_parallel_mode huge_pages
		huge_pages_status icu_validation_level IntervalStyle io_method log_error_verbosity log_min_error_statement log_min_messages
		log_statement password_encryption plan_cache_mode recovery_init_sync_method recovery_prefetch recovery_target_action
		session_replication_role shared_memory_type ssl_max_protocol_version ssl_min_protocol_version stats_fetch_consistency
		synchronous_commit syslog_facility trace_recovery_messages track_functions transaction_isolation wal_compression wal_level
		wal_sync_method xmlbinary xmloption effective_wal_level timing_clock_source
		client_encoding server_encoding server_version DateStyle TimeZone log_timezone log_destination
		lc_collate lc_ctype lc_messages lc_monetary lc_numeric lc_time
		pgaudit.log pgaudit.log_parameter auto_explain.log_format auto_explain.log_level pg_stat_statements.track`)
	// Text settings: a number in them is somebody's value, not a quantity.
	textSettings = words(`application_name archive_cleanup_command archive_command archive_library backtrace_functions bonjour_name
		cluster_name config_file createrole_self_grant data_directory debug_io_direct default_table_access_method default_tablespace
		default_text_search_config dynamic_library_path event_source extension_control_path extension_destdir external_pid_file hba_file hosts_file
		ident_file jit_provider krb_server_keyfile listen_addresses local_preload_libraries log_connections log_directory log_filename
		log_line_prefix oauth_validator_libraries output_plugin_libraries primary_conninfo primary_slot_name promote_trigger_file
		recovery_end_command recovery_target recovery_target_lsn recovery_target_name recovery_target_time recovery_target_timeline
		recovery_target_xid restore_command restrict_nonsystem_relation_kind search_path ssl_ca_file ssl_cert_file ssl_ciphers ssl_crl_dir
		ssl_crl_file ssl_dh_params_file ssl_ecdh_curve ssl_groups ssl_key_file ssl_library ssl_passphrase_command ssl_tls13_ciphers
		synchronized_standby_slots syslog_ident temp_tablespaces timezone_abbreviations unix_socket_directories unix_socket_group
		wal_consistency_checking pgaudit.role`)
	// Extensions whose numbers and switches are known to be configuration.
	extensionSettings = words(`pg_stat_statements auto_explain pgaudit pg_prewarm plpgsql pg_trgm`)
)
