package store

import _ "embed"

// SchemaVersion is the head migration version this binary expects.
const SchemaVersion = 149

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
		// 98: the audience of a chat row is the people of its room. Old rows get 'legacy', which no run reads. A direct chat gets its one person, and a UI, CLI, or artifact chat gets admins. An event with no room is not chat and keeps ''. json_extract and randomblob are SQLite only; this one-time step follows the state_fts precedent.
		`ALTER TABLE conversation_messages ADD COLUMN audience_id TEXT NOT NULL DEFAULT '';
		ALTER TABLE conversations ADD COLUMN audience_id TEXT NOT NULL DEFAULT '';
		ALTER TABLE events ADD COLUMN audience_id TEXT NOT NULL DEFAULT '';
		ALTER TABLE runs ADD COLUMN audience_id TEXT NOT NULL DEFAULT '';
		ALTER TABLE runs ADD COLUMN viewer_id TEXT NOT NULL DEFAULT '';
		CREATE TABLE audiences (
			id         TEXT PRIMARY KEY,
			instance   TEXT NOT NULL,
			room       TEXT NOT NULL,
			members    TEXT NOT NULL,
			created_at TEXT NOT NULL
		);
		CREATE UNIQUE INDEX audiences_members ON audiences(instance, room, members);
		CREATE INDEX audiences_place ON audiences(instance, room, created_at);
		CREATE TABLE room_shares (
			workspace_id TEXT NOT NULL,
			instance     TEXT NOT NULL,
			room         TEXT NOT NULL,
			shared_by    TEXT NOT NULL,
			created_at   TEXT NOT NULL,
			revision     INTEGER NOT NULL DEFAULT 1,
			PRIMARY KEY (workspace_id, instance, room)
		);
		CREATE TABLE audience_fills (
			instance    TEXT NOT NULL,
			room        TEXT NOT NULL,
			audience_id TEXT NOT NULL,
			rows        INTEGER NOT NULL,
			filled_at   TEXT NOT NULL,
			PRIMARY KEY (instance, room)
		);
		CREATE INDEX idx_convmsg_audience ON conversation_messages(audience_id);
		UPDATE conversation_messages SET audience_id = 'legacy';
		UPDATE conversations SET audience_id = 'legacy';
		UPDATE runs SET audience_id = 'legacy';
		UPDATE events SET audience_id = 'legacy' WHERE COALESCE(room, '') <> '';
		CREATE TEMP TABLE m98_dm AS SELECT DISTINCT cc.instance, cc.room FROM conversation_channels cc
			WHERE EXISTS (SELECT 1 FROM events e WHERE e.instance = cc.instance AND e.room = cc.room
				AND json_extract(e.raw_json, '$.room.kind') = 'dm');
		CREATE TEMP TABLE m98_ids AS SELECT DISTINCT d.instance, d.room, d.instance || ':' || e.identity AS k
			FROM m98_dm d JOIN events e ON e.instance = d.instance AND e.room = d.room
			WHERE COALESCE(e.identity, '') <> '' AND COALESCE(json_extract(e.raw_json, '$.sender.self'), 0) = 0;
		INSERT INTO m98_ids SELECT d.instance, d.room, d.instance || ':' || d.room FROM m98_dm d
			WHERE (d.room LIKE '%@s.whatsapp.net' OR d.room LIKE '%@lid')
			AND NOT EXISTS (SELECT 1 FROM m98_ids i WHERE i.instance = d.instance AND i.room = d.room);
		CREATE TEMP TABLE m98_sets AS SELECT instance, room, group_concat(k, char(10) ORDER BY k) AS members
			FROM m98_ids GROUP BY instance, room;
		CREATE TEMP TABLE m98_aud AS SELECT 'aud_' || lower(hex(randomblob(10))) AS id, instance, room, members FROM m98_sets;
		CREATE TEMP TABLE m98_ui AS SELECT 'aud_' || lower(hex(randomblob(10))) AS id, c.id AS conv FROM conversations c
			WHERE NOT EXISTS (SELECT 1 FROM conversation_channels cc WHERE cc.conversation_id = c.id)
			AND NOT EXISTS (SELECT 1 FROM channel_pointers p WHERE p.conversation_id = c.id);
		INSERT INTO audiences (id, instance, room, members, created_at)
			SELECT id, instance, room, members, strftime('%Y-%m-%dT%H:%M:%fZ', 'now') FROM m98_aud;
		INSERT INTO audiences (id, instance, room, members, created_at)
			SELECT id, 'ui', conv, 'admins', strftime('%Y-%m-%dT%H:%M:%fZ', 'now') FROM m98_ui;
		UPDATE events SET audience_id = (SELECT a.id FROM m98_aud a WHERE a.instance = events.instance AND a.room = events.room)
			WHERE EXISTS (SELECT 1 FROM m98_aud a WHERE a.instance = events.instance AND a.room = events.room);
		CREATE TEMP TABLE m98_conv AS SELECT cc.conversation_id AS conv, MIN(a.id) AS aud
			FROM conversation_channels cc LEFT JOIN m98_aud a ON a.instance = cc.instance AND a.room = cc.room
			GROUP BY cc.conversation_id
			HAVING COUNT(DISTINCT cc.instance || char(31) || cc.room) = 1 AND MIN(a.id) IS NOT NULL;
		INSERT INTO m98_conv SELECT conv, id FROM m98_ui;
		UPDATE conversations SET audience_id = (SELECT aud FROM m98_conv WHERE conv = conversations.id)
			WHERE id IN (SELECT conv FROM m98_conv);
		UPDATE conversation_messages SET audience_id = (SELECT aud FROM m98_conv WHERE conv = conversation_messages.conversation_id)
			WHERE conversation_id IN (SELECT conv FROM m98_conv);
		UPDATE runs SET audience_id = (SELECT aud FROM m98_conv WHERE conv = runs.conversation_id)
			WHERE conversation_id IN (SELECT conv FROM m98_conv);
		DROP TABLE m98_dm;
		DROP TABLE m98_ids;
		DROP TABLE m98_sets;
		DROP TABLE m98_aud;
		DROP TABLE m98_ui;
		DROP TABLE m98_conv;`,
		// 99: the journal records what happened for an agent family. seq is an explicit INTEGER PRIMARY KEY, so a VACUUM keeps the rowid of journal_fts. The service writes the FTS entries in Go, as for state_fts. FTS5 is SQLite only; state_fts is the precedent.
		`CREATE TABLE journal (
			seq             INTEGER PRIMARY KEY,
			id              TEXT NOT NULL UNIQUE,
			workspace_id    TEXT NOT NULL,
			family_id       TEXT NOT NULL,
			owner_id        TEXT NOT NULL DEFAULT '',
			kind            TEXT NOT NULL,
			dir             TEXT NOT NULL DEFAULT '',
			run_id          TEXT NOT NULL DEFAULT '',
			conversation_id TEXT NOT NULL DEFAULT '',
			instance        TEXT NOT NULL DEFAULT '',
			room            TEXT NOT NULL DEFAULT '',
			person          TEXT NOT NULL DEFAULT '',
			audience_id     TEXT NOT NULL DEFAULT '',
			ref             TEXT NOT NULL DEFAULT '',
			text            TEXT NOT NULL,
			at              TEXT NOT NULL
		);
		CREATE INDEX journal_family_at ON journal(family_id, at);
		CREATE INDEX journal_conv ON journal(conversation_id) WHERE conversation_id <> '';
		CREATE INDEX journal_run ON journal(run_id, kind) WHERE run_id <> '';
		CREATE INDEX journal_place_at ON journal(instance, room, at);
		CREATE INDEX journal_ref ON journal(kind, ref) WHERE ref <> '';
		CREATE VIRTUAL TABLE journal_fts USING fts5(
			text, content='journal', content_rowid='seq', tokenize='unicode61 remove_diacritics 2'
		);
		CREATE VIRTUAL TABLE journal_vocab USING fts5vocab(journal_fts, 'row');`,
		// 100: an open question that a job or an agent asked a person in a chat, and the messages that asked or reminded it.
		`CREATE TABLE questions (
			id              TEXT PRIMARY KEY,
			workspace_id    TEXT NOT NULL,
			family_id       TEXT NOT NULL,
			owner_id        TEXT NOT NULL,
			run_id          TEXT NOT NULL DEFAULT '',
			conversation_id TEXT NOT NULL DEFAULT '',
			instance        TEXT NOT NULL DEFAULT '',
			room            TEXT NOT NULL DEFAULT '',
			thread          TEXT NOT NULL DEFAULT '',
			audience_id     TEXT NOT NULL DEFAULT '',
			subject         TEXT NOT NULL DEFAULT '',
			item            INTEGER NOT NULL DEFAULT 0,
			text            TEXT NOT NULL,
			to_person       TEXT NOT NULL DEFAULT '',
			status          TEXT NOT NULL,
			answer          TEXT NOT NULL DEFAULT '',
			answered_by     TEXT NOT NULL DEFAULT '',
			close_reason    TEXT NOT NULL DEFAULT '',
			replied_at      TEXT,
			reply_event_id  TEXT NOT NULL DEFAULT '',
			asked_at        TEXT NOT NULL,
			last_surfaced   TEXT,
			expires_at      TEXT NOT NULL,
			closed_at       TEXT,
			revision        INTEGER NOT NULL DEFAULT 1,
			updated_at      TEXT NOT NULL
		);
		CREATE INDEX questions_family_status ON questions(family_id, status, asked_at);
		CREATE INDEX questions_place ON questions(instance, room, status);
		CREATE INDEX questions_subject ON questions(family_id, subject) WHERE subject <> '';
		CREATE TABLE question_messages (
			question_id TEXT NOT NULL,
			instance    TEXT NOT NULL,
			message_id  TEXT NOT NULL,
			kind        TEXT NOT NULL,
			at          TEXT NOT NULL,
			PRIMARY KEY (question_id, message_id)
		);
		CREATE INDEX question_messages_message ON question_messages(instance, message_id);`,
		// 101: agent templates. The snapshot is the last good read of a template folder; a template_offers row keeps a template job that Trebi offered to an agent once. The job_index and runs columns hold the link of a job to its template.
		`CREATE TABLE templates (
			id            TEXT PRIMARY KEY,
			name          TEXT NOT NULL,
			source        TEXT NOT NULL,
			workspace_id  TEXT NOT NULL DEFAULT '',
			path          TEXT NOT NULL DEFAULT '',
			hash          TEXT NOT NULL,
			revision      INTEGER NOT NULL,
			snapshot_json TEXT NOT NULL,
			updated_at    TEXT NOT NULL
		);
		CREATE UNIQUE INDEX templates_key ON templates(source, workspace_id, name);
		CREATE TABLE template_offers (
			agent_id    TEXT NOT NULL,
			template_id TEXT NOT NULL,
			job         TEXT NOT NULL,
			offered_at  TEXT NOT NULL,
			PRIMARY KEY (agent_id, template_id, job)
		);
		ALTER TABLE job_index ADD COLUMN template_id TEXT NOT NULL DEFAULT '';
		ALTER TABLE job_index ADD COLUMN template_ref TEXT NOT NULL DEFAULT '';
		ALTER TABLE job_index ADD COLUMN template_rev INTEGER NOT NULL DEFAULT 0;
		ALTER TABLE job_index ADD COLUMN unlinked_ref TEXT NOT NULL DEFAULT '';
		ALTER TABLE job_index ADD COLUMN harness_source TEXT NOT NULL DEFAULT '';
		ALTER TABLE runs ADD COLUMN template_id TEXT NOT NULL DEFAULT '';
		ALTER TABLE runs ADD COLUMN template_ref TEXT NOT NULL DEFAULT '';
		ALTER TABLE runs ADD COLUMN template_title TEXT NOT NULL DEFAULT '';
		ALTER TABLE runs ADD COLUMN template_revision INTEGER NOT NULL DEFAULT 0;`,
		// 102: installed templates. One row for each install; the package folder is under packages/templates. checked_at and check_error come from the last update check, so the doctor can read them with no daemon.
		`CREATE TABLE template_installs (
			id             TEXT PRIMARY KEY,
			name           TEXT NOT NULL,
			workspace_id   TEXT NOT NULL DEFAULT '',
			kind           TEXT NOT NULL,
			package        TEXT NOT NULL,
			version        TEXT NOT NULL,
			link_json      TEXT NOT NULL DEFAULT '',
			catalog        TEXT NOT NULL DEFAULT '',
			file_name      TEXT NOT NULL DEFAULT '',
			publisher      TEXT NOT NULL DEFAULT '',
			trust          TEXT NOT NULL,
			digest         TEXT NOT NULL,
			content_hash   TEXT NOT NULL,
			update_version TEXT NOT NULL DEFAULT '',
			update_commit  TEXT NOT NULL DEFAULT '',
			checked_at     TEXT NOT NULL DEFAULT '',
			check_error    TEXT NOT NULL DEFAULT '',
			installed_at   TEXT NOT NULL,
			updated_at     TEXT NOT NULL
		);
		CREATE UNIQUE INDEX template_installs_key ON template_installs(workspace_id, name);`,
		// 103: rename event_queue.follow_up to continues. The old name meant a continuation of an open conversation.
		`ALTER TABLE event_queue RENAME COLUMN follow_up TO continues;`,
		// 104: linked folders. One row joins a folder on this machine to a workspace, with a main agent and a context level.
		`CREATE TABLE folder_links (
			id           TEXT PRIMARY KEY,
			workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
			path         TEXT NOT NULL UNIQUE,
			agent_id     TEXT NOT NULL,
			context      TEXT NOT NULL DEFAULT 'pointer',
			created_at   TEXT NOT NULL,
			updated_at   TEXT NOT NULL,
			revision     INTEGER NOT NULL DEFAULT 1
		);
		CREATE INDEX folder_links_workspace ON folder_links(workspace_id);`,
		// 105: follow-ups. One row is a one-time wake of an agent at a due time.
		`CREATE TABLE follow_ups (
			id                     TEXT PRIMARY KEY,
			workspace_id           TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
			agent_id               TEXT NOT NULL,
			text                   TEXT NOT NULL,
			due_at                 TEXT NOT NULL,
			timezone               TEXT NOT NULL,
			if_missed              TEXT NOT NULL DEFAULT 'run',
			session                TEXT NOT NULL DEFAULT 'new',
			state                  TEXT NOT NULL DEFAULT 'waiting',
			close_reason           TEXT,
			source_kind            TEXT NOT NULL,
			source_app             TEXT,
			source_session         TEXT,
			source_folder          TEXT,
			source_run_id          TEXT,
			source_agent_id        TEXT,
			source_conversation_id TEXT,
			run_id                 TEXT,
			queue_id               TEXT,
			job_id                 TEXT,
			claimed_at             TEXT,
			created_at             TEXT NOT NULL,
			updated_at             TEXT NOT NULL,
			fired_at               TEXT,
			closed_at              TEXT,
			revision               INTEGER NOT NULL DEFAULT 1
		);
		CREATE INDEX follow_ups_due ON follow_ups(state, due_at);
		CREATE INDEX follow_ups_agent ON follow_ups(workspace_id, agent_id, state);
		ALTER TABLE runs ADD COLUMN follow_up_id TEXT;
		CREATE INDEX runs_follow_up ON runs(follow_up_id) WHERE follow_up_id IS NOT NULL;`,
		// 106: folder sessions. One row is a session start in a linked folder; the link shows the count of the last 7 days.
		`CREATE TABLE folder_sessions (
			folder_id TEXT NOT NULL REFERENCES folder_links(id) ON DELETE CASCADE,
			app       TEXT NOT NULL,
			at        TEXT NOT NULL
		);
		CREATE INDEX folder_sessions_folder_at ON folder_sessions(folder_id, at);`,
		// 107: an app is an artifact with a row here. The row names the saved version, the installed version, and the manifest with its defaults. The install and the data of an app are on this machine only.
		`CREATE TABLE apps (
			artifact_id       TEXT PRIMARY KEY REFERENCES artifacts(id) ON DELETE CASCADE,
			workspace_id      TEXT NOT NULL,
			name              TEXT NOT NULL,
			version           INTEGER NOT NULL,
			rev               INTEGER NOT NULL,
			installed_version INTEGER NOT NULL DEFAULT 0,
			installed_rev     INTEGER NOT NULL DEFAULT 0,
			install_error     TEXT NOT NULL DEFAULT '',
			manifest_json     TEXT NOT NULL,
			revision          INTEGER NOT NULL DEFAULT 1,
			created_at        TEXT NOT NULL,
			updated_at        TEXT NOT NULL
		);
		CREATE UNIQUE INDEX apps_name ON apps(name);`,
		// 108: a person stopped the service of an app. The stop stays across a restart of the daemon.
		`ALTER TABLE apps ADD COLUMN stopped INTEGER NOT NULL DEFAULT 0;`,
		// 109: the activity of an app: who opened it, each run of a tool, and the short notes that the app writes. The bus keeps seven days only.
		`CREATE TABLE app_activity (
			id          TEXT PRIMARY KEY,
			artifact_id TEXT NOT NULL REFERENCES artifacts(id) ON DELETE CASCADE,
			kind        TEXT NOT NULL,
			actor       TEXT NOT NULL,
			text        TEXT NOT NULL,
			attrs_json  TEXT NOT NULL DEFAULT '{}',
			at          TEXT NOT NULL
		);
		CREATE INDEX app_activity_at ON app_activity(artifact_id, at);`,
		// 110: the approval of an app. One row holds what a person allowed (granted_json), what the version that asks for more wants (requested_json), and the state: pending, allowed, or denied. The connection operations of an app stay in artifact_access.
		`CREATE TABLE app_approvals (
			artifact_id       TEXT PRIMARY KEY REFERENCES artifacts(id) ON DELETE CASCADE,
			state             TEXT NOT NULL,
			granted_json      TEXT NOT NULL DEFAULT '{}',
			requested_json    TEXT NOT NULL DEFAULT '{}',
			requested_version INTEGER NOT NULL DEFAULT 0,
			decided_by        TEXT NOT NULL DEFAULT '',
			decided_at        TEXT NOT NULL DEFAULT '',
			revision          INTEGER NOT NULL DEFAULT 1,
			created_at        TEXT NOT NULL,
			updated_at        TEXT NOT NULL
		);`,
		// 111: the time a call spent the approval of one request form. One approval allows one call.
		`ALTER TABLE request_forms ADD COLUMN used_at TEXT;`,
		// 112: the agents that use an app beside its owner agent. A person sets the list. The runs of a listed agent get the skill and the tools of the app.
		`CREATE TABLE app_agents (
			artifact_id TEXT NOT NULL REFERENCES artifacts(id) ON DELETE CASCADE,
			agent_id    TEXT NOT NULL,
			added_by    TEXT NOT NULL DEFAULT '',
			created_at  TEXT NOT NULL,
			PRIMARY KEY (artifact_id, agent_id)
		);`,
		// 113: outbox batches. A batch is a group of outbox rows with one pace: a gap between two rows and a window. Only the head of a batch goes out. gap_ms on a row is the gap before that row; last_at on a batch is the time of its last send.
		`CREATE TABLE outbox_batches (
			id           TEXT PRIMARY KEY,
			workspace_id TEXT NOT NULL DEFAULT '',
			gap_min_ms   INTEGER NOT NULL,
			gap_max_ms   INTEGER NOT NULL,
			window_json  TEXT,
			last_at      TEXT,
			created_at   TEXT NOT NULL
		);
		ALTER TABLE outbox ADD COLUMN batch_id TEXT;
		ALTER TABLE outbox ADD COLUMN gap_ms INTEGER NOT NULL DEFAULT 0;
		CREATE INDEX outbox_batch ON outbox(batch_id, status) WHERE batch_id IS NOT NULL;`,
		// 114: the actions of a request. actions_state is empty, "running" while a call of the answer is not final, or "done". results_json on a form holds the results of the calls that the picked action planned.
		`ALTER TABLE requests ADD COLUMN actions_state TEXT NOT NULL DEFAULT '';
		ALTER TABLE request_forms ADD COLUMN results_json TEXT;`,
		// 115: a paired phone is linked to the person who uses it, by name. Another machine of the account has no person, and a phone from before this step has none until a person sets it.
		`ALTER TABLE mobile_clients ADD COLUMN person TEXT NOT NULL DEFAULT '';`,
		// 116: the resources of a run: the skills, the connectors, and the tools that a launch gave and that the run used. One row is one fact of one part of a run. A part is a launch, a session, the calls through the daemon, or a later pass over an old run. resources_at on runs is the time when the used set of a finished run is final. A new turn sets it to NULL.
		`CREATE TABLE run_resources (
			run_id      TEXT    NOT NULL,
			part        TEXT    NOT NULL, -- launch:<turn> | session:<visor session id> | transcript | events | trebi:<operation>
			kind        TEXT    NOT NULL, -- skill | connector | tool
			name        TEXT    NOT NULL, -- skill name, connection id or slug, tool name
			given       INTEGER NOT NULL DEFAULT 0,
			calls       INTEGER NOT NULL DEFAULT 0,
			how         TEXT    NOT NULL DEFAULT '',
			exact       INTEGER NOT NULL DEFAULT 0,
			coverage    TEXT    NOT NULL DEFAULT '', -- tool rows only
			first_at    TEXT,
			detail_json TEXT    NOT NULL DEFAULT '{}',
			PRIMARY KEY (run_id, part, kind, name)
		);
		CREATE INDEX run_resources_kind ON run_resources(kind, name);
		ALTER TABLE runs ADD COLUMN resources_at TEXT;`,

		// 117: the people of an Inbox item, by name and role. A phone shows only the items that name its person. A row lives as long as its item.
		`CREATE TABLE inbox_people (
			inbox_id     TEXT NOT NULL,
			workspace_id TEXT NOT NULL,
			person       TEXT NOT NULL,
			role         TEXT NOT NULL,
			created_at   TEXT NOT NULL,
			PRIMARY KEY (inbox_id, workspace_id, person)
		);
		CREATE INDEX inbox_people_person ON inbox_people (workspace_id, person);`,
		// 118: the standing view of the tools that runs use replaces the one-time tools_found item. USED 30D of a skill comes from run_resources, so the column of the index goes.
		`DELETE FROM inbox_items WHERE alert_kind = 'tools_found';
		DELETE FROM system_flags WHERE key = 'toolbed.seeded';
		ALTER TABLE skill_index DROP COLUMN used_30d;`,
		// 119: the order of a person moves an item down its steps. A row of inbox_people keeps the step that waits, the time of that step, and its state: open, seen, daily, or done. daily_sent keeps the daily email of one person and one day. An Inbox item keeps the signals that make it urgent. A request says whether it is about money and whether the agent marks it urgent.
		`ALTER TABLE inbox_people ADD COLUMN step INTEGER NOT NULL DEFAULT 0;
		ALTER TABLE inbox_people ADD COLUMN next_at TEXT;
		ALTER TABLE inbox_people ADD COLUMN state TEXT NOT NULL DEFAULT 'open';
		ALTER TABLE inbox_people ADD COLUMN seen_at TEXT;
		ALTER TABLE inbox_people ADD COLUMN seen_via TEXT;
		CREATE INDEX inbox_people_due ON inbox_people (state, next_at);
		CREATE TABLE daily_sent (
			workspace_id TEXT NOT NULL,
			person       TEXT NOT NULL,
			day          TEXT NOT NULL,
			sent_at      TEXT NOT NULL,
			PRIMARY KEY (workspace_id, person, day)
		);
		ALTER TABLE inbox_items ADD COLUMN signals TEXT NOT NULL DEFAULT '{}';
		ALTER TABLE requests ADD COLUMN payment INTEGER NOT NULL DEFAULT 0;
		ALTER TABLE requests ADD COLUMN urgent INTEGER NOT NULL DEFAULT 0;`,
		// 120: the end of the detailed logs of an app. Empty is off.
		`ALTER TABLE apps ADD COLUMN log_detail_until TEXT NOT NULL DEFAULT '';`,
		// 121: the look that a person sets for an app. A NULL column means that the person set no value.
		`CREATE TABLE app_design (
			artifact_id TEXT PRIMARY KEY REFERENCES artifacts(id) ON DELETE CASCADE,
			color       TEXT,
			icon        TEXT,
			short_name  TEXT,
			theme       TEXT,
			updated_by  TEXT NOT NULL,
			revision    INTEGER NOT NULL DEFAULT 1,
			updated_at  TEXT NOT NULL
		);`,
		// 122: the daily tokens and turns of the chats of an app. The viewer * is the total of the app.
		`CREATE TABLE app_chat_usage (
			artifact_id TEXT NOT NULL REFERENCES artifacts(id) ON DELETE CASCADE,
			viewer      TEXT NOT NULL,
			day         TEXT NOT NULL,
			tokens      INTEGER NOT NULL DEFAULT 0,
			turns       INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (artifact_id, viewer, day)
		);`,
		// 123: the schedule of an app that a row runs. Empty for each other row.
		`ALTER TABLE schedules ADD COLUMN app_schedule TEXT NOT NULL DEFAULT '';`,
		// 124: the report of the render check of the newest version of an app.
		`ALTER TABLE apps ADD COLUMN render_json TEXT NOT NULL DEFAULT '';`,
		// 125: the last record change of an app that each reader of its feed got.
		`CREATE TABLE app_feed_cursors (
			artifact_id TEXT NOT NULL,
			consumer    TEXT NOT NULL,
			change_seq  INTEGER NOT NULL DEFAULT 0,
			updated_at  TEXT NOT NULL,
			PRIMARY KEY (artifact_id, consumer)
		);`,
		// 126: the time of each reminder of a record of an app.
		`CREATE TABLE app_reminders (
			artifact_id TEXT NOT NULL,
			reminder    TEXT NOT NULL,
			record_type TEXT NOT NULL,
			record_id   TEXT NOT NULL,
			target_at   TEXT NOT NULL,
			due_at      TEXT NOT NULL,
			state       TEXT NOT NULL,
			sent_at     TEXT,
			items_json  TEXT,
			updated_at  TEXT NOT NULL,
			PRIMARY KEY (artifact_id, reminder, record_id)
		);
		CREATE INDEX app_reminders_due ON app_reminders (state, due_at);`,
		// 127: the pin and archive of each person, and the people that a thread is shared with. The person "" is the UI on this machine.
		`CREATE TABLE conversation_marks (
			conversation_id TEXT NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
			person          TEXT NOT NULL,
			pinned_at       TEXT,
			archived_at     TEXT,
			PRIMARY KEY (conversation_id, person)
		);
		CREATE TABLE conversation_people (
			conversation_id TEXT NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
			person          TEXT NOT NULL,
			added_by        TEXT NOT NULL,
			added_at        TEXT NOT NULL,
			PRIMARY KEY (conversation_id, person)
		);`,
		// 128: the proposals of an agent from words and of a job from a thread.
		`CREATE TABLE drafts (
			id           TEXT PRIMARY KEY,
			kind         TEXT NOT NULL,
			workspace_id TEXT NOT NULL,
			input        TEXT NOT NULL,
			status       TEXT NOT NULL,
			proposal     TEXT,
			error        TEXT,
			created_by   TEXT NOT NULL,
			created_at   TEXT NOT NULL
		);`,
		// 129: when a person last read a thread.
		`ALTER TABLE conversation_marks ADD COLUMN read_at TEXT;`,
		// 130: step runs. run_steps holds one row for each try of each step; the runs columns hold the role, the parent run, the start step and the plan snapshot.
		`CREATE TABLE run_steps (
			run_id           TEXT    NOT NULL,
			step_id          TEXT    NOT NULL,
			try              INTEGER NOT NULL,
			idx              INTEGER NOT NULL,
			type             TEXT    NOT NULL,
			status           TEXT    NOT NULL,
			end_reason       TEXT    NOT NULL DEFAULT '',
			exit_code        INTEGER,
			started_at       TEXT    NOT NULL,
			ended_at         TEXT,
			duration_ms      INTEGER NOT NULL DEFAULT 0,
			outputs_json     TEXT,
			error            TEXT    NOT NULL DEFAULT '',
			log_bytes        INTEGER NOT NULL DEFAULT 0,
			log_truncated    INTEGER NOT NULL DEFAULT 0,
			out_bytes        INTEGER NOT NULL DEFAULT 0,
			out_truncated    INTEGER NOT NULL DEFAULT 0,
			retry_at         TEXT,
			visor_session_id TEXT    NOT NULL DEFAULT '',
			child_run_id     TEXT    NOT NULL DEFAULT '',
			copied_from      TEXT    NOT NULL DEFAULT '',
			match_json       TEXT,
			PRIMARY KEY (run_id, step_id, try)
		);
		ALTER TABLE runs ADD COLUMN role TEXT NOT NULL DEFAULT '';
		ALTER TABLE runs ADD COLUMN parent_run_id TEXT;
		ALTER TABLE runs ADD COLUMN parent_step_id TEXT;
		ALTER TABLE runs ADD COLUMN from_step TEXT;
		ALTER TABLE runs ADD COLUMN steps_json TEXT;
		ALTER TABLE runs ADD COLUMN outputs_json TEXT;
		CREATE INDEX runs_parent ON runs(parent_run_id) WHERE parent_run_id IS NOT NULL;`,
		// 131: the outputs of a run. outputs_spec_json holds the contract at launch, outputs_state is pending, valid or invalid, and output_fixes counts the fix turns that the run got.
		`ALTER TABLE runs ADD COLUMN outputs_spec_json TEXT NOT NULL DEFAULT '';
		ALTER TABLE runs ADD COLUMN outputs_state TEXT NOT NULL DEFAULT '';
		ALTER TABLE runs ADD COLUMN output_fixes INTEGER NOT NULL DEFAULT 0;`,
		// 132: the change records of the step jobs. A write by an agent or the assistant makes one row with the file before and after it, until a person keeps or undoes it.
		`CREATE TABLE job_changes (
			id              TEXT PRIMARY KEY,
			workspace_id    TEXT NOT NULL,
			job_id          TEXT NOT NULL,
			job_name        TEXT NOT NULL,
			rel_path        TEXT NOT NULL,
			author_kind     TEXT NOT NULL,
			author_name     TEXT NOT NULL,
			author_agent    TEXT NOT NULL DEFAULT '',
			author_agent_id TEXT NOT NULL DEFAULT '',
			run_id          TEXT NOT NULL DEFAULT '',
			conversation_id TEXT NOT NULL DEFAULT '',
			trigger_run_id  TEXT NOT NULL DEFAULT '',
			action          TEXT NOT NULL,
			step_ids        TEXT NOT NULL DEFAULT '[]',
			keys            TEXT NOT NULL DEFAULT '[]',
			note            TEXT NOT NULL DEFAULT '',
			before_content  BLOB NOT NULL,
			after_content   BLOB NOT NULL,
			before_hash     TEXT NOT NULL,
			after_hash      TEXT NOT NULL,
			status          TEXT NOT NULL DEFAULT 'open',
			decided_by      TEXT NOT NULL DEFAULT '',
			decided_at      TEXT,
			check_run_id    TEXT NOT NULL DEFAULT '',
			created_at      TEXT NOT NULL,
			revision        INTEGER NOT NULL DEFAULT 1
		);
		CREATE INDEX job_changes_job ON job_changes(job_id, created_at);
		CREATE INDEX job_changes_open ON job_changes(workspace_id, status);`,
		// 133: the queue row of a try of a Job step. child_queue_id links the try to the run of the job that it calls until that run starts.
		`ALTER TABLE run_steps ADD COLUMN child_queue_id TEXT NOT NULL DEFAULT '';`,
		// 134: the security reviews of the apps. A review belongs to files_sha256, the hash of the file list of one version. The index keeps one open review for the same files and level.
		`CREATE TABLE app_reviews (
			id            TEXT PRIMARY KEY,
			artifact_id   TEXT NOT NULL REFERENCES artifacts(id) ON DELETE CASCADE,
			version       INTEGER NOT NULL,
			files_sha256  TEXT NOT NULL,
			level         TEXT NOT NULL,
			state         TEXT NOT NULL DEFAULT 'queued',
			reason        TEXT NOT NULL DEFAULT '',
			error         TEXT NOT NULL DEFAULT '',
			checks_json   TEXT NOT NULL DEFAULT '[]',
			findings_json TEXT NOT NULL DEFAULT '[]',
			unread_json   TEXT NOT NULL DEFAULT '[]',
			summary       TEXT NOT NULL DEFAULT '',
			reviewer      TEXT NOT NULL DEFAULT '',
			built_by      TEXT NOT NULL DEFAULT '',
			built_run_id  TEXT NOT NULL DEFAULT '',
			requested_by  TEXT NOT NULL,
			tokens_in     INTEGER NOT NULL DEFAULT 0,
			tokens_out    INTEGER NOT NULL DEFAULT 0,
			cost_usd      REAL NOT NULL DEFAULT 0,
			took_ms       INTEGER NOT NULL DEFAULT 0,
			created_at    TEXT NOT NULL,
			started_at    TEXT NOT NULL DEFAULT '',
			finished_at   TEXT NOT NULL DEFAULT ''
		);
		CREATE INDEX app_reviews_app ON app_reviews(artifact_id, created_at);
		CREATE UNIQUE INDEX app_reviews_open ON app_reviews(artifact_id, files_sha256, level) WHERE state IN ('queued', 'running');`,
		// 135: the time when a queued review can start. An empty value is now.
		`ALTER TABLE app_reviews ADD COLUMN due_at TEXT NOT NULL DEFAULT '';`,
		// 136: which runs get the skills, MCP servers and instructions of this machine and of Trebi. An empty harness is the choice for all. No table holds an address or a key of a harness file.
		`CREATE TABLE run_item_choices (
			kind       TEXT NOT NULL,
			name       TEXT NOT NULL,
			harness    TEXT NOT NULL DEFAULT '',
			enabled    INTEGER NOT NULL,
			body_hash  TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL,
			PRIMARY KEY (kind, name, harness)
		);
		CREATE TABLE run_item_seen (
			kind          TEXT NOT NULL,
			name          TEXT NOT NULL,
			body_hash     TEXT NOT NULL DEFAULT '',
			first_seen_at TEXT NOT NULL,
			PRIMARY KEY (kind, name)
		);
		CREATE TABLE run_item_own (
			kind       TEXT NOT NULL,
			name       TEXT NOT NULL,
			body       TEXT NOT NULL,
			note       TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			PRIMARY KEY (kind, name)
		);
		CREATE TABLE run_item_state (
			key   TEXT PRIMARY KEY,
			value TEXT NOT NULL
		);
		-- the servers behind the proxy that a conversation was given
		ALTER TABLE assistant_sessions ADD COLUMN tool_mcp_json TEXT NOT NULL DEFAULT '[]';`,
		// 137: a file of a channel message is an upload with an event_id. state says why a row has no file.
		`ALTER TABLE uploads ADD COLUMN event_id TEXT NOT NULL DEFAULT '';
		ALTER TABLE uploads ADD COLUMN position INTEGER NOT NULL DEFAULT 0;
		ALTER TABLE uploads ADD COLUMN kind TEXT NOT NULL DEFAULT '';
		ALTER TABLE uploads ADD COLUMN name TEXT NOT NULL DEFAULT '';
		ALTER TABLE uploads ADD COLUMN duration_ms INTEGER NOT NULL DEFAULT 0;
		ALTER TABLE uploads ADD COLUMN transcript TEXT NOT NULL DEFAULT '';
		ALTER TABLE uploads ADD COLUMN state TEXT NOT NULL DEFAULT '';
		CREATE UNIQUE INDEX uploads_event ON uploads(event_id, position) WHERE event_id != '';`,
		// 138: the reactions to chat messages. conversation_message_refs keeps the channel ids of the answers. last_reaction is the place of the last reaction that the agent of a chat got.
		`CREATE TABLE conversation_reactions (
			id              TEXT NOT NULL,
			message_id      TEXT NOT NULL,
			conversation_id TEXT NOT NULL,
			who             TEXT NOT NULL,
			name            TEXT NOT NULL DEFAULT '',
			emoji           TEXT NOT NULL,
			on_channel      INTEGER NOT NULL DEFAULT 0,
			created_at      TEXT NOT NULL,
			PRIMARY KEY (message_id, who)
		);
		CREATE INDEX conversation_reactions_id ON conversation_reactions(id);
		CREATE INDEX conversation_reactions_conv ON conversation_reactions(conversation_id);
		CREATE TABLE conversation_message_refs (
			instance   TEXT NOT NULL,
			source_id  TEXT NOT NULL,
			message_id TEXT NOT NULL,
			room       TEXT NOT NULL DEFAULT '',
			thread     TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (instance, source_id)
		);
		CREATE INDEX conversation_message_refs_message ON conversation_message_refs(message_id);
		CREATE INDEX idx_convmsg_key ON conversation_messages(idempotency_key) WHERE idempotency_key IS NOT NULL;
		ALTER TABLE conversations ADD COLUMN last_reaction TEXT NOT NULL DEFAULT '';`,
		// 139: sign-in to an app. A password row stays after a removal, so its revision never goes back. A browser session is of a person, or of a guest of one app. open_to_json says who can open an app.
		`CREATE TABLE person_passwords (
			person     TEXT PRIMARY KEY,
			hash       TEXT NOT NULL DEFAULT '',
			changed_at TEXT NOT NULL,
			changed_by TEXT NOT NULL DEFAULT '',
			revision   INTEGER NOT NULL DEFAULT 1
		);
		CREATE TABLE browser_sessions (
			id           TEXT PRIMARY KEY,
			token_sha256 TEXT NOT NULL UNIQUE,
			person       TEXT NOT NULL DEFAULT '',
			artifact_id  TEXT REFERENCES artifacts(id) ON DELETE CASCADE,
			browser      TEXT NOT NULL DEFAULT '',
			kept         INTEGER NOT NULL DEFAULT 0,
			created_at   TEXT NOT NULL,
			last_seen_at TEXT NOT NULL,
			expires_at   TEXT NOT NULL
		);
		CREATE INDEX browser_sessions_person ON browser_sessions(person);
		ALTER TABLE apps ADD COLUMN open_to_json TEXT NOT NULL DEFAULT '{"everyone":true}';
		ALTER TABLE apps ADD COLUMN guest_password_json TEXT NOT NULL DEFAULT '{}';`,
		// 140: the connection that Trebi refused a try of a step.
		`ALTER TABLE run_steps ADD COLUMN refused_json TEXT NOT NULL DEFAULT '';`,
		// 141: the request of a step that asks a person. waiting is set while the step waits for the answer.
		`ALTER TABLE run_steps ADD COLUMN request_id TEXT NOT NULL DEFAULT '';
		ALTER TABLE run_steps ADD COLUMN waiting INTEGER NOT NULL DEFAULT 0;`,
		// 142: the inbox item of the message of a step that waits for a person.
		`ALTER TABLE run_steps ADD COLUMN held_id TEXT NOT NULL DEFAULT '';`,
		// 143: Power of a chat, and the Power that a run started with.
		`ALTER TABLE conversations ADD COLUMN power INTEGER NOT NULL DEFAULT 0;
		ALTER TABLE runs ADD COLUMN power INTEGER NOT NULL DEFAULT 0;`,
		// 144: a user message whose delivery failed. A retry with its key delivers it.
		`ALTER TABLE conversation_messages ADD COLUMN undelivered INTEGER NOT NULL DEFAULT 0;`,
		// 145: the notices on the devices of a person, their settings, and the use of a device.
		// The person '' is the owner with no name. place is '' before the first choice.
		// withdraw has the devices whose push must go away.
		`CREATE TABLE notices (
			id              TEXT PRIMARY KEY,
			person          TEXT NOT NULL,
			key             TEXT NOT NULL,
			kind            TEXT NOT NULL,
			title           TEXT NOT NULL,
			subtitle        TEXT NOT NULL DEFAULT '',
			body            TEXT NOT NULL DEFAULT '',
			route           TEXT NOT NULL,
			inbox_id        TEXT NOT NULL DEFAULT '',
			conversation_id TEXT NOT NULL DEFAULT '',
			push_allowed    INTEGER NOT NULL DEFAULT 0,
			silent          INTEGER NOT NULL DEFAULT 0,
			place           TEXT NOT NULL DEFAULT '',
			device          TEXT NOT NULL DEFAULT '',
			due_at          TEXT,
			withdraw        TEXT NOT NULL DEFAULT '',
			since           TEXT NOT NULL,
			updated_at      TEXT NOT NULL,
			closed_at       TEXT,
			UNIQUE (person, key)
		);
		CREATE INDEX notices_due ON notices(due_at) WHERE closed_at IS NULL;
		CREATE TABLE notify_prefs (
			person      TEXT PRIMARY KEY,
			answers     INTEGER NOT NULL DEFAULT 1,
			answers_off TEXT NOT NULL DEFAULT '[]',
			quiet       TEXT NOT NULL DEFAULT '',
			front_at    TEXT
		);
		ALTER TABLE mobile_clients ADD COLUMN used_at TEXT;
		ALTER TABLE mobile_clients ADD COLUMN can_notify INTEGER NOT NULL DEFAULT 0;
		ALTER TABLE mobile_clients ADD COLUMN notify INTEGER NOT NULL DEFAULT 1;`,
		// 146: the backups of this machine. backup_pieces is the index of the pieces in the cloud, and backup_piece_uses holds the pieces of the newest backup of each set. A set with no row is on.
		`CREATE TABLE backup_sets (
			set_id        TEXT PRIMARY KEY,
			kind          TEXT NOT NULL,
			on_           INTEGER NOT NULL DEFAULT 1,
			last_good_at  TEXT NOT NULL DEFAULT '',
			last_try_at   TEXT NOT NULL DEFAULT '',
			last_snapshot TEXT NOT NULL DEFAULT '',
			sent_bytes    INTEGER NOT NULL DEFAULT 0,
			bytes         INTEGER NOT NULL DEFAULT 0,
			missed        INTEGER NOT NULL DEFAULT 0,
			error_code    TEXT NOT NULL DEFAULT '',
			error         TEXT NOT NULL DEFAULT '',
			need_bytes    INTEGER NOT NULL DEFAULT 0,
			updated_at    TEXT NOT NULL
		);
		CREATE TABLE backup_pieces (
			id   BLOB PRIMARY KEY,
			pack TEXT NOT NULL,
			len  INTEGER NOT NULL
		);
		CREATE INDEX backup_pieces_pack ON backup_pieces(pack);
		CREATE TABLE backup_piece_uses (
			set_id TEXT NOT NULL,
			id     BLOB NOT NULL,
			PRIMARY KEY (set_id, id)
		);
		CREATE INDEX backup_piece_uses_id ON backup_piece_uses(id);
		CREATE TABLE backup_sizes (
			set_id     TEXT NOT NULL,
			path       TEXT NOT NULL,
			bytes      INTEGER NOT NULL,
			disk_bytes INTEGER NOT NULL,
			files      INTEGER NOT NULL,
			PRIMARY KEY (set_id, path)
		);
		CREATE TABLE backup_left_out (
			workspace_id TEXT NOT NULL,
			path         TEXT NOT NULL,
			PRIMARY KEY (workspace_id, path)
		);
		CREATE TABLE backup_ops (
			id          TEXT PRIMARY KEY,
			kind        TEXT NOT NULL,
			state       TEXT NOT NULL,
			phase       TEXT NOT NULL,
			set_id      TEXT NOT NULL DEFAULT '',
			items_json  TEXT NOT NULL DEFAULT '[]',
			done_bytes  INTEGER NOT NULL DEFAULT 0,
			total_bytes INTEGER NOT NULL DEFAULT 0,
			error_code  TEXT NOT NULL DEFAULT '',
			error       TEXT NOT NULL DEFAULT '',
			started_at  TEXT NOT NULL,
			ended_at    TEXT NOT NULL DEFAULT ''
		);`,
		// 147: the restores of a backup. The phase tells a start after a crash which state is the true one. arrived_at is when a move or a restore put the workspace on this machine.
		`CREATE TABLE backup_restores (
			id                 TEXT PRIMARY KEY,
			op_id              TEXT NOT NULL,
			workspace_id       TEXT NOT NULL,
			snapshot           TEXT NOT NULL,
			phase              TEXT NOT NULL,
			pause_id           TEXT NOT NULL DEFAULT '',
			swaps_json         TEXT NOT NULL DEFAULT '[]',
			created_files_json TEXT NOT NULL DEFAULT '[]',
			secrets_json       TEXT NOT NULL DEFAULT '[]',
			needs_json         TEXT NOT NULL DEFAULT '',
			"before"           TEXT NOT NULL DEFAULT '',
			error              TEXT NOT NULL DEFAULT '',
			created_at         TEXT NOT NULL,
			ended_at           TEXT NOT NULL DEFAULT ''
		);
		CREATE INDEX backup_restores_open ON backup_restores(workspace_id) WHERE ended_at = '';
		ALTER TABLE workspaces ADD COLUMN arrived_at TEXT NOT NULL DEFAULT '';`,
		// 148: the items of a For each step. The row of the step holds the length of its list; the row of an item holds its name and its value.
		`ALTER TABLE run_steps ADD COLUMN item_json TEXT;`,
		// 149: the time of the next try to give an answer to the chat that asked. It is empty when no chat waits for the answer.
		`ALTER TABLE questions ADD COLUMN return_at TEXT NOT NULL DEFAULT '';
		CREATE INDEX questions_return ON questions(return_at) WHERE return_at <> '';`,
	}
}

//go:embed schema.sql
var baseSchemaSQL string

// baseSchema returns the full schema at baseVersion as one SQL script.
// migrate makes schema_migrations, so the script leaves it out.
func baseSchema() string { return baseSchemaSQL }
