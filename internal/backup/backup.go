// Package backup sends a locked copy of each workspace and of this machine
// to Trebi Cloud every night, and saves a workspace to a locked file.
package backup

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/trebi-ai/trebi/internal/backup/format"
	"github.com/trebi-ai/trebi/internal/cloudlink"
	"github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/machines"
	"github.com/trebi-ai/trebi/internal/moves"
	"github.com/trebi-ai/trebi/internal/pauses"
	"github.com/trebi-ai/trebi/internal/platform"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/schedule"
	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// Bus topics.
const (
	topicUpdated = "backup.updated"
	topicOp      = "backup.op"
)

// Errors of the service.
var (
	ErrInvalid     = errors.New("invalid backup request")
	ErrNoPlan      = errors.New("the plan of this account has no backup")
	ErrKeyMissing  = errors.New("this machine has no recovery key")
	ErrKeyNotSaved = errors.New("save the recovery key first: /settings/backups")
	ErrKeyMismatch = errors.New("another recovery key made the backups of this account")
	ErrPeer        = errors.New("the other machine did not give its recovery key")
	ErrBusy        = errors.New("a backup is in progress; wait for it to finish")
	ErrArchived    = errors.New("this workspace is archived")
)

// Codes of a Fault.
const (
	CodeNoRoom       = "no_room"
	CodeFailed       = "failed"
	CodeKeyMismatch  = "key_mismatch"
	CodeBusy         = "workspace_busy"
	CodeNoSpace      = "no_space"
	CodeBadBackup    = "bad_backup"
	CodeNewerVersion = "newer_version"
	CodeTaken        = "taken_elsewhere"
)

// Cloud is the backup store of the account. *cloudlink.Service satisfies it.
type Cloud interface {
	DeviceID() string
	CheckPacks(ctx context.Context, ids []string) (missing []string, err error)
	PutPack(ctx context.Context, id string, data []byte) error
	GetPack(ctx context.Context, id string) ([]byte, error)
	ListPacks(ctx context.Context, after string) (cloudlink.PackPage, error)
	PutKeyCheck(ctx context.Context, check string) error
	CommitBackup(ctx context.Context, req cloudlink.BackupCommit) error
	BackupSets(ctx context.Context) (cloudlink.BackupSets, error)
	BackupSnapshots(ctx context.Context, set string) ([]cloudlink.BackupSnapshot, error)
	DeleteBackupSet(ctx context.Context, set string) error
	DeleteBackups(ctx context.Context) error
	TakeWorkspace(ctx context.Context, wsID string, hooks []string) (cloudlink.TakeResult, error)
	TakenWorkspaces(ctx context.Context) ([]cloudlink.TakenWorkspace, error)
	HoldIngress() (release func())
}

// Machines finds the machines of the account. *machines.Service satisfies it.
type Machines interface {
	Self(ctx context.Context) (machines.Machine, error)
	List(ctx context.Context) ([]machines.Machine, error)
	Capabilities(ctx context.Context) (machines.Capabilities, error)
	Check(ctx context.Context, req machines.CheckRequest) (machines.CheckResult, error)
}

// Usage reads what the runs of a workspace used. *runs.Service satisfies it.
type Usage interface {
	WorkspaceUsage(ctx context.Context, workspaceID string, since time.Duration) (*runs.WorkspaceUsage, error)
}

// Options wires a Service.
type Options struct {
	Cloud    Cloud
	Entitled func() bool // the plan has backup
	Machines Machines
	Dial     moves.Dialer
	Usage    Usage // nil: a backup does not name the needs of the workspace
	Now      func() time.Time

	// A restore needs all of these.
	Runs        Runs
	Chats       Chats
	Apps        Apps
	Connections moves.Connections
	Pauses      *pauses.Service
	Schedules   *schedule.Service

	// Tests only: the free disk, and a fault at a step of a restore.
	Volume      func(dir string) (platform.Volume, error)
	FailRestore func(step string) error
}

// Runs stops a run. *runs.Service satisfies it.
type Runs interface {
	Kill(ctx context.Context, runID string) error
}

// Chats ends the session of a chat. *assistant.Manager satisfies it.
type Chats interface {
	Close(ctx context.Context, convID string) error
}

