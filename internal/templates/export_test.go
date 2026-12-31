package templates

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

type fakeSecrets []string

func (f fakeSecrets) Values(context.Context) ([]string, error) { return f, nil }

type fakeTypes map[string][]string

func (f fakeTypes) ConnectionTypes(context.Context, string) (map[string][]string, error) {
	return f, nil
}

func (e *env) target(name string) Target {
	return Target{Source: SourceWorkspace, WorkspaceID: e.ws, Name: name}
}

func TestExportRefusesSecretValue(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.svc.WithSources(Sources{Secrets: fakeSecrets{"tok-1234567890", "short"}})
	e.write(e.wsTpl("leaky", FileTemplate), basicTpl)
	e.write(e.wsTpl("leaky", "skills/s/SKILL.md"), "Use the token tok-1234567890 to log in.\n")
	e.write(e.wsTpl("leaky", "skills/s/notes.txt"), "short")
	data, m, err := e.svc.Export(ctx, e.target("leaky"), ExportOpts{})
	var sec *SecretInFileError
	if !errors.As(err, &sec) || sec.Path != "skills/s/SKILL.md" || data != nil || m != nil {
		t.Fatalf("err = %v, data %d", err, len(data))
	}
	e.write(e.wsTpl("leaky", "skills/s/SKILL.md"), "Log in with the stored token.\n")
	if _, _, err = e.svc.Export(ctx, e.target("leaky"), ExportOpts{}); err != nil {
		t.Fatalf("a short value or a file outside the layout must not stop it: %v", err)
	}
	e.write(e.wsTpl("leaky", "scratch.txt"), "tok-1234567890")
	if _, _, err = e.svc.Export(ctx, e.target("leaky"), ExportOpts{}); err != nil {
		t.Fatalf("a file outside the layout is not scanned: %v", err)
	}
}

func TestExportStepJob(t *testing.T) {
	e := newEnv(t)
	for name, f := range stepJob(stepJobYAML) {
		e.write(e.wsTpl("steps", name), string(f.Data))
	}
	data, m, err := e.svc.Export(context.Background(), e.target("steps"), ExportOpts{})
	if err != nil {
		t.Fatal(err)
	}
	var needs []string
	for _, c := range m.Connectors {
		needs = append(needs, c.Name)
	}
	if want := []string{"browser", "github", "slack", "warehouse"}; !slices.Equal(needs, want) {
		t.Errorf("connectors %v, want %v", needs, want)
	}
	b, err := ReadBundle(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	tpl, err := LoadFS(b.Tree, "steps")
	if err != nil || len(tpl.JobNamed("j").Steps) != 12 {
		t.Fatalf("template %+v, %v", tpl, err)
	}
}

func TestExportToWorkspace(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.write(e.wsTpl("plain", FileTemplate), basicTpl)
	res, err := e.svc.ExportTo(ctx, e.target("plain"), ExportOpts{Version: "1.0.0"}, e.ws, "exports/plain.trebi-template")
	if err != nil || res.Path != "exports/plain.trebi-template" || res.Manifest.Version != "1.0.0" || res.Size == 0 || res.Digest == "" {
		t.Fatalf("result %+v %v", res, err)
	}
	data, err := os.ReadFile(filepath.Join(e.wsDir, "exports", "plain.trebi-template"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := ReadBundle(bytes.NewReader(data))
	if err != nil || b.Digest != res.Digest || b.Manifest.Name != "plain" {
		t.Fatalf("bundle %+v %v", b, err)
	}
	if _, err = fs.Stat(b.Tree, FileTemplate); err != nil {
		t.Fatal(err)
	}
	if _, err = e.svc.ExportTo(ctx, e.target("plain"), ExportOpts{}, e.ws, "exports/plain.trebi-template"); !errors.Is(err, ErrExists) {
		t.Fatalf("second export: %v", err)
	}
	for _, rel := range []string{"../out.trebi-template", "/abs.trebi-template", "", ".hidden/x"} {
		if _, err = e.svc.ExportTo(ctx, e.target("plain"), ExportOpts{}, e.ws, rel); !errors.Is(err, ErrBadPath) {
			t.Errorf("path %q: %v", rel, err)
		}
	}
	if _, err = e.svc.ExportTo(ctx, e.target("plain"), ExportOpts{}, "ws_none", "x.trebi-template"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown workspace: %v", err)
	}
	link := filepath.Join(e.wsDir, "linked")
	if err := os.Symlink(t.TempDir(), link); err != nil {
		t.Fatal(err)
	}
	if _, err = e.svc.ExportTo(ctx, e.target("plain"), ExportOpts{}, e.ws, "linked/x.trebi-template"); !errors.Is(err, ErrBadPath) {
		t.Fatalf("path through a link: %v", err)
	}
}
