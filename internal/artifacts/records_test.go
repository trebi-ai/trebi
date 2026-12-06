package artifacts

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

const recordsManifest = `{"entry":"index.html","capabilities":{"db":{"collections":{"notes":{"scope":"viewer"},"settings":{"scope":"shared"}}}}}`

func (r *bridgeRig) db(t *testing.T, method string, args any) (Response, error) {
	t.Helper()
	raw, err := json.Marshal(args)
	mustNoErr(t, err)
	return r.request(CapDB, method, raw)
}

func TestRecords(t *testing.T) {
	t.Parallel()
	r := newBridgeRig(t, nil, user, recordsManifest)

	res, err := r.db(t, "get", DBGetArgs{Collection: "notes", Key: "k1"})
	mustNoErr(t, err)
	if rec := resultOf[DBGetResult](t, res).Record; rec != nil {
		t.Fatalf("record = %+v, want nil", rec)
	}

	res, err = r.db(t, "put", DBPutArgs{Collection: "notes", Key: "k1", Doc: json.RawMessage(`{"text": "one"}`)})
	mustNoErr(t, err)
	rec := resultOf[DBRecord](t, res)
	expectEqual(t, int64(1), rec.Revision)
	expectJSONEq(t, `{"text":"one"}`, string(rec.Doc))

	zero, one := int64(0), int64(1)
	_, err = r.db(t, "put", DBPutArgs{Collection: "notes", Key: "k1", Doc: json.RawMessage(`{}`), IfRevision: &zero})
	var stale *RevisionError
	mustErrorAs(t, err, &stale)
	mustErrorIs(t, err, ErrConflict)
	expectEqual(t, int64(1), stale.Revision)
	res, err = r.db(t, "put", DBPutArgs{Collection: "notes", Key: "k1", Doc: json.RawMessage(`{"text":"two"}`), IfRevision: &one})
	mustNoErr(t, err)
	expectEqual(t, int64(2), resultOf[DBRecord](t, res).Revision)
	_, err = r.db(t, "put", DBPutArgs{Collection: "notes", Key: "k1", Doc: json.RawMessage(`{}`), IfRevision: &one})
	mustErrorAs(t, err, &stale)
	expectEqual(t, int64(2), stale.Revision)
	_, err = r.db(t, "put", DBPutArgs{Collection: "notes", Key: "new", Doc: json.RawMessage(`{}`), IfRevision: &one})
	mustErrorAs(t, err, &stale)
	expectEqual(t, int64(0), stale.Revision)

	for i := range 3 {
		_, err = r.db(t, "put", DBPutArgs{Collection: "settings", Key: fmt.Sprintf("s%d", i), Doc: json.RawMessage(`1`)})
		mustNoErr(t, err)
	}
	res, err = r.db(t, "list", DBListArgs{Collection: "settings", Limit: 2})
	mustNoErr(t, err)
	page := resultOf[DBListResult](t, res)
	expectEqual(t, 2, len(page.Items), "items")
	expectEqual(t, "s1", page.NextAfter)
	res, err = r.db(t, "list", DBListArgs{Collection: "settings", After: page.NextAfter, Limit: 2})
	mustNoErr(t, err)
	page = resultOf[DBListResult](t, res)
	expectEqual(t, 1, len(page.Items), "items")
	expectEqual(t, "", page.NextAfter)

	res, err = r.db(t, "delete", DBDeleteArgs{Collection: "notes", Key: "k1"})
	mustNoErr(t, err)
	expectTrue(t, resultOf[DBDeleteResult](t, res).Deleted, "first delete")
	res, err = r.db(t, "delete", DBDeleteArgs{Collection: "notes", Key: "k1"})
	mustNoErr(t, err)
	expectTrue(t, !resultOf[DBDeleteResult](t, res).Deleted, "second delete")

	_, err = r.db(t, "get", DBGetArgs{Collection: "other", Key: "k"})
	var undeclared *NotDeclaredError
	mustErrorAs(t, err, &undeclared)
	expectEqual(t, "other", undeclared.Name)

	var inv *InvalidError
	big := json.RawMessage(`"` + strings.Repeat("x", MaxRecordBytes) + `"`)
	_, err = r.db(t, "put", DBPutArgs{Collection: "settings", Key: "big", Doc: big})
	mustErrorAs(t, err, &inv)
	_, err = r.db(t, "put", DBPutArgs{Collection: "settings", Key: "", Doc: json.RawMessage(`1`)})
	mustErrorAs(t, err, &inv)
	_, err = r.db(t, "nope", nil)
	mustErrorAs(t, err, &inv)

	expectEqual(t, []string{"notes:ok", "notes:failed", "notes:ok", "notes:failed", "notes:failed", "settings:ok", "settings:ok", "settings:ok",
		"notes:ok", "notes:ok", "settings:failed", "settings:failed"}, r.calledOutcomes(t))
}