// Apps holds the apps of a workspace during a restore. *apps.Service satisfies it.
type Apps interface {
	Hold(ctx context.Context, workspaceID string) (release func(), err error)
	LockData(ctx context.Context, workspaceID string) (unlock func(), err error)
	Adopt(ctx context.Context, workspaceID string) error
}

// Service owns the backups of this machine.
type Service struct {
	st   *store.Store
	ws   *workspaces.Service
	opts Options
	key  secrets.Dir
	log  *slog.Logger

	ctx    context.Context // process lifetime; Close cancels it
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu  sync.Mutex
	cur *work // the operation in progress

	accountMu sync.Mutex
	account   cloudlink.BackupSets // the last answer of the cloud
	accountAt time.Time

	listMu sync.Mutex
	lists  []fileList // the last file lists of backups, the newest last

	// sent are the packs that a backup sent and did not commit. Only the
	// operation in progress uses it.
	sent map[string][]format.PieceRef
}

// New builds the backup service.
func New(st *store.Store, ws *workspaces.Service, o Options) *Service {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Volume == nil {
		o.Volume = platform.VolumeOf
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Service{
		st: st, ws: ws, opts: o, key: secrets.HomeDir(), log: slog.Default().With("source", "backup"),
		ctx: ctx, cancel: cancel, sent: map[string][]format.PieceRef{},
	}
}

// Close stops the operation in progress and waits for it.
func (s *Service) Close() {
	s.cancel()
	s.wg.Wait()
}

// Fault is the reason of a failed backup or restore.
type Fault struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	NeedBytes int64  `json:"need_bytes,omitempty"`
	FreeBytes int64  `json:"free_bytes,omitempty"`
	Runs      int    `json:"runs,omitempty"`    // the runs and chats that work
	Machine   string `json:"machine,omitempty"` // that has the workspace
	Online    bool   `json:"online,omitempty"`
}

func (f *Fault) Error() string { return f.Message }

// Details gives the facts that a person needs to go on.
func (f *Fault) Details() map[string]any {
	switch f.Code {
	case CodeBusy:
		return map[string]any{"runs": f.Runs}
	case CodeTaken:
		return map[string]any{"machine": f.Machine, "online": f.Online}
	case CodeNoSpace:
		return map[string]any{"need_bytes": f.NeedBytes, "free_bytes": f.FreeBytes}
	}
	return map[string]any{}
}

// States of a Status.
const (
	StateOff     = "off"
	StateIdle    = "idle"
	StateRunning = "running"
	StateProblem = "problem"
)

// Status is the reply of GET /v1/backups.
type Status struct {
	Enabled           bool       `json:"enabled"`
	Linked            bool       `json:"linked"`
	Allowed           bool       `json:"allowed"`
	Key               KeyState   `json:"key"`
	State             string     `json:"state"`
	NextAt            *time.Time `json:"next_at,omitempty"`
	Last              *Last      `json:"last,omitempty"`
	Op                *Op        `json:"op,omitempty"`
	Usage             *Room      `json:"usage,omitempty"`
	Sets              []Set      `json:"sets"`
	AccountHasBackups bool       `json:"account_has_backups"`
}

// KeyState tells where the recovery key is. AlsoOn names the other machines
// that back up with it.
type KeyState struct {
	Present bool       `json:"present"`
	SavedAt *time.Time `json:"saved_at,omitempty"`
	AlsoOn  []string   `json:"also_on"`
}

// Last is the newest good backup.
type Last struct {
	At        time.Time `json:"at"`
	SentBytes int64     `json:"sent_bytes"`
}

// Room is the room of the account and what this machine uses of it.
type Room struct {
	Bytes        int64 `json:"bytes"`
	QuotaBytes   int64 `json:"quota_bytes"`
	FilesBytes   int64 `json:"files_bytes"`
	HistoryBytes int64 `json:"history_bytes"`
	SharedBytes  int64 `json:"shared_bytes"`
}

// Set is one backup set: a workspace, or what the workspaces of a machine share.
type Set struct {
	Set             string     `json:"set"`
	Kind            string     `json:"kind"`
	Name            string     `json:"name"`
	On              bool       `json:"on"`
	Agents          int        `json:"agents"`
	Jobs            int        `json:"jobs"`
	Bytes           int64      `json:"bytes"`
	Machine         string     `json:"machine"`
	MachineID       string     `json:"machine_id"`
	MachineOnline   bool       `json:"machine_online"`
	MachineLastSeen string     `json:"machine_last_seen,omitempty"`
	Here            string     `json:"here"`
	LastAt          *time.Time `json:"last_at,omitempty"`
	Missed          int        `json:"missed"`
	Error           *Fault     `json:"error,omitempty"`

	lastTry time.Time
}

