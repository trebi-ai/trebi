package artifacts

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const recordsManifest = `{"entry":"index.html","capabilities":{"db":{"collections":{"notes":{"scope":"viewer"},"settings":{"scope":"shared"}}}}}`

func (r *bridgeRig) db(t *testing.T, method string, args any) (Response, error) {
	t.Helper()
	raw, err := json.Marshal(args)
	require.NoError(t, err)
	return r.request(CapDB, method, raw)
}

func TestRecords(t *testing.T) {
	t.Parallel()
	r := newBridgeRig(t, nil, user, recordsManifest)

	res, err := r.db(t, "get", DBGetArgs{Collection: "notes", Key: "k1"})
	require.NoError(t, err)
	require.Nil(t, resultOf[DBGetResult](t, res).Record)

	res, err = r.db(t, "put", DBPutArgs{Collection: "notes", Key: "k1", Doc: json.RawMessage(`{"text": "one"}`)})
	require.NoError(t, err)
	rec := resultOf[DBRecord](t, res)
	require.Equal(t, int64(1), rec.Revision)
	require.JSONEq(t, `{"text":"one"}`, string(rec.Doc))

	zero, one := int64(0), int64(1)
	_, err = r.db(t, "put", DBPutArgs{Collection: "notes", Key: "k1", Doc: json.RawMessage(`{}`), IfRevision: &zero})
	var stale *RevisionError
	require.ErrorAs(t, err, &stale)
	require.ErrorIs(t, err, ErrConflict)
	require.Equal(t, int64(1), stale.Revision)
	res, err = r.db(t, "put", DBPutArgs{Collection: "notes", Key: "k1", Doc: json.RawMessage(`{"text":"two"}`), IfRevision: &one})
	require.NoError(t, err)
	require.Equal(t, int64(2), resultOf[DBRecord](t, res).Revision)
	_, err = r.db(t, "put", DBPutArgs{Collection: "notes", Key: "k1", Doc: json.RawMessage(`{}`), IfRevision: &one})
	require.ErrorAs(t, err, &stale)
	require.Equal(t, int64(2), stale.Revision)
	_, err = r.db(t, "put", DBPutArgs{Collection: "notes", Key: "new", Doc: json.RawMessage(`{}`), IfRevision: &one})
	require.ErrorAs(t, err, &stale)
	require.Zero(t, stale.Revision)

	for i := range 3 {
		_, err = r.db(t, "put", DBPutArgs{Collection: "settings", Key: fmt.Sprintf("s%d", i), Doc: json.RawMessage(`1`)})
		require.NoError(t, err)
	}
	res, err = r.db(t, "list", DBListArgs{Collection: "settings", Limit: 2})
	require.NoError(t, err)
	page := resultOf[DBListResult](t, res)
	require.Len(t, page.Items, 2)
	require.Equal(t, "s1", page.NextAfter)
	res, err = r.db(t, "list", DBListArgs{Collection: "settings", After: page.NextAfter, Limit: 2})
	require.NoError(t, err)
	page = resultOf[DBListResult](t, res)
	require.Len(t, page.Items, 1)
	require.Empty(t, page.NextAfter)

	res, err = r.db(t, "delete", DBDeleteArgs{Collection: "notes", Key: "k1"})
	require.NoError(t, err)
	require.True(t, resultOf[DBDeleteResult](t, res).Deleted)
	res, err = r.db(t, "delete", DBDeleteArgs{Collection: "notes", Key: "k1"})
	require.NoError(t, err)
	require.False(t, resultOf[DBDeleteResult](t, res).Deleted)

	_, err = r.db(t, "get", DBGetArgs{Collection: "other", Key: "k"})
	var undeclared *NotDeclaredError
	require.ErrorAs(t, err, &undeclared)
	require.Equal(t, "other", undeclared.Name)

	var inv *InvalidError
	big := json.RawMessage(`"` + strings.Repeat("x", MaxRecordBytes) + `"`)
	_, err = r.db(t, "put", DBPutArgs{Collection: "settings", Key: "big", Doc: big})
	require.ErrorAs(t, err, &inv)
	_, err = r.db(t, "put", DBPutArgs{Collection: "settings", Key: "", Doc: json.RawMessage(`1`)})
	require.ErrorAs(t, err, &inv)
	_, err = r.db(t, "nope", nil)
	require.ErrorAs(t, err, &inv)

	require.Equal(t, []string{"notes:ok", "notes:failed", "notes:ok", "notes:failed", "notes:failed", "settings:ok", "settings:ok", "settings:ok",
		"notes:ok", "notes:ok", "settings:failed", "settings:failed"}, r.calledOutcomes(t))
}

