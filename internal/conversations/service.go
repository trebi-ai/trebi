// Package conversations owns conversation CRUD, messages, and channel pointers.
package conversations

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/oklog/ulid/v2"
	"github.com/trebi-ai/trebi/internal/assistant/wire"
	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/dispatch"
	"github.com/trebi-ai/trebi/internal/journal"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/uploads"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

const (
	ChannelUI        = "ui"
	ChannelCLI       = "cli"
	ChannelEmail     = "email"
	ChannelAssistant = "assistant"
	ChannelAgent     = "agent"
	ChannelApp       = "app" // a thread of an app; lists leave it out

	RoleUser      = "user"
	RoleAssistant = "assistant"
	RoleSystem    = "system"

	DeliveryInjected = "injected"
	DeliveryQueued   = "queued"

	defaultRecapN   = 10
	titleMaxRunes   = 60
	previewMaxRunes = 140

	// spokenSQL keeps the messages of a person or an agent.
	spokenSQL = `role IN ('` + RoleUser + `','` + RoleAssistant + `')`
)

var (
	ErrNotFound         = errors.New("not found")
	ErrConflict         = errors.New("conflict")
	ErrValidation       = errors.New("validation")
	ErrOperatorConflict = fmt.Errorf("%w: channel belongs to a different operator", ErrConflict)
	ErrNothingRuns      = errors.New("nothing runs in this chat")
	ErrNothingUnread    = errors.New("no message waits in this chat")
	errPowerAssistant   = fmt.Errorf("%w: power applies only to the chat of an agent", ErrValidation)
)

// Conversation is the §3.11 wire struct plus workspace/key for the lane.
type Conversation struct {
	ID             string                `json:"id"`
	Workspace      string                `json:"workspace"`
	Key            string                `json:"key"`
	Title          string                `json:"title"`
	OriginChannel  string                `json:"origin_channel"`
	OperatorID     string                `json:"operator_id,omitempty"`
	OperatorName   string                `json:"operator_name,omitempty"`
	JobID          string                `json:"job_id,omitempty"`   // the newest job run in the chat
	JobName        string                `json:"job_name,omitempty"` // its job index name
	Summary        string                `json:"summary,omitempty"`
	CreatedAt      time.Time             `json:"created_at"`
	UpdatedAt      time.Time             `json:"updated_at"`
	LastActivityAt *time.Time            `json:"last_activity_at,omitempty"`
	Channels       []ConversationChannel `json:"channels,omitempty"`
	RunCount       int                   `json:"run_count,omitempty"`
	Revision       int64                 `json:"revision"`
	// Power is on when the chat uses the power model of its harness. Only
	// the chat of an agent has it.
	Power bool `json:"power"`
	// Shared is true when a room of the conversation is shared with the
	// household. It also opens the earlier rows.
	Shared bool `json:"shared"`
	// Pinned, Archived, and Unread are the marks of the reader. LoadMarks
	// sets them.
	Pinned   bool `json:"pinned"`
	Archived bool `json:"archived"`
	Unread   bool `json:"unread"`
	// Preview is the start of the last message on one line. List sets it.
	Preview string `json:"preview,omitempty"`
	// People are the persons that the thread is shared with.
	People []string `json:"people,omitempty"`
	// AudienceID is the viewer of the conversation at its last row. It is
	// not on the wire.
	AudienceID string `json:"-"`
}

// TakesResultsOf reports whether the jobs of an agent can post in the thread:
// a thread of the workspace that no other agent operates, and not an app chat.
func (c *Conversation) TakesResultsOf(workspaceID, agent string) bool {
	return c.Workspace == workspaceID && c.OriginChannel != ChannelApp &&
		(c.OperatorID == "" || strings.EqualFold(c.OperatorName, agent))
}

// attrs are the bus attributes of a created or updated conversation.
func (c *Conversation) attrs() map[string]string {
	return map[string]string{"channel": c.OriginChannel}
}

// ConversationChannel is one window onto a conversation.
type ConversationChannel struct {
	Address
	CreatedAt time.Time `json:"created_at,omitempty"`
}

// Address is one place a conversation lives: a connector instance, a room,
// and a thread. An empty instance is the connector itself (cli, ui, email,
// or the global instance of a connector).
type Address struct {
	Connector string `json:"connector"`
	Instance  string `json:"instance,omitempty"`
	Room      string `json:"room"`
	Thread    string `json:"thread,omitempty"`
}

// Message is one durable chat row.
type Message struct {
	ID             string `json:"id"`
	ConversationID string `json:"conversation_id"`
	Role           string `json:"role"`
	Address
	Text           string `json:"text"`
	RunID          string `json:"run_id,omitempty"`
	TurnIndex      *int   `json:"turn_index,omitempty"`
	IdempotencyKey string `json:"idempotency_key,omitempty"`
	// HopID is the agent chain hop that this message carries.
	HopID string `json:"hop_id,omitempty"`
	// Attachments are the upload ids of the images of a user message, and
	// Files are its other files.
	Attachments []string        `json:"attachments,omitempty"`
	Files       []uploads.Media `json:"files,omitempty"`
	Delivery    *Delivery       `json:"delivery,omitempty"`
	// Sender and Media are the person and the files of a channel message.
	// Channel is the title of its connection, which the API fills.
	Sender    string          `json:"sender,omitempty"`
	Channel   string          `json:"channel,omitempty"`
	Media     []uploads.Media `json:"media,omitempty"`
	Reactions []Reaction      `json:"reactions,omitempty"`
	CreatedAt time.Time       `json:"created_at"`
}

// Delivery marks one assistant turn that also went out by mail (plan
// 2026-09-19 I.2). Email fills it at read time; it is never stored.
type Delivery struct {
	Channel   string `json:"channel"`
	MessageID string `json:"message_id"`
	SentAt    string `json:"sent_at"`
}