// Values of Set.Here.
const (
	HereLive     = "live"
	HereArchived = "archived"
	HereNone     = "none"
)

// Status reads the state of the backups of this machine.
func (s *Service) Status(ctx context.Context) (Status, error) {
	sets, err := s.sets(ctx)
	if err != nil {
		return Status{}, err
	}
	savedAt, err := s.keySavedAt()
	if err != nil {
		return Status{}, err
	}
	out := Status{
		Enabled: s.enabled(), Linked: s.opts.Cloud.DeviceID() != "", Allowed: s.opts.Entitled(),
		Key: KeyState{Present: s.key.HasBackupKey(), SavedAt: savedAt, AlsoOn: []string{}}, Sets: sets,
	}
	s.mu.Lock()
	if s.cur != nil {
		op := s.cur.snapshot()
		out.Op = &op
	}
	s.mu.Unlock()
	if out.Last, err = s.last(ctx, sets); err != nil {
		return Status{}, err
	}
	if out.Linked {
		account := s.accountSets(ctx)
		out.AccountHasBackups = len(account.Sets) > 0
		out.Key.AlsoOn = s.otherMachines(account)
		if out.Usage, err = s.room(ctx, account.Usage); err != nil {
			return Status{}, err
		}
	}
	ready := out.Enabled && out.Linked && out.Allowed
	out.State = out.state(ready)
	if ready {
		next, err := s.next(ctx, sets)
		if err != nil {
			return Status{}, err
		}
		out.NextAt = &next
	}
	return out, nil
}

// Patch is the body of PATCH /v1/backups.
type Patch struct {
	Enabled *bool           `json:"enabled,omitempty"`
	Sets    map[string]bool `json:"sets,omitempty"`
}

// Set turns the backup, or single sets, on or off.
func (s *Service) Set(ctx context.Context, p Patch) (Status, error) {
	if p.Enabled != nil && *p.Enabled {
		if err := s.keyReady(); err != nil {
			return Status{}, err
		}
	}
	sets, err := s.sets(ctx)
	if err != nil {
		return Status{}, err
	}
	for id := range p.Sets {
		if !slices.ContainsFunc(sets, func(x Set) bool { return x.Set == id }) {
			return Status{}, fmt.Errorf("backup set %s: %w", id, sql.ErrNoRows)
		}
	}
	for id, on := range p.Sets {
		if err := s.write(ctx, id, func(tx *sql.Tx) error {
			_, err := tx.Exec(`INSERT INTO backup_sets (set_id, kind, on_, updated_at) VALUES (?, ?, ?, ?)
				ON CONFLICT(set_id) DO UPDATE SET on_ = excluded.on_, updated_at = excluded.updated_at`, id, kindOf(id), on, s.stamp())
			return err
		}); err != nil {
			return Status{}, err
		}
	}
	if p.Enabled != nil {
		cfg, err := config.Load()
		if err != nil {
			return Status{}, err
		}
		cfg.Backup.Enabled = p.Enabled
		if err := cfg.Save(); err != nil {
			return Status{}, err
		}
		if _, err := s.st.Append(ctx, store.BusEvent{Topic: "config.updated", Action: "updated"}); err != nil {
			return Status{}, err
		}
		s.changed(ctx, "")
	}
	return s.Status(ctx)
}

// Storage is the reply of GET /v1/backups/storage.
type Storage struct {
	Bytes      int64      `json:"bytes"`
	QuotaBytes int64      `json:"quota_bytes"`
	MeasuredAt *time.Time `json:"measured_at,omitempty"`
	Folders    []Folder   `json:"folders"`
	Rest       Rest       `json:"rest"`
}

// Folder is one folder of a workspace, at most 3 levels deep. Out tells that
// the user leaves it out; its sizes are then of the last backup that had it.
type Folder struct {
	WorkspaceID string `json:"workspace_id"`
	Workspace   string `json:"workspace"`
	Path        string `json:"path"`
	Bytes       int64  `json:"bytes"`
	DiskBytes   int64  `json:"disk_bytes"`
	Files       int    `json:"files"`
	Out         bool   `json:"out"`
}

