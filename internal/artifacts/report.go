package artifacts

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	core "github.com/trebi-ai/trebi-artifacts"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/runs"
)

// themeOf turns the style of a job into the theme of a report.
func themeOf(s job.StyleYAML) Theme {
	return Theme{Accent: s.Accent, Logo: s.Logo, Footer: s.Footer, Palette: s.Palette, Font: s.Font, Radius: s.Radius}
}

// styleOf turns the theme of a report into the style of a job.
func styleOf(t Theme) job.StyleYAML {
	return job.StyleYAML{Accent: t.Accent, Logo: t.Logo, Footer: t.Footer, Palette: t.Palette, Font: t.Font, Radius: t.Radius}
}

// report returns the report block of the manifest of h, or nil.
func (h *head) report() *ReportSpec {
	if h == nil || h.manifest == "" {
		return nil
	}
	m, _ := ParseManifest([]byte(h.manifest)) // the service wrote a valid manifest
	if m == nil {
		return nil
	}
	return m.Report
}

// applyReport guards a save that touches a report and fills the template
// into the entry of the new version.
func (s *Service) applyReport(ctx context.Context, cur *Artifact, h *head, m *Manifest, o PutOpts, set map[string]File, fresh map[string]staged) error {
	curSpec := h.report()
	var newSpec *ReportSpec
	if m != nil {
		newSpec = m.Report
	}
	if curSpec == nil && newSpec == nil {
		return nil
	}
	if err := s.guardReport(ctx, cur, curSpec, newSpec, o, fresh); err != nil {
		return err
	}
	if newSpec == nil {
		return nil
	}
	return s.renderReport(m, set, fresh, o.photos)
}

// guardReport applies decision 5. The user, the assistant, and a run of the
// agent that owns the artifact (or owns its job) change anything. A job run
// only fills the data file of an existing report.
func (s *Service) guardReport(ctx context.Context, cur *Artifact, curSpec, newSpec *ReportSpec, o PutOpts, fresh map[string]staged) error {
	switch o.Origin.RunKind {
	case runs.KindAgent:
		if cur == nil || s.agentOwns(ctx, cur, o.Origin.OwnerID) {
			return nil
		}
	case runs.KindJob:
		if curSpec != nil && newSpec != nil && o.Mode == SavePatch && len(o.Remove) == 0 && len(fresh) == 1 {
			if _, ok := fresh[curSpec.Data]; ok {
				return nil
			}
		}
	default:
		return nil
	}
	name := o.Name
	if cur != nil {
		name = cur.Name
	}
	if agent := s.OwnerAgent(ctx, cur); agent != "" {
		return fmt.Errorf("%w: ask the user, the assistant, or agent %s to change the template or the schema of %s", ErrReportLocked, agent, name)
	}
	return fmt.Errorf("%w: ask the user or the assistant to change the template or the schema of %s", ErrReportLocked, name)
}

// agentOwns reports whether agent agentID owns a, or owns the job that owns a.
func (s *Service) agentOwns(ctx context.Context, a *Artifact, agentID string) bool {
	switch a.OwnerKind {
	case OwnerAgent:
		return a.OwnerID == agentID
	case OwnerJob:
		if s.jobs == nil {
			return false
		}
		row, err := s.jobs.JobByID(ctx, a.OwnerID)
		return err == nil && row.OwnerID != "" && row.OwnerID == agentID
	}
	return false
}

// OwnerAgent is the name of the agent that owns a or its job, or "".
func (s *Service) OwnerAgent(ctx context.Context, a *Artifact) string {
	if a == nil || s.jobs == nil || a.OwnerID == "" {
		return ""
	}
	row, err := s.jobs.JobByID(ctx, a.OwnerID)
	if err != nil {
		return ""
	}
	switch a.OwnerKind {
	case OwnerAgent:
		return row.Name
	case OwnerJob:
		return row.OwnerName
	}
	return ""
}

