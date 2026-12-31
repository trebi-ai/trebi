package templates

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/registry"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
	"gopkg.in/yaml.v3"
)

type fakeRoots map[string]string

func (r fakeRoots) WorkspaceRoot(_ context.Context, id string) (string, error) {
	if p, ok := r[id]; ok {
		return p, nil
	}
	return "", sql.ErrNoRows
}

type env struct {
	t     *testing.T
	svc   *Service
	st    *store.Store
	ws    string // workspace id
	wsDir string
}

func (e *env) write(path, content string) {
	e.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) wsTpl(name, rel string) string { return filepath.Join(e.wsDir, "templates", name, rel) }
func (e *env) globalTpl(name, rel string) string {
	return filepath.Join(home.TemplatesDir(), name, rel)
}

// count returns the number of bus events of one topic.
func (e *env) count(topic string) int {
	e.t.Helper()
	evs, err := e.st.ListBusWith(context.Background(), store.ListBusOpts{Topics: []string{topic}, Exact: true, Limit: 1000})
	if err != nil {
		e.t.Fatal(err)
	}
	return len(evs)
}

const basicTpl = "---\ntitle: Basic\ndescription: A basic template.\n---\n\nYou are {{agent_title}}.\n"

func TestOfficialTemplatesLoad(t *testing.T) {
	e := newEnv(t)
	origin := officialOrigin{svc: e.svc}
	names, _ := origin.Names(context.Background(), "")
	if len(names) != 5 {
		t.Fatalf("official templates = %v, want 5", names)
	}
	ids := map[string]bool{}
	for _, name := range names {
		fsys, _, err := origin.Open(context.Background(), "", name)
		if err != nil {
			t.Fatal(err)
		}
		tpl, err := LoadFS(fsys, name)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(tpl.Issues) != 0 {
			t.Errorf("%s: issues %v", name, tpl.Issues)
		}
		if !ValidID(tpl.ID) || ids[tpl.ID] {
			t.Errorf("%s: id %q is bad or used twice", name, tpl.ID)
		}
		ids[tpl.ID] = true
		if len(tpl.MemorySeed) == 0 {
			t.Errorf("%s: no MEMORY.md", name)
		}
		if len(tpl.Skills) != 0 {
			t.Errorf("%s: skills %v", name, tpl.Skills)
		}
		for _, j := range tpl.Jobs {
			if j.Report != "" {
				t.Errorf("%s/%s: report %q", name, j.Name, j.Report)
			}
		}
		if tpl.Defaults.Kit == nil || !reflect.DeepEqual(tpl.Defaults.Kit.Connectors, []string{"email"}) {
			t.Errorf("%s: kit %+v", name, tpl.Defaults.Kit)
		}
	}
	tpl, err := e.svc.Get(context.Background(), "", SourceOfficial, "research")
	if err != nil || !tpl.ReadOnly || tpl.Revision != 1 || len(tpl.Jobs) != 1 || tpl.Jobs[0].Name != "weekly-brief" {
		t.Fatalf("research: %+v %v", tpl, err)
	}
}

func TestHashAfterIDWrite(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.write(e.wsTpl("t", FileTemplate), basicTpl)
	tpl, err := e.svc.Resolve(ctx, e.ws, "t")
	if err != nil || !ValidID(tpl.ID) {
		t.Fatalf("resolve: %+v %v", tpl, err)
	}
	data, _ := os.ReadFile(e.wsTpl("t", FileTemplate))
	if !strings.Contains(string(data), "id: "+tpl.ID) {
		t.Fatalf("id not written:\n%s", data)
	}
	if changed, err := e.svc.Sync(ctx, tpl.ID); err != nil || changed {
		t.Fatalf("second sync: %v %v", changed, err)
	}
	if again, _ := e.svc.Resolve(ctx, e.ws, "t"); again.Revision != 1 || again.Hash != tpl.Hash {
		t.Fatalf("revision %d", again.Revision)
	}
	// A folder that lost its id line gets the same id back.
	e.write(e.wsTpl("t", FileTemplate), basicTpl)
	back, err := e.svc.Resolve(ctx, e.ws, "t")
	if err != nil || back.ID != tpl.ID {
		t.Fatalf("id after loss: %+v %v", back, err)
	}
	// A copied folder with a used id gets a new id.
	data, _ = os.ReadFile(e.wsTpl("t", FileTemplate))
	e.write(e.wsTpl("dup", FileTemplate), string(data))
	dup, err := e.svc.Resolve(ctx, e.ws, "dup")
	if err != nil || dup.ID == back.ID || !ValidID(dup.ID) {
		t.Fatalf("duplicate id: %+v %v", dup, err)
	}
}

