package store

import _ "embed"

// SchemaVersion is the head migration version this binary expects.
const SchemaVersion = 97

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
		// 86: a version holds a set of files. The entry, the manifest, the revision and the update time move to the version row. size_bytes is the total of the version.
		`CREATE TABLE artifact_files (
			artifact_id TEXT NOT NULL,
			n           INTEGER NOT NULL,
			path        TEXT NOT NULL,
			sha256      TEXT NOT NULL,
			size_bytes  INTEGER NOT NULL,
			mime        TEXT NOT NULL,
			PRIMARY KEY (artifact_id, n, path),
			FOREIGN KEY (artifact_id, n) REFERENCES artifact_versions(artifact_id, n) ON DELETE CASCADE
		);
		CREATE INDEX artifact_files_sha ON artifact_files(sha256);
		INSERT INTO artifact_files SELECT artifact_id, n, file_name, sha256, size_bytes, mime FROM artifact_versions;
		ALTER TABLE artifact_versions ADD COLUMN entry TEXT NOT NULL DEFAULT '';
		ALTER TABLE artifact_versions ADD COLUMN manifest_json TEXT NOT NULL DEFAULT '';
		ALTER TABLE artifact_versions ADD COLUMN rev INTEGER NOT NULL DEFAULT 1;
		ALTER TABLE artifact_versions ADD COLUMN updated_at TEXT NOT NULL DEFAULT '';
		UPDATE artifact_versions SET entry = file_name, updated_at = created_at;
		DROP INDEX artifact_versions_sha;
		ALTER TABLE artifact_versions DROP COLUMN sha256;
		ALTER TABLE artifact_versions DROP COLUMN mime;
		ALTER TABLE artifact_versions DROP COLUMN file_name;`,
		// 87: the access of an artifact to a connection operation replaces the approval of a version. A page can read or change data only through an allowed operation.
		`CREATE TABLE artifact_access (
			artifact_id       TEXT NOT NULL REFERENCES artifacts(id) ON DELETE CASCADE,
			connection        TEXT NOT NULL,
			operation         TEXT NOT NULL,
			write             INTEGER NOT NULL DEFAULT 0,
			state             TEXT NOT NULL,
			mode              TEXT NOT NULL DEFAULT 'ask',
			requested_version INTEGER NOT NULL,
			decided_by        TEXT NOT NULL DEFAULT '',
			decided_at        TEXT NOT NULL DEFAULT '',
			created_at        TEXT NOT NULL,
			updated_at        TEXT NOT NULL,
			PRIMARY KEY (artifact_id, connection, operation)
		);
		ALTER TABLE artifact_versions DROP COLUMN approval;
		ALTER TABLE artifact_versions DROP COLUMN decided_by;
		ALTER TABLE artifact_versions DROP COLUMN decided_at;
		ALTER TABLE artifacts DROP COLUMN live_version;
		DELETE FROM inbox_items WHERE alert_kind = 'artifact_sources';`,
		// 88: the documents that the db capability of a page keeps. A viewer is empty in a shared collection.
		`CREATE TABLE artifact_records (
			artifact_id TEXT NOT NULL REFERENCES artifacts(id) ON DELETE CASCADE,
			collection  TEXT NOT NULL,
			viewer      TEXT NOT NULL DEFAULT '',
			key         TEXT NOT NULL,
			doc_json    TEXT NOT NULL,
			revision    INTEGER NOT NULL DEFAULT 1,
			updated_at  TEXT NOT NULL,
			PRIMARY KEY (artifact_id, collection, viewer, key)
		);`,
		// 89: the model tokens that the ask capability of a page used each day. The daily cap reads it.
		`CREATE TABLE artifact_ask_usage (
			artifact_id TEXT NOT NULL REFERENCES artifacts(id) ON DELETE CASCADE,
			day         TEXT NOT NULL,
			tokens      INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (artifact_id, day)
		);`,
		// 90: the datasets of an artifact. A data version lists the Parquet files of one index. Files never change, so a version holds the shas of its files.
		`CREATE TABLE artifact_datasets (
			artifact_id  TEXT NOT NULL REFERENCES artifacts(id) ON DELETE CASCADE,
			name         TEXT NOT NULL,
			version      INTEGER NOT NULL DEFAULT 0,
			index_sha256 TEXT NOT NULL DEFAULT '',
			rows         INTEGER NOT NULL DEFAULT 0,
			bytes        INTEGER NOT NULL DEFAULT 0,
			as_of        TEXT NOT NULL DEFAULT '',
			error        TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (artifact_id, name)
		);
		CREATE TABLE dataset_versions (
			artifact_id  TEXT NOT NULL,
			name         TEXT NOT NULL,
			version      INTEGER NOT NULL,
			index_sha256 TEXT NOT NULL,
			reason       TEXT NOT NULL,
			actor        TEXT NOT NULL DEFAULT '',
			inputs_json  TEXT NOT NULL DEFAULT '',
			rows         INTEGER NOT NULL,
			bytes        INTEGER NOT NULL,
			warnings_json TEXT NOT NULL DEFAULT '',
			error        TEXT NOT NULL DEFAULT '',
			took_ms      INTEGER NOT NULL DEFAULT 0,
			created_at   TEXT NOT NULL,
			PRIMARY KEY (artifact_id, name, version),
			FOREIGN KEY (artifact_id, name) REFERENCES artifact_datasets(artifact_id, name) ON DELETE CASCADE
		);
		CREATE TABLE dataset_files (
			artifact_id TEXT NOT NULL,
			name        TEXT NOT NULL,
			version     INTEGER NOT NULL,
			path        TEXT NOT NULL,
			sha256      TEXT NOT NULL,
			rows        INTEGER NOT NULL,
			bytes       INTEGER NOT NULL,
			PRIMARY KEY (artifact_id, name, version, path),
			FOREIGN KEY (artifact_id, name, version) REFERENCES dataset_versions(artifact_id, name, version) ON DELETE CASCADE
		);
		CREATE INDEX dataset_files_path ON dataset_files(artifact_id, name, path);
		CREATE INDEX dataset_files_sha ON dataset_files(sha256);`,
		// 91: datasets replace the live templates. The snapshots and the live columns go with no copy. Existing artifacts stay as plain files, and their schedules go. A dataset row of a schedule names the dataset to refresh.
		`DROP TABLE artifact_snapshots;
		ALTER TABLE artifact_versions DROP COLUMN sources_json;
		ALTER TABLE artifact_versions DROP COLUMN params_json;
		ALTER TABLE artifacts DROP COLUMN live;
		ALTER TABLE email_messages DROP COLUMN snapshot_id;
		ALTER TABLE schedules ADD COLUMN dataset TEXT NOT NULL DEFAULT '';
		DELETE FROM schedules WHERE artifact_id <> '';
		UPDATE artifacts SET schedule = '', deliver_json = '';`,
		// 92: the build of a React page. A derived blob holds the JS and CSS that esbuild makes from the entry. It is empty for other pages.
		`ALTER TABLE artifact_versions ADD COLUMN build_sha256 TEXT NOT NULL DEFAULT '';`,
		// 93: the comments of a doc. A comment anchors to a block id or to a quote of one version. A reply names its parent.
		`CREATE TABLE artifact_comments (
			id              TEXT PRIMARY KEY,
			artifact_id     TEXT NOT NULL REFERENCES artifacts(id) ON DELETE CASCADE,
			version_n       INTEGER NOT NULL,
			parent_id       TEXT NOT NULL DEFAULT '',
			block_id        TEXT NOT NULL DEFAULT '',
			quote           TEXT NOT NULL DEFAULT '',
			prefix          TEXT NOT NULL DEFAULT '',
			suffix          TEXT NOT NULL DEFAULT '',
			text            TEXT NOT NULL,
			author_kind     TEXT NOT NULL,
			author          TEXT NOT NULL DEFAULT '',
			state           TEXT NOT NULL DEFAULT 'open',
			conversation_id TEXT NOT NULL DEFAULT '',
			revision        INTEGER NOT NULL DEFAULT 1,
			created_at      TEXT NOT NULL,
			updated_at      TEXT NOT NULL
		);
		CREATE INDEX artifact_comments_artifact ON artifact_comments(artifact_id, created_at);`,
		// 94: the hosted share of an artifact. The cloud holds the password hash; Trebi keeps no password. uploaded_version is the version that the cloud holds, and the version prune keeps it.
		`CREATE TABLE artifact_shares (
			artifact_id      TEXT PRIMARY KEY REFERENCES artifacts(id) ON DELETE CASCADE,
			share_id         TEXT NOT NULL DEFAULT '',
			url              TEXT NOT NULL DEFAULT '',
			follow           TEXT NOT NULL,
			version_n        INTEGER NOT NULL DEFAULT 0,
			data_mode        TEXT NOT NULL,
			actions_json     TEXT NOT NULL DEFAULT '[]',
			expires_at       TEXT NOT NULL DEFAULT '',
			password_version INTEGER NOT NULL DEFAULT 0,
			uploaded_version INTEGER NOT NULL DEFAULT 0,
			data_at          TEXT NOT NULL DEFAULT '',
			state            TEXT NOT NULL,
			error            TEXT NOT NULL DEFAULT '',
			revision         INTEGER NOT NULL DEFAULT 1,
			created_at       TEXT NOT NULL,
			updated_at       TEXT NOT NULL
		);`,
		// 95: a share is public, has its own password, or uses a saved password. The secrets folder holds the value of a saved password; cloud_id is its row in the cloud, made on first use.
		`CREATE TABLE share_passwords (
			id               TEXT PRIMARY KEY,
			name             TEXT NOT NULL,
			cloud_id         TEXT NOT NULL DEFAULT '',
			password_version INTEGER NOT NULL DEFAULT 1,
			revision         INTEGER NOT NULL DEFAULT 1,
			changed_at       TEXT NOT NULL,
			created_at       TEXT NOT NULL,
			updated_at       TEXT NOT NULL
		);
		CREATE UNIQUE INDEX share_passwords_name ON share_passwords(lower(name));
		ALTER TABLE artifact_shares ADD COLUMN access TEXT NOT NULL DEFAULT 'password';
		ALTER TABLE artifact_shares ADD COLUMN password_id TEXT NOT NULL DEFAULT '';`,
		// 96: the summary of an event was the start of its raw JSON. It becomes the text on one line, else the type. The quoted line break is a literal newline, so the SQL stays portable.
		`UPDATE events SET summary = CASE
			WHEN TRIM(COALESCE(text, '')) <> '' AND SUBSTR(TRIM(text), 1, 1) NOT IN ('{', '[')
				THEN TRIM(SUBSTR(REPLACE(TRIM(text), '
', ' '), 1, 200))
			WHEN COALESCE(event_type, '') <> ''
				THEN UPPER(SUBSTR(event_type, 1, 1)) || SUBSTR(REPLACE(REPLACE(event_type, '.', ' '), '_', ' '), 2)
			ELSE '' END
		WHERE SUBSTR(COALESCE(summary, ''), 1, 1) IN ('{', '[');`,
		// 97: a tool ask is a run or a launch that waits for a tool. One open ask per run and tool.
		`CREATE TABLE tool_asks (
			id             TEXT PRIMARY KEY,
			run_id         TEXT NOT NULL,
			workspace_id   TEXT NOT NULL,
			job_id         TEXT,
			job_name       TEXT,
			tool           TEXT NOT NULL,
			ask_case       TEXT NOT NULL,
			command        TEXT,
			status         TEXT NOT NULL,
			delivery_state TEXT NOT NULL DEFAULT 'none',
			claimed_at     TEXT,
			inbox_id       TEXT,
			revision       INTEGER NOT NULL DEFAULT 1,
			created_at     TEXT NOT NULL,
			answered_at    TEXT
		);
		CREATE INDEX tool_asks_run ON tool_asks(run_id, status);
		CREATE UNIQUE INDEX tool_asks_open ON tool_asks(run_id, tool) WHERE status = 'open';`,
	}
}

//go:embed schema.sql
var baseSchemaSQL string

// baseSchema returns the full schema at baseVersion as one SQL script.
// migrate makes schema_migrations, so the script leaves it out.
func baseSchema() string { return baseSchemaSQL }
