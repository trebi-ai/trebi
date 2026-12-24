// Package speech turns a voice recording into text with whisper.cpp on this
// machine. The audio goes to no other service, and Trebi does not log it or
// its text.
package speech

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	atb "github.com/trebi-ai/agent-toolbed"

	"github.com/trebi-ai/trebi/internal/connectors/protocol"
	"github.com/trebi-ai/trebi/internal/procgroup"
)

// The states of the speech files.
const (
	StateUnsupported = "unsupported"
	StateAbsent      = "absent"
	StateDownloading = "downloading"
	StateReady       = "ready"
	StateFailed      = "failed"
)

// The errors of Transcribe and Remove.
var (
	ErrNotReady = errors.New("speech is not ready on this machine")
	ErrFormat   = errors.New("the recording must be WAV, 16 bit PCM, mono, 16 kHz")
	ErrBusy     = errors.New("the download of the speech files runs now")
)

const (
	transcribeLimit = 3 * time.Minute
	programOutput   = 64 << 10
	recordingName   = "rec-*.wav"
)

// silenceRE matches a result that holds only marks such as [BLANK_AUDIO].
var silenceRE = regexp.MustCompile(`^(\s*(\[[^\]]*\]|\([^)]*\)))*\s*$`)

type exactTools interface {
	Exact(ctx context.Context, e atb.Exact, install bool) (string, error)
}

// Status is the state of the speech files. The bytes are those of the model.
type Status struct {
	State      string `json:"state"`
	DoneBytes  int64  `json:"done_bytes"`
	TotalBytes int64  `json:"total_bytes"`
	Error      string `json:"error"`
}

// Service owns the speech program and model of this machine.
type Service struct {
	tools exactTools
	dir   string
	pins  Pins
	turn  chan struct{} // one transcription at a time

	mu          sync.Mutex // guards downloading, done, and failure
	downloading bool
	done        int64
	failure     string
}

// New makes the service. dir holds the model. It removes the files that an
// earlier process left.
func New(tools exactTools, dir string, pins Pins) *Service {
	s := &Service{tools: tools, dir: dir, pins: pins, turn: make(chan struct{}, 1)}
	for _, pattern := range []string{"*.part", recordingName} {
		left, _ := filepath.Glob(filepath.Join(dir, pattern)) // the pattern is valid
		for _, f := range left {
			_ = os.Remove(f) // a later write replaces it
		}
	}
	return s
}

// Supported reports whether this machine has a speech program.
func (s *Service) Supported() bool { return s.pins.Program[s.pins.Platform].SHA256 != "" }

// Status gives the state of the speech files.
func (s *Service) Status() Status {
	if !s.Supported() {
		return Status{State: StateUnsupported}
	}
	out := Status{State: StateAbsent, TotalBytes: s.pins.ModelBytes}
	s.mu.Lock()
	downloading, done, failure := s.downloading, s.done, s.failure
	s.mu.Unlock()
	if downloading {
		out.State, out.DoneBytes = StateDownloading, done
		return out
	}
	if _, err := s.program(context.Background(), false); err == nil && s.hasModel() {
		out.State, out.DoneBytes = StateReady, s.pins.ModelBytes
	} else if failure != "" {
		out.State, out.Error = StateFailed, failure
	}
	return out
}

