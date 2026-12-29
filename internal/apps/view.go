package apps

import (
	"bytes"
	"cmp"
	"context"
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
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/trebi-ai/trebi/internal/apps/records"
	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/home"
)

// Level says what an app has: a page, a page with tools, or a page with a service.
type Level string

// The levels of an app.
const (
	LevelPage    Level = "page"
	LevelTool    Level = "tool"
	LevelService Level = "service"
	LevelRecords Level = "records"
)

// Level is the level of the app: its service, else its tools, else its records, else its page.
func (m Manifest) Level() Level {
	switch {
	case m.Service != nil:
		return LevelService
	case len(m.Tools) > 0:
		return LevelTool
	case m.HasRecords():
		return LevelRecords
	}
	return LevelPage
}

// ServiceInfo is the service of an app: the fields of its description, and the live state of its process.
type ServiceInfo struct {
	Start     string     `json:"start"`
	IdleStop  string     `json:"idle_stop,omitempty"`
	Restart   string     `json:"restart"`
	Health    string     `json:"health,omitempty"`
	Port      int        `json:"port,omitempty"`
	StartedAt *time.Time `json:"started_at,omitempty"`
	Restarts  int        `json:"restarts"`
}

// AgentRef is one agent that uses an app.
type AgentRef struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Owner bool   `json:"owner"`
}

// View is an app as the pages and the tools read it: its artifact, its level, and the live state of its service. The service sets no address: the listener knows the address that bound.
type View struct {
	ID          string `json:"id"`
	Workspace   string `json:"workspace"`
	Name        string `json:"name"`
	Title       string `json:"title"`
	Description string `json:"description"`
	// Design is the look of the app that shows.
	Design Design `json:"design"`
	// Icon is the path of the icon file in the bundle of Version, such as web/icon.svg. It is empty when the description names none, or when the file is missing or above 64 KiB.
	Icon      string `json:"icon"`
	OwnerKind string `json:"owner_kind"`
	OwnerID   string `json:"owner_id"`
	OwnerName string `json:"owner_name"`
	Version   int    `json:"version"`
	Level     Level  `json:"level"`
	State     State  `json:"state"`
	Reason    Reason `json:"reason"`
	Access    Access `json:"access"`
	// OpenTo says who can open the app. It names only people who are in the workspace.
	OpenTo        OpenTo            `json:"open_to"`
	GuestPassword GuestPasswordView `json:"guest_password"`
	URL           string            `json:"url"`
	NetworkURL    string            `json:"network_url"`
	Runtime       string            `json:"runtime"`
	Tools         []Tool            `json:"tools"`
	Service       *ServiceInfo      `json:"service"`
	Skill         string            `json:"skill"`
	Agents        []AgentRef        `json:"agents"`
	InstallError  string            `json:"install_error"`
	// Approval is the approval of the app. It is nil when the service has no approvals.
	Approval *Approval `json:"approval,omitempty"`
	// Review is the newest security review of the files of Version, or null. The phone of a member gets null.
	Review *Review `json:"review"`
	// CloudReview says if Version can go to a cloud link now. It is null for an app with no page of its own, and on the phone of a member.
	CloudReview *CloudReview `json:"cloud_review"`
	// Installed is the version and revision that the install holds, such as 3.2. An open page loads again when it changes.
	Installed string    `json:"installed"`
	Revision  int64     `json:"revision"`
	UpdatedAt time.Time `json:"updated_at"`

	// Records is set for an app with record types.
	Records *RecordsView `json:"records,omitempty"`

	Schedules []ScheduleView `json:"schedules,omitempty"`
	// ProblemsOpen is the count of the open problems.
	ProblemsOpen int `json:"problems_open"`

	// Render is the render check of the newest version that had one.
	Render *RenderSummary `json:"render,omitempty"`

	// Chat is set for an app with a chat.
	Chat *ChatView `json:"chat,omitempty"`

	Reminders []ReminderView `json:"reminders,omitempty"`

	// PhonePath, ShortName, and IconURL are set for a phone only: the paths under its apps address.
	PhonePath string `json:"phone_path,omitempty"`
	ShortName string `json:"short_name,omitempty"`
	IconURL   string `json:"icon_url,omitempty"`
}

