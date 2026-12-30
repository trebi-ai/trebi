package moves

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/trebi-ai/trebi/internal/apps/records"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/machines"
	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/store"
)

// Version is the format of a move archive: one tar stream with
// manifest.json first, then tables/<name>.jsonl, secrets.json,
// workspace/<rel> (the folder), and home/<rel> (files in the Trebi home).
const Version = "trebi-move/1"

// Manifest is manifest.json, the first entry of a move archive.
type Manifest struct {
	Version   string        `json:"version"`
	MoveID    string        `json:"move_id"`
	Workspace WorkspaceInfo `json:"workspace"`
	Source    MachineInfo   `json:"source"`
	Home      string        `json:"home"`
	Schema    int           `json:"schema_version"`
	Tables    []TableCount  `json:"tables"`
	Skipped   []Skipped     `json:"skipped"`
	Secrets   []string      `json:"secrets"`
	// Skills names the global skills that the move copies (skills/ entries).
	Skills    []string  `json:"skills,omitempty"`
	Files     []string  `json:"files"`
	CreatedAt time.Time `json:"created_at"`
	// Kind, LeftOut and Needs are of a backup; a move has none of them. Kind
	// is KindWorkspace or KindMachine, LeftOut the paths that the user leaves
	// out, and Needs what the runs of the workspace use on this machine.
	Kind    string                 `json:"kind,omitempty"`
	LeftOut []string               `json:"left_out,omitempty"`
	Needs   *machines.CheckRequest `json:"needs,omitempty"`
	// Phones counts the phones that pair with this machine, in the set of a machine.
	Phones int `json:"phones,omitempty"`
}

// Kinds of a backup set.
const (
	KindWorkspace = "workspace"
	KindMachine   = "machine"
)

// WorkspaceInfo names the moved workspace on the source.
type WorkspaceInfo struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Handle string `json:"handle"`
	Path   string `json:"path"`
}

// MachineInfo names a machine.
type MachineInfo struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// TableCount is the row count of one table in the archive.
type TableCount struct {
	Name string `json:"name"`
	Rows int    `json:"rows"`
}

// Skipped is a table that stays on the source, with the reason.
type Skipped struct {
	Table  string `json:"table"`
	Reason string `json:"reason"`
}

// tableSpec selects the rows of one table that belong to a workspace. Each
// ? in where is the workspace id.
type tableSpec struct {
	name   string
	where  string
	drop   []string       // local row ids that the target makes again
	clear  map[string]any // values that are true only on the source machine
	ignore bool           // rows that other workspaces can share
	// restore is the rule for a restore from a backup: SQL, or keep with a reason.
	restore string
}

// args gives the workspace id for each ? of where.
func (sp tableSpec) args(wsID string) []any {
	args := make([]any, strings.Count(sp.where, "?"))
	for i := range args {
		args[i] = wsID
	}
	return args
}

const (
	inRuns      = `run_id IN (SELECT id FROM runs WHERE workspace_id = ?)`
	inConvs     = `conversation_id IN (SELECT id FROM conversations WHERE workspace_id = ?)`
	inQuestions = `question_id IN (SELECT id FROM questions WHERE workspace_id = ?)`
	inArtifact  = `artifact_id IN (SELECT id FROM artifacts WHERE workspace_id = ?)`
	inOwners    = `(owner_id = ? OR owner_id IN (SELECT id FROM job_index WHERE workspace_id = ?))`
	byWS        = `workspace_id = ?`
)