func TestLoadRejects(t *testing.T) {
	ok := "---\ntitle: T\n---\n"
	cases := map[string]fstest.MapFS{
		"unknown key":      {"TEMPLATE.md": {Data: []byte("---\ntitle: T\ncolor: red\n---\n")}},
		"no title":         {"TEMPLATE.md": {Data: []byte("---\ndescription: d\n---\n")}},
		"no frontmatter":   {"TEMPLATE.md": {Data: []byte("text only")}},
		"bad id":           {"TEMPLATE.md": {Data: []byte("---\nid: abc\ntitle: T\n---\n")}},
		"bad input key":    {"TEMPLATE.md": {Data: []byte("---\ntitle: T\ninputs:\n  - key: Bad-Key\n---\n")}},
		"duplicate input":  {"TEMPLATE.md": {Data: []byte("---\ntitle: T\ninputs:\n  - key: a\n  - key: a\n---\n")}},
		"bad input type":   {"TEMPLATE.md": {Data: []byte("---\ntitle: T\ninputs:\n  - key: a\n    type: number\n---\n")}},
		"bad job folder":   {"TEMPLATE.md": {Data: []byte(ok)}, "jobs/Bad_Name/JOB.md": {Data: []byte("do")}},
		"webhook trigger":  {"TEMPLATE.md": {Data: []byte(ok)}, "jobs/j/JOB.md": {Data: []byte("---\nsuggested_triggers:\n  - event: hook\n---\n")}},
		"trigger no spec":  {"TEMPLATE.md": {Data: []byte(ok)}, "jobs/j/JOB.md": {Data: []byte("---\nsuggested_triggers:\n  - timezone: UTC\n---\n")}},
		"template source":  {"TEMPLATE.md": {Data: []byte("---\ntitle: T\ntemplate:\n  source: x\n---\n")}},
		"job template key": {"TEMPLATE.md": {Data: []byte(ok)}, "jobs/j/JOB.md": {Data: []byte("---\ntemplate: a/b\n---\n")}},
		"job unknown key":  {"TEMPLATE.md": {Data: []byte(ok)}, "jobs/j/JOB.md": {Data: []byte("---\ndisabled: true\n---\n")}},
		"report leaves":    {"TEMPLATE.md": {Data: []byte(ok)}, "jobs/j/JOB.md": {Data: []byte("---\nreport: ../x\n---\n")}},
		"kit env":          {"TEMPLATE.md": {Data: []byte("---\ntitle: T\ndefaults:\n  kit:\n    env:\n      A: b\n---\n")}},
		"bad memory":       {"TEMPLATE.md": {Data: []byte("---\ntitle: T\nmemory: lots\n---\n")}},
		"from no name":     {"TEMPLATE.md": {Data: []byte("---\ntitle: T\nfrom:\n  source: global\n---\n")}},
	}
	for name, fsys := range cases {
		t.Run(name, func(t *testing.T) {
			tpl, err := LoadFS(fsys, "t")
			var inv *InvalidError
			if !errors.As(err, &inv) || tpl == nil {
				t.Fatalf("err = %v, tpl = %v", err, tpl)
			}
			if e := inv.Issues.Err(); e == nil || e.Code != job.CodeTemplateFileInvalid {
				t.Fatalf("issues = %+v", inv.Issues)
			}
		})
	}
	if _, err := LoadFS(fstest.MapFS{"TEMPLATE.md": {Data: []byte(ok)}}, "Bad Name"); err == nil {
		t.Fatal("a bad folder name loads")
	}
	if _, err := LoadFS(fstest.MapFS{}, "t"); err == nil {
		t.Fatal("a folder with no TEMPLATE.md loads")
	}
}

const stepJobYAML = `connectors: [github, warehouse, browser]
inputs:
  day: {type: string}
steps:
  - id: dump
    name: Dump for {{agent_title}}
    run: 'pg_dump {{ inputs.day }}'
    env: {MODE: full}
    outputs:
      size: {type: integer, label: Size}
      kind: {type: string, enum: [a, b]}
  - {id: check, run: test -s x, match: exit === 0, if: steps.dump.size > 0}
  - id: write
    prompt: 'Write about {{input.goal}}. Size {{ steps.dump.size }}.'
    outputs:
      text: {type: string, format: multiline}
  - id: post
    connection: slack
    action: send
    inputs: {text: steps.write.text, about: 'Goal: {{input.goal}}', list: [1, steps.dump.size]}
  - {id: issue, connection: github, action: create}
  - {id: ok, ask: 'Is {{input.goal}} done?', options: ['{{input.goal}}', Later]}
  - {id: call, job: other}
  - {id: tell, connection: notify, action: send, inputs: {title: '{{input.goal}} is done', text: steps.write.text}}
  - id: rows
    connection: warehouse
    action: database
    inputs: {action: query, input: {query: SELECT 1}}
    outputs:
      rows: {type: list}
  - id: page
    connection: browser
    action: run_script
    inputs: {url: 'https://example.com', values: {goal: '{{input.goal}}'}, script: 'return document.title;'}
  - id: review
    ask: Which rows do we take?
    items: steps.rows.rows
    label: '{{input.goal}} {{ item.name }}'
    fields: [{name: draft, label: 'Text for {{input.goal}}', multiline: true}]
    while_waiting: release
  - {id: pick, ask: 'Which one?', options: steps.rows.rows}
  - id: each
    for_each: steps.rows.rows
    label: '{{agent_title}} {{ item.name }}'
    steps: [{id: work, run: 'echo {{ item.name }}', cwd: sub, env: {MODE: full}}]
outputs:
  size: {type: integer}
on_fail: agent`

