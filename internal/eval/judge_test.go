package eval

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestJudgeConfirmFail(t *testing.T) {
	failJSON := `echo '{"score":0,"verdict":"fail","evidence":"looks bad","unknown":false}'`
	passJSON := `echo '{"score":1,"verdict":"pass","evidence":"ok","unknown":false}'`
	tests := []struct {
		name    string
		script  string
		min     float64
		unknown bool
		verdict string
	}{
		{
			name:    "both fail keeps fail",
			script:  failJSON,
			min:     1.0,
			unknown: false,
			verdict: "fail",
		},
		{
			name:    "non-strict skip retry",
			script:  failJSON,
			min:     0.7,
			unknown: false,
			verdict: "fail",
		},
		{
			name:    "pass is not retried",
			script:  passJSON,
			min:     1.0,
			unknown: false,
			verdict: "pass",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stubClaude(t, tt.script)
			j := &judgeRunner{model: "claude-sonnet-5"}
			v, err := j.call(context.Background(), JudgeDim{Name: "d", Rubric: "r"}, tt.min, nil, nil, surfaceCLI)
			if err != nil {
				t.Fatalf("call: %v", err)
			}
			if v.Unknown != tt.unknown || v.Verdict != tt.verdict {
				t.Fatalf("got verdict=%s unknown=%v, want verdict=%s unknown=%v", v.Verdict, v.Unknown, tt.verdict, tt.unknown)
			}
		})
	}
}

// TestTrialInfraDimensionIsNotAPass pins the outcome side: a binary dimension
// whose judge never answered leaves the trial unproven, so it retries as infra
// rather than passing on the dimensions that did answer.
func TestTrialInfraDimensionIsNotAPass(t *testing.T) {
	t.Parallel()
	checks := []CheckResult{{Name: "c", Pass: true}}
	judge := []JudgeResult{
		{Name: "ok", Min: 1.0, Verdict: "pass", Pass: true},
		{Name: "dead", Min: 1.0, Infra: true, Unknown: true, Pass: true},
	}
	if got := trialOutcome(checks, judge); got != OutcomeInfraFailure {
		t.Fatalf("outcome %s, want infra-failure", got)
	}
	// A telemetry dimension never fails a trial, infra or not.
	tele := []JudgeResult{
		{Name: "ok", Min: 1.0, Verdict: "pass", Pass: true},
		{Name: "efficiency", Min: 0.5, Telemetry: true, Infra: true, Pass: true},
	}
	if got := trialOutcome(checks, tele); got != OutcomePass {
		t.Fatalf("outcome %s, want pass for telemetry infra", got)
	}
}

func stubClaude(t *testing.T, script string) {
	stubBin(t, "claude", script)
}

// stubBin puts a fake binary on PATH that runs the given script.
func stubBin(t *testing.T, name, script string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
}