// tables are the moved tables, parents first. The workspaces row is apart.
var tables = []tableSpec{ //nolint:gochecknoglobals // read-only table list; the guard test checks it against the schema
	{name: "job_index", restore: keepSettings, where: byWS},
	{name: "schedules", restore: keepCode, where: byWS},
	{name: "skill_index", restore: keepSettings, where: byWS},
	{name: "audiences", restore: keepSettings, ignore: true, where: `id IN (SELECT audience_id FROM conversations WHERE workspace_id = ?
		UNION SELECT audience_id FROM conversation_messages WHERE conversation_id IN (SELECT id FROM conversations WHERE workspace_id = ?)
		UNION SELECT audience_id FROM runs WHERE workspace_id = ?
		UNION SELECT viewer_id FROM runs WHERE workspace_id = ?
		UNION SELECT audience_id FROM events WHERE id IN (SELECT trigger_event_id FROM runs WHERE workspace_id = ?))`},
	{name: "room_shares", restore: keepSettings, where: byWS},
	{name: "conversations", restore: keepHistory, where: byWS},
	{name: "conversation_messages", restore: keep + "only a person sends a message that did not go out", where: inConvs},
	{name: "conversation_events", restore: keepHistory, where: inConvs},
	{name: "conversation_channels", restore: keepSettings, where: inConvs},
	{name: "conversation_marks", restore: keepHistory, where: inConvs},
	{name: "conversation_people", restore: keepHistory, where: inConvs},
	{name: "conversation_reactions", restore: keepHistory, where: inConvs},
	{name: "conversation_message_refs", restore: keepHistory, where: `message_id IN (SELECT id FROM conversation_messages WHERE ` + inConvs + `)`},
	{name: "channel_pointers", restore: keepSettings, where: byWS},
	{name: "assistant_sessions", restore: keep + "each session is closed already", where: byWS, clear: map[string]any{
		"status": "closed", "vendor_id": "", "actor_token_hash": "", "tool_mcp_json": "[]", "visor_session_id": nil, "visor_seq": 0,
	}},
	{name: "events", restore: keepHistory, ignore: true, where: `id IN (SELECT trigger_event_id FROM runs WHERE workspace_id = ?
		UNION SELECT event_id FROM event_queue WHERE workspace_id = ?
		UNION SELECT event_id FROM event_outcomes WHERE workspace_id = ?
		UNION SELECT event_id FROM event_queue_batch WHERE queue_id IN (SELECT id FROM event_queue WHERE workspace_id = ?))`},
	{name: "runs", restore: restoreRuns, where: byWS, clear: map[string]any{
		"pane_session": nil, "runtime_pid": nil, "claimed_by": nil, "actor_token_hash": "", "visor_session_id": nil, "visor_seq": 0,
	}},
	{name: "run_turns", restore: restoreTurns, where: inRuns},
	{name: "run_events", restore: keepHistory, where: inRuns, drop: []string{"id"}},
	{name: "run_segments", restore: keepHistory, where: inRuns, drop: []string{"id"}},
	{name: "run_resources", restore: keepHistory, where: inRuns},
	{name: "run_steps", restore: restoreSteps, where: inRuns, clear: map[string]any{"visor_session_id": ""}},
	{name: "approvals", restore: restoreApprovals, where: inRuns},
	{name: "event_queue", restore: restoreQueue, where: byWS, clear: map[string]any{"claimed_at": nil}},
	{name: "event_queue_batch", restore: keepParent, where: `queue_id IN (SELECT id FROM event_queue WHERE workspace_id = ?)`},
	{name: "event_outcomes", restore: keepHistory, where: byWS},
	{name: "inbox_items", restore: restoreInbox, where: byWS},
	{name: "inbox_people", restore: restoreInboxPeople, where: byWS},
	{name: "daily_sent", restore: keep + "a row stops a second daily mail", where: byWS},
	{name: "tool_asks", restore: restoreToolAsks, where: byWS, clear: map[string]any{"claimed_at": nil, "delivery_state": "none"}},
	{name: "requests", restore: restoreRequests, where: byWS, clear: map[string]any{"claimed_at": nil}},
	{name: "request_forms", restore: keepParent, where: `request_id IN (SELECT id FROM requests WHERE workspace_id = ?)`},
	{name: "decisions", restore: keepHistory, where: byWS},
	{name: "route_choices", restore: restoreChoices, where: byWS},
	{name: "chains", restore: restoreChains, where: byWS},
	{name: "chain_hops", restore: restoreHops, where: byWS, clear: map[string]any{"claimed_at": nil}},
	{name: "agent_proposals", restore: restoreProposals, where: byWS},
	// A change record keeps its job id, which moves with the workspace.
	{name: "job_changes", restore: keepHistory, where: byWS},
	{name: "artifacts", restore: keep + "schedules start its work", where: byWS},
	{name: "artifact_versions", restore: keepHistory, where: inArtifact},
	{name: "artifact_files", restore: keepHistory, where: inArtifact},
	{name: "artifact_access", restore: keepSettings, where: inArtifact},
	{name: "app_agents", restore: keepSettings, where: inArtifact},
	{name: "app_approvals", restore: keepSettings, where: inArtifact},
	{name: "app_design", restore: keepSettings, where: inArtifact},
	// The cursors move with the records, so the target does not send old events again.
	{name: "app_feed_cursors", restore: keepCode, where: inArtifact},
	// The cursor of the reminders moves, so the rows move too: a sent one stays sent, and a pending one stays.
	{name: "app_reminders", restore: restoreReminders, where: inArtifact},
	// An app moves with the workspace. Its install is made again on the target, so the install fields start empty.
	// The app password is of this machine, so it starts empty too.
	{name: "apps", restore: keep + "the pause and the hold cover its service", where: inArtifact, clear: map[string]any{"installed_version": 0, "installed_rev": 0, "install_error": "", "guest_password_json": "{}"}},
	{name: "app_activity", restore: keepHistory, where: inArtifact},
	{name: "artifact_records", restore: keepHistory, where: inArtifact},
	{name: "artifact_comments", restore: keepHistory, where: inArtifact},
	{name: "artifact_ask_usage", restore: keepHistory, where: inArtifact},
	{name: "app_chat_usage", restore: keepHistory, where: inArtifact},
	{name: "artifact_datasets", restore: keepHistory, where: inArtifact},
	{name: "dataset_versions", restore: keepHistory, where: inArtifact},
	{name: "dataset_files", restore: keepHistory, where: inArtifact},
	{name: "uploads", restore: keepHistory, where: byWS},
	{name: "outbox_batches", restore: keepParent, where: byWS},
	{name: "outbox", restore: restoreOutbox, where: byWS, clear: map[string]any{"claimed_at": nil}},
	{name: "email_addresses", restore: keepSettings, where: byWS},
	{name: "email_messages", restore: keep + "the outbox row sends it", where: byWS},
	{name: "cloud_addresses", restore: keep + "the take-over moves it", where: byWS},
	{name: "cloud_hooks", restore: keep + "the take-over moves it", where: byWS},
	{name: "state_rows", restore: keepSettings, where: inOwners},
	{name: "state_run_stats", restore: keepHistory, where: inOwners},
	{name: "journal", restore: keepHistory, where: byWS, drop: []string{"seq"}},
	{name: "questions", restore: restoreQuestions, where: byWS},
	{name: "question_messages", restore: keepHistory, where: inQuestions},
	{name: "follow_ups", restore: restoreFollowUps, where: byWS},
	// Only workspace templates move. The path is local, and the next sync writes it again. The folder of an installed template stays on the source.
	{name: "templates", restore: keepSettings, where: byWS + ` AND source != 'installed'`, clear: map[string]any{"path": ""}},
	{name: "template_offers", restore: keepSettings, where: `agent_id IN (SELECT id FROM job_index WHERE workspace_id = ?)`},
}

