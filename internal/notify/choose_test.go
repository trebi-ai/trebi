package notify_test

import (
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/notify"
)

func TestChoose(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	mac := notify.Device{ID: "local", CanNotify: true, On: true, UsedAt: ago(10 * time.Second)}
	phone := notify.Device{ID: "phone", CanPush: true, On: true, UsedAt: ago(time.Hour)}
	pad := notify.Device{ID: "pad", CanPush: true, On: true, UsedAt: ago(24 * time.Hour)}
	with := func(d notify.Device, change func(*notify.Device)) notify.Device {
		change(&d)
		return d
	}
	front := func(chat string) func(*notify.Device) {
		return func(d *notify.Device) { d.Front, d.Conversation, d.UsedAt = true, chat, ago(5*time.Second) }
	}
	unused := with(mac, func(d *notify.Device) { d.UsedAt = ago(3 * time.Minute) })
	off := func(d *notify.Device) { d.On = false }
	const chat = "chat"

	for _, tc := range []struct {
		name    string
		kind    notify.NoticeKind
		devices []notify.Device
		prev    notify.Choice
		since   time.Time
		want    notify.Choice
	}{
		{name: "an answer in the chat on the screen shows nothing", kind: notify.NoticeAnswer,
			devices: []notify.Device{with(mac, front(chat)), phone}, want: notify.Choice{Place: notify.PlaceNone}},
		{name: "a question in the chat on the screen waits 30 seconds",
			devices: []notify.Device{with(mac, front(chat)), phone},
			want:    notify.Choice{Place: notify.PlaceHold, Next: now.Add(30 * time.Second)}},
		{name: "after 30 seconds the chat is another page", since: ago(30 * time.Second),
			devices: []notify.Device{with(mac, front(chat)), phone}, prev: notify.Choice{Place: notify.PlaceHold},
			want: notify.Choice{Place: notify.PlaceApp, Device: "local", Next: now.Add(115 * time.Second)}},
		{name: "after 30 seconds the person left", since: ago(30 * time.Second),
			devices: []notify.Device{with(unused, func(d *notify.Device) { d.Front, d.Conversation = true, chat }), phone},
			prev:    notify.Choice{Place: notify.PlaceHold}, want: notify.Choice{Place: notify.PlacePush, Device: "phone"}},
		{name: "Trebi on another page", kind: notify.NoticeAnswer, devices: []notify.Device{with(mac, front("other")), phone},
			want: notify.Choice{Place: notify.PlaceApp, Device: "local", Next: now.Add(115 * time.Second)}},
		{name: "the Mac with another app in front", devices: []notify.Device{mac, phone},
			want: notify.Choice{Place: notify.PlaceSystem, Device: "local", Next: now.Add(2 * time.Minute)}},
		{name: "the Mac notification is not opened yet", devices: []notify.Device{mac, phone},
			prev: notify.Choice{Place: notify.PlaceSystem, Device: "local", Next: now.Add(time.Second)},
			want: notify.Choice{Place: notify.PlaceSystem, Device: "local", Next: now.Add(time.Second)}},
		{name: "the phone gets what nobody opened on the Mac", devices: []notify.Device{mac, pad, phone},
			prev: notify.Choice{Place: notify.PlaceSystem, Device: "local", Next: now},
			want: notify.Choice{Place: notify.PlacePush, Device: "phone"}},
		{name: "the person moved from the Mac to Trebi on the phone", devices: []notify.Device{unused, with(phone, front("other"))},
			prev: notify.Choice{Place: notify.PlaceSystem, Device: "local", Next: now},
			want: notify.Choice{Place: notify.PlaceApp, Device: "phone", Next: now.Add(115 * time.Second)}},
		{name: "a Mac notification stays with no phone", devices: []notify.Device{mac},
			prev: notify.Choice{Place: notify.PlaceSystem, Device: "local", Next: now},
			want: notify.Choice{Place: notify.PlaceSystem, Device: "local"}},
		{name: "a notice in Trebi stays while the device is in use", devices: []notify.Device{mac, phone},
			prev: notify.Choice{Place: notify.PlaceApp, Device: "local", Next: now},
			want: notify.Choice{Place: notify.PlaceApp, Device: "local", Next: now.Add(110 * time.Second)}},
		{name: "a notice in Trebi goes to the phone when the person left", devices: []notify.Device{unused, phone},
			prev: notify.Choice{Place: notify.PlaceApp, Device: "local", Next: now},
			want: notify.Choice{Place: notify.PlacePush, Device: "phone"}},
		{name: "nobody uses a device", devices: []notify.Device{unused, pad, phone},
			want: notify.Choice{Place: notify.PlacePush, Device: "phone"}},
		{name: "nobody uses a device and no phone can get a push", devices: []notify.Device{unused},
			want: notify.Choice{Place: notify.PlaceSystem, Device: "local"}},
		{name: "a phone in use with Trebi in the background",
			devices: []notify.Device{unused, with(phone, func(d *notify.Device) { d.UsedAt = ago(time.Minute) })},
			want:    notify.Choice{Place: notify.PlacePush, Device: "phone"}},
		{name: "of two devices in use, the newest use wins",
			devices: []notify.Device{mac, with(pad, front("other"))},
			want:    notify.Choice{Place: notify.PlaceApp, Device: "pad", Next: now.Add(115 * time.Second)}},
		{name: "a machine with no notifications gives way to the phone",
			devices: []notify.Device{with(mac, func(d *notify.Device) { d.CanNotify = false }), phone},
			want:    notify.Choice{Place: notify.PlacePush, Device: "phone"}},
		{name: "all devices are off", devices: []notify.Device{with(mac, off), with(phone, off)}, want: notify.Choice{Place: notify.PlaceNone}},
		{name: "a push stays", devices: []notify.Device{with(mac, front("other")), phone},
			prev: notify.Choice{Place: notify.PlacePush, Device: "phone"}, want: notify.Choice{Place: notify.PlacePush, Device: "phone"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.kind == "" {
				tc.kind = notify.NoticeNeeds
			}
			if tc.since.IsZero() {
				tc.since = now
			}
			if got := notify.Choose(tc.kind, chat, tc.devices, tc.prev, tc.since, now); got != tc.want {
				t.Errorf("Choose = %+v, want %+v", got, tc.want)
			}
		})
	}
}
