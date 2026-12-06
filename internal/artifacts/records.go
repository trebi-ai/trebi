package artifacts

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Limits of the records of one artifact.
const (
	MaxRecordBytes   = 64 << 10
	MaxRecords       = 10000
	MaxRecordsBytes  = 16 << 20
	maxKeyBytes      = 256
	defaultRecordLim = 100
	maxRecordLim     = 500
)

// AnyRevision is the ifRevision of RecordPut that skips the check. Zero means
// that the document must not exist.
const AnyRevision int64 = -1

// Record is one document of a collection. Viewer is empty in a shared
// collection.
type Record struct {
	Collection string          `json:"collection"`
	Viewer     string          `json:"viewer,omitempty"`
	Key        string          `json:"key"`
	Doc        json.RawMessage `json:"doc"`
	Revision   int64           `json:"revision"`
	UpdatedAt  time.Time       `json:"updated_at"`
}

// dbRecord is the record that a page sees. The viewer stays on the daemon.
func (r Record) dbRecord() DBRecord {
	return DBRecord{Collection: r.Collection, Key: r.Key, Doc: r.Doc, Revision: r.Revision, UpdatedAt: r.UpdatedAt}
}

// RevisionError is a put with an if_revision that does not match the stored
// revision. Revision is the stored one, or zero when the document is absent.
type RevisionError struct{ Revision int64 }

func (e *RevisionError) Error() string { return "the revision of the document changed" }

// Is makes a RevisionError match ErrConflict.
func (e *RevisionError) Is(target error) bool { return target == ErrConflict }

// RecordListOpts selects the records of one artifact. An empty Collection
// lists every collection. A nil Viewer lists every viewer. After is a key
// when both are set, else the cursor that the last list returned.
type RecordListOpts struct {
	Collection string
	Viewer     *string
	After      string
	Limit      int
}

const recordSelect = `SELECT collection, viewer, key, doc_json, revision, updated_at FROM artifact_records WHERE artifact_id=?`

func scanRecord(row scanner) (Record, error) {
	var r Record
	var doc, ts string
	if err := row.Scan(&r.Collection, &r.Viewer, &r.Key, &doc, &r.Revision, &ts); err != nil {
		return Record{}, err
	}
	r.Doc, r.UpdatedAt = json.RawMessage(doc), parseTime(ts)
	return r, nil
}

// RecordGet returns one document. A missing document gives ErrNotFound.
func (s *Service) RecordGet(ctx context.Context, id, collection, viewer, key string) (Record, error) {
	r, err := scanRecord(s.st.DB().QueryRowContext(ctx, recordSelect+` AND collection=? AND viewer=? AND key=?`, id, collection, viewer, key))
	if errors.Is(err, sql.ErrNoRows) {
		return Record{}, ErrNotFound
	}
	return r, err
}

