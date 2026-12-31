package templates

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"path"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/secrets"
	"gopkg.in/yaml.v3"
)

// Files of a template folder.
const (
	FileTemplate = "TEMPLATE.md"
	FileMemory   = "MEMORY.md"
	DirJobs      = "jobs"
	DirSkills    = "skills"
	FileJob      = "JOB.md"
	FileToolbed  = "toolbed.yaml"
	fileReport   = "trebi.json"
	dirReport    = "report"
)

var (
	templateKeys = []string{"id", "title", "description", "agent_description", "icon", "tags", "inputs", "defaults", "memory", "from"}                                    //nolint:gochecknoglobals // static key list
	inputKeys    = []string{"key", "label", "type", "help", "default", "required"}                                                                                        //nolint:gochecknoglobals // static key list
	defaultsKeys = []string{"harness", "kit"}                                                                                                                             //nolint:gochecknoglobals // static key list
	kitKeys      = []string{"connectors", "skills", "skill_policy"}                                                                                                       //nolint:gochecknoglobals // static key list
	fromKeys     = []string{"source", "name", "revision", "version", "kind", "url"}                                                                                       //nolint:gochecknoglobals // static key list
	jobKeys      = []string{"title", "description", "suggested_triggers", "inputs", "steps", "outputs", "on_fail", "harness", "connectors", "skills", "memory", "report"} //nolint:gochecknoglobals // static key list
	triggerKeys  = []string{"cron", "every", "timezone"}                                                                                                                  //nolint:gochecknoglobals // static key list
	inputTypes   = []string{"string", "text", "folder", "file"}                                                                                                           //nolint:gochecknoglobals // static key list
)

// InvalidError is the error of a template folder that the loader refuses.
type InvalidError struct{ Issues job.IssueList }

func (e *InvalidError) Error() string {
	first := e.Issues.Err()
	if first == nil {
		return "template is invalid"
	}
	msg := first.Message
	if first.Path != "" {
		msg = first.Path + ": " + msg
	}
	if n := len(e.Issues.Messages(job.SeverityError)); n > 1 {
		msg += fmt.Sprintf(" (and %d more)", n-1)
	}
	return "template is invalid: " + msg
}

// loader collects the issues of one folder.
type loader struct{ issues job.IssueList }

func (l *loader) add(sev, file, key, msg string) {
	p := file
	if key != "" {
		p += ":" + key
	}
	l.issues = append(l.issues, job.Issue{Path: p, Code: job.CodeTemplateFileInvalid, Severity: sev, Message: msg})
}

func (l *loader) bad(file, key, format string, args ...any) {
	l.add(job.SeverityError, file, key, fmt.Sprintf(format, args...))
}

// LoadFS reads and checks one template folder. It writes nothing and uses
// no store. name is the folder name. On an *InvalidError the template is
// partial (name, issues, and the parts that read well), never nil.
func LoadFS(fsys fs.FS, name string) (*Template, error) { return loadFS(fsys, name, false) }

// checkKeys reports each key of the mapping that is not in allowed.
func (l *loader) checkKeys(file, path string, n *yaml.Node, allowed []string) {
	if n == nil || n.Kind != yaml.MappingNode {
		return
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if k := n.Content[i].Value; !slices.Contains(allowed, k) {
			key := k
			if path != "" {
				key = path + "." + k
			}
			l.bad(file, key, "unknown key %q; the keys are %s", k, strings.Join(allowed, ", "))
		}
	}
}

// decode decodes a node into v and reports a type error as one issue.
func (l *loader) decode(file, key string, n *yaml.Node, v any) bool {
	if n == nil {
		return true
	}
	if err := n.Decode(v); err != nil {
		msg := strings.TrimPrefix(err.Error(), "yaml: unmarshal errors:\n")
		l.bad(file, key, "%s", strings.Join(strings.Fields(strings.ReplaceAll(msg, "\n", " ")), " "))
		return false
	}
	return true
}

type fileInput struct {
	Key      string `yaml:"key"`
	Label    string `yaml:"label"`
	Type     string `yaml:"type"`
	Help     string `yaml:"help"`
	Default  string `yaml:"default"`
	Required bool   `yaml:"required"`
}

