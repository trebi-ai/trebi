package artifacts

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const frameDir = "testdata/contract"

// method is one row of the method table of CONTRACT.md.
type method struct {
	key    string // capability.method
	args   func() any
	result func() any
}

// requestFiles and responseFiles map a fixture to its method key.
var (
	requestFiles = map[string]string{ //nolint:gochecknoglobals // static test table
		"request.connectors.call": "connectors.call", "request.connectors.list": "connectors.list",
		"request.db.get": "db.get", "request.db.put": "db.put", "request.db.list": "db.list", "request.db.delete": "db.delete",
		"request.ask":       "ask.ask",
		"request.data.list": "data.list", "request.data.refresh": "data.refresh", "request.data.append": "data.append",
		"request.downloads.save": "downloads.save",
	}
	responseFiles = map[string]string{ //nolint:gochecknoglobals // static test table
		"response.connectors.call.rows": "connectors.call", "response.connectors.call.json": "connectors.call",
		"response.connectors.list": "connectors.list",
		"response.db.get":          "db.get", "response.db.get.missing": "db.get", "response.db.put": "db.put",
		"response.db.list": "db.list", "response.db.delete": "db.delete",
		"response.ask.text": "ask.ask", "response.ask.json": "ask.ask",
		"response.data.list": "data.list", "response.data.refresh": "data.refresh", "response.data.append": "data.append",
		"response.downloads.save": "downloads.save",
	}
	eventData = map[string]func() any{ //nolint:gochecknoglobals // static test table
		EventDatasetChanged: func() any { return &DatasetChangedData{} },
		EventAccessChanged:  nil,
		EventTheme:          func() any { return &ThemeData{} },
		EventParams:         func() any { return &map[string]string{} },
		EventPageError:      func() any { return &PageErrorData{} },
		EventCanvasOpen:     func() any { return &CanvasOpenData{} },
	}
)

func TestContractFixtures(t *testing.T) {
	t.Parallel()
	entries, err := os.ReadDir(frameDir)
	require.NoError(t, err)
	var files []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") && e.Name() != "manifest.schema.json" {
			files = append(files, strings.TrimSuffix(e.Name(), ".json"))
		}
	}

	methods := map[string]method{}
	for _, m := range methodTable() {
		methods[m.key] = m
	}
	known := map[string]bool{}
	mark := func(name string) { known[name] = true }

	// Every method has a request fixture and a response fixture.
	for key := range methods {
		require.Contains(t, mapValues(requestFiles), key, "no request fixture for "+key)
		require.Contains(t, mapValues(responseFiles), key, "no response fixture for "+key)
	}

	for name, key := range requestFiles {
		mark(name)
		raw := readFixture(t, name)
		var r Request
		strictRoundTrip(t, name, raw, &r)
		require.Equal(t, Protocol, r.V, name)
		require.Equal(t, FrameRequest, r.Type, name)
		require.Equal(t, key, string(r.Capability)+"."+r.Method, name)
		m := methods[key]
		if args := m.args(); args != nil {
			strictRoundTrip(t, name+" args", r.Args, args)
		} else {
			require.Empty(t, r.Args, name)
		}
	}
	for name, key := range responseFiles {
		mark(name)
		raw := readFixture(t, name)
		var r Response
		strictRoundTrip(t, name, raw, &r)
		require.Equal(t, Protocol, r.V, name)
		require.Equal(t, FrameResponse, r.Type, name)
		strictRoundTrip(t, name+" result", r.Result, methods[key].result())
	}

	for _, name := range []string{"hello", "ready", "cancel"} {
		mark(name)
	}
	var hello Hello
	strictRoundTrip(t, "hello", readFixture(t, "hello"), &hello)
	require.Equal(t, Hello{V: Protocol, Type: FrameHello, Runtime: "trebi.js/1"}, hello)
	var ready Ready
	strictRoundTrip(t, "ready", readFixture(t, "ready"), &ready)
	require.Equal(t, FrameReady, ready.Type)
	for _, c := range ready.Capabilities {
		require.Contains(t, []Capability{CapData, CapConnectors, CapDB, CapAsk, CapDownloads}, c)
	}
	var cancel Cancel
	strictRoundTrip(t, "cancel", readFixture(t, "cancel"), &cancel)
	require.Equal(t, FrameCancel, cancel.Type)

	// Every event name has a fixture. The name decides the data type.
	for name, data := range eventData {
		file := "event." + name
		mark(file)
		var e Event
		strictRoundTrip(t, file, readFixture(t, file), &e)
		require.Equal(t, Protocol, e.V, file)
		require.Equal(t, FrameEvent, e.Type, file)
		require.Equal(t, name, e.Name, file)
		if data == nil {
			require.Empty(t, e.Data, file)
		} else {
			strictRoundTrip(t, file+" data", e.Data, data())
		}
	}

	// Every error code has a fixture, and a fixture has a known code.
	for _, code := range ErrorCodes() {
		file := "error." + code
		mark(file)
		var e ErrorFrame
		strictRoundTrip(t, file, readFixture(t, file), &e)
		require.Equal(t, Protocol, e.V, file)
		require.Equal(t, FrameError, e.Type, file)
		require.Equal(t, code, e.Error.Code, file)
		require.NotEmpty(t, e.ID, file)
	}
	var confirmFrame ErrorFrame
	require.NoError(t, json.Unmarshal(readFixture(t, "error."+CodeConfirmNeeded), &confirmFrame))
	checkConfirmDetails(t, confirmFrame.Error)

	// Host to daemon.
	for _, name := range []string{"bridge-call.hello", "bridge-call.request"} {
		mark(name)
		var c BridgeCall
		strictRoundTrip(t, name, readFixture(t, name), &c)
		require.NotEmpty(t, c.Cap, name)
		require.True(t, (c.Hello == nil) != (c.Request == nil), "%s: exactly one of hello and request", name)
	}
	mark("bridge-confirm")
	var cc ConfirmCall
	strictRoundTrip(t, "bridge-confirm", readFixture(t, "bridge-confirm"), &cc)
	require.Contains(t, []string{DecisionOnce, DecisionAlways, DecisionDeny}, cc.Decision)
	mark("bridge-confirm-denied")
	var denied ConfirmDenied
	strictRoundTrip(t, "bridge-confirm-denied", readFixture(t, "bridge-confirm-denied"), &denied)
	require.Equal(t, DecisionDeny, denied.Decision)
	mark("bridge-confirm-required")
	var env struct {
		Error BridgeError `json:"error"`
	}
	strictRoundTrip(t, "bridge-confirm-required", readFixture(t, "bridge-confirm-required"), &env)
	require.Equal(t, CodeConfirmNeeded, env.Error.Code)
	checkConfirmDetails(t, env.Error)

	// No file without a check.
	for _, f := range files {
		require.True(t, known[f], "fixture %s has no check", f)
	}
	for f := range known {
		require.Contains(t, files, f, "check without fixture")
	}
}

