package speech_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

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

func TestSpeech_NoDigestIsUnsupported(t *testing.T) {
	p := speech.DefaultPins()
	p.Program = map[atb.Platform]atb.Asset{p.Platform: {URL: "unused"}}
	s := speech.New(&fakeTools{}, t.TempDir(), p)
	if s.Supported() || s.Status().State != speech.StateUnsupported {
		t.Errorf("%+v", s.Status())
	}
}

// A file that an earlier process left does not stay.
func TestSpeech_NewRemovesLeftFiles(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"model.bin.part", "rec-1.wav"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	speech.New(&fakeTools{}, dir, speech.DefaultPins())
	if left, _ := filepath.Glob(filepath.Join(dir, "*")); len(left) != 0 {
		t.Errorf("files stay: %v", left)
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