// skipped are the tables that stay on the source.
var skipped = []Skipped{ //nolint:gochecknoglobals // read-only list, written into each manifest
	{"event_log", "the bus history of the source machine"},
	{"drafts", "a proposal lives for one day"},
	{"idempotency_keys", "request keys of the source machine"},
	{"channel_threads", "connections are per machine"},
	{"connection_event_counts", "connections are per machine"},
	{"connection_hooks", "connections are per machine"},
	{"connection_stats", "connections are per machine"},
	{"connector_installs", "connector programs are per machine"},
	{"template_installs", "template packages are per machine"},
	{"connector_package_holds", "connector programs are per machine"},
	{"webhook_deliveries", "connections are per machine"},
	{"harness_files", "harness setup is per machine"},
	{"harness_state", "harness setup is per machine"},
	{"harness_usage", "harness setup is per machine"},
	{"run_item_choices", "the items of runs are per machine"},
	{"run_item_seen", "the items of runs are per machine"},
	{"run_item_own", "the items of runs are per machine"},
	{"run_item_state", "the items of runs are per machine"},
	{"pauses", "pauses hold the runs of one machine"},
	{"pause_misses", "pauses hold the runs of one machine"},
	{"folder_links", "folder links are per machine"},
	{"folder_sessions", "session counts are per machine"},
	{"machines", "the machine list of the source"},
	{"machine_links", "links are per machine"},
	{"mobile_clients", "phones pair with one machine"},
	{"notices", "notifications go to the devices of one machine"},
	{"notify_prefs", "notification settings belong to the people of one machine"},
	{"person_passwords", "sign-in is per machine"},
	{"browser_sessions", "sign-in is per machine"},
	{"cloud_link", "the cloud link of the source machine"},
	{"artifact_shares", "a share is a copy that the cloud link of the source machine made"},
	{"share_passwords", "saved passwords are per machine, and the cloud keeps one row per machine"},
	{"cloud_cursors", "the cloud link of the source machine"},
	{"system_flags", "store bookkeeping"},
	{"schema_migrations", "store bookkeeping"},
	{"sqlite_sequence", "store bookkeeping"},
	{"workspace_moves", "move state of the source machine"},
	{"state_fts", "the target makes the search index again"},
	{"journal_fts", "the target makes the search index again"},
	{"journal_vocab", "a view of the search index"},
	{"secret_bindings", "secret sources are per machine"},
	{"secret_activity", "secret sources are per machine"},
	{"app_reviews", "the target machine reviews the app again"},
	{"audience_fills", "the fill marker of a room of a connection of this machine"},
	{"backup_sets", "backup state of this machine"},
	{"backup_pieces", "backup state of this machine"},
	{"backup_piece_uses", "backup state of this machine"},
	{"backup_sizes", "backup state of this machine"},
	{"backup_left_out", "backup state of this machine"},
	{"backup_ops", "backup state of this machine"},
	{"backup_restores", "backup state of this machine"},
}

// PackOptions is what a backup set needs from its caller. Entry gets each
// entry of the stream.
type PackOptions struct {
	WorkspaceID, SnapshotID, Spool string
	LeftOut                        []string
	Needs                          *machines.CheckRequest
	Entry                          EntryFunc
}

