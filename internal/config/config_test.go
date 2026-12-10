package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/babashunsuke/azure-devops-mcp/internal/config"
)

func TestDefaultsAndEnvOverride(t *testing.T) {
	t.Setenv("AZURE_DEVOPS_ORGANIZATION", "fabrikam")
	t.Setenv("AZURE_DEVOPS_PROJECT", "Proj")
	t.Setenv("MAX_DEPTH", "5")
	t.Setenv("MCP_TRANSPORT", "HTTP")
	t.Setenv("REQUEST_TIMEOUT", "45s")
	t.Setenv("ALLOWED_PROJECTS", "A, B ,C")
	cfg, err := config.Load("")
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	if cfg.Organization != "fabrikam" || cfg.Project != "Proj" {
		t.Fatalf("unexpected: %+v", cfg)
	}
	if cfg.MaxDepth != 5 {
		t.Fatalf("max depth = %d", cfg.MaxDepth)
	}
	if cfg.Transport != config.TransportHTTP {
		t.Fatalf("transport = %q", cfg.Transport)
	}
	if cfg.RequestTimeout.String() != "45s" {
		t.Fatalf("timeout = %v", cfg.RequestTimeout)
	}
	if len(cfg.AllowedProjects) != 3 {
		t.Fatalf("allowed projects = %v", cfg.AllowedProjects)
	}
	// Defaults preserved for unset values.
	if cfg.MaxItems != 100 || cfg.MaxConcurrency != 4 {
		t.Fatalf("defaults lost: %+v", cfg)
	}
}

func TestInvalidEnvValue(t *testing.T) {
	t.Setenv("AZURE_DEVOPS_ORGANIZATION", "org")
	t.Setenv("MAX_DEPTH", "not-a-number")
	if _, err := config.Load(""); err == nil {
		t.Fatal("expected error for invalid integer")
	}
}

func TestValidateRequiresOrganization(t *testing.T) {
	cfg := config.Defaults()
	cfg.PAT = "x"
	if err := cfg.Validate(); err == nil {
		t.Fatal("missing organization accepted")
	}
}

func TestValidateHTTPAuthRequired(t *testing.T) {
	cfg := config.Defaults()
	cfg.Organization = "org"
	cfg.Transport = config.TransportHTTP
	cfg.ListenAddress = "0.0.0.0:8141"
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "MCP_AUTH_TOKEN") {
		t.Fatalf("public listener without token accepted: %v", err)
	}
	cfg.ListenAddress = "127.0.0.1:8141"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("loopback listener rejected: %v", err)
	}
}

func TestValidateBounds(t *testing.T) {
	cases := []func(*config.Config){
		func(c *config.Config) { c.MaxDepth = 99 },
		func(c *config.Config) { c.MaxItems = 0 },
		func(c *config.Config) { c.MaxConcurrency = 0 },
		func(c *config.Config) { c.MaxOutputChars = 0 },
		func(c *config.Config) { c.MaxRetries = 99 },
		func(c *config.Config) { c.LogFormat = "xml" },
	}
	for i, mutate := range cases {
		cfg := config.Defaults()
		cfg.Organization = "org"
		mutate(&cfg)
		if err := cfg.Validate(); err == nil {
			t.Errorf("case %d: invalid configuration accepted", i)
		}
	}
}

func TestYAMLFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	content := `
organization: from-file
project: FileProject
max_depth: 2
max_items: 42
log_level: debug
allowed_projects:
  - FileProject
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Organization != "from-file" || cfg.MaxDepth != 2 || cfg.MaxItems != 42 {
		t.Fatalf("file not applied: %+v", cfg)
	}
	if cfg.ConfigFile != path {
		t.Fatalf("config file = %q", cfg.ConfigFile)
	}
	// Environment wins over the file.
	t.Setenv("AZURE_DEVOPS_ORGANIZATION", "from-env")
	cfg, err = config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Organization != "from-env" {
		t.Fatalf("env did not override file: %q", cfg.Organization)
	}
}

func TestRedactedHidesSecrets(t *testing.T) {
	cfg := config.Defaults()
	cfg.PAT = "super-secret-pat"
	cfg.AuthToken = "super-secret-token"
	r := cfg.Redacted()
	b := strings.Builder{}
	for k, v := range r {
		b.WriteString(k)
		b.WriteString("=")
		b.WriteString(strings.TrimSpace(strings.Join(strings.Fields(strings.ReplaceAll(strings.TrimSpace(toStr(v)), "\n", " ")), "")))
	}
	out := b.String()
	if strings.Contains(out, "super-secret") {
		t.Fatalf("secret leaked: %s", out)
	}
	if r["pat_set"] != true || r["auth_token_set"] != true {
		t.Fatal("secrets should be reported as set")
	}
}

func toStr(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case bool:
		if t {
			return "true"
		}
		return "false"
	}
	return ""
}

// TestDefaultListenAddressAvoids8080 pins the default HTTP port.
// 8080 collides with Tomcat/Jenkins/GitLab/Docker defaults and made the
// packaged service fail with "bind: address already in use".
func TestDefaultListenAddressAvoids8080(t *testing.T) {
	got := config.Defaults().ListenAddress
	if got != "127.0.0.1:8141" {
		t.Fatalf("default ListenAddress = %q, want 127.0.0.1:8141", got)
	}
}
