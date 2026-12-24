package channels_test

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/channels"
	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/connectors/protocol"
	"github.com/trebi-ai/trebi/internal/dispatch"
	"github.com/trebi-ai/trebi/internal/speech"
	"github.com/trebi-ai/trebi/internal/uploads"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// fakeConverter writes a recording of six seconds. With stuck, it does not end
// before its context does.
type fakeConverter struct {
	stuck   bool
	started atomic.Int32
}

func (c *fakeConverter) WAV(ctx context.Context, _, dst string) error {
	c.started.Add(1)
	if c.stuck {
		<-ctx.Done()
		return ctx.Err()
	}
	le := binary.LittleEndian
	b := []byte("RIFF\x00\x00\x00\x00WAVEfmt ")
	b = le.AppendUint32(b, 16)
	b = le.AppendUint16(le.AppendUint16(b, 1), 1)
	b = le.AppendUint32(le.AppendUint32(b, 16000), 32000)
	b = le.AppendUint16(le.AppendUint16(b, 2), 16)
	b = le.AppendUint32(append(b, "data"...), 6*32000)
	return os.WriteFile(dst, append(b, make([]byte, 6*32000)...), 0o600)
}

func (c *fakeConverter) M4A(_ context.Context, _, dst string) error {
	return os.WriteFile(dst, []byte("m4a"), 0o600)
}

type fakeSpeech struct{ state string }

func (s fakeSpeech) Status() speech.Status { return speech.Status{State: s.state} }

func (s fakeSpeech) Transcribe(context.Context, []byte) (string, error) {
	return "call me back", nil
}

func TestMediaReady(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	const conn = "chat-media"
	f.addChannel(conn, nil)
	f.sess.features[conn] = []string{"attachments.get"}
	up := uploads.NewStore(f.st, filepath.Join(f.dir, "uploads"), 0)
	write := func(path string) string {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("bytes"), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	cache := connectors.NewFolder(conn).CacheDir()
	inside, outside := write(filepath.Join(cache, "v.ogg")), write(filepath.Join(f.dir, "private.txt"))
	f.sess.files = map[string]protocol.Attachment{"fetched": {Path: inside, Name: "v.ogg", Mime: "audio/ogg"}}

	item := func(eventID, text string, files ...protocol.Attachment) *dispatch.QueueItem {
		raw, err := json.Marshal(protocol.Event{ID: "src-" + eventID, Type: "message", Room: &protocol.Room{ID: "r1"}, Text: text, Attachments: files})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.st.DB().ExecContext(ctx, `INSERT INTO events (id, connector, instance, received_at, summary, raw_json, trace_id, text)
			VALUES (?,?,?,?,?,?,?,?)`, eventID, "chat", conn, time.Now().UTC().Format(time.RFC3339Nano), "", string(raw), "tr", text); err != nil {
			t.Fatal(err)
		}
		return &dispatch.QueueItem{Connector: conn, WorkspaceID: "ws1", EventID: eventID, EventRaw: string(raw),
			CreatedAt: time.Now().Add(-time.Hour)}
	}
	voice := protocol.Attachment{ID: "a1", Name: "v.ogg", Mime: "audio/ogg; codecs=opus", Path: inside}
	start := func(t *testing.T, state string, conv *fakeConverter) (*channels.Media, chan string) {
		m := channels.NewMedia(f.st, up, f.svc, fakeSpeech{state}, conv, slog.Default())
		t.Cleanup(m.Close)
		ready := make(chan string, 8)
		m.OnReady(func(id string) { ready <- id })
		return m, ready
	}

	if text, ok := channels.NewMedia(f.st, up, f.svc, nil, &fakeConverter{}, slog.Default()).Ready(ctx, item("none", "hello")); !ok || text != "" {
		t.Fatalf("event with no files = %q %v", text, ok)
	}

	for _, tc := range []struct {
		name, speech, text string
		file               protocol.Attachment
		want               string
		media              uploads.Media
	}{
		{"speech ready", speech.StateReady, "[Audio]", voice, "call me back",
			uploads.Media{Kind: "audio", Name: "v.m4a", Mime: "audio/mp4", Size: 3, DurationMS: 6000}},
		{"speech not installed", speech.StateAbsent, "[Audio]", voice, "",
			uploads.Media{Kind: "audio", Name: "v.m4a", Mime: "audio/mp4", Size: 3, DurationMS: 6000}},
		{"path outside the connection folder", speech.StateReady, "see this",
			protocol.Attachment{ID: "a2", Name: "private.txt", Mime: "text/plain", Path: outside}, "",
			uploads.Media{Kind: "file", Name: "private.txt", Mime: "text/plain", State: uploads.StateMissing}},
		{"file with no path", speech.StateReady, "", protocol.Attachment{ID: "fetched"}, "call me back",
			uploads.Media{Kind: "audio", Name: "v.m4a", Mime: "audio/mp4", Size: 3, DurationMS: 6000}},
		{"photo with no caption", speech.StateReady, "", protocol.Attachment{ID: "a3", Name: "p.jpg", Mime: "image/jpeg", Path: inside}, "[Photo]",
			uploads.Media{Kind: "image", Name: "p.jpg", Mime: "image/jpeg", Size: 5}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, ready := start(t, tc.speech, &fakeConverter{})
			it := item(tc.name, tc.text, tc.file)
			if _, ok := m.Ready(ctx, it); ok {
				t.Fatal("ready before the files are there")
			}
			select {
			case <-ready:
			case <-time.After(waittest.D(waittest.Default)):
				t.Fatal("the files never came")
			}
			text, ok := m.Ready(ctx, it)
			if !ok || text != tc.want {
				t.Fatalf("ready = %q %v, want %q", text, ok, tc.want)
			}
			got, err := up.MediaOf(ctx, it.EventID)
			if err != nil || len(got[it.EventID]) != 1 {
				t.Fatalf("media = %+v, %v", got, err)
			}
			media := got[it.EventID][0]
			media.ID = ""
			if media != tc.media {
				t.Fatalf("media = %+v, want %+v", media, tc.media)
			}
		})
	}

	t.Run("stop in the middle", func(t *testing.T) {
		stuck := &fakeConverter{stuck: true}
		m, _ := start(t, speech.StateReady, stuck)
		it := item("stopped", "[Audio]", voice)
		m.Ready(ctx, it)
		waittest.Until(t, "the work to start", func() bool { return stuck.started.Load() > 0 })
		m.Close()
		if got, err := up.MediaOf(ctx, it.EventID); err != nil || len(got) != 0 {
			t.Fatalf("a stopped work wrote %+v, %v", got, err)
		}
		next, ready := start(t, speech.StateReady, &fakeConverter{})
		next.Ready(ctx, it)
		select {
		case <-ready:
		case <-time.After(waittest.D(waittest.Default)):
			t.Fatal("the next start did no work")
		}
	})

	t.Run("work that does not end", func(t *testing.T) {
		m, _ := start(t, speech.StateReady, &fakeConverter{stuck: true})
		now := time.Now()
		m.SetClock(func() time.Time { return now })
		it := item("stuck", "[Audio]", voice)
		if _, ok := m.Ready(ctx, it); ok {
			t.Fatal("an old item does not wait")
		}
		now = now.Add(2 * time.Minute)
		if text, ok := m.Ready(ctx, it); !ok || text != "" {
			t.Fatalf("after two minutes = %q %v", text, ok)
		}
	})
}
