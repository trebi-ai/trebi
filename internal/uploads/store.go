// Package uploads owns the files of messages: the files that a person adds in
// the app, and the files of channel messages. The bytes are on disk under
// home.UploadsDir, with one row per file in SQLite. A row with an event_id is a
// channel item.
package uploads

import (
	"bufio"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/oklog/ulid/v2"
	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/store"
)

var (
	ErrNotFound = errors.New("upload not found")
	ErrTooLarge = errors.New("upload is too large")
)

// wireMaxImage is the largest image that goes to a harness as an image. A larger one goes as a file path.
const wireMaxImage = 10 << 20

// maxName is the largest name of an upload in bytes.
const maxName = 200

// Keep is how long an upload that no message used stays.
const Keep = 30 * 24 * time.Hour

// IDPrefix starts every upload id.
const IDPrefix = "upl_"

// The limits of the channel items. The oldest item goes first.
const (
	MediaMaxFile  = 50 << 20
	MediaMaxTotal = 1 << 30
)

// mediaUnused is how long an item whose event has no message stays.
const mediaUnused = 24 * time.Hour

// sweepAge keeps a file that a copy writes now.
const sweepAge = time.Hour

// The kinds of a file. An upload is an image or a file.
const (
	KindAudio = "audio"
	KindImage = "image"
	KindVideo = "video"
	KindFile  = "file"
)

// The states of a channel item with no file.
const (
	StateTooLarge = "too_large"
	StateMissing  = "missing"
	StateRemoved  = "removed"
)

// Media is the wire form of one file of a message. An empty State means that
// the file is there.
type Media struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	Mime       string `json:"mime"`
	Size       int64  `json:"size,omitempty"`
	DurationMS int64  `json:"duration_ms,omitempty"`
	State      string `json:"state,omitempty"`
}

// MediaFile is one file to copy. An empty Path needs a State.
type MediaFile struct {
	Name, Mime, Path  string
	DurationMS        int64
	Transcript, State string
}

// extByMIME is the image types that each app draws, and their file extensions.
var extByMIME = map[string]string{ //nolint:gochecknoglobals // static allowlist, never mutated
	"image/png":  ".png",
	"image/jpeg": ".jpg",
	"image/gif":  ".gif",
	"image/webp": ".webp",
}

// Upload is one stored file of a person.
type Upload struct {
	ID          string    `json:"id"`
	WorkspaceID string    `json:"workspace_id"`
	Name        string    `json:"name"`
	Kind        string    `json:"kind"` // image|file
	MIME        string    `json:"mime"`
	Size        int64     `json:"size"`
	SHA256      string    `json:"sha256"`
	CreatedAt   time.Time `json:"created_at"`
}

// Attachment is one upload that a message carries: its id, its name, its
// type, its size, and its file.
type Attachment struct {
	ID, Name, MIME, Path string
	Size                 int64
}

func (a Attachment) image() bool { return extByMIME[a.MIME] != "" }

// Attachments are the files of one message.
type Attachments []Attachment

// IDs lists the upload ids.
func (a Attachments) IDs() []string {
	out := make([]string, 0, len(a))
	for _, x := range a {
		out = append(out, x.ID)
	}
	return out
}

// Split gives the ids of the images, and the wire form of the other files.
func (a Attachments) Split() (images []string, files []Media) {
	for _, x := range a {
		if x.image() {
			images = append(images, x.ID)
			continue
		}
		files = append(files, Media{ID: x.ID, Kind: KindFile, Name: x.Name, Mime: x.MIME, Size: x.Size})
	}
	return images, files
}

// Wire is the images that go to a harness as images.
func (a Attachments) Wire() []agentwire.Attachment {
	var out []agentwire.Attachment
	for _, x := range a {
		if x.image() && x.Size <= wireMaxImage {
			out = append(out, agentwire.Attachment{MIME: x.MIME, Path: x.Path})
		}
	}
	return out
}

