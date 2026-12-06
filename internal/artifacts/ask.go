package artifacts

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// Model answers the ask capability of a page. The daemon adapter runs the
// harness of the owner agent, with no tools.
type Model interface {
	Ask(ctx context.Context, o ModelAsk) (ModelAnswer, error)
}

// ModelAsk is one question for the model. Owner is the name of the owner
// agent; it is empty when the owner is the assistant or is gone. Format is
// AskText or AskJSON.
type ModelAsk struct {
	Workspace, Owner, Prompt string
	Data                     json.RawMessage
	Format                   string
}

// ModelAnswer is the reply of the model. Tokens is zero when the harness
// reports no usage. For the format json, JSON or a JSON text in Text holds
// the value.
type ModelAnswer struct {
	Text   string
	JSON   json.RawMessage
	Tokens int
	TookMS int64
}

// ModelError is a model call that failed, or an answer that does not fit
// the format.
type ModelError struct{ Err error }

func (e *ModelError) Error() string { return "the model call failed: " + e.Err.Error() }
func (e *ModelError) Unwrap() error { return e.Err }

// MaxAskBytes is the size of the prompt and the data of one ask together.
const MaxAskBytes = 256 << 10

const askPerMinute = 10

// check refuses args that the model must not get.
func (a AskArgs) check() error {
	switch a.Format {
	case "", AskText, AskJSON:
	default:
		return invalid("format", "must be %s or %s", AskText, AskJSON)
	}
	if strings.TrimSpace(a.Prompt) == "" {
		return invalid("prompt", "is required")
	}
	if len(a.Prompt)+len(a.Data) > MaxAskBytes {
		return &LimitError{What: "ask_bytes", Limit: MaxAskBytes}
	}
	return nil
}

// ask runs ask.ask. The model gets the prompt and the data, and the daily
// token cap of the artifact counts the usage that the model reports.
func (b *Bridge) ask(ctx context.Context, p page, req *Request) (any, error) {
	if req.Method != "ask" {
		return nil, invalid("method", "ask has no method %q", req.Method)
	}
	var a AskArgs
	if err := decodeArgs(req.Args, &a); err != nil {
		return nil, err
	}
	if err := a.check(); err != nil {
		return nil, err
	}
	if a.Format == "" {
		a.Format = AskText
	}
	if b.model == nil {
		return nil, ErrUnavailable
	}
	now := b.svc.now()
	if err := b.svc.askGate(ctx, p.a.ID, now); err != nil {
		return nil, err
	}
	ans, err := b.model.Ask(ctx, ModelAsk{Workspace: p.a.Workspace, Owner: b.svc.ownerName(ctx, p.a), Prompt: a.Prompt, Data: a.Data, Format: a.Format})
	if ans.Tokens > 0 {
		if uerr := b.svc.askAdd(ctx, p.a.ID, now, int64(ans.Tokens)); uerr != nil {
			b.svc.log.Warn("artifact ask usage", "artifact_id", p.a.ID, "err", uerr)
		}
	}
	if err != nil {
		if errors.Is(err, ErrUnavailable) || ctx.Err() != nil {
			return nil, err
		}
		return nil, &ModelError{Err: err}
	}
	return a.reply(ans)
}

// reply makes the answer of the page from the answer of the model.
func (a AskArgs) reply(ans ModelAnswer) (AskReply, error) {
	reply := AskReply{TookMS: ans.TookMS}
	if a.Format != AskJSON {
		reply.Text = ans.Text
		return reply, nil
	}
	raw := ans.JSON
	if len(raw) == 0 {
		raw = jsonOf(ans.Text)
	}
	if !json.Valid(raw) {
		return AskReply{}, &ModelError{Err: errors.New("the answer is not valid JSON")}
	}
	reply.JSON = raw
	return reply, nil
}

// askGate takes one ask from the limit of the minute and checks the daily
// token cap of the artifact.
func (s *Service) askGate(ctx context.Context, id string, now time.Time) error {
	if err := s.lim.allow(id+"|ask", now, rate{askPerMinute, time.Minute}); err != nil {
		return err
	}
	used, err := s.askUsed(ctx, id, now)
	if err != nil {
		return err
	}
	if used >= int64(s.cfg.AskDailyTokens) {
		next := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, time.UTC)
		return &RateLimitError{RetryAfter: next.Sub(now)}
	}
	return nil
}

// jsonOf returns the JSON text in s. A model often puts the value in a code
// fence; the fence goes away.
func jsonOf(s string) json.RawMessage {
	s = strings.TrimSpace(s)
	if rest, ok := strings.CutPrefix(s, "```"); ok {
		if _, body, found := strings.Cut(rest, "\n"); found {
			s = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(body), "```"))
		}
	}
	var out bytes.Buffer
	if json.Compact(&out, []byte(s)) != nil {
		return nil
	}
	return out.Bytes()
}

const askDay = "2006-01-02"

// askUsed returns the tokens that the artifact used on the day of now.
func (s *Service) askUsed(ctx context.Context, id string, now time.Time) (int64, error) {
	var n int64
	err := s.st.DB().QueryRowContext(ctx, `SELECT coalesce(sum(tokens), 0) FROM artifact_ask_usage WHERE artifact_id=? AND day=?`, id, now.UTC().Format(askDay)).Scan(&n)
	return n, err
}

// askAdd adds tokens to the usage of the day of now, and drops the usage of
// the days before the last week.
func (s *Service) askAdd(ctx context.Context, id string, now time.Time, tokens int64) error {
	return s.st.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM artifact_ask_usage WHERE day<?`, now.UTC().AddDate(0, 0, -7).Format(askDay)); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO artifact_ask_usage (artifact_id, day, tokens) VALUES (?, ?, ?)
ON CONFLICT (artifact_id, day) DO UPDATE SET tokens=tokens+excluded.tokens`, id, now.UTC().Format(askDay), tokens)
		return err
	})
}
