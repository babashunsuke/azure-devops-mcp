// Package auth provides credentials for Azure DevOps REST calls and access
// control for the MCP HTTP transport.
//
// The design separates three concerns:
//
//   - Provider: how requests to Azure DevOps are authenticated (PAT today,
//     Microsoft Entra ID later).
//   - MCPAccessControl: how MCP clients authenticate against this server
//     (bearer token today, OAuth later).
//
// Credentials never appear in log output: Provider implementations must only
// expose the header they add through the Apply method.
package auth

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// Provider adds Azure DevOps authentication to outgoing requests.
type Provider interface {
	// Name returns a short, non-secret identifier of the authentication
	// mechanism ("pat", "entra-id", ...).
	Name() string
	// Apply sets authentication headers on req.
	Apply(ctx context.Context, req *http.Request) error
	// Redacted returns a human readable, secret-free description.
	Redacted() string
}

// PATProvider authenticates with an Azure DevOps Personal Access Token using
// HTTP Basic authentication as documented by Microsoft.
type PATProvider struct {
	token string
}

// NewPATProvider validates and returns a PAT provider. The token is never
// included in returned error values.
func NewPATProvider(token string) (*PATProvider, error) {
	t := strings.TrimSpace(token)
	if t == "" {
		return nil, errors.New("azure devops PAT is empty")
	}
	if len(t) < 8 {
		return nil, errors.New("azure devops PAT looks malformed (too short)")
	}
	if strings.ContainsAny(t, " \t\r\n") {
		return nil, errors.New("azure devops PAT must not contain whitespace")
	}
	return &PATProvider{token: t}, nil
}

// Name implements Provider.
func (p *PATProvider) Name() string { return "pat" }

// Apply implements Provider.
func (p *PATProvider) Apply(_ context.Context, req *http.Request) error {
	// Azure DevOps accepts "Basic base64(":"+PAT)" for PAT authentication.
	req.SetBasicAuth("", p.token)
	return nil
}

// Redacted implements Provider.
func (p *PATProvider) Redacted() string { return "pat:****" }

// ErrNotImplemented is returned by providers that are scaffolded only.
var ErrNotImplemented = errors.New("authentication provider is not implemented yet")

// EntraIDProvider is the scaffold for Microsoft Entra ID (OAuth 2.0)
// authentication. It is intentionally not wired into the runtime: the
// development specification only requires a PAT implementation with an
// interface that can host Entra ID later.
//
// To implement it: request a token for scope
// "499b84ac-1321-427f-aa17-267ca6975798/.default" (Azure DevOps resource id)
// with the client credentials flow and set the Authorization bearer header.
type EntraIDProvider struct {
	TenantID     string
	ClientID     string
	ClientSecret string
	Scope        string
}

// Name implements Provider.
func (p *EntraIDProvider) Name() string { return "entra-id" }

// Apply implements Provider.
func (p *EntraIDProvider) Apply(context.Context, *http.Request) error {
	return fmt.Errorf("entra id authentication: %w", ErrNotImplemented)
}

// Redacted implements Provider.
func (p *EntraIDProvider) Redacted() string { return "entra-id:****" }

// AccessControl authorizes incoming MCP HTTP requests.
type AccessControl interface {
	// Authorize returns nil when the request may proceed.
	Authorize(r *http.Request) error
}

// ErrUnauthorized is returned for missing or invalid MCP credentials.
var ErrUnauthorized = errors.New("unauthorized")

// StaticBearerAccessControl compares a bearer token in constant time.
type StaticBearerAccessControl struct {
	token string
}

// NewStaticBearerAccessControl returns an access control that accepts exactly
// one bearer token.
func NewStaticBearerAccessControl(token string) (*StaticBearerAccessControl, error) {
	t := strings.TrimSpace(token)
	if t == "" {
		return nil, errors.New("mcp auth token is empty")
	}
	if len(t) < 16 {
		return nil, errors.New("mcp auth token is too short (minimum 16 characters)")
	}
	return &StaticBearerAccessControl{token: t}, nil
}

// Authorize implements AccessControl.
func (a *StaticBearerAccessControl) Authorize(r *http.Request) error {
	h := r.Header.Get("Authorization")
	const prefix = "bearer "
	if len(h) <= len(prefix) || !strings.EqualFold(h[:len(prefix)], prefix) {
		return ErrUnauthorized
	}
	got := strings.TrimSpace(h[len(prefix):])
	if subtle.ConstantTimeCompare([]byte(got), []byte(a.token)) != 1 {
		return ErrUnauthorized
	}
	return nil
}

// AllowAllAccessControl disables MCP client authentication. It is only
// permitted when the server binds to a loopback address.
type AllowAllAccessControl struct{}

// Authorize implements AccessControl.
func (AllowAllAccessControl) Authorize(*http.Request) error { return nil }

// WriteRedactedHeader copies a value to w while masking it.
func WriteRedactedHeader(w io.Writer, name string) {
	fmt.Fprintf(w, "%s: ****\n", name)
}
