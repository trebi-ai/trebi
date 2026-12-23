package apps

import (
	"bytes"
	"cmp"
	"context"
	"encoding/csv"
	"encoding/json"
	"io"
	"slices"
	"strings"

	core "github.com/trebi-ai/trebi-artifacts"

	"github.com/trebi-ai/trebi/internal/apps/records"
)

// ExportFormat is the form of an export.
type ExportFormat string

// The forms of an export.
const (
	ExportCSV    ExportFormat = "csv"
	ExportJSON   ExportFormat = "json"
	ExportNDJSON ExportFormat = "ndjson"
)

// exportPage is the number of records of one read and one write.
const exportPage = 1000

// ExportOpts says what to export and who asks. Labels names the CSV columns with the field labels.
type ExportOpts struct {
	Type   string
	Format ExportFormat
	Labels bool
	Who    RecordActor
}

// Export writes all records of one type to w, oldest first, and gives their number. The access rules are those of a read. It writes nothing when the first page fails. Errors: those of Target, ErrNotAllowed, *artifacts.RateLimitError, records.ErrNoType, *records.QueryError.
func (r *Records) Export(ctx context.Context, artifactID string, o ExportOpts, w io.Writer) (int64, error) {
	t, _, err := r.open(ctx, artifactID, o.Type, o.Who, false)
	if err != nil {
		return 0, err
	}
	rt, ok := t.Spec.Type(o.Type)
	if !ok {
		return 0, records.ErrNoType
	}
	var buf bytes.Buffer
	table := csv.NewWriter(&buf)
	table.UseCRLF = true
	if !slices.Contains([]ExportFormat{ExportCSV, ExportJSON, ExportNDJSON}, o.Format) {
		return 0, &records.QueryError{Param: "format", Message: "must be csv, json, or ndjson"}
	}
	if o.Format == ExportCSV {
		if err := table.Write(exportHeader(rt, o.Labels)); err != nil {
			return 0, err
		}
	}
	var n int64
	flush := func() error {
		table.Flush()
		if buf.Len() == 0 {
			return table.Error()
		}
		_, err := w.Write(buf.Bytes())
		buf.Reset()
		return err
	}
	err = r.store.Pages(ctx, t, o.Type, exportPage, func(items []core.RecordItem) error {
		if o.Format == ExportCSV {
			n += int64(len(items))
			if err := r.csvRows(ctx, t, rt, items, table); err != nil {
				return err
			}
			return flush()
		}
		for _, item := range items {
			if err := jsonRow(&buf, o.Format, item, n == 0); err != nil {
				return err
			}
			n++
		}
		return flush()
	})
	if err != nil {
		return n, err
	}
	if o.Format == ExportJSON {
		if n == 0 {
			buf.WriteByte('[')
		}
		buf.WriteString("\n]\n")
	}
	return n, flush()
}

// jsonRow adds one record to a part of a JSON array, or as one line of NDJSON.
func jsonRow(buf *bytes.Buffer, format ExportFormat, item core.RecordItem, first bool) error {
	line, err := json.Marshal(item)
	if err != nil {
		return err
	}
	if format == ExportNDJSON {
		buf.Write(append(line, '\n'))
		return nil
	}
	sep := ",\n"
	if first {
		sep = "[\n"
	}
	buf.WriteString(sep)
	buf.Write(line)
	return nil
}

// csvRows writes one row for each record, with its id first. A link also gets the title of its record.
func (r *Records) csvRows(ctx context.Context, t records.Target, rt records.Type, items []core.RecordItem, table *csv.Writer) error {
	titles := map[string]map[string]string{} // by field
	for _, f := range rt.Fields {
		if f.Type != records.FieldLink {
			continue
		}
		var ids []any
		for _, item := range items {
			if id := exportCell(item.Fields[f.Name]); id != "" {
				ids = append(ids, id)
			}
		}
		var err error
		if titles[f.Name], err = r.store.Titles(ctx, t, f.To, ids); err != nil {
			return err
		}
	}
	for _, item := range items {
		row := []string{item.ID}
		for _, f := range rt.Fields {
			raw := item.Fields[f.Name]
			cell := exportCell(raw)
			// A number can start with -, and it is not a formula.
			if len(raw) > 0 && (raw[0] == '"' || raw[0] == '[') {
				row = append(row, noFormula(cell))
			} else {
				row = append(row, cell)
			}
			if f.Type == records.FieldLink {
				row = append(row, noFormula(titles[f.Name][cell]))
			}
		}
		if err := table.Write(row); err != nil {
			return err
		}
	}
	return nil
}

// exportHeader names the columns of a CSV export.
func exportHeader(rt records.Type, labels bool) []string {
	out := []string{"id"}
	if labels {
		out[0] = "ID"
	}
	for _, f := range rt.Fields {
		name, title := f.Name, f.Name+"_title"
		if labels {
			name = cmp.Or(f.Label, f.Name)
			title = name + " title"
		}
		out = append(out, noFormula(name))
		if f.Type == records.FieldLink {
			out = append(out, noFormula(title))
		}
	}
	return out
}

// exportCell is the text of one value in its wire form.
func exportCell(raw json.RawMessage) string {
	var text string
	var tags []string
	switch {
	case len(raw) == 0 || string(raw) == "null":
		return ""
	case json.Unmarshal(raw, &text) == nil:
		return text
	case json.Unmarshal(raw, &tags) == nil:
		return strings.Join(tags, "; ")
	}
	return string(raw)
}

// noFormula keeps a spreadsheet from reading a text as a formula.
func noFormula(s string) string {
	if s != "" && strings.ContainsRune("=+-@", rune(s[0])) {
		return "'" + s
	}
	return s
}