func TestLoadStepJob(t *testing.T) {
	tpl, err := LoadFS(stepJob(stepJobYAML), "t")
	if err != nil {
		t.Fatal(err)
	}
	j := tpl.JobNamed("j")
	var types []job.StepType
	for _, s := range j.Steps {
		types = append(types, s.Type())
	}
	want := []job.StepType{job.StepCommand, job.StepCheck, job.StepPrompt, job.StepAction, job.StepAction, job.StepAsk, job.StepJob,
		job.StepAction, job.StepAction, job.StepAction, job.StepAsk, job.StepAsk, job.StepEach}
	if !reflect.DeepEqual(types, want) || j.Prompt != "Notes." || j.OnFail != job.OnFailAgent || len(j.Outputs) != 1 {
		t.Fatalf("types %v job %+v", types, j)
	}
	// A person sees all that a step of a loop runs with.
	views := StepViews(&job.Job{Steps: j.Steps})
	if in := views[len(views)-1].Steps; len(in) != 1 || in[0].Run != "echo {{ item.name }}" || in[0].Cwd != "sub" || in[0].Env["MODE"] != "full" {
		t.Fatalf("the view of the loop: %+v", in)
	}
	if b, err := json.Marshal(views[len(views)-1]); err != nil || strings.Count(string(b), `"cwd":"sub"`) != 1 {
		t.Fatalf("the JSON of the loop: %s (%v)", b, err)
	}
	snap, err := encodeSnapshot(tpl)
	if err != nil {
		t.Fatal(err)
	}
	var back Template
	if err := json.Unmarshal(snap, &back); err != nil {
		t.Fatal(err)
	}
	got, _ := yaml.Marshal(back.JobNamed("j").Steps)
	text, _ := yaml.Marshal(j.Steps)
	if string(got) != string(text) || !reflect.DeepEqual(back.JobNamed("j").Outputs, j.Outputs) {
		t.Fatalf("snapshot steps:\n%s\nwant:\n%s", got, text)
	}
}

func TestLoadStepJobRejects(t *testing.T) {
	step := func(keys string) string { return "steps:\n  - {id: a, " + keys + "}" }
	loop := func(keys string) string {
		return "steps:\n  - {id: each, for_each: run.events, steps: [{id: a, " + keys + "}]}"
	}
	for name, tc := range map[string]struct{ fm, path, msg string }{
		"placeholder in run":      {step("run: 'echo {{input.goal}}'"), "steps.a.run", "{{input.goal}} does not work here; use an input of the step"},
		"placeholder in match":    {step("run: x, match: 'stdout == \"{{agent_title}}\"'"), "steps.a.match", "use an input of the step"},
		"placeholder in if":       {step("run: x, if: '\"{{input.goal}}\" == \"a\"'"), "steps.a.if", "use an input of the step"},
		"placeholder in extract":  {step("run: x, extract: '\"{{input.goal}}\"', outputs: {v: {type: string}}"), "steps.a.extract", "use an input of the step"},
		"placeholder in env":      {step("run: x, env: {A: '{{input.goal}}'}"), "steps.a.env.A", "use an input of the step"},
		"placeholder in script":   {step("connection: slack, action: run_script, inputs: {script: 'x({{input.goal}})'}"), "steps.a.inputs.script", "use an input of the step"},
		"placeholder in items":    {step("ask: Q, items: 'steps.{{input.goal}}.list'"), "steps.a.items", "use an input of the step"},
		"placeholder in options":  {step("ask: Q, options: 'steps.{{input.goal}}.list'"), "steps.a.options", "use a"},
		"placeholder in field":    {step("ask: Q, fields: [{name: '{{input.goal}}'}]"), "steps.a.fields[0].name", "use an input of the step"},
		"secret in label":         {step("ask: Q, items: steps.b.list, label: '{{ secrets.KEY }}'"), "steps.a.label", "secret"},
		"browser not listed":      {step("connection: browser, action: run_script, inputs: {script: x}"), "steps.a.connection", `the connection "browser" is not in the connectors`},
		"secret in run":           {step("run: 'echo {{ secrets.KEY }}'"), "steps.a.run", "step a: a template step cannot read the secret KEY"},
		"secret in env":           {step("run: x, env: {A: 'secret:KEY'}"), "steps.a.env.A", "step a: a template step cannot read the secret KEY"},
		"secret in prompt":        {step("prompt: 'Use {{ secrets.KEY }}'"), "steps.a.prompt", "secret"},
		"secret in question":      {step("ask: 'Use {{ secrets.KEY }}?'"), "steps.a.ask", "secret"},
		"secret in input":         {step("run: x, inputs: {k: '{{ secrets.KEY }}'}"), "steps.a.inputs.k", "secret"},
		"prompt file":             {step("prompt_file: p.md"), "steps.a.prompt_file", "step a: a template step cannot read a prompt file"},
		"harness with steps":      {"harness: codex\n" + step("run: x"), "harness", "set the harness on the prompt step"},
		"unknown step":            {step("run: x, inputs: {v: steps.b.size}"), "steps.a.inputs.v", "step a: reads a value from step b, which is not in this job"},
		"unlisted connection":     {step("connection: notion, action: send"), "steps.a.connection", `step a: the connection "notion" is not in the connectors`},
		"job not in the template": {step("job: gone"), "steps.a.job", `step a: the job "gone" is not in this template`},
		"loop: placeholder":       {loop("run: 'echo {{input.goal}}'"), "steps.a.run", "use an input of the step"},
		"loop: secret in run":     {loop("run: 'echo {{ secrets.KEY }}'"), "steps.a.run", "cannot read the secret KEY"},
		"loop: secret in env":     {loop("run: x, env: {A: 'secret:KEY'}"), "steps.a.env.A", "cannot read the secret KEY"},
		"loop: prompt file":       {loop("prompt_file: p.md"), "steps.a.prompt_file", "cannot read a prompt file"},
		"loop: connection":        {loop("connection: notion, action: send"), "steps.a.connection", "is not in the connectors"},
		"loop: job":               {loop("job: gone"), "steps.a.job", "is not in this template"},
		"unknown step key":        {step("run: x, color: red"), "steps.a.color", "step a: "},
		"output with no step":     {step("run: x") + "\noutputs: {v: {type: string}}", "outputs.v", "no step gives this output"},
		"no step":                 {"steps: []", "steps", "add a step"},
		"outputs with no steps":   {"outputs: {v: {type: string}}", "outputs", "outputs needs steps"},
		"on_fail with no steps":   {"on_fail: agent", "on_fail", "on_fail needs steps"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := LoadFS(stepJob(tc.fm), "t")
			var inv *InvalidError
			if !errors.As(err, &inv) {
				t.Fatalf("err = %v", err)
			}
			for _, is := range inv.Issues {
				if is.Path == "jobs/j/JOB.md:"+tc.path && is.Severity == job.SeverityError && strings.Contains(is.Message, tc.msg) {
					return
				}
			}
			t.Fatalf("issues = %+v", inv.Issues)
		})
	}
}

