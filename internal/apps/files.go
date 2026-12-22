package apps

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"path"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/oklog/ulid/v2"

	core "github.com/trebi-ai/trebi-artifacts"

	"github.com/trebi-ai/trebi/internal/apps/records"
	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/home"
)

// Files keeps the files and photos of the apps, in the data folder of each app.
type Files struct {
	apps *Service
	dbs  appDB
	now  func() time.Time
	log  *slog.Logger
}

// FileRef is one stored file. Path is relative to the data folder.
type FileRef struct {
	Path      string    `json:"path"`
	MIME      string    `json:"mime"`
	Size      int64     `json:"size"`
	SHA256    string    `json:"sha256"`
	Width     int       `json:"width,omitempty"`
	Height    int       `json:"height,omitempty"`
	Name      string    `json:"name,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	By        string    `json:"by"`
}

// PutFile is one upload. Name is the file name of the person, kept for the download only. A Length below 0 is not known.
type PutFile struct {
	Type, Field, Name string
	By                string
	Body              io.Reader
	Length            int64
}

// FileTypeError is a file whose real type the field does not take.
type FileTypeError struct {
	Found   string
	Allowed []string
}

// Errors of the files.
var (
	ErrFileTooLarge  = errors.New("the file is too large")
	ErrFileType      = errors.New("this field does not take this type of file")
	ErrImageTooLarge = errors.New("the photo has more than 40 megapixels")
	ErrFilesFull     = errors.New("this app has no space for more files. Remove records with files that you do not need")
)

const (
	filesFolder   = "files"
	thumbsFolder  = filesFolder + "/thumbs"
	maxPixels     = 40_000_000
	defaultFiles  = 2 << 30
	unnamedKeep   = 24 * time.Hour
	fileTimeStamp = "2006-01-02T15:04:05.000Z"
	heicHint      = "Send the photo as JPEG. On iPhone: Settings, Camera, Formats, Most Compatible"
)

var thumbSizes = []int{256, 1024} //nolint:gochecknoglobals // read-only

// NewFiles makes the files of the apps.
func NewFiles(apps *Service, dbs appDB) *Files {
	return &Files{apps: apps, dbs: dbs, now: time.Now, log: slog.Default().With("source", "apps")}
}

// Error says what the field takes.
func (e *FileTypeError) Error() string {
	if e.Found == "image/heic" {
		return heicHint
	}
	return fmt.Sprintf("this field does not take %s. It takes: %s", e.Found, strings.Join(e.Allowed, ", "))
}

// Is matches ErrFileType.
func (e *FileTypeError) Is(target error) bool { return target == ErrFileType }

// Actor names a caller of the files of a, by the rule of the records.
func (f *Files) Actor(ctx context.Context, a App, c Caller) (string, error) {
	return f.apps.actor(ctx, a, c)
}

// Put checks, cleans, and keeps one file. Errors: ErrFileTooLarge, ErrFileType, ErrImageTooLarge, ErrBadImage, ErrFilesFull, *artifacts.InvalidError, the file or SQL error.
func (f *Files) Put(ctx context.Context, a App, in PutFile) (FileRef, error) { //nolint:funlen,gocyclo // one upload, its checks in order
	fd, err := f.field(a, in.Type, in.Field)
	if err != nil {
		return FileRef{}, err
	}
	limit := fd.MaxBytes()
	if in.Length > limit {
		return FileRef{}, ErrFileTooLarge
	}
	if in.Length >= 0 {
		limit = in.Length // a body longer than it says is too large
	}
	head := make([]byte, 512)
	n, err := io.ReadFull(in.Body, head)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return FileRef{}, err
	}
	head = head[:n]
	name := path.Base(strings.ReplaceAll(in.Name, `\`, "/"))
	if name == "." || name == "/" {
		name = ""
	}
	mimeType, ext, err := sniff(fd, name, head)
	if err != nil {
		return FileRef{}, err
	}

	dir := home.AppDataDir(a.ArtifactID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return FileRef{}, err
	}
	// The service writes this folder: the root keeps a link inside it.
	root, err := os.OpenRoot(dir)
	if err != nil {
		return FileRef{}, err
	}
	defer root.Close()
	for _, d := range []string{path.Join(filesFolder, in.Type), thumbsFolder} {
		if err := root.MkdirAll(d, 0o700); err != nil {
			return FileRef{}, err
		}
	}
	var made []string
	kept := false
	defer func() {
		if !kept {
			for _, p := range made {
				_ = root.Remove(p) // gone after a rename
			}
		}
	}()
	id := strings.ToLower(ulid.Make().String())
	// A dot name: the app address never serves it.
	tmp := filesFolder + "/.tmp-" + id
	create := func(p string, src io.Reader) (int64, string, error) {
		out, err := root.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return 0, "", err
		}
		made = append(made, p)
		sum := sha256.New()
		size, err := io.Copy(io.MultiWriter(out, sum), src)
		return size, hex.EncodeToString(sum.Sum(nil)), errors.Join(err, out.Close())
	}
	ref := FileRef{Path: path.Join(filesFolder, in.Type, id+ext), MIME: mimeType, Name: name,
		CreatedAt: f.now().UTC().Truncate(time.Millisecond), By: in.By}
	ref.Size, ref.SHA256, err = create(tmp, io.LimitReader(io.MultiReader(bytes.NewReader(head), in.Body), limit+1))
	if err != nil {
		return FileRef{}, err
	}
	if ref.Size > limit {
		return FileRef{}, ErrFileTooLarge
	}
	switch {
	case strings.HasPrefix(mimeType, "image/"):
		src, err := root.Open(tmp)
		if err != nil {
			return FileRef{}, err
		}
		defer src.Close()
		var clean bytes.Buffer
		info, err := CleanImage(src, &clean, mimeType)
		if err != nil {
			return FileRef{}, err
		}
		if int64(info.Width)*int64(info.Height) > maxPixels {
			return FileRef{}, ErrImageTooLarge
		}
		thumbs, err := Thumbnails(bytes.NewReader(clean.Bytes()), info, thumbSizes)
		if err != nil {
			return FileRef{}, ErrBadImage
		}
		for size, data := range thumbs {
			if _, _, err := create(thumbPath(ref.Path, size), bytes.NewReader(data)); err != nil {
				return FileRef{}, err
			}
		}
		ref.Width, ref.Height = info.Width, info.Height
		if info.Orientation >= 5 {
			ref.Width, ref.Height = info.Height, info.Width
		}
		from := tmp
		tmp = from + "-clean"
		if ref.Size, ref.SHA256, err = create(tmp, &clean); err != nil {
			return FileRef{}, err
		}
		if err := root.Remove(from); err != nil {
			return FileRef{}, err
		}
	case strings.HasPrefix(mimeType, "text/") || mimeType == "application/json":
		if err := checkText(root, tmp); err != nil {
			return FileRef{}, &FileTypeError{Found: "a file that is not text", Allowed: fd.Accepts()}
		}
	}
	if err := root.Rename(tmp, ref.Path); err != nil {
		return FileRef{}, err
	}
	made = append(made, ref.Path)
	if err := f.insert(ctx, a, in, ref); err != nil {
		return FileRef{}, err
	}
	kept = true
	return ref, nil
}

// Open gives a stored file to who, or its thumbnail of size thumb: 0, 256, or 1024. A picture with no thumbnail of this size gives the file. The reference is that of the reply. Errors: artifacts.ErrNotFound, also for a file that who does not see, and *artifacts.InvalidError.
func (f *Files) Open(ctx context.Context, a App, p string, thumb int, who RecordActor) (*os.File, FileRef, error) { //nolint:gocyclo // the checks of one read, in order
	var ref FileRef
	if thumb != 0 && !slices.Contains(thumbSizes, thumb) {
		return nil, ref, invalidField("thumb", "must be 256 or 1024")
	}
	db, err := f.db(ctx, a)
	if err != nil || db == nil {
		return nil, ref, errors.Join(artifacts.ErrNotFound, err)
	}
	var at, typ, field string
	err = db.QueryRowContext(ctx, `SELECT type, field, path, mime, size, sha256, COALESCE(width,0), COALESCE(height,0), COALESCE(name,''), "by", created_at FROM _trebi_files WHERE path=?`, p).
		Scan(&typ, &field, &ref.Path, &ref.MIME, &ref.Size, &ref.SHA256, &ref.Width, &ref.Height, &ref.Name, &ref.By, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ref, artifacts.ErrNotFound
	}
	if err != nil {
		return nil, ref, err
	}
	ref.CreatedAt, _ = time.Parse(fileTimeStamp, at) // Put wrote it
	if f.apps != nil && f.apps.records != nil {
		sees, err := f.apps.records.seesFile(ctx, a, who, typ, field, ref.Path, ref.By)
		if err != nil || !sees {
			return nil, FileRef{}, cmp.Or(err, artifacts.ErrNotFound)
		}
	}
	root, err := os.OpenRoot(home.AppDataDir(a.ArtifactID))
	if err != nil {
		return nil, ref, artifacts.ErrNotFound
	}
	defer root.Close()
	if thumb != 0 && strings.HasPrefix(ref.MIME, "image/") {
		if file, err := root.Open(thumbPath(ref.Path, thumb)); err == nil {
			if info, err := file.Stat(); err == nil {
				ref.MIME, ref.Size = "image/jpeg", info.Size()
				return file, ref, nil
			}
			_ = file.Close()
		}
	}
	file, err := root.Open(ref.Path)
	if err != nil {
		return nil, ref, artifacts.ErrNotFound
	}
	return file, ref, nil
}

// Sweep removes each file that is older than 24 hours and that no table names: a person who sends a file and then cancels the form. It reads each column of the tables, so that a column of a newer version or of a service also keeps its files. Errors: the SQL error.
func (f *Files) Sweep(ctx context.Context, a App, now time.Time) (int, error) { //nolint:funlen,gocyclo // one pass over the data and the files
	db, err := f.db(ctx, a)
	if err != nil || db == nil {
		return 0, err
	}
	// The transaction takes the write lock, so no record takes a path during the sweep.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }() // no effect after the commit
	old, err := texts(ctx, tx, `SELECT path FROM _trebi_files WHERE created_at < ?`, now.Add(-unnamedKeep).UTC().Format(fileTimeStamp))
	if err != nil || len(old) == 0 {
		return 0, err
	}
	tables, err := texts(ctx, tx, `SELECT name FROM sqlite_master WHERE type='table' AND name!='_trebi_files' AND substr(name,1,7)!='sqlite_'`)
	if err != nil {
		return 0, err
	}
	quote := func(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }
	for _, t := range tables {
		cols, err := texts(ctx, tx, `SELECT name FROM pragma_table_info(?)`, t)
		if err != nil {
			return 0, err
		}
		for _, c := range cols {
			named, err := texts(ctx, tx, "SELECT "+quote(c)+" FROM "+quote(t)+" WHERE typeof("+quote(c)+")='text' AND substr("+quote(c)+",1,6)='files/'")
			if err != nil {
				return 0, err
			}
			old = slices.DeleteFunc(old, func(p string) bool { return slices.Contains(named, p) })
		}
	}
	for _, p := range old {
		if _, err := tx.ExecContext(ctx, `DELETE FROM _trebi_files WHERE path=?`, p); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	if len(old) == 0 {
		return 0, nil
	}
	root, err := os.OpenRoot(home.AppDataDir(a.ArtifactID))
	if err != nil {
		return 0, err
	}
	defer root.Close()
	for _, p := range old {
		for _, file := range []string{p, thumbPath(p, thumbSizes[0]), thumbPath(p, thumbSizes[1])} {
			if err := root.Remove(file); err != nil && !errors.Is(err, fs.ErrNotExist) {
				f.log.WarnContext(ctx, "app file remove", "artifact_id", a.ArtifactID, "err", err)
			}
		}
	}
	return len(old), nil
}

// SweepAll is Sweep for each app. It logs a failure of one app, and goes on.
func (f *Files) SweepAll(ctx context.Context, now time.Time) {
	for cursor, more := "", true; more; more = cursor != "" {
		list, next, err := f.apps.List(ctx, ListOpts{Cursor: cursor, Limit: maxListLimit})
		if err != nil {
			f.log.WarnContext(ctx, "app files sweep", "err", err)
			return
		}
		for _, a := range list {
			if n, err := f.Sweep(ctx, a, now); err != nil {
				f.log.WarnContext(ctx, "app files sweep", "artifact_id", a.ArtifactID, "err", err)
			} else if n > 0 {
				f.log.InfoContext(ctx, "app.files_swept", "artifact_id", a.ArtifactID, "files", n)
			}
		}
		cursor = next
	}
}

// ServeFile answers with a stored file and its headers. Only a picture and a PDF open in the page; the browser saves each other file.
func ServeFile(w http.ResponseWriter, r *http.Request, f *os.File, ref FileRef) {
	h := w.Header()
	h.Set("Content-Type", ref.MIME)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "private, max-age=31536000, immutable") // a path never changes
	h.Set("Content-Security-Policy", core.ContentCSP("", false, false))
	if !strings.HasPrefix(ref.MIME, "image/") && ref.MIME != "application/pdf" {
		name := ref.Name
		if name == "" {
			name = path.Base(ref.Path)
		}
		h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	}
	http.ServeContent(w, r, "", ref.CreatedAt, f)
}

// WriteFileError answers an error of the files.
func WriteFileError(w http.ResponseWriter, err error) {
	var invalid *artifacts.InvalidError
	var status int
	var code string
	var details map[string]any
	switch {
	case errors.Is(err, ErrFileTooLarge), errors.Is(err, ErrImageTooLarge):
		status, code = http.StatusRequestEntityTooLarge, "too_large"
	case errors.Is(err, ErrFileType):
		status, code = http.StatusUnsupportedMediaType, "unsupported_media_type"
	case errors.Is(err, ErrFilesFull):
		status, code = http.StatusInsufficientStorage, "files_full"
	case errors.Is(err, ErrBadImage):
		status, code = http.StatusUnprocessableEntity, "invalid"
	case errors.As(err, &invalid):
		status, code, details = http.StatusUnprocessableEntity, "invalid", map[string]any{"fields": invalid.Fields}
	case errors.Is(err, artifacts.ErrNotFound):
		status, code = http.StatusNotFound, "not_found"
	case errors.Is(err, ErrNotAllowed), errors.Is(err, artifacts.ErrNotAllowed):
		status, code = http.StatusForbidden, "not_allowed"
	default:
		records.WriteError(w, err) // the rate limit, a body over its cap, and the rest
		return
	}
	body := map[string]any{"code": code, "message": err.Error()}
	if details != nil {
		body["details"] = details
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": body}) // the client went away
}

// field gives the image or file field that takes an upload.
func (f *Files) field(a App, typ, name string) (records.Field, error) {
	rt, ok := a.Manifest.Records.Type(typ)
	if !ok {
		return records.Field{}, invalidField("type", "is not a record type of this app")
	}
	fd, ok := rt.Field(name)
	if !ok || (fd.Type != records.FieldImage && fd.Type != records.FieldFile) {
		return records.Field{}, invalidField("field", "is not an image or file field of "+typ)
	}
	return fd, nil
}

// insert adds the row of ref, when the files of the app stay below their limit.
func (f *Files) insert(ctx context.Context, a App, in PutFile, ref FileRef) error {
	db, err := f.dbs.Open(ctx, a.Manifest.recordsPath(a.ArtifactID))
	if err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx, records.FilesSchema); err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }() // no effect after the commit
	var used int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(size),0) FROM _trebi_files`).Scan(&used); err != nil {
		return err
	}
	most := a.Manifest.Data.FilesMax
	if most == 0 {
		most = defaultFiles
	}
	if used+ref.Size > most {
		return ErrFilesFull
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO _trebi_files (path, type, field, mime, size, sha256, width, height, name, "by", created_at) VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
		ref.Path, in.Type, in.Field, ref.MIME, ref.Size, ref.SHA256, ref.Width, ref.Height, ref.Name, ref.By, ref.CreatedAt.Format(fileTimeStamp)); err != nil {
		return err
	}
	return tx.Commit()
}

