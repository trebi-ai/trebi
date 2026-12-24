package channels

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/connectors/protocol"
	"github.com/trebi-ai/trebi/internal/dispatch"
	"github.com/trebi-ai/trebi/internal/procgroup"
	"github.com/trebi-ai/trebi/internal/speech"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/uploads"
)

const (
	// mediaWait bounds how long a queue item waits for its files.
	mediaWait = 2 * time.Minute
	// mediaWork bounds the work on the files of one event.
	mediaWork = 90 * time.Second
	// mediaSlots is the count of events that Trebi works on at one time.
	mediaSlots = 2
	// audioMarker is the text of an adapter for audio with no words.
	audioMarker  = "[Audio]"
	converterLog = 64 << 10
)

// mediaMarkers are the texts of a message with files and no words.
var mediaMarkers = map[string]string{ //nolint:gochecknoglobals // static words
	uploads.KindAudio: audioMarker, uploads.KindImage: "[Photo]", uploads.KindVideo: "[Video]", uploads.KindFile: "[File]",
}

// playable are the audio types that each app plays.
var playable = map[string]bool{ //nolint:gochecknoglobals // static table
	"audio/mpeg": true, "audio/mp3": true, "audio/mp4": true, "audio/m4a": true, "audio/x-m4a": true,
	"audio/wav": true, "audio/x-wav": true, "audio/wave": true,
}

// attachmentGetter gets a file from the connector. *Service implements it.
type attachmentGetter interface {
	Attachment(ctx context.Context, o RoomOpts) (protocol.Attachment, error)
}

// transcriber gives the words of a recording. *speech.Service implements it.
type transcriber interface {
	Status() speech.Status
	Transcribe(ctx context.Context, wav []byte) (string, error)
}

// converter is the seam to the audio program.
type converter interface {
	WAV(ctx context.Context, src, dst string) error
	M4A(ctx context.Context, src, dst string) error
}

// Media copies the files of channel events into the upload store, and
// transcribes voice messages.
type Media struct {
	st    *store.Store
	up    *uploads.Store
	rooms attachmentGetter
	sp    transcriber
	conv  converter
	log   *slog.Logger
	now   func() time.Time

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	slots  chan struct{}

	mu    sync.Mutex
	first map[string]time.Time // the first Ready call of each event with no rows
	ready func(eventID string)
}