// Install starts the download of the program and the model, and returns. It
// does nothing during a download, or when both are there.
func (s *Service) Install() {
	if s.Status().State == StateReady {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.downloading {
		return
	}
	s.downloading, s.done, s.failure = true, 0, ""
	go func() {
		// The download goes on when the caller leaves.
		err := s.download(context.Background())
		s.mu.Lock()
		defer s.mu.Unlock()
		s.downloading = false
		if err != nil {
			s.failure = err.Error()
		}
	}()
}

// Remove deletes the model. Errors: ErrBusy, and that of the file system.
func (s *Service) Remove() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.downloading {
		return ErrBusy
	}
	s.failure = ""
	if err := os.Remove(s.model()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// Transcribe gives the text of a recording, or "" for silence. Errors:
// ErrFormat, ErrNotReady, the error of the program, and the end of ctx.
func (s *Service) Transcribe(ctx context.Context, wav []byte) (string, error) {
	if _, ok := Duration(wav); !ok {
		return "", ErrFormat
	}
	if !s.Supported() || !s.hasModel() {
		return "", ErrNotReady
	}
	bin, err := s.program(ctx, false)
	if err != nil {
		return "", ErrNotReady
	}
	return s.run(ctx, bin, wav)
}

// Warm runs a slow program one time on silence, so that it compiles its shaders
// before a person waits for it. It does nothing without the files. It returns
// when the program ends.
func (s *Service) Warm(ctx context.Context) {
	if !s.pins.SlowFirstRun || !s.hasModel() {
		return
	}
	bin, err := s.program(ctx, false)
	if err != nil {
		return
	}
	// The next use gives the error of the program to the person.
	if _, err := s.run(ctx, bin, silence()); err != nil && ctx.Err() == nil {
		slog.Warn("speech.warm_failed", "source", "speech", "err", err)
	}
}

// run waits for the turn and gives the text of the program for wav.
func (s *Service) run(ctx context.Context, bin string, wav []byte) (string, error) {
	select {
	case s.turn <- struct{}{}:
		defer func() { <-s.turn }()
	case <-ctx.Done():
		return "", ctx.Err()
	}
	file, err := os.CreateTemp(s.dir, recordingName) // mode 0600
	if err != nil {
		return "", err
	}
	defer func() { _ = os.Remove(file.Name()) }()
	_, err = file.Write(wav)
	if err := errors.Join(err, file.Close()); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, transcribeLimit)
	defer cancel()
	var text bytes.Buffer
	c := procgroup.Command{
		// Without -l auto, the program reads each recording as English.
		Args: []string{bin, "-m", s.model(), "-f", file.Name(), "-l", "auto", "-nt", "-np"},
		Dir:  s.dir, Env: protocol.BaseEnv(os.Environ()), Stdout: &text,
	}
	if stderr, err := c.Run(ctx, programOutput); err != nil {
		tail := strings.TrimSpace(string(stderr))
		return "", fmt.Errorf("speech program: %w: %s", errors.Join(err, ctx.Err()), tail[max(0, len(tail)-500):])
	}
	out := strings.TrimSpace(text.String())
	if silenceRE.MatchString(out) {
		return "", nil
	}
	return out, nil
}

func (s *Service) model() string { return filepath.Join(s.dir, path.Base(s.pins.ModelURL)) }

// hasModel is true for a model that passed its digest check.
func (s *Service) hasModel() bool {
	_, err := os.Stat(s.model())
	return err == nil
}

func (s *Service) program(ctx context.Context, install bool) (string, error) {
	return s.tools.Exact(ctx, atb.Exact{
		Name: "whisper", Source: "github:ggml-org/whisper.cpp", Version: programVersion, Bin: "whisper-cli", Assets: s.pins.Program,
	}, install)
}

// download gets the program first, then the model, then warms the program. The
// state stays downloading, with all bytes, until the warm-up ends.
func (s *Service) download(ctx context.Context) error {
	if _, err := s.program(ctx, true); err != nil {
		return fmt.Errorf("the speech program did not install: %w", err)
	}
	if !s.hasModel() {
		if err := s.downloadModel(ctx); err != nil {
			return err
		}
	}
	s.mu.Lock()
	s.done = s.pins.ModelBytes
	s.mu.Unlock()
	s.Warm(ctx)
	return nil
}

func (s *Service) downloadModel(ctx context.Context) error {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	part := s.model() + ".part"
	defer func() { _ = os.Remove(part) }() // gone after the rename
	if err := s.fetchModel(ctx, part); err != nil {
		return fmt.Errorf("the speech model did not download: %w", err)
	}
	return os.Rename(part, s.model())
}

// fetchModel writes the model to file and checks its digest.
func (s *Service) fetchModel(ctx context.Context, file string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.pins.ModelURL, nil)
	if err != nil {
		return err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %s", res.Status)
	}
	f, err := os.OpenFile(file, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	sum := sha256.New()
	// One byte over the size is enough to fail the check, and keeps the disk safe.
	_, err = io.Copy(io.MultiWriter(f, sum, progress{s}), io.LimitReader(res.Body, s.pins.ModelBytes+1))
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	if hex.EncodeToString(sum.Sum(nil)) != s.pins.ModelSHA256 {
		return errors.New("the file does not match its digest")
	}
	return nil
}

// progress counts the bytes of the model.
type progress struct{ s *Service }

func (p progress) Write(b []byte) (int, error) {
	p.s.mu.Lock()
	defer p.s.mu.Unlock()
	p.s.done += int64(len(b))
	return len(b), nil
}

// silence is two seconds in the format of Duration. The program can skip a
// sound under one second.
func silence() []byte {
	const data = 2 * 16000 * 2
	le := binary.LittleEndian
	b := append(le.AppendUint32([]byte("RIFF"), 36+data), "WAVEfmt "...)
	b = le.AppendUint16(le.AppendUint16(le.AppendUint32(b, 16), 1), 1)
	b = le.AppendUint32(le.AppendUint32(b, 16000), 32000)
	b = append(le.AppendUint16(le.AppendUint16(b, 2), 16), "data"...)
	return append(le.AppendUint32(b, data), make([]byte, data)...)
}

// Duration is the play time of a WAV file of 16 bit PCM, mono, 16 kHz. It is
// false for any other file, so it is also the format check of Transcribe.
func Duration(b []byte) (time.Duration, bool) {
	if len(b) < 12 || string(b[:4]) != "RIFF" || string(b[8:12]) != "WAVE" {
		return 0, false
	}
	le := binary.LittleEndian
	format := false
	for b = b[12:]; len(b) >= 8; {
		id, size := string(b[:4]), int(le.Uint32(b[4:8]))
		b = b[8:]
		switch id {
		case "data":
			return time.Duration(min(size, len(b))) * time.Second / 32000, format
		case "fmt ":
			if size < 16 || len(b) < 16 {
				return 0, false
			}
			tag := le.Uint16(b)
			// afconvert writes the extensible form, with the format in the sub format.
			if tag == 0xFFFE && size >= 40 && len(b) >= 40 {
				tag = le.Uint16(b[24:])
			}
			format = tag == 1 && le.Uint16(b[2:]) == 1 && le.Uint32(b[4:]) == 16000 && le.Uint16(b[14:]) == 16
		}
		// A chunk of an odd size has one byte of padding.
		b = b[min(len(b), size+size%2):]
	}
	return 0, false
}
