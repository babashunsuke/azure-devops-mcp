package auth_test

import (
	"context"
	"encoding/base64"
	"net/http"
	"strings"
	"testing"

	"github.com/babashunsuke/azure-devops-mcp/internal/auth"
)

func TestPATProviderSetsBasicAuth(t *testing.T) {
	p, err := auth.NewPATProvider("abcdefghijklmnop1234")
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodGet, "https://dev.azure.com/org", nil)
	if err := p.Apply(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	user, pass, ok := req.BasicAuth()
	if !ok || user != "" || pass != "abcdefghijklmnop1234" {
		t.Fatalf("basic auth = %q/%q", user, pass)
	}
	if !strings.HasPrefix(req.Header.Get("Authorization"), "Basic ") {
		t.Fatal("authorization header missing")
	}
	if p.Redacted() != "pat:****" {
		t.Fatalf("redacted = %q", p.Redacted())
	}
}

func TestPATProviderValidation(t *testing.T) {
	if _, err := auth.NewPATProvider(""); err == nil {
		t.Fatal("empty PAT accepted")
	}
	if _, err := auth.NewPATProvider("short"); err == nil {
		t.Fatal("short PAT accepted")
	}
	if _, err := auth.NewPATProvider("has space in token"); err == nil {
		t.Fatal("PAT with whitespace accepted")
	}
}

func TestPATNotInError(t *testing.T) {
	_, err := auth.NewPATProvider("bad\ntoken")
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), "bad") {
		t.Fatalf("token leaked: %v", err)
	}
}

func TestEntraIDProviderNotImplemented(t *testing.T) {
	p := &auth.EntraIDProvider{}
	req, _ := http.NewRequest(http.MethodGet, "https://dev.azure.com", nil)
	err := p.Apply(context.Background(), req)
	if err == nil {
		t.Fatal("unimplemented provider must fail")
	}
	if !strings.Contains(err.Error(), "not implemented") {
		t.Fatalf("unexpected error: %v", err)
	}
	if strings.Contains(p.Redacted(), "secret") {
		t.Fatal("redacted output contains a secret")
	}
}

func TestStaticBearerAccessControl(t *testing.T) {
	ac, err := auth.NewStaticBearerAccessControl("0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]int{
		"Bearer 0123456789abcdef": 0,
		"bearer 0123456789abcdef": 0,
		"Bearer wrong":            http.StatusUnauthorized,
		"":                        http.StatusUnauthorized,
		"Basic 0123456789abcdef":  http.StatusUnauthorized,
	}
	for header, want := range cases {
		req, _ := http.NewRequest(http.MethodPost, "https://x/mcp", nil)
		if header != "" {
			req.Header.Set("Authorization", header)
		}
		err := ac.Authorize(req)
		if want == 0 && err != nil {
			t.Errorf("header %q rejected: %v", header, err)
		}
		if want != 0 && err == nil {
			t.Errorf("header %q accepted", header)
		}
	}
}

func TestStaticBearerRequiresLongToken(t *testing.T) {
	if _, err := auth.NewStaticBearerAccessControl("short"); err == nil {
		t.Fatal("short token accepted")
	}
}

func TestBasicEncodingIsDocumentedForm(t *testing.T) {
	// Sanity check of the PAT encoding: base64(":" + PAT).
	pat := "abcdefghijklmnop1234"
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte(":"+pat))
	p, _ := auth.NewPATProvider(pat)
	req, _ := http.NewRequest(http.MethodGet, "https://dev.azure.com", nil)
	_ = p.Apply(context.Background(), req)
	if got := req.Header.Get("Authorization"); got != want {
		t.Fatalf("authorization = %q, want %q", got, want)
	}
}
