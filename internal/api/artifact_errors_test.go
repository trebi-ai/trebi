package api

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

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
