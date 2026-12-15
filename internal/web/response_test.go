package web

import "testing"

func TestLocalPath(t *testing.T) {
	tests := map[string]string{
		"":                "",
		"/":               "/",
		"/about":          "/about",
		"/a//b":           "/a//b",
		"//evil.com":      "/evil.com",
		"///evil.com/x":   "/evil.com/x",
		"/\\evil.com":     "/evil.com",
		"\\\\evil.com":    "/evil.com",
		"https://x.com/a": "https://x.com/a",
		"relative/path":   "relative/path",
	}
	for in, want := range tests {
		if got := LocalPath(in); got != want {
			t.Errorf("LocalPath(%q) = %q, want %q", in, got, want)
		}
	}
}
