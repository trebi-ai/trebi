package protocol

import (
	"cmp"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// Version is the protocol name in initialize.
const Version = "trebi-connector/1"

// Env names that the daemon gives to an adapter process (the adapter
// folder contract).
const (
	EnvProtocol = "TREBI_PROTOCOL"
	EnvStateDir = "TREBI_STATE_DIR"
	EnvCacheDir = "TREBI_CACHE_DIR"
	// EnvLoginDir is set only for a separate login. A program that lists
	// login.home keeps that login in this folder, and keeps the login of
	// this machine in its own home when the env is empty.
	EnvLoginDir = "TREBI_LOGIN_DIR"
)

// FeatureLoginHome is the initialize feature of a program that keeps its
// login in its own home.
const FeatureLoginHome = "login.home"

// BaseEnv keeps the entries of environ that a connector process may see
// (D12): the user, the locale, the time zone, the proxies, and the TLS
// roots. The caller adds TMPDIR, PATH, the folders, and the inputs.
func BaseEnv(environ []string) []string {
	var out []string
	for _, kv := range environ {
		k, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		switch k {
		case "HOME", "USER", "LOGNAME", "LANG", "TZ",
			"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy",
			"SSL_CERT_FILE", "SSL_CERT_DIR":
			out = append(out, kv)
		default:
			if strings.HasPrefix(k, "LC_") {
				out = append(out, kv)
			}
		}
	}
	return out
}

// Methods of Part D. The daemon sends requests; the adapter sends the
// notifications event, status, auth/step, and auth/done.
const (
	MethodInitialize  = "initialize"
	MethodInitialized = "initialized"
	MethodPing        = "ping"
	MethodShutdown    = "shutdown"

	MethodEvent  = "event"
	MethodStatus = "status"

	MethodAuthStatus  = "auth/status"
	MethodAuthMethods = "auth/methods"
	MethodAuthBegin   = "auth/begin"
	MethodAuthSubmit  = "auth/submit"
	MethodAuthCancel  = "auth/cancel"
	MethodAuthLogout  = "auth/logout"
	MethodAuthStep    = "auth/step"
	MethodAuthDone    = "auth/done"

	MethodMessagesSend    = "messages/send"
	MethodMessagesEdit    = "messages/edit"
	MethodMessagesHistory = "messages/history"
	MethodMessagesSeen    = "messages/seen"
	MethodEventsReplay    = "events/replay"
	MethodRoomsList       = "rooms/list"
	MethodRoomsGet        = "rooms/get"
	MethodRoomsOpen       = "rooms/open"
	MethodThreadsList     = "threads/list"
	MethodThreadsCreate   = "threads/create"
	MethodThreadsArchive  = "threads/archive"
	MethodTyping          = "typing"
	MethodReactionsAdd    = "reactions/add"
	MethodReactionsRemove = "reactions/remove"
	MethodAttachmentsGet  = "attachments/get"

	// An adapter never writes a secret value to stdout, stderr, or its state
	// folder. A locked vault sends status auth_required with ReasonLocked,
	// and a method that needs the vault returns CodeAuthRequired.
	MethodSecretsResolve = "secrets/resolve"
	MethodSecretsList    = "secrets/list"
	MethodSecretsSet     = "secrets/set"
	MethodSecretsUpdate  = "secrets/update"
	MethodSecretsDelete  = "secrets/delete"

	MethodSubscriptionsOptions = "subscriptions/options"
	MethodSubscriptionsSync    = "subscriptions/sync"
	MethodSubscriptionsSubmit  = "subscriptions/submit"
	MethodWebhookReceive       = "webhook/receive"
	// NoteSubscriptionsChanged asks the daemon for a new sync. It has no
	// params.
	NoteSubscriptionsChanged = "subscriptions/changed"
)

// Subscription states.
const (
	SubscriptionPending        = "pending"
	SubscriptionActive         = "active"
	SubscriptionPolling        = "polling"
	SubscriptionActionRequired = "action_required"
	SubscriptionError          = "error"
)

// Adapter states of the status notification (Part D.4).
const (
	StateConnecting   = "connecting"
	StateConnected    = "connected"
	StateAuthRequired = "auth_required"
	StateAuthPending  = "auth_pending"
	StateRateLimited  = "rate_limited"
	StateError        = "error"
)

// Reasons of auth_required.
const (
	ReasonNone      = "none"
	ReasonExpired   = "expired"
	ReasonRevoked   = "revoked"
	ReasonLoggedOut = "logged_out"
	// ReasonMissingInput is a required input with no value (D13, D14).
	ReasonMissingInput = "missing_input"
	// ReasonLocked is a vault that the user must unlock with an existing login.
	ReasonLocked = "locked"
)

// Login step kinds.
const (
	StepQR         = "qr"
	StepDeviceCode = "device_code"
	StepURL        = "url"
	StepInput      = "input"
	StepWait       = "wait"
)

// Login method types. Trebi fixes the set; the UI shows the methods in
// this order.
const (
	LoginExisting = "existing" // a login that is on the computer of Trebi
	LoginBrowser  = "browser"  // a web page or a device code
	LoginPhone    = "phone"    // a code that the user scans or types on a phone
	LoginKey      = "key"      // a key or token that the user pastes
)

// LoginTypes lists the login method types in the order of the UI.
func LoginTypes() []string { return []string{LoginExisting, LoginBrowser, LoginPhone, LoginKey} }

// Room kinds.
const (
	RoomDM      = "dm"
	RoomGroup   = "group"
	RoomChannel = "channel"
	RoomMailbox = "mailbox"
)

// Request timeouts of Part D.1. A zero timeout means none.
const (
	DefaultTimeout = 10 * time.Second
	SendTimeout    = 30 * time.Second
	ReplayTimeout  = 60 * time.Second
	SyncTimeout    = 60 * time.Second
	SubmitTimeout  = 30 * time.Second
	FileTimeout    = 5 * time.Minute
)

// Empty is the params or result of a message with no fields.
type Empty struct{}

// DaemonInfo names the daemon build.
type DaemonInfo struct {
	Version string `json:"version"`
}

// InstanceInfo names the instance the adapter serves.
type InstanceInfo struct {
	Key       string `json:"key"`
	Name      string `json:"name"`
	Workspace string `json:"workspace,omitempty"`
}

// InitializeParams starts the session. LastEventID is the connector cursor
// of the instance, when there is one.
type InitializeParams struct {
	Protocol    string       `json:"protocol"`
	Daemon      DaemonInfo   `json:"daemon"`
	Instance    InstanceInfo `json:"instance"`
	LastEventID string       `json:"cursor,omitempty"`
	// Webhook is the hosted hook of the connection, or nil.
	Webhook *Webhook `json:"webhook,omitempty"`
}

// Webhook is the hosted URL of a connection. Secret is a suggestion for a
// platform that accepts one.
type Webhook struct {
	URL    string `json:"url"`
	Secret string `json:"secret"`
}

// AdapterInfo names the adapter build.
type AdapterInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// Account is the account the adapter is logged in to.
type Account struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

// EventDecl is one event type the adapter emits.
type EventDecl struct {
	Type string `json:"type"`
}

// Limits bound one message.
type Limits struct {
	MaxText int      `json:"max_text,omitempty"`
	Formats []string `json:"formats,omitempty"`
}

// InitializeResult is what the process delivers.
type InitializeResult struct {
	Protocol string      `json:"protocol"`
	Adapter  AdapterInfo `json:"adapter"`
	Account  *Account    `json:"account,omitempty"`
	Events   []EventDecl `json:"events"`
	Features []string    `json:"features"`
	Limits   Limits      `json:"limits"`
}

// Room is one conversation place: a channel, a group, a DM, or a mailbox.
type Room struct {
	ID             string `json:"id"`
	Name           string `json:"name,omitempty"`
	Kind           string `json:"kind,omitempty"`
	Parent         string `json:"parent,omitempty"`
	ParentID       string `json:"parent_id,omitempty"`
	LastActivityAt string `json:"last_activity_at,omitempty"`
	// Members are the people of the room, in the form of Sender.ID, without
	// the account itself. Empty means that the adapter does not know them.
	Members []string `json:"members,omitempty"`
}

// Thread is one conversation line in a room.
type Thread struct {
	ID             string   `json:"id"`
	Title          string   `json:"title,omitempty"`
	LastActivityAt string   `json:"last_activity_at,omitempty"`
	Participants   []string `json:"participants,omitempty"`
}

// Sender is who wrote an event. ID is the identity for trigger allowlists.
type Sender struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
	Self bool   `json:"self,omitempty"`
	Bot  bool   `json:"bot,omitempty"`
}

