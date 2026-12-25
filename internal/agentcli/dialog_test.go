package agentcli

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestWaitReadyLoop_StuckTrustIsWaiting(t *testing.T) {
	t.Parallel()
	screen := "Is this a project you created or one you trust?\n❯ 1. Yes, I trust this folder\n  2. No, exit\nEnter to confirm"
	clock := time.Unix(0, 0)
	var sent []Action
	io := readyIO{
		read:    func() (string, error) { return screen, nil },
		sendKey: func(key string) error { sent = append(sent, Action{Key: key}); return nil },
		send:    func(text string) error { sent = append(sent, Action{Text: text}); return nil },
		sleep:   func(d time.Duration) { clock = clock.Add(d) },
		now:     func() time.Time { return clock },
	}
	err := waitReadyLoop(claudeTool{}, io, 30*time.Second)
	if !errors.Is(err, ErrDialogWaiting) {
		t.Fatalf("want ErrDialogWaiting, got %v", err)
	}
	var dw *DialogWaitingError
	if !errors.As(err, &dw) || dw.Question == "" {
		t.Fatalf("want DialogWaitingError with question, got %#v", err)
	}
	if len(sent) != MaxDialogTries {
		t.Fatalf("sent %d times, want %d: %+v", len(sent), MaxDialogTries, sent)
	}
	for _, a := range sent {
		if a.Text != "1" {
			t.Fatalf("want Text=1, got %+v", a)
		}
	}
}

func TestWaitReadyLoop_UnknownChoiceIsWaiting(t *testing.T) {
	t.Parallel()
	screen := "Allow outbound network?\n❯ 1. Yes\n  2. No\nEnter to confirm · Esc to cancel"
	if len((claudeTool{}).HandleStartup(screen)) != 0 {
		t.Fatal("fixture must not be in the auto-answer catalog")
	}
	clock := time.Unix(0, 0)
	io := readyIO{
		read:  func() (string, error) { return screen, nil },
		sleep: func(d time.Duration) { clock = clock.Add(d) },
		now:   func() time.Time { return clock },
	}
	err := waitReadyLoop(claudeTool{}, io, 30*time.Second)
	if !errors.Is(err, ErrDialogWaiting) {
		t.Fatalf("want ErrDialogWaiting, got %v", err)
	}
}

func TestClaudeTrustGoldenCursorOnNo(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("testdata", "screens", "claude", "startup-trust-no-default", "01-trust-folder.txt"))
	if err != nil {
		t.Fatal(err)
	}
	acts := (claudeTool{}).HandleStartup(string(data))
	if len(acts) != 2 || acts[0].Key != "down" || acts[1].Key != "enter" {
		t.Fatalf("golden actions %+v, want down then enter", acts)
	}
}

func TestTrustYesActionsUnnumberedNoFirst(t *testing.T) {
	t.Parallel()
	noFirst := "Is this a project you created or one you trust?\n❯ No, exit\n  Yes, I trust this folder\nEnter to confirm"
	acts := TrustYesActions(noFirst)
	if len(acts) != 2 || acts[0].Key != "down" || acts[1].Key != "enter" {
		t.Fatalf("no first: %+v", acts)
	}
	noBelow := "Is this a project you created or one you trust?\n  Yes, I trust this folder\n❯ No, exit\nEnter to confirm"
	acts = TrustYesActions(noBelow)
	if len(acts) != 2 || acts[0].Key != "up" || acts[1].Key != "enter" {
		t.Fatalf("no below: %+v", acts)
	}
	yes := "Is this a project you created or one you trust?\n❯ Yes, I trust this folder\n  No, exit\nEnter to confirm"
	acts = TrustYesActions(yes)
	if len(acts) != 1 || acts[0].Key != "enter" {
		t.Fatalf("yes highlighted: %+v", acts)
	}
}

func TestDialogKeyKeepsWholeCharacters(t *testing.T) {
	t.Parallel()
	if key := DialogKey("a"+strings.Repeat("é", 100), Action{Key: "enter"}); !utf8.ValidString(key) {
		t.Errorf("the key splits a character: %q", key)
	}
}