func TestRecordsViewerScope(t *testing.T) {
	t.Parallel()
	r := newBridgeRig(t, nil, user, recordsManifest)
	ctx := context.Background()
	for _, c := range []struct{ coll, viewer string }{{"notes", "owner"}, {"notes", "guest"}, {"settings", ""}} {
		_, err := r.s.RecordPut(ctx, r.id, Record{Collection: c.coll, Viewer: c.viewer, Key: "k", Doc: json.RawMessage(`"` + c.viewer + `"`)}, AnyRevision)
		mustNoErr(t, err)
	}
	// The page sees only the documents of its own viewer.
	res, err := r.db(t, "list", DBListArgs{Collection: "notes"})
	mustNoErr(t, err)
	items := resultOf[DBListResult](t, res).Items
	expectEqual(t, 1, len(items), "items")
	expectJSONEq(t, `"owner"`, string(items[0].Doc))

	// The owner side lists all viewers, and pages through all collections.
	all, next, err := r.s.RecordList(ctx, r.id, RecordListOpts{Limit: 2})
	mustNoErr(t, err)
	expectEqual(t, 2, len(all), "first page")
	expectTrue(t, next != "", "first page has a cursor")
	rest, next, err := r.s.RecordList(ctx, r.id, RecordListOpts{Limit: 2, After: next})
	mustNoErr(t, err)
	expectEqual(t, 1, len(rest), "second page")
	expectEqual(t, "", next, "second page cursor")
	expectEqual(t, "settings", rest[0].Collection)
	_, _, err = r.s.RecordList(ctx, r.id, RecordListOpts{After: "bad cursor"})
	mustErrorIs(t, err, ErrBadCursor)
	guest := "guest"
	only, _, err := r.s.RecordList(ctx, r.id, RecordListOpts{Collection: "notes", Viewer: &guest})
	mustNoErr(t, err)
	expectEqual(t, 1, len(only), "guest items")
}

func TestRecordsLimits(t *testing.T) {
	t.Parallel()
	r := newBridgeRig(t, nil, user, recordsManifest)
	ctx := context.Background()
	_, err := r.s.st.DB().ExecContext(ctx, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < ?)
INSERT INTO artifact_records (artifact_id, collection, viewer, key, doc_json, updated_at) SELECT ?, 'settings', '', 'k' || i, '1', 't' FROM n`, MaxRecords, r.id)
	mustNoErr(t, err)
	_, err = r.s.RecordPut(ctx, r.id, Record{Collection: "settings", Key: "extra", Doc: json.RawMessage(`1`)}, AnyRevision)
	var lim *LimitError
	mustErrorAs(t, err, &lim)
	expectEqual(t, "records", lim.What)
	_, err = r.s.RecordPut(ctx, r.id, Record{Collection: "settings", Key: "k1", Doc: json.RawMessage(`2`)}, AnyRevision)
	mustNoErr(t, err, "a replace needs no new row")

	r = newBridgeRig(t, nil, user, recordsManifest)
	_, err = r.s.st.DB().ExecContext(ctx, `INSERT INTO artifact_records (artifact_id, collection, viewer, key, doc_json, updated_at) VALUES (?, 'settings', '', 'fat', ?, 't')`,
		r.id, strings.Repeat("x", MaxRecordsBytes-10))
	mustNoErr(t, err)
	_, err = r.s.RecordPut(ctx, r.id, Record{Collection: "settings", Key: "more", Doc: json.RawMessage(`"0123456789abcdef"`)}, AnyRevision)
	mustErrorAs(t, err, &lim)
	expectEqual(t, "record_bytes", lim.What)
}

func TestRecordsDeleteWithArtifact(t *testing.T) {
	t.Parallel()
	r := newBridgeRig(t, nil, user, recordsManifest)
	ctx := context.Background()
	_, err := r.s.RecordPut(ctx, r.id, Record{Collection: "settings", Key: "k", Doc: json.RawMessage(`1`)}, AnyRevision)
	mustNoErr(t, err)
	mustNoErr(t, r.s.Delete(ctx, r.id))
	got, _, err := r.s.RecordList(ctx, r.id, RecordListOpts{})
	mustNoErr(t, err)
	expectEqual(t, 0, len(got), "records after delete")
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
			expectEqual(t, 1, len(errs), "manifest errors")
			expectEqual(t, c.field, errs[0].Field)
		})
	}
	m, errs := ParseManifest([]byte(recordsManifest))
	expectEqual(t, 0, len(errs), "manifest errors")
	scopes, _ := m.collections()
	expectEqual(t, map[string]string{"notes": ScopeViewer, "settings": ScopeShared}, scopes)
}

func resultOf[T any](t *testing.T, res Response) T {
	t.Helper()
	var v T
	mustNoErr(t, json.Unmarshal(res.Result, &v))
	return v
}