// Attachment is one file on a message.
type Attachment struct {
	ID   string `json:"id,omitempty"`
	Name string `json:"name,omitempty"`
	Mime string `json:"mime,omitempty"`
	Size int64  `json:"size,omitempty"`
	URL  string `json:"url,omitempty"`
	Path string `json:"path,omitempty"`
}

// The event types of a reaction. Both have the same data; the emoji of a
// removal can be empty.
const (
	EventReaction        = "reaction"
	EventReactionRemoved = "reaction.removed"
)

// Event is one inbound event (Part D.3). ID is the dedupe key and the
// connector cursor.
type Event struct {
	ID     string  `json:"id"`
	Type   string  `json:"type"`
	TS     string  `json:"ts"`
	Room   *Room   `json:"room"`
	Thread *Thread `json:"thread"`
	Sender *Sender `json:"sender"`
	// Text is what a person sees: the body, then the readable parts of
	// rich content, one part per line. Never raw JSON.
	Text string `json:"text,omitempty"`
	// ReplyTo is the id of the message that this message quotes or answers.
	ReplyTo     string          `json:"reply_to,omitempty"`
	Attachments []Attachment    `json:"attachments,omitempty"`
	Data        json.RawMessage `json:"data,omitempty"`
	Raw         json.RawMessage `json:"raw,omitempty"`
}

