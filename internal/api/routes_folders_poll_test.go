package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestFoldersResolveIsPollRoute(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequest(http.MethodGet, "/v1/linked-folders/resolve?path=%2Ftmp%2Fwork&message=secret", nil)
	if !isPollRoute(req) {
		t.Fatal("resolve route is not a poll route")
	}
	post := httptest.NewRequest(http.MethodPost, "/v1/linked-folders/resolve", nil)
	if isPollRoute(post) {
		t.Fatal("a POST is a poll route")
	}
}
