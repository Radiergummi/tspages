package cli

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestResolveServer_FlagWins(t *testing.T) {
	got := resolveServer("https://flag.example.com", "https://env.example.com", nil)
	if got != "https://flag.example.com" {
		t.Errorf("got %q, want flag value", got)
	}
}

func TestResolveServer_EnvFallback(t *testing.T) {
	got := resolveServer("", "https://env.example.com", nil)
	if got != "https://env.example.com" {
		t.Errorf("got %q, want env value", got)
	}
}

func TestResolveServer_AutoDiscover(t *testing.T) {
	discover := func() (string, error) { return "https://pages.test.ts.net", nil }
	got := resolveServer("", "", discover)
	if got != "https://pages.test.ts.net" {
		t.Errorf("got %q, want discovered value", got)
	}
}

func TestResolveServer_NothingFound(t *testing.T) {
	got := resolveServer("", "", nil)
	if got != "" {
		t.Errorf("got %q, want empty", got)
	}
}

func TestResolveServer_TrailingSlash(t *testing.T) {
	got := resolveServer("https://example.com/", "", nil)
	if got != "https://example.com" {
		t.Errorf("got %q, want trailing slash stripped", got)
	}
}

func TestPrepareBody_Directory(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "index.html"), []byte("<h1>hi</h1>"), 0644)
	os.MkdirAll(filepath.Join(dir, "css"), 0755)
	os.WriteFile(filepath.Join(dir, "css", "style.css"), []byte("body{}"), 0644)

	body, filename, err := prepareBody(dir)
	if err != nil {
		t.Fatal(err)
	}
	if filename != "" {
		t.Errorf("directory should have no filename, got %q", filename)
	}

	// Verify it's a valid ZIP containing the expected files.
	r, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatalf("not a valid zip: %v", err)
	}
	names := make(map[string]bool)
	for _, f := range r.File {
		names[f.Name] = true
	}
	if !names["index.html"] {
		t.Error("zip missing index.html")
	}
	if !names["css/style.css"] {
		t.Error("zip missing css/style.css")
	}
}

func TestPrepareBody_File(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "README.md")
	os.WriteFile(p, []byte("# Hello"), 0644)

	body, filename, err := prepareBody(p)
	if err != nil {
		t.Fatal(err)
	}
	if filename != "README.md" {
		t.Errorf("filename = %q, want README.md", filename)
	}
	if string(body) != "# Hello" {
		t.Errorf("body = %q", body)
	}
}

func TestPrepareBody_NotFound(t *testing.T) {
	_, _, err := prepareBody("/nonexistent/path")
	if err == nil {
		t.Error("expected error for missing path")
	}
}

func TestZipDir_ExcludesDotAndNodeModules(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, ".git", "objects"), 0755)
	os.WriteFile(filepath.Join(dir, ".git", "HEAD"), []byte("ref: refs/heads/main"), 0644)
	os.MkdirAll(filepath.Join(dir, "node_modules", "foo"), 0755)
	os.WriteFile(filepath.Join(dir, "node_modules", "foo", "index.js"), []byte("module.exports = {}"), 0644)
	os.MkdirAll(filepath.Join(dir, ".hidden"), 0755)
	os.WriteFile(filepath.Join(dir, ".hidden", "secret"), []byte("ssh-key"), 0644)
	os.WriteFile(filepath.Join(dir, "index.html"), []byte("<h1>hi</h1>"), 0644)

	data, err := zipDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	r, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("invalid zip: %v", err)
	}
	for _, f := range r.File {
		if f.Name == "index.html" {
			continue
		}
		t.Errorf("unexpected file in zip: %q", f.Name)
	}
}

func TestDeploy_NoActivateFlag(t *testing.T) {
	var mu sync.Mutex
	var gotPath string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotPath = r.RequestURI
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{
			"deployment_id": "test-123",
			"site":          "mysite",
		})
	}))
	defer srv.Close()

	dir := t.TempDir()
	p := filepath.Join(dir, "index.html")
	os.WriteFile(p, []byte("<h1>hi</h1>"), 0644)

	err := Deploy([]string{"--server", srv.URL, "--no-activate", p, "mysite"})
	if err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(gotPath, "activate=false") {
		t.Errorf("request URI = %q, want ?activate=false", gotPath)
	}
}

