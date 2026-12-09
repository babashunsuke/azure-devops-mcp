package pat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

type Config struct {
	Organization         string `yaml:"organization"`
	Project              string `yaml:"project"`
	StoreDir             string `yaml:"store_dir"`
	ActivationConfigFile string `yaml:"activation_config_file"`
	Notification         struct {
		Method     string `yaml:"method"`
		WebhookURL string `yaml:"webhook_url"`
	} `yaml:"notification"`
}

func LoadConfig(path string) (Config, error) {
	c := Config{StoreDir: "/var/lib/azure-devops-mcp/pat"}
	c.Notification.Method = "stdout"
	b, err := os.ReadFile(path)
	if err != nil {
		return c, errors.New("cannot read PAT management configuration")
	}
	dec := yaml.NewDecoder(strings.NewReader(string(b)))
	dec.KnownFields(true)
	if err = dec.Decode(&c); err != nil {
		return c, errors.New("invalid PAT management configuration")
	}
	if !filepath.IsAbs(c.StoreDir) || c.Organization == "" || strings.ContainsAny(c.Organization, "/ \\?#\r\n") || strings.TrimSpace(c.Project) == "" {
		return c, errors.New("PAT configuration requires organization, project and an absolute store_dir")
	}
	switch c.Notification.Method {
	case "stdout":
	case "webhook":
		u, err := url.Parse(c.Notification.WebhookURL)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
			return c, errors.New("notification webhook must be an HTTPS URL without userinfo")
		}
	default:
		return c, errors.New("notification method must be stdout or webhook")
	}
	return c, nil
}

// Check emits each crossed threshold once per generation. A failed delivery
// is retried on the next check. Callers hold Store.WithLock.
func Check(ctx context.Context, c Config, s Status) error {
	if !s.Managed {
		return errors.New("PAT is not managed")
	}
	remaining := time.Until(s.ExpiresAt)
	threshold := -1
	for _, days := range []int{14, 7, 3, 0} {
		if remaining <= time.Duration(days)*24*time.Hour {
			threshold = days
		}
	}
	if threshold < 0 {
		return nil
	}
	marker := filepath.Join(c.StoreDir, "current", fmt.Sprintf("notified-%d", threshold))
	if _, err := os.Stat(marker); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return errors.New("cannot read notification state")
	}
	message := fmt.Sprintf("Azure DevOps PAT expiration: threshold=%d days, expires_at=%s, source=operator", threshold, s.ExpiresAt.UTC().Format(time.RFC3339))
	switch c.Notification.Method {
	case "stdout":
		if _, err := fmt.Fprintln(os.Stdout, message); err != nil {
			return errors.New("notification delivery failed")
		}
	case "webhook":
		body, _ := json.Marshal(map[string]string{"text": message})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Notification.WebhookURL, strings.NewReader(string(body)))
		if err != nil {
			return errors.New("cannot create notification")
		}
		req.Header.Set("Content-Type", "application/json")
		client := &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("notification redirect refused") }}
		res, err := client.Do(req)
		if err != nil {
			return errors.New("notification delivery failed")
		}
		io.Copy(io.Discard, io.LimitReader(res.Body, 1024))
		res.Body.Close()
		if res.StatusCode < 200 || res.StatusCode >= 300 {
			return errors.New("notification delivery failed")
		}
	default:
		return errors.New("unsupported notification method")
	}
	return writeSync(marker, []byte(time.Now().UTC().Format(time.RFC3339)), 0600)
}