// Rest is what no folder holds: the files at the top of the workspaces, the
// history, the files that Trebi keeps for the workspaces, and the set of
// this machine.
type Rest struct {
	FilesBytes   int64 `json:"files_bytes"`
	HistoryBytes int64 `json:"history_bytes"`
	OtherBytes   int64 `json:"other_bytes"`
	SharedBytes  int64 `json:"shared_bytes"`
}

// Storage tells what uses the room.
func (s *Service) Storage(ctx context.Context) (Storage, error) {
	out := Storage{Folders: []Folder{}}
	if s.opts.Cloud.DeviceID() != "" {
		usage := s.accountSets(ctx).Usage
		out.Bytes, out.QuotaBytes = usage.Bytes, usage.QuotaBytes
	}
	sets, err := s.sets(ctx)
	if err != nil {
		return out, err
	}
	sizes, err := s.sizes(ctx)
	if err != nil {
		return out, err
	}
	for _, set := range sets {
		left, err := s.leftOut(ctx, set.Set)
		if err != nil {
			return out, err
		}
		out.add(set, sizes[set.Set], left)
	}
	slices.SortFunc(out.Folders, func(a, b Folder) int {
		return cmp.Or(cmp.Compare(b.Bytes, a.Bytes), cmp.Compare(a.Workspace, b.Workspace), cmp.Compare(a.Path, b.Path))
	})
	return out, nil
}

// LeaveOut takes a path of a workspace out of the next backups, or puts it back.
func (s *Service) LeaveOut(ctx context.Context, wsID, rel string, out bool) error {
	clean := path.Clean(strings.TrimSpace(rel))
	if rel = strings.TrimSpace(rel); rel == "" || clean == "." || strings.HasPrefix(clean, "/") || clean == ".." || strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, ":") {
		return fmt.Errorf("%w: name a folder or a file in the workspace", ErrInvalid)
	}
	if _, err := s.ws.Get(ctx, wsID); err != nil {
		return err
	}
	return s.write(ctx, wsID, func(tx *sql.Tx) error {
		_, err := tx.Exec(`DELETE FROM backup_left_out WHERE workspace_id = ? AND path = ?`, wsID, clean)
		if err == nil && out {
			_, err = tx.Exec(`INSERT INTO backup_left_out (workspace_id, path) VALUES (?, ?)`, wsID, clean)
		}
		return err
	})
}

// AccountSets is the reply of GET /v1/backups/sets. KeyOK tells that this
// machine has the key of the account.
type AccountSets struct {
	KeyOK bool  `json:"key_ok"`
	Sets  []Set `json:"sets"`
}

// Sets reads all sets of the account from the cloud.
func (s *Service) Sets(ctx context.Context) (AccountSets, error) {
	out := AccountSets{Sets: []Set{}}
	account, err := s.opts.Cloud.BackupSets(ctx)
	if err != nil {
		return out, err
	}
	s.keepAccount(account)
	local, err := s.sets(ctx)
	if err != nil {
		return out, err
	}
	list, err := s.opts.Machines.List(ctx)
	if err != nil {
		return out, err
	}
	var codec *format.Codec
	if k, err := s.readKey(); err == nil && (account.KeyCheck == "" || account.KeyCheck == k.Check()) {
		out.KeyOK = true
		if codec, err = format.NewCodec(k); err != nil {
			return out, err
		}
	}
	for _, a := range account.Sets {
		set, err := s.accountSet(ctx, a, local, codec)
		if err != nil {
			return out, err
		}
		if i := slices.IndexFunc(list, func(m machines.Machine) bool { return m.DeviceID != nil && *m.DeviceID == a.Latest.DeviceID }); i >= 0 {
			set.MachineID = list[i].ID
		}
		out.Sets = append(out.Sets, set)
	}
	return out, nil
}

// Day is one backup of a set.
type Day struct {
	ID       string    `json:"id"`
	TakenAt  time.Time `json:"taken_at"`
	Day      string    `json:"day"`
	NewBytes int64     `json:"new_bytes"`
	Group    string    `json:"group"`
}