func TestDeploy_CommentFlag(t *testing.T) {
	var mu sync.Mutex
	var gotPath string
	var gotHeader string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotPath = r.RequestURI
		gotHeader = r.Header.Get("Comment")
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{
			"deployment_id": "test-123",
			"site":          "mysite",
		})
	}))
	defer srv.Close()

	dir := t.TempDir()
	p := filepath.Join(dir, "index.html")
	os.WriteFile(p, []byte("<h1>hi</h1>"), 0644)

	err := Deploy([]string{"--server", srv.URL, "-m", "fix nav links", p, "mysite"})
	if err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(gotPath, "comment=fix+nav+links") {
		t.Errorf("request URI = %q, want comment query param", gotPath)
	}
	if gotHeader != "fix nav links" {
		t.Errorf("Comment header = %q, want %q", gotHeader, "fix nav links")
	}
}

func TestDeploy_EscapesSpecialCharsInFilename(t *testing.T) {
	var mu sync.Mutex
	var gotPath string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotPath = r.RequestURI
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{
			"deployment_id": "test-123",
			"site":          "mysite",
			"url":           "https://mysite.example.com",
		})
	}))
	defer srv.Close()

	// Create a file with a # in the name, which would corrupt the URL
	// if not percent-encoded (# starts a fragment, truncating the path).
	dir := t.TempDir()
	p := filepath.Join(dir, "data#1.md")
	os.WriteFile(p, []byte("# Test"), 0644)

	err := Deploy([]string{"--server", srv.URL, p, "mysite"})
	if err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	want := "/deploy/mysite/data%231.md"
	if gotPath != want {
		t.Errorf("request URI = %q, want %q", gotPath, want)
	}
}

func TestCLIDeploy_WarnsWhenNotServing(t *testing.T) {
	tests := []struct {
		hosting      string
		hostingError string
		hint         string
	}{
		{"pending", "", "approve it in the admin console"},
		{"name-taken", "creating svc:mysite: name held by a device", "creating svc:mysite: name held by a device"},
		{"error", "site mysite has the control plane's name; rename the site or the control plane", "site mysite has the control plane's name"},
		{"unknown", "", "couldn't confirm that svc:mysite is approved yet; check the site page"},
	}
	for _, tt := range tests {
		t.Run(tt.hosting, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(map[string]string{
					"deployment_id": "test-123",
					"site":          "mysite",
					"hosting":       tt.hosting,
					"hosting_error": tt.hostingError,
				})
			}))
			defer srv.Close()

			p := filepath.Join(t.TempDir(), "index.html")
			os.WriteFile(p, []byte("<h1>hi</h1>"), 0644)

			r, w, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			orig := os.Stderr
			os.Stderr = w
			err = Deploy([]string{"--server", srv.URL, p, "mysite"})
			os.Stderr = orig
			w.Close()
			if err != nil {
				t.Fatalf("Deploy returned %v, want nil", err)
			}
			var buf bytes.Buffer
			buf.ReadFrom(r)

			var warnings []string
			for _, line := range strings.Split(buf.String(), "\n") {
				if strings.Contains(line, "svc:mysite") {
					warnings = append(warnings, line)
				}
			}
			if len(warnings) != 1 {
				t.Fatalf("got %d warning lines in %q, want 1", len(warnings), buf.String())
			}
			if !strings.Contains(warnings[0], tt.hint) {
				t.Errorf("warning %q lacks hint %q", warnings[0], tt.hint)
			}
		})
	}
}

func TestCLIDeploy_NoWarningWhenServing(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]string{"deployment_id": "x", "site": "mysite", "hosting": "approved"})
	}))
	defer srv.Close()
	p := filepath.Join(t.TempDir(), "index.html")
	os.WriteFile(p, []byte("hi"), 0644)

	r, w, _ := os.Pipe()
	orig := os.Stderr
	os.Stderr = w
	err := Deploy([]string{"--server", srv.URL, p, "mysite"})
	os.Stderr = orig
	w.Close()
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	buf.ReadFrom(r)
	if strings.Contains(buf.String(), "svc:") {
		t.Errorf("unexpected warning: %q", buf.String())
	}
}
