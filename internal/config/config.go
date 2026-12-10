// Package config loads runtime configuration from environment variables and an
// optional YAML file. Environment variables take precedence over the file.
package config

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Transport selects the MCP transport.
type Transport string

const (
	// TransportStdio serves MCP over stdin/stdout.
	TransportStdio Transport = "stdio"
	// TransportHTTP serves MCP over Streamable HTTP.
	TransportHTTP Transport = "http"
)

// Config is the complete runtime configuration.
type Config struct {
	// Azure DevOps connection settings.
	Organization            string `yaml:"organization"`
	Project                 string `yaml:"project"`
	PAT                     string `yaml:"pat"`
	PATCredentialFile       string `yaml:"pat_credential_file"`
	PATMetadataFile         string `yaml:"pat_metadata_file"`
	PATActivationConfigFile string `yaml:"pat_activation_config_file"`
	// BaseURL overrides the Azure DevOps base URL (tests / Azure DevOps Server).
	BaseURL string `yaml:"base_url"`
	// AllowedProjects limits which projects may be queried. Empty means "any
	// project visible to the PAT".
	AllowedProjects []string `yaml:"allowed_projects"`

	// MCP transport settings.
	Transport     Transport `yaml:"transport"`
	ListenAddress string    `yaml:"listen_address"`
	Endpoint      string    `yaml:"endpoint"`
	AuthToken     string    `yaml:"auth_token"`
	// AllowedOrigins lists origins accepted for Streamable HTTP requests.
	// Requests without an Origin header (non-browser MCP clients) are allowed.
	AllowedOrigins []string `yaml:"allowed_origins"`
	// ReadHeaderTimeout / ShutdownTimeout control the HTTP server.
	ReadHeaderTimeout time.Duration `yaml:"read_header_timeout"`
	ShutdownTimeout   time.Duration `yaml:"shutdown_timeout"`

	// Exploration / output limits.
	MaxDepth           int   `yaml:"max_depth"`
	MaxItems           int   `yaml:"max_items"`
	MaxConcurrency     int   `yaml:"max_concurrency"`
	MaxOutputChars     int   `yaml:"max_output_chars"`
	MaxAttachmentBytes int64 `yaml:"max_attachment_bytes"`
	// MaxBodyBytes bounds responses read from Azure DevOps.
	MaxBodyBytes int64 `yaml:"max_body_bytes"`

	// HTTP behaviour towards Azure DevOps.
	RequestTimeout time.Duration `yaml:"request_timeout"`
	MaxRetries     int           `yaml:"max_retries"`
	RetryBaseDelay time.Duration `yaml:"retry_base_delay"`
	RetryMaxDelay  time.Duration `yaml:"retry_max_delay"`
	// ToolTimeout bounds a single MCP tool invocation.
	ToolTimeout time.Duration `yaml:"tool_timeout"`

	// Logging.
	LogLevel  string `yaml:"log_level"`
	LogFormat string `yaml:"log_format"`

	// ConfigFile is the path the configuration was loaded from (informational).
	ConfigFile string `yaml:"-"`
}

// Defaults returns the built-in default configuration.
//
// The HTTP listener defaults to 127.0.0.1:8141 rather than 127.0.0.1:8080:
// 8080 is the first port claimed by Tomcat, Jenkins, GitLab, Harbor and many
// Docker stacks, so a loopback-only MCP server that competes for it fails to
// start with "bind: address already in use" during first-time setup.
// 8141 pairs with ai-task-bridge's 8140.
func Defaults() Config {
	return Config{
		Transport:          TransportStdio,
		ListenAddress:      "127.0.0.1:8141",
		Endpoint:           "/mcp",
		AllowedOrigins:     nil,
		ReadHeaderTimeout:  15 * time.Second,
		ShutdownTimeout:    15 * time.Second,
		MaxDepth:           3,
		MaxItems:           100,
		MaxConcurrency:     4,
		MaxOutputChars:     100000,
		MaxAttachmentBytes: 10 * 1024 * 1024,
		MaxBodyBytes:       32 * 1024 * 1024,
		RequestTimeout:     30 * time.Second,
		MaxRetries:         3,
		RetryBaseDelay:     500 * time.Millisecond,
		RetryMaxDelay:      15 * time.Second,
		ToolTimeout:        5 * time.Minute,
		LogLevel:           "info",
		LogFormat:          "text",
	}
}

// Limits for numeric configuration values.
const (
	maxDepthLimit   = 10
	maxItemsLimit   = 2000
	maxOutputLimit  = 5_000_000
	maxConcLimit    = 32
	maxAttachLimit  = 200 * 1024 * 1024
	maxRetriesLimit = 10
)

