package secrets

import (
	"errors"
	"strings"
	"time"
)

// SourceTrebi is the id of the built-in store: the files in the secrets
// directory. A name with no binding is in this store.
const SourceTrebi = "trebi"

// RefPrefix starts an env value that names a secret.
const RefPrefix = "secret:"

// SourceState is the state of one secret source.
type SourceState string

// Source states. Only "ready" can give values.
const (
	StateReady   SourceState = "ready"
	StateLocked  SourceState = "locked"
	StateLogin   SourceState = "login"
	StateStopped SourceState = "stopped"
)

// Source kinds.
const (
	KindTrebi     = "trebi"
	KindConnector = "connector"
)

// Source is a place that holds secret values: the Trebi store or a connection
// with a secrets block.
type Source struct {
	ID         string      `json:"id"`
	Title      string      `json:"title"`
	Kind       string      `json:"kind"`
	Connector  string      `json:"connector,omitempty"`
	Version    string      `json:"version,omitempty"`
	Program    string      `json:"program,omitempty"`
	State      SourceState `json:"state"`
	Folders    []string    `json:"folders,omitempty"`
	Fields     []string    `json:"fields,omitempty"`
	HasFolders bool        `json:"has_folders"`
	// Reason tells why the state is not ready, for example "pick folders".
	Reason string `json:"reason,omitempty"`
	// CacheSeconds is how long a resolved value stays in memory. 0 means no cache.
	CacheSeconds int `json:"-"`
	// Actions holds the states that the user set for agents. A missing key is the default.
	Actions map[string]string `json:"-"`
}

// JobUse is a job that reads a secret name, and its next fire time.
type JobUse struct {
	Name     string
	NextFire time.Time
}

// Binding ties a secret name to an item of a connector source.
type Binding struct {
	Name      string    `json:"name"`
	Source    string    `json:"source"`
	Ref       string    `json:"ref"`
	Revision  int       `json:"revision"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Use says who reads or writes a secret. It goes in the activity log.
type Use struct {
	RunID       string
	JobID       string
	WorkspaceID string
	Actor       string
	// NoActivity skips the activity row of the read. A restart uses it to
	// rebuild a redactor for a read that the log already holds.
	NoActivity bool
}

// Expanded is the result of an env expansion.
type Expanded struct {
	Env map[string]string
	// Missing lists the names with no binding, no file, or no provider item.
	Missing []string
	// Used maps each name to its value. It is never stored.
	Used map[string]Secret
}

// ErrSourceLocked is the error that a LockedError unwraps to.
var ErrSourceLocked = errors.New("secret source is locked")

// LockedError says that a source cannot give values now.
type LockedError struct {
	Sources []string
	Names   []string
}

func (e *LockedError) Error() string {
	return "secret source is locked: " + strings.Join(e.Sources, ", ")
}

// Unwrap returns ErrSourceLocked.
func (e *LockedError) Unwrap() error { return ErrSourceLocked }

// Filter narrows a list of names.
type Filter struct {
	Query, Source, Folder string
	Limit                 int
	Page                  string
	Managed               bool
}

// Item is one secret name in a list.
type Item struct {
	Name        string     `json:"name"`
	Source      string     `json:"source"`
	SourceTitle string     `json:"source_title"`
	Ref         string     `json:"ref"`
	Where       string     `json:"where"`
	UsedBy      int        `json:"used_by"`
	LastUsed    *time.Time `json:"last_used,omitempty"`
	Owner       *Owner     `json:"owner,omitempty"`
	Pending     *Pending   `json:"pending,omitempty"`
}

// Page is one page of names. Next is empty on the last page.
type Page struct {
	Items []Item
	Total int
	Next  string
}

// ItemFilter narrows the items of one source.
type ItemFilter struct {
	Query, Folder string
	Limit         int
	Page          string
	// Unscoped skips the folder list. Only the user may set it, to pick folders.
	Unscoped bool
}

// SourceItem is one item in a source.
type SourceItem struct {
	Ref    string   `json:"ref"`
	Name   string   `json:"name"`
	Folder string   `json:"folder,omitempty"`
	Fields []string `json:"fields,omitempty"`
}

// ItemPage is one page of source items.
type ItemPage struct {
	Items []SourceItem
	Total int
	Next  string
}

// ErrBadPage is a page token that does not decode.
var ErrBadPage = errors.New("malformed cursor")

// Activity is one row of the secret activity log. It holds no value.
type Activity struct {
	Name   string    `json:"name"`
	Source string    `json:"source"`
	Kind   string    `json:"kind"`
	RunID  string    `json:"run_id,omitempty"`
	Actor  string    `json:"actor,omitempty"`
	At     time.Time `json:"at"`
}

// Activity kinds.
const (
	ActivityRead   = "read"
	ActivitySet    = "set"
	ActivityUpdate = "update"
	ActivityDelete = "delete"
	ActivityBind   = "bind"
	// ActivityUse is a value that went to a command through exec.
	ActivityUse = "use"
	// A request for a value, and the answer of the user.
	ActivityRequest = "request"
	ActivityApprove = "approve"
	ActivityDecline = "decline"
)

// RefName returns the secret name that env value v refers to, or false when v
// is not a reference.
func RefName(v string) (string, bool) {
	name, ok := strings.CutPrefix(v, RefPrefix)
	return name, ok && name != ""
}