// Days reads the backups of a set, the newest first. One of the last 30 days
// has the group day, an older one the group month.
func (s *Service) Days(ctx context.Context, set string) ([]Day, error) {
	list, err := s.opts.Cloud.BackupSnapshots(ctx, set)
	if err != nil {
		return nil, err
	}
	out := make([]Day, 0, len(list))
	for _, b := range list {
		out = append(out, s.day(b))
	}
	return out, nil
}

// DeleteSet deletes all backups of a set in the cloud.
func (s *Service) DeleteSet(ctx context.Context, set string) error {
	return s.exclusive(func() error {
		if err := s.opts.Cloud.DeleteBackupSet(ctx, set); err != nil {
			return err
		}
		s.keepAccount(cloudlink.BackupSets{})
		return s.write(ctx, set, func(tx *sql.Tx) error { return forget(tx, set) })
	})
}

// Reset deletes all backups of the account, also those of other machines.
// Then a new recovery key can start.
func (s *Service) Reset(ctx context.Context) error {
	return s.exclusive(func() error {
		if err := s.opts.Cloud.DeleteBackups(ctx); err != nil {
			return err
		}
		clear(s.sent)
		s.keepAccount(cloudlink.BackupSets{})
		return s.write(ctx, "", func(tx *sql.Tx) error { return forget(tx, "") })
	})
}

// sets lists the sets of this machine: each live workspace by name, then the machine.
func (s *Service) sets(ctx context.Context) ([]Set, error) {
	list, err := s.ws.List(ctx)
	if err != nil {
		return nil, err
	}
	self, err := s.opts.Machines.Self(ctx)
	if err != nil {
		return nil, err
	}
	agents, jobs, err := s.counts(ctx)
	if err != nil {
		return nil, err
	}
	out := []Set{}
	for _, w := range list {
		if w.ArchivedAt == nil {
			out = append(out, Set{Set: w.ID, Kind: moves.KindWorkspace, Name: w.Name, Agents: agents[w.ID], Jobs: jobs[w.ID]})
		}
	}
	if id := s.opts.Cloud.DeviceID(); id != "" {
		out = append(out, Set{Set: machineSet + id, Kind: moves.KindMachine, Name: self.Name})
	}
	rows, err := s.setRows(ctx)
	if err != nil {
		return nil, err
	}
	for i := range out {
		set := &out[i]
		set.On, set.Here, set.Machine, set.MachineID, set.MachineOnline = true, HereLive, self.Name, self.ID, true
		if r, ok := rows[set.Set]; ok {
			set.On, set.Bytes, set.LastAt, set.Missed, set.Error, set.lastTry = r.On, r.Bytes, r.LastAt, r.Missed, r.Error, r.lastTry
		}
	}
	return out, nil
}

func (s *Service) accountSet(ctx context.Context, a cloudlink.BackupSet, local []Set, codec *format.Codec) (Set, error) {
	b := a.Latest
	set := Set{Set: a.Set, Kind: a.Kind, On: true, Here: HereNone}
	if i := slices.IndexFunc(local, func(x Set) bool { return x.Set == a.Set }); i >= 0 {
		set = local[i]
	} else if a.Kind == moves.KindWorkspace {
		w, err := s.ws.Get(ctx, a.Set)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return set, err
		}
		if err == nil && w.ArchivedAt != nil {
			set.Here = HereArchived
		}
	}
	if codec != nil {
		if l, err := codec.OpenLabel(b.Label); err == nil {
			set.Name, set.Agents, set.Jobs = l.Name, l.Agents, l.Jobs
		}
	}
	if set.Bytes == 0 {
		set.Bytes = b.StreamBytes
	}
	set.Machine, set.MachineID, set.MachineOnline, set.MachineLastSeen = b.DeviceName, b.DeviceID, b.DeviceOnline, b.DeviceLastSeen
	set.LastAt = &b.TakenAt
	return set, nil
}

// accountSets gives the sets and the room of the account. The answer of the
// cloud stays for a minute, because a page reads the status at each step of
// an operation. When the cloud does not answer, the old one stays.
func (s *Service) accountSets(ctx context.Context) cloudlink.BackupSets {
	s.accountMu.Lock()
	defer s.accountMu.Unlock()
	if s.accountAt.IsZero() || time.Since(s.accountAt) > time.Minute {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if a, err := s.opts.Cloud.BackupSets(ctx); err != nil {
			s.log.WarnContext(ctx, "backup.account", "err", err)
		} else {
			s.account = a
		}
		s.accountAt = time.Now()
	}
	return s.account
}