type fileTemplate struct {
	ID               string      `yaml:"id"`
	Title            string      `yaml:"title"`
	Description      string      `yaml:"description"`
	AgentDescription string      `yaml:"agent_description"`
	Icon             string      `yaml:"icon"`
	Tags             []string    `yaml:"tags"`
	Inputs           []fileInput `yaml:"inputs"`
	Memory           any         `yaml:"memory"`
	From             *From       `yaml:"from"`
}

// template reads TEMPLATE.md into t.
func (l *loader) template(t *Template, data []byte, external bool) {
	node, body, err := parseFrontmatter(data)
	if err != nil {
		l.bad(FileTemplate, "", "frontmatter: %v", err)
		return
	}
	if node == nil {
		l.bad(FileTemplate, "", "the frontmatter is missing; title is required")
		return
	}
	t.Body = strings.TrimSpace(string(body))
	l.checkKeys(FileTemplate, "", node, templateKeys)
	var f fileTemplate
	if !l.decode(FileTemplate, "", node, &f) {
		return
	}
	t.Title, t.Description, t.AgentDescription, t.Icon = strings.TrimSpace(f.Title), f.Description, f.AgentDescription, f.Icon
	if f.Tags != nil {
		t.Tags = f.Tags
	}
	if t.Title == "" {
		l.bad(FileTemplate, "title", "title is required")
	}
	if !external {
		t.ID = f.ID
		if f.ID != "" && !ValidID(f.ID) {
			l.bad(FileTemplate, "id", "id %q must look like tpl_ and 10 hex digits", f.ID)
		}
		if f.From != nil {
			l.from(t, node, f.From)
		}
	}
	switch f.Memory.(type) {
	case nil, bool:
		t.Memory = f.Memory
	default:
		l.bad(FileTemplate, "memory", "memory must be true or false")
	}
	l.inputs(t, mapGet(node, "inputs"), f.Inputs)
	l.defaults(t, mapGet(node, "defaults"))
}

// publish reads the optional trebi-template.yaml strictly.
func (l *loader) publish(t *Template, fsys fs.FS) {
	data, err := fs.ReadFile(fsys, PublishFileName)
	if err != nil {
		return
	}
	var pf PublishFile
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&pf); err != nil && !errors.Is(err, io.EOF) {
		l.bad(PublishFileName, "", "%s", strings.Join(strings.Fields(strings.ReplaceAll(err.Error(), "\n", " ")), " "))
		return
	}
	if pf.Version != "" && !semverRe.MatchString(pf.Version) {
		l.bad(PublishFileName, "version", "version %q is not a semantic version such as 1.2.0", pf.Version)
	}
	t.Publish = &pf
}

func (l *loader) from(t *Template, node *yaml.Node, f *From) {
	l.checkKeys(FileTemplate, "from", mapGet(node, "from"), fromKeys)
	if f.Source == "" || f.Name == "" {
		l.bad(FileTemplate, "from", "from needs source and name")
		return
	}
	t.From = f
}

func (l *loader) inputs(t *Template, node *yaml.Node, list []fileInput) {
	seen := map[string]bool{}
	for i, in := range list {
		key := fmt.Sprintf("inputs[%d]", i)
		if node != nil && i < len(node.Content) {
			l.checkKeys(FileTemplate, key, node.Content[i], inputKeys)
		}
		switch {
		case !inputKeyRe.MatchString(in.Key):
			l.bad(FileTemplate, key+".key", "input key %q must match [a-z_][a-z0-9_]*", in.Key)
		case seen[in.Key]:
			l.bad(FileTemplate, key+".key", "input key %q is used twice", in.Key)
		}
		seen[in.Key] = true
		if in.Type == "" {
			in.Type = "string"
		}
		if !slices.Contains(inputTypes, in.Type) {
			l.bad(FileTemplate, key+".type", "input type %q must be one of %s", in.Type, strings.Join(inputTypes, ", "))
		}
		t.Inputs = append(t.Inputs, Input(in))
	}
}

