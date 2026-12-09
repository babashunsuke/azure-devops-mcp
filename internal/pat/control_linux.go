package pat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

type ControlRequest struct {
	Nonce      string `json:"nonce"`
	Generation string `json:"generation,omitempty"`
	ConfigID   string `json:"config_id"`
	Verify     bool   `json:"verify"`
}
type ControlResponse struct {
	Nonce      string `json:"nonce"`
	Generation string `json:"generation,omitempty"`
	BootID     string `json:"boot_id"`
	Result     string `json:"result"`
}

// Runtime owns only public identity and a callback into the live REST client.
// No secret, Work Item text, or raw remote error is exposed by this protocol.
type Runtime struct {
	generation string
	configID   string
	bootID     string
	probe      func(context.Context) error
	mu         sync.RWMutex
	verifiedAt time.Time
}

func NewRuntime(generation, configID string, probe func(context.Context) error) (*Runtime, error) {
	if generation != "" && !validID(generation) {
		return nil, errors.New("invalid loaded PAT generation")
	}
	id, err := randomID()
	if err != nil {
		return nil, err
	}
	return &Runtime{generation: generation, configID: configID, bootID: id, probe: probe}, nil
}

func (r *Runtime) ApplyStatus(s *Status) {
	s.LoadedGeneration = r.generation
	if r.generation != "" && s.Generation != "" {
		match := r.generation == s.Generation
		s.GenerationMatches = &match
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if !r.verifiedAt.IsZero() {
		t := r.verifiedAt
		s.RemoteVerifiedAt = &t
	}
}

func (r *Runtime) ControlEnabled() bool { return r != nil && r.configID != "" && r.probe != nil }

type peerUIDKey struct{}

func peerContext(ctx context.Context, c net.Conn) context.Context {
	uid := uint32(^uint32(0))
	if uc, ok := c.(*net.UnixConn); ok {
		if raw, err := uc.SyscallConn(); err == nil {
			raw.Control(func(fd uintptr) {
				if u, err := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED); err == nil {
					uid = u.Uid
				}
			})
		}
	}
	return context.WithValue(ctx, peerUIDKey{}, uid)
}

func (r *Runtime) handler(allowedUID uint32) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		uid, ok := req.Context().Value(peerUIDKey{}).(uint32)
		if !ok || uid != allowedUID {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if req.Method != http.MethodPost || req.URL.Path != "/verify" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		var in ControlRequest
		dec := json.NewDecoder(http.MaxBytesReader(w, req.Body, 1024))
		dec.DisallowUnknownFields()
		if dec.Decode(&in) != nil || dec.Decode(new(any)) != io.EOF || !validID(in.Nonce) || (in.Verify && !validID(in.Generation)) {
			http.Error(w, "invalid verification request", http.StatusBadRequest)
			return
		}
		out := ControlResponse{Nonce: in.Nonce, Generation: r.generation, BootID: r.bootID, Result: "ok"}
		switch {
		case in.ConfigID != r.configID:
			out.Result = "configuration_mismatch"
		case in.Generation != "" && in.Generation != r.generation:
			out.Result = "generation_mismatch"
		case in.Verify:
			ctx, cancel := context.WithTimeout(req.Context(), 20*time.Second)
			defer cancel()
			if r.probe == nil || r.probe(ctx) != nil {
				out.Result = "remote_failed"
			} else {
				r.mu.Lock()
				r.verifiedAt = time.Now().UTC()
				r.mu.Unlock()
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		json.NewEncoder(w).Encode(out)
	})
}

// StartControl is used only with ControlSocket by the service. The containing
// directory is provided by systemd RuntimeDirectory, never by a public API.
func StartControl(ctx context.Context, path string, runtime *Runtime) (func(), error) {
	return startControl(ctx, path, runtime, 0)
}

func startControl(ctx context.Context, path string, runtime *Runtime, allowedUID uint32) (func(), error) {
	info, err := os.Lstat(filepath.Dir(path))
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("control socket requires a private runtime directory")
	}
	if info, err = os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, errors.New("refusing to replace non-socket control path")
		}
		if conn, err := net.DialTimeout("unix", path, 200*time.Millisecond); err == nil {
			conn.Close()
			return nil, errors.New("control socket is already in use")
		} else if !errors.Is(err, unix.ECONNREFUSED) && !errors.Is(err, os.ErrNotExist) {
			return nil, errors.New("cannot establish whether the control socket is stale")
		}
		if os.Remove(path) != nil {
			return nil, errors.New("cannot remove stale control socket")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("cannot inspect control socket")
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, errors.New("cannot listen on control socket")
	}
	if os.Chmod(path, 0600) != nil {
		ln.Close()
		return nil, errors.New("cannot protect control socket")
	}
	srv := &http.Server{Handler: runtime.handler(allowedUID), ConnContext: peerContext, ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 25 * time.Second, IdleTimeout: 10 * time.Second, MaxHeaderBytes: 4096}
	done := make(chan struct{})
	var once sync.Once
	stop := func() { once.Do(func() { close(done); srv.Close(); ln.Close() }) }
	go func() {
		select {
		case <-ctx.Done():
			stop()
		case <-done:
		}
	}()
	go func() { srv.Serve(ln); stop() }()
	return stop, nil
}

// ActivationController is injected into lifecycle tests; production can only
// restart the fixed MCP unit and contact the fixed private Unix socket.
type ActivationController interface {
	Restart(context.Context) error
	Inspect(context.Context, string) (ControlResponse, error)
	Verify(context.Context, string, string) (ControlResponse, error)
}

type SystemdController struct{}

func (SystemdController) Restart(ctx context.Context) error {
	for _, args := range [][]string{{"restart", ServiceUnit}, {"is-active", "--quiet", ServiceUnit}} {
		if exec.CommandContext(ctx, "/usr/bin/systemctl", args...).Run() != nil {
			return errors.New("MCP service restart failed")
		}
	}
	return nil
}
func (SystemdController) Inspect(ctx context.Context, configID string) (ControlResponse, error) {
	return queryControl(ctx, ControlSocket, "", configID, false)
}
func (SystemdController) Verify(ctx context.Context, generation, configID string) (ControlResponse, error) {
	return queryControl(ctx, ControlSocket, generation, configID, true)
}

func queryControl(ctx context.Context, path, generation, configID string, verify bool) (ControlResponse, error) {
	var out ControlResponse
	nonce, err := randomID()
	if err != nil {
		return out, err
	}
	b, _ := json.Marshal(ControlRequest{Nonce: nonce, Generation: generation, ConfigID: configID, Verify: verify})
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", path)
	}, DisableKeepAlives: true}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 25 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("control redirect refused") }}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://localhost/verify", bytes.NewReader(b))
	if err != nil {
		return out, errors.New("cannot create control request")
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
	if err != nil {
		return out, errors.New("MCP control socket is unavailable")
	}
	defer res.Body.Close()
	dec := json.NewDecoder(io.LimitReader(res.Body, 4097))
	dec.DisallowUnknownFields()
	if res.StatusCode != 200 || dec.Decode(&out) != nil || dec.Decode(new(any)) != io.EOF || out.Nonce != nonce || !validID(out.BootID) || (out.Generation != "" && !validID(out.Generation)) {
		return ControlResponse{}, errors.New("invalid MCP control response")
	}
	if out.Result != "ok" || (generation != "" && out.Generation != generation) {
		return ControlResponse{}, errors.New("MCP generation, probe configuration or remote access verification failed")
	}
	return out, nil
}