// PackBackup writes the archive of a workspace that works during the pack.
func PackBackup(ctx context.Context, st *store.Store, w io.Writer, o PackOptions) (Manifest, error) {
	p := packer{st: st, home: home.Base(), secrets: secrets.HomeDir(), live: true, leftOut: o.LeftOut, spool: o.Spool, note: o.Entry}
	m := Manifest{
		MoveID: o.SnapshotID, Kind: KindWorkspace, LeftOut: o.LeftOut, Needs: o.Needs,
		Workspace: WorkspaceInfo{ID: o.WorkspaceID}, CreatedAt: time.Now().UTC(),
	}
	err := st.DB().QueryRowContext(ctx, `SELECT id, name FROM machines WHERE is_self = 1`).Scan(&m.Source.ID, &m.Source.Name)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return m, err
	}
	return p.pack(ctx, w, m, nil)
}

// homeDirs are the folders of the Trebi home that an archive can write,
// relative to the home. The apps folder is last: an archive writes the data
// folder of an app there, and no install folder (appData).
func homeDirs() []string {
	rel := func(p string) string {
		r, err := filepath.Rel(home.Base(), p)
		if err != nil {
			return p
		}
		return filepath.ToSlash(r)
	}
	return []string{rel(home.RunsLogDir()), rel(home.RunsDir()), rel(home.RequestsDir()), rel(home.UploadsDir()), rel(home.ArtifactBlobsDir()), rel(home.AppsDir())}
}

// appData reports if rel, a path under the apps folder, is the data folder of
// an app or a path under it: <id>/data or <id>/data/…. An install folder, a
// log, or the record of a process stays on the source machine.
func appData(rel string) bool {
	id, rest, ok := strings.Cut(rel, "/")
	return ok && id != "" && !strings.HasPrefix(id, ".") && (rest == "data" || strings.HasPrefix(rest, "data/"))
}

var secretRefRE = regexp.MustCompile(`secret:([A-Za-z0-9_][A-Za-z0-9_.@-]{0,127})`)

const scanMaxBytes = 4 << 20

// packData changes the entries of the data folder of one app, whose names
// start with root. It leaves out what Trebi makes again. The database of the
// manifest goes as a copy, so its side files stay.
func packData(in []entry, root, manifest string) ([]entry, error) {
	db := root + recordsFile(manifest)
	isDB := false
	if i := slices.IndexFunc(in, func(e entry) bool { return e.name == db && e.info.Mode().IsRegular() }); i >= 0 {
		var err error
		// A service can keep another format in this file.
		if isDB, err = sqliteFile(in[i].path); err != nil {
			return nil, err
		}
		in[i].database = isDB
	}
	return slices.DeleteFunc(in, func(e entry) bool {
		rel := strings.TrimPrefix(e.name, root)
		if isDB && (e.name == db+"-wal" || e.name == db+"-shm" || e.name == db+"-journal") {
			return true
		}
		return rel == "snapshots" || strings.HasPrefix(rel, "snapshots/") || strings.HasPrefix(rel, "files/.tmp-")
	}), nil
}

// recordsFile gives the name of the database that the manifest of an app names, or "".
func recordsFile(manifest string) string {
	var m struct {
		Data struct {
			Database string `json:"database"`
		} `json:"data"`
	}
	_ = json.Unmarshal([]byte(manifest), &m) // an app with no name has no records
	return m.Data.Database
}

func sqliteFile(pth string) (bool, error) {
	f, err := os.Open(pth)
	if err != nil {
		return false, err
	}
	defer f.Close()
	head := make([]byte, 16)
	if _, err := io.ReadFull(f, head); errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	return string(head) == "SQLite format 3\x00", nil
}

// Errors of a pack.
var (
	// ErrChanged is a file that got shorter while the pack read it. A second pack can work.
	ErrChanged = errors.New("a file changed during the pack")
	errGone    = errors.New("the file is gone")
)

// settled is the age from which a live pack reads a file in place. A younger
// file goes through a copy, so its size is fixed.
const settled = 10 * time.Minute

// packer writes the archive of one workspace.
type packer struct {
	st      *store.Store
	home    string
	secrets secrets.Dir
	// skills are the global skills that the move copies, by folder name.
	skills []string
	// live tells that the workspace works during the pack: a file can go
	// away, and folders that programs make again stay out.
	live bool
	// leftOut are the paths in the workspace that the user leaves out.
	leftOut []string
	// spool is a folder for the rows and for file copies. Empty: pack makes one.
	spool string
	// note gets each entry of the stream. Nil: nobody asks.
	note EntryFunc
}

// EntryFunc gets one entry of an archive in stream order: its name, with a "/"
// at the end for a folder, the size of its content, its bytes in the stream
// with header and padding, its file time, and the SHA-256 of its content.
type EntryFunc func(name string, size, stored int64, mod time.Time, sum []byte)

// dumpResult is what a pack keeps of the rows: the rows are in the spool.
type dumpResult struct {
	Tables    []TableCount
	Paths     map[string]string // table → spool file
	Workspace WorkspaceInfo
	Refs      homeRefs
}

// homeRefs are the values of the rows that name files in the Trebi home.
type homeRefs struct {
	WorkspaceID    string
	Runs, Requests []string
	Apps           []appRef
	Blobs          map[string]bool
}

type appRef struct{ ID, Manifest string }

