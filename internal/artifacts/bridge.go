package artifacts

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/connectors/manifest"
)

// Protocol is the version string of every bridge frame. The contract is
// testdata/contract/CONTRACT.md.
const Protocol = "trebi-artifact/1"

// MaxDownloadBytes is the largest file that a page saves with downloads.save.
const MaxDownloadBytes = 64 << 20

// ErrUnknownProtocol is a frame with a "v" other than Protocol.
var ErrUnknownProtocol = errors.New("unknown artifact protocol version")

// Frame types.
const (
	FrameHello    = "hello"
	FrameReady    = "ready"
	FrameRequest  = "request"
	FrameResponse = "response"
	FrameError    = "error"
	FrameEvent    = "event"
	FrameCancel   = "cancel"
)

// Capability is a bridge capability that a manifest declares.
type Capability string

const (
	CapData       Capability = "data"
	CapConnectors Capability = "connectors"
	CapDB         Capability = "db"
	CapAsk        Capability = "ask"
	CapDownloads  Capability = "downloads"
)

// Event names. The daemon side or the host sends the first four to the page.
// The page sends page.error and canvas.open to the host.
const (
	EventDatasetChanged = "dataset.changed"
	EventAccessChanged  = "access.changed"
	EventTheme          = "theme"
	EventParams         = "params"
	EventPageError      = "page.error"
	EventCanvasOpen     = "canvas.open"
)

// Error codes of a bridge error frame. A code is also the code of the /v1
// error envelope of the same failure.
const (
	CodeNotDeclared    = "not_declared"
	CodePendingAccess  = "pending_access"
	CodeNotAllowed     = "not_allowed"
	CodeDenied         = "denied"
	CodeConfirmNeeded  = "confirm_required" // made by the host from a 409
	CodeOperationOff   = "operation_off"
	CodeRateLimited    = "rate_limited"
	CodeHeld           = "held"
	CodeRefused        = "refused"
	CodeInvalid        = "invalid"
	CodeOperationError = "operation_failed"
	CodeUnavailable    = "unavailable"
	CodeUnauthorized   = "unauthorized"
	CodeTooLarge       = "too_large"
	CodeConflict       = "conflict"
)

// ErrorCodes lists every error code of the protocol.
func ErrorCodes() []string {
	return []string{
		CodeNotDeclared, CodePendingAccess, CodeNotAllowed, CodeDenied, CodeConfirmNeeded,
		CodeOperationOff, CodeRateLimited, CodeHeld, CodeRefused, CodeInvalid,
		CodeOperationError, CodeUnavailable, CodeUnauthorized, CodeTooLarge, CodeConflict,
	}
}

// Head is the part that every frame has. A reader decodes it first.
type Head struct {
	V    string `json:"v"`
	Type string `json:"type"`
	ID   string `json:"id,omitempty"`
}

// Check refuses a frame with an unknown version.
func (h Head) Check() error {
	if h.V != Protocol {
		return fmt.Errorf("%w: %q", ErrUnknownProtocol, h.V)
	}
	return nil
}

// Hello is the first frame of a page. The host answers with Ready.
type Hello struct {
	V       string `json:"v"`
	Type    string `json:"type"`
	Runtime string `json:"runtime"`
}

// Ready is the answer to Hello. Capabilities lists only the declared ones.
type Ready struct {
	V            string            `json:"v"`
	Type         string            `json:"type"`
	Artifact     ReadyArtifact     `json:"artifact"`
	Capabilities []Capability      `json:"capabilities"`
	Viewer       Viewer            `json:"viewer"`
	Params       map[string]string `json:"params,omitempty"`
}

// ReadyArtifact names the artifact and the version that the page shows.
type ReadyArtifact struct {
	ID      string `json:"id"`
	Version int    `json:"version"`
	Title   string `json:"title"`
	Type    string `json:"type"`
}

// Viewer is who looks at the page. Kind is "owner" now.
type Viewer struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// Request is a call from the page. Method is the method inside Capability.
type Request struct {
	V          string          `json:"v"`
	Type       string          `json:"type"`
	ID         string          `json:"id"`
	Capability Capability      `json:"capability"`
	Method     string          `json:"method"`
	Args       json.RawMessage `json:"args,omitempty"`
}

