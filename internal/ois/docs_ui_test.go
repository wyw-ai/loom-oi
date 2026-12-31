package ois

import (
	"strings"
	"testing"
)

func TestDocsPage(t *testing.T) {
	f := testFixture(t, nil)
	page := f.must("GET", "/docs", "", nil, 200)
	if !strings.HasPrefix(page.header.Get("Content-Type"), "text/html") ||
		!strings.Contains(page.header.Get("Content-Security-Policy"), "frame-ancestors 'none'") ||
		strings.Contains(page.raw, "secret-admin") {
		t.Fatal("unexpected documentation page or security headers")
	}
	for _, path := range []string{"/api/v1/consumer/docs", "/api/v1/docs"} {
		token := ""
		if path == "/api/v1/docs" {
			token = "secret-admin"
		}
		got := f.request("POST", path, token, map[string]any{}, map[string]string{"Origin": f.http.URL})
		if got.status != 200 || got.data["items"] == nil {
			t.Errorf("same origin %s = %d %s", path, got.status, got.raw)
		}
		foreign := f.request("POST", path, token, map[string]any{}, map[string]string{"Origin": "https://other.example"})
		if foreign.status != 403 {
			t.Errorf("foreign origin %s = %d", path, foreign.status)
		}
	}
}
