package cli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNotifyGroupsCommand(t *testing.T) {
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		_, _ = io.WriteString(w, `{"groups":[{"group":"failures","label":"Failures","description":"d","kinds":[{"kind":"run_failed","label":"A run fails","today":2},{"kind":"send_failed","label":"Trebi cannot send a message","today":0}]}],"presets":[]}`)
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	out, err := runCLI(t, client, "notify", "groups")
	if err != nil || path != "/v1/notify/groups" {
		t.Fatalf("groups: %v %s\n%s", err, path, out)
	}
	for _, want := range []string{"failures", "KIND", "TODAY", "run_failed", "A run fails", "send_failed"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if out, err = runCLI(t, client, "notify", "groups", "--json"); err != nil || !strings.Contains(out, `"groups"`) {
		t.Fatalf("json: %v\n%s", err, out)
	}
}