// Response is the result of one Request.
type Response struct {
	V      string          `json:"v"`
	Type   string          `json:"type"`
	ID     string          `json:"id"`
	Result json.RawMessage `json:"result"`
}

// ErrorFrame is the failure of one Request.
type ErrorFrame struct {
	V     string      `json:"v"`
	Type  string      `json:"type"`
	ID    string      `json:"id"`
	Error BridgeError `json:"error"`
}

// BridgeError is the object of the /v1 error envelope.
type BridgeError struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details,omitempty"`
}

// Event is a message with no answer. Data depends on Name.
type Event struct {
	V    string          `json:"v"`
	Type string          `json:"type"`
	Name string          `json:"name"`
	Data json.RawMessage `json:"data,omitempty"`
}

// Cancel withdraws the Request with the same id.
type Cancel struct {
	V    string `json:"v"`
	Type string `json:"type"`
	ID   string `json:"id"`
}

// Data of the events.
type (
	DatasetChangedData struct {
		Dataset string `json:"dataset"`
		Version int    `json:"version"`
	}
	ThemeData struct {
		Mode string `json:"mode"` // light or dark
	}
	PageErrorData struct {
		Message string `json:"message"`
		Stack   string `json:"stack,omitempty"`
	}
	CanvasOpenData struct {
		Board string `json:"board"`
	}
)

// BridgeCall is the body of POST /v1/artifacts/{id}/bridge. It holds Hello or
// Request.
type BridgeCall struct {
	Cap     string   `json:"cap"`
	Hello   *Hello   `json:"hello,omitempty"`
	Request *Request `json:"request,omitempty"`
}

// ConfirmCall is the body of POST /v1/artifacts/{id}/bridge/confirm.
// Decision is once, always or deny.
type ConfirmCall struct {
	Cap       string `json:"cap"`
	ConfirmID string `json:"confirm_id"`
	Decision  string `json:"decision"`
}

// Decisions of a ConfirmCall.
const (
	DecisionOnce   = "once"
	DecisionAlways = "always"
	DecisionDeny   = "deny"
)

// ConfirmDenied is the answer to a ConfirmCall with the decision deny.
type ConfirmDenied struct {
	Decision string `json:"decision"`
}

// Confirm is in the details of a 409 confirm_required. The values come from
// the daemon. Display only repeats the hints of the page.
type Confirm struct {
	ConfirmID       string         `json:"confirm_id"`
	Title           string         `json:"title"`
	Summary         string         `json:"summary"`
	Connection      string         `json:"connection"`
	ConnectionLabel string         `json:"connection_label"`
	Operation       string         `json:"operation"`
	OperationLabel  string         `json:"operation_label"`
	Input           map[string]any `json:"input,omitempty"`
	Display         *Display       `json:"display,omitempty"`
	ExpiresAt       time.Time      `json:"expires_at"`
}

// Display holds the hints of a page for the confirm dialog.
type Display struct {
	Subject string `json:"subject,omitempty"`
	Before  string `json:"before,omitempty"`
}

// ConnectorsCallArgs is the args of connectors.call. SaveAs names a dataset
// that stores the rows of the result.
type ConnectorsCallArgs struct {
	Connection string         `json:"connection"`
	Operation  string         `json:"operation"`
	Input      map[string]any `json:"input,omitempty"`
	SaveAs     string         `json:"save_as,omitempty"`
	Display    *Display       `json:"display,omitempty"`
}

// ConnectorsCallResult is the result of connectors.call.
type ConnectorsCallResult = connectors.CallResult

// ConnectorsListResult is the result of connectors.list. The method has no
// args.
type ConnectorsListResult struct {
	Operations []DeclaredOp `json:"operations"`
}

// DeclaredOp is an operation that the manifest declares. Access is pending,
// allowed or denied. Gate is the state of the operation of the connection.
type DeclaredOp struct {
	Connection string           `json:"connection"`
	Operation  string           `json:"operation"`
	Label      string           `json:"label"`
	Write      bool             `json:"write"`
	Access     string           `json:"access"`
	Gate       manifest.OpState `json:"gate"`
}

