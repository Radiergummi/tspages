package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoad_MissingFile(t *testing.T) {
	// A missing config file is fine: defaults and env vars apply.
	cfg, err := Load("/nonexistent/path/tspages.toml")
	if err != nil {
		t.Fatalf("expected no error for missing file, got: %v", err)
	}
	if cfg.Tailscale.Hostname != "pages" {
		t.Errorf("hostname = %q, want default %q", cfg.Tailscale.Hostname, "pages")
	}
	if cfg.Server.DataDir != "./data" {
		t.Errorf("data_dir = %q, want default %q", cfg.Server.DataDir, "./data")
	}
	if cfg.Server.MaxUploadMB != 500 {
		t.Errorf("max_upload_mb = %d, want default 500", cfg.Server.MaxUploadMB)
	}
}

func TestLoad_MalformedTOML(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tspages.toml")
	os.WriteFile(path, []byte(`[[[invalid toml`), 0644)

	_, err := Load(path)
	if err == nil {
		t.Fatal("expected error for malformed TOML")
	}
}

func TestLoad_ValidConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tspages.toml")
	if err := os.WriteFile(path, []byte(`
[tailscale]
hostname   = "pages"
state_dir  = "/var/lib/tspages"
capability = "example.com/cap/pages"

[server]
data_dir      = "/data"
max_upload_mb = 200
`), 0644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Tailscale.Hostname != "pages" {
		t.Errorf("hostname = %q, want %q", cfg.Tailscale.Hostname, "pages")
	}
	if cfg.Tailscale.Capability != "example.com/cap/pages" {
		t.Errorf("capability = %q, want %q", cfg.Tailscale.Capability, "example.com/cap/pages")
	}
	if cfg.Server.DataDir != "/data" {
		t.Errorf("data_dir = %q, want %q", cfg.Server.DataDir, "/data")
	}
	if cfg.Server.MaxUploadMB != 200 {
		t.Errorf("max_upload_mb = %d, want %d", cfg.Server.MaxUploadMB, 200)
	}
}

