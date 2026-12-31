package alerts

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"strings"
	"time"

	"github.com/trebi-ai/trebi/internal/mobile"
	"github.com/trebi-ai/trebi/internal/notify"
)

// DeviceLocal is the device id of this machine. Its person is the owner.
const DeviceLocal = "local"

const (
	// frontFor is how long a front report counts. The app sends one each 30
	// seconds.
	frontFor = 75 * time.Second
	// usedSaveGap is the shortest time between two saves of the last use.
	usedSaveGap = time.Minute
	// localUseFlag holds the last use of this machine.
	localUseFlag = "notices.local_use"
)

// Report is what a device tells about its use. A nil field keeps its value.
type Report struct {
	Front        *bool
	Conversation *string
	Idle         *time.Duration
	CanNotify    *bool
}

// PersonDevice is a device of a person with its name and its cloud client
// id.
type PersonDevice struct {
	notify.Device
	Name    string
	cloudID string
}

// CanShow reports whether the device can show a notification now: a phone
// that gets a push, or a Mac.
func (d PersonDevice) CanShow() bool { return d.On && (d.CanPush || d.CanNotify) }

// presence is the use of one device in this process.
type presence struct {
	front        bool
	conversation string
	frontAt      time.Time
	usedAt       time.Time
	canNotify    *bool
	savedAt      time.Time
	savedNotify  *bool
}

// localUse is the stored last use of this machine.
type localUse struct {
	UsedAt    time.Time `json:"used_at"`
	CanNotify bool      `json:"can_notify"`
}

// chat is the chat that the person looks at on the device, or "".
func (p *presence) chat(now time.Time) string {
	if !p.front || now.Sub(p.frontAt) >= frontFor || now.Sub(p.usedAt) >= notify.InUseFor {
		return ""
	}
	return p.conversation
}

// apply takes over the values of a report.
func (p *presence) apply(r Report, now time.Time) {
	if r.Conversation != nil {
		p.conversation = *r.Conversation
	}
	if r.CanNotify != nil {
		p.canNotify = r.CanNotify
	}
	if r.Front != nil {
		p.front, p.frontAt = *r.Front, now
	}
	used := time.Time{}
	switch {
	case r.Idle != nil:
		used = now.Add(-max(*r.Idle, 0))
	case r.Front != nil:
		used = now
	}
	if used.After(p.usedAt) {
		p.usedAt = used
	}
}

// unsaved reports whether the stored last use is too old.
func (p *presence) unsaved() bool {
	switched := p.canNotify != nil && (p.savedNotify == nil || *p.savedNotify != *p.canNotify)
	return switched || p.usedAt.Sub(p.savedAt) >= usedSaveGap
}

// Presence takes the report of a device of a person. A chat that the person
// opens closes its notice on all devices.
func (s *Service) Presence(ctx context.Context, person, device string, r Report) error {
	person = personKey(person)
	now := s.opts.Now()
	s.mu.Lock()
	p := s.presence[device]
	if p == nil {
		p = &presence{}
		s.presence[device] = p
	}
	s.reported[person] = true
	was := p.chat(now)
	p.apply(r, now)
	chat := p.chat(now)
	save := p.unsaved()
	if save {
		p.savedAt, p.savedNotify = p.usedAt, p.canNotify
	}
	use := localUse{UsedAt: p.usedAt, CanNotify: p.canNotify != nil && *p.canNotify}
	known := p.canNotify != nil
	first := r.Front != nil && !s.fronted[person]
	s.fronted[person] = s.fronted[person] || first
	s.mu.Unlock()

	if save {
		if !known {
			use.CanNotify = s.storedCanNotify(ctx, person, device)
		}
		if err := s.saveUse(ctx, device, use); err != nil {
			return err
		}
	}
	if first {
		if err := s.saveFront(ctx, person, now); err != nil {
			return err
		}
	}
	if chat == "" || chat == was {
		return nil
	}
	return s.clearNotices(ctx, `person=? AND conversation_id=? AND place NOT IN ('',?)`, person, chat, string(notify.PlaceHold))
}

