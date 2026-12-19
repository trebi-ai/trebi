package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/apps"
	"github.com/trebi-ai/trebi/internal/artifacts"
)

func TestArtifactAskErrors(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		err    error
		status int
		code   string
	}{
		{&artifacts.ModelError{Err: errors.New("exit status 1")}, http.StatusBadGateway, "operation_failed"},
		{&artifacts.LimitError{What: "ask_bytes", Limit: 10}, http.StatusRequestEntityTooLarge, "too_large"},
		{fmt.Errorf("%w: harness x is not installed", artifacts.ErrUnavailable), http.StatusServiceUnavailable, "unavailable"},
		{&artifacts.RateLimitError{RetryAfter: time.Minute}, http.StatusTooManyRequests, "rate_limited"},
	} {
		w := httptest.NewRecorder()
		writeArtifactErr(w, c.err)
		if w.Code != c.status || !strings.Contains(w.Body.String(), `"code":"`+c.code+`"`) {
			t.Errorf("%T: %d %s", c.err, w.Code, w.Body)
		}
	}
}

// TestTryWriteArtifactErrCheck proves the reply of a refused app check: 422
// invalid, with the report of the check and the field of the failed step.
func TestTryWriteArtifactErrCheck(t *testing.T) {
	t.Parallel()
	chk := &apps.CheckError{Report: apps.CheckReport{Steps: []apps.CheckResult{
		{Step: apps.StepLint, Status: apps.CheckFail, Command: "uv run --frozen ruff check", ExitCode: 1, Output: "F401 unused import"},
	}}}
	w := httptest.NewRecorder()
	if !tryWriteArtifactErr(w, fmt.Errorf("save designs: %w", chk)) {
		t.Fatal("tryWriteArtifactErr wrote nothing for the error of a check")
	}
	var env struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
			Details struct {
				Fields []artifacts.FieldError `json:"fields"`
				Checks apps.CheckReport       `json:"checks"`
			} `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("%d %s: %v", w.Code, w.Body, err)
	}
	d := env.Error.Details
	// The handler writes the text of the error that it got, as its other cases do.
	if w.Code != http.StatusUnprocessableEntity || env.Error.Code != "invalid" || env.Error.Message != "save designs: "+chk.Error() || d.Checks.Passed ||
		len(d.Checks.Steps) != 1 || d.Checks.Steps[0].Step != apps.StepLint || d.Checks.Steps[0].Status != apps.CheckFail ||
		len(d.Fields) != 1 || d.Fields[0].Field != "check.lint" || d.Fields[0].Message != "F401 unused import" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}