func TestRecordsViewerScope(t *testing.T) {
	t.Parallel()
	r := newBridgeRig(t, nil, user, recordsManifest)
	ctx := context.Background()
	for _, c := range []struct{ coll, viewer string }{{"notes", "owner"}, {"notes", "guest"}, {"settings", ""}} {
		_, err := r.s.RecordPut(ctx, r.id, Record{Collection: c.coll, Viewer: c.viewer, Key: "k", Doc: json.RawMessage(`"` + c.viewer + `"`)}, AnyRevision)
		require.NoError(t, err)
	}
	// The page sees only the documents of its own viewer.
	res, err := r.db(t, "list", DBListArgs{Collection: "notes"})
	require.NoError(t, err)
	items := resultOf[DBListResult](t, res).Items
	require.Len(t, items, 1)
	require.JSONEq(t, `"owner"`, string(items[0].Doc))

	// The owner side lists all viewers, and pages through all collections.
	all, next, err := r.s.RecordList(ctx, r.id, RecordListOpts{Limit: 2})
	require.NoError(t, err)
	require.Len(t, all, 2)
	require.NotEmpty(t, next)
	rest, next, err := r.s.RecordList(ctx, r.id, RecordListOpts{Limit: 2, After: next})
	require.NoError(t, err)
	require.Len(t, rest, 1)
	require.Empty(t, next)
	require.Equal(t, "settings", rest[0].Collection)
	_, _, err = r.s.RecordList(ctx, r.id, RecordListOpts{After: "bad cursor"})
	require.ErrorIs(t, err, ErrBadCursor)
	guest := "guest"
	only, _, err := r.s.RecordList(ctx, r.id, RecordListOpts{Collection: "notes", Viewer: &guest})
	require.NoError(t, err)
	require.Len(t, only, 1)
}

func TestRecordsLimits(t *testing.T) {
	t.Parallel()
	r := newBridgeRig(t, nil, user, recordsManifest)
	ctx := context.Background()
	_, err := r.s.st.DB().ExecContext(ctx, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < ?)
INSERT INTO artifact_records (artifact_id, collection, viewer, key, doc_json, updated_at) SELECT ?, 'settings', '', 'k' || i, '1', 't' FROM n`, MaxRecords, r.id)
	require.NoError(t, err)
	_, err = r.s.RecordPut(ctx, r.id, Record{Collection: "settings", Key: "extra", Doc: json.RawMessage(`1`)}, AnyRevision)
	var lim *LimitError
	require.ErrorAs(t, err, &lim)
	require.Equal(t, "records", lim.What)
	_, err = r.s.RecordPut(ctx, r.id, Record{Collection: "settings", Key: "k1", Doc: json.RawMessage(`2`)}, AnyRevision)
	require.NoError(t, err, "a replace needs no new row")

	r = newBridgeRig(t, nil, user, recordsManifest)
	_, err = r.s.st.DB().ExecContext(ctx, `INSERT INTO artifact_records (artifact_id, collection, viewer, key, doc_json, updated_at) VALUES (?, 'settings', '', 'fat', ?, 't')`,
		r.id, strings.Repeat("x", MaxRecordsBytes-10))
	require.NoError(t, err)
	_, err = r.s.RecordPut(ctx, r.id, Record{Collection: "settings", Key: "more", Doc: json.RawMessage(`"0123456789abcdef"`)}, AnyRevision)
	require.ErrorAs(t, err, &lim)
	require.Equal(t, "record_bytes", lim.What)
}

func TestRecordsDeleteWithArtifact(t *testing.T) {
	t.Parallel()
	r := newBridgeRig(t, nil, user, recordsManifest)
	ctx := context.Background()
	_, err := r.s.RecordPut(ctx, r.id, Record{Collection: "settings", Key: "k", Doc: json.RawMessage(`1`)}, AnyRevision)
	require.NoError(t, err)
	require.NoError(t, r.s.Delete(ctx, r.id))
	got, _, err := r.s.RecordList(ctx, r.id, RecordListOpts{})
	require.NoError(t, err)
	require.Empty(t, got)
}

func TestManifestCollections(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, caps string
		field      string
	}{
		{"scope", `{"db":{"collections":{"notes":{"scope":"all"}}}}`, "manifest.capabilities.db.collections.notes.scope"},
		{"name", `{"db":{"collections":{"Bad Name":{}}}}`, "manifest.capabilities.db.collections.Bad Name"},
		{"shape", `{"db":true}`, "manifest.capabilities.db"},
		{"unknown field", `{"db":{"tables":{}}}`, "manifest.capabilities.db"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			_, errs := ParseManifest([]byte(`{"entry":"index.html","capabilities":` + c.caps + `}`))
			require.Len(t, errs, 1)
			require.Equal(t, c.field, errs[0].Field)
		})
	}
	m, errs := ParseManifest([]byte(recordsManifest))
	require.Empty(t, errs)
	scopes, _ := m.collections()
	require.Equal(t, map[string]string{"notes": ScopeViewer, "settings": ScopeShared}, scopes)
}

func resultOf[T any](t *testing.T, res Response) T {
	t.Helper()
	var v T
	require.NoError(t, json.Unmarshal(res.Result, &v))
	return v
}