// Pointer is a channel's active conversation.
type Pointer struct {
	Address
	ConversationID string    `json:"conversation_id"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// CreateOpts is POST /v1/conversations.
type CreateOpts struct {
	Workspace     string
	OperatorID    string
	Title         string
	OriginChannel string
	Activate      *Address // points this channel at the new conversation
	// Key is the stable key of the conversation. Empty makes a ULID. A key
	// that exists gives ErrConflict.
	Key   string
	Power bool
}

// PatchOpts is PATCH /v1/conversations/{id}. Nil fields are left unchanged.
type PatchOpts struct {
	Title    *string
	Summary  *string
	Power    *bool
	Revision int64 // 0 skips the conflict check
}

// ListOpts filters conversation lists.
type ListOpts struct {
	Workspace  string
	OperatorID string
	Channel    string
	Limit      int
	Cursor     string
	// Query keeps the threads with the text in the title or in a message.
	Query string
	// Visible keeps the conversations that the reader may read; nil keeps all.
	Visible *audience.Visibility
	// Reach keeps the conversations of one person; nil keeps all.
	Reach *Reach
	// Marks loads the marks of one reader and keeps the threads that are
	// archived, or not, for that reader; nil keeps all and loads none.
	Marks *Marks
	// keyPrefix is set by ListByKeyPrefix.
	keyPrefix string
}

// Reach is what one person may see in the Listed workspaces: the threads
// that the person started and the threads that are shared with the person. An
// app chat is only for the person who views it.
type Reach struct {
	Person      string
	Listed      []string
	KeyPrefixes []string // PersonKeyPrefix of each name that started a thread
	Shared      []string // ids of the threads that are shared with the person
}

// PersonKeyPrefix starts the key of a thread that a person started. The person
// "" is the compact app on this machine.
func PersonKeyPrefix(person string) string {
	return "person:" + base64.RawURLEncoding.EncodeToString([]byte(strings.ToLower(person))) + ":"
}

// KeyPerson gives the lower case person of the key of a thread that a person
// started. An empty name with ok is the compact app on this machine.
func KeyPerson(key string) (name string, ok bool) {
	rest, ok := strings.CutPrefix(key, "person:")
	if !ok {
		return "", false
	}
	encoded, _, ok := strings.Cut(rest, ":")
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	return string(raw), ok && err == nil
}

// Allows reports whether the reach holds c.
func (r *Reach) Allows(c *Conversation) bool {
	if !slices.Contains(r.Listed, c.Workspace) {
		return false
	}
	if c.OriginChannel == ChannelApp {
		// The key is app:<artifact>:<viewer>:<thread>.
		head := c.Key[:max(strings.LastIndexByte(c.Key, ':'), 0)]
		return strings.HasSuffix(strings.ToLower(head), ":person:"+strings.ToLower(r.Person))
	}
	return slices.Contains(r.Shared, c.ID) ||
		slices.ContainsFunc(r.KeyPrefixes, func(p string) bool { return strings.HasPrefix(c.Key, p) })
}

// where is Allows as an SQL condition.
func (r *Reach) where() (string, []any) {
	var args []any
	in := func(col string, ids []string) string {
		if len(ids) == 0 {
			return "1=0"
		}
		for _, id := range ids {
			args = append(args, id)
		}
		return col + " IN (?" + strings.Repeat(",?", len(ids)-1) + ")"
	}
	q := "(" + in("workspace_id", r.Listed) + " AND ((origin_channel<>? AND ("
	args = append(args, ChannelApp)
	q += in("id", r.Shared)
	for _, p := range r.KeyPrefixes {
		q += " OR substr(key,1,?)=?"
		args = append(args, len(p), p)
	}
	person := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(strings.ToLower(r.Person))
	q += `)) OR (origin_channel=? AND LOWER(key) LIKE ? ESCAPE '\')))`
	args = append(args, ChannelApp, "app:%:person:"+person+`:cth\_%`)
	return q, args
}

// MessageListOpts pages messages in ascending ULID order.
type MessageListOpts struct {
	Limit  int
	Cursor string
	// Latest gives the newest Limit rows, still oldest first. It takes no Cursor.
	Latest bool
	// Visible keeps the rows that the reader may read; nil keeps all.
	Visible *audience.Visibility
	// Who is the reaction key of the reader; it marks the own reactions.
	Who string
}

// SendOpts is POST /v1/conversations/{id}/messages.
type SendOpts struct {
	Text string
	Address
	IdempotencyKey string
	HopID          string
	Attachments    uploads.Attachments
	// Sender is the raw sender key of a channel row: <instance>:<identity>.
	Sender string
	// Note is text that the run of an agent chat gets after the message. The message does not store it.
	Note string
	// audienceID overrides the viewer of the conversation for this row.
	audienceID string
	// noJournal keeps the row out of the journal.
	noJournal bool
}

// SendResult is the send-path response. An assistant send reports the
// delivery (prompted, steered, or held) and the session status; an agent
// send keeps run and queue ids.
type SendResult struct {
	Message  Message `json:"message"`
	Delivery string  `json:"delivery"`
	Status   string  `json:"status,omitempty"`
	RunID    string  `json:"run_id,omitempty"`
	QueueID  string  `json:"queue_id,omitempty"`
}

// AskOpts is POST /v1/workspaces/{id}/assistant/messages. The daemon resolves
// or creates the channel conversation, so a client sends no pointer calls.
type AskOpts struct {
	Workspace      string
	OperatorID     string // '' = assistant; agt_… = agent
	Text           string
	Address        // connector defaults to cli, room to the workspace id
	IdempotencyKey string
	Headless       bool          // email, trigger, escalation: timeout denies permissions
	Wait           time.Duration // 0 returns as soon as the message is queued
	Attachments    uploads.Attachments
}