func (l *loader) defaults(t *Template, node *yaml.Node) {
	if node == nil {
		return
	}
	l.checkKeys(FileTemplate, "defaults", node, defaultsKeys)
	if h := mapGet(node, "harness"); h != nil && l.decode(FileTemplate, "defaults.harness", h, &t.Defaults.Harness) {
		if t.Defaults.Harness.Name == "" {
			l.bad(FileTemplate, "defaults.harness", "harness needs a name")
		}
	}
	kit := mapGet(node, "kit")
	if kit == nil {
		return
	}
	l.checkKeys(FileTemplate, "defaults.kit", kit, kitKeys)
	var k job.KitYAML
	if l.decode(FileTemplate, "defaults.kit", kit, &k) {
		t.Defaults.Kit = &k
	}
}

type fileJob struct {
	Title             string            `yaml:"title"`
	Description       string            `yaml:"description"`
	SuggestedTriggers []job.TriggerYAML `yaml:"suggested_triggers"`
	Inputs            job.Inputs        `yaml:"inputs"`
	Steps             job.Steps         `yaml:"steps"`
	Outputs           job.Outputs       `yaml:"outputs"`
	OnFail            job.OnFail        `yaml:"on_fail"`
	Harness           job.HarnessSpec   `yaml:"harness"`
	Connectors        any               `yaml:"connectors"`
	Skills            any               `yaml:"skills"`
	Memory            any               `yaml:"memory"`
	Report            string            `yaml:"report"`
}

// jobs reads each jobs/<job>/JOB.md.
func (l *loader) jobs(t *Template, fsys fs.FS) {
	entries, _ := fs.ReadDir(fsys, DirJobs)
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		file := path.Join(DirJobs, e.Name(), FileJob)
		if err := ValidName(e.Name()); err != nil {
			l.bad(file, "", "%s", strings.TrimPrefix(err.Error(), ErrBadName.Error()+": "))
			continue
		}
		data, err := fs.ReadFile(fsys, file)
		if err != nil {
			l.bad(file, "", "the file is missing")
			continue
		}
		sub, err := fs.Sub(fsys, path.Join(DirJobs, e.Name()))
		if err != nil {
			l.bad(file, "", "%v", err)
			continue
		}
		t.Jobs = append(t.Jobs, l.job(e.Name(), file, data, sub))
	}
	for i := range t.Jobs {
		l.steps(t, &t.Jobs[i])
	}
}

// steps checks the steps of a job as those of a normal job, with a sample
// value for each placeholder.
func (l *loader) steps(t *Template, j *Job) {
	file := path.Join(DirJobs, j.Name, FileJob)
	if j.Steps == nil {
		if len(j.Outputs) > 0 {
			l.bad(file, "outputs", "outputs needs steps")
		}
		if j.OnFail != "" {
			l.bad(file, "on_fail", "on_fail needs steps")
		}
		return
	}
	if len(j.Steps) == 0 {
		l.bad(file, "steps", "add a step, or remove steps")
	}
	if j.Harness.Name != "" {
		l.bad(file, "harness", "a step job has no harness; set the harness on the prompt step")
	}
	l.stepLinks(t, j, file)
	sample := j.Steps.MapText(func(key, text string, raw bool) string {
		if !raw {
			return placeholderRe.ReplaceAllString(text, "sample $1")
		}
		if m := placeholderRe.FindString(text); m != "" {
			l.bad(file, key, "%s does not work here; use an input of the step", m)
		}
		return text
	})
	probe := job.Job{Kind: "job", Runtime: job.RuntimeSteps, Owner: j.Name, Inputs: j.Inputs,
		Steps: sample, Outputs: j.Outputs, OnFail: j.OnFail}
	for _, is := range probe.Issues(false) {
		if is.Severity == job.SeverityError && !strings.HasPrefix(is.Path, "inputs.") { // job() reports the inputs
			l.bad(file, is.Path, "%s", is.Message)
		}
	}
}

