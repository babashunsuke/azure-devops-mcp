package pat

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/babashunsuke/azure-devops-mcp/internal/auth"
	"github.com/babashunsuke/azure-devops-mcp/internal/azuredevops"
)

type socketController struct {
	store   Store
	config  ActivationConfig
	path    string
	baseURL string
	ctx     context.Context
	stop    func()
}

func (c *socketController) Restart(ctx context.Context) error {
	if c.stop != nil {
		c.stop()
	}
	id, err := c.store.current()
	if err != nil {
		return err
	}
	b, err := os.ReadFile(filepath.Join(c.store.Root, id, "pat.cred"))
	if err != nil {
		return err
	}
	plain, err := c.store.Cryptor.Decrypt(ctx, b)
	if err != nil {
		return err
	}
	defer clear(plain)
	loaded, err := decodeCredential(plain)
	if err != nil {
		return err
	}
	client, err := probeClient(c.baseURL, loaded.Token, "live-mcp")
	if err != nil {
		return err
	}
	runtime, err := NewRuntime(loaded.Generation, c.config.ConfigID(""), func(ctx context.Context) error { return VerifyProbes(ctx, client, c.config.Probes) })
	if err != nil {
		return err
	}
	c.stop, err = startControl(c.ctx, c.path, runtime, uint32(os.Geteuid()))
	return err
}
func (c *socketController) Inspect(ctx context.Context, configID string) (ControlResponse, error) {
	return queryControl(ctx, c.path, "", configID, false)
}
func (c *socketController) Verify(ctx context.Context, generation, configID string) (ControlResponse, error) {
	return queryControl(ctx, c.path, generation, configID, true)
}

func probeClient(baseURL, token, userAgent string) (*azuredevops.Client, error) {
	provider, err := auth.NewPATProvider(token)
	if err != nil {
		return nil, err
	}
	return azuredevops.NewClient(azuredevops.ClientOptions{Organization: "org", DefaultProject: "Proj", BaseURL: baseURL, Auth: provider, UserAgent: userAgent, MaxRetries: 0, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
}

// Exercise the real credential envelope, HTTP Basic provider, Work Item REST
// client and private Unix HTTP protocol. Only TPM and systemd are substituted.
func TestLiveActivationUsesNewPATAndRestoresOldPAT(t *testing.T) {
	for _, failLive := range []bool{false, true} {
		t.Run(map[bool]string{false: "success", true: "live_failure"}[failLive], func(t *testing.T) {
			var mu sync.Mutex
			reads := map[string]int{}
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				user, token, ok := r.BasicAuth()
				if !ok || user != "" || (token != "old-test-secret" && token != "new-test-secret") || !strings.HasSuffix(r.URL.Path, "/wit/workItems/1") {
					w.WriteHeader(401)
					return
				}
				mu.Lock()
				reads[token+":"+r.UserAgent()]++
				mu.Unlock()
				if failLive && token == "new-test-secret" && r.UserAgent() == "live-mcp" {
					w.WriteHeader(403)
					w.Write([]byte(`{"message":"SENSITIVE remote response"}`))
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(`{"id":1,"fields":{"System.TeamProject":"Proj","System.Title":"Probe item"}}`))
			}))
			defer remote.Close()
			s, a, _ := activationFixture(t)
			a.Config.VerifyTimeout = 500 * time.Millisecond
			// Keep the socket path below Linux's Unix-domain pathname limit.
			dir, err := os.MkdirTemp("", "pat-control-")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(dir)
			controller := &socketController{store: s, config: a.Config, path: filepath.Join(dir, "control.sock"), baseURL: remote.URL, ctx: context.Background()}
			defer func() {
				if controller.stop != nil {
					controller.stop()
				}
			}()
			if err = controller.Restart(context.Background()); err != nil {
				t.Fatal(err)
			}
			a.Controller = controller
			a.Validate = func(ctx context.Context, token []byte) error {
				client, err := probeClient(remote.URL, string(token), "candidate-check")
				if err != nil {
					return err
				}
				return VerifyProbes(ctx, client, a.Config.Probes)
			}
			locked(t, s, func() error {
				err := a.Update(context.Background(), []byte("new-test-secret"), time.Now().Add(72*time.Hour))
				if failLive {
					if !errors.Is(err, ErrActivationRolledBack) {
						t.Fatalf("expected live failure recovery: %v", err)
					}
				} else if err != nil {
					return err
				}
				mu.Lock()
				defer mu.Unlock()
				if reads["new-test-secret:candidate-check"] == 0 || reads["new-test-secret:live-mcp"] == 0 {
					t.Fatal("new PAT was not tested in both candidate and live clients")
				}
				if failLive && reads["old-test-secret:live-mcp"] != 3 {
					t.Fatal("old PAT was not reverified through the live socket after rollback")
				}
				if !failLive && reads["new-test-secret:live-mcp"] != 3 {
					t.Fatal("new PAT did not pass three live requests")
				}
				return nil
			})
		})
	}
}
