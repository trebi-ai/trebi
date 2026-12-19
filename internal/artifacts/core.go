package artifacts

import (
	core "github.com/trebi-ai/trebi-artifacts"
)

// The page host core moved to the trebi-artifacts module. The aliases keep
// the names that the rest of trebi uses.

type (
	// Kind is the content type of an artifact.
	Kind = core.Kind
	// FieldError is one validation failure.
	FieldError = core.FieldError
	// InvalidError lists the validation failures of one save.
	InvalidError = core.InvalidError
	// LimitError is a save over a limit of the store.
	LimitError = core.LimitError
	// NotDeclaredError is a use of a capability or a name that trebi.json does not declare.
	NotDeclaredError = core.NotDeclaredError
	// ColumnType is the type of a dataset column.
	ColumnType = core.ColumnType
	// Column is one column of a dataset schema.
	Column = core.Column
	// Schema lists the columns of a dataset in file order.
	Schema = core.Schema
	// File is one file of a version.
	File = core.File
	// Build is the output of one JSX build.
	Build = core.Build
	// Draft is a parsed email draft.
	Draft = core.Draft
	// Manifest is the parsed trebi.json of a bundle.
	Manifest = core.Manifest
	// ReportSpec is the report block of a doc.
	ReportSpec = core.ReportSpec
	// ReportTemplate is the files of a report in one version.
	ReportTemplate = core.ReportTemplate
	// ReportOutput is one fill of a report.
	ReportOutput = core.ReportOutput
	// RenderOptions are the options of one render.
	RenderOptions = core.RenderOptions
	// Theme changes the house style of a report page or a mail.
	Theme = core.Theme
	// DatasetSpec is one dataset entry of a manifest.
	DatasetSpec = core.DatasetSpec
	// DatasetSource is a connection source of a dataset.
	DatasetSource = core.DatasetSource
	// Param is one value that a person can change.
	Param = core.Param
	// OpRef names one connection operation.
	OpRef = core.OpRef
	// Block is one element block of a doc.
	Block = core.Block
	// Anchor points at a place in a doc.
	Anchor = core.Anchor
	// Canvas is the parsed canvas.json of a canvas.
	Canvas = core.Canvas
	// Board is one artboard of a canvas.
	Board = core.Board
	// Note is a text on the surface of a canvas.
	Note = core.Note
	// ImportMap is the import map of a React page.
	ImportMap = core.ImportMap
	// JSXBuilder compiles a React page with esbuild.
	JSXBuilder = core.JSXBuilder
)

// Kinds of an artifact.
const (
	KindMarkdown = core.KindMarkdown
	KindEmail    = core.KindEmail
	KindHTML     = core.KindHTML
	KindTable    = core.KindTable
	KindJSON     = core.KindJSON
	KindCode     = core.KindCode
	KindSVG      = core.KindSVG
	KindImage    = core.KindImage
	KindPDF      = core.KindPDF
	KindFile     = core.KindFile
	KindApp      = core.KindApp
	KindDoc      = core.KindDoc
	KindCanvas   = core.KindCanvas
)

// Types of a dataset column.
const (
	TypeString    = core.TypeString
	TypeInt64     = core.TypeInt64
	TypeFloat64   = core.TypeFloat64
	TypeBool      = core.TypeBool
	TypeDate      = core.TypeDate
	TypeTimestamp = core.TypeTimestamp
)

// Types of a report param.
const (
	ParamEnum   = core.ParamEnum
	ParamDate   = core.ParamDate
	ParamNumber = core.ParamNumber
)

// Scopes of a db collection.
const (
	// ScopeShared is a collection with one set of documents.
	ScopeShared = core.ScopeShared
	// ScopeViewer is a collection with one set for each viewer.
	ScopeViewer = core.ScopeViewer
)

const (
	// MaxGridRows is the largest table that the UI shows as a grid.
	MaxGridRows = core.MaxGridRows
	// NoteTitle and NoteText are the note kinds of a canvas.
	NoteTitle = core.NoteTitle
	NoteText  = core.NoteText
	// FromTrebi is the From value of a draft that the native channel sends.
	FromTrebi = core.FromTrebi
	// ManifestPath is the path of the manifest in a bundle.
	ManifestPath = core.ManifestPath
	// AppSchema is the schema of an app description in trebi.json.
	AppSchema = core.AppSchema
	// DefaultReportTemplate is the default path of the template of a report.
	DefaultReportTemplate = core.DefaultReportTemplate
	// ReportSchema is the default path of the schema of a report.
	ReportSchema = core.ReportSchema
	// ReportData is the default path of the data of a report.
	ReportData = core.ReportData
	// ReportLocale is the default locale of a report.
	ReportLocale = core.ReportLocale
	// DocEntry is the entry file of a doc when the manifest names none.
	DocEntry = core.DocEntry
	// CanvasEntry is the entry file of a canvas when the manifest names none.
	CanvasEntry = core.CanvasEntry
)

var (
	// ErrNotFound is an artifact, a version, or a file that does not exist.
	ErrNotFound = core.ErrNotFound
	// ErrUnauthorized is a content link that is not valid for this artifact.
	ErrUnauthorized = core.ErrUnauthorized
	// ErrForbidden is a call that the page may not make.
	ErrForbidden = core.ErrForbidden
	// ErrReportLocked is a save of a job run that changes more than the data of a report.
	ErrReportLocked = core.ErrReportLocked
)

// DetectKind finds the kind and MIME type from the file name and the first
// bytes of the content.
func DetectKind(fileName string, head []byte) (Kind, string) {
	return core.DetectKind(fileName, head)
}

// ParseDraft parses and checks an email draft.
func ParseDraft(content []byte) (Draft, []FieldError) {
	return core.ParseDraft(content)
}

// ParseManifest reads and checks a trebi.json.
func ParseManifest(data []byte) (*Manifest, []FieldError) {
	return core.ParseManifest(data)
}

// ParseDoc finds the element blocks of a doc.
func ParseDoc(src []byte) ([]Block, []FieldError) {
	return core.ParseDoc(src)
}

// ParseCanvas reads and checks a canvas.json.
func ParseCanvas(src []byte, files map[string]string) (Canvas, []FieldError) {
	return core.ParseCanvas(src, files)
}

// ParseColumnType returns the canonical form of a declared type.
func ParseColumnType(s string) (ColumnType, error) {
	return core.ParseColumnType(s)
}

// NewJSXBuilder makes a builder of React pages.
func NewJSXBuilder(m ImportMap) *JSXBuilder {
	return core.NewJSXBuilder(m)
}

// invalid is one validation failure of a save.
func invalid(field, format string, args ...any) *InvalidError {
	return core.Invalid(field, format, args...)
}