// FillReaction fills the empty text and reply_to of a reaction event from
// its data: the emoji, and the id of the message.
func (e *Event) FillReaction() {
	if (e.Type != EventReaction && e.Type != EventReactionRemoved) || len(e.Data) == 0 {
		return
	}
	var d struct {
		Emoji     string `json:"emoji"`
		MessageID string `json:"message_id"`
	}
	if json.Unmarshal(e.Data, &d) != nil {
		return
	}
	e.Text = cmp.Or(e.Text, d.Emoji)
	e.ReplyTo = cmp.Or(e.ReplyTo, d.MessageID)
}

// Status is the status notification.
type Status struct {
	State   string   `json:"state"`
	Reason  string   `json:"reason,omitempty"`
	Message string   `json:"message,omitempty"`
	Account *Account `json:"account,omitempty"`
	// Accounts has one row per account of a connection that follows
	// several accounts. One account can need a login while the others run.
	Accounts []AccountState `json:"accounts,omitempty"`
	// Links are pages of the adapter that the connector panel shows. A
	// status with no links keeps the last links; an empty list clears them.
	Links []Link `json:"links,omitempty"`
}

// LoggedOut names the accounts that need a login.
func (st Status) LoggedOut() []string {
	var out []string
	for _, a := range st.Accounts {
		if a.State == StateAuthRequired {
			out = append(out, cmp.Or(a.Name, a.ID))
		}
	}
	return out
}

// Link is one page that the adapter serves, for example its own UI.
type Link struct {
	Label string `json:"label"`
	URL   string `json:"url"`
}

// AuthStatusResult answers auth/status. Accounts has one row per account
// of a connection that follows several accounts.
type AuthStatusResult struct {
	State    string         `json:"state"`
	Account  *Account       `json:"account,omitempty"`
	Accounts []AccountState `json:"accounts,omitempty"`
}

// AccountState is the state of one account of a connection.
type AccountState struct {
	ID      string `json:"id"`
	Name    string `json:"name,omitempty"`
	State   string `json:"state"`
	Message string `json:"message,omitempty"`
}

// LoginMethod is one way to log in that the adapter offers. An unavailable
// method has a reason that the user can read.
type LoginMethod struct {
	ID        string `json:"id"`
	Type      string `json:"type"`
	Label     string `json:"label,omitempty"`
	Help      string `json:"help,omitempty"`
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
}

// AuthMethodsResult answers auth/methods.
type AuthMethodsResult struct {
	Methods []LoginMethod `json:"methods"`
}

// StepField is one field of an input step, or the pasted fallback of a url
// step. URL is a page where the user gets the value. A field with choices
// is a pick list; with multiple, the user can pick more than one.
type StepField struct {
	Name     string   `json:"name"`
	Label    string   `json:"label"`
	Secret   bool     `json:"secret,omitempty"`
	Help     string   `json:"help,omitempty"`
	URL      string   `json:"url,omitempty"`
	Choices  []Choice `json:"choices,omitempty"`
	Multiple bool     `json:"multiple,omitempty"`
	Default  Value    `json:"default,omitempty"`
}

