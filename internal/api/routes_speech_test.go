package api_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	atb "github.com/trebi-ai/agent-toolbed"

	"github.com/trebi-ai/trebi/internal/api"
	"github.com/trebi-ai/trebi/internal/speech"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/tools"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// speechProgram is a fake installer and its whisper-cli, a shell script.
type speechProgram string

func (p speechProgram) Exact(context.Context, atb.Exact, bool) (string, error) {
	if p == "" {
		return "", errors.New("not on this machine")
	}
	return string(p), nil
}

func TestSpeech_Transcribe(t *testing.T) {
	log := filepath.Join(t.TempDir(), "args")
	r, dir := startSpeechRig(t, `echo "$@" > "`+log+`"; echo " Hello there."; echo "a warning" >&2`, true)
	code, out := transcribe(t, r, nil, wavFile(16000))
	if code != http.StatusOK || out["text"] != "Hello there." {
		t.Fatalf("%d %v", code, out)
	}
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Fields(string(raw))
	if len(args) != 8 || args[1] != filepath.Join(dir, "model.bin") || !slices.Equal(args[4:], []string{"-l", "auto", "-nt", "-np"}) {
		t.Fatalf("args %q", args)
	}
	if _, err := os.Stat(args[3]); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the recording stays at %s: %v", args[3], err)
	}
}

func TestSpeech_Refuses(t *testing.T) {
	mp4 := []byte("\x00\x00\x00\x18ftypmp42\x00\x00\x00\x00mp42isom")
	for _, tc := range []struct {
		name, script string
		ready        bool
		body         []byte
		want         int
		code         string
	}{
		{"not ready", "", false, wavFile(16000), 409, "conflict"},
		{"MP4", "", true, mp4, 415, "unsupported_media_type"},
		{"another rate", "", true, wavFile(44100), 415, "unsupported_media_type"},
		{"too large", "", true, make([]byte, 10<<20+1), 413, "too_large"},
		{"empty", "", true, nil, 400, "validation"},
		{"program error", "exit 3", true, wavFile(16000), 500, "internal"},
	} {
		r, _ := startSpeechRig(t, tc.script, tc.ready)
		code, out := transcribe(t, r, nil, tc.body)
		e, _ := out["error"].(map[string]any)
		if code != tc.want || e["code"] != tc.code {
			t.Errorf("%s: %d %v, want %d %s", tc.name, code, out, tc.want, tc.code)
		}
	}
	r, _ := startSpeechRig(t, "echo ' [BLANK_AUDIO]'", true)
	if code, out := transcribe(t, r, nil, wavFile(16000)); code != http.StatusOK || out["text"] != "" {
		t.Errorf("silence: %d %v", code, out)
	}
}

func TestSpeech_Member(t *testing.T) {
	r, _ := startSpeechRig(t, "echo hi", true)
	dir := t.TempDir()
	writeAgentFile(t, dir, "ops")
	if code, ws := r.as(t, nil, http.MethodPost, "/v1/workspaces", map[string]any{"path": dir, "name": "home", "people": []map[string]any{
		{"name": "Fritz", "ids": []string{"ops@example.com"}, "role": "admin"},
		{"name": "Emma", "ids": []string{"emma@y.io"}},
	}}); code != http.StatusCreated {
		t.Fatalf("workspace %d %v", code, ws)
	}
	for _, tc := range []struct {
		method, path string
		want         int
	}{
		{http.MethodGet, "/v1/speech", 200},
		{http.MethodPost, "/v1/speech/install", 403},
		{http.MethodDelete, "/v1/speech?confirm=1", 403},
	} {
		if code, out := r.as(t, phoneOf("Emma"), tc.method, r.base+tc.path, nil); code != tc.want {
			t.Errorf("%s %s: %d %v, want %d", tc.method, tc.path, code, out, tc.want)
		}
	}
	if code, out := transcribe(t, r, phoneOf("Emma"), wavFile(16000)); code != http.StatusOK || out["text"] != "hi" {
		t.Errorf("transcribe: %d %v", code, out)
	}
}

func TestSpeech_FirstRunAtStart(t *testing.T) {
	for _, tc := range []struct {
		name        string
		ready, slow bool
		want        int
	}{
		{"slow program with the files", true, true, 1},
		{"no model", false, true, 0},
		{"fast program", true, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runs := filepath.Join(t.TempDir(), "runs")
			count := func() int {
				raw, _ := os.ReadFile(runs) // no file means no run
				return strings.Count(string(raw), "\n")
			}
			svc, _ := newSpeech(t, `echo run >> "`+runs+`"`, tc.ready, tc.slow)
			r := &viewRig{}
			r.Server, r.base = startTestServerSeeded(t, api.Options{Speech: svc}, nil)
			if tc.want > 0 {
				waittest.Until(t, "the first run", func() bool { return count() == tc.want })
			} else {
				time.Sleep(300 * time.Millisecond) // time for a run that must not start
			}
			if got := count(); got != tc.want {
				t.Errorf("runs %d, want %d", got, tc.want)
			}
			if tc.ready && svc.Status().State != speech.StateReady {
				t.Errorf("state %+v", svc.Status())
			}
		})
	}
}

// startSpeechRig serves speech with a program that runs script. With ready,
// the model is there. It returns the folder of the speech files.
func startSpeechRig(t *testing.T, script string, ready bool) (*viewRig, string) {
	t.Helper()
	svc, dir := newSpeech(t, script, ready, false)
	r := &viewRig{}
	r.Server, r.base = startTestServerSeeded(t, api.Options{Speech: svc}, func(st *store.Store) { r.st = st })
	return r, dir
}

// newSpeech makes the speech service of startSpeechRig. With slow, the program
// has a slow first run.
func newSpeech(t *testing.T, script string, ready, slow bool) (*speech.Service, string) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(t.TempDir(), "whisper-cli")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if ready {
		writeTestFile(t, filepath.Join(dir, "model.bin"), "m")
	}
	return speech.New(speechProgram(bin), dir, speech.Pins{
		Platform: "test-arm64", Program: map[atb.Platform]atb.Asset{"test-arm64": {SHA256: "abc"}},
		ModelURL: "http://unused/model.bin", ModelBytes: 1, SlowFirstRun: slow,
	}), dir
}

// wavFile is a WAV header of the rate with two samples.
func wavFile(rate uint32) []byte {
	le := binary.LittleEndian
	b := []byte("RIFF")
	b = le.AppendUint32(b, 40)
	b = append(b, "WAVEfmt "...)
	b = le.AppendUint32(b, 16)
	b = le.AppendUint16(le.AppendUint16(b, 1), 1) // PCM, mono
	b = le.AppendUint32(le.AppendUint32(b, rate), 2*rate)
	b = le.AppendUint16(le.AppendUint16(b, 2), 16)
	b = append(b, "data"...)
	return append(le.AppendUint32(b, 4), 1, 0, 2, 0)
}

// transcribe posts a recording as the actor, and gives the status and the reply.
func transcribe(t *testing.T, r *viewRig, actor *tools.Actor, body []byte) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, r.base+"/v1/speech/transcriptions", bytes.NewReader(body))
	req.Header.Set("Content-Type", "audio/wav")
	if actor != nil {
		req = req.WithContext(tools.WithActor(req.Context(), *actor))
	}
	rec := httptest.NewRecorder()
	r.Root().ServeHTTP(rec, req)
	var out map[string]any
	_ = json.NewDecoder(io.Reader(rec.Body)).Decode(&out)
	return rec.Code, out
}
