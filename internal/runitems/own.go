package runitems

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/trebi-ai/trebi/internal/skills"
	"github.com/trebi-ai/trebi/internal/tools"
)

// Values of run_item_own.note.
const (
	noteAssistant = "assistant"
	noteCopy      = "copy"
)

func sourceOf(note string) string {
	switch note {
	case noteAssistant:
		return "Added by the assistant"
	case noteCopy:
		return "Your copy for runs"
	}
	return "Added for runs"
}

// Add keeps a new item in Trebi. It is on for all harnesses.
func (s *Service) Add(ctx context.Context, r AddRequest) (Detail, error) { //nolint:gocyclo // one check for each field, one case for each kind
	r.Name, r.Source = strings.TrimSpace(r.Name), strings.TrimSpace(r.Source)
	if r.Kind != KindSkill && r.Kind != KindMCP && r.Kind != KindInstruction {
		return Detail{}, badField("kind", "the kind is skill, mcp, or instruction")
	}
	if r.Name == "" || strings.ContainsAny(r.Name, "\r\n") {
		return Detail{}, badField("name", "give a name of one line")
	}
	if r.Source == "" {
		return Detail{}, badField("source", "give a source")
	}
	if r.Kind == KindMCP && !serverName.MatchString(r.Name) {
		return Detail{}, badField("name", "a server name has only letters, digits, - and _")
	}
	by, byAssistant := tools.ActorFrom(ctx)
	note, body := "", r.Source
	if byAssistant {
		note = noteAssistant
	}
	var w writes
	w.add(`DELETE FROM run_item_choices WHERE kind = ? AND name = ?`, r.Kind, r.Name)
	if r.Kind == KindSkill {
		// A download takes time, and each run start needs s.mu.
		s.adds.Lock()
		defer s.adds.Unlock()
		if err := s.nameFree(ctx, r.Kind, r.Name); err != nil {
			return Detail{}, err
		}
		created := &skills.CreatedBy{ActorKind: "user"}
		if byAssistant {
			created = &skills.CreatedBy{ActorKind: by.Kind, Job: by.Job, RunID: by.RunID}
		}
		if err := s.addSkill(ctx, r, created); err != nil {
			return Detail{}, err
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.write(ctx, w, itemKey{r.Kind, r.Name})
	}
	if r.Kind == KindMCP {
		var err error
		if body, err = serverBody(r.Source); err != nil {
			return Detail{}, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	v, err := s.load(ctx, false)
	if err != nil {
		return Detail{}, err
	}
	if v.named(r.Kind, r.Name) != nil {
		return Detail{}, ErrNameTaken
	}
	w.insertOwn(r.Kind, r.Name, body, note)
	return s.write(ctx, w, itemKey{r.Kind, r.Name})
}

func (s *Service) nameFree(ctx context.Context, kind Kind, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, err := s.load(ctx, false)
	if err == nil && v.named(kind, name) != nil {
		return ErrNameTaken
	}
	return err
}

func (w *writes) insertOwn(kind Kind, name, body, note string) {
	at := now()
	w.add(`INSERT INTO run_item_own (kind, name, body, note, created_at, updated_at) VALUES (?,?,?,?,?,?)`, kind, name, body, note, at, at)
}

// write commits w and gives the item of key as it is now.
func (s *Service) write(ctx context.Context, w writes, key itemKey) (Detail, error) {
	if err := s.commit(ctx, w); err != nil {
		return Detail{}, err
	}
	s.emit(ctx, key.id())
	v, err := s.load(ctx, false)
	if err != nil {
		return Detail{}, err
	}
	e, err := v.find(key.id())
	if err != nil {
		return Detail{}, err
	}
	return s.detail(v, e), nil
}

func (s *Service) addSkill(ctx context.Context, r AddRequest, by *skills.CreatedBy) error {
	if err := skills.CheckName(r.Name); err != nil {
		return badField("name", "a skill name has only small letters, digits, and dashes")
	}
	src := skills.Source{Kind: "git", URL: r.Source}
	switch {
	case strings.HasPrefix(r.Source, "~/"):
		src = skills.Source{Kind: "folder", Path: filepath.Join(s.home, r.Source[2:])}
	case filepath.IsAbs(r.Source):
		src = skills.Source{Kind: "folder", Path: r.Source}
	case src.Validate() != nil:
		return badField("source", "give the full path of a folder, or a link that starts with https://, ssh://, or git@")
	case linkHasKey(r.Source):
		return badField("source", "the link holds a key")
	}
	_, err := s.o.Skills.Create(ctx, skills.CreateOpts{Ref: skills.GlobalRef(r.Name), Source: &src, CreatedBy: by})
	switch {
	case errors.Is(err, skills.ErrExists):
		return ErrNameTaken
	case err != nil && src.Kind == "folder":
		return badField("source", "this folder does not have a skill")
	case err != nil:
		return fmt.Errorf("%w: %w", ErrDownload, err)
	}
	return nil
}

// serverBody reads an address or a command line. The body goes to disk, so a
// source with a key is refused.
func serverBody(source string) (string, error) {
	var m agentwire.MCPServer
	if strings.HasPrefix(source, "http://") || strings.HasPrefix(source, "https://") {
		m.URL = source
	} else {
		words, ok := splitWords(source)
		if !ok {
			return "", badField("source", "the command has a quote with no end")
		}
		m.Command, m.Args = words[0], words[1:]
	}
	if serverHasKey(m) {
		return "", badField("source", "the source has a value that can be a key. Put this server into the file of a harness")
	}
	b, err := json.Marshal(m)
	return string(b), err
}

// splitWords cuts a command line at its spaces. Quotes keep a word together.
func splitWords(line string) ([]string, bool) {
	var out []string
	var b strings.Builder
	quote, inWord := rune(0), false
	for _, r := range line {
		switch {
		case quote != 0 && r == quote:
			quote = 0
		case quote == 0 && (r == '\'' || r == '"'):
			quote, inWord = r, true
		case quote == 0 && (r == ' ' || r == '\t' || r == '\n'):
			if inWord {
				out = append(out, b.String())
			}
			b.Reset()
			inWord = false
		default:
			b.WriteRune(r)
			inWord = true
		}
	}
	if inWord {
		out = append(out, b.String())
	}
	return out, quote == 0 && len(out) > 0
}

// Edit sets the text of a section of Trebi. hash is the hash of the text
// that the caller read.
func (s *Service) Edit(ctx context.Context, id, text, hash string) (Detail, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, err := s.load(ctx, false)
	if err != nil {
		return Detail{}, err
	}
	e, err := v.find(id)
	if err != nil {
		return Detail{}, err
	}
	text = strings.TrimSpace(text)
	switch {
	case e.own == nil || e.kind != KindInstruction:
		return Detail{}, ErrLocked
	case text == "":
		return Detail{}, badField("text", "give a text")
	case hash != hashOf(e.own.text):
		return Detail{}, ErrChanged
	}
	var w writes
	w.add(`UPDATE run_item_own SET body = ?, updated_at = ? WHERE kind = ? AND name = ?`, text, now(), e.kind, e.name)
	return s.write(ctx, w, e.key())
}

// Remove deletes an item that a person or the assistant added to Trebi.
func (s *Service) Remove(ctx context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, err := s.load(ctx, false)
	if err != nil {
		return err
	}
	e, err := v.find(id)
	if err != nil {
		return err
	}
	if e.own == nil || !e.own.removable {
		return ErrLocked
	}
	if e.kind == KindSkill {
		if err := s.o.Skills.Delete(ctx, skills.GlobalRef(e.name)); err != nil {
			return err
		}
	}
	var w writes
	w.add(`DELETE FROM run_item_own WHERE kind = ? AND name = ?`, e.kind, e.name)
	w.add(`DELETE FROM run_item_choices WHERE kind = ? AND name = ?`, e.kind, e.name)
	if err := s.commit(ctx, w); err != nil {
		return err
	}
	s.resolve(ctx, loginSubject(e.name), "removed")
	s.emit(ctx, id)
	return nil
}

// Copy keeps an editable copy of a section, and turns the original off.
func (s *Service) Copy(ctx context.Context, id, name string) (CopyResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, err := s.load(ctx, false)
	if err != nil {
		return CopyResult{}, err
	}
	e, err := v.find(id)
	if err != nil {
		return CopyResult{}, err
	}
	if e.kind != KindInstruction {
		return CopyResult{}, ErrLocked
	}
	if name = strings.TrimSpace(name); name == "" {
		name = e.name + " (copy)"
	}
	if v.named(KindInstruction, name) != nil {
		return CopyResult{}, ErrNameTaken
	}
	text := s.detail(v, e).Text
	e.choice.all, e.choice.except = false, nil
	var w writes
	w.save(e, v.def())
	w.add(`DELETE FROM run_item_choices WHERE kind = ? AND name = ?`, KindInstruction, name)
	w.insertOwn(KindInstruction, name, text, noteCopy)
	copied, err := s.write(ctx, w, itemKey{KindInstruction, name})
	if err != nil {
		return CopyResult{}, err
	}
	s.emit(ctx, id)
	return CopyResult{Copy: copied, Original: s.item(v, e)}, nil
}
