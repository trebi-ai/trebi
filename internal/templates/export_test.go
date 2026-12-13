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

func TestExportVersionOrder(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.write(e.wsTpl("plain", FileTemplate), basicTpl)
	_, m, err := e.svc.Export(ctx, e.target("plain"), ExportOpts{})
	if err != nil || m.Version != "0.0.1" {
		t.Fatalf("revision version: %+v %v", m, err)
	}
	e.write(e.wsTpl("plain", PublishFileName), "version: 2.1.0\npublisher: Acme\n")
	if _, m, err = e.svc.Export(ctx, e.target("plain"), ExportOpts{}); err != nil || m.Version != "2.1.0" || m.Publisher != "Acme" {
		t.Fatalf("publish file version: %+v %v", m, err)
	}
	if _, m, err = e.svc.Export(ctx, e.target("plain"), ExportOpts{Version: "3.0.0-rc.1"}); err != nil || m.Version != "3.0.0-rc.1" {
		t.Fatalf("flag version: %+v %v", m, err)
	}
	for _, bad := range []string{"1.0", "v1.0.0", "latest", "01.0.0"} {
		if _, _, err = e.svc.Export(ctx, e.target("plain"), ExportOpts{Version: bad}); !errors.Is(err, ErrBadVersion) {
			t.Errorf("version %q: %v", bad, err)
		}
	}
	if _, _, err = e.svc.Export(ctx, e.target("missing"), ExportOpts{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
	e.write(e.wsTpl("broken", FileTemplate), "no frontmatter")
	var inv *InvalidError
	if _, _, err = e.svc.Export(ctx, e.target("broken"), ExportOpts{}); !errors.As(err, &inv) {
		t.Fatalf("broken: %v", err)
	}
	if _, _, err = e.svc.Export(ctx, Target{Source: SourceOfficial, Name: "research"}, ExportOpts{}); err != nil {
		t.Fatalf("official: %v", err)
	}
}

func TestExportTypesFromConnections(t *testing.T) {
	e := newEnv(t)
	e.svc.WithSources(Sources{Connections: fakeTypes{"gmail": {"gmail-2"}}})
	e.write(e.wsTpl("mail", FileTemplate), "---\ntitle: M\ndefaults:\n  kit:\n    connectors: [gmail-2]\n---\n\nx\n")
	_, m, err := e.svc.Export(context.Background(), e.target("mail"), ExportOpts{})
	if err != nil || !slices.Equal(m.Connectors, []ManifestConnector{{Name: "gmail-2", Type: "gmail"}}) {
		t.Fatalf("manifest %+v %v", m, err)
	}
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
