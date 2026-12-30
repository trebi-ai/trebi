// Package cloudlink holds the published hosted-link wire shapes.
// The daemon client that speaks this contract is a separate plan.
// A shape change fails TestContractFixtures before either side deploys.
package cloudlink

import (
	"encoding/json"
	"net/url"
)

// ContractV is the wire version every frame carries.
const ContractV = 1

// Hello is the first frame on the socket. The upgrade request carries the signature.
// Caps lists optional daemon features. An absent list means none.
type Hello struct {
	V    int      `json:"v"`
	Type string   `json:"type"`
	Caps []string `json:"caps,omitempty"`
}

// Hello caps.
const (
	// CapMCP tells the cloud that remote MCP is on for this machine.
	CapMCP = "mcp"
	// CapMobile tells the cloud that phone access is on for this machine.
	CapMobile = "mobile"
	// CapShares tells the cloud that the machine answers calls of hosted shares.
	CapShares = "shares"
)

// Heartbeat re-arms the device alarm. Capabilities is set only when the
// summary changed since the last heartbeat on this socket.
type Heartbeat struct {
	V            int           `json:"v"`
	Type         string        `json:"type"`
	Capabilities *Capabilities `json:"capabilities,omitempty"`
}

// Capabilities is the summary of what the machine can run. It holds names
// and states only, never a secret.
type Capabilities struct {
	OS         string           `json:"os"`
	Arch       string           `json:"arch"`
	Version    string           `json:"version"`
	TimeZone   string           `json:"time_zone,omitempty"`
	Harnesses  []CapabilityItem `json:"harnesses"`
	Connectors []CapabilityItem `json:"connectors"`
}

// CapabilityItem is one harness or one connection. Type is the connector
// type; a harness has none.
type CapabilityItem struct {
	Name    string `json:"name"`
	Type    string `json:"type,omitempty"`
	State   string `json:"state"`
	Version string `json:"version,omitempty"`
}

// Alert is notification text plus the inbox item id, when there is one.
// Title and Subtitle are the first lines of the push, and Summary is its
// text, not a run log. ConversationID is the chat that the push opens.
// Clients limits the push to the phones with these cloud client ids. An
// absent list reaches every phone of the machine. Silent sends a push with
// no sound. Actions are the buttons of the push; the cloud shows them only
// with Clients. ApprovalID is the run approval that they answer. Mail false
// tells the cloud to send no mail. Badge is the number of unread open items
// of the person.
type Alert struct {
	V              int      `json:"v"`
	Type           string   `json:"type"`
	Cursor         string   `json:"cursor"`
	Kind           string   `json:"kind"`
	Title          string   `json:"title,omitempty"`
	Subtitle       string   `json:"subtitle,omitempty"`
	Summary        string   `json:"summary"`
	MessageID      string   `json:"message_id,omitempty"`
	ConversationID string   `json:"conversation_id,omitempty"`
	Clients        []string `json:"clients,omitempty"`
	Silent         bool     `json:"silent,omitempty"`
	Actions        []string `json:"actions,omitempty"`
	ApprovalID     string   `json:"approval_id,omitempty"`
	Mail           *bool    `json:"mail,omitempty"`
	Badge          *int     `json:"badge,omitempty"`
}

// AlertWithdraw removes a push from the phones in Clients. Path is the page
// that the push opens. Badge is the new number of unread open items.
type AlertWithdraw struct {
	V       int      `json:"v"`
	Type    string   `json:"type"`
	Cursor  string   `json:"cursor"`
	Clients []string `json:"clients"`
	Path    string   `json:"path"`
	Badge   int      `json:"badge"`
}

// The Actions of an Alert.
const (
	ActionApprove = "approve"
	ActionDeny    = "deny"
)

// Ack deletes the ingress buffer through the named id.
type Ack struct {
	V    int    `json:"v"`
	Type string `json:"type"`
	ID   string `json:"id"`
}

// RelayFrame carries opaque bytes of one phone session. The cloud does not decode them.
type RelayFrame struct {
	V     int    `json:"v"`
	Type  string `json:"type"`
	SID   string `json:"sid"`
	Bytes string `json:"bytes"`
}

// RelayOpen tells the daemon that a phone socket opened a session.
type RelayOpen struct {
	V        int    `json:"v"`
	Type     string `json:"type"`
	SID      string `json:"sid"`
	ClientID string `json:"client_id"`
}

// RelayClose ends one phone session. Either side sends it.
type RelayClose struct {
	V      int    `json:"v"`
	Type   string `json:"type"`
	SID    string `json:"sid"`
	Reason string `json:"reason"`
}

// ClientRevoked tells the daemon that the account removed a phone.
type ClientRevoked struct {
	V        int    `json:"v"`
	Type     string `json:"type"`
	ClientID string `json:"client_id"`
}

// WorkspaceTaken tells the daemon that another machine took a workspace.
type WorkspaceTaken struct {
	V           int    `json:"v"`
	Type        string `json:"type"`
	WorkspaceID string `json:"workspace_id"`
	DeviceID    string `json:"device_id"`
}

