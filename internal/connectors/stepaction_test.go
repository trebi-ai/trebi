package connectors_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/mcptest"
)

func TestStepActionIssues(t *testing.T) {
	ctx := context.Background()
	_, ws, svc := openStack(t)
	srv := mcptest.Start(t)
	root := t.TempDir()
	dir := filepath.Join(root, "agents", "ops")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "AGENT.md"), []byte("---\nharness: fake\nkit:\n  connectors: [github, own-send, online]\n---\n\nRun.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	w, err := ws.Add(ctx, root, "steps-ws")
	if err != nil {
		t.Fatal(err)
	}
	if err := ws.RebuildIndex(ctx, w); err != nil {
		t.Fatal(err)
	}
	input := &manifest.InputSchema{Type: "object", Required: []string{"title"}, Properties: map[string]manifest.InputField{
		"title": {Type: "string"}, "labels": {Type: "array"}, "size": {Type: "integer"},
	}}
	op := func(name string, state manifest.OpState) manifest.Operation {
		return manifest.Operation{Name: name, Label: name, Default: state, Command: []string{"gh-cli"}, Input: input}
	}
	channel := func(m *manifest.Manifest) {
		m.Events = &manifest.Events{Protocol: manifest.ProtocolConnector, Command: "chat-cli serve", Types: []manifest.EventType{{Type: manifest.EventMessage}}}
		m.Channel = &manifest.Channel{Limits: manifest.Limits{Formats: []string{"markdown", "text"}}}
	}
	other := inline("elsewhere", channel)
	other.Scope = connectors.Scope{"ws_other"}
	for _, c := range []struct {
		name string
		edit func(*manifest.Manifest)
	}{
		{"github", func(m *manifest.Manifest) {
			m.Actions = &manifest.Actions{Operations: []manifest.Operation{op("create", manifest.OpAsk), op("read", manifest.OpOn), op("drop", manifest.OpOff)}}
		}},
		{"online", func(m *manifest.Manifest) { m.Actions = &manifest.Actions{MCP: &manifest.MCPAction{URL: srv.URL}} }},
		{"dead", func(m *manifest.Manifest) {
			m.Actions = &manifest.Actions{MCP: &manifest.MCPAction{Command: filepath.Join(root, "no-such-server")}}
		}},
		{"chat", channel},
		{"browser", func(m *manifest.Manifest) {
			run := op("run_script", manifest.OpOn)
			run.Input = &manifest.InputSchema{Type: "object", Required: []string{"script"}, Properties: map[string]manifest.InputField{
				"script": {Type: "string"}, "values": {Type: "object"},
			}}
			m.Actions = &manifest.Actions{Operations: []manifest.Operation{run}}
		}},
		{"own-send", func(m *manifest.Manifest) {
			channel(m)
			m.Actions = &manifest.Actions{Operations: []manifest.Operation{op("send", manifest.OpOn)}}
		}},
	} {
		if _, err := svc.Create(ctx, inline(c.name, c.edit)); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
	}
	if _, err := svc.Create(ctx, other); err != nil {
		t.Fatal(err)
	}
	names := func(live bool) string {
		j, err := job.ParseBytes("agents/ops/nightly/JOB.md", []byte("---\nsteps:\n  - {id: a, connection: online, action: fly}\n---\n"))
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprint(len(svc.StepActionIssues(ctx, w.ID, "ops/nightly", j, live)), " issues, server asked: ", srv.Requests.Load() > 0)
	}
	if got := names(false) + "; " + names(true); got != "0 issues, server asked: false; 1 issues, server asked: true" {
		t.Fatalf("a tool that the server does not have: %s", got)
	}
	granted := false
	svc.WithApprovals(func() bool { return granted })
	for _, tc := range []struct {
		name, connectors, step string
		granted, loop          bool
		want                   []string // path code/severity
	}{
		{name: "fits", step: "connection: github, action: read, inputs: {title: 3, labels: bug, size: 4}"},
		{name: "values of the run", step: `connection: github, action: read, inputs: {title: "{{ run.date }}", labels: [a, run.date], size: run.date}`},
		{name: "unknown connection", step: "connection: nope, action: read", want: []string{"steps.a.connection step_connection/error"}},
		{name: "connection of another workspace", connectors: "elsewhere", step: "connection: elsewhere, action: read", want: []string{"steps.a.connection step_connection/error"}},
		{name: "not in the job", step: "connection: chat, action: send, inputs: {to: r, text: Hi}", want: []string{"steps.a.connection step_connection/error"}},
		{name: "in the job", connectors: "chat", step: "connection: chat, action: send, inputs: {to: r, text: Hi, format: text}"},
		{name: "unknown action", step: "connection: github, action: fly", want: []string{"steps.a.action step_action/error"}},
		{name: "no send with no channel", step: "connection: github, action: send", want: []string{"steps.a.action step_action/error"}},
		{name: "wrong inputs", step: "connection: github, action: read, inputs: {body: x, size: big}", want: []string{
			"steps.a.inputs.body step_action_input/error", "steps.a.inputs.size step_action_input/error", "steps.a.inputs.title step_action_input/error",
		}},
		{name: "turned off", step: "connection: github, action: drop, inputs: {title: x}", want: []string{"steps.a.action step_action/warning"}},
		{name: "approval with no plan", step: "connection: github, action: create, inputs: {title: x}", want: []string{"steps.a.action step_action/warning"}},
		{name: "approval with the plan", granted: true, step: "connection: github, action: create, inputs: {title: x}"},
		{name: "a room and a person", connectors: "chat", step: "connection: chat, action: send, inputs: {to: r, person: p}", want: []string{
			"steps.a.inputs.person step_action_input/error", "steps.a.inputs.text step_action_input/error",
		}},
		{name: "a send of the manifest wins", step: "connection: own-send, action: send, inputs: {title: x}"},
		{name: "email not in the job", step: "connection: email, action: send, inputs: {to: a@x.com, subject: s, text: t}", want: []string{"steps.a.connection step_connection/error"}},
		{name: "email", connectors: "email", step: "connection: email, action: send, inputs: {to: a@x.com, subject: s, text: t}"},
		{name: "email with no subject", connectors: "email", step: "connection: email, action: send, inputs: {to: [a@x.com], text: t}", want: []string{"steps.a.inputs.subject step_action_input/error"}},
		{name: "records need no entry", step: "connection: records, action: keep_new, inputs: {table: seen, items: [a, b], again_after: 6h}"},
		{name: "records with values of the run", step: `connection: records, action: save, inputs: {table: "{{ run.job }}", key: day, values: {day: run.date, "Sent to": 3}}`},
		{name: "records with a wrong table and time", step: "connection: records, action: find, inputs: {table: My rows, since: soon, limit: 900}", want: []string{
			"steps.a.inputs.limit step_action_input/error", "steps.a.inputs.table step_action_input/error", "steps.a.inputs.since step_action_input/error",
		}},
		{name: "records with a key that is not saved", step: "connection: records, action: save, inputs: {table: seen, key: [id, day], values: {id: 1}, owner: ops}", want: []string{
			"steps.a.inputs.owner step_action_input/error", "steps.a.inputs.key step_action_input/error",
		}},
		{name: "a tool", step: `connection: online, action: database, inputs: {action: query, limit: "5", dryRun: run.date, input: {query: "{{ run.date }}"}}`},
		{name: "a wrong tool call", step: "connection: online, action: database, inputs: {limit: 900, size: 1}", want: []string{
			"steps.a.inputs.action step_action_input/error", "steps.a.inputs.limit step_action_input/error", "steps.a.inputs.size step_action_input/error",
		}},
		{name: "an unknown tool", step: "connection: online, action: fly", want: []string{"steps.a.action step_action/error"}},
		{name: "a server that does not answer", connectors: "dead", step: "connection: dead, action: any", want: []string{"steps.a.action step_action/warning"}},
		{name: "notify needs no entry", step: "connection: notify, action: send, inputs: {title: Done, text: run.date, urgent: true}"},
		{name: "notify with no title", step: "connection: notify, action: send, inputs: {text: Done}", want: []string{"steps.a.inputs.title step_action_input/error"}},
		{name: "a script with values", connectors: "browser", step: `connection: browser, action: run_script, inputs: {script: "return values.day", values: {day: run.date}}`},
		{name: "a script with text of the run", connectors: "browser", step: `connection: browser, action: run_script, inputs: {script: "return '{{ run.date }}'"}`, want: []string{"steps.a.inputs.script step_action_input/error"}},
		{name: "a script from the run", connectors: "browser", step: "connection: browser, action: run_script, inputs: {script: run.date}", want: []string{"steps.a.inputs.script step_action_input/error"}},
		{name: "a script from an item", connectors: "browser", loop: true, step: "connection: browser, action: run_script, inputs: {script: item.code}", want: []string{"steps.a.inputs.script step_action_input/error"}},
		{name: "a script with text of an item", connectors: "browser", loop: true, step: `connection: browser, action: run_script, inputs: {script: "return '{{ item.name }}'"}`, want: []string{"steps.a.inputs.script step_action_input/error"}},
		{name: "a loop step with no access", loop: true, step: "connection: chat, action: send, inputs: {to: r, text: item.name}", want: []string{"steps.a.connection step_connection/error"}},
		{name: "unknown action of records", step: "connection: records, action: drop", want: []string{"steps.a.action step_action/error"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			granted = tc.granted
			step := "{id: a, " + tc.step + "}"
			if tc.loop {
				step = "{id: each, for_each: run.events, steps: [" + step + "]}"
			}
			md := "---\nconnectors: [" + tc.connectors + "]\nsteps:\n  - " + step + "\n---\n"
			j, err := job.ParseBytes("agents/ops/nightly/JOB.md", []byte(md))
			if err != nil {
				t.Fatal(err)
			}
			if is := j.Issues(false).Err(); is != nil {
				t.Fatalf("the file: %+v", is)
			}
			var got []string
			for _, is := range svc.StepActionIssues(ctx, w.ID, "ops/nightly", j, true) {
				got = append(got, is.Path+" "+is.Code+"/"+is.Severity)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("issues = %v, want %v", got, tc.want)
			}
		})
	}
}