func TestHeadCheck(t *testing.T) {
	t.Parallel()
	require.NoError(t, Head{V: Protocol}.Check())
	for _, v := range []string{"", "trebi-artifact/2", "trebi-artifact"} {
		require.True(t, errors.Is(Head{V: v}.Check(), ErrUnknownProtocol), v)
	}
}

func TestProtocolNames(t *testing.T) {
	t.Parallel()
	for _, c := range []Capability{CapData, CapConnectors, CapDB, CapAsk, CapDownloads} {
		require.Contains(t, capabilityKeys, string(c))
	}
	codes := ErrorCodes()
	require.Len(t, slices.Compact(slices.Sorted(slices.Values(codes))), len(codes), "duplicate error code")
	require.EqualValues(t, 64<<20, MaxDownloadBytes)
}

func mapValues(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for _, v := range m {
		out = append(out, v)
	}
	return out
}

func methodTable() []method {
	none := func() any { return nil }
	return []method{
		{"connectors.call", func() any { return &ConnectorsCallArgs{} }, func() any { return &ConnectorsCallResult{} }},
		{"connectors.list", none, func() any { return &ConnectorsListResult{} }},
		{"db.get", func() any { return &DBGetArgs{} }, func() any { return &DBGetResult{} }},
		{"db.put", func() any { return &DBPutArgs{} }, func() any { return &DBRecord{} }},
		{"db.list", func() any { return &DBListArgs{} }, func() any { return &DBListResult{} }},
		{"db.delete", func() any { return &DBDeleteArgs{} }, func() any { return &DBDeleteResult{} }},
		{"ask.ask", func() any { return &AskArgs{} }, func() any { return &AskReply{} }},
		{"data.list", none, func() any { return &DataListResult{} }},
		{"data.refresh", func() any { return &DataRefreshArgs{} }, func() any { return &DatasetVersion{} }},
		{"data.append", func() any { return &DataAppendArgs{} }, func() any { return &DatasetVersion{} }},
		{"downloads.save", func() any { return &DownloadsSaveArgs{} }, func() any { return &DownloadsSaveResult{} }},
	}
}

// strictRoundTrip decodes raw into v with no unknown field, marshals v and
// checks that the JSON value is the same.
func strictRoundTrip(t *testing.T, name string, raw []byte, v any) {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	require.NoError(t, dec.Decode(v), name)
	back, err := json.Marshal(v)
	require.NoError(t, err, name)
	var want, got any
	require.NoError(t, json.Unmarshal(raw, &want), name)
	require.NoError(t, json.Unmarshal(back, &got), name)
	require.True(t, reflect.DeepEqual(want, got), "%s: round trip differs\nfile: %s\ngo:   %s", name, raw, back)
}

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(frameDir, name+".json"))
	require.NoError(t, err)
	return raw
}

func checkConfirmDetails(t *testing.T, e BridgeError) {
	t.Helper()
	raw, err := json.Marshal(e.Details)
	require.NoError(t, err)
	var c Confirm
	strictRoundTrip(t, "confirm details", raw, &c)
	require.NotEmpty(t, c.ConfirmID)
	require.True(t, c.ExpiresAt.After(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)))
}
