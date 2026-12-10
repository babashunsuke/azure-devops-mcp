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
	"path/filepath"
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
		if errors.Is(err, errNeedsAttention) {
			// Findings were already printed; exit 3 means "action required".
			os.Exit(3)
		}
		fmt.Fprintln(os.Stderr, "azdo-pat:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if os.Getenv("AZURE_DEVOPS_PAT") != "" {
		return errors.New("remove AZURE_DEVOPS_PAT from the environment; use the password prompt")
	}
	if len(args) == 0 {
		return errors.New("usage: azdo-pat {register|update|status|doctor|test|rollback|check|recover|confirm-retirement} [-config FILE] [-expires RFC3339] [--activate] [--systemd-status]")
	}
	command := args[0]
	switch command {
	case "register", "update", "status", "doctor", "test", "rollback", "check", "recover", "confirm-retirement":
	default:
		return errors.New("unknown subcommand")
	}
	fs := flag.NewFlagSet("azdo-pat "+command, flag.ContinueOnError)
	// Suppress flag package diagnostics: unknown arguments might be secrets.
	fs.SetOutput(io.Discard)
	path := fs.String("config", "/etc/azure-devops-mcp/pat.yaml", "PAT management configuration")
	expiresText := fs.String("expires", "", "actual expiration timestamp (RFC3339, timezone required)")
	activate := fs.Bool("activate", false, "restart and verify MCP; restore the previous PAT if activation fails")
	transaction := fs.String("transaction", "", "transaction ID whose previous PAT was revoked manually")
	systemdStatus := fs.Bool("systemd-status", false, "print one line suitable for systemd Status= (doctor only)")
	quiet := fs.Bool("quiet", false, "print nothing when no action is needed (doctor only)")
	if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 0 {
		return errors.New("invalid arguments; PAT values must only be entered at the password prompt")
	}
	if *expiresText != "" && command != "register" && command != "update" && command != "recover" {
		return errors.New("-expires is only valid for register, update and replacement recovery")
	}
	if *activate && command != "update" && command != "rollback" {
		return errors.New("--activate is only valid for update and rollback")
	}
	if (command == "confirm-retirement") != (*transaction != "") {
		return errors.New("--transaction is required only for confirm-retirement")
	}
	if (*systemdStatus || *quiet) && command != "doctor" {
		return errors.New("--systemd-status and --quiet are only valid for doctor")
	}
	cfg, err := pat.LoadConfig(*path)
	if err != nil {
		return err
	}
	store := pat.Store{Root: cfg.StoreDir, Cryptor: pat.SystemdCryptor{}}
	if command == "doctor" {
		// Reads only the metadata file; no lock is needed and root is not
		// required, so the unit can report status before privilege checks.
		return runDoctor(cfg, *systemdStatus, *quiet)
	}
	if command == "status" || command == "check" {
		return store.WithLock(func() error {
			s, err := store.Status(time.Now())
			if err != nil {
				return err
			}
			if command == "status" {
				s.Activation, err = store.ReadActivation()
				if err != nil {
					return err
				}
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
		case "recover", "confirm-retirement":
			a, err := configuredActivator(cfg, store)
			if err != nil {
				return err
			}
			if command == "recover" {
				if *expiresText != "" {
					expires, parseErr := time.Parse(time.RFC3339, *expiresText)
					if parseErr != nil || !expires.After(time.Now()) {
						return errors.New("replacement recovery requires a future RFC3339 expiration")
					}
					j, readErr := store.ReadActivation()
					if readErr != nil {
						return readErr
					}
					if j == nil || j.Phase != "manual_intervention" {
						return errors.New("replacement recovery requires a manual_intervention transaction")
					}
					secret, promptErr := pat.Prompt(ctx)
					if promptErr != nil {
						return promptErr
					}
					defer clear(secret)
					err = a.RecoverWithReplacement(ctx, secret, expires)
				} else {
					err = a.Recover(ctx)
				}
			} else {
				err = a.ConfirmRetirement(ctx, *transaction)
			}
			if err != nil {
				return err
			}
			return printActivation(store)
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
			if *activate {
				a, err := configuredActivator(cfg, store)
				if err != nil {
					return err
				}
				if err = a.Rollback(ctx); err != nil {
					return err
				}
				return printActivation(store)
			}
			if err := store.Rollback(ctx, time.Now(), validate); err != nil {
				return err
			}
			fmt.Println("Previous PAT restored; restart the MCP service before using it")
		case "register", "update":
			if err := store.RequireIdle(); err != nil {
				return err
			}
			expires, err := time.Parse(time.RFC3339, *expiresText)
			if err != nil {
				return errors.New("-expires must contain the actual PAT expiration in RFC3339 format")
			}
			if !expires.After(time.Now()) {
				return errors.New("expiration must be in the future")
			}
			var a pat.Activator
			if *activate {
				a, err = configuredActivator(cfg, store)
				if err != nil {
					return err
				}
				if err = a.Preflight(ctx); err != nil {
					return err
				}
			}
			secret, err := pat.Prompt(ctx)
			if err != nil {
				return err
			}
			defer clear(secret)
			if *activate {
				if err = a.Update(ctx, secret, expires); err != nil {
					return err
				}
				return printActivation(store)
			}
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

// runDoctor prints operator-facing findings for the stored PAT metadata.
//
// Exit status is 0 when no action is needed, 3 when action is needed and 1 on a
// usage or I/O error, so callers (and systemd) can distinguish "needs
// attention" from "broken".
func runDoctor(cfg pat.Config, systemdStatus, quiet bool) error {
	ds := pat.DiagnoseFile(filepath.Join(cfg.StoreDir, "current", "metadata.json"), time.Now())

	if systemdStatus {
		// One line only: systemd prints Status= on a single wrapped line.
		fmt.Println(pat.StatusLine(ds))
		if pat.NeedsAttention(ds) {
			return errNeedsAttention
		}
		return nil
	}

	if quiet && !pat.NeedsAttention(ds) {
		return nil
	}
	for _, d := range ds {
		fmt.Printf("[%s] %s\n", d.Severity, d.Summary)
		if d.Action != "" {
			fmt.Printf("        対処: %s\n", d.Action)
		}
	}
	if pat.NeedsAttention(ds) {
		return errNeedsAttention
	}
	return nil
}

// errNeedsAttention signals findings that require an operator. It maps to exit
// status 3 and is not printed as a program error.
var errNeedsAttention = errors.New("needs attention")