// ClaimMintRequest asks the cloud for a one-time pairing claim.
type ClaimMintRequest struct {
	Uses       int `json:"uses"`
	TTLSeconds int `json:"ttl_seconds"`
}

// Claim is the minted pairing claim.
type Claim struct {
	Claim     string `json:"claim"`
	ExpiresAt string `json:"expires_at"`
}

// PeerEnrollRequest makes this machine a client of another machine of the
// account (POST /v1/clients/peers).
type PeerEnrollRequest struct {
	Claim string `json:"claim"`
	Name  string `json:"name"`
}

// Enrollment is the client id and the client token of a new client.
type Enrollment struct {
	ClientID string `json:"client_id"`
	Token    string `json:"token"`
}

// HelloOK is the fact sheet the daemon caches. Features are a hint, not a grant.
type HelloOK struct {
	V                 int      `json:"v"`
	Type              string   `json:"type"`
	Plan              string   `json:"plan"`
	Features          []string `json:"features"`
	HeartbeatInterval int      `json:"heartbeat_interval"`
	McpURL            string   `json:"mcp_url,omitempty"`
}

// Ingress is one buffered payload. Kind email carries the email contract.
// Kind webhook carries WebhookIngress. There is no decision frame.
type Ingress struct {
	V       int             `json:"v"`
	Type    string          `json:"type"`
	ID      string          `json:"id"`
	Kind    string          `json:"kind"`
	Payload json.RawMessage `json:"payload"`
}

// Entitlement is pushed when the plan changes.
type Entitlement struct {
	V        int      `json:"v"`
	Type     string   `json:"type"`
	Plan     string   `json:"plan"`
	Features []string `json:"features"`
}

// WebhookIngress is the raw hook the daemon verifies. The cloud does not parse Body into a job.
// Handshake is true when the cloud answered the request from a handshake rule.
type WebhookIngress struct {
	V           int               `json:"v"`
	ID          string            `json:"id"`
	HookID      string            `json:"hook_id,omitempty"`
	Method      string            `json:"method"`
	Path        string            `json:"path"`
	Query       string            `json:"query,omitempty"`
	ContentType string            `json:"content_type"`
	Headers     map[string]string `json:"headers"`
	Body        string            `json:"body"`
	ReceivedAt  string            `json:"received_at"`
	Handshake   bool              `json:"handshake,omitempty"`
}

// McpRequest is one MCP HTTP POST that the cloud forwards. The cloud does
// not store or log Body. Headers keys are lowercase.
type McpRequest struct {
	V       int               `json:"v"`
	Type    string            `json:"type"`
	ID      string            `json:"id"`
	Client  string            `json:"client"`
	Scope   []string          `json:"scope"`
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
}

// ClientLabel names the OAuth client for logs: the host of a metadata URL
// client id, or the id itself.
func (f McpRequest) ClientLabel() string {
	if u, err := url.Parse(f.Client); err == nil && u.Scheme == "https" && u.Host != "" {
		return u.Host
	}
	if f.Client == "" {
		return "unknown"
	}
	return f.Client
}

// McpResponse is the daemon reply to the McpRequest with the same ID.
type McpResponse struct {
	V       int               `json:"v"`
	Type    string            `json:"type"`
	ID      string            `json:"id"`
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
}

// LoginReturn is one OAuth return page hit on the cloud. The state starts
// with the device id. The cloud does not store or log code.
type LoginReturn struct {
	V                int    `json:"v"`
	Type             string `json:"type"`
	ID               string `json:"id"`
	State            string `json:"state"`
	Code             string `json:"code,omitempty"`
	Iss              string `json:"iss,omitempty"`
	Error            string `json:"error,omitempty"`
	ErrorDescription string `json:"error_description,omitempty"`
}

// LoginResult is the daemon reply to the LoginReturn with the same ID.
type LoginResult struct {
	V       int    `json:"v"`
	Type    string `json:"type"`
	ID      string `json:"id"`
	Status  string `json:"status"` // done | failed | gone
	Title   string `json:"title,omitempty"`
	Message string `json:"message,omitempty"`
}

// Login result statuses.
const (
	LoginDone   = "done"
	LoginFailed = "failed"
	LoginGone   = "gone"
)

// ShareCall is one live call from a hosted share viewer. Call is a
// trebi-artifact/1 request. The cloud does not store or log it.
type ShareCall struct {
	V          int             `json:"v"`
	Type       string          `json:"type"`
	ID         string          `json:"id"`
	ShareID    string          `json:"share_id"`
	ArtifactID string          `json:"artifact_id"`
	Version    int             `json:"version"`
	Call       json.RawMessage `json:"call"`
}

// ShareResult is the daemon reply to the ShareCall with the same ID.
// Result is a trebi-artifact/1 response. The cloud does not store or log it.
type ShareResult struct {
	V      int             `json:"v"`
	Type   string          `json:"type"`
	ID     string          `json:"id"`
	Status string          `json:"status"` // ok | refused | error | busy
	Result json.RawMessage `json:"result,omitempty"`
	Error  *ShareError     `json:"error,omitempty"`
}