// renderReport fills the template with the data of the set and writes the
// result as the entry. A save of the template, the schema, the example, or
// the manifest also fills the example. photos are the downloaded card photos.
func (s *Service) renderReport(m *Manifest, set map[string]File, fresh map[string]staged, photos map[string]staged) error {
	spec := *m.Report
	if _, ok := fresh[m.Entry]; ok {
		return invalid("files", "%s of a report comes from %s; change the template", m.Entry, spec.Template)
	}
	b, err := core.LoadReport(s.fileSet(set), spec)
	if err != nil {
		return err
	}
	for _, p := range []string{spec.Template, spec.Schema, spec.Example, ManifestPath} {
		if _, ok := fresh[p]; ok && p != "" {
			if errs := b.Check(); len(errs) > 0 {
				return &InvalidError{Fields: errs}
			}
			break
		}
	}
	data, err := s.reportFile(set, spec.Data)
	if err != nil {
		return err
	}
	out, err := renderReportData(b, data)
	if err != nil {
		return err
	}
	for p := range set {
		if strings.HasPrefix(p, photoPrefix) {
			delete(set, p)
			delete(fresh, p)
		}
	}
	md := out.Markdown
	if !out.NoData {
		var used []staged
		md, used = cardPhotos(md, photos)
		for _, st := range used {
			set[st.path] = File{Path: st.path, SHA256: st.sha, SizeBytes: st.size, MIME: fileMIME(st.path, st.head)}
			fresh[st.path] = st
		}
	}
	st, err := s.putBlob(m.Entry, md)
	if err != nil {
		return err
	}
	set[m.Entry] = File{Path: m.Entry, SHA256: st.sha, SizeBytes: st.size, MIME: fileMIME(m.Entry, st.head)}
	fresh[m.Entry] = st
	return nil
}

// reportFile reads one file of a report from a file set. A file that is
// not there is empty.
func (s *Service) reportFile(set map[string]File, p string) ([]byte, error) {
	if p == "" {
		return nil, nil
	}
	f, ok := set[p]
	if !ok {
		return nil, nil
	}
	return s.readBlob(f.SHA256)
}

// renderReportData fills b with raw, the data of a report. Empty data gives
// the placeholder of a report with no data.
func renderReportData(b *core.ReportTemplate, raw []byte) (ReportOutput, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return b.Render(nil, RenderOptions{})
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		return ReportOutput{}, invalid("data", "is not valid JSON: %v", err)
	}
	if data == nil {
		return ReportOutput{}, invalid("data", "is not a JSON object")
	}
	return b.Render(data, RenderOptions{})
}

// cardPhotos points the image of each card at its downloaded copy and keeps
// the address in image-source. A photo that did not download gets an empty
// image. It returns the photos that the doc uses.
func cardPhotos(md []byte, photos map[string]staged) ([]byte, []staged) {
	blocks, _ := ParseDoc(md)
	var out []byte
	var used []staged
	last := 0
	for _, b := range blocks {
		if b.Element != cardElement {
			continue
		}
		card, src, ok := cardImage(b.Body)
		if !ok {
			continue
		}
		card["image-source"] = src
		card["image"] = ""
		if st, ok := photos[src]; ok {
			card["image"] = st.path
			if !slices.ContainsFunc(used, func(u staged) bool { return u.path == st.path }) {
				used = append(used, st)
			}
		}
		body, err := reportJSON(card)
		if err != nil {
			continue
		}
		text := md[b.Start:b.End]
		first := bytes.IndexByte(text, '\n')
		closing := bytes.TrimRight(text, "\n")
		closing = closing[bytes.LastIndexByte(closing, '\n')+1:]
		out = append(out, md[last:b.Start]...)
		out = append(out, text[:first+1]...)
		out = append(out, body+"\n"...)
		out = append(out, closing...)
		if bytes.HasSuffix(text, []byte("\n")) {
			out = append(out, '\n')
		}
		last = b.End
	}
	if last == 0 {
		return md, nil
	}
	return append(out, md[last:]...), used
}

const cardElement = "t-card"

