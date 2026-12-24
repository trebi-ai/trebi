package api

import (
	"errors"
	"io"
	"net/http"

	"github.com/trebi-ai/trebi/internal/speech"
)

// maxRecording is the largest recording that the daemon takes.
const maxRecording = 10 << 20

func (s *Server) routeSpeech(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/speech", s.handleSpeech)
	mux.HandleFunc("POST /v1/speech/install", s.handleSpeechInstall)
	mux.HandleFunc("DELETE /v1/speech", s.handleSpeechRemove)
	mux.HandleFunc("POST /v1/speech/transcriptions", s.handleTranscription)
}

// BindSpeech swaps in the daemon's speech service, which also reads the voice
// messages of channels.
func (s *Server) BindSpeech(sp *speech.Service) { bind(&s.speech, sp) }

func (s *Server) handleSpeech(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.speech.Status())
}

// speechSupported answers 503 on a machine with no speech program.
func (s *Server) speechSupported(w http.ResponseWriter) bool {
	if !s.speech.Supported() {
		writeErr(w, http.StatusServiceUnavailable, "unavailable", "speech to text is not available on this machine")
		return false
	}
	return true
}

func (s *Server) handleSpeechInstall(w http.ResponseWriter, _ *http.Request) {
	if !s.speechSupported(w) {
		return
	}
	s.speech.Install()
	writeJSON(w, http.StatusAccepted, s.speech.Status())
}

func (s *Server) handleSpeechRemove(w http.ResponseWriter, _ *http.Request) {
	if err := s.speech.Remove(); err != nil {
		writeSpeechErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.speech.Status())
}

func (s *Server) handleTranscription(w http.ResponseWriter, r *http.Request) {
	if !s.speechSupported(w) {
		return
	}
	wav, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRecording))
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		writeErr(w, http.StatusRequestEntityTooLarge, "too_large", "the recording is over 10 MiB")
		return
	case err != nil || len(wav) == 0:
		writeErr(w, http.StatusBadRequest, "validation", "the recording is empty or did not arrive")
		return
	}
	text, err := s.speech.Transcribe(r.Context(), wav)
	if err != nil {
		writeSpeechErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"text": text})
}

func writeSpeechErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, speech.ErrFormat):
		writeErr(w, http.StatusUnsupportedMediaType, "unsupported_media_type", err.Error())
	case errors.Is(err, speech.ErrNotReady), errors.Is(err, speech.ErrBusy):
		writeErr(w, http.StatusConflict, "conflict", err.Error())
	default:
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
	}
}