// db gives the database of the files of a. It is nil when the app has no file.
func (f *Files) db(ctx context.Context, a App) (*sql.DB, error) {
	p := a.Manifest.recordsPath(a.ArtifactID)
	if _, err := os.Stat(p); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	db, err := f.dbs.Open(ctx, p)
	if err != nil {
		return nil, err
	}
	var n int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE name='_trebi_files'`).Scan(&n); err != nil || n == 0 {
		return nil, err
	}
	return db, nil
}

func invalidField(field, message string) error {
	return &artifacts.InvalidError{Fields: []artifacts.FieldError{{Field: field, Message: message}}}
}

func texts(ctx context.Context, q querier, query string, args ...any) ([]string, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func thumbPath(p string, size int) string {
	return fmt.Sprintf("%s/%s-%d.jpg", thumbsFolder, strings.TrimSuffix(path.Base(p), path.Ext(p)), size)
}

// checkText fails on a file that is not valid UTF-8, or that holds a NUL.
func checkText(root *os.Root, p string) error {
	f, err := root.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	for r := bufio.NewReader(f); ; {
		c, size, err := r.ReadRune()
		switch {
		case errors.Is(err, io.EOF):
			return nil
		case err != nil:
			return err
		case c == 0 || (c == utf8.RuneError && size == 1):
			return ErrFileType
		}
	}
}

// sniff gives the MIME type and the extension of a file from its first bytes, when the field takes it. The name picks the kind of a text.
func sniff(fd records.Field, name string, head []byte) (string, string, error) { //nolint:funlen,gocyclo // one case for each file kind
	found, _, _ := strings.Cut(http.DetectContentType(head), ";")
	// The brand of an ISO media file names what the sniff does not know.
	if len(head) >= 12 && string(head[4:8]) == "ftyp" {
		switch string(head[8:12]) {
		case "heic", "heix", "hevc", "heim", "heis", "mif1", "msf1":
			found = "image/heic"
		case "qt  ":
			found = "video/quicktime"
		case "M4A ":
			found = "audio/mp4"
		}
	}
	kind, mimeType, ext := "", found, ""
	switch found {
	case "image/jpeg":
		kind, ext = "image", ".jpg"
	case "image/png":
		kind, ext = "image", ".png"
	case "image/webp":
		kind, ext = "image", ".webp"
	case "image/gif":
		kind, ext = "image", ".gif"
	case "application/pdf":
		kind, ext = "pdf", ".pdf"
	case "application/zip":
		kind, ext = "zip", ".zip"
	case "audio/mpeg":
		kind, ext = "audio", ".mp3"
	case "audio/wave":
		kind, ext = "audio", ".wav"
	case "audio/aiff":
		kind, ext = "audio", ".aif"
	case "audio/mp4":
		kind, ext = "audio", ".m4a"
	case "application/ogg":
		kind, ext = "audio", ".ogg"
	case "video/mp4":
		kind, ext = "video", ".mp4"
	case "video/webm":
		kind, ext = "video", ".webm"
	case "video/avi":
		kind, ext = "video", ".avi"
	case "video/quicktime":
		kind, ext = "video", ".mov"
	case "text/plain":
		// A script or a drawing reads as plain text.
		start := bytes.ToLower(bytes.TrimSpace(bytes.TrimPrefix(head, []byte("\xEF\xBB\xBF"))))
		if bytes.HasPrefix(start, []byte("#!")) || (bytes.HasPrefix(start, []byte("<")) && bytes.Contains(start, []byte("<svg"))) {
			break
		}
		switch ext = strings.ToLower(path.Ext(name)); ext {
		case ".txt":
			kind = "text"
		case ".md":
			kind, mimeType = "text", "text/markdown"
		case ".csv":
			kind, mimeType = "csv", "text/csv"
		case ".json":
			kind, mimeType = "json", "application/json"
		}
	}
	allowed := fd.Accepts()
	if !slices.Contains(allowed, kind) {
		return "", "", &FileTypeError{Found: found, Allowed: allowed}
	}
	return mimeType, ext, nil
}