// AskResult carries the send outcome plus the assistant replies that arrived
// inside the wait window.
type AskResult struct {
	SendResult
	ConversationID string    `json:"conversation_id"`
	Replies        []Message `json:"replies,omitempty"`
}

// UserTurn is one stored user row. Text is the full prompt; the drawer
// reads the draft from the assistant events instead.
type UserTurn struct {
	Text string
	Address
	IdempotencyKey string
	Attachments    uploads.Attachments
	// AudienceID is the audience of the row, for example the audience of
	// the channel event. Empty takes the viewer of the conversation.
	AudienceID string
	// Sender is the raw sender key of a channel row: <instance>:<identity>.
	Sender string
	// NoJournal marks a text that the daemon wrote, which is not a message.
	NoJournal bool
}

// IncomingTurn is one parsed transcript turn for the watcher to persist.
type IncomingTurn struct {
	Role string
	Text string
	At   time.Time
}

// operatorNameSQL reads the short agent name of conversations.operator_id.
const operatorNameSQL = `COALESCE((SELECT ji.name FROM job_index ji WHERE ji.id = conversations.operator_id), '')`

// convJobSQL reads the job of the newest job run in the conversation. The
// condition that conversation_id is not empty lets SQLite use the partial index
// idx_runs_conversation_id; without it the query scans all runs.
const convJobSQL = `COALESCE((SELECT r.job_id FROM runs r WHERE r.conversation_id = conversations.id AND r.conversation_id <> '' AND r.kind = 'job' ORDER BY r.id DESC LIMIT 1), '')`

const convCols = `id, workspace_id, COALESCE(key,''), COALESCE(title,''), COALESCE(origin_channel,''),
	COALESCE(summary,''), operator_id, ` + operatorNameSQL + `, ` + convJobSQL + `,
	COALESCE((SELECT ji.name FROM job_index ji WHERE ji.id = ` + convJobSQL + `), ''),
	created_at, updated_at, last_activity_at, revision, audience_id, power`

// assistantPrompter is the session-manager seam for operator="" sends
// (plan 2026-09-26 Part E). *assistant.Manager satisfies it. The types live
// in the wire leaf package, so neither side imports the other.
type assistantPrompter interface {
	Prompt(ctx context.Context, convID string, in wire.PromptInput) (wire.PromptResult, error)
	Ask(ctx context.Context, convID string, in wire.PromptInput, wait time.Duration) (wire.AskResult, error)
}

// ConnectorConversation is the connector of a queue item that a message
// typed in the app queues.
const ConnectorConversation = "conversation"

// Service owns conversations, messages, and channel pointers.
type Service struct {
	st        *store.Store
	log       *slog.Logger
	runs      *runs.Service
	uploads   *uploads.Store
	queue     *dispatch.Queue
	ws        *workspaces.Service
	assistant assistantPrompter
	handlers  ChatHandlers
	aud       *audience.Service
	jr        *journal.Service
	owner     func() string

	// sending has one entry for each key that a send delivers now.
	sendMu  sync.Mutex
	sending map[string]chan struct{}
}

// New builds a conversations service. Bind runs/queue/workspaces before Send.
func New(st *store.Store) *Service {
	return &Service{st: st, log: slog.Default().With("source", "conversations"), sending: map[string]chan struct{}{}}
}

// WithRuns injects the runs service used by the send path.
func (s *Service) WithRuns(r *runs.Service) *Service {
	s.runs = r
	return s
}

// WithQueue injects the dispatch queue used by the send path.
func (s *Service) WithQueue(q *dispatch.Queue) *Service {
	s.queue = q
	return s
}

// WithUploads sets the store of the files of channel messages.
func (s *Service) WithUploads(u *uploads.Store) *Service {
	s.uploads = u
	return s
}

// WithAudience injects the audience service: the room shares and the
// audiences of the chat rows.
func (s *Service) WithAudience(a *audience.Service) *Service {
	s.aud = a
	return s
}

// WithJournal injects the journal. Nil writes no journal rows.
func (s *Service) WithJournal(j *journal.Service) *Service {
	s.jr = j
	return s
}

// WithWorkspaces injects the workspace service (agent wake compose).
func (s *Service) WithWorkspaces(ws *workspaces.Service) *Service {
	s.ws = ws
	return s
}

// BindOwner gives the name of the owner of this machine, who starts the chats
// of the compact app here.
func (s *Service) BindOwner(name func() string) {
	s.owner = name
}

// WithAssistant injects the session manager used by operator="" sends.
func (s *Service) WithAssistant(p assistantPrompter) *Service {
	s.assistant = p
	return s
}