func TestLoad_Defaults(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tspages.toml")
	if err := os.WriteFile(path, []byte(`
[tailscale]
capability = "example.com/cap/pages"
`), 0644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Tailscale.Hostname != "pages" {
		t.Errorf("hostname = %q, want %q", cfg.Tailscale.Hostname, "pages")
	}
	if cfg.Tailscale.StateDir != "./state" {
		t.Errorf("state_dir = %q, want %q", cfg.Tailscale.StateDir, "./state")
	}
	if cfg.Server.DataDir != "./data" {
		t.Errorf("data_dir = %q, want %q", cfg.Server.DataDir, "./data")
	}
	if cfg.Server.MaxUploadMB != 500 {
		t.Errorf("max_upload_mb = %d, want %d", cfg.Server.MaxUploadMB, 500)
	}
	if cfg.Server.LogLevel != "warn" {
		t.Errorf("log_level = %q, want %q", cfg.Server.LogLevel, "warn")
	}
	if cfg.Server.MaxDeployments != 10 {
		t.Errorf("max_deployments = %d, want %d", cfg.Server.MaxDeployments, 10)
	}
}

func TestLoad_CapabilityDefault(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tspages.toml")
	if err := os.WriteFile(path, []byte(`
[tailscale]
hostname = "pages"
`), 0644); err != nil {
		t.Fatal(err)
	}

	t.Setenv("TSPAGES_CAPABILITY", "")

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Tailscale.Capability != "tspages.mazetti.me/cap/pages" {
		t.Errorf("capability = %q, want default", cfg.Tailscale.Capability)
	}
}

func TestLoad_CapabilityFromEnv(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tspages.toml")
	if err := os.WriteFile(path, []byte(`
[tailscale]
hostname = "pages"
`), 0644); err != nil {
		t.Fatal(err)
	}

	t.Setenv("TSPAGES_CAPABILITY", "example.com/cap/from-env")

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Tailscale.Capability != "example.com/cap/from-env" {
		t.Errorf("capability = %q, want %q", cfg.Tailscale.Capability, "example.com/cap/from-env")
	}
}

func TestLoad_LogLevelFromEnv(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tspages.toml")
	if err := os.WriteFile(path, []byte(`
[tailscale]
capability = "example.com/cap/pages"
`), 0644); err != nil {
		t.Fatal(err)
	}

	t.Setenv("TSPAGES_LOG_LEVEL", "info")

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Server.LogLevel != "info" {
		t.Errorf("log_level = %q, want %q", cfg.Server.LogLevel, "info")
	}
}

func TestLoad_LogLevelFromConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tspages.toml")
	if err := os.WriteFile(path, []byte(`
[tailscale]
capability = "example.com/cap/pages"

[server]
log_level = "debug"
`), 0644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Server.LogLevel != "debug" {
		t.Errorf("log_level = %q, want %q", cfg.Server.LogLevel, "debug")
	}
}

func TestLoad_SiteDefaults(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tspages.toml")
	os.WriteFile(path, []byte(`
[tailscale]
capability = "example.com/cap/pages"

[defaults]
spa_routing = true
analytics = true
not_found_page = "404.html"

[defaults.headers]
"/*" = { X-Frame-Options = "DENY" }
`), 0644)

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Defaults.SPARouting == nil || *cfg.Defaults.SPARouting != true {
		t.Error("defaults.spa should be true")
	}
	if cfg.Defaults.Analytics == nil || *cfg.Defaults.Analytics != true {
		t.Error("defaults.analytics should be true")
	}
	if cfg.Defaults.NotFoundPage != "404.html" {
		t.Errorf("defaults.not_found_page = %q", cfg.Defaults.NotFoundPage)
	}
	if cfg.Defaults.Headers["/*"]["X-Frame-Options"] != "DENY" {
		t.Error("defaults.headers not parsed")
	}
}

func TestLoad_NoDefaults(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tspages.toml")
	os.WriteFile(path, []byte(`
[tailscale]
capability = "example.com/cap/pages"
`), 0644)

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Defaults.SPARouting != nil {
		t.Error("defaults.spa should be nil")
	}
}

func TestLoad_MaxUploadMBExplicitZero(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tspages.toml")
	os.WriteFile(path, []byte(`
[tailscale]
capability = "example.com/cap/pages"

[server]
max_upload_mb = 0
`), 0644)

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Server.MaxUploadMB != 0 {
		t.Errorf("max_upload_mb = %d, want 0 (explicitly set)", cfg.Server.MaxUploadMB)
	}
}

func TestLoad_NegativeValues(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tspages.toml")
	os.WriteFile(path, []byte(`
[tailscale]
capability = "example.com/cap/pages"

[server]
max_upload_mb = -1
`), 0644)

	_, err := Load(path)
	if err == nil {
		t.Fatal("expected error for negative max_upload_mb")
	}
}

func TestLoad_HealthAddrFromEnv(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tspages.toml")
	if err := os.WriteFile(path, []byte(`
[tailscale]
capability = "example.com/cap/pages"
`), 0644); err != nil {
		t.Fatal(err)
	}

	t.Setenv("TSPAGES_HEALTH_ADDR", ":8080")

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Server.HealthAddr != ":8080" {
		t.Errorf("health_addr = %q, want %q", cfg.Server.HealthAddr, ":8080")
	}
}

func TestLoad_HealthAddrEnvBeatsConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tspages.toml")
	if err := os.WriteFile(path, []byte(`
[tailscale]
capability = "example.com/cap/pages"

[server]
health_addr = ":9090"
`), 0644); err != nil {
		t.Fatal(err)
	}

	// Environment variables take precedence over config file values.
	t.Setenv("TSPAGES_HEALTH_ADDR", ":8080")

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Server.HealthAddr != ":8080" {
		t.Errorf("health_addr = %q, want %q (env should win)", cfg.Server.HealthAddr, ":8080")
	}
}