// Devices lists the devices of a person: this machine for the owner, and
// the paired devices.
func (s *Service) Devices(ctx context.Context, person string) ([]PersonDevice, error) {
	person = personKey(person)
	now := s.opts.Now()
	var out []PersonDevice
	if s.isOwner(person) {
		use := s.localUse()
		out = append(out, PersonDevice{Device: s.withUse(notify.Device{
			ID: DeviceLocal, Platform: runtime.GOOS, UsedAt: use.UsedAt, CanNotify: use.CanNotify,
			On: s.opts.LocalNotify == nil || s.opts.LocalNotify(),
		}, now)})
	}
	if s.opts.Devices == nil || s.opts.Devices() == nil {
		return out, nil
	}
	clients, err := s.opts.Devices().ForPerson(ctx, person)
	if err != nil {
		return nil, fmt.Errorf("devices of %q: %w", person, err)
	}
	for _, c := range clients {
		used := cmp.Or(c.UsedAt, c.LastSeenAt, &time.Time{})
		phone := c.Platform == mobile.PlatformIOS || c.Platform == mobile.PlatformAndroid
		out = append(out, PersonDevice{Name: c.Name, cloudID: c.CloudClientID, Device: s.withUse(notify.Device{
			ID: c.ID, Platform: c.Platform, UsedAt: *used, CanNotify: c.CanNotify && !phone,
			CanPush: phone && c.CloudClientID != "" && s.opts.Push != nil && s.PushAllowed(), On: c.Notify,
		}, now)})
	}
	return out, nil
}

// withUse puts the use of this process on a device from the store.
func (s *Service) withUse(d notify.Device, now time.Time) notify.Device {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.presence[d.ID]
	if p == nil {
		return d
	}
	d.Front, d.Conversation = p.front && now.Sub(p.frontAt) < frontFor, p.conversation
	if p.usedAt.After(d.UsedAt) {
		d.UsedAt = p.usedAt
	}
	if p.canNotify != nil && d.Platform != mobile.PlatformIOS && d.Platform != mobile.PlatformAndroid {
		d.CanNotify = *p.canNotify
	}
	return d
}

func (s *Service) storedCanNotify(ctx context.Context, person, device string) bool {
	devices, err := s.Devices(ctx, person)
	if err != nil {
		return false
	}
	for _, d := range devices {
		if d.ID == device {
			return d.CanNotify
		}
	}
	return false
}

func (s *Service) localUse() localUse {
	var use localUse
	if raw, ok, err := s.st.GetFlag(localUseFlag); err == nil && ok {
		_ = json.Unmarshal([]byte(raw), &use) // a bad value is no use
	}
	return use
}

func (s *Service) saveUse(ctx context.Context, device string, use localUse) error {
	if device == DeviceLocal {
		raw, _ := json.Marshal(use) // plain values always encode
		return s.st.SetFlag(localUseFlag, string(raw))
	}
	if s.opts.Devices == nil || s.opts.Devices() == nil {
		return nil
	}
	return s.opts.Devices().Used(ctx, device, use.UsedAt, use.CanNotify)
}

// saveFront records that an app of the person reports its use. Answers come
// only to a person with such an app.
func (s *Service) saveFront(ctx context.Context, person string, now time.Time) error {
	_, err := s.st.DB().ExecContext(ctx, `INSERT INTO notify_prefs (person, front_at) VALUES (?,?)
		ON CONFLICT(person) DO UPDATE SET front_at=COALESCE(front_at, excluded.front_at)`, person, now.UTC().Format(railTime))
	return err
}

// personKey is the form of a name in the notice tables. The owner with no
// name is "".
func personKey(name string) string { return strings.ToLower(strings.TrimSpace(name)) }

func (s *Service) owner() string {
	if s.opts.Owner == nil {
		return ""
	}
	return personKey(s.opts.Owner())
}

func (s *Service) isOwner(person string) bool { return personKey(person) == s.owner() }
