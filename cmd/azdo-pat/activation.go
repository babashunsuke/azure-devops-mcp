package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/babashunsuke/azure-devops-mcp/internal/auth"
	"github.com/babashunsuke/azure-devops-mcp/internal/azuredevops"
	"github.com/babashunsuke/azure-devops-mcp/internal/pat"
)

func configuredActivator(cfg pat.Config, store pat.Store) (pat.Activator, error) {
	var a pat.Activator
	if cfg.ActivationConfigFile == "" {
		return a, errors.New("activation_config_file must point to the shared activation settings")
	}
	settings, err := pat.LoadActivationConfig(cfg.ActivationConfigFile)
	if err != nil {
		return a, err
	}
	if !settings.Enabled || settings.Organization != cfg.Organization {
		return a, errors.New("activation must be enabled and match the PAT organization")
	}
	a = pat.Activator{Store: store, Config: settings, Controller: pat.SystemdController{}, Validate: func(ctx context.Context, secret []byte) error {
		provider, err := auth.NewPATProvider(string(secret))
		if err != nil {
			return errors.New("invalid PAT")
		}
		client, err := azuredevops.NewClient(azuredevops.ClientOptions{Organization: cfg.Organization, DefaultProject: cfg.Project, Auth: provider, RequestTimeout: 20 * time.Second, MaxRetries: 0, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
		if err != nil {
			return errors.New("invalid activation connection configuration")
		}
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		return pat.VerifyProbes(ctx, client, settings.Probes)
	}}
	return a, nil
}

func printActivation(store pat.Store) error {
	j, err := store.ReadActivation()
	if err != nil {
		return err
	}
	if j == nil {
		return errors.New("activation journal is unavailable")
	}
	fmt.Printf("PAT activation: %s; transaction=%s\n", j.Phase, j.ID)
	if j.Phase == "manual_retirement_required" {
		fmt.Println("MCP verified with the selected PAT. Revoke the previous PAT manually, then run:")
		fmt.Printf("azdo-pat confirm-retirement --transaction %s (use the same -config path)\n", j.ID)
	}
	if j.Phase == "rolled_back" {
		fmt.Println("MCP verified with the restored PAT; retire the rejected candidate PAT manually.")
	}
	return nil
}
