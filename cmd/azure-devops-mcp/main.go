// Command azure-devops-mcp runs a read-only MCP server that exposes Azure
// DevOps work item context to MCP capable AI agents.
//
// Usage:
//
//	azure-devops-mcp [-config path/to/config.yaml] [-version]
//
// Configuration comes from environment variables and an optional YAML file
// (environment variables win). See README.md.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/babashunsuke/azure-devops-mcp/internal/auth"
	"github.com/babashunsuke/azure-devops-mcp/internal/azuredevops"
	"github.com/babashunsuke/azure-devops-mcp/internal/config"
	"github.com/babashunsuke/azure-devops-mcp/internal/logging"
	"github.com/babashunsuke/azure-devops-mcp/internal/mcp"
	"github.com/babashunsuke/azure-devops-mcp/internal/pat"
)

// version is overridden at build time with -ldflags "-X main.version=...".
var version = mcp.DefaultVersion

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "azure-devops-mcp:", err)
		os.Exit(1)
	}
}

func run() error {
	if err := auth.DisableCoreDumps(); err != nil {
		return err
	}
	fs := flag.NewFlagSet("azure-devops-mcp", flag.ContinueOnError)
	cfgPath := fs.String("config", envOr("CONFIG_FILE", ""), "path to a YAML configuration file")
	showVersion := fs.Bool("version", false, "print the version and exit")
	if err := fs.Parse(os.Args[1:]); err != nil {
		return err
	}
	// Propagate the build version to the MCP server info and /healthz.
	mcp.SetVersion(version)
	if *showVersion {
		fmt.Println("azure-devops-mcp", version)
		return nil
	}

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	if err := cfg.Validate(); err != nil {
		return fmt.Errorf("invalid configuration: %w", err)
	}

	// For stdio the log stream must be stderr: stdout carries the protocol.
	logOut := os.Stderr
	logger := logging.New(logOut, cfg.LogLevel, cfg.LogFormat)
	slog.SetDefault(logger)
	logger.Info("starting azure-devops-mcp", "version", version, "config", cfg.Redacted())

	credentialPath := cfg.PATCredentialFile
	if credentialDir := os.Getenv("CREDENTIALS_DIRECTORY"); credentialPath == "" && credentialDir != "" {
		credentialPath = filepath.Join(credentialDir, pat.CredentialName)
	}
	loadedGeneration := ""
	if credentialPath != "" {
		if cfg.PAT != "" {
			return errors.New("PAT credential file and legacy PAT configuration cannot be combined")
		}
		var loaded pat.LoadedCredential
		loaded, err = pat.ReadLoadedCredential(credentialPath)
		if err != nil {
			return err
		}
		cfg.PAT = loaded.Token
		loadedGeneration = loaded.Generation
	}
	provider, err := auth.NewPATProvider(cfg.PAT)
	if err != nil {
		return err
	}
	client, err := azuredevops.NewClient(azuredevops.ClientOptions{
		Organization:    cfg.Organization,
		DefaultProject:  cfg.Project,
		AllowedProjects: cfg.AllowedProjects,
		BaseURL:         cfg.BaseURL,
		Auth:            provider,
		RequestTimeout:  cfg.RequestTimeout,
		MaxRetries:      cfg.MaxRetries,
		RetryBaseDelay:  cfg.RetryBaseDelay,
		RetryMaxDelay:   cfg.RetryMaxDelay,
		MaxBodyBytes:    cfg.MaxBodyBytes,
		Logger:          logger,
	})
	if err != nil {
		return err
	}

	runtime, err := activationRuntime(cfg, client, loadedGeneration)
	if err != nil {
		return err
	}
	svc := &mcp.Service{
		Client:             client,
		MaxDepth:           cfg.MaxDepth,
		MaxItems:           cfg.MaxItems,
		MaxOutputChars:     cfg.MaxOutputChars,
		MaxAttachmentBytes: cfg.MaxAttachmentBytes,
		MaxConcurrency:     cfg.MaxConcurrency,
		ToolTimeout:        cfg.ToolTimeout,
		PATMetadataFile:    cfg.PATMetadataFile,
		PATRuntime:         runtime,
	}
	server := mcp.NewServer(svc, logger)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	switch cfg.Transport {
	case config.TransportStdio:
		logger.Info("serving MCP over stdio")
		if err := server.RunStdio(ctx); err != nil && !errors.Is(err, context.Canceled) {
			return err
		}
		logger.Info("stdio session ended")
		return nil
	case config.TransportHTTP:
		return serveHTTP(ctx, cfg, server, logger)
	default:
		return fmt.Errorf("unsupported transport %q", cfg.Transport)
	}
}

