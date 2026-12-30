package tray

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"
	"time"
)

// fakeDesk is a machine that nobody used for an hour.
type fakeDesk struct {
	posted []Notice
	pulled []string
}

func (d *fakeDesk) Post(n Notice)              { d.posted = append(d.posted, n) }
func (d *fakeDesk) Pull(id string)             { d.pulled = append(d.pulled, id) }
func (d *fakeDesk) Ask()                       {}
func (d *fakeDesk) Use() (time.Duration, bool) { return time.Hour, true }

func TestFeedHandle(t *testing.T) {
	t.Parallel()
	items := map[string]string{
		"i1": `{"id":"i1","title":"Low disk space","body":"","hint":"Free some space"}`,
		"i2": `{"id":"i2","title":"Job failed","body":"exit 1","actions":[{"route":"/v1/runs/r2/retry"}]}`,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/inbox/{id}", func(w http.ResponseWriter, r *http.Request) {
		body, ok := items[r.PathValue("id")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(body))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	created := func(id, kind, status string) busEvent {
		e := busEvent{Topic: "inbox.created", ID: id}
		e.Attrs.Status, e.Attrs.Kind = status, kind
		return e
	}
	upd := func(op string, ids ...string) busEvent {
		e := busEvent{Topic: "inbox.updated"}
		if len(ids) == 1 {
			e.ID = ids[0]
		}
		e.Attrs.Op, e.Attrs.IDs = op, ids
		return e
	}
	tests := []struct {
		name   string
		events []busEvent
		posted []Notice
		pulled []string
	}{
		{
			name:   "created unread posts with the item route",
			events: []busEvent{created("i1", "health", "unread")},
			posted: []Notice{{ID: "i1", Title: "Low disk space", Body: "Free some space", Route: "/inbox/i1"}},
		},
		{
			name:   "created read posts nothing",
			events: []busEvent{created("i1", "health", "read")},
		},
		{
			name:   "a question and news of a job post nothing",
			events: []busEvent{created("i1", "approval", "unread"), created("i1", "request", "unread"), created("i1", "report", "unread")},
		},
		{
			name:   "archive withdraws a posted notice",
			events: []busEvent{created("i1", "health", "unread"), upd("update", "i1"), upd("unread", "i1"), upd("archive", "i1")},
			posted: []Notice{{ID: "i1", Title: "Low disk space", Body: "Free some space", Route: "/inbox/i1"}},
			pulled: []string{"i1"},
		},
		{
			name:   "update of an item not posted does nothing",
			events: []busEvent{upd("read", "i9")},
		},
		{
			name:   "bulk read withdraws every named notice",
			events: []busEvent{created("i2", "failure", "unread"), upd("read", "i2", "i7")},
			posted: []Notice{{ID: "i2", Title: "Job failed", Body: "exit 1", Route: "/inbox/i2"}},
			pulled: []string{"i2"},
		},
		{
			name:   "prune withdraws a posted notice",
			events: []busEvent{created("i1", "health", "unread"), upd("prune", "i1", "i3")},
			posted: []Notice{{ID: "i1", Title: "Low disk space", Body: "Free some space", Route: "/inbox/i1"}},
			pulled: []string{"i1"},
		},
		{
			name:   "missing item posts nothing",
			events: []busEvent{created("gone", "failure", "unread")},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			desk := &fakeDesk{}
			f := NewFeed(srv.URL, desk)
			for _, e := range tt.events {
				f.handle(context.Background(), e)
			}
			if !reflect.DeepEqual(desk.posted, tt.posted) {
				t.Errorf("posted %+v, want %+v", desk.posted, tt.posted)
			}
			if !reflect.DeepEqual(desk.pulled, tt.pulled) {
				t.Errorf("pulled %v, want %v", desk.pulled, tt.pulled)
			}
		})
	}
}

// TestFeedNotices: a notice for this machine shows one time and goes away
// when the daemon takes it back. The notices from before the start do not
// show. Approve posts the action of the item.
func TestFeedNotices(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	notices, approved := `[{"id":"n0","title":"old","place":"system"}]`, ""
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/notices", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		_, _ = io.WriteString(w, notices)
	})
	mux.HandleFunc("GET /v1/inbox/i1", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"id":"i1","yes_no":true,"actions":[{"kind":"deny","route":"/v1/runs/r1/approve","body":{"approve":false}},{"kind":"approve","route":"/v1/runs/r1/approve","body":{"approve":true}}]}`)
	})
	mux.HandleFunc("POST /v1/runs/r1/approve", func(_ http.ResponseWriter, r *http.Request) {
		var body json.RawMessage
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		defer mu.Unlock()
		approved = string(body)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	desk := &fakeDesk{}
	f := NewFeed(srv.URL, desk)
	update := func(list string) {
		mu.Lock()
		notices = list
		mu.Unlock()
		f.handle(t.Context(), busEvent{Topic: "notice.updated"})
	}
	const question = `[{"id":"n1","title":"carbuddy needs your OK","subtitle":"Oil change is due","body":"Book it?","route":"/chat/c1","place":"system","inbox_id":"i1","silent":true},{"id":"n2","title":"in the app","place":"app"}]`
	update(notices)
	update(question)
	update(question)
	want := []Notice{{ID: "n1", Title: "carbuddy needs your OK", Subtitle: "Oil change is due", Body: "Book it?", Route: "/chat/c1", Silent: true, Actions: true}}
	if !reflect.DeepEqual(desk.posted, want) {
		t.Fatalf("posted %+v, want %+v", desk.posted, want)
	}
	if err := f.Answer(t.Context(), "n1", true); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	got := approved
	mu.Unlock()
	if got != `{"approve":true}` {
		t.Fatalf("approve body %q", got)
	}
	update(`[]`)
	if !reflect.DeepEqual(desk.pulled, []string{"n0", "n1"}) {
		t.Fatalf("pulled %v", desk.pulled)
	}
}
