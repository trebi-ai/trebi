package backup

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/trebi-ai/trebi/internal/backup/format"
	"github.com/trebi-ai/trebi/internal/cloudlink"
	"github.com/trebi-ai/trebi/internal/moves"
)

// partShared is the part with each file that no agent has.
const partShared = "shared"

const (
	keepLists = 4   // file lists in memory
	filesPage = 500 // files in one answer
)

// DayDetail is one backup, and what changed since then.
type DayDetail struct {
	Day
	Parts   []Part  `json:"parts"`
	Compare Compare `json:"compare"`
}

// Part is an agent, or the shared files. FilesChanged counts the files that
// changed, came or went from that day to the newest backup.
type Part struct {
	Part         string `json:"part"`
	Name         string `json:"name"`
	FilesChanged *int   `json:"files_changed,omitempty"` // nil: this is the newest backup
}

// Compare tells what a restore of the workspace changes.
type Compare struct {
	RunsSince    int `json:"runs_since"`
	FilesChanged int `json:"files_changed"`
	RunningNow   int `json:"running_now"`
}

// Files is a page of the files of one part. Next is the after of the next page.
type Files struct {
	Files []File `json:"files"`
	Next  string `json:"next"`
}

// File is one file of a backup.
type File struct {
	Path       string    `json:"path"`
	Size       int64     `json:"size"`
	ModifiedAt time.Time `json:"modified_at"`
}

// fileList is the file list of a backup, by the id of the backup.
type fileList struct {
	id    string
	files []format.FileRecord
}

// partOf gives the part of an entry of a stream, and the path in the
// workspace that goes back with it: the folder of an agent, or an entry at the
// top. History of git has no part, because an old one removes commits.
func partOf(name string) (part, place string) {
	rel, ok := strings.CutPrefix(name, "workspace/")
	if !ok {
		return "", ""
	}
	top, rest, deep := strings.Cut(rel, "/")
	switch {
	case top == ".git":
		return "", ""
	case top != "agents":
		return partShared, top
	case !deep || rest == "":
		return "", ""
	}
	agent, _, folder := strings.Cut(rest, "/")
	if !folder {
		return partShared, path.Join(top, agent)
	}
	return agent, path.Join(top, agent)
}