// Choice is one item of a pick list.
type Choice struct {
	Value       string `json:"value"`
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

// Value is the answer of one field: a string, or a list of strings for a
// field with multiple. It reads both forms and writes one string when it
// holds one item.
type Value []string

// UnmarshalJSON reads a string or a list of strings.
func (v *Value) UnmarshalJSON(b []byte) error {
	var one string
	if err := json.Unmarshal(b, &one); err == nil {
		*v = Value{one}
		return nil
	}
	var list []string
	if err := json.Unmarshal(b, &list); err != nil {
		return errors.New("must be a string or a list of strings")
	}
	*v = list
	return nil
}

// MarshalJSON writes one item as a string.
func (v Value) MarshalJSON() ([]byte, error) {
	if len(v) == 1 {
		return json.Marshal(v[0])
	}
	return json.Marshal([]string(v))
}

// String returns the first item, or "".
func (v Value) String() string {
	if len(v) == 0 {
		return ""
	}
	return v[0]
}

// Step is one login step. The fields depend on the kind: an input step has
// fields, and a url step can have fields for a pasted fallback.
type Step struct {
	Kind      string      `json:"kind"`
	Data      string      `json:"data,omitempty"`
	URL       string      `json:"url,omitempty"`
	Code      string      `json:"code,omitempty"`
	Fields    []StepField `json:"fields,omitempty"`
	Message   string      `json:"message,omitempty"`
	ExpiresAt string      `json:"expires_at,omitempty"`
}

// AuthBeginParams starts a login flow with one method of auth/methods. An
// empty method lets the adapter pick the first available one.
type AuthBeginParams struct {
	Method string `json:"method,omitempty"`
}

// AuthBeginResult is the first step of the flow.
type AuthBeginResult struct {
	FlowID string `json:"flow_id"`
	Step   Step   `json:"step"`
}

// AuthSubmitParams answers an input step, or the fields of a url step.
type AuthSubmitParams struct {
	FlowID string           `json:"flow_id"`
	Fields map[string]Value `json:"fields"`
}

// AuthSubmitResult carries the next step, when the adapter knows it now.
type AuthSubmitResult struct {
	Step *Step `json:"step,omitempty"`
}

// AuthFlowParams names a flow (auth/cancel).
type AuthFlowParams struct {
	FlowID string `json:"flow_id"`
}

// AuthStepParams is the auth/step notification.
type AuthStepParams struct {
	FlowID string `json:"flow_id"`
	Step   Step   `json:"step"`
}

// AuthDoneParams is the auth/done notification.
type AuthDoneParams struct {
	FlowID  string   `json:"flow_id"`
	OK      bool     `json:"ok"`
	Account *Account `json:"account,omitempty"`
	Error   string   `json:"error,omitempty"`
}

// SendParams sends one message. Key is the outbox row id: the adapter drops
// a second send with the same key.
type SendParams struct {
	Room        string       `json:"room"`
	Thread      string       `json:"thread,omitempty"`
	Text        string       `json:"text"`
	Format      string       `json:"format"`
	ReplyTo     string       `json:"reply_to,omitempty"`
	Attachments []Attachment `json:"attachments,omitempty"`
	Key         string       `json:"key"`
}

// SendResult names the sent message.
type SendResult struct {
	MessageID string `json:"message_id"`
	Thread    string `json:"thread,omitempty"`
}

// EditParams edits a sent message.
type EditParams struct {
	Room      string `json:"room"`
	MessageID string `json:"message_id"`
	Text      string `json:"text"`
}

// HistoryParams reads older messages of a room.
type HistoryParams struct {
	Room   string `json:"room"`
	Thread string `json:"thread,omitempty"`
	Before string `json:"before,omitempty"`
	Limit  int    `json:"limit"`
}

// EventPage is a page of events.
type EventPage struct {
	Events []Event `json:"events"`
	Next   string  `json:"next,omitempty"`
}

// ReplayParams asks for the events after a connector cursor.
type ReplayParams struct {
	After string `json:"after"`
	Limit int    `json:"limit"`
}

// ReplayResult is the replay. Complete false means the cursor is too old.
type ReplayResult struct {
	Events   []Event `json:"events"`
	Complete bool    `json:"complete"`
}

// SecretsResolveParams asks for the values of adapter-owned refs.
type SecretsResolveParams struct {
	Refs []string `json:"refs"`
}

// SecretsResolveResult maps each found ref to its value.
type SecretsResolveResult struct {
	Values  map[string]string `json:"values"`
	Missing []string          `json:"missing,omitempty"` // refs with no item or field
}

// SecretsListParams searches items. Limit defaults to 25 and has a maximum
// of 100. Page is the opaque page token.
type SecretsListParams struct {
	Query   string   `json:"query,omitempty"`   // case-insensitive substring of the item name
	Folder  string   `json:"folder,omitempty"`  // folder or path prefix
	Folders []string `json:"folders,omitempty"` // folders that Trebi can reach; empty means all
	Page    string   `json:"cursor,omitempty"`
	Limit   int      `json:"limit,omitempty"`
}

// SecretItem names one item. It never holds a value.
type SecretItem struct {
	Ref    string   `json:"ref"` // owned by the adapter, with no source prefix
	Name   string   `json:"name"`
	Folder string   `json:"folder,omitempty"`
	Fields []string `json:"fields,omitempty"`
}

// SecretsPage is a page of items. Total counts all matches.
type SecretsPage struct {
	Items []SecretItem `json:"items"`
	Total int          `json:"total"`
	Next  string       `json:"next,omitempty"`
}

// SecretsSetParams makes an item, or one field of it.
type SecretsSetParams struct {
	Folder string `json:"folder,omitempty"`
	Name   string `json:"name"`
	Field  string `json:"field,omitempty"`
	Value  string `json:"value"`
}

// SecretsUpdateParams changes the value of one ref.
type SecretsUpdateParams struct {
	Ref   string `json:"ref"`
	Value string `json:"value"`
}

// SecretsDeleteParams removes one ref.
type SecretsDeleteParams struct {
	Ref string `json:"ref"`
}

// RoomsListParams searches rooms. Page is the opaque page token.
type RoomsListParams struct {
	Query string `json:"query,omitempty"`
	Kind  string `json:"kind,omitempty"`
	Page  string `json:"cursor,omitempty"`
	Limit int    `json:"limit"`
}

// RoomPage is a page of rooms.
type RoomPage struct {
	Rooms []Room `json:"rooms"`
	Next  string `json:"next,omitempty"`
}

// RoomParams names a room (rooms/get).
type RoomParams struct {
	Room string `json:"room"`
}

// RoomOpenParams opens the DM room with a user.
type RoomOpenParams struct {
	User string `json:"user"`
}

// RoomResult carries one room.
type RoomResult struct {
	Room Room `json:"room"`
}

// ThreadsListParams lists the threads of a room.
type ThreadsListParams struct {
	Room  string `json:"room"`
	Page  string `json:"cursor,omitempty"`
	Limit int    `json:"limit"`
}

// ThreadPage is a page of threads.
type ThreadPage struct {
	Threads []Thread `json:"threads"`
	Next    string   `json:"next,omitempty"`
}

// ThreadCreateParams starts a thread.
type ThreadCreateParams struct {
	Room        string `json:"room"`
	Title       string `json:"title,omitempty"`
	FromMessage string `json:"from_message,omitempty"`
}

// ThreadArchiveParams archives a thread of a room.
type ThreadArchiveParams struct {
	Room   string `json:"room"`
	Thread string `json:"thread"`
}

// ThreadResult carries one thread.
type ThreadResult struct {
	Thread Thread `json:"thread"`
}

// TypingParams shows the typing indicator.
type TypingParams struct {
	Room   string `json:"room"`
	Thread string `json:"thread,omitempty"`
}

// SeenParams marks a message as seen.
type SeenParams struct {
	Room      string `json:"room"`
	MessageID string `json:"message_id"`
}

// ReactionParams adds or removes a reaction.
type ReactionParams struct {
	Room      string `json:"room"`
	MessageID string `json:"message_id"`
	Emoji     string `json:"emoji"`
}

// AttachmentGetParams asks for one file of a message. Thread is set for a
// message in a thread.
type AttachmentGetParams struct {
	Room         string `json:"room"`
	Thread       string `json:"thread,omitempty"`
	MessageID    string `json:"message_id"`
	AttachmentID string `json:"attachment_id"`
}

// AttachmentResult carries one file. Path is a local file inside
// TREBI_STATE_DIR or TREBI_CACHE_DIR.
type AttachmentResult struct {
	Attachment Attachment `json:"attachment"`
}

// OptionsParams asks for the options of one dynamic field. Values is the
// current form, because one field can depend on another.
type OptionsParams struct {
	Field  string              `json:"field"`
	Query  string              `json:"q,omitempty"`
	Values map[string][]string `json:"values,omitempty"`
	Page   string              `json:"cursor,omitempty"`
	Limit  int                 `json:"limit"`
}

// FieldOption is one choice of a dynamic field.
type FieldOption struct {
	Value       string `json:"value"`
	Label       string `json:"label,omitempty"`
	Description string `json:"description,omitempty"`
}

// OptionPage is a page of options.
type OptionPage struct {
	Options []FieldOption `json:"options"`
	Next    string        `json:"next,omitempty"`
}

// Subscription is one thing that the user watches, on the wire.
type Subscription struct {
	ID     string              `json:"id"`
	Values map[string][]string `json:"values"`
	Types  []string            `json:"types,omitempty"`
}

// SyncParams is the full list that the platform must match.
type SyncParams struct {
	Subscriptions []Subscription `json:"subscriptions"`
}

// SubscriptionState is how the adapter serves one subscription.
type SubscriptionState struct {
	ID        string  `json:"id"`
	Title     string  `json:"title,omitempty"`
	Room      *Room   `json:"room,omitempty"`
	Mode      string  `json:"mode"`
	State     string  `json:"state"`
	Message   string  `json:"message,omitempty"`
	ExpiresAt string  `json:"expires_at,omitempty"`
	Action    *Action `json:"action,omitempty"`
}

// Action is what a person must do to finish a subscription.
type Action struct {
	Text string      `json:"text"`
	URL  string      `json:"url,omitempty"`
	Show []ShowValue `json:"show,omitempty"`
	Ask  []AskField  `json:"ask,omitempty"`
}

// ShowValue is one value that the person copies.
type ShowValue struct {
	Label  string `json:"label"`
	Value  string `json:"value"`
	Secret bool   `json:"secret,omitempty"`
}

// AskField is one field that the person fills.
type AskField struct {
	Name     string `json:"name"`
	Label    string `json:"label"`
	Help     string `json:"help,omitempty"`
	Secret   bool   `json:"secret,omitempty"`
	Required bool   `json:"required,omitempty"`
}

// SyncResult has one state for each subscription of the params, in order.
type SyncResult struct {
	Subscriptions []SubscriptionState `json:"subscriptions"`
}

// SubmitParams carries the answers of a person for one subscription.
type SubmitParams struct {
	ID     string            `json:"id"`
	Fields map[string]string `json:"fields"`
}

// WebhookRequest is one request to the hosted hook of the connection.
// Headers keys are lowercase. Handshake marks a request that the cloud
// already answered.
type WebhookRequest struct {
	ID          string            `json:"id"`
	Method      string            `json:"method"`
	Path        string            `json:"path"`
	Query       string            `json:"query,omitempty"`
	ContentType string            `json:"content_type,omitempty"`
	Headers     map[string]string `json:"headers"`
	Body        string            `json:"body"`
	ReceivedAt  string            `json:"received_at"`
	Handshake   bool              `json:"handshake,omitempty"`
}

// Timeout returns the request timeout of a method. Zero means none.
func Timeout(method string) time.Duration {
	switch method {
	case MethodMessagesSend:
		return SendTimeout
	case MethodEventsReplay:
		return ReplayTimeout
	case MethodSubscriptionsSync:
		return SyncTimeout
	case MethodSubscriptionsSubmit:
		return SubmitTimeout
	case MethodAttachmentsGet:
		return FileTimeout
	case MethodAuthBegin:
		return 0
	}
	return DefaultTimeout
}

// FeatureOf returns the feature a method needs, or "" for a core method.
func FeatureOf(method string) string {
	switch method {
	case MethodMessagesEdit:
		return "edit"
	case MethodMessagesHistory:
		return "history"
	case MethodEventsReplay:
		return "replay"
	case MethodRoomsList, MethodRoomsGet:
		return "rooms.list"
	case MethodRoomsOpen:
		return "rooms.open"
	case MethodThreadsList:
		return "threads"
	case MethodThreadsCreate:
		return "threads.create"
	case MethodThreadsArchive:
		return "threads.archive"
	case MethodAttachmentsGet:
		return "attachments.get"
	case MethodTyping:
		return "typing"
	case MethodMessagesSeen:
		return "seen"
	case MethodReactionsAdd:
		return "reactions"
	case MethodReactionsRemove:
		return "reactions.remove"
	case MethodSubscriptionsOptions, MethodSubscriptionsSync, MethodSubscriptionsSubmit:
		return "subscriptions"
	case MethodWebhookReceive:
		return "webhooks"
	case MethodSecretsResolve:
		return "secrets.resolve"
	case MethodSecretsList:
		return "secrets.list"
	case MethodSecretsSet:
		return "secrets.set"
	case MethodSecretsUpdate:
		return "secrets.update"
	case MethodSecretsDelete:
		return "secrets.delete"
	}
	return ""
}
