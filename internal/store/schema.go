package store

import _ "embed"

// SchemaVersion is the head migration version this binary expects.
const SchemaVersion = 85

// baseVersion is the version of baseSchema. A store below it does not open.
const baseVersion = 80

// migrations returns the steps after the base schema. Index i is version baseVersion+1+i.
// Append only. Never edit an applied step.
//
// AUTOINCREMENT (run_segments.id, run_events.id, event_log.seq) is a known
// Postgres-port blocker. Leave it until the port is scheduled; a migration
// purely for portability has no payoff on SQLite.
func migrations() []string {
	return []string{
		// 81: secret names bind to sources. A name with no row is in the Trebi store.
		`CREATE TABLE secret_bindings (
			name       TEXT PRIMARY KEY,
			source     TEXT NOT NULL,
			ref        TEXT NOT NULL,
			revision   INTEGER NOT NULL DEFAULT 1,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);
		CREATE TABLE secret_activity (
			id     TEXT PRIMARY KEY,
			name   TEXT NOT NULL,
			source TEXT NOT NULL,
			kind   TEXT NOT NULL,
			run_id TEXT,
			actor  TEXT,
			at     TEXT NOT NULL
		);
		CREATE INDEX secret_activity_name_at ON secret_activity(name, at);
		CREATE INDEX secret_activity_source_at ON secret_activity(source, at);`,
		// 82: a run records the harness it stands in for. A pause can hold the jobs of a harness near its limit.
		`ALTER TABLE runs ADD COLUMN backup_for TEXT NOT NULL DEFAULT '';
		ALTER TABLE pauses ADD COLUMN no_backup INTEGER NOT NULL DEFAULT 0;
		CREATE INDEX idx_runs_backup_for ON runs(backup_for, started_at) WHERE backup_for != '';`,
		// 83: a run records the send mode of each connection (a JSON map of connection id to trebi or direct).
		`ALTER TABLE runs ADD COLUMN send_json TEXT NOT NULL DEFAULT '{}';`,
		// 84: a held send keeps its owner agent and the room names at hold time. An open send_held item keeps a working action after the scope rename.
		`ALTER TABLE outbox ADD COLUMN agent TEXT NOT NULL DEFAULT '';
		ALTER TABLE outbox ADD COLUMN place_json TEXT;
		UPDATE inbox_items SET actions = REPLACE(REPLACE(actions, 'scope=contacts', 'scope=contact'), '"send_release_contacts"', '"send_allow_contact"')
		WHERE alert_kind = 'send_held' AND done_at IS NULL;`,
		// 85: a usage window can say that the use is below a level, with no exact number.
		`ALTER TABLE harness_usage ADD COLUMN below_percent REAL NOT NULL DEFAULT 0;`,
	}
}

//go:embed schema.sql
var baseSchemaSQL string

// baseSchema returns the full schema at baseVersion as one SQL script.
// migrate makes schema_migrations, so the script leaves it out.
func baseSchema() string { return baseSchemaSQL }