// Load reads configuration from env and, when path is non-empty, a YAML file.
// Environment variables override file values.
func Load(path string) (Config, error) {
	cfg := Defaults()
	if path != "" {
		if err := loadFile(path, &cfg); err != nil {
			return cfg, err
		}
		cfg.ConfigFile = path
	}
	if err := applyEnv(&cfg); err != nil {
		return cfg, err
	}
	return cfg, nil
}

func loadFile(path string, cfg *Config) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read config file: %w", err)
	}
	if err := yaml.Unmarshal(b, cfg); err != nil {
		return fmt.Errorf("parse config file %s: %w", path, err)
	}
	return nil
}

func applyEnv(cfg *Config) error {
	var errs []error
	setStr := func(dst *string, key string) {
		if v, ok := os.LookupEnv(key); ok {
			*dst = strings.TrimSpace(v)
		}
	}
	setStr(&cfg.Organization, "AZURE_DEVOPS_ORGANIZATION")
	setStr(&cfg.Project, "AZURE_DEVOPS_PROJECT")
	setStr(&cfg.PAT, "AZURE_DEVOPS_PAT")
	setStr(&cfg.PATCredentialFile, "AZURE_DEVOPS_PAT_CREDENTIAL_FILE")
	setStr(&cfg.PATMetadataFile, "AZURE_DEVOPS_PAT_METADATA_FILE")
	setStr(&cfg.PATActivationConfigFile, "AZURE_DEVOPS_PAT_ACTIVATION_CONFIG_FILE")
	setStr(&cfg.BaseURL, "AZURE_DEVOPS_BASE_URL")
	setStr(&cfg.ListenAddress, "MCP_LISTEN_ADDRESS")
	setStr(&cfg.Endpoint, "MCP_ENDPOINT")
	setStr(&cfg.AuthToken, "MCP_AUTH_TOKEN")
	setStr(&cfg.LogLevel, "LOG_LEVEL")
	setStr(&cfg.LogFormat, "LOG_FORMAT")

	if v, ok := os.LookupEnv("MCP_TRANSPORT"); ok && strings.TrimSpace(v) != "" {
		cfg.Transport = Transport(strings.ToLower(strings.TrimSpace(v)))
	}
	if v, ok := os.LookupEnv("ALLOWED_PROJECTS"); ok {
		cfg.AllowedProjects = splitList(v)
	}
	if v, ok := os.LookupEnv("MCP_ALLOWED_ORIGINS"); ok {
		cfg.AllowedOrigins = splitList(v)
	}

	intEnv := func(dst *int, key string) {
		v, ok := os.LookupEnv(key)
		if !ok || strings.TrimSpace(v) == "" {
			return
		}
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", key, err))
			return
		}
		*dst = n
	}
	intEnv(&cfg.MaxDepth, "MAX_DEPTH")
	intEnv(&cfg.MaxItems, "MAX_ITEMS")
	intEnv(&cfg.MaxConcurrency, "MAX_CONCURRENCY")
	intEnv(&cfg.MaxOutputChars, "MAX_OUTPUT_CHARS")
	intEnv(&cfg.MaxRetries, "MAX_RETRIES")

	int64Env := func(dst *int64, key string) {
		v, ok := os.LookupEnv(key)
		if !ok || strings.TrimSpace(v) == "" {
			return
		}
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", key, err))
			return
		}
		*dst = n
	}
	int64Env(&cfg.MaxAttachmentBytes, "MAX_ATTACHMENT_BYTES")
	int64Env(&cfg.MaxBodyBytes, "MAX_BODY_BYTES")

	durEnv := func(dst *time.Duration, key string) {
		v, ok := os.LookupEnv(key)
		if !ok || strings.TrimSpace(v) == "" {
			return
		}
		d, err := time.ParseDuration(strings.TrimSpace(v))
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", key, err))
			return
		}
		*dst = d
	}
	durEnv(&cfg.RequestTimeout, "REQUEST_TIMEOUT")
	durEnv(&cfg.RetryBaseDelay, "RETRY_BASE_DELAY")
	durEnv(&cfg.RetryMaxDelay, "RETRY_MAX_DELAY")
	durEnv(&cfg.ToolTimeout, "TOOL_TIMEOUT")
	durEnv(&cfg.ShutdownTimeout, "SHUTDOWN_TIMEOUT")

	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	return nil
}