// Files is the items that Wire leaves out.
func (a Attachments) Files() Attachments {
	var out Attachments
	for _, x := range a {
		if !x.image() || x.Size > wireMaxImage {
			out = append(out, x)
		}
	}
	return out
}

// Inline is the text form: the text, then one line per item with its path,
// so the agent can read the file.
func (a Attachments) Inline(text string) string {
	if len(a) == 0 {
		return text
	}
	lines := []string{strings.TrimRight(text, "\n")}
	if lines[0] == "" {
		lines = lines[:0]
	}
	for _, x := range a {
		if x.image() {
			lines = append(lines, "[Image: "+x.Path+"]")
		} else {
			lines = append(lines, "[File: "+x.Name+", "+x.Path+"]")
		}
	}
	return strings.Join(lines, "\n")
}

// Store keeps the upload rows and files.
type Store struct {
	st  *store.Store
	dir string
	max int64
	log *slog.Logger
}

// NewStore builds the store over dir. maxBytes <= 0 is the default of the config.
func NewStore(st *store.Store, dir string, maxBytes int64) *Store {
	if maxBytes <= 0 {
		maxBytes = config.DefaultUploadsMaxBytes
	}
	return &Store{st: st, dir: dir, max: maxBytes, log: slog.Default().With("source", "uploads")}
}

// MaxBytes is the size limit of one upload.
func (s *Store) MaxBytes() int64 { return s.max }

