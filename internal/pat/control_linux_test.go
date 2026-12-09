package pat

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestControlBindsLoadedGenerationAndChecksLiveAccess(t *testing.T) {
	calls := 0
	generation := strings.Repeat("a", 32)
	runtime, err := NewRuntime(generation, "probe-config", func(context.Context) error { calls++; return nil })
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dir := t.TempDir()
	if err = os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "control.sock")
	stop, err := startControl(ctx, path, runtime, uint32(os.Geteuid()))
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	if _, err = queryControl(ctx, path, "", "probe-config", false); err != nil {
		t.Fatal(err)
	}
	if calls != 0 {
		t.Fatal("inspection caused a remote request")
	}
	if _, err = queryControl(ctx, path, strings.Repeat("b", 32), "probe-config", true); err == nil {
		t.Fatal("wrong generation accepted")
	}
	if _, err = queryControl(ctx, path, generation, "wrong-probes", true); err == nil {
		t.Fatal("different probe configuration accepted")
	}
	if calls != 0 {
		t.Fatal("mismatched generation or config reached remote API")
	}
	for range 2 {
		if _, err = queryControl(ctx, path, generation, "probe-config", true); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 2 {
		t.Fatal("remote checks cached")
	}
	status := Status{Metadata: Metadata{Generation: generation}}
	runtime.ApplyStatus(&status)
	if status.GenerationMatches == nil || !*status.GenerationMatches || status.RemoteVerifiedAt == nil {
		t.Fatal("loaded status not reported")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatal("socket permissions")
	}
	if _, err = startControl(ctx, path, runtime, uint32(os.Geteuid())); err == nil {
		t.Fatal("active socket replaced")
	}
}

func TestControlRequiresRootPeerAndRedactsRemoteErrors(t *testing.T) {
	runtime, err := NewRuntime(strings.Repeat("a", 32), "config", func(context.Context) error { return errors.New("SENSITIVE secret response") })
	if err != nil {
		t.Fatal(err)
	}
	request := func(uid uint32, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/verify", strings.NewReader(body))
		r = r.WithContext(context.WithValue(r.Context(), peerUIDKey{}, uid))
		w := httptest.NewRecorder()
		runtime.handler(0).ServeHTTP(w, r)
		return w
	}
	body := `{"nonce":"` + strings.Repeat("c", 32) + `","generation":"` + strings.Repeat("a", 32) + `","config_id":"config","verify":true}`
	if w := request(1000, body); w.Code != 403 {
		t.Fatal("non-root peer accepted")
	}
	if w := request(0, body); w.Code != 200 || strings.Contains(w.Body.String(), "SENSITIVE") || !strings.Contains(w.Body.String(), "remote_failed") {
		t.Fatalf("remote error not redacted: %s", w.Body)
	}
	if w := request(0, `{"pat":"SENSITIVE"}`); w.Code != 400 || strings.Contains(w.Body.String(), "SENSITIVE") {
		t.Fatal("invalid request accepted or echoed")
	}
	status := Status{}
	runtime.ApplyStatus(&status)
	if status.RemoteVerifiedAt != nil {
		t.Fatal("failed probe reported as verified")
	}
}

func TestControlLegacyGenerationIsNeverVerifiedAsNew(t *testing.T) {
	runtime, err := NewRuntime("", "config", func(context.Context) error { t.Fatal("legacy credential probed for new generation"); return nil })
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(ControlRequest{Nonce: strings.Repeat("c", 32), Generation: strings.Repeat("a", 32), ConfigID: "config", Verify: true})
	r := httptest.NewRequest(http.MethodPost, "/verify", strings.NewReader(string(body)))
	r = r.WithContext(context.WithValue(r.Context(), peerUIDKey{}, uint32(0)))
	w := httptest.NewRecorder()
	runtime.handler(0).ServeHTTP(w, r)
	if !strings.Contains(w.Body.String(), "generation_mismatch") {
		t.Fatal("legacy process accepted")
	}
}

func TestCredentialEnvelopeAndLegacyCompatibility(t *testing.T) {
	id := strings.Repeat("a", 32)
	b, _ := json.Marshal(credentialEnvelope{Version: 2, Generation: id, PAT: "SENSITIVE-test-token"})
	c, err := decodeCredential(b)
	if err != nil || c.Generation != id || c.Token != "SENSITIVE-test-token" {
		t.Fatal("valid envelope rejected")
	}
	for _, body := range []string{`{"schema_version":3,"pat":"SENSITIVE"}`, string(b) + `{}`, `{"schema_version":2,"generation":"invalid","pat":"SENSITIVE"}`, strings.Repeat("SENSITIVE", 200)} {
		if _, err := decodeCredential([]byte(body)); err == nil || strings.Contains(err.Error(), "SENSITIVE") {
			t.Fatal("invalid credential accepted or leaked")
		}
	}
	c, err = decodeCredential([]byte("old-test-token\n"))
	if err != nil || c.Generation != "" || c.Token != "old-test-token" {
		t.Fatal("legacy compatibility failed")
	}
}

func TestActivationConfigurationValidation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "activation.yaml")
	for _, body := range []string{
		"enabled: true\norganization: org\nprobes: []\n",
		"enabled: true\norganization: org\nprobes:\n - project: Proj\n   work_item_id: 0\n",
		"enabled: false\npat: SENSITIVE\n",
		"enabled: false\n---\nenabled: true\n",
	} {
		if err := os.WriteFile(path, []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadActivationConfig(path); err == nil || strings.Contains(err.Error(), "SENSITIVE") {
			t.Fatal("invalid activation config accepted or leaked")
		}
	}
	if err := os.WriteFile(path, []byte("enabled: true\norganization: org\nprobes:\n - project: Proj\n   work_item_id: 1\n"), 0644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadActivationConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.VerifyInterval != 10*time.Second || cfg.ConfigID("") != cfg.ConfigID("https://dev.azure.com/") {
		t.Fatal("invalid defaults or connection fingerprint")
	}
}