// DBRecord is one document of a collection. The daemon takes the viewer from
// the link, so no frame has it.
type DBRecord struct {
	Collection string          `json:"collection"`
	Key        string          `json:"key"`
	Doc        json.RawMessage `json:"doc"`
	Revision   int64           `json:"revision"`
	UpdatedAt  time.Time       `json:"updated_at"`
}

// Arguments and results of the db methods.
type (
	DBGetArgs struct {
		Collection string `json:"collection"`
		Key        string `json:"key"`
	}
	// DBGetResult has a null record when the key does not exist.
	DBGetResult struct {
		Record *DBRecord `json:"record"`
	}
	// DBPutArgs creates or replaces a document. A set IfRevision must match
	// the stored revision, else the call fails with conflict. Zero means that
	// the document must not exist.
	DBPutArgs struct {
		Collection string          `json:"collection"`
		Key        string          `json:"key"`
		Doc        json.RawMessage `json:"doc"`
		IfRevision *int64          `json:"if_revision,omitempty"`
	}
	DBListArgs struct {
		Collection string `json:"collection"`
		After      string `json:"after,omitempty"`
		Limit      int    `json:"limit,omitempty"`
	}
	DBListResult struct {
		Items     []DBRecord `json:"items"`
		NextAfter string     `json:"next_after,omitempty"`
	}
	DBDeleteArgs struct {
		Collection string `json:"collection"`
		Key        string `json:"key"`
	}
	DBDeleteResult struct {
		Deleted bool `json:"deleted"`
	}
)

// Ask formats.
const (
	AskText = "text"
	AskJSON = "json"
)

// AskArgs is the args of ask.ask. Format is text or json.
type AskArgs struct {
	Prompt string          `json:"prompt"`
	Data   json.RawMessage `json:"data,omitempty"`
	Format string          `json:"format,omitempty"`
}

// AskReply has Text for the format text and JSON for the format json.
type AskReply struct {
	Text   string          `json:"text,omitempty"`
	JSON   json.RawMessage `json:"json,omitempty"`
	TookMS int64           `json:"took_ms"`
}

// Dataset is one dataset of an artifact.
type Dataset struct {
	Name     string     `json:"name"`
	Version  int        `json:"version"`
	Rows     int64      `json:"rows"`
	Bytes    int64      `json:"bytes"`
	Files    int        `json:"files"`
	AsOf     *time.Time `json:"as_of"`
	Error    string     `json:"error,omitempty"`
	Source   string     `json:"source,omitempty"`
	Refresh  string     `json:"refresh,omitempty"`
	Writable bool       `json:"writable"`
}

// DatasetVersion is one version of a dataset.
type DatasetVersion struct {
	ArtifactID string            `json:"artifact_id"`
	Name       string            `json:"name"`
	Version    int               `json:"version"`
	Reason     string            `json:"reason"`
	Actor      string            `json:"actor,omitempty"`
	Inputs     map[string]string `json:"inputs,omitempty"`
	Rows       int64             `json:"rows"`
	Bytes      int64             `json:"bytes"`
	Warnings   []string          `json:"warnings,omitempty"`
	Error      string            `json:"error,omitempty"`
	TookMS     int64             `json:"took_ms"`
	CreatedAt  time.Time         `json:"created_at"`
}

// Arguments and results of the data methods. data.list has no args.
type (
	DataListResult struct {
		Datasets []Dataset `json:"datasets"`
	}
	DataRefreshArgs struct {
		Dataset string            `json:"dataset"`
		Inputs  map[string]string `json:"inputs,omitempty"`
	}
	DataAppendArgs struct {
		Dataset string     `json:"dataset"`
		Columns []string   `json:"columns"`
		Rows    [][]string `json:"rows"`
	}
)

// DownloadsSaveArgs is the args of downloads.save. The host handles it alone.
// The content is at most MaxDownloadBytes.
type DownloadsSaveArgs struct {
	Name          string `json:"name"`
	MIME          string `json:"mime"`
	ContentBase64 string `json:"content_base64"`
}

// DownloadsSaveResult is the answer after the person chose a place.
type DownloadsSaveResult struct {
	Name  string `json:"name"`
	Bytes int64  `json:"bytes"`
}