func splitList(v string) []string {
	var out []string
	for _, p := range strings.Split(v, ",") {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// Validate checks the configuration for consistency and applies bounds.
func (c *Config) Validate() error {
	var errs []error
	switch c.Transport {
	case TransportStdio, TransportHTTP:
	case "":
		c.Transport = TransportStdio
	default:
		errs = append(errs, fmt.Errorf("MCP_TRANSPORT must be 'stdio' or 'http' (got %q)", c.Transport))
	}
	if c.Organization == "" {
		errs = append(errs, errors.New("AZURE_DEVOPS_ORGANIZATION is required"))
	} else if strings.ContainsAny(c.Organization, "/ ") {
		errs = append(errs, errors.New("AZURE_DEVOPS_ORGANIZATION must be a single organization name"))
	}
	if c.BaseURL != "" && !strings.HasPrefix(c.BaseURL, "https://") && !strings.HasPrefix(c.BaseURL, "http://") {
		errs = append(errs, errors.New("AZURE_DEVOPS_BASE_URL must start with https:// (or http:// for local testing)"))
	}
	if c.Project == "" && len(c.AllowedProjects) == 0 {
		// Not fatal: project may be passed per tool call.
	}
	if !strings.HasPrefix(c.Endpoint, "/") {
		c.Endpoint = "/" + c.Endpoint
	}
	if c.Transport == TransportHTTP {
		host, _, err := net.SplitHostPort(c.ListenAddress)
		if err != nil {
			errs = append(errs, fmt.Errorf("MCP_LISTEN_ADDRESS: %w", err))
		} else if c.AuthToken == "" && !isLoopback(host) {
			errs = append(errs, fmt.Errorf("MCP_AUTH_TOKEN is required when listening on a non-loopback address (%s)", host))
		}
	}
	if c.MaxDepth < 0 || c.MaxDepth > maxDepthLimit {
		errs = append(errs, fmt.Errorf("MAX_DEPTH must be between 0 and %d", maxDepthLimit))
	}
	if c.MaxItems <= 0 || c.MaxItems > maxItemsLimit {
		errs = append(errs, fmt.Errorf("MAX_ITEMS must be between 1 and %d", maxItemsLimit))
	}
	if c.MaxConcurrency <= 0 || c.MaxConcurrency > maxConcLimit {
		errs = append(errs, fmt.Errorf("MAX_CONCURRENCY must be between 1 and %d", maxConcLimit))
	}
	if c.MaxOutputChars <= 0 || c.MaxOutputChars > maxOutputLimit {
		errs = append(errs, fmt.Errorf("MAX_OUTPUT_CHARS must be between 1 and %d", maxOutputLimit))
	}
	if c.MaxAttachmentBytes <= 0 || c.MaxAttachmentBytes > maxAttachLimit {
		errs = append(errs, fmt.Errorf("MAX_ATTACHMENT_BYTES must be between 1 and %d", maxAttachLimit))
	}
	if c.MaxRetries < 0 || c.MaxRetries > maxRetriesLimit {
		errs = append(errs, fmt.Errorf("MAX_RETRIES must be between 0 and %d", maxRetriesLimit))
	}
	if c.RequestTimeout <= 0 {
		errs = append(errs, errors.New("REQUEST_TIMEOUT must be positive"))
	}
	if c.ToolTimeout <= 0 {
		errs = append(errs, errors.New("TOOL_TIMEOUT must be positive"))
	}
	switch strings.ToLower(c.LogFormat) {
	case "text", "json":
		c.LogFormat = strings.ToLower(c.LogFormat)
	default:
		errs = append(errs, errors.New("LOG_FORMAT must be 'text' or 'json'"))
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	return nil
}

func isLoopback(host string) bool {
	if host == "" || host == "localhost" {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

// Redacted returns a copy of the configuration with secrets masked, suitable
// for logging.
func (c Config) Redacted() map[string]any {
	m := map[string]any{
		"organization":         c.Organization,
		"project":              c.Project,
		"base_url":             c.BaseURL,
		"allowed_projects":     c.AllowedProjects,
		"transport":            c.Transport,
		"listen_address":       c.ListenAddress,
		"endpoint":             c.Endpoint,
		"allowed_origins":      c.AllowedOrigins,
		"max_depth":            c.MaxDepth,
		"max_items":            c.MaxItems,
		"max_concurrency":      c.MaxConcurrency,
		"max_output_chars":     c.MaxOutputChars,
		"max_attachment_bytes": c.MaxAttachmentBytes,
		"request_timeout":      c.RequestTimeout.String(),
		"max_retries":          c.MaxRetries,
		"tool_timeout":         c.ToolTimeout.String(),
		"log_level":            c.LogLevel,
		"log_format":           c.LogFormat,
		"config_file":          c.ConfigFile,
		"pat_set":              c.PAT != "",
		"auth_token_set":       c.AuthToken != "",
	}
	return m
}
