package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/babashunsuke/azure-devops-mcp/internal/auth"
	"github.com/babashunsuke/azure-devops-mcp/internal/azuredevops"
	"github.com/babashunsuke/azure-devops-mcp/internal/config"
)

func TestActivationRuntimeConfiguration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "activation.yaml")
	if err := os.WriteFile(path, []byte("enabled: true\norganization: org\nprobes:\n - project: Proj\n   work_item_id: 1\n"), 0644); err != nil {
		t.Fatal(err)
	}
	provider, _ := auth.NewPATProvider("test-pat-token")
	client, err := azuredevops.NewClient(azuredevops.ClientOptions{Organization: "org", Auth: provider})
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Defaults()
	cfg.Organization = "org"
	cfg.Transport = config.TransportHTTP
	cfg.PATActivationConfigFile = path
	runtime, err := activationRuntime(cfg, client, strings.Repeat("a", 32))
	if err != nil || !runtime.ControlEnabled() {
		t.Fatalf("activation unavailable: %v", err)
	}
	cfg.Organization = "different"
	if _, err = activationRuntime(cfg, client, ""); err == nil {
		t.Fatal("different organization accepted")
	}
	cfg.Organization = "org"
	cfg.Transport = config.TransportStdio
	if _, err = activationRuntime(cfg, client, ""); err == nil {
		t.Fatal("control enabled for stdio")
	}
	cfg.PATActivationConfigFile = ""
	runtime, err = activationRuntime(cfg, client, "")
	if err != nil || runtime.ControlEnabled() {
		t.Fatal("control unexpectedly enabled for legacy configuration")
	}
}