// stepLinks checks what the steps use outside themselves: a file, a job, a
// connection, and a secret. A template step gets no approval, so it reads no
// secret.
func (l *loader) stepLinks(t *Template, j *Job, file string) {
	connections := []string{job.EmailConnector, job.RecordsConnector, job.NotifyConnector}
	if d, err := job.JobLinkDefaults(j.Harness, j.Connectors, j.Skills); err == nil {
		connections = append(connections, d.Connectors...)
	}
	connections = append(connections, job.KitLinkDefaults(t.Defaults.Harness, t.Defaults.Kit).Connectors...)
	for _, s := range j.Steps.All() {
		bad := func(key, format string, args ...any) {
			l.bad(file, "steps."+s.ID+"."+key, "step "+s.ID+": "+format, args...)
		}
		if s.PromptFile != "" {
			bad("prompt_file", "a template step cannot read a prompt file; use prompt")
		}
		if s.Job != "" && t.JobNamed(s.Job) == nil {
			bad("job", "the job %q is not in this template", s.Job)
		}
		if s.Connection != "" && !slices.Contains(connections, s.Connection) {
			bad("connection", "the connection %q is not in the connectors of the job or the template", s.Connection)
		}
		refs, _ := job.Command(s.Run).Refs()
		for _, r := range refs {
			if r.Scope == "secrets" {
				bad("run", "a template step cannot read the secret %s", r.Path)
			}
		}
		for _, k := range slices.Sorted(maps.Keys(s.Env)) {
			if name, ok := secrets.RefName(s.Env[k]); ok {
				bad("env."+k, "a template step cannot read the secret %s", name)
			}
		}
	}
}

func (l *loader) job(name, file string, data []byte, dir fs.FS) Job {
	j := Job{Name: name, Title: name, SuggestedTriggers: []job.TriggerYAML{}}
	node, body, err := parseFrontmatter(data)
	if err != nil {
		l.bad(file, "", "frontmatter: %v", err)
	}
	j.Prompt = strings.TrimSpace(string(body))
	j.Hash, _ = Hash(dir)
	if node == nil {
		return j
	}
	l.checkKeys(file, "", node, jobKeys)
	var f fileJob
	if !l.decode(file, "", node, &f) {
		return j
	}
	if f.Title != "" {
		j.Title = f.Title
	}
	j.Description, j.Inputs, j.Harness, j.Connectors, j.Skills = f.Description, f.Inputs, f.Harness, f.Connectors, f.Skills
	j.Steps, j.Outputs, j.OnFail = f.Steps, f.Outputs, f.OnFail
	for _, in := range j.Inputs {
		if err := in.Validate(); err != nil {
			l.bad(file, "inputs."+in.Name, "%v", err)
		}
	}
	switch v := f.Memory.(type) {
	case nil:
	case bool:
		j.Memory = &v
	default:
		l.bad(file, "memory", "memory must be true or false")
	}
	l.triggers(&j, file, mapGet(node, "suggested_triggers"), f.SuggestedTriggers)
	l.list(file, "connectors", j.Connectors)
	l.list(file, "skills", j.Skills)
	l.report(&j, file, f.Report, dir)
	return j
}

func (l *loader) list(file, key string, v any) {
	if _, ok := v.([]any); v != nil && !ok {
		l.bad(file, key, "%s must be a list", key)
	}
}

func (l *loader) triggers(j *Job, file string, node *yaml.Node, list []job.TriggerYAML) {
	for i, tr := range list {
		key := fmt.Sprintf("suggested_triggers[%d]", i)
		if node != nil && i < len(node.Content) {
			l.checkKeys(file, key, node.Content[i], triggerKeys)
		}
		if (tr.Cron == "") == (tr.Every == "") {
			l.bad(file, key, "a suggested trigger needs exactly one of cron and every")
		}
		if tr.Timezone != "" {
			if _, err := time.LoadLocation(tr.Timezone); err != nil {
				l.bad(file, key+".timezone", "timezone %q is not an IANA name", tr.Timezone)
			}
		}
	}
	if list != nil {
		j.SuggestedTriggers = list
	}
}

// report resolves the report folder of a job: the named folder, else
// report when report/trebi.json exists.
func (l *loader) report(j *Job, file, named string, dir fs.FS) {
	if named == "" {
		if _, err := fs.Stat(dir, path.Join(dirReport, fileReport)); err == nil {
			j.Report = dirReport
		}
		return
	}
	clean := path.Clean(named)
	if path.IsAbs(clean) || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		l.bad(file, "report", "report %q must name a folder inside the job folder", named)
		return
	}
	j.Report = clean
	if info, err := fs.Stat(dir, clean); err != nil || !info.IsDir() {
		l.add(job.SeverityWarning, file, "report", fmt.Sprintf("the report folder %q does not exist", clean))
	}
}