// keepAccount stores an answer of the cloud. An empty one asks the cloud again.
func (s *Service) keepAccount(a cloudlink.BackupSets) {
	s.accountMu.Lock()
	defer s.accountMu.Unlock()
	s.account, s.accountAt = a, time.Now()
	if a.Usage.QuotaBytes == 0 {
		s.accountAt = time.Time{}
	}
}

func (s *Service) room(ctx context.Context, u cloudlink.BackupUsage) (*Room, error) {
	sizes, err := s.sizes(ctx)
	if err != nil {
		return nil, err
	}
	out := &Room{Bytes: u.Bytes, QuotaBytes: u.QuotaBytes}
	for set, rows := range sizes {
		if kindOf(set) == moves.KindMachine {
			out.SharedBytes += rows[sizeFiles].bytes
			continue
		}
		out.FilesBytes += rows[sizeFiles].bytes + rows[sizeOther].bytes
		out.HistoryBytes += rows[sizeHistory].bytes
	}
	return out, nil
}

// last gives the newest good backup, and what its operation sent.
func (s *Service) last(ctx context.Context, sets []Set) (*Last, error) {
	var out *Last
	for _, set := range sets {
		if set.LastAt != nil && (out == nil || set.LastAt.After(out.At)) {
			out = &Last{At: *set.LastAt}
		}
	}
	if out == nil {
		return nil, nil
	}
	err := s.st.DB().QueryRowContext(ctx, `SELECT COALESCE(SUM(sent_bytes), 0) FROM backup_sets WHERE last_good_at >= COALESCE(
		(SELECT MAX(started_at) FROM backup_ops WHERE kind = ? AND started_at <= ?), '')`, KindBackup, stampOf(out.At)).Scan(&out.SentBytes)
	return out, err
}

// config reads the settings. With a file that does not open, the backup is off.
func (s *Service) config() *config.Config {
	cfg, err := config.Load()
	if err != nil {
		s.log.Warn("config load", "err", err)
		return &config.Config{}
	}
	return cfg
}

func (s *Service) enabled() bool {
	return s.config().Backup.On() && s.keyReady() == nil
}

// write runs fn with the bus event of a change in one transaction.
func (s *Service) write(ctx context.Context, set string, fn func(tx *sql.Tx) error) error {
	_, err := s.st.AppendEntity(ctx, fn, store.BusEvent{Topic: topicUpdated, Entity: "backup", EntityID: set, Action: "updated"})
	return err
}

func (s *Service) changed(ctx context.Context, set string) {
	if err := s.write(ctx, set, func(*sql.Tx) error { return nil }); err != nil {
		s.log.WarnContext(ctx, topicUpdated, "err", err)
	}
}

func (s *Service) stamp() string { return stampOf(s.opts.Now()) }