// List returns conversations, newest activity first.
func (s *Service) List(ctx context.Context, opts ListOpts) ([]Conversation, error) {
	if opts.Limit <= 0 {
		opts.Limit = 50
	}
	q := `SELECT ` + convCols + ` FROM conversations WHERE 1=1`
	args := []any{}
	if opts.Workspace != "" {
		q += ` AND workspace_id=?`
		args = append(args, opts.Workspace)
	}
	if opts.Channel != "" {
		q += ` AND (origin_channel=? OR EXISTS (
			SELECT 1 FROM conversation_channels ch WHERE ch.conversation_id=conversations.id AND ch.connector=?))`
		args = append(args, opts.Channel, opts.Channel)
	}
	if opts.Channel != ChannelApp {
		q += ` AND origin_channel<>?`
		args = append(args, ChannelApp)
	}
	if opts.OperatorID != "" {
		q += ` AND operator_id=?`
		args = append(args, opts.OperatorID)
	}
	if opts.keyPrefix != "" {
		// substr is exact; LIKE ignores the case of a viewer login.
		q += ` AND substr(key,1,?)=?`
		args = append(args, utf8.RuneCountInString(opts.keyPrefix), opts.keyPrefix)
	}
	if opts.Cursor != "" {
		q += ` AND (COALESCE(last_activity_at, created_at), id) <
			(SELECT COALESCE(last_activity_at, created_at), id FROM conversations WHERE id=?)`
		args = append(args, opts.Cursor)
	}
	if opts.Visible != nil {
		cond, vals := opts.Visible.Where("audience_id")
		q += ` AND ` + cond
		args = append(args, vals...)
	}
	if opts.Query != "" {
		title, vals := store.ContainsSQL(opts.Query, "title")
		args = append(args, vals...)
		text, vals := store.ContainsSQL(opts.Query, "m.text")
		args = append(args, vals...)
		if opts.Visible != nil {
			cond, vals := opts.Visible.Where("m.audience_id")
			text += ` AND ` + cond
			args = append(args, vals...)
		}
		q += ` AND (` + title + ` OR EXISTS (SELECT 1 FROM conversation_messages m
			WHERE m.conversation_id=conversations.id AND m.` + spokenSQL + ` AND ` + text + `))`
	}
	if opts.Reach != nil {
		cond, vals := opts.Reach.where()
		q += ` AND ` + cond
		args = append(args, vals...)
	}
	if opts.Marks != nil {
		cond, vals := opts.Marks.where()
		q += ` AND ` + cond
		args = append(args, vals...)
	}
	q += ` ORDER BY COALESCE(last_activity_at, created_at) DESC, id DESC LIMIT ?`
	args = append(args, opts.Limit)
	rows, err := s.st.DB().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Conversation
	for rows.Next() {
		c, err := scanConv(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	if out == nil {
		out = []Conversation{}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	refs := make([]*Conversation, len(out))
	for i := range out {
		refs[i] = &out[i]
	}
	if err := s.loadPeople(ctx, refs...); err != nil {
		return nil, err
	}
	if opts.Marks != nil {
		if err := s.LoadMarks(ctx, opts.Marks.Person, refs...); err != nil {
			return nil, err
		}
	}
	if err := s.loadPreviews(ctx, opts.Visible, refs); err != nil {
		return nil, err
	}
	return out, s.markShared(ctx, out)
}

// ListByKeyPrefix returns the conversations of a workspace whose key starts
// with prefix, newest activity first. These are app threads.
func (s *Service) ListByKeyPrefix(ctx context.Context, workspaceID, prefix string, o ListOpts) ([]Conversation, error) {
	if workspaceID == "" || prefix == "" {
		return nil, fmt.Errorf("%w: workspace and key prefix are required", ErrValidation)
	}
	o.Workspace, o.Channel, o.keyPrefix = workspaceID, ChannelApp, prefix
	return s.List(ctx, o)
}

// DeleteByKeyPrefix deletes each conversation that ListByKeyPrefix gives, and
// returns their number. The caller removes the session and event rows.
func (s *Service) DeleteByKeyPrefix(ctx context.Context, workspaceID, prefix string) (int, error) {
	n := 0
	for {
		list, err := s.ListByKeyPrefix(ctx, workspaceID, prefix, ListOpts{})
		if err != nil || len(list) == 0 {
			return n, err
		}
		for _, c := range list {
			if err := s.Delete(ctx, c.ID); err != nil {
				return n, err
			}
			n++
		}
	}
}

// Get returns one conversation with channels and run_count.
func (s *Service) Get(ctx context.Context, id string) (*Conversation, error) {
	row := s.st.DB().QueryRowContext(ctx, `SELECT `+convCols+` FROM conversations WHERE id=?`, id)
	c, err := scanConv(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	c.Channels, err = s.listChannels(ctx, id)
	if err != nil {
		return nil, err
	}
	_ = s.st.DB().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM runs WHERE conversation_id=?`, id).Scan(&c.RunCount)
	if err := s.loadPeople(ctx, &c); err != nil {
		return nil, err
	}
	one := []Conversation{c}
	if err := s.markShared(ctx, one); err != nil {
		return nil, err
	}
	return &one[0], nil
}

// Create inserts a conversation and optionally points a channel at it.
func (s *Service) Create(ctx context.Context, opts CreateOpts) (*Conversation, error) {
	if strings.TrimSpace(opts.Workspace) == "" {
		return nil, fmt.Errorf("%w: workspace is required", ErrValidation)
	}
	if strings.TrimSpace(opts.OriginChannel) == "" {
		return nil, fmt.Errorf("%w: origin_channel is required", ErrValidation)
	}
	if opts.Power && opts.OperatorID == "" {
		return nil, errPowerAssistant
	}
	if err := s.ensureWorkspace(ctx, opts.Workspace); err != nil {
		return nil, err
	}
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	id := ulid.Make().String()
	key := cmp.Or(opts.Key, ulid.Make().String())
	_, err := s.st.AppendEntity(ctx, func(tx *sql.Tx) error {
		var taken bool
		if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM conversations WHERE workspace_id=? AND key=?)`,
			opts.Workspace, key).Scan(&taken); err != nil {
			return err
		}
		if taken {
			return ErrConflict
		}
		if _, err := tx.Exec(`INSERT INTO conversations
				(id, workspace_id, key, title, origin_channel, summary, operator_id, created_at, updated_at, last_activity_at, revision, power)
			VALUES (?,?,?,?,?,'',?,?,?,?,1,?)`,
			id, opts.Workspace, key, store.NullStr(opts.Title), opts.OriginChannel,
			opts.OperatorID, nowStr, nowStr, nowStr, opts.Power); err != nil {
			return err
		}
		if opts.Activate == nil {
			return nil
		}
		return writePointer(tx, opts.Workspace, *opts.Activate, id, nowStr)
	}, store.BusEvent{
		Topic: "conversation.created", Entity: "conversation", EntityID: id, Action: "created", Revision: 1,
		Attrs: map[string]string{"channel": opts.OriginChannel},
	})
	if err != nil {
		return nil, err
	}
	return s.Get(ctx, id)
}

// Patch updates title, summary, and Power with an optional revision check.
func (s *Service) Patch(ctx context.Context, id string, opts PatchOpts) (*Conversation, error) {
	cur, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if opts.Power != nil && cur.OperatorID == "" {
		return nil, errPowerAssistant
	}
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	// A field that is not in opts keeps the stored value, also when another
	// patch writes it now.
	q := `UPDATE conversations SET title=COALESCE(?,title), summary=COALESCE(?,summary), power=COALESCE(?,power),
		revision=revision+1, updated_at=? WHERE id=?`
	args := []any{opts.Title, opts.Summary, opts.Power, nowStr, id}
	if opts.Revision > 0 {
		q += ` AND revision=?`
		args = append(args, opts.Revision)
	}
	_, err = s.st.AppendEntity(ctx, func(tx *sql.Tx) error {
		res, err := tx.Exec(q, args...)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			return ErrConflict
		}
		return tx.QueryRow(`SELECT COALESCE(title,''), COALESCE(summary,''), power, revision FROM conversations WHERE id=?`, id).
			Scan(&cur.Title, &cur.Summary, &cur.Power, &cur.Revision)
	}, store.BusEvent{
		Topic: "conversation.updated", Entity: "conversation", EntityID: id, Action: "updated",
		Attrs: cur.attrs(),
	})
	if err != nil {
		return nil, err
	}
	cur.UpdatedAt, _ = time.Parse(time.RFC3339Nano, nowStr)
	return cur, nil
}