func TestRenderSteps(t *testing.T) {
	steps := job.Steps{
		{ID: "a", Run: "echo {{input.goal}}", Env: map[string]string{"A": "{{input.goal}}"}},
		{ID: "b", Prompt: "Do {{input.goal}} for {{agent_title}}."},
		{ID: "c", Ask: "{{input.goal}} or {{input.gone}}?", Inputs: job.StepInputs{{Name: "x", Value: "{{input.goal}}"}},
			Label: "{{agent_title}} {{ item.name }}", Fields: []job.AskField{{Name: "x", Label: "{{agent_title}}"}}},
		{ID: "d", ForEach: "run.events", Steps: job.Steps{{ID: "e", Run: "echo {{input.goal}}"}, {ID: "f", Prompt: "Do {{input.goal}}."}}},
	}
	got, undeclared := RenderSteps(steps, RenderVars{
		Inputs: map[string]string{"goal": "{{input.gone}}"}, AgentTitle: "Ann", Declared: map[string]bool{"goal": true},
	})
	if got[0].Run != "echo {{input.goal}}" || got[0].Env["A"] != "{{input.goal}}" {
		t.Errorf("a raw text changed: %+v", got[0])
	}
	if got[1].Prompt != "Do {{input.gone}} for Ann." || got[2].Ask != "{{input.gone}} or ?" || got[2].Inputs[0].Value != "{{input.gone}}" {
		t.Errorf("steps %+v", got)
	}
	if got[2].Label != "Ann {{ item.name }}" || got[2].Fields[0].Label != "Ann" || steps[2].Fields[0].Label != "{{agent_title}}" {
		t.Errorf("label %q, fields %+v, source %+v", got[2].Label, got[2].Fields, steps[2].Fields)
	}
	if in := got[3].Steps; in[0].Run != "echo {{input.goal}}" || in[1].Prompt != "Do {{input.gone}}." || steps[3].Steps[1].Prompt != "Do {{input.goal}}." {
		t.Errorf("the steps of a loop %+v, source %+v", in, steps[3].Steps)
	}
	if !reflect.DeepEqual(undeclared, []string{"gone"}) {
		t.Errorf("undeclared %v", undeclared)
	}
}