// Hash returns the content hash of a template folder: sha256 over the sorted
// pairs of relative path and bytes of all regular files. A name that starts
// with a dot is not in it.
func Hash(fsys fs.FS) (string, error) {
	var files []string
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p != "." && strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if info, err := fs.Stat(fsys, p); err == nil && info.Mode().IsRegular() {
			files = append(files, p)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Strings(files)
	h := sha256.New()
	for _, p := range files {
		data, err := fs.ReadFile(fsys, p)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%s\x00%d\x00", p, len(data))
		h.Write(data)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// loadFS is LoadFS. external is true for an origin that gives the id: the
// id and from keys of the file then do not count.
func loadFS(fsys fs.FS, name string, external bool) (*Template, error) {
	l := &loader{}
	t := &Template{Name: name, Inputs: []Input{}, Tags: []string{}, Jobs: []Job{}, Skills: []string{}}
	if err := ValidName(name); err != nil {
		l.bad(FileTemplate, "", "%s", strings.TrimPrefix(err.Error(), ErrBadName.Error()+": "))
	}
	data, err := fs.ReadFile(fsys, FileTemplate)
	if err != nil {
		l.bad(FileTemplate, "", "the file is missing")
		return t, &InvalidError{Issues: l.issues}
	}
	t.Markdown = string(data)
	l.template(t, data, external)
	if seed, err := fs.ReadFile(fsys, FileMemory); err == nil {
		t.MemorySeed = seed
	}
	t.Skills = skillNames(fsys)
	if data, err := fs.ReadFile(fsys, FileToolbed); err == nil {
		var doc struct {
			Needs []string       `yaml:"needs"`
			Tools map[string]any `yaml:"tools"`
		}
		if yaml.Unmarshal(data, &doc) == nil {
			set := map[string]bool{}
			for _, n := range doc.Needs {
				if strings.TrimSpace(n) != "" {
					set[n] = true
				}
			}
			for n := range doc.Tools {
				if strings.TrimSpace(n) != "" {
					set[n] = true
				}
			}
			if len(set) > 0 {
				t.Tools = make([]string, 0, len(set))
				for n := range set {
					t.Tools = append(t.Tools, n)
				}
				slices.Sort(t.Tools)
			}
		}
	}
	l.publish(t, fsys)
	l.jobs(t, fsys)
	if t.Hash, err = Hash(fsys); err != nil {
		l.bad("", "", "read the folder: %v", err)
	}
	t.Issues = l.issues
	if t.Issues.Err() != nil {
		return t, &InvalidError{Issues: t.Issues}
	}
	return t, nil
}

// splitFrontmatter returns the frontmatter text and the body. has is false
// when the data has no frontmatter block.
func splitFrontmatter(data []byte) (fm, body []byte, has bool) {
	rest, ok := bytes.CutPrefix(data, []byte("---"))
	if !ok {
		return nil, data, false
	}
	first, rest, _ := bytes.Cut(rest, []byte("\n"))
	if len(bytes.TrimSpace(first)) > 0 {
		return nil, data, false
	}
	var block []byte
	for len(rest) > 0 {
		line, tail, _ := bytes.Cut(rest, []byte("\n"))
		if string(bytes.TrimRight(line, " \t\r")) == "---" {
			return block, tail, true
		}
		block = append(block, line...)
		block = append(block, '\n')
		rest = tail
	}
	return nil, data, false
}

// parseFrontmatter reads the frontmatter block into a mapping node.
func parseFrontmatter(data []byte) (*yaml.Node, []byte, error) {
	fm, body, has := splitFrontmatter(data)
	if !has {
		return nil, body, nil
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(fm, &doc); err != nil {
		return nil, body, err
	}
	if doc.Kind == 0 {
		return nil, body, nil
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, body, errors.New("the frontmatter must be a map")
	}
	return doc.Content[0], body, nil
}

func mapGet(n *yaml.Node, key string) *yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

func skillNames(fsys fs.FS) []string {
	entries, _ := fs.ReadDir(fsys, DirSkills)
	out := []string{}
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if _, err := fs.Stat(fsys, path.Join(DirSkills, e.Name(), "SKILL.md")); err == nil {
			out = append(out, e.Name())
		}
	}
	return out
}