// PointerFor returns the newest channel pointer of a conversation, or
// ErrNotFound when no channel points at it.
func (s *Service) PointerFor(ctx context.Context, workspace, convID string) (*Pointer, error) {
	p := Pointer{ConversationID: convID}
	var updated string
	err := s.st.DB().QueryRowContext(ctx, `
		SELECT connector, instance, room, thread, updated_at
		FROM channel_pointers WHERE workspace_id=? AND conversation_id=? ORDER BY updated_at DESC LIMIT 1`,
		workspace, convID).Scan(&p.Connector, &p.Instance, &p.Room, &p.Thread, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("pointer of %s: %w", convID, err)
	}
	p.UpdatedAt = parseTime(updated)
	return &p, nil
}

// GetPointer resolves a channel's active conversation in one workspace.
func (s *Service) GetPointer(ctx context.Context, workspace string, a Address) (*Pointer, error) {
	a = a.normal()
	p := Pointer{Address: a}
	var updated string
	err := s.st.DB().QueryRowContext(ctx, `
		SELECT connector, conversation_id, updated_at
		FROM channel_pointers WHERE workspace_id=? AND instance=? AND room=? AND thread=?`,
		workspace, a.Instance, a.Room, a.Thread).Scan(&p.Connector, &p.ConversationID, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	p.UpdatedAt = parseTime(updated)
	return &p, nil
}

// PutPointer is the /switch primitive: point a channel at a conversation.
// An empty workspace takes the conversation's workspace.
func (s *Service) PutPointer(ctx context.Context, workspace string, a Address, convID string) (*Pointer, error) {
	if a.Connector == "" || a.Room == "" {
		return nil, fmt.Errorf("%w: connector and room are required", ErrValidation)
	}
	a = a.normal()
	conv, err := s.Get(ctx, convID)
	if err != nil {
		return nil, err
	}
	if workspace == "" {
		workspace = conv.Workspace
	}
	if cur, err := s.GetPointer(ctx, workspace, a); err == nil && cur.ConversationID == convID {
		return cur, nil
	}
	now := time.Now().UTC()
	nowStr := now.Format(time.RFC3339Nano)
	// The new window hears the recap, so its people count for the filter.
	viewer := s.viewerOrLegacy(ctx, conv, &a).ID
	recap := s.recap(ctx, conv, defaultRecapN, &a)
	if recap == "" {
		recap = "Switched to this conversation."
	}
	msgID := ulid.Make().String()
	_, err = s.st.AppendEntity(ctx, func(tx *sql.Tx) error {
		if err := writePointer(tx, workspace, a, convID, nowStr); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO conversation_messages
			(id, conversation_id, role, connector, instance, room, thread, text, created_at, audience_id)
			VALUES (?,?,?,?,?,?,?,?,?,?)`,
			msgID, convID, RoleSystem, a.Connector, a.Instance, a.Room, a.Thread, recap, nowStr, viewer); err != nil {
			return err
		}
		res, err := tx.Exec(`UPDATE conversations SET last_activity_at=?, updated_at=?, revision=revision+1,
			audience_id=COALESCE(NULLIF(?,''), audience_id) WHERE id=?`, nowStr, nowStr, viewer, convID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		return nil
	}, store.BusEvent{
		Topic: "conversation.updated", Entity: "conversation", EntityID: convID, Action: "updated",
		Attrs: conv.attrs(),
	})
	if err != nil {
		return nil, err
	}
	s.log.Info("conversation.switched",
		"connector", a.Connector, "instance", a.Instance, "room", a.Room, "thread", a.Thread,
		"from", "", "to", convID, "workspace", conv.Workspace)
	return &Pointer{Address: a, ConversationID: convID, UpdatedAt: now}, nil
}

// BindRoom points a room at a conversation of the operator. A room that
// already points at a conversation of that operator keeps it; else a new
// conversation takes the room.
func (s *Service) BindRoom(ctx context.Context, workspace, operatorID string, a Address) (*Pointer, error) {
	if a.Connector == "" || a.Room == "" {
		return nil, fmt.Errorf("%w: connector and room are required", ErrValidation)
	}
	p, err := s.GetPointer(ctx, workspace, a)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	if p != nil && p.ConversationID != "" {
		if conv, gerr := s.Get(ctx, p.ConversationID); gerr == nil && conv.OperatorID == operatorID {
			return p, nil
		}
	}
	conv, err := s.Create(ctx, CreateOpts{Workspace: workspace, OperatorID: operatorID, OriginChannel: a.Connector})
	if err != nil {
		return nil, err
	}
	return s.PutPointer(ctx, workspace, a, conv.ID)
}

// IDByKey resolves a conversation id from the workspace lane key.
func (s *Service) IDByKey(ctx context.Context, workspaceID, key string) (string, error) {
	var id string
	err := s.st.DB().QueryRowContext(ctx,
		`SELECT id FROM conversations WHERE workspace_id=? AND key=?`, workspaceID, key).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return id, err
}

// GetByKey resolves one workspace-lane conversation.
func (s *Service) GetByKey(ctx context.Context, workspaceID, key string) (*Conversation, error) {
	row := s.st.DB().QueryRowContext(ctx, `SELECT `+convCols+` FROM conversations WHERE workspace_id=? AND key=?`,
		workspaceID, key)
	c, err := scanConv(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// Recap is summary plus the last n messages, for wake composition and switch.
// It leaves out each row whose audience does not cover the current viewer
// of the conversation.
func (s *Service) Recap(ctx context.Context, id string, n int) string {
	conv, err := s.Get(ctx, id)
	if err != nil {
		return ""
	}
	return s.recap(ctx, conv, n, nil)
}

// Viewer returns the audience that a run of the conversation reads with: the
// union of the current audience of each window. A UI, CLI, or assistant
// window gives admins at ui/<conversation id>. An empty convID gives the
// household. A conversation whose windows have no audience gives a zero
// audience.
func (s *Service) Viewer(ctx context.Context, workspaceID, convID string) (audience.Audience, error) {
	if s.aud == nil {
		return audience.Audience{}, nil
	}
	if convID == "" {
		return s.aud.Household(ctx)
	}
	conv, err := s.Get(ctx, convID)
	if err != nil {
		return audience.Audience{}, err
	}
	conv.Workspace = cmp.Or(workspaceID, conv.Workspace)
	return s.viewer(ctx, conv, nil)
}

func (s *Service) ensureWorkspace(ctx context.Context, id string) error {
	if s.ws == nil {
		return nil
	}
	if _, err := s.ws.Get(ctx, id); err != nil {
		return fmt.Errorf("%w: workspace not found", ErrNotFound)
	}
	return nil
}

func (s *Service) listChannels(ctx context.Context, convID string) ([]ConversationChannel, error) {
	rows, err := s.st.DB().QueryContext(ctx, `
		SELECT connector, instance, room, thread, created_at FROM conversation_channels
		WHERE conversation_id=? ORDER BY created_at`, convID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ConversationChannel{}
	for rows.Next() {
		var ch ConversationChannel
		var created string
		if err := rows.Scan(&ch.Connector, &ch.Instance, &ch.Room, &ch.Thread, &created); err != nil {
			return nil, err
		}
		ch.CreatedAt = parseTime(created)
		out = append(out, ch)
	}
	return out, rows.Err()
}

func writePointer(tx *sql.Tx, workspace string, a Address, convID, nowStr string) error {
	if a.Connector == "" || a.Room == "" {
		return fmt.Errorf("%w: activate requires connector and room", ErrValidation)
	}
	a = a.normal()
	_, err := tx.Exec(`INSERT INTO channel_pointers (workspace_id, connector, instance, room, thread, conversation_id, updated_at)
		VALUES (?,?,?,?,?,?,?)
		ON CONFLICT(workspace_id, instance, room, thread) DO UPDATE SET
			conversation_id=excluded.conversation_id, updated_at=excluded.updated_at`,
		workspace, a.Connector, a.Instance, a.Room, a.Thread, convID, nowStr)
	if err != nil {
		return err
	}
	var existing string
	err = tx.QueryRow(`SELECT id FROM conversation_channels
		WHERE conversation_id=? AND instance=? AND room=? AND thread=?`,
		convID, a.Instance, a.Room, a.Thread).Scan(&existing)
	if err == nil {
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	_, err = tx.Exec(`INSERT INTO conversation_channels (id, conversation_id, connector, instance, room, thread, created_at)
		VALUES (?,?,?,?,?,?,?)`, ulid.Make().String(), convID, a.Connector, a.Instance, a.Room, a.Thread, nowStr)
	return err
}

// normal fills the instance with the connector name.
func (a Address) normal() Address {
	if a.Instance == "" {
		a.Instance = a.Connector
	}
	return a
}

type convScanner interface {
	Scan(dest ...any) error
}

func scanConv(row convScanner) (Conversation, error) {
	var c Conversation
	var created, updated string
	var last sql.NullString
	err := row.Scan(&c.ID, &c.Workspace, &c.Key, &c.Title, &c.OriginChannel, &c.Summary, &c.OperatorID, &c.OperatorName,
		&c.JobID, &c.JobName, &created, &updated, &last, &c.Revision, &c.AudienceID, &c.Power)
	if err != nil {
		return c, err
	}
	c.CreatedAt = parseTime(created)
	c.UpdatedAt = parseTime(updated)
	if last.Valid && last.String != "" {
		t := parseTime(last.String)
		c.LastActivityAt = &t
	}
	return c, nil
}

func parseTime(s string) time.Time { return store.ParseTS(s) }

func uniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unique") || strings.Contains(msg, "constraint")
}

// RoomBinding is one room pointer of a connector instance.
type RoomBinding struct {
	Workspace      string `json:"workspace"`
	OperatorID     string `json:"operator_id"`   // '' = assistant
	OperatorName   string `json:"operator_name"` // assistant | <agent name>
	Room           string `json:"room"`
	Thread         string `json:"thread"`
	ConversationID string `json:"conversation_id"`
}

// RoomBindings lists the room pointers of one connector instance. The
// instance is unique, so the connector type does not filter.
func (s *Service) RoomBindings(ctx context.Context, instance string) ([]RoomBinding, error) {
	rows, err := s.st.DB().QueryContext(ctx, `
		SELECT p.workspace_id, c.operator_id, COALESCE((SELECT ji.name FROM job_index ji WHERE ji.id = c.operator_id), ''), p.room, p.thread, p.conversation_id
		FROM channel_pointers p JOIN conversations c ON c.id = p.conversation_id
		WHERE p.instance=? ORDER BY p.room, p.thread, p.workspace_id`, instance)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RoomBinding{}
	for rows.Next() {
		var b RoomBinding
		if err := rows.Scan(&b.Workspace, &b.OperatorID, &b.OperatorName, &b.Room, &b.Thread, &b.ConversationID); err != nil {
			return nil, err
		}
		if b.OperatorID == "" {
			b.OperatorName = "assistant"
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// markShared sets Shared on each conversation whose UI place or channel
// window is shared with the household.
func (s *Service) markShared(ctx context.Context, convs []Conversation) error {
	if s.aud == nil || len(convs) == 0 {
		return nil
	}
	shared := map[string]map[audience.Place]bool{} // workspace -> shared places
	ids := make([]any, len(convs))
	for i, c := range convs {
		ids[i] = c.ID
		if _, ok := shared[c.Workspace]; ok {
			continue
		}
		shares, err := s.aud.Shares(ctx, c.Workspace)
		if err != nil {
			return err
		}
		places := map[audience.Place]bool{}
		for _, sh := range shares {
			places[sh.Place] = true
		}
		shared[c.Workspace] = places
	}
	windows := map[string][]audience.Place{}
	rows, err := s.st.DB().QueryContext(ctx, `SELECT conversation_id, instance, room FROM conversation_channels
		WHERE conversation_id IN (`+strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")+`)`, ids...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var conv string
		var p audience.Place
		if err := rows.Scan(&conv, &p.Instance, &p.Room); err != nil {
			return err
		}
		windows[conv] = append(windows[conv], p)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for i := range convs {
		places := shared[convs[i].Workspace]
		convs[i].Shared = places[audience.UIPlace(convs[i].ID)]
		for _, p := range windows[convs[i].ID] {
			convs[i].Shared = convs[i].Shared || places[p]
		}
	}
	return nil
}

// recap is Recap for the viewer of conv with the window extra added.
func (s *Service) recap(ctx context.Context, conv *Conversation, n int, extra *Address) string {
	if n <= 0 {
		n = defaultRecapN
	}
	var b strings.Builder
	if conv.Summary != "" {
		b.WriteString(conv.Summary)
		b.WriteByte('\n')
	}
	var vis *audience.Visibility
	if s.aud != nil {
		viewer, err := s.viewer(ctx, conv, extra)
		if err == nil {
			var v audience.Visibility
			v, err = s.aud.Visible(ctx, conv.Workspace, viewer)
			vis = &v
		}
		if err != nil {
			s.log.WarnContext(ctx, "recap viewer", "conversation", conv.ID, "err", err)
			return strings.TrimSpace(b.String())
		}
	}
	msgs, err := s.lastMessages(ctx, conv.ID, n, vis)
	if err != nil {
		return strings.TrimSpace(b.String())
	}
	for _, m := range msgs {
		fmt.Fprintf(&b, "%s: %s\n", m.Role, m.Text)
	}
	return strings.TrimSpace(b.String())
}

// viewer is Viewer of conv with the window extra added.
func (s *Service) viewer(ctx context.Context, conv *Conversation, extra *Address) (audience.Audience, error) {
	chans, err := s.listChannels(ctx, conv.ID)
	if err != nil {
		return audience.Audience{}, err
	}
	addrs := make([]Address, 0, len(chans)+1)
	for _, ch := range chans {
		addrs = append(addrs, ch.Address)
	}
	if extra != nil && extra.Connector != "" && extra.Room != "" {
		addrs = append(addrs, extra.normal())
	}
	if len(addrs) == 0 {
		addrs = append(addrs, Address{Connector: ChannelUI})
	}
	// Union stamps at the place of the first id. A UI place goes first: the
	// next read stamps admins there again, so a channel room keeps its own
	// current audience.
	slices.SortStableFunc(addrs, func(x, y Address) int {
		return cmp.Compare(uiWindow(y), uiWindow(x))
	})
	var ids []string
	for _, a := range addrs {
		id, err := s.windowAudience(ctx, conv, a)
		if err != nil {
			return audience.Audience{}, err
		}
		if id != "" && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	switch len(ids) {
	case 0:
		return audience.Audience{}, nil
	case 1:
	default:
		if ids[0], err = s.aud.Union(ctx, ids); err != nil {
			return audience.Audience{}, err
		}
	}
	return s.aud.Get(ctx, conv.Workspace, ids[0])
}

// windowAudience returns the current audience id of one window of conv, or
// "" when the window has none yet.
func (s *Service) windowAudience(ctx context.Context, conv *Conversation, a Address) (string, error) {
	a = a.normal()
	if uiWindow(a) == 1 {
		members, err := s.uiMembers(ctx, conv)
		if err != nil {
			return "", err
		}
		return s.aud.Stamp(ctx, audience.UIPlace(conv.ID), members)
	}
	switch a.Instance {
	case ChannelEmail:
		members, err := s.emailMembers(ctx, conv.Workspace, a)
		if err != nil || len(members) == 0 {
			return "", err
		}
		return s.aud.Stamp(ctx, audience.Place{Instance: a.Instance, Room: a.Room}, members)
	}
	cur, err := s.aud.Current(ctx, audience.Place{Instance: a.Instance, Room: a.Room})
	if errors.Is(err, audience.ErrNotFound) {
		return "", nil
	}
	return cur.ID, err
}

// uiMembers are the people of the app windows of conv: the person who started
// the chat and the persons that it is shared with. A chat that no person
// started is for the admins, and so is a chat of an unknown owner.
func (s *Service) uiMembers(ctx context.Context, conv *Conversation) ([]audience.Member, error) {
	admins := []audience.Member{audience.Admins}
	name, ok := KeyPerson(conv.Key)
	if !ok || s.ws == nil {
		return admins, nil
	}
	owner := name == ""
	if owner && s.owner != nil {
		name = s.owner()
	}
	p, found, err := s.ws.Person(ctx, conv.Workspace, name)
	switch {
	case err != nil:
		return nil, err
	case found:
		name = p.Name
	case owner:
		return admins, nil
	}
	// A starter who left the workspace keeps the chat private.
	members := []audience.Member{audience.PersonMember(name)}
	for _, shared := range conv.People {
		members = append(members, audience.PersonMember(shared))
	}
	return members, nil
}

// uiWindow is 1 for a UI, CLI, or assistant window, else 0.
func uiWindow(a Address) int {
	switch a.normal().Instance {
	case ChannelUI, ChannelCLI, ChannelAssistant:
		return 1
	}
	return 0
}

// emailMembers returns the participants of an email thread without the
// addresses of the workspace and its agents.
func (s *Service) emailMembers(ctx context.Context, workspaceID string, a Address) ([]audience.Member, error) {
	var raw string
	err := s.st.DB().QueryRowContext(ctx, `SELECT participants_json FROM channel_threads WHERE instance=? AND room=? AND thread=?`,
		a.Instance, a.Room, a.Thread).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("email participants: %w", err)
	}
	var parts []string
	_ = json.Unmarshal([]byte(raw), &parts) // a bad row reads as no participants
	var ownLocal, ownDomain string
	err = s.st.DB().QueryRowContext(ctx, `SELECT local_part, domain FROM email_addresses WHERE workspace_id=?`, workspaceID).
		Scan(&ownLocal, &ownDomain)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("workspace address: %w", err)
	}
	var out []audience.Member
	for _, p := range parts {
		p = strings.ToLower(strings.TrimSpace(p))
		local, domain, ok := strings.Cut(p, "@")
		if !ok {
			continue
		}
		if base, _, _ := strings.Cut(local, "+"); ownLocal != "" && strings.EqualFold(base, ownLocal) && strings.EqualFold(domain, ownDomain) {
			continue
		}
		out = append(out, audience.EmailMember(p))
	}
	return out, nil
}

// viewerOrLegacy is the audience of a new row of conv: its viewer with the
// window extra added, or legacy when the viewer is unknown. Its ID is ""
// when no audience service is bound.
func (s *Service) viewerOrLegacy(ctx context.Context, conv *Conversation, extra *Address) audience.Audience {
	if s.aud == nil {
		return audience.Audience{}
	}
	v, err := s.viewer(ctx, conv, extra)
	if err != nil {
		s.log.WarnContext(ctx, "conversation viewer", "conversation", conv.ID, "err", err)
	}
	v.ID = cmp.Or(v.ID, audience.Legacy)
	return v
}

// journalOwner is the owner of the journal rows of conv: its operator, or
// the workspace for the assistant.
func (c *Conversation) journalOwner() string { return cmp.Or(c.OperatorID, c.Workspace) }

// outPlace is the place of an own message of conv: the place of its viewer,
// else its first channel window, else its UI place.
func (s *Service) outPlace(ctx context.Context, conv *Conversation, viewer audience.Audience) audience.Place {
	if viewer.Place.Room != "" {
		return viewer.Place
	}
	if chans, err := s.listChannels(ctx, conv.ID); err == nil {
		for _, ch := range chans {
			if uiWindow(ch.Address) == 0 && ch.Room != "" {
				return audience.Place{Instance: ch.normal().Instance, Room: ch.Room}
			}
		}
	}
	return audience.UIPlace(conv.ID)
}

// loadPreviews sets the Preview of each thread from the messages that the
// reader may read.
func (s *Service) loadPreviews(ctx context.Context, vis *audience.Visibility, convs []*Conversation) error {
	if len(convs) == 0 {
		return nil
	}
	byID := make(map[string]*Conversation, len(convs))
	args := make([]any, 0, len(convs))
	for _, c := range convs {
		byID[c.ID] = c
		args = append(args, c.ID)
	}
	cond := spokenSQL + ` AND conversation_id IN (?` + strings.Repeat(",?", len(convs)-1) + `)`
	if vis != nil {
		seen, vals := vis.Where("audience_id")
		cond += ` AND ` + seen
		args = append(args, vals...)
	}
	rows, err := s.st.DB().QueryContext(ctx, `SELECT conversation_id, text FROM conversation_messages
		WHERE id IN (SELECT MAX(id) FROM conversation_messages WHERE `+cond+` GROUP BY conversation_id)`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, text string
		if err := rows.Scan(&id, &text); err != nil {
			return err
		}
		line := []rune(strings.Join(strings.Fields(text), " "))
		byID[id].Preview = string(line[:min(len(line), previewMaxRunes)])
	}
	return rows.Err()
}