func stampOf(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// machineSet starts the id of the set of a machine.
const machineSet = "machine-"

func kindOf(set string) string {
	if strings.HasPrefix(set, machineSet) {
		return moves.KindMachine
	}
	return moves.KindWorkspace
}

// Kinds, states and phases of an operation.
const (
	KindBackup   = "backup"
	KindSaveFile = "save_file"
	KindRestore  = "restore"

	OpRunning  = "running"
	OpDone     = "done"
	OpFailed   = "failed"
	OpCanceled = "canceled"

	PhaseBackupFirst = "backup_first"
	PhasePack        = "pack"
	PhaseSend        = "send"
	PhaseGet         = "get"
	PhaseCheck       = "check"
	PhaseReplace     = "replace"
	PhaseDone        = "done"

	itemWaiting = "waiting"
)

// Op is one operation. Only one runs at a time.
type Op struct {
	ID         string     `json:"id"`
	Kind       string     `json:"kind"`
	State      string     `json:"state"`
	Phase      string     `json:"phase"`
	Set        string     `json:"set,omitempty"`
	DoneBytes  int64      `json:"done_bytes"`
	TotalBytes int64      `json:"total_bytes"`
	Items      []OpItem   `json:"items"`
	Error      *Fault     `json:"error,omitempty"`
	FileReady  bool       `json:"file_ready,omitempty"`
	StartedAt  time.Time  `json:"started_at"`
	EndedAt    *time.Time `json:"ended_at,omitempty"`
}

// OpItem is the state of one set in an operation.
type OpItem struct {
	Set   string `json:"set"`
	Name  string `json:"name"`
	State string `json:"state"`
	Error *Fault `json:"error,omitempty"`
}

func (o *Op) save(tx *sql.Tx) error {
	items, err := json.Marshal(o.Items)
	if err != nil {
		return err
	}
	var code, text, ended string
	if o.Error != nil {
		code, text = o.Error.Code, o.Error.Message
	}
	if o.EndedAt != nil {
		ended = stampOf(*o.EndedAt)
	}
	_, err = tx.Exec(`INSERT INTO backup_ops (id, kind, state, phase, set_id, items_json, done_bytes, total_bytes, error_code, error, started_at, ended_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET state = excluded.state, phase = excluded.phase, set_id = excluded.set_id, items_json = excluded.items_json,
			done_bytes = excluded.done_bytes, total_bytes = excluded.total_bytes, error_code = excluded.error_code, error = excluded.error, ended_at = excluded.ended_at`,
		o.ID, o.Kind, o.State, o.Phase, o.Set, string(items), o.DoneBytes, o.TotalBytes, code, text, stampOf(o.StartedAt), ended)
	return err
}

func (o *Op) load(ctx context.Context, db *sql.DB, id string) error {
	var items, code, text, started, ended string
	err := db.QueryRowContext(ctx, `SELECT id, kind, state, phase, set_id, items_json, done_bytes, total_bytes, error_code, error, started_at, ended_at
		FROM backup_ops WHERE id = ?`, id).
		Scan(&o.ID, &o.Kind, &o.State, &o.Phase, &o.Set, &items, &o.DoneBytes, &o.TotalBytes, &code, &text, &started, &ended)
	if err != nil {
		return err
	}
	if code != "" {
		o.Error = &Fault{Code: code, Message: text}
	}
	o.StartedAt = store.ParseTS(started)
	if ended != "" {
		t := store.ParseTS(ended)
		o.EndedAt = &t
	}
	return json.Unmarshal([]byte(items), &o.Items)
}

// otherMachines names the other machines of the account that have the key.
func (s *Service) otherMachines(account cloudlink.BackupSets) []string {
	out := []string{}
	for _, set := range account.Sets {
		if name := set.Latest.DeviceName; set.Latest.DeviceID != s.opts.Cloud.DeviceID() && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}

func (st Status) state(ready bool) string {
	switch {
	case !st.Enabled:
		return StateOff
	case st.Op != nil && st.Op.Kind == KindBackup:
		return StateRunning
	case !ready || slices.ContainsFunc(st.Sets, func(x Set) bool { return x.On && x.Error != nil }):
		return StateProblem
	}
	return StateIdle
}

// add counts the sizes of one set.
func (o *Storage) add(set Set, rows setSizes, left []string) {
	if set.LastAt != nil && (o.MeasuredAt == nil || set.LastAt.After(*o.MeasuredAt)) {
		o.MeasuredAt = set.LastAt
	}
	if set.Kind == moves.KindMachine {
		o.Rest.SharedBytes += rows[sizeFiles].bytes
		return
	}
	for _, p := range left {
		if _, ok := rows[p]; !ok {
			o.Folders = append(o.Folders, Folder{WorkspaceID: set.Set, Workspace: set.Name, Path: p, Out: true})
		}
	}
	o.Rest.FilesBytes += rows[sizeFiles].bytes
	o.Rest.HistoryBytes += rows[sizeHistory].bytes
	o.Rest.OtherBytes += rows[sizeOther].bytes
	for p, z := range rows {
		if p == sizeFiles || p == sizeHistory || p == sizeOther {
			continue
		}
		f := Folder{WorkspaceID: set.Set, Workspace: set.Name, Path: p, Bytes: z.bytes, DiskBytes: z.disk, Files: z.files, Out: isLeftOut(p, left)}
		if !strings.Contains(p, "/") && !f.Out {
			o.Rest.FilesBytes -= z.bytes
		}
		o.Folders = append(o.Folders, f)
	}
}