// add keeps the values of one row that name files.
func (h *homeRefs) add(table string, r map[string]any) {
	switch table {
	case "workspaces":
		h.WorkspaceID = str(r["id"])
	case "runs":
		h.Runs = append(h.Runs, str(r["id"]))
	case "requests":
		h.Requests = append(h.Requests, str(r["id"]))
	case "apps":
		h.Apps = append(h.Apps, appRef{ID: str(r["artifact_id"]), Manifest: str(r["manifest_json"])})
	case "artifact_files", "dataset_files":
		h.Blobs[str(r["sha256"])] = true
	case "dataset_versions":
		h.Blobs[str(r["index_sha256"])] = true
	case "decisions":
		h.Blobs[str(r["raw_sha256"])] = true
	}
}

// pack writes the archive to w. sent runs once the manifest and the tables
// are in the stream.
func (p packer) pack(ctx context.Context, w io.Writer, m Manifest, sent func()) (Manifest, error) { //nolint:gocyclo // one pass writes the archive parts in their fixed order
	endSpool, err := p.openSpool()
	if err != nil {
		return m, err
	}
	defer endSpool()
	d, err := p.dump(ctx, m.Workspace.ID)
	if err != nil {
		return m, err
	}
	if d.Workspace.ID == "" {
		return m, fmt.Errorf("workspace %s: %w", m.Workspace.ID, sql.ErrNoRows)
	}
	m.Workspace = d.Workspace
	m.Tables = d.Tables
	m.Skipped = skipped
	m.Schema = store.SchemaVersion
	m.Home = p.home
	m.Version = Version
	m.Skills = p.skills

	files, err := p.files(m.Workspace.Path, d.Refs)
	if err != nil {
		return m, err
	}
	vals, err := p.secretValues(m.Workspace)
	if err != nil {
		return m, err
	}
	m.Secrets = slices.Sorted(maps.Keys(vals))
	m.Files = []string{}
	if m.Kind == "" { // the file list of a backup has the names, and the manifest has a limit
		for _, f := range files {
			m.Files = append(m.Files, f.name)
		}
	}

	a := p.archive(w)
	if err := a.json("manifest.json", m); err != nil {
		return m, err
	}
	for _, t := range d.Tables {
		if err := a.rows("tables/"+t.Name+".jsonl", d.Paths[t.Name]); err != nil {
			return m, err
		}
	}
	if err := a.json("secrets.json", vals); err != nil {
		return m, err
	}
	if sent != nil {
		sent()
	}
	if err := a.entries(ctx, files); err != nil {
		return m, err
	}
	return m, a.tw.Close()
}

// openSpool makes a folder for this pack below the tmp folder of the home,
// when the caller gave none. The start of the daemon removes the old ones.
func (p *packer) openSpool() (end func(), err error) {
	if p.spool != "" {
		return func() {}, nil
	}
	root := filepath.Join(p.home, filepath.Base(home.TmpDir()))
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}
	if p.spool, err = os.MkdirTemp(root, home.SpoolPrefix+"*"); err != nil {
		return nil, err
	}
	return func() { _ = os.RemoveAll(p.spool) }, nil // the next start removes what stays
}

// dump reads the workspace rows in one read transaction, so the tables
// agree with each other, and writes them to the spool. The transaction ends
// before the first byte goes out: an open one stops the checkpoint of the store.
func (p packer) dump(ctx context.Context, wsID string) (dumpResult, error) {
	out := dumpResult{Paths: map[string]string{}, Refs: homeRefs{Blobs: map[string]bool{}}}
	tx, err := p.st.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return out, err
	}
	defer func() { _ = tx.Rollback() }()
	for _, sp := range append([]tableSpec{{name: "workspaces", where: `id = ?`}}, tables...) {
		dst := filepath.Join(p.spool, sp.name+".jsonl")
		n, err := sp.spool(ctx, tx, wsID, dst, func(r map[string]any) {
			if sp.name == "workspaces" {
				out.Workspace = WorkspaceInfo{ID: str(r["id"]), Name: str(r["name"]), Handle: str(r["handle"]), Path: str(r["path"])}
			}
			out.Refs.add(sp.name, r)
		})
		if err != nil {
			return out, fmt.Errorf("dump %s: %w", sp.name, err)
		}
		out.Tables = append(out.Tables, TableCount{Name: sp.name, Rows: n})
		out.Paths[sp.name] = dst
	}
	return out, nil
}

