package cli

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/urfave/cli/v3"

	core "github.com/trebi-ai/trebi-artifacts"
	"github.com/trebi-ai/trebi-artifacts/elements"
)

// The --dir form of artifact export and render reads a folder with the module
// and writes a file, so it runs with the daemon down. The module owns the doc
// rules; these adapters pass the flags of trebi to its functions.

func artifactDirExport(ctx context.Context, c *cli.Command, dir string) error {
	format, out := c.String("format"), c.String("out")
	if out == "" {
		return errors.New("export --dir needs --out <file>")
	}
	switch format {
	case "md", "html", "docx", "pdf":
	default:
		return fmt.Errorf("unknown format %q; use md, html, docx, or pdf", format)
	}
	lib, err := elements.New(elements.FS())
	if err != nil {
		return err
	}
	fsys := os.DirFS(dir)
	rep, err := core.Check(ctx, fsys, core.CheckOptions{Elements: lib})
	if err != nil {
		return err
	}
	switch rep.Kind {
	case core.KindDoc, core.KindMarkdown, core.KindEmail:
	default:
		return fmt.Errorf("export needs a doc; %s is a %s bundle", dir, rep.Kind)
	}
	doc, title, err := dirDoc(fsys, rep)
	if err != nil {
		return err
	}
	src := core.ExportSource{Name: filepath.Base(dir), Title: title, Doc: doc, Files: fsys}
	if format == "pdf" {
		file, err := core.Export(ctx, src, core.ExportOptions{Format: core.ExportHTML})
		if err != nil {
			return err
		}
		if err := printPDF(file.Body, out); err != nil {
			return err
		}
	} else {
		file, err := core.Export(ctx, src, core.ExportOptions{Format: core.ExportFormat(format)})
		if err != nil {
			return err
		}
		if err := os.WriteFile(out, file.Body, 0o644); err != nil {
			return err
		}
	}
	fmt.Fprintf(outWriter(c), "wrote %s\n", out)
	return nil
}

func artifactDirRender(_ context.Context, c *cli.Command, dir string) error {
	if c.IsSet("format") && c.String("format") != "md" {
		return errors.New("--dir prints Markdown; do not use --format with it")
	}
	if c.Bool("json") {
		return errors.New("--dir prints Markdown; do not use --json with it")
	}
	fsys := os.DirFS(dir)
	m, err := dirManifest(fsys)
	if err != nil {
		return err
	}
	if m == nil || m.Report == nil {
		return fmt.Errorf("%s has no report; add a report block to %s", dir, core.ManifestPath)
	}
	t, err := core.LoadReport(fsys, *m.Report)
	if err != nil {
		return err
	}
	data, err := dirData(c.String("data"), fsys, m.Report.Data)
	if err != nil {
		return err
	}
	out, err := t.Render(data, core.RenderOptions{Field: "data"})
	if err != nil {
		return err
	}
	if out.Subject != "" {
		fmt.Fprintf(outWriter(c), "subject: %s\n", out.Subject)
	}
	if file := c.String("out"); file != "" {
		if err := os.WriteFile(file, out.Markdown, 0o644); err != nil {
			return err
		}
		fmt.Fprintf(outWriter(c), "wrote %s\n", file)
		return nil
	}
	if out.Subject != "" {
		fmt.Fprintln(outWriter(c))
	}
	_, err = outWriter(c).Write(out.Markdown)
	return err
}

// dirDoc gives the doc of a bundle and its title. A report is filled with its
// data; another doc is its entry file.
func dirDoc(fsys fs.FS, rep core.Report) ([]byte, string, error) {
	title := strings.TrimSuffix(path.Base(rep.Entry), path.Ext(rep.Entry))
	m, err := dirManifest(fsys)
	if err != nil {
		return nil, "", err
	}
	if m == nil || m.Report == nil {
		doc, err := fs.ReadFile(fsys, rep.Entry)
		return doc, title, err
	}
	t, err := core.LoadReport(fsys, *m.Report)
	if err != nil {
		return nil, "", err
	}
	data, err := dirData("", fsys, m.Report.Data)
	if err != nil {
		return nil, "", err
	}
	out, err := t.Render(data, core.RenderOptions{Field: "data"})
	if err != nil {
		return nil, "", err
	}
	return out.Markdown, cmp.Or(out.Subject, title), nil
}

// dirManifest reads trebi.json of a bundle. A missing manifest gives nil.
func dirManifest(fsys fs.FS) (*core.Manifest, error) {
	raw, err := fs.ReadFile(fsys, core.ManifestPath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	m, errs := core.ParseManifest(raw)
	if len(errs) > 0 {
		return nil, &core.InvalidError{Fields: errs}
	}
	return m, nil
}

// dirData gives the data of a report: the file of the flag, else the data file
// of the bundle. A missing data file gives no data.
func dirData(flag string, fsys fs.FS, file string) (map[string]any, error) {
	if flag != "" {
		raw, err := os.ReadFile(flag)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", flag, err)
		}
		return parseDirData(raw)
	}
	raw, err := fs.ReadFile(fsys, file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return parseDirData(raw)
}

// parseDirData reads the data of a report as a JSON object.
func parseDirData(raw []byte) (map[string]any, error) {
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, core.Invalid("data", "is not a JSON object: %s", err)
	}
	return data, nil
}

// printPDF writes the PDF of an HTML page with headless Chrome or Chromium.
// A machine with no browser gives an error that names it.
func printPDF(page []byte, out string) error {
	browser, err := findBrowser()
	if err != nil {
		return err
	}
	f, err := os.CreateTemp("", "trebi-artifact-*.html")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	if _, err := f.Write(page); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	args := []string{"--headless", "--disable-gpu", "--no-pdf-header-footer", "--print-to-pdf=" + out, "file://" + f.Name()}
	var stderr bytes.Buffer
	cmd := exec.Command(browser, args...)
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s did not print the PDF: %v: %s", browser, err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// findBrowser gives the path of Chrome or Chromium: a name of PATH, else the
// app of macOS.
func findBrowser() (string, error) {
	for _, name := range []string{"google-chrome", "chromium", "chromium-browser", "chrome"} {
		if p, err := exec.LookPath(name); err == nil {
			return p, nil
		}
	}
	if runtime.GOOS == "darwin" {
		const app = "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"
		if _, err := os.Stat(app); err == nil {
			return app, nil
		}
	}
	return "", errors.New("pdf needs Chrome or Chromium; install one, or use --format html")
}