// cardImage reads the body of a card and its https image address.
func cardImage(body []byte) (map[string]any, string, bool) {
	var card map[string]any
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&card); err != nil {
		return nil, "", false
	}
	src, _ := card["image"].(string)
	if !strings.HasPrefix(src, "https://") {
		return nil, "", false
	}
	return card, src, true
}

// reportJSON writes v as JSON on one line, so a value cannot close a fence.
func reportJSON(v any) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}

// FillOpts is one fill of a report: the new data file.
type FillOpts struct {
	ID     string
	Data   []byte
	Note   string
	Origin Origin
}

// Fill saves Data as the data file of report ID, as a patch of the newest
// version. The save fills the template.
func (s *Service) Fill(ctx context.Context, o FillOpts) (Version, error) {
	a, err := s.Get(ctx, o.ID)
	if err != nil {
		return Version{}, err
	}
	spec, err := a.reportSpec()
	if err != nil {
		return Version{}, err
	}
	if !jsonObject(o.Data) {
		return Version{}, invalid("data", "is not a JSON object")
	}
	return s.Put(ctx, PutOpts{Workspace: a.Workspace, ArtifactID: a.ID, Mode: SavePatch, Note: o.Note,
		Files: []FileInput{{Path: spec.Data, Data: o.Data}}, Base: &a.LatestVersion, Origin: o.Origin})
}

// RenderOpts is one fill of a saved version that saves nothing. Version 0 is
// the newest version.
type RenderOpts struct {
	ID      string
	Version int
	Data    []byte
}

// RenderReport fills version o.Version of a report with o.Data, else with its
// data file, else with its example.
func (s *Service) RenderReport(ctx context.Context, o RenderOpts) (ReportOutput, Version, error) {
	a, err := s.Get(ctx, o.ID)
	if err != nil {
		return ReportOutput{}, Version{}, err
	}
	v, err := s.Version(ctx, a.ID, cmp.Or(o.Version, a.LatestVersion))
	if err != nil {
		return ReportOutput{}, Version{}, err
	}
	b, set, err := s.reportAt(ctx, a, v)
	if err != nil {
		return ReportOutput{}, Version{}, err
	}
	spec := v.Manifest.Report
	raw := o.Data
	if len(raw) > 0 && !jsonObject(raw) {
		return ReportOutput{}, Version{}, invalid("data", "is not a JSON object")
	}
	if len(raw) == 0 {
		if raw, err = s.reportFile(set, spec.Data); err != nil {
			return ReportOutput{}, Version{}, err
		}
		if len(bytes.TrimSpace(raw)) == 0 {
			if raw, err = s.reportFile(set, spec.Example); err != nil {
				return ReportOutput{}, Version{}, err
			}
		}
	}
	out, err := renderReportData(b, raw)
	return out, v, err
}

// reportAt loads the report files of version v of a and the file set that
// they came from.
func (s *Service) reportAt(ctx context.Context, a Artifact, v Version) (*core.ReportTemplate, map[string]File, error) {
	if v.Manifest == nil || v.Manifest.Report == nil {
		return nil, nil, invalid("artifact", "%s is not a report", a.Name)
	}
	files, err := s.versionFiles(ctx, s.st.DB(), a.ID, v.N)
	if err != nil {
		return nil, nil, err
	}
	set := make(map[string]File, len(files))
	for _, f := range files {
		set[f.Path] = f
	}
	b, err := core.LoadReport(s.fileSet(set), *v.Manifest.Report)
	return b, set, err
}

// reportSpec is the report block of the newest version of a.
func (a Artifact) reportSpec() (ReportSpec, error) {
	if a.Latest == nil || a.Latest.Manifest == nil || a.Latest.Manifest.Report == nil {
		return ReportSpec{}, invalid("artifact", "%s is not a report", a.Name)
	}
	return *a.Latest.Manifest.Report, nil
}

// IsReport reports whether the newest version of a is a report.
func (a Artifact) IsReport() bool {
	_, err := a.reportSpec()
	return err == nil
}

func jsonObject(raw []byte) bool {
	var obj map[string]any
	return json.Unmarshal(raw, &obj) == nil && obj != nil
}
