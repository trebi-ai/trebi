package notify

import (
	"slices"
	"time"
)

// NoticeKind is what a notice on a device is about.
type NoticeKind string

// The kinds of a notice: an agent needs the person, or an agent answered.
const (
	NoticeNeeds  NoticeKind = "needs"
	NoticeAnswer NoticeKind = "answer"
)

// Place is where a notice shows.
type Place string

// The places of a notice. hold waits, because the person looks at the chat.
// app is a notice in Trebi, system is a notification of the Mac, and push
// goes to a phone or a tablet.
const (
	PlaceNone   Place = "none"
	PlaceHold   Place = "hold"
	PlaceApp    Place = "app"
	PlaceSystem Place = "system"
	PlacePush   Place = "push"
)

const (
	// InUseFor is how long a device counts as in use after its last use.
	InUseFor = 2 * time.Minute
	// HoldFor is how long a question waits while its chat is on a screen.
	HoldFor = 30 * time.Second
	// OpenFor is how long a Mac notification waits before the phone gets it.
	OpenFor = 2 * time.Minute
)

// Device is one device of a person at one moment. Front says that Trebi is
// in front on it, with Conversation on the screen. On is the switch of the
// person.
type Device struct {
	ID           string
	Platform     string
	Front        bool
	Conversation string
	UsedAt       time.Time
	CanNotify    bool
	CanPush      bool
	On           bool
}

// InUse reports whether the person used the device in the last two minutes.
func (d Device) InUse(now time.Time) bool { return now.Sub(d.UsedAt) < InUseFor }

// Looks reports whether the chat is on the screen of a device in use.
func (d Device) Looks(conversation string, now time.Time) bool {
	return conversation != "" && d.Front && d.Conversation == conversation && d.InUse(now)
}

// Choice is the place of a notice. Next is when to choose again; zero means
// that the choice is final.
type Choice struct {
	Place  Place
	Device string
	Next   time.Time
}

// Choose gives the place of a notice about a chat. prev is the place that
// it has now, and since is when the notice started. A chat on a screen
// needs no notice of an answer, and holds one of a question for HoldFor. A
// notice stays where it is while the person can still open it there. Else
// the device used last gets it, and a phone gets it when nobody uses a
// device.
func Choose(kind NoticeKind, conversation string, devices []Device, prev Choice, since, now time.Time) Choice {
	if prev.Place == PlacePush {
		return Choice{Place: PlacePush, Device: prev.Device}
	}
	if slices.ContainsFunc(devices, func(d Device) bool { return d.Looks(conversation, now) }) {
		if kind == NoticeAnswer {
			return Choice{Place: PlaceNone}
		}
		if end := since.Add(HoldFor); now.Before(end) {
			return Choice{Place: PlaceHold, Next: end}
		}
	}
	on := slices.DeleteFunc(slices.Clone(devices), func(d Device) bool { return !d.On })
	slices.SortStableFunc(on, func(a, b Device) int { return b.UsedAt.Compare(a.UsedAt) })
	switch at := slices.IndexFunc(on, func(d Device) bool { return d.ID == prev.Device }); {
	case at < 0:
	case prev.Place == PlaceApp && on[at].InUse(now):
		return Choice{Place: PlaceApp, Device: prev.Device, Next: on[at].UsedAt.Add(InUseFor)}
	case prev.Place == PlaceSystem && now.Before(prev.Next):
		return prev
	case prev.Place == PlaceSystem:
		return moveOn(on, prev, now)
	}
	return firstPlace(on, now)
}

// firstPlace is the place of a notice that shows on no device: the device
// used last, else away. The devices start with the one used last.
func firstPlace(on []Device, now time.Time) Choice {
	for _, d := range on {
		switch {
		case !d.InUse(now):
		case d.Front:
			return Choice{Place: PlaceApp, Device: d.ID, Next: d.UsedAt.Add(InUseFor)}
		case d.CanNotify:
			return Choice{Place: PlaceSystem, Device: d.ID, Next: now.Add(OpenFor)}
		case d.CanPush:
			return Choice{Place: PlacePush, Device: d.ID}
		}
	}
	return away(on)
}

// moveOn gives a Mac notification that nobody opened to another device in
// front, else to the phone used last. With none of them it stays.
func moveOn(on []Device, prev Choice, now time.Time) Choice {
	for _, d := range on {
		if d.ID != prev.Device && d.Front && d.InUse(now) {
			return Choice{Place: PlaceApp, Device: d.ID, Next: d.UsedAt.Add(InUseFor)}
		}
	}
	if c := away(on); c.Place == PlacePush {
		return c
	}
	return Choice{Place: PlaceSystem, Device: prev.Device}
}

// away is the place when nobody uses a device: the phone used last, else a
// Mac that can show a notification.
func away(on []Device) Choice {
	for _, d := range on {
		if d.CanPush {
			return Choice{Place: PlacePush, Device: d.ID}
		}
	}
	for _, d := range on {
		if d.CanNotify {
			return Choice{Place: PlaceSystem, Device: d.ID}
		}
	}
	return Choice{Place: PlaceNone}
}
