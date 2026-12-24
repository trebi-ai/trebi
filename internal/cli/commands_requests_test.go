package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/trebi-ai/trebi/internal/request"
	"github.com/trebi-ai/trebi/internal/requests"
)

// requestTestServer records each request body and answers GET with the
// request that the test sets.
type requestTestServer struct {
	srv    *httptest.Server
	mu     sync.Mutex
	bodies map[string][]byte
	tokens map[string]string
	gets   int
	reply  requests.Request
}

func newRequestTestServer(t *testing.T) *requestTestServer {
	t.Helper()
	s := &requestTestServer{bodies: map[string][]byte{}, tokens: map[string]string{}}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.bodies[r.Method+" "+r.URL.Path] = body
		s.tokens[r.Method+" "+r.URL.Path] = r.Header.Get("X-Trebi-Run-Token")
		if r.Method == http.MethodGet {
			s.gets++
		}
		reply := s.reply
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost && r.URL.Path == "/v1/requests" {
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"request": reply, "next": "end_turn", "message": "End your turn now."})
			return
		}
		_ = json.NewEncoder(w).Encode(reply)
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *requestTestServer) client() *APIClient {
	return &APIClient{base: s.srv.URL, httpClient: s.srv.Client()}
}

func (s *requestTestServer) body(key string) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.bodies[key]
}

func TestRequestCreateDraftFileKeepsBytes(t *testing.T) {
	s := newRequestTestServer(t)
	s.reply = requests.Request{ID: "R1", Status: requests.StatusPending, Forms: []requests.Form{{Type: requests.TypeReview}}}
	draft := "Hi Ana,\r\n\n`code` \"q\" <b> \t\nend "
	path := filepath.Join(t.TempDir(), "reply.md")
	if err := os.WriteFile(path, []byte(draft), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := runCLI(t, s.client(), "request", "create", "--type", "review", "--title", "Send it", "--draft-file", path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "R1") || !strings.Contains(out, "End your turn now.") {
		t.Fatalf("output %q", out)
	}
	var got struct {
		Forms []struct {
			Title string
			Draft struct{ Format, Text string }
		}
	}
	if err := json.Unmarshal(s.body("POST /v1/requests"), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Forms) != 1 || got.Forms[0].Title != "Send it" || got.Forms[0].Draft.Text != draft || got.Forms[0].Draft.Format != "markdown" {
		t.Fatalf("forms %+v", got.Forms)
	}
}

func TestRequestCreateSendsRunToken(t *testing.T) {
	s := newRequestTestServer(t)
	s.reply = requests.Request{ID: "R1", Status: requests.StatusPending}
	t.Setenv("TREBI_RUN_TOKEN", "tok")
	if _, err := runCLI(t, s.client(), "request", "create", "--type", "confirm", "--title", "Go"); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	got := s.tokens["POST /v1/requests"]
	s.mu.Unlock()
	if got != "tok" {
		t.Fatalf("run token %q, want tok", got)
	}
}

func TestRequestAnswerRefusedForRun(t *testing.T) {
	s := newRequestTestServer(t)
	t.Setenv("TREBI_RUN_TOKEN", "tok")
	for _, args := range [][]string{{"request", "answer", "R1", "approve"}, {"request", "dismiss", "R1"}} {
		if _, err := runCLI(t, s.client(), args...); err == nil || !strings.Contains(err.Error(), "a person does that") {
			t.Fatalf("%v: err %v", args, err)
		}
	}
	if s.body("POST /v1/requests/R1/answer") != nil {
		t.Fatal("the refused answer reached the daemon")
	}
}

func TestRequestAnswerBodyAction(t *testing.T) {
	s := newRequestTestServer(t)
	s.reply = requests.Request{ID: "R1", Status: requests.StatusPending, Forms: []requests.Form{{Idx: 0, Type: requests.TypeChoose}}}
	edit := filepath.Join(t.TempDir(), "edit.md")
	if err := os.WriteFile(edit, []byte("Hi Bruno,\n\nA short follow-up.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	args := []string{"request", "answer", "R1", "choose", "--choice", "m1", "--choice", "m2", "--action", "send", "--edit", "m2=" + edit}
	if _, err := runCLI(t, s.client(), args...); err != nil {
		t.Fatal(err)
	}
	var got request.RequestAnswerBody
	if err := json.Unmarshal(s.body("POST /v1/requests/R1/answer"), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Forms) != 1 {
		t.Fatalf("body %+v", got)
	}
	a := got.Forms[0]
	if a.Decision != "choose" || a.Action != "send" || len(a.Edits) != 1 || a.Edits["m2"] != "Hi Bruno,\n\nA short follow-up.\n" {
		t.Fatalf("answer %+v", a)
	}
	if _, err := runCLI(t, s.client(), "request", "answer", "R1", "choose", "--edit", "m2"); err == nil || !strings.Contains(err.Error(), "<option>=<file>") {
		t.Fatalf("edit without a file: %v", err)
	}
	// --answers-file carries the same two fields.
	path := filepath.Join(t.TempDir(), "answers.json")
	answers := `[{"idx":0,"decision":"choose","action":"send","choices":["m1"],"edits":{"m1":"Hi Ana,"}}]`
	if err := os.WriteFile(path, []byte(answers), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runCLI(t, s.client(), "request", "answer", "R1", "--answers-file", path); err != nil {
		t.Fatal(err)
	}
	got = request.RequestAnswerBody{}
	if err := json.Unmarshal(s.body("POST /v1/requests/R1/answer"), &got); err != nil {
		t.Fatal(err)
	}
	if a := got.Forms[0]; len(got.Forms) != 1 || a.Action != "send" || a.Edits["m1"] != "Hi Ana," {
		t.Fatalf("answers file: %+v", got.Forms)
	}
}

// TestRequestCreatePayment: the create body carries --payment and --urgent.
func TestRequestCreatePayment(t *testing.T) {
	s := newRequestTestServer(t)
	s.reply = requests.Request{ID: "R1", Status: requests.StatusPending}
	if _, err := runCLI(t, s.client(), "request", "create", "--type", "confirm", "--title", "Pay the invoice?", "--payment", "--urgent"); err != nil {
		t.Fatal(err)
	}
	var body struct {
		Payment, Urgent bool
		Forms           []requests.Form
	}
	if err := json.Unmarshal(s.body("POST /v1/requests"), &body); err != nil {
		t.Fatal(err)
	}
	if !body.Payment || !body.Urgent || len(body.Forms) != 1 {
		t.Fatalf("body %+v", body)
	}
}