// ShareError says why a ShareResult is not ok.
type ShareError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Share result statuses.
const (
	ShareOK      = "ok"
	ShareRefused = "refused"
	ShareFailed  = "error"
	ShareBusy    = "busy"
)

// ShareRequest is the body of POST /v1/shares and PUT /v1/shares/{id}.
// Password is used only with auth kind password. It is empty on an update that keeps the password.
type ShareRequest struct {
	ArtifactID string         `json:"artifact_id"`
	Title      string         `json:"title"`
	Type       string         `json:"type"`
	Password   string         `json:"password,omitempty"`
	Follow     string         `json:"follow"` // newest | version
	Version    int            `json:"version,omitempty"`
	Data       string         `json:"data"` // copy | live
	Actions    []string       `json:"actions"`
	ExpiresAt  string         `json:"expires_at,omitempty"`
	Auth       ShareAuth      `json:"auth"`
	Files      []ShareFile    `json:"files"`
	Datasets   []ShareDataset `json:"datasets"`
	DataAt     string         `json:"data_at,omitempty"`
}

// ShareAuth is how a viewer proves access. Kind saved names a saved password
// of the machine in PasswordID.
type ShareAuth struct {
	Kind       string `json:"kind"`
	PasswordID string `json:"password_id,omitempty"`
}

// The kinds of ShareAuth.
const (
	ShareAuthNone     = "none"
	ShareAuthPassword = "password"
	ShareAuthSaved    = "saved"
)

// Codes of the saved password routes. CodeInUse is the 409 answer to a delete
// of a saved password that a share names. CodeUnknownPassword is the 400
// answer to a share whose auth.password_id is not a saved password of the machine.
const (
	CodeInUse           = "in_use"
	CodeUnknownPassword = "unknown_password"
)

// SharePasswordRequest is the body of POST /v1/shares/passwords and PUT /v1/shares/passwords/{id}.
type SharePasswordRequest struct {
	Password string `json:"password"`
}

// SharePasswordRecord is the cloud answer for a saved password. Shares lists
// each share that names it, with its new password version after a change.
type SharePasswordRecord struct {
	ID              string               `json:"id"`
	PasswordVersion int                  `json:"password_version"`
	Shares          []SharePasswordShare `json:"shares"`
}

// SharePasswordShare is one share of a saved password.
type SharePasswordShare struct {
	ID              string `json:"id"`
	PasswordVersion int    `json:"password_version"`
}

// ShareFile is one file of the shared version, stored by content hash.
type ShareFile struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	MIME   string `json:"mime"`
	Size   int64  `json:"size"`
}

// ShareDataset is one dataset of the share. IndexPath names its Parquet index file.
type ShareDataset struct {
	Name      string `json:"name"`
	IndexPath string `json:"index_path"`
	UpdatedAt string `json:"updated_at"`
}

// ShareRecord is the cloud answer to a create or an update.
type ShareRecord struct {
	ID              string `json:"id"`
	URL             string `json:"url"`
	PasswordVersion int    `json:"password_version"`
	ExpiresAt       string `json:"expires_at,omitempty"`
}

// ShareBlobsRequest is the body of POST /v1/shares/blobs/check.
type ShareBlobsRequest struct {
	SHAs []string `json:"shas"`
}

// ShareBlobsResponse lists the hashes that the cloud does not hold.
type ShareBlobsResponse struct {
	Missing []string `json:"missing"`
}

// CodeMissingBlobs is the 409 code of a share that names files the cloud lacks.
const CodeMissingBlobs = "missing_blobs"

// ShareMissingBody is the error object of a 409 missing_blobs answer.
type ShareMissingBody struct {
	Code    string   `json:"code"`
	Message string   `json:"message"`
	Missing []string `json:"missing"`
}

// ShareRuntimeRequest is the body of PUT /v1/shares/runtime/{lib}@{major}: the
// manifest of one trebi-elements build. The cloud keeps the newest version.
type ShareRuntimeRequest struct {
	Version string             `json:"version"`
	Files   []ShareRuntimeFile `json:"files"`
}

// ShareRuntimeFile is one file of a runtime build. SHA256 and Size describe
// the stored bytes. With Encoding gzip, RawSHA256 is the hash of the decoded bytes.
type ShareRuntimeFile struct {
	Path      string `json:"path"`
	SHA256    string `json:"sha256"`
	Size      int64  `json:"size"`
	Immutable bool   `json:"immutable"`
	Encoding  string `json:"encoding,omitempty"`
	RawSHA256 string `json:"raw_sha256,omitempty"`
}

// ShareRuntimeResponse is the cloud answer to a runtime publish. Updated is
// false when the cloud already holds this version or a newer one.
type ShareRuntimeResponse struct {
	Version string `json:"version"`
	Updated bool   `json:"updated"`
}