func TestCreateCopyReadOnly(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ws, err := e.svc.Create(ctx, CreateOpts{Source: SourceWorkspace, WorkspaceID: e.ws, Name: "mine", Title: "Mine", Description: "d: with colon"})
	if err != nil || ws.Revision != 1 || ws.Title != "Mine" || ws.Description != "d: with colon" || !ValidID(ws.ID) {
		t.Fatalf("create workspace: %+v %v", ws, err)
	}
	if _, err := os.Stat(e.wsTpl("mine", FileTemplate)); err != nil {
		t.Fatal(err)
	}
	gl, err := e.svc.Create(ctx, CreateOpts{Source: SourceGlobal, Name: "mine", Content: basicTpl})
	if err != nil || gl.Source != SourceGlobal || gl.Title != "Basic" || gl.ID == ws.ID {
		t.Fatalf("create global: %+v %v", gl, err)
	}
	if _, err := e.svc.Create(ctx, CreateOpts{Source: SourceGlobal, Name: "mine", Title: "x"}); !errors.Is(err, ErrExists) {
		t.Fatalf("duplicate: %v", err)
	}
	if _, err := e.svc.Create(ctx, CreateOpts{Source: SourceOfficial, Name: "x", Title: "x"}); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("create official: %v", err)
	}
	var inv *InvalidError
	if _, err := e.svc.Create(ctx, CreateOpts{Source: SourceGlobal, Name: "bad", Content: "no frontmatter"}); !errors.As(err, &inv) {
		t.Fatalf("create bad content: %v", err)
	}
	if _, err := os.Stat(e.globalTpl("bad", "")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a failed create left a folder")
	}

	off, _ := e.svc.Get(ctx, "", SourceOfficial, "research")
	cp, err := e.svc.Copy(ctx, CopyOpts{FromSource: SourceOfficial, Name: "research", To: SourceWorkspace, ToWorkspaceID: e.ws, NewName: "my-research"})
	if err != nil || cp.ID == off.ID || cp.From == nil || cp.From.Source != "official" || cp.From.Name != "research" || cp.From.Revision != off.Revision {
		t.Fatalf("copy: %+v %v", cp, err)
	}
	if len(cp.Jobs) != 1 || len(cp.MemorySeed) == 0 || cp.Source != SourceWorkspace {
		t.Fatalf("copied parts: %+v", cp)
	}
	if _, err := e.svc.Copy(ctx, CopyOpts{FromSource: SourceOfficial, Name: "research", To: SourceWorkspace, ToWorkspaceID: e.ws, NewName: "my-research"}); !errors.Is(err, ErrExists) {
		t.Fatalf("copy over: %v", err)
	}
	if _, err := e.svc.Copy(ctx, CopyOpts{FromSource: SourceWorkspace, FromWorkspaceID: e.ws, Name: "mine", To: SourceOfficial}); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("copy to official: %v", err)
	}
	if _, err := e.svc.Copy(ctx, CopyOpts{FromSource: SourceGlobal, Name: "none", To: SourceGlobal, NewName: "x"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("copy missing: %v", err)
	}
	if _, err := e.svc.Write(ctx, Target{Source: SourceOfficial, Name: "research"}, "x.md", []byte("x"), ""); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("write official: %v", err)
	}
	if _, err := e.svc.Remove(ctx, Target{Source: SourceOfficial, Name: "research"}, "MEMORY.md"); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("remove official: %v", err)
	}
}

func TestWriteRemove(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	tg := Target{Source: SourceWorkspace, WorkspaceID: e.ws, Name: "t"}
	e.write(e.wsTpl("t", FileTemplate), basicTpl)
	cur, _ := e.svc.Resolve(ctx, e.ws, "t")

	for _, rel := range []string{"", ".", "../x", "/etc/passwd", "a/../../x", ".hidden"} {
		if _, err := e.svc.Write(ctx, tg, rel, []byte("x"), ""); !errors.Is(err, ErrBadPath) {
			t.Errorf("Write(%q) = %v", rel, err)
		}
	}
	got, err := e.svc.Write(ctx, tg, "skills/s/SKILL.md", []byte("skill"), cur.Hash)
	if err != nil || got.Revision != 2 || !reflect.DeepEqual(got.Skills, []string{"s"}) {
		t.Fatalf("write: %+v %v", got, err)
	}
	if _, err := e.svc.Write(ctx, tg, "x.md", []byte("x"), cur.Hash); !errors.Is(err, ErrPrecondition) {
		t.Fatalf("stale If-Match: %v", err)
	}
	// TEMPLATE.md keeps its id when the new text has none.
	if got, err = e.svc.Write(ctx, tg, FileTemplate, []byte("---\ntitle: New\n---\n"), ""); err != nil || got.ID != cur.ID || got.Title != "New" {
		t.Fatalf("write TEMPLATE.md: %+v %v", got, err)
	}
	// A write that breaks TEMPLATE.md is refused.
	var inv *InvalidError
	if _, err = e.svc.Write(ctx, tg, FileTemplate, []byte("---\ncolor: red\n---\n"), ""); !errors.As(err, &inv) {
		t.Fatalf("broken TEMPLATE.md: %v", err)
	}
	if _, err = e.svc.Remove(ctx, tg, FileTemplate); !errors.As(err, &inv) {
		t.Fatalf("remove TEMPLATE.md: %v", err)
	}
	if got, err = e.svc.Remove(ctx, tg, "skills"); err != nil || len(got.Skills) != 0 {
		t.Fatalf("remove folder: %+v %v", got, err)
	}
	if _, err = e.svc.Remove(ctx, tg, "nothing.md"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("remove missing: %v", err)
	}
	if _, err = e.svc.Write(ctx, Target{Source: SourceWorkspace, WorkspaceID: e.ws, Name: "zzz"}, "a.md", nil, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("write to missing template: %v", err)
	}
	// A link in the folder is not followed.
	outside := t.TempDir()
	if err := os.Symlink(outside, e.wsTpl("t", "link")); err != nil {
		t.Fatal(err)
	}
	if _, err = e.svc.Write(ctx, tg, "link/x.md", []byte("x"), ""); !errors.Is(err, ErrBadPath) {
		t.Fatalf("write through link: %v", err)
	}
}

