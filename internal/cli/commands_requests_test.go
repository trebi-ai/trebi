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

func TestRequestCreateOptions(t *testing.T) {
	s := newRequestTestServer(t)
	s.reply = requests.Request{ID: "R1", Status: requests.StatusPending}
	if _, err := runCLI(t, s.client(), "request", "create", "--type", "choose", "--title", "Pick", "--option", "a=Plan A", "--option", "b=Plan B", "--multi"); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Forms []struct {
			Options []requests.Option
			Multi   bool
		}
	}
	if err := json.Unmarshal(s.body("POST /v1/requests"), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Forms) != 1 || len(got.Forms[0].Options) != 2 || got.Forms[0].Options[1].Label != "Plan B" || !got.Forms[0].Multi {
		t.Fatalf("body %+v", got)
	}
	if _, err := runCLI(t, s.client(), "request", "create", "--type", "choose", "--title", "Pick", "--option", "nolabel"); err == nil {
		t.Fatal("option without a label passes")
	}
}

func TestRequestCreateFormsFile(t *testing.T) {
	s := newRequestTestServer(t)
	s.reply = requests.Request{ID: "R1", Status: requests.StatusPending}
	path := filepath.Join(t.TempDir(), "forms.json")
	forms := `[{"type":"confirm","title":"Tag it"},{"type":"choose","title":"Pick","options":[{"id":"a","label":"A"}]}]`
	if err := os.WriteFile(path, []byte(forms), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runCLI(t, s.client(), "request", "create", "--forms-file", path, "--title", "Ship the release"); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Title string
		Forms []struct{ Type, Title string }
	}
	if err := json.Unmarshal(s.body("POST /v1/requests"), &got); err != nil {
		t.Fatal(err)
	}
	if got.Title != "Ship the release" || len(got.Forms) != 2 || got.Forms[1].Type != "choose" {
		t.Fatalf("body %+v", got)
	}
	if _, err := runCLI(t, s.client(), "request", "create", "--forms-file", path, "--type", "confirm"); err == nil || !strings.Contains(err.Error(), "--type") {
		t.Fatalf("form flag with --forms-file: %v", err)
	}
	if _, err := runCLI(t, s.client(), "request", "create", "--title", "x"); err == nil {
		t.Fatal("create with no type passes")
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

func TestRequestAnswerSendsCLI(t *testing.T) {
	s := newRequestTestServer(t)
	s.reply = requests.Request{ID: "R1", Status: requests.StatusPending, Forms: []requests.Form{{Idx: 0, Type: requests.TypeConfirm}}}
	if _, err := runCLI(t, s.client(), "request", "answer", "R1", "respond", "--message", "why?"); err != nil {
		t.Fatal(err)
	}
	var got request.RequestAnswerBody
	if err := json.Unmarshal(s.body("POST /v1/requests/R1/answer"), &got); err != nil {
		t.Fatal(err)
	}
	if got.Via != "cli" || len(got.Forms) != 1 || got.Forms[0].Decision != "respond" || got.Forms[0].Message != "why?" {
		t.Fatalf("body %+v", got)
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

func TestRequestShowPrintsActions(t *testing.T) {
	s := newRequestTestServer(t)
	call := &requests.Call{Connection: "con_1", ConnectionTitle: "Gmail", Operation: "reply_send", OperationLabel: "Send a reply", Recipients: []string{"support@example.com"}}
	s.reply = requests.Request{ID: "R1", Title: "Outreach", Status: requests.StatusAnswered, Forms: []requests.Form{
		{Idx: 0, Type: requests.TypeReview, Title: "Reply to Scott", Payload: requests.Payload{Actions: []requests.Action{
			{ID: "send", Label: "Send now", Default: true, Detail: "Sends at once", Call: call},
		}}},
		{Idx: 1, Type: requests.TypeChoose, Title: "Pick the mails to send", Payload: requests.Payload{
			Actions: []requests.Action{{ID: "send", Label: "Send now"}, {ID: "discard", Label: "Discard"}},
			Options: []requests.Option{{ID: "m1", Label: "Ana Souza", Detail: "ana@example.com", Group: "First mail", Draft: &requests.Draft{Format: "markdown", Text: "Hi Ana,"}}},
		}, Answer: &requests.FormAnswer{Decision: requests.DecisionChoose, Action: "send", Choices: []string{"m1"}, Edits: map[string]string{"m1": "Hi Ana,\n\nChanged."}},
			Results: []requests.ActionResult{
				{Option: "m1", Action: "send", Operation: "send", OperationLabel: "Send mail", Status: requests.ResultDone, OutboxID: "ob_1"},
				{Option: "m2", Action: "send", Operation: "send", Status: requests.ResultRefused, Error: "operation is off"},
			}},
	}}
	out, err := runCLI(t, s.client(), "request", "show", "R1")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"send: Send now (default) Sends at once\n    Send a reply from Gmail to support@example.com\n",
		"discard: Discard \n    Runs nothing\n",
		"m1: Ana Souza (First mail) ana@example.com\n    Draft (markdown):\nHi Ana,\n",
		"Answer: choose\nAction: send\n", "Choices: m1\nEdits: m1\n",
		"Result: m1 send: done Send mail (outbox ob_1)\n", "Result: m2 send: refused send: operation is off\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

func TestRequestAnswerManyForms(t *testing.T) {
	s := newRequestTestServer(t)
	s.reply = requests.Request{ID: "R1", Status: requests.StatusPending, Forms: []requests.Form{{Idx: 0}, {Idx: 1}}}
	if _, err := runCLI(t, s.client(), "request", "answer", "R1", "approve"); err == nil || !strings.Contains(err.Error(), "--answers-file") {
		t.Fatalf("err %v", err)
	}
	path := filepath.Join(t.TempDir(), "answers.json")
	if err := os.WriteFile(path, []byte(`[{"idx":0,"decision":"approve"},{"idx":1,"decision":"reject"}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runCLI(t, s.client(), "request", "answer", "R1", "--answers-file", path); err != nil {
		t.Fatal(err)
	}
	var got request.RequestAnswerBody
	if err := json.Unmarshal(s.body("POST /v1/requests/R1/answer"), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Forms) != 2 || got.Forms[1].Decision != "reject" || got.Via != "cli" {
		t.Fatalf("body %+v", got)
	}
}

func TestRequestGetAlias(t *testing.T) {
	s := newRequestTestServer(t)
	s.reply = requests.Request{ID: "R1", Title: "Send it", Status: requests.StatusPending}
	out, err := runCLI(t, s.client(), "request", "get", "R1", "--json")
	if err != nil || !strings.Contains(out, "Send it") {
		t.Fatalf("out %q err %v", out, err)
	}
}

// TestRequestListCLIWorkspace: the list sends the workspace name as given;
// the daemon resolves it.
func TestRequestListCLIWorkspace(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.URL.RequestURI())
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"requests": []any{}})
	}))
	t.Cleanup(srv.Close)
	if _, err := runCLI(t, &APIClient{base: srv.URL, httpClient: srv.Client()}, "request", "list", "--workspace", "acme", "--json"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) == 0 || seen[len(seen)-1] != "/v1/requests?workspace=acme" {
		t.Fatalf("paths %v", seen)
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