// RecordList returns the records in the order of collection, viewer and key,
// and the cursor of the next page. The cursor is empty on the last page.
func (s *Service) RecordList(ctx context.Context, id string, o RecordListOpts) ([]Record, string, error) {
	q, args := recordSelect, []any{id}
	if o.Collection != "" {
		q += ` AND collection=?`
		args = append(args, o.Collection)
	}
	if o.Viewer != nil {
		q += ` AND viewer=?`
		args = append(args, *o.Viewer)
	}
	fixed := o.Collection != "" && o.Viewer != nil
	switch {
	case o.After == "":
	case fixed:
		q += ` AND key>?`
		args = append(args, o.After)
	default:
		c, v, k, err := decodeRecordCursor(o.After)
		if err != nil {
			return nil, "", err
		}
		q += ` AND (collection, viewer, key) > (?, ?, ?)`
		args = append(args, c, v, k)
	}
	limit := o.Limit
	if limit <= 0 {
		limit = defaultRecordLim
	}
	limit = min(limit, maxRecordLim)
	rows, err := s.st.DB().QueryContext(ctx, q+` ORDER BY collection, viewer, key LIMIT ?`, append(args, limit+1)...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	out := []Record{}
	for rows.Next() {
		r, err := scanRecord(rows)
		if err != nil {
			return nil, "", err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	if len(out) <= limit {
		return out, "", nil
	}
	out = out[:limit]
	last := out[limit-1]
	if fixed {
		return out, last.Key, nil
	}
	return out, encodeRecordCursor(last), nil
}

func encodeRecordCursor(r Record) string {
	return base64.RawURLEncoding.EncodeToString([]byte(r.Collection + "\x00" + r.Viewer + "\x00" + r.Key))
}

func decodeRecordCursor(c string) (collection, viewer, key string, err error) {
	raw, err := base64.RawURLEncoding.DecodeString(c)
	parts := strings.SplitN(string(raw), "\x00", 3)
	if err != nil || len(parts) != 3 {
		return "", "", "", ErrBadCursor
	}
	return parts[0], parts[1], parts[2], nil
}

// check finds the problems of a record that the page or the user sends.
func (r Record) check() error {
	var errs []FieldError
	if r.Collection == "" {
		errs = append(errs, FieldError{Field: "collection", Message: "is required"})
	}
	if r.Key == "" || len(r.Key) > maxKeyBytes || strings.ContainsRune(r.Key, 0) {
		errs = append(errs, FieldError{Field: "key", Message: fmt.Sprintf("must have 1 to %d bytes and no NUL byte", maxKeyBytes)})
	}
	doc := bytes.TrimSpace(r.Doc)
	switch {
	case len(doc) == 0 || bytes.Equal(doc, []byte("null")):
		errs = append(errs, FieldError{Field: "doc", Message: "is required"})
	case !json.Valid(doc):
		errs = append(errs, FieldError{Field: "doc", Message: "is not valid JSON"})
	case len(doc) > MaxRecordBytes:
		errs = append(errs, FieldError{Field: "doc", Message: fmt.Sprintf("is larger than %d bytes", MaxRecordBytes)})
	}
	if len(errs) > 0 {
		return &InvalidError{Fields: errs}
	}
	return nil
}

// RecordPut creates or replaces a document and returns it. ifRevision is the
// revision that the stored document must have: zero when the document must
// not exist, AnyRevision to skip the check. A mismatch gives *RevisionError.
func (s *Service) RecordPut(ctx context.Context, id string, r Record, ifRevision int64) (Record, error) {
	if err := r.check(); err != nil {
		return Record{}, err
	}
	var doc bytes.Buffer
	if err := json.Compact(&doc, r.Doc); err != nil {
		return Record{}, invalid("doc", "is not valid JSON")
	}
	now := s.now()
	err := s.st.WithTx(ctx, func(tx *sql.Tx) error {
		var cur, size int64
		err := tx.QueryRowContext(ctx, `SELECT revision, length(doc_json) FROM artifact_records WHERE artifact_id=? AND collection=? AND viewer=? AND key=?`,
			id, r.Collection, r.Viewer, r.Key).Scan(&cur, &size)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if ifRevision != AnyRevision && ifRevision != cur {
			return &RevisionError{Revision: cur}
		}
		var count, total int64
		if err := tx.QueryRowContext(ctx, `SELECT count(*), coalesce(sum(length(doc_json)), 0) FROM artifact_records WHERE artifact_id=?`, id).Scan(&count, &total); err != nil {
			return err
		}
		if cur == 0 && count >= MaxRecords {
			return &LimitError{What: "records", Limit: MaxRecords}
		}
		if total-size+int64(doc.Len()) > MaxRecordsBytes {
			return &LimitError{What: "record_bytes", Limit: MaxRecordsBytes}
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO artifact_records (artifact_id, collection, viewer, key, doc_json, revision, updated_at)
VALUES (?, ?, ?, ?, ?, 1, ?)
ON CONFLICT (artifact_id, collection, viewer, key) DO UPDATE SET doc_json=excluded.doc_json, revision=revision+1, updated_at=excluded.updated_at`,
			id, r.Collection, r.Viewer, r.Key, doc.String(), fmtTime(now))
		return err
	})
	if err != nil {
		return Record{}, err
	}
	return s.RecordGet(ctx, id, r.Collection, r.Viewer, r.Key)
}

// RecordDelete removes one document. A missing document gives ErrNotFound.
func (s *Service) RecordDelete(ctx context.Context, id, collection, viewer, key string) error {
	res, err := s.st.DB().ExecContext(ctx, `DELETE FROM artifact_records WHERE artifact_id=? AND collection=? AND viewer=? AND key=?`, id, collection, viewer, key)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return ErrNotFound
	}
	return nil
}
