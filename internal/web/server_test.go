package web

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHTTPSRedirect(t *testing.T) {
	tests := []struct {
		name, host, reqHost, target, want string
	}{
		{"full name", "docs.example.ts.net", "docs", "/a/b?x=1", "https://docs.example.ts.net/a/b?x=1"},
		{"root", "docs.example.ts.net", "docs", "/", "https://docs.example.ts.net/"},
		{"no suffix uses request host", "", "docs:80", "/a", "https://docs/a"},
		{"encoded leading slash stays on host", "docs.example.ts.net", "docs", "/%2Fevil.com/", "https://docs.example.ts.net/%2Fevil.com/"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest("POST", tt.target, nil)
			req.Host = tt.reqHost
			rec := httptest.NewRecorder()
			HTTPSRedirect(tt.host).ServeHTTP(rec, req)
			if rec.Code != http.StatusPermanentRedirect {
				t.Errorf("status = %d, want %d", rec.Code, http.StatusPermanentRedirect)
			}
			if got := rec.Header().Get("Location"); got != tt.want {
				t.Errorf("Location = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestNewServerTimeouts(t *testing.T) {
	srv := NewServer(http.NotFoundHandler())
	if srv.ReadHeaderTimeout == 0 || srv.IdleTimeout == 0 {
		t.Errorf("timeouts not set: ReadHeaderTimeout=%v IdleTimeout=%v", srv.ReadHeaderTimeout, srv.IdleTimeout)
	}
}