// NewMedia makes the media service. A nil conv runs the audio program of this
// machine.
func NewMedia(st *store.Store, up *uploads.Store, rooms attachmentGetter, sp transcriber, conv converter, log *slog.Logger) *Media {
	if conv == nil {
		conv = audioConverter{}
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Media{st: st, up: up, rooms: rooms, sp: sp, conv: conv, log: log.With("source", "media"), now: time.Now,
		ctx: ctx, cancel: cancel, slots: make(chan struct{}, mediaSlots), first: map[string]time.Time{}}
}

// OnReady sets the call for an event whose files are in the store.
func (m *Media) OnReady(f func(eventID string)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ready = f
}

// Close stops the work and returns when its programs stopped.
func (m *Media) Close() {
	m.mu.Lock()
	m.cancel()
	m.mu.Unlock()
	m.wg.Wait()
}

// Ready tells whether item can start. An item of an event with files waits
// until the store has them, for mediaWait at most. The first call starts the
// work. text is the message text with the words of a voice message, or "" for
// no change.
func (m *Media) Ready(ctx context.Context, item *dispatch.QueueItem) (text string, ok bool) {
	var ev protocol.Event
	if item.EventID == "" || json.Unmarshal([]byte(item.EventRaw), &ev) != nil || len(ev.Attachments) == 0 {
		return "", true
	}
	stored, err := m.up.MediaOf(ctx, item.EventID)
	if err != nil {
		m.log.Warn("read channel files", "event_id", item.EventID, "error", err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(stored[item.EventID]) > 0 {
		delete(m.first, item.EventID)
		var words string
		err := m.st.DB().QueryRowContext(ctx, `SELECT COALESCE(text,'') FROM events WHERE id=?`, item.EventID).Scan(&words)
		if err != nil || words == strings.TrimSpace(ev.Text) {
			return "", true
		}
		return words, true
	}
	first, seen := m.first[item.EventID]
	if !seen {
		first = m.now()
		m.first[item.EventID] = first
		if m.ctx.Err() == nil {
			m.wg.Add(1)
			go m.work(item.WorkspaceID, item.Connector, item.EventID, ev)
		}
	}
	return "", m.now().Sub(first) >= mediaWait
}

func (m *Media) work(ws, instance, eventID string, ev protocol.Event) {
	defer m.wg.Done()
	select {
	case m.slots <- struct{}{}:
		defer func() { <-m.slots }()
	case <-m.ctx.Done():
		return
	}
	if err := m.save(ws, instance, eventID, ev); err != nil {
		if m.ctx.Err() == nil {
			m.log.Warn("save channel files", "event_id", eventID, "error", err)
		}
		return
	}
	m.mu.Lock()
	ready := m.ready
	m.mu.Unlock()
	if ready != nil {
		ready(eventID)
	}
}

// save writes the text of the event and then the rows of its files. A stop of
// the daemon writes no row, so the next start does the work again.
func (m *Media) save(ws, instance, eventID string, ev protocol.Event) error {
	tmp, err := os.MkdirTemp("", "trebi-media-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	ctx, cancel := context.WithTimeout(m.ctx, mediaWork)
	defer cancel()
	files := make([]uploads.MediaFile, len(ev.Attachments))
	for i, a := range ev.Attachments {
		files[i] = m.file(ctx, ws, instance, ev, a, filepath.Join(tmp, strconv.Itoa(i)))
	}
	if err := m.ctx.Err(); err != nil {
		return err
	}
	// The recap of a run and the quote of a reaction read the text of the event.
	if _, err := m.st.DB().ExecContext(m.ctx, `UPDATE events SET text=? WHERE id=?`, messageWords(ev.Text, files), eventID); err != nil {
		return err
	}
	_, err = m.up.PutMedia(m.ctx, ws, eventID, files)
	return err
}

// file gets one file of an event, and the words of a voice message. tmp is the
// path prefix for its copies. A file that Trebi cannot get has StateMissing.
func (m *Media) file(ctx context.Context, ws, instance string, ev protocol.Event, a protocol.Attachment, tmp string) uploads.MediaFile {
	f := uploads.MediaFile{Name: a.Name, Mime: a.Mime}
	folder := connectors.NewFolder(instance)
	switch {
	case a.Size > uploads.MediaMaxFile:
		f.State = uploads.StateTooLarge
	case insideAny(a.Path, folder.StateDir(), folder.CacheDir()):
		f.Path = a.Path
	default:
		o := RoomOpts{WorkspaceID: ws, Connection: instance, MessageID: ev.ID, AttachmentID: a.ID}
		if ev.Room != nil {
			o.Room = ev.Room.ID
		}
		if ev.Thread != nil {
			o.Thread = ev.Thread.ID
		}
		var got protocol.Attachment
		err := errors.New("the file has no id") // with no id, Attachment gives another file
		if a.ID != "" {
			got, err = m.rooms.Attachment(ctx, o)
		}
		if err != nil {
			m.log.Warn("get channel file", "connector", instance, "message", ev.ID, "error", err)
			f.State = uploads.StateMissing
			break
		}
		f.Path, f.Name, f.Mime = got.Path, cmp.Or(f.Name, got.Name), cmp.Or(f.Mime, got.Mime)
	}
	f.Name = cmp.Or(f.Name, "file")
	if f.State == "" && uploads.KindOf(f.Mime) == uploads.KindAudio {
		m.voice(ctx, &f, tmp)
	}
	return f
}

// voice adds the length and the words of a voice message. It also replaces a
// file that a phone possibly cannot play with an M4A copy.
func (m *Media) voice(ctx context.Context, f *uploads.MediaFile, tmp string) {
	wav := tmp + ".wav"
	if err := m.conv.WAV(ctx, f.Path, wav); err != nil {
		m.log.Warn("convert voice message", "error", err)
		return
	}
	data, err := os.ReadFile(wav)
	length, ok := speech.Duration(data)
	if err != nil || !ok {
		m.log.Warn("convert voice message: not a WAV recording", "error", err)
		return
	}
	f.DurationMS = length.Milliseconds()
	if base, _, _ := strings.Cut(f.Mime, ";"); !playable[strings.ToLower(strings.TrimSpace(base))] {
		m4a := tmp + ".m4a"
		if err := m.conv.M4A(ctx, f.Path, m4a); err != nil {
			m.log.Warn("convert voice message", "error", err)
		} else {
			f.Path, f.Mime, f.Name = m4a, "audio/mp4", strings.TrimSuffix(f.Name, filepath.Ext(f.Name))+".m4a"
		}
	}
	if m.sp == nil || m.sp.Status().State != speech.StateReady {
		return
	}
	if f.Transcript, err = m.sp.Transcribe(ctx, data); err != nil {
		m.log.Warn("transcribe voice message", "error", err)
	}
}

// messageWords is the text of a message with files. A caption stays. The words
// of a voice message replace the marker of the adapter.
func messageWords(text string, files []uploads.MediaFile) string {
	words := strings.TrimSpace(text)
	if words != "" && words != audioMarker {
		return words
	}
	var spoken []string
	for _, f := range files {
		if f.Transcript != "" {
			spoken = append(spoken, f.Transcript)
		}
	}
	if len(spoken) > 0 {
		return strings.Join(spoken, "\n")
	}
	return mediaMarkers[uploads.KindOf(files[0].Mime)]
}

var errNoConverter = errors.New("no audio converter on this machine")

// audioConverter runs afconvert on macOS, else ffmpeg.
type audioConverter struct{}

func (c audioConverter) WAV(ctx context.Context, src, dst string) error {
	return c.run(ctx, src, dst, []string{"-f", "WAVE", "-d", "LEI16@16000", "-c", "1"},
		[]string{"-vn", "-ar", "16000", "-ac", "1", "-c:a", "pcm_s16le"})
}

func (c audioConverter) M4A(ctx context.Context, src, dst string) error {
	return c.run(ctx, src, dst, []string{"-f", "m4af", "-d", "aac"}, []string{"-vn", "-c:a", "aac"})
}

func (audioConverter) run(ctx context.Context, src, dst string, mac, other []string) error {
	var args []string
	if runtime.GOOS == "darwin" {
		args = append(append([]string{"/usr/bin/afconvert"}, mac...), src, dst)
	} else {
		bin, err := exec.LookPath("ffmpeg")
		if err != nil {
			return errNoConverter
		}
		// The file comes from another person, so ffmpeg must not open the network.
		args = append([]string{bin, "-nostdin", "-loglevel", "error", "-protocol_whitelist", "file", "-i", src}, other...)
		args = append(args, dst)
	}
	c := procgroup.Command{Args: args, Env: protocol.BaseEnv(os.Environ())}
	if out, err := c.Run(ctx, converterLog); err != nil {
		return fmt.Errorf("%s: %w: %s", filepath.Base(args[0]), errors.Join(err, ctx.Err()), strings.TrimSpace(string(out)))
	}
	return nil
}
