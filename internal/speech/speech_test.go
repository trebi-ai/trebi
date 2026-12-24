package speech_test

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	atb "github.com/trebi-ai/agent-toolbed"

	"github.com/trebi-ai/trebi/internal/speech"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// fakeTools is an installer: the program is there after an install.
type fakeTools struct {
	installed atomic.Bool
	bin       string
}

func (f *fakeTools) Exact(_ context.Context, _ atb.Exact, install bool) (string, error) {
	if install {
		f.installed.Store(true)
	}
	if !f.installed.Load() {
		return "", errors.New("not on this machine")
	}
	return f.bin, nil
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

func TestSpeech_FirstRunBeforeReady(t *testing.T) {
	model := []byte("a small model")
	for _, tc := range []struct {
		name, exit string
		hasModel   bool
	}{
		{"new install", "0", false},
		{"the program fails", "3", false},
		{"only the program is missing", "0", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, release, sent := t.TempDir(), filepath.Join(t.TempDir(), "release"), make(chan struct{})
			close(sent)
			if tc.hasModel {
				if err := os.WriteFile(filepath.Join(dir, "model.bin"), model, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			bin := filepath.Join(t.TempDir(), "whisper-cli")
			script := "#!/bin/sh\nwhile [ ! -f '" + release + "' ]; do sleep 0.02; done\nexit " + tc.exit + "\n"
			if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			p := pins(t, model, digest(model), sent)
			p.SlowFirstRun = true
			s := speech.New(&fakeTools{bin: bin}, dir, p)
			s.Install()
			// The recording file shows that the program runs.
			waittest.Until(t, "the first run", func() bool {
				runs, _ := filepath.Glob(filepath.Join(dir, "rec-*.wav"))
				return len(runs) == 1
			})
			if got := s.Status(); got.State != speech.StateDownloading || got.DoneBytes != got.TotalBytes {
				t.Errorf("during the first run: %+v", got)
			}
			if err := s.Remove(); !errors.Is(err, speech.ErrBusy) {
				t.Errorf("remove during the first run: %v", err)
			}
			if err := os.WriteFile(release, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			waittest.Until(t, "ready", func() bool { return s.Status().State == speech.StateReady })
		})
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