func serveHTTP(ctx context.Context, cfg config.Config, server *mcp.Server, logger *slog.Logger) error {
	var ac auth.AccessControl
	if cfg.AuthToken != "" {
		sb, err := auth.NewStaticBearerAccessControl(cfg.AuthToken)
		if err != nil {
			return err
		}
		ac = sb
	} else {
		host, _, _ := net.SplitHostPort(cfg.ListenAddress)
		if !isLoopback(host) {
			return errors.New("refusing to serve without MCP_AUTH_TOKEN on a non-loopback address")
		}
		logger.Warn("MCP_AUTH_TOKEN is not set: HTTP transport is unauthenticated (loopback only)")
		ac = auth.AllowAllAccessControl{}
	}
	handler, err := server.NewHTTPHandler(mcp.HTTPOptions{
		Endpoint:       cfg.Endpoint,
		AccessControl:  ac,
		AllowedOrigins: cfg.AllowedOrigins,
		Logger:         logger,
	})
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", cfg.ListenAddress)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", cfg.ListenAddress, err)
	}
	defer ln.Close()

	// Tell the service manager we are ready and put the PAT state on the
	// Status= line that "systemctl status" prints. A failure here must not stop
	// the server: the same findings are also in the journal.
	announceReady(logger, cfg)
	if runtime := server.Service.PATRuntime; runtime.ControlEnabled() {
		stop, err := pat.StartControl(ctx, pat.ControlSocket, runtime)
		if err != nil {
			return err
		}
		defer stop()
	}
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: cfg.ReadHeaderTimeout,
		IdleTimeout:       120 * time.Second,
		// No WriteTimeout: Streamable HTTP responses may be long lived.
		ErrorLog: slog.NewLogLogger(logger.Handler(), slog.LevelWarn),
	}
	errCh := make(chan error, 1)
	go func() {
		logger.Info("serving MCP over Streamable HTTP", "address", ln.Addr().String(), "endpoint", cfg.Endpoint)
		errCh <- srv.Serve(ln)
	}()
	select {
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	case <-ctx.Done():
		logger.Info("shutdown signal received, draining connections", "timeout", cfg.ShutdownTimeout.String())
		shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			logger.Error("graceful shutdown failed", "error", err.Error())
			_ = srv.Close()
			return err
		}
		logger.Info("server stopped gracefully")
		return nil
	}
}

func activationRuntime(cfg config.Config, client *azuredevops.Client, generation string) (*pat.Runtime, error) {
	if cfg.PATActivationConfigFile == "" {
		return pat.NewRuntime(generation, "", nil)
	}
	settings, err := pat.LoadActivationConfig(cfg.PATActivationConfigFile)
	if err != nil {
		return nil, err
	}
	if !settings.Enabled {
		return pat.NewRuntime(generation, "", nil)
	}
	if settings.Organization != cfg.Organization || cfg.Transport != config.TransportHTTP {
		return nil, errors.New("activation requires HTTP transport and matching organization settings")
	}
	for _, probe := range settings.Probes {
		if _, err = client.ResolveProject(probe.Project); err != nil {
			return nil, errors.New("activation probe project is not allowed by MCP configuration")
		}
	}
	return pat.NewRuntime(generation, settings.ConfigID(cfg.BaseURL), func(ctx context.Context) error { return pat.VerifyProbes(ctx, client, settings.Probes) })
}

func envOr(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func isLoopback(host string) bool {
	if host == "" || host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// announceReady sends sd_notify(3) messages: READY=1 so a Type=notify unit
// considers the service started, and STATUS= so "systemctl status" shows the
// PAT state and the action an operator should take.
//
// Findings are also logged, because journald keeps them even when the service
// manager ignores the notification (for example when started by hand).
func announceReady(logger *slog.Logger, cfg config.Config) {
	if cfg.PATMetadataFile == "" {
		_ = pat.NotifySystemd("READY=1", "STATUS=PAT は環境変数で設定されています")
		return
	}
	ds := pat.DiagnoseFile(cfg.PATMetadataFile, time.Now())
	for _, d := range ds {
		if d.Severity == pat.SeverityOK {
			logger.Info("pat status", "summary", d.Summary)
			continue
		}
		attrs := []any{"severity", d.Severity.String(), "summary", d.Summary}
		if d.Action != "" {
			attrs = append(attrs, "action", d.Action)
		}
		if d.Severity == pat.SeverityError {
			logger.Error("pat status needs attention", attrs...)
		} else {
			logger.Warn("pat status needs attention", attrs...)
		}
	}
	// put the first actionable hint on the systemd Status= line
	line := pat.StatusLine(ds)
	if err := pat.NotifySystemd("READY=1", "STATUS="+line); err != nil {
		logger.Debug("sd_notify unavailable", "error", err.Error())
	}
}