// spool writes the rows of the workspace to the file dst, one JSON object
// for each line, in the order of the key. each sees every row.
func (sp tableSpec) spool(ctx context.Context, tx *sql.Tx, wsID, dst string, each func(map[string]any)) (n int, err error) {
	order, err := sp.order(ctx, tx)
	if err != nil {
		return 0, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT * FROM `+sp.name+` WHERE `+sp.where+` ORDER BY `+order, sp.args(wsID)...)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return 0, err
	}
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	buf := bufio.NewWriterSize(f, 1<<16)
	enc := json.NewEncoder(buf)
	vals, ptrs := make([]any, len(cols)), make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return n, err
		}
		row := make(map[string]any, len(cols))
		for i, c := range cols {
			if b, ok := vals[i].([]byte); ok {
				row[c] = string(b)
				continue
			}
			row[c] = vals[i]
		}
		if err := enc.Encode(row); err != nil {
			return n, err
		}
		each(row)
		n++
	}
	return n, errors.Join(rows.Err(), buf.Flush())
}

// order gives the columns that sort the rows of a table the same way each
// time: the primary key, or the columns of a unique index.
func (sp tableSpec) order(ctx context.Context, tx *sql.Tx) (string, error) {
	for _, q := range []string{
		`SELECT name FROM pragma_table_info(?) WHERE pk > 0 ORDER BY pk`,
		`SELECT name FROM pragma_index_info((SELECT name FROM pragma_index_list(?) WHERE "unique" = 1 AND partial = 0 ORDER BY seq LIMIT 1)) ORDER BY seqno`,
	} {
		var cols []string
		rows, err := tx.QueryContext(ctx, q, sp.name)
		if err != nil {
			return "", err
		}
		for rows.Next() {
			var c string
			if err := rows.Scan(&c); err != nil {
				rows.Close()
				return "", err
			}
			cols = append(cols, `"`+c+`"`)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return "", err
		}
		if len(cols) > 0 {
			return strings.Join(cols, ", "), nil
		}
	}
	return "", errors.New("the table has no key")
}

// entry is one file or folder of the archive.
type entry struct {
	name string // archive name
	path string // local path
	info fs.FileInfo
	// database marks an SQLite file: the archive gets a consistent copy.
	database bool
}

// sortKey is the place of the entry in the archive. The objects of a git
// folder come last in it, so a reference that the pack reads first always
// finds its object.
func (e entry) sortKey() string {
	i := strings.Index(e.name, "/.git/")
	if i < 0 {
		return e.name
	}
	return e.name[:i] + strings.ReplaceAll(e.name[i:]+"/", "/objects/", "/\xff/")
}

// archive writes the tar stream of a pack.
type archive struct {
	tw    *tar.Writer
	out   *countWriter
	noted int64 // the bytes of the entries that note has
	note  EntryFunc
	live  bool
	spool string
}

type countWriter struct {
	w io.Writer
	n int64
}

func (c *countWriter) Write(b []byte) (int, error) {
	n, err := c.w.Write(b)
	c.n += int64(n)
	return n, err
}

func (p packer) archive(w io.Writer) *archive {
	out := &countWriter{w: w}
	return &archive{tw: tar.NewWriter(out), out: out, note: p.note, live: p.live, spool: p.spool}
}

// add writes one entry with the content of r.
func (a *archive) add(h *tar.Header, r io.Reader) error {
	h.Uname, h.Gname = "", ""
	if err := a.tw.WriteHeader(h); err != nil {
		return err
	}
	sum := sha256.New()
	if h.Typeflag == tar.TypeSymlink {
		sum.Write([]byte(h.Linkname))
	}
	if r != nil {
		w := io.Writer(a.tw)
		if a.note != nil {
			w = io.MultiWriter(a.tw, sum)
		}
		if _, err := io.CopyN(w, r, h.Size); errors.Is(err, io.EOF) {
			return fmt.Errorf("%w: %s", ErrChanged, h.Name)
		} else if err != nil {
			return err
		}
	}
	if a.note == nil {
		return nil
	}
	if err := a.tw.Flush(); err != nil { // the padding belongs to this entry
		return err
	}
	name := h.Name
	if h.Typeflag == tar.TypeDir {
		name = strings.TrimSuffix(name, "/") + "/"
	}
	a.note(name, h.Size, a.out.n-a.noted, h.ModTime, sum.Sum(nil))
	a.noted = a.out.n
	return nil
}

// bytes writes an entry that Trebi makes. Its time is fixed, so equal
// content gives equal bytes.
func (a *archive) bytes(name string, b []byte) error {
	return a.add(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(b)), ModTime: time.Unix(0, 0)}, bytes.NewReader(b))
}

func (a *archive) json(name string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return a.bytes(name, b)
}

// rows writes a spool file, with the fixed time.
func (a *archive) rows(name, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	return a.add(&tar.Header{Name: name, Mode: 0o600, Size: info.Size(), ModTime: time.Unix(0, 0)}, f)
}

// entries writes the files. A live pack leaves out a file that is gone.
func (a *archive) entries(ctx context.Context, files []entry) error {
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := a.entry(ctx, f); err != nil && (!a.live || !errors.Is(err, errGone)) {
			return err
		}
	}
	return nil
}

// entry writes one file, folder or link. errGone says that the file went
// away before its header.
func (a *archive) entry(ctx context.Context, e entry) error {
	if e.info.Mode().IsRegular() {
		return a.file(ctx, e)
	}
	link := ""
	if e.info.Mode()&fs.ModeSymlink != 0 {
		l, err := os.Readlink(e.path)
		if err != nil {
			return gone(err)
		}
		link = l
	}
	h, err := tar.FileInfoHeader(e.info, link)
	if err != nil {
		return err
	}
	h.Name = e.name
	return a.add(h, nil)
}

func (a *archive) file(ctx context.Context, e entry) error {
	h, err := tar.FileInfoHeader(e.info, "")
	if err != nil {
		return err
	}
	h.Name = e.name
	if e.database {
		f, err := a.database(ctx, e)
		if err == nil {
			defer f.Close()
			info, err := f.Stat()
			if err != nil {
				return err
			}
			h.Size = info.Size()
			return a.add(h, f)
		}
		if !a.live || ctx.Err() != nil {
			return err
		}
		// No copy of a live file: the file goes as it is.
	}
	f, err := os.Open(e.path)
	if err != nil {
		return gone(err)
	}
	defer f.Close()
	if !a.live {
		return a.add(h, f)
	}
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errGone
	}
	h.Size, h.ModTime = info.Size(), info.ModTime()
	if time.Since(info.ModTime()) >= settled {
		return a.add(h, f)
	}
	c, err := os.Create(filepath.Join(a.spool, "file"))
	if err != nil {
		return err
	}
	defer c.Close()
	if h.Size, err = io.Copy(c, io.LimitReader(f, info.Size())); err != nil {
		return err
	}
	if _, err := c.Seek(0, io.SeekStart); err != nil {
		return err
	}
	return a.add(h, c)
}

// database makes a consistent copy of an SQLite file in the spool and opens it.
func (a *archive) database(ctx context.Context, e entry) (*os.File, error) {
	dst := filepath.Join(a.spool, "copy.db")
	if err := os.Remove(dst); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if err := records.Copy(ctx, e.path, dst); err != nil {
		return nil, fmt.Errorf("copy %s: %w", e.name, err)
	}
	return os.Open(dst)
}

func gone(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w: %w", errGone, err)
	}
	return err
}

// madeAgain reports a folder that a program makes again: packages, caches
// and Python environments. A build folder with no cache tag can hold
// results, so it is not one.
func madeAgain(dir string, d fs.DirEntry) bool {
	if !d.IsDir() || strings.Contains(filepath.ToSlash(dir), "/.git/") {
		return false
	}
	switch d.Name() {
	case "node_modules", "__pycache__", ".pytest_cache", ".mypy_cache":
		return true
	case ".venv", "venv":
		if _, err := os.Stat(filepath.Join(dir, "pyvenv.cfg")); err == nil {
			return true
		}
	}
	f, err := os.Open(filepath.Join(dir, "CACHEDIR.TAG"))
	if err != nil {
		return false
	}
	defer f.Close()
	const tag = "Signature: 8a477f597d28d172789f06886806bc55"
	head := make([]byte, len(tag))
	_, err = io.ReadFull(f, head)
	return err == nil && string(head) == tag
}

// leaves reports a path of the workspace that stays out of the archive.
func (p packer) leaves(rel, pth string, d fs.DirEntry) bool {
	return slices.Contains(p.leftOut, rel) || (p.live && madeAgain(pth, d))
}

// walk visits the files and folders of the workspace that the pack takes.
// The Trebi home stays out when the workspace contains it: it holds the
// secrets and the store of this machine.
func (p packer) walk(wsPath string, fn func(rel, pth string, d fs.DirEntry) error) error {
	own, err := os.Stat(p.home)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return filepath.WalkDir(wsPath, func(pth string, d fs.DirEntry, err error) error {
		if p.live && pth != wsPath && errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if d.IsDir() && own != nil {
			if info, err := d.Info(); err == nil && os.SameFile(info, own) {
				return filepath.SkipDir
			}
		}
		if pth == wsPath {
			return nil
		}
		rel, err := filepath.Rel(wsPath, pth)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if p.leaves(rel, pth, d) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		return fn(rel, pth, d)
	})
}

// files lists the workspace folder and the home files that the rows name.
func (p packer) files(wsPath string, refs homeRefs) ([]entry, error) {
	var out []entry
	err := p.walk(wsPath, func(rel, pth string, d fs.DirEntry) error {
		info, err := d.Info()
		if p.live && errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if info.IsDir() || info.Mode().IsRegular() || info.Mode()&fs.ModeSymlink != 0 {
			out = append(out, entry{name: "workspace/" + rel, path: pth, info: info})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	homeFiles, err := p.homeFiles(refs)
	if err != nil {
		return nil, err
	}
	out = append(out, homeFiles...)
	// The global skills that the move copies come after the home files.
	for _, name := range p.skills {
		list, err := regularFiles(filepath.Join(p.home, "skills", name), "skills/"+name)
		if err != nil {
			return nil, err
		}
		out = append(out, list...)
	}
	if p.live {
		if out, err = liveDatabases(out); err != nil {
			return nil, err
		}
	}
	keys := make(map[string]string, len(out))
	for _, e := range out {
		keys[e.name] = e.sortKey()
	}
	slices.SortFunc(out, func(a, b entry) int { return strings.Compare(keys[a.name], keys[b.name]) })
	return out, nil
}

// homeFiles lists the files in the Trebi home that the rows name.
func (p packer) homeFiles(refs homeRefs) ([]entry, error) {
	var out []entry
	add := func(rel string) error {
		list, err := p.homeTree(rel)
		out = append(out, list...)
		return err
	}
	dirs := homeDirs()
	logs, runDirs, reqs, uploads, blobs, apps := dirs[0], dirs[1], dirs[2], dirs[3], dirs[4], dirs[5]
	var rels []string
	if refs.WorkspaceID != "" {
		rels = append(rels, path.Join(uploads, refs.WorkspaceID))
	}
	for _, id := range refs.Runs {
		if id != "" {
			rels = append(rels, path.Join(logs, id+".log"), path.Join(logs, id), path.Join(runDirs, id))
		}
	}
	for _, id := range refs.Requests {
		if id != "" {
			rels = append(rels, path.Join(reqs, id))
		}
	}
	for sha := range refs.Blobs {
		if len(sha) >= 3 && !strings.ContainsAny(sha, `/\.`) {
			rels = append(rels, path.Join(blobs, sha[:2], sha))
		}
	}
	for _, rel := range rels {
		if err := add(rel); err != nil {
			return nil, err
		}
	}
	for _, app := range refs.Apps {
		if app.ID == "" {
			continue
		}
		data := path.Join(apps, app.ID, "data")
		list, err := p.homeTree(data)
		if err != nil {
			return nil, err
		}
		if list, err = packData(list, "home/"+data+"/", app.Manifest); err != nil {
			return nil, err
		}
		out = append(out, list...)
	}
	return out, nil
}

// homeTree lists a file of the Trebi home, or a folder with all below it.
// Nothing there gives no entry.
func (p packer) homeTree(rel string) ([]entry, error) {
	var out []entry
	err := filepath.WalkDir(filepath.Join(p.home, filepath.FromSlash(rel)), func(pth string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		info, err := d.Info()
		if errors.Is(err, fs.ErrNotExist) {
			return nil // a temporary file that ended during the walk
		}
		if err != nil {
			return err
		}
		if !info.IsDir() && !info.Mode().IsRegular() {
			return nil
		}
		r, err := filepath.Rel(p.home, pth)
		if err != nil {
			return err
		}
		out = append(out, entry{name: "home/" + filepath.ToSlash(r), path: pth, info: info})
		return nil
	})
	return out, err
}

// regularFiles lists the regular files below root, with the archive names prefix/<rel>.
func regularFiles(root, prefix string) ([]entry, error) {
	var out []entry
	err := filepath.WalkDir(root, func(pth string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		info, err := d.Info()
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil || !info.Mode().IsRegular() {
			return err
		}
		rel, err := filepath.Rel(root, pth)
		if err != nil {
			return err
		}
		out = append(out, entry{name: prefix + "/" + filepath.ToSlash(rel), path: pth, info: info})
		return nil
	})
	return out, err
}

// liveDatabases marks each SQLite file with rows in a WAL file next to it.
// Its archive copy holds these rows, so the side files stay out.
func liveDatabases(in []entry) ([]entry, error) {
	at := make(map[string]int, len(in))
	for i, e := range in {
		at[e.name] = i
	}
	side := map[string]bool{}
	for _, e := range in {
		base, ok := strings.CutSuffix(e.name, "-wal")
		i, found := at[base]
		if !ok || !found || e.info.Size() == 0 || !in[i].info.Mode().IsRegular() {
			continue
		}
		isDB, err := sqliteFile(in[i].path)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		if isDB {
			in[i].database = true
			side[e.name], side[base+"-shm"] = true, true
		}
	}
	return slices.DeleteFunc(in, func(e entry) bool { return side[e.name] }), nil
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

// secretValues reads the secrets that move: the connector secrets of the
// workspace (name@<workspace id>) and each secret:<name> that a file of the
// workspace names. A missing or reserved name stays behind.
func (p packer) secretValues(ws WorkspaceInfo) (map[string]string, error) { //nolint:gocyclo // one scan collects the workspace secrets and the referenced secrets
	names := map[string]bool{}
	entries, err := os.ReadDir(string(p.secrets))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), "@"+ws.ID) {
			names[e.Name()] = true
		}
	}
	err = p.walk(ws.Path, func(_, pth string, d fs.DirEntry) error {
		if d.IsDir() {
			if d.Name() == ".git" || d.Name() == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if p.live && errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil || !info.Mode().IsRegular() || info.Size() > scanMaxBytes {
			return err
		}
		data, err := os.ReadFile(pth)
		if p.live && errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		for _, m := range secretRefRE.FindAllSubmatch(data, -1) {
			names[strings.TrimRight(string(m[1]), ".-")] = true
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for n := range names {
		if secrets.Reserved(n) || !p.secrets.Has(n) {
			continue
		}
		v, err := p.secrets.Get(n)
		if err != nil {
			return nil, err
		}
		out[n] = string(v)
	}
	return out, nil
}