func TestLoad_HideFooter(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tspages.toml")
	if err := os.WriteFile(path, []byte(`
[tailscale]
capability = "example.com/cap/pages"

[server]
hide_footer = true
`), 0644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !cfg.Server.HideFooter {
		t.Error("hide_footer = false, want true")
	}
}

func TestLoad_HideFooterDefault(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tspages.toml")
	if err := os.WriteFile(path, []byte(`
[tailscale]
capability = "example.com/cap/pages"
`), 0644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Server.HideFooter {
		t.Error("hide_footer should default to false")
	}
}

func TestLoad_AuthKeyFromEnv(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tspages.toml")
	if err := os.WriteFile(path, []byte(`
[tailscale]
capability = "example.com/cap/pages"
`), 0644); err != nil {
		t.Fatal(err)
	}

	t.Setenv("TS_AUTHKEY", "tskey-auth-test123")

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Tailscale.AuthKey != "tskey-auth-test123" {
		t.Errorf("auth_key = %q, want %q", cfg.Tailscale.AuthKey, "tskey-auth-test123")
	}
}

func TestLoad_EnvVarOverrides(t *testing.T) {
	// Minimal TOML — no fields set beyond the required section headers.
	dir := t.TempDir()
	path := filepath.Join(dir, "tspages.toml")
	os.WriteFile(path, []byte("[tailscale]\n[server]\n"), 0644)

	tests := []struct {
		envKey string
		envVal string
		check  func(*Config) error
	}{
		{"TSPAGES_HOSTNAME", "myhost", func(c *Config) error {
			if c.Tailscale.Hostname != "myhost" {
				return fmt.Errorf("hostname = %q, want %q", c.Tailscale.Hostname, "myhost")
			}
			return nil
		}},
		{"TSPAGES_STATE_DIR", "/tmp/state", func(c *Config) error {
			if c.Tailscale.StateDir != "/tmp/state" {
				return fmt.Errorf("state_dir = %q, want %q", c.Tailscale.StateDir, "/tmp/state")
			}
			return nil
		}},
		{"TSPAGES_DATA_DIR", "/tmp/data", func(c *Config) error {
			if c.Server.DataDir != "/tmp/data" {
				return fmt.Errorf("data_dir = %q, want %q", c.Server.DataDir, "/tmp/data")
			}
			return nil
		}},
		{"TSPAGES_MAX_UPLOAD_MB", "42", func(c *Config) error {
			if c.Server.MaxUploadMB != 42 {
				return fmt.Errorf("max_upload_mb = %d, want %d", c.Server.MaxUploadMB, 42)
			}
			return nil
		}},
		{"TSPAGES_MAX_SITES", "25", func(c *Config) error {
			if c.Server.MaxSites != 25 {
				return fmt.Errorf("max_sites = %d, want %d", c.Server.MaxSites, 25)
			}
			return nil
		}},
		{"TSPAGES_MAX_DEPLOYMENTS", "3", func(c *Config) error {
			if c.Server.MaxDeployments != 3 {
				return fmt.Errorf("max_deployments = %d, want %d", c.Server.MaxDeployments, 3)
			}
			return nil
		}},
		{"TSPAGES_HIDE_FOOTER", "true", func(c *Config) error {
			if !c.Server.HideFooter {
				return fmt.Errorf("hide_footer = false, want true")
			}
			return nil
		}},
		{"TSPAGES_HIDE_FOOTER", "1", func(c *Config) error {
			if !c.Server.HideFooter {
				return fmt.Errorf("hide_footer = false, want true for value '1'")
			}
			return nil
		}},
	}
	for _, tt := range tests {
		t.Run(tt.envKey+"="+tt.envVal, func(t *testing.T) {
			t.Setenv(tt.envKey, tt.envVal)
			cfg, err := Load(path)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if err := tt.check(cfg); err != nil {
				t.Error(err)
			}
		})
	}
}

func TestLoad_ConfigTakesPrecedenceOverEnv(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tspages.toml")
	os.WriteFile(path, []byte(`
[tailscale]
hostname   = "fromfile"
state_dir  = "/file/state"
auth_key   = "tskey-file"
capability = "file.com/cap/pages"

[server]
data_dir        = "/file/data"
max_upload_mb   = 999
max_sites       = 88
max_deployments = 77
log_level       = "debug"
health_addr     = ":9999"
hide_footer     = true
`), 0644)

	// Set ALL env vars — environment variables should win for every
	// field (12-factor precedence).
	t.Setenv("TSPAGES_HOSTNAME", "fromenv")
	t.Setenv("TSPAGES_STATE_DIR", "/env/state")
	t.Setenv("TS_AUTHKEY", "tskey-env")
	t.Setenv("TSPAGES_CAPABILITY", "env.com/cap/pages")
	t.Setenv("TSPAGES_DATA_DIR", "/env/data")
	t.Setenv("TSPAGES_MAX_UPLOAD_MB", "1")
	t.Setenv("TSPAGES_MAX_SITES", "2")
	t.Setenv("TSPAGES_MAX_DEPLOYMENTS", "3")
	t.Setenv("TSPAGES_LOG_LEVEL", "error")
	t.Setenv("TSPAGES_HEALTH_ADDR", ":1111")
	t.Setenv("TSPAGES_HIDE_FOOTER", "false")

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	checks := []struct {
		name string
		got  any
		want any
	}{
		{"hostname", cfg.Tailscale.Hostname, "fromenv"},
		{"state_dir", cfg.Tailscale.StateDir, "/env/state"},
		{"auth_key", cfg.Tailscale.AuthKey, "tskey-env"},
		{"capability", cfg.Tailscale.Capability, "env.com/cap/pages"},
		{"data_dir", cfg.Server.DataDir, "/env/data"},
		{"max_upload_mb", cfg.Server.MaxUploadMB, 1},
		{"max_sites", cfg.Server.MaxSites, 2},
		{"max_deployments", cfg.Server.MaxDeployments, 3},
		{"log_level", cfg.Server.LogLevel, "error"},
		{"health_addr", cfg.Server.HealthAddr, ":1111"},
		{"hide_footer", cfg.Server.HideFooter, false},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("%s = %v, want %v", c.name, c.got, c.want)
		}
	}
}

func TestLoad_InvalidIntEnv(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tspages.toml")
	os.WriteFile(path, []byte("[tailscale]\n[server]\n"), 0644)

	for _, envKey := range []string{"TSPAGES_MAX_UPLOAD_MB", "TSPAGES_MAX_SITES", "TSPAGES_MAX_DEPLOYMENTS"} {
		t.Run(envKey, func(t *testing.T) {
			t.Setenv(envKey, "notanumber")
			_, err := Load(path)
			if err == nil {
				t.Fatalf("expected error for %s=notanumber", envKey)
			}
		})
	}
}

func TestLoad_MissingFileWithEnv(t *testing.T) {
	t.Setenv("TSPAGES_CAPABILITY", "example.com/cap/pages")
	t.Setenv("TSPAGES_DATA_DIR", "/data")
	t.Setenv("TSPAGES_LOG_LEVEL", "debug")

	cfg, err := Load("/nonexistent/path/tspages.toml")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Tailscale.Capability != "example.com/cap/pages" {
		t.Errorf("capability = %q", cfg.Tailscale.Capability)
	}
	if cfg.Server.DataDir != "/data" {
		t.Errorf("data_dir = %q", cfg.Server.DataDir)
	}
	if cfg.Server.LogLevel != "debug" {
		t.Errorf("log_level = %q", cfg.Server.LogLevel)
	}
}

func TestLoad_DefaultsFromEnv(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tspages.toml")
	if err := os.WriteFile(path, []byte(`
[defaults]
public = true
index_page = "from-file.html"
`), 0644); err != nil {
		t.Fatal(err)
	}

	// Env overrides TOML where both are set, applies where TOML is unset.
	t.Setenv("TSPAGES_DEFAULTS_PUBLIC", "false")           // overrides true
	t.Setenv("TSPAGES_DEFAULTS_SPA_ROUTING", "true")       // absent in TOML
	t.Setenv("TSPAGES_DEFAULTS_INDEX_PAGE", "from-env")    // overrides TOML
	t.Setenv("TSPAGES_DEFAULTS_NOT_FOUND_PAGE", "404-env") // absent in TOML

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Defaults.Public == nil || *cfg.Defaults.Public {
		t.Errorf("public = %v, want false (env beats TOML)", cfg.Defaults.Public)
	}
	if cfg.Defaults.SPARouting == nil || !*cfg.Defaults.SPARouting {
		t.Errorf("spa_routing = %v, want true from env", cfg.Defaults.SPARouting)
	}
	if cfg.Defaults.IndexPage != "from-env" {
		t.Errorf("index_page = %q, want %q (env beats TOML)", cfg.Defaults.IndexPage, "from-env")
	}
	if cfg.Defaults.NotFoundPage != "404-env" {
		t.Errorf("not_found_page = %q", cfg.Defaults.NotFoundPage)
	}
	// Fields untouched by env stay as decoded from TOML (or unset).
	if cfg.Defaults.DirectoryListing != nil {
		t.Errorf("directory_listing = %v, want nil", cfg.Defaults.DirectoryListing)
	}
}

func TestLoad_DefaultsFromTOMLWithoutEnv(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tspages.toml")
	if err := os.WriteFile(path, []byte(`
[defaults]
public = true
trailing_slash = "add"
`), 0644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Defaults.Public == nil || !*cfg.Defaults.Public {
		t.Errorf("public = %v, want true", cfg.Defaults.Public)
	}
	if cfg.Defaults.TrailingSlash != "add" {
		t.Errorf("trailing_slash = %q", cfg.Defaults.TrailingSlash)
	}
}

func TestLoad_InvalidDefaultsFails(t *testing.T) {
	// Invalid values from the environment...
	t.Setenv("TSPAGES_DEFAULTS_TRAILING_SLASH", "foo")
	if _, err := Load("/nonexistent/path/tspages.toml"); err == nil {
		t.Error("expected error for TSPAGES_DEFAULTS_TRAILING_SLASH=foo")
	}
}

func TestLoad_InvalidDefaultsFromTOMLFails(t *testing.T) {
	// ...and from the config file.
	dir := t.TempDir()
	path := filepath.Join(dir, "tspages.toml")
	if err := os.WriteFile(path, []byte(`
[defaults]
trailing_slash = "foo"
`), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Error("expected error for invalid trailing_slash from the config file")
	} else if !strings.Contains(err.Error(), "trailing_slash") {
		t.Errorf("error should mention trailing_slash: %v", err)
	}
}

func TestLoad_Tags(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tspages.toml")
	if err := os.WriteFile(path, []byte(`
[tailscale]
tags = ["tag:one", "tag:two"]
`), 0644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(cfg.Tailscale.Tags) != 2 || cfg.Tailscale.Tags[0] != "tag:one" || cfg.Tailscale.Tags[1] != "tag:two" {
		t.Errorf("tags = %v", cfg.Tailscale.Tags)
	}
}

func TestLoad_TagsFromEnv(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tspages.toml")
	if err := os.WriteFile(path, []byte("[tailscale]\n"), 0644); err != nil {
		t.Fatal(err)
	}

	t.Setenv("TSPAGES_TAGS", "tag:one, tag:two")

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(cfg.Tailscale.Tags) != 2 || cfg.Tailscale.Tags[0] != "tag:one" || cfg.Tailscale.Tags[1] != "tag:two" {
		t.Errorf("tags = %v", cfg.Tailscale.Tags)
	}
}

func TestLoad_TagsDefault(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tspages.toml")
	if err := os.WriteFile(path, []byte("[tailscale]\n"), 0644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(cfg.Tailscale.Tags) != 0 {
		t.Errorf("tags = %v, want default: no tags", cfg.Tailscale.Tags)
	}
}

func TestLoad_TagsEnvOverridesTOML(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tspages.toml")
	if err := os.WriteFile(path, []byte("[tailscale]\ntags = [\"tag:from-file\"]\n"), 0644); err != nil {
		t.Fatal(err)
	}

	t.Setenv("TSPAGES_TAGS", "tag:from-env")

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(cfg.Tailscale.Tags) != 1 || cfg.Tailscale.Tags[0] != "tag:from-env" {
		t.Errorf("tags = %v, want env value", cfg.Tailscale.Tags)
	}
}

func TestLoad_ServicesDefaultFalse(t *testing.T) {
	cfg, err := Load("/nonexistent/path/tspages.toml")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Tailscale.Services {
		t.Error("services = true, want default false")
	}
}

func TestLoad_ServicesFromEnv(t *testing.T) {
	t.Setenv("TSPAGES_SERVICES", "true")
	t.Setenv("TSPAGES_TAGS", "tag:pages")
	cfg, err := Load("/nonexistent/path/tspages.toml")
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Tailscale.Services {
		t.Error("services = false, want true from env")
	}

	path := filepath.Join(t.TempDir(), "tspages.toml")
	os.WriteFile(path, []byte("[tailscale]\nservices = true\ntags = [\"tag:pages\"]\n"), 0644)
	t.Setenv("TSPAGES_SERVICES", "0")
	cfg, err = Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Tailscale.Services {
		t.Error("services = true, want env 0 to override TOML")
	}
}

func TestLoad_ServicesRequiresTags(t *testing.T) {
	t.Setenv("TSPAGES_SERVICES", "true")
	_, err := Load("/nonexistent/path/tspages.toml")
	if err == nil || !strings.Contains(err.Error(), "tailscale.services requires tailscale.tags") {
		t.Fatalf("err = %v, want tags requirement", err)
	}
}
