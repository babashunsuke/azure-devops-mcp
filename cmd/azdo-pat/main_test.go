package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/babashunsuke/azure-devops-mcp/internal/auth"
	"github.com/babashunsuke/azure-devops-mcp/internal/azuredevops"
)

func TestSecretArgumentsNeverEchoed(t *testing.T) {
	t.Setenv("AZURE_DEVOPS_PAT", "")
	for _, args := range [][]string{{"register", "--pat=SENSITIVE"}, {"register", "SENSITIVE"}, {"SENSITIVE"}, {"register", "--expires=SENSITIVE"}} {
		err := run(context.Background(), args)
		if err == nil || strings.Contains(err.Error(), "SENSITIVE") {
			t.Fatalf("secret argument was accepted or echoed: %v", err)
		}
	}
}

func TestReadAccessVerification(t *testing.T) {
	for _, mode := range []string{"empty", "unauthorized", "partial"} {
		t.Run(mode, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if mode == "unauthorized" {
					w.WriteHeader(401)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				if strings.Contains(r.URL.Path, "/wiql") {
					if mode == "empty" {
						w.Write([]byte(`{"workItems":[]}`))
					} else {
						w.Write([]byte(`{"workItems":[{"id":1}]}`))
					}
					return
				}
				w.WriteHeader(403)
				w.Write([]byte(`{"message":"SENSITIVE"}`))
			}))
			defer srv.Close()
			provider, _ := auth.NewPATProvider("SENSITIVE-test-token")
			client, err := azuredevops.NewClient(azuredevops.ClientOptions{Organization: "org", DefaultProject: "Proj", BaseURL: srv.URL, Auth: provider})
			if err != nil {
				t.Fatal(err)
			}
			err = verifyReadAccess(context.Background(), client, "Proj")
			if mode == "empty" && err != nil {
				t.Fatal(err)
			}
			if mode != "empty" && (err == nil || strings.Contains(err.Error(), "SENSITIVE")) {
				t.Fatalf("failure accepted or leaked: %v", err)
			}
		})
	}
}
