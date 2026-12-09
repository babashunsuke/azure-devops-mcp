package pat

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	ServiceUnit   = "azure-devops-mcp.service"
	ControlSocket = "/run/azure-devops-mcp/control.sock"
)

type Probe struct {
	Project    string `yaml:"project" json:"project"`
	WorkItemID int    `yaml:"work_item_id" json:"work_item_id"`
}

// ActivationConfig is shared by the CLI and the MCP process. It contains no
// secrets and has its own root-owned, service-readable file.
type ActivationConfig struct {
	Enabled          bool          `yaml:"enabled"`
	Organization     string        `yaml:"organization"`
	Probes           []Probe       `yaml:"probes"`
	RestartTimeout   time.Duration `yaml:"restart_timeout"`
	VerifyTimeout    time.Duration `yaml:"verify_timeout"`
	VerifyInterval   time.Duration `yaml:"verify_interval"`
	OperationTimeout time.Duration `yaml:"operation_timeout"`
}

func LoadActivationConfig(path string) (ActivationConfig, error) {
	c := ActivationConfig{RestartTimeout: 60 * time.Second, VerifyTimeout: 120 * time.Second, VerifyInterval: 10 * time.Second, OperationTimeout: 5 * time.Minute}
	b, err := os.ReadFile(path)
	if err != nil {
		return c, errors.New("cannot read activation configuration")
	}
	dec := yaml.NewDecoder(strings.NewReader(string(b)))
	dec.KnownFields(true)
	if dec.Decode(&c) != nil || dec.Decode(new(any)) != io.EOF {
		return c, errors.New("invalid activation configuration")
	}
	if err = c.Validate(); err != nil {
		return c, err
	}
	return c, nil
}

func (c ActivationConfig) Validate() error {
	if !c.Enabled {
		return nil
	}
	if c.Organization == "" || strings.ContainsAny(c.Organization, "/\\ ?#\r\n") || len(c.Probes) == 0 || len(c.Probes) > 32 {
		return errors.New("activation requires an organization and 1 to 32 work item probes")
	}
	seen := map[Probe]bool{}
	for _, p := range c.Probes {
		if strings.TrimSpace(p.Project) == "" || p.Project != strings.TrimSpace(p.Project) || p.WorkItemID <= 0 || seen[p] {
			return errors.New("invalid or duplicate activation probe")
		}
		seen[p] = true
	}
	if c.RestartTimeout <= 0 || c.RestartTimeout > 2*time.Minute || c.VerifyTimeout <= 0 || c.VerifyTimeout > 5*time.Minute || c.VerifyInterval <= 0 || c.VerifyInterval > 30*time.Second || c.VerifyTimeout <= 2*c.VerifyInterval || c.OperationTimeout < c.RestartTimeout+c.VerifyTimeout || c.OperationTimeout > 10*time.Minute {
		return errors.New("invalid activation timeouts")
	}
	return nil
}

// ConfigID hashes only public connection/probe settings, never credentials.
func (c ActivationConfig) ConfigID(baseURL string) string {
	if baseURL == "" {
		baseURL = "https://dev.azure.com"
	}
	b, _ := json.Marshal(struct {
		Organization string
		BaseURL      string
		Probes       []Probe
	}{c.Organization, strings.TrimRight(baseURL, "/"), c.Probes})
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}