// Put stores the file in r for workspace ws. The type comes from the bytes,
// not from the client.
func (s *Store) Put(ctx context.Context, ws, name string, r io.Reader) (Upload, error) {
	br := bufio.NewReaderSize(r, 512)
	head, err := br.Peek(512)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, bufio.ErrBufferFull) {
		return Upload{}, err
	}
	u := Upload{
		ID: IDPrefix + ulid.Make().String(), WorkspaceID: ws, Name: cleanName(name),
		MIME: baseMIME(http.DetectContentType(head)), CreatedAt: time.Now().UTC(),
	}
	u.Kind = uploadKind(u.MIME)
	dir := filepath.Join(s.dir, ws)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Upload{}, err
	}
	dst := s.Path(u)
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return Upload{}, err
	}
	h := sha256.New()
	u.Size, err = io.Copy(io.MultiWriter(f, h), io.LimitReader(br, s.max+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && u.Size > s.max {
		err = ErrTooLarge
	}
	if err != nil {
		_ = os.Remove(dst) // the write failed; the row is not written
		return Upload{}, err
	}
	u.SHA256 = hex.EncodeToString(h.Sum(nil))
	if _, err := s.st.DB().ExecContext(ctx, `INSERT INTO uploads (id, workspace_id, name, kind, mime, size, sha256, created_at)
		VALUES (?,?,?,?,?,?,?,?)`, u.ID, ws, u.Name, u.Kind, u.MIME, u.Size, u.SHA256, u.CreatedAt.Format(time.RFC3339Nano)); err != nil {
		_ = os.Remove(dst) // no row points at it
		return Upload{}, fmt.Errorf("save upload: %w", err)
	}
	return u, nil
}

// Get reads one upload of workspace ws.
func (s *Store) Get(ctx context.Context, ws, id string) (Upload, error) {
	u := Upload{ID: id, WorkspaceID: ws}
	var created string
	err := s.st.DB().QueryRowContext(ctx, `SELECT name, mime, size, sha256, created_at FROM uploads
		WHERE id = ? AND workspace_id = ? AND event_id = ''`, id, ws).Scan(&u.Name, &u.MIME, &u.Size, &u.SHA256, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return Upload{}, fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	if err != nil {
		return Upload{}, err
	}
	u.Kind = uploadKind(u.MIME)                            // an old row has no kind
	u.CreatedAt, _ = time.Parse(time.RFC3339Nano, created) // the store writes this format
	return u, nil
}

// Open returns the bytes of one upload of workspace ws.
func (s *Store) Open(ctx context.Context, ws, id string) (*os.File, Upload, error) {
	u, err := s.Get(ctx, ws, id)
	if err != nil {
		return nil, Upload{}, err
	}
	f, err := os.Open(s.Path(u))
	if errors.Is(err, os.ErrNotExist) {
		return nil, Upload{}, fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	return f, u, err
}

// Path is the file of one upload. The name gives only the extension.
func (s *Store) Path(u Upload) string {
	ext := extByMIME[u.MIME]
	if ext == "" {
		ext = fileExt(u.Name)
	}
	return filepath.Join(s.dir, u.WorkspaceID, u.ID+ext)
}

// Attach resolves the uploads that one message carries and marks them used,
// so the prune keeps them. Each id must belong to workspace ws.
func (s *Store) Attach(ctx context.Context, ws string, ids []string) (Attachments, error) {
	out := make(Attachments, 0, len(ids))
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, id := range ids {
		u, err := s.Get(ctx, ws, strings.TrimSpace(id))
		if err != nil {
			return nil, err
		}
		if _, err := s.st.DB().ExecContext(ctx, `UPDATE uploads SET attached_at = ? WHERE id = ? AND attached_at IS NULL`,
			now, u.ID); err != nil {
			return nil, err
		}
		out = append(out, Attachment{ID: u.ID, Name: u.Name, MIME: u.MIME, Path: s.Path(u), Size: u.Size})
	}
	return out, nil
}

// ByID gives the uploads of the ids that have a row, for the answers with a message.
func (s *Store) ByID(ctx context.Context, ids ...string) (map[string]Attachment, error) {
	out := make(map[string]Attachment, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	rows, err := s.st.DB().QueryContext(ctx, `SELECT id, name, mime, size FROM uploads
		WHERE event_id = '' AND id IN (?`+strings.Repeat(",?", len(args)-1)+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var a Attachment
		if err := rows.Scan(&a.ID, &a.Name, &a.MIME, &a.Size); err != nil {
			return nil, err
		}
		out[a.ID] = a
	}
	return out, rows.Err()
}

// PutMedia copies the files of one channel event and writes all rows in one
// transaction. A second call for the same event gives the stored rows. When
// ctx ends, it removes its copies and writes no row.
func (s *Store) PutMedia(ctx context.Context, ws, eventID string, files []MediaFile) (out []Media, err error) {
	if stored, err := s.MediaOf(ctx, eventID); err != nil || len(stored[eventID]) > 0 {
		return stored[eventID], err
	}
	dir := filepath.Join(s.dir, ws)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	var copies []string
	written := false
	defer func() {
		if !written {
			for _, f := range copies {
				_ = os.Remove(f) // no row points at it
			}
		}
	}()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	rows := make([][]any, 0, len(files))
	for i, f := range files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		m := Media{ID: IDPrefix + ulid.Make().String(), Name: filepath.Base(f.Name), Mime: baseMIME(f.Mime), DurationMS: f.DurationMS, State: f.State}
		m.Kind = mediaKind(m.Mime)
		var digest string
		if m.State == "" {
			dst := filepath.Join(dir, m.ID)
			copies = append(copies, dst)
			if m.Size, digest, m.State, err = copyMedia(f.Path, dst); err != nil {
				return nil, fmt.Errorf("copy file of event %s: %w", eventID, err)
			}
		}
		out = append(out, m)
		rows = append(rows, []any{m.ID, ws, m.Mime, m.Size, digest, now, eventID, i, m.Kind, m.Name, m.DurationMS, f.Transcript, m.State})
	}
	err = s.st.WithTx(ctx, func(tx *sql.Tx) error {
		for _, r := range rows {
			if _, err := tx.ExecContext(ctx, `INSERT INTO uploads (id, workspace_id, mime, size, sha256, created_at,
				event_id, position, kind, name, duration_ms, transcript, state) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`, r...); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		// Another call can win the unique index.
		if stored, serr := s.MediaOf(ctx, eventID); serr == nil && len(stored[eventID]) > 0 {
			return stored[eventID], nil
		}
		return nil, fmt.Errorf("save files of event %s: %w", eventID, err)
	}
	written = true
	return out, nil
}

// KindOf is the kind of a channel item with a media type.
func KindOf(mimeType string) string { return mediaKind(baseMIME(mimeType)) }

// copyMedia copies src to dst. A source that does not open gives StateMissing,
// and a file above MediaMaxFile gives StateTooLarge.
func copyMedia(src, dst string) (size int64, digest, state string, err error) {
	in, err := os.Open(src)
	if err != nil {
		return 0, "", StateMissing, nil //nolint:nilerr // the row records it
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return 0, "", StateMissing, nil //nolint:nilerr // the row records it
	}
	if info.Size() > MediaMaxFile {
		return info.Size(), "", StateTooLarge, nil
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, "", "", err
	}
	h := sha256.New()
	size, err = io.Copy(io.MultiWriter(out, h), in)
	if err := errors.Join(err, out.Close()); err != nil {
		return 0, "", "", err
	}
	return size, hex.EncodeToString(h.Sum(nil)), "", nil
}

// cleanName makes a name safe to show and to give to an agent: the last path
// element with no control character and no square bracket.
func cleanName(name string) string {
	name = strings.ToValidUTF8(name, "")
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	name = strings.TrimSpace(strings.Map(func(r rune) rune {
		switch {
		case unicode.In(r, unicode.Zs):
			return ' '
		case r == '[', r == ']', !unicode.IsPrint(r):
			return -1
		}
		return r
	}, name))
	if ext := fileExt(name); len(name) > maxName {
		name = strings.ToValidUTF8(name[:maxName-len(ext)], "") + ext
	}
	if strings.Trim(name, ".") == "" {
		return "file"
	}
	return name
}

// fileExt is the extension of a name when it is short and has only letters
// and digits.
func fileExt(name string) string {
	ext := strings.ToLower(filepath.Ext(name))
	if len(ext) < 2 || len(ext) > 11 || strings.Trim(ext[1:], "abcdefghijklmnopqrstuvwxyz0123456789") != "" {
		return ""
	}
	return ext
}

// uploadKind is the kind of an upload of a person.
func uploadKind(t string) string {
	if extByMIME[t] != "" {
		return KindImage
	}
	return KindFile
}

// baseMIME is the media type with no parameters.
func baseMIME(v string) string {
	t, _, err := mime.ParseMediaType(v)
	if err != nil {
		return "application/octet-stream"
	}
	return t
}

// mediaKind picks how the app shows a type. Only the picture types that each
// app draws are images.
func mediaKind(t string) string {
	switch {
	case extByMIME[t] != "":
		return KindImage
	case strings.HasPrefix(t, "audio/"):
		return KindAudio
	case strings.HasPrefix(t, "video/"):
		return KindVideo
	}
	return KindFile
}

// MediaOf gives the channel items of each event, in their order.
func (s *Store) MediaOf(ctx context.Context, eventIDs ...string) (map[string][]Media, error) {
	out := map[string][]Media{}
	args := make([]any, 0, len(eventIDs))
	for _, id := range eventIDs {
		if id != "" {
			args = append(args, id)
		}
	}
	if len(args) == 0 {
		return out, nil
	}
	rows, err := s.st.DB().QueryContext(ctx, `SELECT event_id, id, kind, name, mime, size, duration_ms, state FROM uploads
		WHERE event_id != '' AND event_id IN (?`+strings.Repeat(",?", len(args)-1)+`) ORDER BY event_id, position`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var event string
		var m Media
		if err := rows.Scan(&event, &m.ID, &m.Kind, &m.Name, &m.Mime, &m.Size, &m.DurationMS, &m.State); err != nil {
			return nil, err
		}
		out[event] = append(out[event], m)
	}
	return out, rows.Err()
}

// OpenMedia returns the bytes of one item of an event. ErrNotFound when the
// item is not of that event or has no file.
func (s *Store) OpenMedia(ctx context.Context, eventID, id string) (*os.File, Media, error) {
	m := Media{ID: id}
	var ws string
	err := s.st.DB().QueryRowContext(ctx, `SELECT workspace_id, kind, name, mime, size, duration_ms, state FROM uploads
		WHERE id = ? AND event_id = ? AND event_id != ''`, id, eventID).
		Scan(&ws, &m.Kind, &m.Name, &m.Mime, &m.Size, &m.DurationMS, &m.State)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && m.State != "") {
		return nil, Media{}, fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	if err != nil {
		return nil, Media{}, err
	}
	f, err := os.Open(filepath.Join(s.dir, ws, id))
	if errors.Is(err, os.ErrNotExist) {
		return nil, Media{}, fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	return f, m, err
}

// Prune removes the uploads older than Keep that no message used, and the
// channel items whose event has no message for a day. Then it removes the files
// of the oldest channel items until their total is at most MediaMaxTotal; those
// rows stay with StateRemoved. It returns the count of rows that it changed.
func (s *Store) Prune(ctx context.Context, now time.Time) (int, error) {
	stale, err := s.files(ctx, `SELECT id, workspace_id, name, mime, event_id, size FROM uploads
		WHERE (event_id = '' AND attached_at IS NULL AND created_at < ?) OR (event_id != '' AND created_at < ?
		AND event_id NOT IN (SELECT idempotency_key FROM conversation_messages WHERE idempotency_key IS NOT NULL))`,
		now.Add(-Keep).UTC().Format(time.RFC3339Nano), now.Add(-mediaUnused).UTC().Format(time.RFC3339Nano))
	if err != nil {
		return 0, err
	}
	n := 0
	for _, u := range stale {
		if s.removeFile(u.path) {
			if _, err := s.st.DB().ExecContext(ctx, `DELETE FROM uploads WHERE id = ?`, u.id); err != nil {
				return n, err
			}
			n++
		}
	}
	items, err := s.files(ctx, `SELECT id, workspace_id, name, mime, event_id, size FROM uploads
		WHERE event_id != '' AND state = '' ORDER BY created_at, id`)
	if err != nil {
		return n, err
	}
	var total int64
	for _, u := range items {
		total += u.size
	}
	for _, u := range items {
		if total <= MediaMaxTotal {
			break
		}
		if s.removeFile(u.path) {
			if _, err := s.st.DB().ExecContext(ctx, `UPDATE uploads SET state = ? WHERE id = ?`, StateRemoved, u.id); err != nil {
				return n, err
			}
			total -= u.size
			n++
		}
	}
	return n, nil
}

// Sweep deletes each file of the upload folder that has no row and is older
// than one hour. A stop in the middle of a copy leaves such a file.
func (s *Store) Sweep(ctx context.Context) error {
	paths, err := filepath.Glob(filepath.Join(s.dir, "*", IDPrefix+"*"))
	if err != nil {
		return err
	}
	for _, p := range paths {
		info, err := os.Stat(p)
		if err != nil || time.Since(info.ModTime()) < sweepAge {
			continue
		}
		id, _, _ := strings.Cut(filepath.Base(p), ".")
		var found bool
		if err := s.st.DB().QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM uploads WHERE id = ?)`, id).Scan(&found); err != nil {
			return err
		}
		if !found {
			s.removeFile(p)
		}
	}
	return nil
}

type storedFile struct {
	id, path string
	size     int64
}

// files reads the rows of a query of id, workspace_id, name, mime, event_id, size.
func (s *Store) files(ctx context.Context, query string, args ...any) ([]storedFile, error) {
	rows, err := s.st.DB().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []storedFile
	for rows.Next() {
		var u Upload
		var event string
		if err := rows.Scan(&u.ID, &u.WorkspaceID, &u.Name, &u.MIME, &event, &u.Size); err != nil {
			return nil, err
		}
		f := storedFile{id: u.ID, path: s.Path(u), size: u.Size}
		if event != "" {
			f.path = filepath.Join(s.dir, u.WorkspaceID, u.ID) // a channel item has no extension
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

func (s *Store) removeFile(path string) bool {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		s.log.Warn("upload prune", "path", path, "err", err)
		return false
	}
	return true
}