// GuestPasswordView says whether an app has a password for guests.
type GuestPasswordView struct {
	Set       bool   `json:"set"`
	ChangedAt string `json:"changed_at,omitempty"`
}

// SetPhoneLinks sets the fields of a phone.
func (v *View) SetPhoneLinks() {
	v.PhonePath, v.ShortName = appBase(v.Name), v.Design.ShortName
	v.IconURL = v.PhonePath + trebiFolder + string(IconApple)
}

// RenderSummary is the render check of one version, as a view carries it.
type RenderSummary struct {
	Version   int              `json:"version"`
	Status    CheckStatus      `json:"status"`
	Reason    string           `json:"reason,omitempty"`
	CheckedAt time.Time        `json:"checked_at"`
	Shots     []RenderShotLink `json:"shots"`
	Warnings  int              `json:"warnings"`
}

// RenderShotLink is one screenshot and its route.
type RenderShotLink struct {
	Size   string `json:"size"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	URL    string `json:"url"`
}

// ChatView is the chat of an app: what its description allows, the tokens of today, and the number of threads.
type ChatView struct {
	Options     []ChatOptionSpec `json:"options"`
	Agent       string           `json:"agent,omitempty"`
	Tools       ChatTools        `json:"tools"`
	Network     bool             `json:"network"`
	DailyTokens int              `json:"daily_tokens"`
	UsedToday   int64            `json:"used_today"`
	Threads     int              `json:"threads"`
}

// NetworkState is the state of the private network for the apps.
type NetworkState string

// The states of the private network for the apps.
const (
	// NetworkOn: the rule is in place and points at the listener.
	NetworkOn NetworkState = "on"
	// NetworkOff: the mode is off and no rule is on the node.
	NetworkOff NetworkState = "off"
	// NetworkFailed: the node does not agree with the mode, or the app address did not bind. Error says why.
	NetworkFailed NetworkState = "failed"
)

// NetworkView is the private network for the apps, as the pages read it. Address is the address of the apps on the network; it is "" unless the state is on.
type NetworkView struct {
	Mode    string       `json:"mode"`
	Listen  string       `json:"listen"`
	Address string       `json:"address"`
	State   NetworkState `json:"state"`
	Error   string       `json:"error,omitempty"`
	// ListenError is the error of the bind of the app address, or of its serve after the bind. It is set only when the address did not open.
	ListenError string `json:"listen_error,omitempty"`
	// UIOrigins are the origins of the Trebi UI that may show an app in a frame.
	UIOrigins []string `json:"ui_origins"`
}

// DataEntry is one entry of the data folder of an app.
type DataEntry struct {
	Path       string    `json:"path"`
	Dir        bool      `json:"dir"`
	SizeBytes  int64     `json:"size_bytes"`
	ModifiedAt time.Time `json:"modified_at"`
}

// Views lists the apps in the order of List, each with its artifact and its state. Errors: as List.
func (s *Service) Views(ctx context.Context, o ListOpts) ([]View, string, error) {
	rows, next, err := s.List(ctx, o)
	if err != nil {
		return nil, "", err
	}
	ids := make([]string, len(rows))
	for i, row := range rows {
		ids[i] = row.ArtifactID
	}
	sets, err := s.designSettings(ctx, s.st.DB(), ids...)
	if err != nil {
		return nil, "", err
	}
	out := make([]View, 0, len(rows))
	for _, row := range rows {
		a, err := s.artifact(ctx, row.ArtifactID)
		if err != nil {
			return nil, "", err
		}
		v, err := s.view(ctx, a, row, sets[row.ArtifactID])
		if err != nil {
			return nil, "", err
		}
		out = append(out, v)
	}
	return out, next, nil
}

// View gives one app. Errors: artifacts.ErrNotFound when the artifact has no apps row.
func (s *Service) View(ctx context.Context, id string) (View, error) {
	row, err := s.Get(ctx, id)
	if err != nil {
		return View{}, err
	}
	a, err := s.artifact(ctx, id)
	if err != nil {
		return View{}, err
	}
	sets, err := s.designSettings(ctx, s.st.DB(), id)
	if err != nil {
		return View{}, err
	}
	return s.view(ctx, a, row, sets[id])
}

// Start starts the service of an app as a person asks, and gives the view. Errors: ErrNoService, ErrNeedsApproval, ErrAppStopped, artifacts.ErrNotFound.
func (s *Service) Start(ctx context.Context, id string) (View, error) {
	return s.control(ctx, id, (*Supervisor).Start)
}

// Stop stops the service of an app as a person asks. The stop stays across a restart of the daemon. Errors: ErrNoService, artifacts.ErrNotFound.
func (s *Service) Stop(ctx context.Context, id string) (View, error) {
	return s.control(ctx, id, (*Supervisor).Stop)
}

// Restart stops the service of an app and starts it again. Errors: as Start.
func (s *Service) Restart(ctx context.Context, id string) (View, error) {
	return s.control(ctx, id, (*Supervisor).Restart)
}

// Logs gives the lines of the log of an app, and the cursor of the older lines. Errors: artifacts.ErrNotFound, artifacts.ErrBadCursor.
func (s *Service) Logs(ctx context.Context, id string, q LogQuery) ([]LogLine, string, error) {
	if _, err := s.Get(ctx, id); err != nil {
		return nil, "", err
	}
	return s.applog.Read(ctx, id, q)
}

// RestoreOpts changes a restore of a version. Force skips the check on the current data.
type RestoreOpts struct{ Force bool }

// RestoreCheckError is an old version that fails the check on a copy of the current data.
type RestoreCheckError struct{ Report CheckReport }

// Error names the step.
func (e *RestoreCheckError) Error() string {
	failed, _ := e.Report.Failed()
	return fmt.Sprintf("this version does not work with the data that the app has now: the %s step failed", failed.Step)
}

// Restore saves the files of version n as a new version of the app, with the note "Back to version n". The data folder does not change. Before the save, it checks the version on a copy of the data (*RestoreCheckError, unless o.Force) and takes a restore point. The save runs the hooks of any save: the stage, the row, and the activate. Errors: artifacts.ErrNotFound when the app or the version is not there; *artifacts.InvalidError on the field version when n is the newest version or is below 1; the errors of the save.
func (s *Service) Restore(ctx context.Context, id string, n int, origin artifacts.Origin, o RestoreOpts) (View, error) {
	row, err := s.Get(ctx, id)
	if err != nil {
		return View{}, err
	}
	a, err := s.artifact(ctx, id)
	if err != nil {
		return View{}, err
	}
	if n < 1 {
		return View{}, &artifacts.InvalidError{Fields: []artifacts.FieldError{{Field: "version", Message: "must be a number from 1"}}}
	}
	if n == a.LatestVersion {
		return View{}, &artifacts.InvalidError{Fields: []artifacts.FieldError{{Field: "version", Message: fmt.Sprintf("is the newest version; give a version below %d", n)}}}
	}
	files, err := s.versionFiles(ctx, id, n)
	if err != nil {
		return View{}, err
	}
	if !o.Force {
		if err := s.restoreCheck(ctx, row, files); err != nil {
			return View{}, err
		}
	}
	if s.points != nil {
		if _, err := s.points.Take(ctx, row, PointRestore); err != nil {
			return View{}, err
		}
	}
	latest := a.LatestVersion
	if _, err := s.files.Put(ctx, artifacts.PutOpts{Workspace: row.Workspace, ArtifactID: id, Mode: artifacts.SaveReplace,
		Files: files, Note: fmt.Sprintf("Back to version %d", n), Origin: origin, Base: &latest, NewVersion: true}); err != nil {
		return View{}, err
	}
	return s.View(ctx, id)
}

// restoreCheck installs the files of an old version in a temporary folder and checks them on a copy of the data of row. With no database or no checker, it checks nothing: the save has its own check.
func (s *Service) restoreCheck(ctx context.Context, row App, files []artifacts.FileInput) error {
	db := row.Manifest.recordsPath(row.ArtifactID)
	if fi, err := os.Stat(db); s.checker == nil || errors.Is(err, fs.ErrNotExist) || (err == nil && fi.IsDir()) {
		return nil
	} else if err != nil {
		return err
	}
	data := map[string][]byte{}
	for _, f := range files {
		data[f.Path] = f.Data
	}
	m, errs := ParseManifest(data[artifacts.ManifestPath])
	if len(errs) > 0 {
		return &artifacts.InvalidError{Fields: errs}
	}
	tmp := home.AppStagingDir(strings.ToLower(ulid.Make().String()))
	defer func() { _ = os.RemoveAll(tmp) }() // a temporary folder
	dir, seed := filepath.Join(tmp, "app"), filepath.Join(tmp, "data.db")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := records.Copy(ctx, db, seed); err != nil {
		return err
	}
	open := func(p string) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data[p])), nil }
	if err := unpack(dir, slices.Collect(maps.Keys(data)), open); err != nil {
		return err
	}
	if m.HasCode() {
		if out, err := s.install(ctx, dir); err != nil {
			return invalidInstall(s.failure(out, err))
		}
	}
	_, err := s.checker.Check(ctx, dir, row.Name, m, CheckRun{SeedDB: seed})
	var failed *CheckError
	if errors.As(err, &failed) {
		return &RestoreCheckError{Report: failed.Report}
	}
	return err
}

// Rename changes the name of an app: its address, its skill, and its tool
// command. It saves a new version with the files of the newest version and
// the name line of the skill changed. The approval and the access of the
// version before stay. Errors: artifacts.ErrNotFound; *artifacts.InvalidError
// on the field name for a bad name or the name of the app now;
// artifacts.ErrAppNameTaken; artifacts.ErrNameTaken; *artifacts.StaleError;
// *CheckError; artifacts.ErrNoBun.
func (s *Service) Rename(ctx context.Context, id, name string, origin artifacts.Origin) (View, error) {
	row, err := s.Get(ctx, id)
	if err != nil {
		return View{}, err
	}
	a, err := s.artifact(ctx, id)
	if err != nil {
		return View{}, err
	}
	old := a.Name
	if name == old {
		return View{}, &artifacts.InvalidError{Fields: []artifacts.FieldError{{Field: "name", Message: "is the name of the app now"}}}
	}
	files, err := s.versionFiles(ctx, id, row.Version)
	if err != nil {
		return View{}, err
	}
	p := row.Manifest.skillPath()
	for i := range files {
		if files[i].Path != p {
			continue
		}
		if data, ok := renameSkill(files[i].Data, old, name); ok {
			files[i].Data = data
		}
	}
	latest := row.Version
	if _, err := s.files.Put(ctx, artifacts.PutOpts{Workspace: row.Workspace, ArtifactID: id, Mode: artifacts.SaveReplace,
		Files: files, Rename: name, Note: fmt.Sprintf("Renamed from %s to %s", old, name), Origin: origin, Base: &latest, NewVersion: true}); err != nil {
		return View{}, err
	}
	return s.View(ctx, id)
}

// Data opens a path of the data folder of an app, through the folder itself, so a link cannot leave it. A folder gives its entries of one level, by name. A file gives an open file; the caller closes it. Errors: artifacts.ErrNotFound when the app or the path is not there; *artifacts.InvalidError on the field path for a path that is not a clean relative path, or that the folder refuses.
func (s *Service) Data(ctx context.Context, id, rel string) ([]DataEntry, *os.File, error) {
	if _, err := s.Get(ctx, id); err != nil {
		return nil, nil, err
	}
	if rel != "" && !cleanPath(rel) {
		return nil, nil, &artifacts.InvalidError{Fields: []artifacts.FieldError{{Field: "path", Message: fmt.Sprintf("%q must be a clean relative path", rel)}}}
	}
	root, err := os.OpenRoot(home.AppDataDir(id))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, artifacts.ErrNotFound
	}
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()
	name := cmp.Or(rel, ".")
	f, err := root.Open(name)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return nil, nil, artifacts.ErrNotFound
	}
	if err != nil {
		// The folder refuses a link that leaves it. The error names the path.
		return nil, nil, &artifacts.InvalidError{Fields: []artifacts.FieldError{{Field: "path", Message: err.Error()}}}
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close() // the listing ends here; nothing is open after
		return nil, nil, err
	}
	if !fi.IsDir() {
		return nil, f, nil
	}
	defer f.Close()
	entries, err := f.ReadDir(-1)
	if err != nil {
		return nil, nil, err
	}
	out := make([]DataEntry, 0, len(entries))
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			return nil, nil, err
		}
		out = append(out, DataEntry{Path: path.Join(rel, e.Name()), Dir: e.IsDir(), SizeBytes: info.Size(), ModifiedAt: info.ModTime()})
	}
	slices.SortFunc(out, func(a, b DataEntry) int { return strings.Compare(a.Path, b.Path) })
	return out, nil, nil
}

// control calls one control of the supervisor on the service of an app, then gives the view. With no supervisor, no service runs.
func (s *Service) control(ctx context.Context, id string, call func(*Supervisor, context.Context, string) error) (View, error) {
	if _, err := s.Get(ctx, id); err != nil {
		return View{}, err
	}
	if s.sup == nil {
		return View{}, ErrNoService
	}
	if err := call(s.sup, ctx, id); err != nil {
		return View{}, err
	}
	return s.View(ctx, id)
}

// view maps an app and its artifact to the view. A nil supervisor gives ready for an app with no service, and stopped for an app with a service. Errors: store errors.
func (s *Service) view(ctx context.Context, a artifacts.Artifact, row App, set DesignSetting) (View, error) { //nolint:gocyclo // one branch for each part of the view
	m := row.Manifest
	v := View{ID: a.ID, Workspace: a.Workspace, Name: row.Name, Title: m.Title, Description: m.Description,
		OwnerKind: a.OwnerKind, OwnerID: a.OwnerID, Version: row.Version, Level: m.Level(), Access: m.Access,
		Tools: []Tool{}, InstallError: row.InstallError, Revision: row.Revision, UpdatedAt: row.UpdatedAt,
		Installed: fmt.Sprintf("%d.%d", row.InstalledVersion, row.InstalledRev), ProblemsOpen: s.insights.OpenCount(a.ID)}
	v.OpenTo = OpenTo{Everyone: row.OpenTo.Everyone, People: []string{}}
	if len(row.OpenTo.People) > 0 {
		people, err := s.viewers.peopleOf(ctx, row)
		if err != nil {
			return View{}, err
		}
		for _, name := range row.OpenTo.People {
			if p, ok := people.Lookup(name); ok {
				v.OpenTo.People = append(v.OpenTo.People, p.Name)
			}
		}
	}
	v.GuestPassword = row.guestView()
	var stored storedRender
	if json.Unmarshal([]byte(row.renderJSON), &stored) == nil {
		sum := RenderSummary{Version: stored.Version, Status: stored.Status, Reason: stored.Reason, CheckedAt: stored.CheckedAt,
			Shots: []RenderShotLink{}, Warnings: len(stored.Warnings)}
		for _, x := range stored.Shots {
			sum.Shots = append(sum.Shots, RenderShotLink{Size: x.Size, Width: x.Width, Height: x.Height,
				URL: fmt.Sprintf("/v1/apps/%s/renders/%d/%s", a.ID, stored.Version, x.File)})
		}
		v.Render = &sum
	}
	var err error
	if v.Design, _, err = s.design(ctx, row, set); err != nil {
		return View{}, err
	}
	if tools := m.Tools; len(tools) > 0 {
		v.Tools = slices.Clone(tools)
	}
	if m.Runtime.Bun != nil {
		v.Runtime = s.bun.Label()
	}
	st := Status{State: StateReady}
	if m.Service != nil {
		st.State = StateStopped
	}
	if s.sup != nil {
		st = s.sup.Status(a.ID)
	}
	v.State, v.Reason = st.State, st.Reason
	if svc := m.Service; svc != nil {
		v.Service = &ServiceInfo{Start: string(svc.Start), Restart: string(svc.Restart), Health: svc.Health,
			Port: st.Port, StartedAt: st.StartedAt, Restarts: st.Restarts}
		if svc.IdleStop != 0 {
			v.Service.IdleStop = time.Duration(svc.IdleStop).String()
		}
	}
	v.OwnerName = s.ownerName(ctx, a.OwnerID)
	if v.Agents, err = s.agentsOf(ctx, a); err != nil {
		return View{}, err
	}
	files, err := s.files.Files(ctx, a.ID, row.Version)
	if err != nil {
		s.log.WarnContext(ctx, "app version files", "artifact_id", a.ID, "err", err)
	} else {
		v.Skill, v.Icon = m.skillIn(files), m.iconIn(files)
		if s.reviews != nil {
			if v.Review, err = s.reviews.Latest(ctx, a.ID, artifacts.FilesSum(files)); err != nil {
				return View{}, err
			}
			if m.Entry != "" {
				if v.CloudReview, err = s.reviews.cloud(ctx, a.ID, row.Version, files); err != nil {
					return View{}, err
				}
			}
		}
	}
	if s.approvals != nil {
		ap, err := s.approvals.Get(ctx, a.ID)
		if err != nil {
			return View{}, err
		}
		v.Approval = &ap
	}
	if s.records != nil && m.HasRecords() {
		v.Records = s.records.view(ctx, row)
	}
	if spec := m.Capabilities.Chat; spec != nil && s.chats != nil {
		if v.Chat, err = s.chats.view(ctx, a.ID, *spec); err != nil {
			return View{}, err
		}
	}
	if s.reminders != nil {
		if v.Reminders, err = s.reminders.view(ctx, row, records.Reader{}); err != nil {
			return View{}, err
		}
	}
	if v.Schedules, err = s.scheduleViews(ctx, row); err != nil {
		return View{}, err
	}
	return v, nil
}

// ownerName is the name of the job or the agent that owns an artifact. An owner that is gone gives "".
func (s *Service) ownerName(ctx context.Context, id string) string {
	if id == "" {
		return ""
	}
	var name string
	if err := s.st.DB().QueryRowContext(ctx, `SELECT name FROM job_index WHERE id=?`, id).Scan(&name); err != nil && !errors.Is(err, sql.ErrNoRows) {
		s.log.WarnContext(ctx, "app owner name", "owner_id", id, "err", err)
		return ""
	}
	return name
}

// skillFolder is the skill folder of the manifest when the bundle of version n holds its SKILL.md, else "".
func (s *Service) skillFolder(ctx context.Context, id string, n int, m Manifest) string {
	files, err := s.files.Files(ctx, id, n)
	if err != nil {
		s.log.WarnContext(ctx, "app skill folder", "artifact_id", id, "err", err)
		return ""
	}
	return m.skillIn(files)
}

// artifact reads the artifact of an app. Errors: artifacts.ErrNotFound.
func (s *Service) artifact(ctx context.Context, id string) (artifacts.Artifact, error) {
	if s.files == nil {
		return artifacts.Artifact{}, fmt.Errorf("app %s: the service reads no artifacts", id)
	}
	return s.files.Get(ctx, id)
}

// versionFiles reads each file of version n of an artifact into memory. A restore saves them again.
func (s *Service) versionFiles(ctx context.Context, id string, n int) ([]artifacts.FileInput, error) {
	files, err := s.files.Files(ctx, id, n)
	if err != nil {
		return nil, err
	}
	out := make([]artifacts.FileInput, 0, len(files))
	for _, f := range files {
		rc, _, err := s.files.OpenFile(ctx, id, n, f.Path)
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(rc)
		if err = errors.Join(err, rc.Close()); err != nil {
			return nil, fmt.Errorf("read %s of version %d: %w", f.Path, n, err)
		}
		out = append(out, artifacts.FileInput{Path: f.Path, Data: data})
	}
	return out, nil
}
