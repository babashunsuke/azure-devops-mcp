// Command azdo-pat manages manually issued PATs. Token issuance, expiration
// discovery and revocation are deliberately outside this command's scope.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/babashunsuke/azure-devops-mcp/internal/auth"
	"github.com/babashunsuke/azure-devops-mcp/internal/azuredevops"
	"github.com/babashunsuke/azure-devops-mcp/internal/pat"
)

func main() {
	// Do not allow this process or its children to create core dumps.
	if err := auth.DisableCoreDumps(); err != nil {
		fmt.Fprintln(os.Stderr, "cannot disable core dumps")
		os.Exit(1)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "azdo-pat:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if os.Getenv("AZURE_DEVOPS_PAT") != "" {
		return errors.New("remove AZURE_DEVOPS_PAT from the environment; use the password prompt")
	}
	if len(args) == 0 {
		return errors.New("usage: azdo-pat {register|update|status|test|rollback|check} [-config FILE] [-expires RFC3339]")
	}
	command := args[0]
	switch command {
	case "register", "update", "status", "test", "rollback", "check":
	default:
		return errors.New("unknown subcommand")
	}
	fs := flag.NewFlagSet("azdo-pat "+command, flag.ContinueOnError)
	// Suppress flag package diagnostics: unknown arguments might be secrets.
	fs.SetOutput(io.Discard)
	path := fs.String("config", "/etc/azure-devops-mcp/pat.yaml", "PAT management configuration")
	expiresText := fs.String("expires", "", "actual expiration timestamp (RFC3339, timezone required)")
	if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 0 {
		return errors.New("invalid arguments; PAT values must only be entered at the password prompt")
	}
	if *expiresText != "" && command != "register" && command != "update" {
		return errors.New("-expires is only valid for register and update")
	}
	cfg, err := pat.LoadConfig(*path)
	if err != nil {
		return err
	}
	store := pat.Store{Root: cfg.StoreDir, Cryptor: pat.SystemdCryptor{}}
	if command == "status" || command == "check" {
		return store.WithLock(func() error {
			s, err := store.Status(time.Now())
			if err != nil {
				return err
			}
			if command == "status" {
				return json.NewEncoder(os.Stdout).Encode(s)
			}
			return pat.Check(ctx, cfg, s)
		})
	}
	if os.Geteuid() != 0 {
		return errors.New("this command requires root")
	}
	validate := validator(cfg)
	return store.WithLock(func() error {
		switch command {
		case "test":
			secret, err := store.Token(ctx)
			if err != nil {
				return err
			}
			defer clear(secret)
			if err = validate(ctx, secret); err != nil {
				return err
			}
			fmt.Println("Azure DevOps Work Items read access verified")
		case "rollback":
			if err := store.Rollback(ctx, time.Now(), validate); err != nil {
				return err
			}
			fmt.Println("Previous PAT restored; restart the MCP service before using it")
		case "register", "update":
			expires, err := time.Parse(time.RFC3339, *expiresText)
			if err != nil {
				return errors.New("-expires must contain the actual PAT expiration in RFC3339 format")
			}
			if !expires.After(time.Now()) {
				return errors.New("expiration must be in the future")
			}
			secret, err := pat.Prompt(ctx)
			if err != nil {
				return err
			}
			defer clear(secret)
			if err = store.Install(ctx, secret, expires, time.Now(), command == "update", validate); err != nil {
				return err
			}
			fmt.Println("PAT saved; restart and verify the MCP service before manually revoking the old PAT")
		}
		return nil
	})
}

func validator(cfg pat.Config) func(context.Context, []byte) error {
	return func(ctx context.Context, secret []byte) error {
		provider, err := auth.NewPATProvider(string(secret))
		if err != nil {
			return errors.New("invalid PAT")
		}
		client, err := azuredevops.NewClient(azuredevops.ClientOptions{
			Organization: cfg.Organization, DefaultProject: cfg.Project, Auth: provider,
			RequestTimeout: 20 * time.Second, MaxRetries: 0,
			Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		})
		if err != nil {
			return errors.New("invalid Azure DevOps connection configuration")
		}
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		return verifyReadAccess(ctx, client, cfg.Project)
	}
}

func verifyReadAccess(ctx context.Context, client *azuredevops.Client, project string) error {
	_, info, err := client.SearchWorkItems(ctx, azuredevops.SearchQuery{Project: project, MaxResults: 1, Top: 1})
	if err != nil || info == nil || info.PartialError != "" {
		return errors.New("Azure DevOps Work Items read verification failed; check connectivity, token validity and project permissions")
	}
	return nil
}
