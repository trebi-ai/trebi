package alerts

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/trebi-ai/trebi/internal/notify"
)

// NotifySettings is what a person gets on the own devices. Quiet is nil
// when the person has no quiet hours.
type NotifySettings struct {
	Answers bool          `json:"answers"`
	Quiet   *notify.Quiet `json:"quiet"`
}

// notifyPrefs is the row of a person. quiet is nil when the quiet hours of
// the order of the person count. fronted says that an app of the person
// reports its use.
type notifyPrefs struct {
	answers    bool
	answersOff []string
	quiet      *notify.Quiet
	fronted    bool
}

// noQuiet is the stored value of quiet hours that are off. The zone stays,
// because the digest uses it.
func noQuiet(zone string) *notify.Quiet { return &notify.Quiet{From: "00:00", To: "00:00", Zone: zone} }

func (p notifyPrefs) wants(agent string) bool {
	return p.answers && p.fronted && !slices.Contains(p.answersOff, agent)
}

func (s *Service) prefs(ctx context.Context, person string) (notifyPrefs, error) {
	p := notifyPrefs{answers: true}
	var off, quiet string
	var front storeTime
	err := s.st.DB().QueryRowContext(ctx, `SELECT answers, answers_off, quiet, front_at FROM notify_prefs WHERE person=?`, personKey(person)).
		Scan(&p.answers, &off, &quiet, &front)
	if errors.Is(err, sql.ErrNoRows) {
		return p, nil
	}
	if err != nil {
		return p, fmt.Errorf("notify settings of %q: %w", person, err)
	}
	p.fronted = !time.Time(front).IsZero()
	if err := json.Unmarshal([]byte(off), &p.answersOff); err != nil {
		return p, fmt.Errorf("notify settings of %q: %w", person, err)
	}
	if quiet != "" {
		p.quiet = &notify.Quiet{}
		if err := json.Unmarshal([]byte(quiet), p.quiet); err != nil {
			return p, fmt.Errorf("notify settings of %q: %w", person, err)
		}
	}
	return p, nil
}

// NotifySettings gives the settings of a person. With no own quiet hours,
// those of the order of the person count.
func (s *Service) NotifySettings(ctx context.Context, person string) (NotifySettings, error) {
	p, err := s.prefs(ctx, person)
	if err != nil {
		return NotifySettings{}, err
	}
	out := NotifySettings{Answers: p.answers, Quiet: s.railBook().rail(ctx, "", person).Quiet}
	if out.Quiet != nil && out.Quiet.From == out.Quiet.To {
		out.Quiet = nil
	}
	return out, nil
}

// SetNotifySettings changes the settings of a person. A nil value stays.
// Quiet hours with no From are off.
func (s *Service) SetNotifySettings(ctx context.Context, person string, answers *bool, quiet *notify.Quiet) error {
	if answers != nil {
		if err := s.setPref(ctx, person, "answers", *answers); err != nil {
			return err
		}
	}
	if quiet == nil {
		return nil
	}
	if now := s.railBook().rail(ctx, "", person).Quiet; now != nil {
		quiet.Zone = cmp.Or(quiet.Zone, now.Zone)
	}
	if quiet.From == "" && quiet.To == "" {
		quiet = noQuiet(quiet.Zone)
	}
	for _, p := range (notify.Rail{Quiet: quiet}).Validate(true) {
		return fmt.Errorf("%w: %s", ErrInvalid, p.Message)
	}
	raw, _ := json.Marshal(quiet) // plain text values always encode
	return s.setPref(ctx, person, "quiet", string(raw))
}

// AnswersOff lists the ids of the agents whose answers give a person no
// notice.
func (s *Service) AnswersOff(ctx context.Context, person string) ([]string, error) {
	p, err := s.prefs(ctx, person)
	return p.answersOff, err
}

// SetAnswersOf turns the notices of the answers of an agent on or off for a
// person.
func (s *Service) SetAnswersOf(ctx context.Context, person, agentID string, on bool) error {
	p, err := s.prefs(ctx, person)
	if err != nil {
		return err
	}
	off := slices.DeleteFunc(p.answersOff, func(id string) bool { return id == agentID })
	if !on {
		off = append(off, agentID)
	}
	raw, _ := json.Marshal(append([]string{}, off...)) // a list of texts always encodes
	return s.setPref(ctx, person, "answers_off", string(raw))
}

// setPref writes one column of the row of a person.
func (s *Service) setPref(ctx context.Context, person, column string, value any) error {
	_, err := s.st.DB().ExecContext(ctx, `INSERT INTO notify_prefs (person, `+column+`) VALUES (?,?)
		ON CONFLICT(person) DO UPDATE SET `+column+`=excluded.`+column, personKey(person), value)
	if err != nil {
		return fmt.Errorf("notify settings of %q: %w", person, err)
	}
	return nil
}
