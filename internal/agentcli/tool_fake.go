package agentcli

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"
	config "github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/harness"
)

// fakeTool drives the `fake` binary (cmd/fake). It exists so eval trials can
// exercise login and logout without touching a vendor account. Default
// invocation (no subcommand) is canned-reply mode: one assistant turn.
type fakeTool struct{}

func (fakeTool) Name() string { return Fake }

func (fakeTool) Match(command string) bool {
	fields := strings.Fields(command)
	if len(fields) == 0 {
		return false
	}
	return filepath.Base(fields[0]) == Fake
}

func (fakeTool) PrepareLaunch(command string) LaunchPlan { return LaunchPlan{Command: command} }

func (fakeTool) PrepareResume(command, sessionID string) (LaunchPlan, error) {
	return LaunchPlan{}, ErrResumeUnsupported
}

func (fakeTool) IsReady(screen string) bool           { return true }
func (fakeTool) HandleStartup(screen string) []Action { return nil }
func (fakeTool) PostReadyDelay() time.Duration        { return 0 }

func (fakeTool) TranscriptPath(home, workingDir, sessionID string) (string, error) {
	return filepath.Join(config.HarnessDir(Fake), "transcript.jsonl"), nil
}

// fakeRow is one line of the transcript of the fake harness: a turn of a
// role with text, or a turn that holds tool calls.
type fakeRow struct {
	Role string `json:"role"`
	Text string `json:"text"`
	// Tools are the calls of the turn: a name, the input as the vendor
	// sends it, and the output.
	Tools []struct {
		Name   string `json:"name"`
		Input  string `json:"input"`
		Output string `json:"output"`
	} `json:"tools"`
}

// ParseTranscript reads one JSON line per turn. A line with tools and no
// role is a turn of the role tools.
func (fakeTool) ParseTranscript(r io.Reader) ([]Turn, error) {
	sc := bufio.NewScanner(r)
	var turns []Turn
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var row fakeRow
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			continue
		}
		turn := Turn{Role: row.Role, Text: row.Text, At: time.Now().UTC()}
		switch {
		case row.Role != "":
		case len(row.Tools) > 0:
			turn.Role = "tools"
		default:
			turn.Role = "assistant"
		}
		for _, c := range row.Tools {
			turn.Tools = append(turn.Tools, ToolCall{Name: c.Name, Input: c.Input, Output: c.Output,
				Label: StepLabel(c.Name, c.Input), Kind: string(agentwire.ClassifyTool(c.Name))})
		}
		turns = append(turns, turn)
	}
	return turns, sc.Err()
}

func (fakeTool) Lifecycle() LifecycleAdapter { return nil }

func (fakeTool) AuthCapabilities() harness.AuthCaps {
	return harness.AuthCaps{
		LoginModes: []string{harness.LoginRelay},
		LocalCmd:   "fake login",
		CredFile:   fakeCredFile(),
	}
}

func (fakeTool) ProbeAuth(context.Context) harness.AuthStatus {
	st := authBase(Fake)
	if os.Getenv("TREBI_FAKE_HARNESS") != "" || fileExists(fakeCredFile()) {
		st.Status = harness.AuthOK
		return st
	}
	st.Status = harness.AuthMissing
	st.Hint = loginHint(Fake)
	return st
}

func fakeCredFile() string { return filepath.Join(config.HarnessDir(Fake), "auth.json") }
