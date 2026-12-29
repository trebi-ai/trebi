// Package streamlog holds the stream log of one started program: one JSON
// row for each line that it writes.
package streamlog

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Limits of the stream log.
const (
	sizeCap = 10 << 20 // the log rotates to one old file at this size
	// LineCap is the most bytes of one line; a longer line is cut.
	LineCap   = 64 << 10
	tailBytes = 2 << 20 // Tail reads at most this end part of the log
)

// Row is one line of the stream log.
type Row struct {
	T      string `json:"t"`
	Stream string `json:"stream"`
	Line   string `json:"line"`
}

// File is the stream log of one started program.
type File struct {
	path string
	size int64
}

// New returns the log at path.
func New(path string) File { return NewCapped(path, sizeCap) }

// NewCapped returns the log at path, which rotates at size bytes.
func NewCapped(path string, size int64) File { return File{path: path, size: size} }

// Append appends one row to the stream log. At its cap it moves the log to
// stream.jsonl.1 first. The caller serializes the calls.
func (f File) Append(at time.Time, stream, line string) error {
	return f.AppendAll(at, stream, []string{line})
}

// AppendAll is Append for many lines, with one write.
func (f File) AppendAll(at time.Time, stream string, lines []string) error {
	var b []byte
	for _, line := range lines {
		if len(line) > LineCap {
			line = line[:LineCap] + " [cut]"
		}
		row, err := json.Marshal(Row{T: at.UTC().Format(time.RFC3339Nano), Stream: stream, Line: line})
		if err != nil {
			return err
		}
		b = append(append(b, row...), '\n')
	}
	path := f.path
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if st, err := os.Stat(path); err == nil && st.Size()+int64(len(b)) > f.size {
		if err := os.Rename(path, path+".1"); err != nil {
			return err
		}
	}
	lf, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = lf.Write(b)
	return errors.Join(err, lf.Close())
}

// Open returns a reader of the stream log. The log can be absent.
func (f File) Open() *Reader { return &Reader{path: f.path} }

// Reader reads a stream log with one file handle. Tail gives the last
// lines, and then Next gives each line that the writer adds. It follows a
// rotation.
type Reader struct {
	path    string
	f       *os.File
	r       *bufio.Reader
	partial []byte
}

// Tail returns the last n whole lines from the end part of the log, and
// moves the reader to the end.
func (r *Reader) Tail(n int) ([]string, error) {
	if r.f != nil {
		return nil, errors.New("tail of a log that is open")
	}
	if ok, err := r.open(); !ok {
		return nil, err
	}
	st, err := r.f.Stat()
	if err != nil {
		return nil, err
	}
	start := max(0, st.Size()-tailBytes)
	buf := make([]byte, st.Size()-start)
	got, err := r.f.ReadAt(buf, start)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	buf = buf[:got]
	if _, err := r.f.Seek(start+int64(got), io.SeekStart); err != nil {
		return nil, err
	}
	if start > 0 {
		i := bytes.IndexByte(buf, '\n')
		buf = buf[i+1:] // a cut first line; i is -1 when there is no newline
	}
	end := bytes.LastIndexByte(buf, '\n')
	r.partial = append(r.partial[:0], buf[end+1:]...)
	if end < 0 {
		return nil, nil
	}
	lines := strings.Split(string(buf[:end]), "\n")
	return lines[max(0, len(lines)-n):], nil
}

// Next returns the whole lines that the writer added since the last call.
// After a rotation it reads the rest of the old file, then the new file.
func (r *Reader) Next() ([]string, error) {
	if r.f == nil {
		if ok, err := r.open(); !ok {
			return nil, err
		}
	}
	lines, err := r.read()
	if err != nil {
		return lines, err
	}
	cur, err := os.Stat(r.path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return lines, err
	}
	old, serr := r.f.Stat()
	if serr != nil {
		return lines, serr
	}
	if cur != nil && os.SameFile(cur, old) {
		return lines, nil
	}
	r.Close()
	if cur == nil {
		return lines, nil
	}
	if ok, err := r.open(); !ok {
		return lines, err
	}
	more, err := r.read()
	return append(lines, more...), err
}

// Close closes the file handle.
func (r *Reader) Close() {
	if r.f != nil {
		_ = r.f.Close() // read only
		r.f, r.r, r.partial = nil, nil, nil
	}
}

// open opens the log. An absent log gives false and no error.
func (r *Reader) open() (bool, error) {
	f, err := os.Open(r.path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	r.f, r.r = f, bufio.NewReader(f)
	return true, nil
}

// read reads the whole lines up to the end of the open file. It keeps a
// last line with no newline for the next call.
func (r *Reader) read() ([]string, error) {
	var lines []string
	for {
		b, err := r.r.ReadSlice('\n')
		r.partial = append(r.partial, b...)
		switch {
		case err == nil:
			lines = append(lines, string(r.partial[:len(r.partial)-1]))
			r.partial = r.partial[:0]
		case errors.Is(err, bufio.ErrBufferFull):
		case errors.Is(err, io.EOF):
			return lines, nil
		default:
			return lines, err
		}
	}
}
