package speech_test

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	atb "github.com/trebi-ai/agent-toolbed"

	"github.com/trebi-ai/trebi/internal/speech"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// fakeTools is an installer: the program is there after an install.
type fakeTools struct{ installed atomic.Bool }

func (f *fakeTools) Exact(_ context.Context, _ atb.Exact, install bool) (string, error) {
	if install {
		f.installed.Store(true)
	}
	if !f.installed.Load() {
		return "", errors.New("not on this machine")
	}
	return "/nowhere/whisper-cli", nil
}

func TestSpeech_InstallThenReady(t *testing.T) {
	model, dir, release := []byte("a small model"), t.TempDir(), make(chan struct{})
	s := speech.New(&fakeTools{}, dir, pins(t, model, digest(model), release))
	if got := s.Status(); got.State != speech.StateAbsent || got.TotalBytes != int64(len(model)) {
		t.Fatalf("before: %+v", got)
	}
	s.Install()
	s.Install() // a second call does nothing
	waittest.Until(t, "half of the model", func() bool {
		got := s.Status()
		return got.State == speech.StateDownloading && got.DoneBytes == int64(len(model)/2)
	})
	if err := s.Remove(); !errors.Is(err, speech.ErrBusy) {
		t.Errorf("remove during a download: %v", err)
	}
	close(release)
	waittest.Until(t, "ready", func() bool { return s.Status().State == speech.StateReady })
	if err := s.Remove(); err != nil || s.Status().State != speech.StateAbsent {
		t.Errorf("remove: %v, %+v", err, s.Status())
	}
}

func TestSpeech_DigestMismatchFails(t *testing.T) {
	dir, release := t.TempDir(), make(chan struct{})
	close(release)
	s := speech.New(&fakeTools{}, dir, pins(t, []byte("a small model"), digest([]byte("another")), release))
	s.Install()
	waittest.Until(t, "failed", func() bool { return s.Status().State == speech.StateFailed })
	if s.Status().Error == "" {
		t.Error("no reason")
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*")); len(left) != 0 {
		t.Errorf("files stay: %v", left)
	}
}

func TestDuration(t *testing.T) {
	// One second of 16 kHz mono PCM, with a fmt chunk of the given tag.
	wav := func(tag uint16, rate uint32, fmtSize int) []byte {
		le := binary.LittleEndian
		f := le.AppendUint16(le.AppendUint16(nil, tag), 1)
		f = le.AppendUint32(le.AppendUint32(f, rate), 2*rate)
		f = le.AppendUint16(le.AppendUint16(f, 2), 16)
		if fmtSize == 40 {
			f = le.AppendUint16(le.AppendUint16(f, 22), 16)
			f = le.AppendUint16(le.AppendUint32(f, 4), 1) // the sub format is PCM
			f = append(f, make([]byte, 14)...)
		}
		b := append([]byte("RIFF\x00\x00\x00\x00WAVEfmt "), le.AppendUint32(nil, uint32(len(f)))...)
		b = append(append(b, f...), "data"...)
		return append(le.AppendUint32(b, 32000), make([]byte, 32000)...)
	}
	for _, tc := range []struct {
		name string
		wav  []byte
		ok   bool
	}{
		{"PCM", wav(1, 16000, 16), true},
		{"extensible PCM", wav(0xFFFE, 16000, 40), true},
		{"another rate", wav(1, 44100, 16), false},
		{"no WAV", []byte("OggS"), false},
	} {
		d, ok := speech.Duration(tc.wav)
		if ok != tc.ok || (ok && d != time.Second) {
			t.Errorf("%s: %v %v", tc.name, d, ok)
		}
	}
}

// pins points at a model server that sends half of the model, and waits for release.
func pins(t *testing.T, model []byte, sum string, release <-chan struct{}) speech.Pins {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(model[:len(model)/2])
		w.(http.Flusher).Flush()
		<-release
		_, _ = w.Write(model[len(model)/2:])
	}))
	t.Cleanup(srv.Close)
	return speech.Pins{
		Platform: "test-arm64", Program: map[atb.Platform]atb.Asset{"test-arm64": {URL: "unused", SHA256: "abc"}},
		ModelURL: srv.URL + "/model.bin", ModelSHA256: sum, ModelBytes: int64(len(model)),
	}
}

func digest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