// DayDetail reads one backup of a set. day is the id of a backup or a date.
func (s *Service) DayDetail(ctx context.Context, set, day string) (DayDetail, error) {
	out := DayDetail{Parts: []Part{}}
	list, err := s.opts.Cloud.BackupSnapshots(ctx, set)
	if err != nil {
		return out, err
	}
	b, err := findDay(list, set, day)
	if err != nil {
		return out, err
	}
	out.Day = s.day(b)
	files, err := s.filesOf(ctx, b, list[0])
	if err != nil {
		return out, err
	}
	changed := changes(files[0], files[1])
	seen := map[string]bool{}
	for _, f := range files[0] {
		part, _ := partOf(f.Name)
		if part == "" || seen[part] {
			continue
		}
		seen[part] = true
		p := Part{Part: part, Name: part}
		if b.ID != list[0].ID {
			n := changed[part]
			p.FilesChanged = &n
		}
		out.Parts = append(out.Parts, p)
	}
	// The agents by name, then the shared files.
	slices.SortFunc(out.Parts, func(a, b Part) int {
		if (a.Part == partShared) != (b.Part == partShared) {
			if a.Part == partShared {
				return 1
			}
			return -1
		}
		return strings.Compare(a.Part, b.Part)
	})
	for _, n := range changed {
		out.Compare.FilesChanged += n
	}
	if kindOf(set) == moves.KindMachine {
		return out, nil
	}
	if err := s.st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM runs WHERE workspace_id = ? AND started_at > ?`, set, stampOf(b.TakenAt)).Scan(&out.Compare.RunsSince); err != nil {
		return out, err
	}
	runs, chats, err := s.working(ctx, set)
	out.Compare.RunningNow = len(runs) + len(chats)
	return out, err
}

// Files reads a page of the files of one part, after the file with the path after.
func (s *Service) Files(ctx context.Context, set, day, part, after string) (Files, error) {
	out := Files{Files: []File{}}
	list, err := s.opts.Cloud.BackupSnapshots(ctx, set)
	if err != nil {
		return out, err
	}
	b, err := findDay(list, set, day)
	if err != nil {
		return out, err
	}
	files, err := s.filesOf(ctx, b)
	if err != nil {
		return out, err
	}
	past := after == ""
	for _, f := range files[0] {
		if p, _ := partOf(f.Name); p != part || strings.HasSuffix(f.Name, "/") {
			continue
		}
		rel := strings.TrimPrefix(f.Name, "workspace/")
		if !past {
			past = rel == after
			continue
		}
		if len(out.Files) == filesPage {
			out.Next = out.Files[filesPage-1].Path
			break
		}
		out.Files = append(out.Files, File{Path: rel, Size: f.Size, ModifiedAt: f.Mod})
	}
	if !past {
		return out, fmt.Errorf("%w: no file %s in this part", ErrInvalid, after)
	}
	return out, nil
}

// changes counts for each part the files that are not the same in two lists.
func changes(old, now []format.FileRecord) map[string]int {
	sums := make(map[string]string, len(old))
	for _, f := range old {
		sums[f.Name] = f.Hash
	}
	out := map[string]int{}
	count := func(name string) {
		if part, _ := partOf(name); part != "" && !strings.HasSuffix(name, "/") {
			out[part]++
		}
	}
	for _, f := range now {
		if sum, ok := sums[f.Name]; !ok || sum != f.Hash {
			count(f.Name)
		}
		delete(sums, f.Name)
	}
	for name := range sums {
		count(name)
	}
	return out
}

// filesOf gives the file list of each backup. The last lists stay in memory:
// a page asks for the parts of one day many times.
func (s *Service) filesOf(ctx context.Context, list ...cloudlink.BackupSnapshot) ([][]format.FileRecord, error) {
	s.listMu.Lock()
	defer s.listMu.Unlock()
	kept := func(id string) int {
		return slices.IndexFunc(s.lists, func(l fileList) bool { return l.id == id })
	}
	var codec *format.Codec
	var missing []cloudlink.BackupSnapshot
	for _, b := range list {
		if kept(b.ID) < 0 && !slices.ContainsFunc(missing, func(m cloudlink.BackupSnapshot) bool { return m.ID == b.ID }) {
			missing = append(missing, b)
		}
	}
	if len(missing) > 0 {
		key, err := s.readKey()
		if err != nil {
			return nil, err
		}
		if check := s.accountSets(ctx).KeyCheck; check != "" && check != key.Check() {
			return nil, ErrKeyMismatch
		}
		if codec, err = format.NewCodec(key); err != nil {
			return nil, err
		}
	}
	got := make([]fileList, len(missing))
	g, gctx := errgroup.WithContext(ctx)
	for i, b := range missing {
		g.Go(func() error {
			open, err := s.openCloud(gctx, codec, b)
			if err != nil {
				return err
			}
			got[i] = fileList{b.ID, open.files}
			return open.src.close()
		})
	}
	if err := g.Wait(); err != nil {
		return nil, restoreFault(err)
	}
	s.lists = append(s.lists, got...)
	out := make([][]format.FileRecord, len(list))
	for i, b := range list {
		out[i] = s.lists[kept(b.ID)].files
	}
	s.lists = slices.Clone(s.lists[max(len(s.lists)-keepLists, 0):])
	return out, nil
}

func (s *Service) day(b cloudlink.BackupSnapshot) Day {
	d := Day{ID: b.ID, TakenAt: b.TakenAt, Day: b.Day, NewBytes: b.NewBytes, Group: "day"}
	if b.Day < s.opts.Now().AddDate(0, 0, -30).Format(time.DateOnly) {
		d.Group = "month"
	}
	return d
}
