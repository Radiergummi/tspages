package storage

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A reader must never see a half-written config: the manager would take the
// site for private. A hard link to the old file keeps the old content only
// if the write replaced the file instead of writing into it.
func TestWriteSiteConfig_ReplacesFileAtomically(t *testing.T) {
	dir := t.TempDir()
	s := New(dir)
	if err := s.CreateSite("docs"); err != nil {
		t.Fatal(err)
	}
	public := true
	if err := s.WriteSiteConfig("docs", SiteConfig{Public: &public}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "sites", "docs", "config.toml")
	old := filepath.Join(dir, "old-config.toml")
	if err := os.Link(path, old); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(old)
	if err != nil {
		t.Fatal(err)
	}

	public = false
	if err := s.WriteSiteConfig("docs", SiteConfig{Public: &public}); err != nil {
		t.Fatal(err)
	}

	after, err := os.ReadFile(old)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Error("config written in place; a concurrent reader can see it truncated")
	}
	cfg, err := s.ReadSiteConfig("docs")
	if err != nil || cfg.Public == nil || *cfg.Public {
		t.Errorf("ReadSiteConfig = %+v, %v; want public = false", cfg, err)
	}
	entries, err := os.ReadDir(filepath.Join(dir, "sites", "docs"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp") {
			t.Errorf("temporary file %s left behind", e.Name())
		}
	}
}
