package cli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const routingViewJSON = `{"workspace":"ws_aaaa1111","connection":{"id":"con_1","slug":"gmail","type":"gmail"},"path":"routes/gmail.yaml","exists":true,"hash":"abc","mode":"on","notes":"","unsure":"ask","no_fit":"drop","sure_at":0.7,
"routes":[{"id":"rt_aaaaaaaaaa","target":{"kind":"job","name":"sling-cs/email-support","exists":true},"gets":"by_hand","use_for":"","filters":{"rooms":["x"],"from":"people","contains":[]}}],
"rules":[{"field":"sender_is","value":"a@b.co","to":"nobody"}],"problems":[]}`

func TestRoutingSetFlags(t *testing.T) {
	cases := []struct {
		name  string
		args  []string
		input string
		body  string
		match string
	}{
		{"mode", []string{"--mode", "on"}, "", `{"mode":"on"}`, ""},
		{"gets", []string{"--gets", "rt_a=chosen"}, "", `{"routes":[{"gets":"chosen","id":"rt_a"}]}`, ""},
		{"gets and use-for", []string{"--gets", "rt_a=off", "--use-for", "rt_a=Billing"}, "", `{"routes":[{"gets":"off","id":"rt_a","use_for":"Billing"}]}`, ""},
		{"settings", []string{"--notes", "n", "--unsure", "guess", "--no-fit", "ask", "--sure-at", "0.5"}, "", `{"no_fit":"ask","notes":"n","sure_at":0.5,"unsure":"guess"}`, ""},
		{"patch stdin", []string{"--patch", "-"}, `{"remove_routes":["rt_b"]}`, `{"remove_routes":["rt_b"]}`, ""},
		{"patch inline plus flag", []string{"--patch", `{"mode":"off"}`, "--notes", "x"}, "", `{"mode":"off","notes":"x"}`, ""},
		{"if-match", []string{"--mode", "off", "--if-match", `"abc"`}, "", `{"mode":"off"}`, `"abc"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client, calls := routingServer(t, routingViewJSON)
			args := append([]string{"connector", "routing", "set", "gmail", "--workspace", "sling"}, tc.args...)
			if _, err := runCLIWithInput(t, client, tc.input, args...); err != nil {
				t.Fatal(err)
			}
			if len(*calls) != 1 {
				t.Fatalf("calls = %+v", *calls)
			}
			c := (*calls)[0]
			if c.Method != "PATCH" || c.Path != "/v1/workspaces/ws_aaaa1111/connectors/gmail/routing" || c.Body != tc.body || c.IfMatch != tc.match {
				t.Fatalf("call = %+v, want body %s", c, tc.body)
			}
		})
	}
	client, calls := routingServer(t, routingViewJSON)
	for _, args := range [][]string{
		{"--mode", "maybe"}, {"--gets", "rt_a"}, {"--sure-at", "2"}, {},
	} {
		if _, err := runCLI(t, client, append([]string{"connector", "routing", "set", "gmail", "-w", "sling"}, args...)...); err == nil {
			t.Errorf("args %v: no usage error", args)
		}
	}
	if len(*calls) != 0 {
		t.Fatalf("a bad flag sent a request: %+v", *calls)
	}
}

func TestRoutingRemoveNeedsYes(t *testing.T) {
	client, calls := routingServer(t, routingViewJSON)
	_, err := runCLI(t, client, "connector", "routing", "remove", "gmail", "rt_a", "-w", "sling")
	if err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Fatalf("err = %v", err)
	}
	if len(*calls) != 0 {
		t.Fatalf("calls = %+v", *calls)
	}
	if _, err := runCLI(t, client, "connector", "routing", "remove", "gmail", "rt_a", "rt_b", "--yes", "-w", "sling"); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 || (*calls)[0].Body != `{"remove_routes":["rt_a","rt_b"]}` {
		t.Fatalf("calls = %+v", *calls)
	}
}

type routingCall struct {
	Method, Path, IfMatch, Body string
}

// routingServer answers the workspace list and the routing routes, and
// records each routing call.
func routingServer(t *testing.T, view string) (*APIClient, *[]routingCall) {
	t.Helper()
	var calls []routingCall
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/workspaces" {
			_, _ = w.Write([]byte(`{"workspaces":[{"id":"ws_aaaa1111","name":"sling"}]}`))
			return
		}
		b, _ := io.ReadAll(r.Body)
		calls = append(calls, routingCall{r.Method, r.URL.Path, r.Header.Get("If-Match"), string(b)})
		_, _ = w.Write([]byte(view))
	}))
	t.Cleanup(srv.Close)
	return &APIClient{base: srv.URL, httpClient: srv.Client()}, &calls
}