func TestSaveOneRevision(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	tg := Target{Source: SourceWorkspace, WorkspaceID: e.ws, Name: "t"}
	e.write(e.wsTpl("t", FileTemplate), basicTpl)
	e.write(e.wsTpl("t", "jobs/keep/JOB.md"), "---\ntitle: Keep\n---\n\nOld.\n")
	e.write(e.wsTpl("t", "jobs/gone/JOB.md"), "---\ntitle: Gone\n---\n\nBye.\n")
	e.write(e.wsTpl("t", "jobs/gone/report/trebi.json"), "{}")
	cur, err := e.svc.Resolve(ctx, e.ws, "t")
	if err != nil || cur.Revision != 1 {
		t.Fatalf("resolve: %+v %v", cur, err)
	}
	str := func(s string) *string { return &s }
	updated := e.count("template.updated")

	got, err := e.svc.Save(ctx, tg, SaveOpts{
		Content: str("---\ntitle: Basic 2\n---\n\nNew body.\n"),
		Jobs:    map[string]*string{"keep": str("---\ntitle: Keep\n---\n\nNew.\n"), "fresh": str("---\ntitle: Fresh\n---\n\nHi.\n"), "gone": nil},
		IfMatch: cur.Hash,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.Revision != 2 || got.ID != cur.ID || got.Title != "Basic 2" || len(got.Jobs) != 2 || e.count("template.updated") != updated+1 {
		t.Fatalf("save: rev %d id %s jobs %d updated %d", got.Revision, got.ID, len(got.Jobs), e.count("template.updated")-updated)
	}
	if _, err := os.Stat(e.wsTpl("t", "jobs/gone")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the removed job folder is still there")
	}
	// A stale If-Match writes nothing.
	hashBefore, _ := Hash(os.DirFS(filepath.Dir(e.wsTpl("t", FileTemplate))))
	if _, err := e.svc.Save(ctx, tg, SaveOpts{Content: str("---\ntitle: X\n---\n"), IfMatch: cur.Hash}); !errors.Is(err, ErrPrecondition) {
		t.Fatalf("stale If-Match: %v", err)
	}
	// A job file with an error writes nothing, not even the good files.
	var inv *InvalidError
	_, err = e.svc.Save(ctx, tg, SaveOpts{
		Content: str("---\ntitle: Good\n---\n"),
		Jobs:    map[string]*string{"fresh": str("---\nunknown: 1\n---\n"), "other": str("---\ntitle: O\n---\n\nx\n")},
	})
	if !errors.As(err, &inv) {
		t.Fatalf("bad job file: %v", err)
	}
	if hashAfter, _ := Hash(os.DirFS(filepath.Dir(e.wsTpl("t", FileTemplate)))); hashAfter != hashBefore {
		t.Fatal("a refused save changed files")
	}
	if _, err := e.svc.Save(ctx, tg, SaveOpts{Jobs: map[string]*string{"Bad Name": str("x")}}); !errors.Is(err, ErrBadName) {
		t.Fatalf("bad job name: %v", err)
	}
	if e.count("template.updated") != updated+1 {
		t.Fatal("a refused save emitted an event")
	}
}

func TestDeleteAndSyncAll(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.write(e.wsTpl("a", FileTemplate), basicTpl)
	e.write(e.globalTpl("b", FileTemplate), basicTpl)
	e.write(e.globalTpl("broken", FileTemplate), "no frontmatter")
	ids, err := e.svc.SyncAll(ctx)
	if err != nil || len(ids) != 7 { // 5 official, a, b
		t.Fatalf("SyncAll: %v %v", ids, err)
	}
	if ids, _ = e.svc.SyncAll(ctx); len(ids) != 0 {
		t.Fatalf("second SyncAll changed %v", ids)
	}
	a, _ := e.svc.Resolve(ctx, e.ws, "a")
	if err := os.RemoveAll(filepath.Dir(e.wsTpl("a", FileTemplate))); err != nil {
		t.Fatal(err)
	}
	if ids, _ = e.svc.SyncAll(ctx); len(ids) != 1 || ids[0] != a.ID || e.count("template.deleted") != 1 {
		t.Fatalf("after removal: %v deleted=%d", ids, e.count("template.deleted"))
	}
	if err := e.svc.Delete(ctx, Target{Source: SourceGlobal, Name: "b"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Resolve(ctx, e.ws, "b"); !errors.Is(err, ErrNotFound) || e.count("template.deleted") != 2 {
		t.Fatalf("after delete: %v", err)
	}
	if err := e.svc.Delete(ctx, Target{Source: SourceGlobal, Name: "b"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete: %v", err)
	}
	// A workspace folder that is not there does not delete its templates.
	e.write(e.wsTpl("c", FileTemplate), basicTpl)
	c, _ := e.svc.Resolve(ctx, e.ws, "c")
	if err := os.RemoveAll(e.wsDir); err != nil {
		t.Fatal(err)
	}
	if ids, _ = e.svc.SyncAll(ctx); len(ids) != 0 {
		t.Fatalf("gone workspace folder: %v", ids)
	}
	if _, err := e.svc.Snapshot(ctx, c.ID); err != nil {
		t.Fatalf("snapshot of c: %v", err)
	}
	list, err := e.svc.List(ctx, ListOpts{Source: SourceGlobal})
	if err != nil {
		t.Fatal(err)
	}
	var broken *Template
	for _, x := range list {
		if x.Name == "broken" {
			broken = x
		}
	}
	if broken == nil || broken.Issues.Err() == nil {
		t.Fatalf("broken template in the list: %+v", broken)
	}
}

// newEnv makes a store, one workspace folder and a temporary Trebi home.
func newEnv(t *testing.T) *env {
	t.Helper()
	home.SetBase(t.TempDir())
	t.Cleanup(func() { home.SetBase("") })
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	e := &env{t: t, st: st, ws: "ws_1", wsDir: t.TempDir()}
	if _, err := st.DB().Exec(`INSERT INTO workspaces (id, name, path, created_at, updated_at) VALUES (?, 'w', ?, 't', 't')`, e.ws, e.wsDir); err != nil {
		t.Fatal(err)
	}
	e.svc = New(st, fakeRoots{e.ws: e.wsDir})
	snap, keys := officialFixture(t)
	e.svc.WithOfficial(snap, keys)
	return e
}

func TestOfficialFromSnapshot(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	tree := fstest.MapFS{
		FileTemplate: {Data: []byte("---\nid: tpl_0123456789\ntitle: Inbox triage\n---\n\nSort the inbox of {{agent_title}}.\n")},
		"MEMORY.md":  {Data: []byte("# Memory\n")},
	}
	other := fstest.MapFS{FileTemplate: {Data: []byte("---\ntitle: Acme\n---\n\nText.\n")}}
	idx := registry.TemplateIndex{Entries: []registry.TemplateIndexEntry{}}
	bundles := map[string][]byte{}
	for name, c := range map[string]struct {
		tree      fs.FS
		publisher string
	}{"inbox-triage": {tree, officialPublisher}, "acme": {other, "acme"}} {
		tpl, err := LoadFS(c.tree, name)
		if err != nil {
			t.Fatal(err)
		}
		m := tpl.Manifest("1.0.0", nil)
		m.Publisher = c.publisher
		data, digest := packKeepingID(t, c.tree, m)
		bundles[name+"@1.0.0"] = data
		idx.Entries = append(idx.Entries, registry.TemplateIndexEntry{
			Name: name, Title: m.Title, Publisher: c.publisher, Latest: "1.0.0",
			Versions: []registry.IndexVersion{{Version: "1.0.0", Digest: digest}},
		})
	}
	snap, keys := signedOfficial(t, idx, bundles, registry.TemplateIndexFormat)
	e.svc.WithOfficial(snap, keys)

	got, err := e.svc.Resolve(ctx, e.ws, "inbox-triage")
	if err != nil || got.Source != SourceOfficial || !got.ReadOnly || got.Trust != TrustOfficial || got.ID != "tpl_0123456789" {
		t.Fatalf("resolve: %+v %v", got, err)
	}
	if !strings.Contains(got.Body, "Sort the inbox") || string(got.MemorySeed) != "# Memory\n" {
		t.Fatalf("text %q seed %q", got.Body, got.MemorySeed)
	}
	// Only the publisher trebi owns an official template.
	if _, err := e.svc.Resolve(ctx, e.ws, "acme"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("acme: %v", err)
	}

	// A snapshot with a wrong key gives no official template.
	_, otherKeys := signedOfficial(t, idx, bundles, registry.TemplateIndexFormat)
	e.svc.WithOfficial(snap, otherKeys)
	if _, err := e.svc.Resolve(ctx, e.ws, "inbox-triage"); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("wrong key: %v", err)
	}
}

func TestEmbeddedOfficialVerifies(t *testing.T) {
	if _, err := fs.Stat(officialFS, "official/index.json"); err != nil {
		t.Skip("internal/templates/official/index.json is not vendored yet: run scripts/vendor-templates.sh")
	}
	e := newEnv(t)
	svc := New(e.st, fakeRoots{})
	idx, bundles, err := svc.embedded()
	if err != nil {
		t.Fatalf("the embedded snapshot does not verify: %v", err)
	}
	ids := map[string]bool{}
	for _, entry := range idx.Entries {
		if entry.Publisher != officialPublisher {
			continue
		}
		data, ok := bundles[entry.Name+"@"+entry.Latest]
		if !ok {
			t.Errorf("%s: no bundle for the latest version %q", entry.Name, entry.Latest)
			continue
		}
		b, err := ReadBundle(bytes.NewReader(data))
		if err != nil {
			t.Errorf("%s: %v", entry.Name, err)
			continue
		}
		tpl, err := LoadFS(b.Tree, entry.Name)
		if err != nil || len(tpl.Issues) != 0 {
			t.Errorf("%s: %v %v", entry.Name, err, tpl.Issues)
			continue
		}
		if !ValidID(tpl.ID) || ids[tpl.ID] {
			t.Errorf("%s: id %q is bad or used twice", entry.Name, tpl.ID)
		}
		ids[tpl.ID] = true
		if len(tpl.MemorySeed) == 0 {
			t.Errorf("%s: no MEMORY.md", entry.Name)
		}
	}
	if len(ids) == 0 {
		t.Fatal("the snapshot has no official template")
	}
}

// officialFixture is a signed snapshot of the folders in
// templatestest/official, all of them from the publisher trebi.
func officialFixture(t *testing.T) (fstest.MapFS, []ed25519.PublicKey) {
	t.Helper()
	root := os.DirFS("templatestest/official")
	dirs, err := fs.ReadDir(root, ".")
	if err != nil {
		t.Fatal(err)
	}
	idx := registry.TemplateIndex{Entries: []registry.TemplateIndexEntry{}}
	bundles := map[string][]byte{}
	for _, d := range dirs {
		tree, err := fs.Sub(root, d.Name())
		if err != nil {
			t.Fatal(err)
		}
		tpl, err := LoadFS(tree, d.Name())
		if err != nil {
			t.Fatal(err)
		}
		m := tpl.Manifest("1.0.0", nil)
		m.Publisher = officialPublisher
		data, digest := packKeepingID(t, tree, m)
		bundles[d.Name()+"@1.0.0"] = data
		idx.Entries = append(idx.Entries, registry.TemplateIndexEntry{
			Name: d.Name(), Title: m.Title, Publisher: officialPublisher, Trust: "official", Tags: m.Tags, Featured: d.Name() != "blank",
			Connectors: []string{"email"}, Inputs: []registry.TemplateIndexInput{}, Jobs: []registry.TemplateIndexJob{}, Latest: "1.0.0",
			Versions: []registry.IndexVersion{{Version: "1.0.0", Digest: digest}},
		})
	}
	return signedOfficial(t, idx, bundles, registry.TemplateIndexFormat)
}

// packKeepingID packs a template folder the way the catalog does for the
// publisher trebi: TEMPLATE.md keeps its id. Pack drops the id.
func packKeepingID(t testing.TB, tree fs.FS, m Manifest) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	put := func(name string, data []byte) {
		hdr := &tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0o644, Size: int64(len(data)), ModTime: time.Unix(0, 0), Format: tar.FormatUSTAR}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	head, err := m.JSON()
	if err != nil {
		t.Fatal(err)
	}
	put("manifest.json", head)
	err = fs.WalkDir(tree, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		data, err := fs.ReadFile(tree, p)
		put("template/"+p, data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(buf.Bytes())
	return buf.Bytes(), "sha256:" + hex.EncodeToString(sum[:])
}

func TestPatchJob(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	tg := Target{Source: SourceWorkspace, WorkspaceID: e.ws, Name: "t"}
	e.write(e.wsTpl("t", FileTemplate), basicTpl)
	e.write(e.wsTpl("t", "jobs/a/JOB.md"), "---\ntitle: A\nharness: claude\nmemory: true\n---\n\nOld prompt.\n")
	cur, err := e.svc.Resolve(ctx, e.ws, "t")
	if err != nil {
		t.Fatal(err)
	}
	updated := e.count("template.updated")
	got, err := e.svc.PatchJob(ctx, tg, "a", JobPatchOpts{Fields: map[string]any{"harness": map[string]any{"model": "opus"}, "memory": nil}, IfMatch: cur.Hash})
	if err != nil {
		t.Fatal(err)
	}
	j := got.JobNamed("a")
	if j.Harness.Name != "claude" || j.Harness.Model != "opus" || j.Memory != nil || j.Prompt != "Old prompt." {
		t.Fatalf("job = %+v", j)
	}
	if got.Revision != cur.Revision+1 || e.count("template.updated") != updated+1 {
		t.Fatalf("revision %d, events %d", got.Revision, e.count("template.updated")-updated)
	}
	prompt := "New prompt."
	if got, err = e.svc.PatchJob(ctx, tg, "a", JobPatchOpts{Prompt: &prompt}); err != nil || got.JobNamed("a").Prompt != "New prompt." || got.JobNamed("a").Harness.Model != "opus" {
		t.Fatalf("prompt: %+v %v", got, err)
	}
	before, _ := os.ReadFile(e.wsTpl("t", "jobs/a/JOB.md"))
	var inv *InvalidError
	if _, err := e.svc.PatchJob(ctx, tg, "a", JobPatchOpts{Fields: map[string]any{"memory": "lots"}}); !errors.As(err, &inv) {
		t.Fatalf("bad result: %v", err)
	}
	if after, _ := os.ReadFile(e.wsTpl("t", "jobs/a/JOB.md")); !bytes.Equal(before, after) {
		t.Fatal("a refused patch wrote the file")
	}
	if _, err := e.svc.PatchJob(ctx, tg, "a", JobPatchOpts{Fields: map[string]any{"title": "X"}, IfMatch: cur.Hash}); !errors.Is(err, ErrPrecondition) {
		t.Fatalf("stale If-Match: %v", err)
	}
	if _, err := e.svc.PatchJob(ctx, tg, "none", JobPatchOpts{Fields: map[string]any{"title": "X"}}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing job: %v", err)
	}
	if _, err := e.svc.PatchJob(ctx, Target{Source: SourceOfficial, Name: "research"}, "a", JobPatchOpts{Fields: map[string]any{"title": "X"}}); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("official: %v", err)
	}
}

// stepJob is a template with one job that has the given frontmatter, and a
// second job "other".
func stepJob(fm string) fstest.MapFS {
	return fstest.MapFS{
		"TEMPLATE.md":         {Data: []byte("---\ntitle: T\ninputs:\n  - {key: goal}\ndefaults:\n  kit: {connectors: [slack]}\n---\n")},
		"jobs/j/JOB.md":       {Data: []byte("---\n" + fm + "\n---\nNotes.\n")},
		"jobs/other/JOB.md":   {Data: []byte("Do it.")},
		"jobs/other/NOTES.md": {Data: []byte("x")},
	}
}
