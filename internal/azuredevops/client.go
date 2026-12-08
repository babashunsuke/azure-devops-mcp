// Package azuredevops implements a read-only client for the Azure DevOps
// Services REST API (7.1 by default).
//
// Only read operations are implemented. The only non-GET requests are POSTs
// that are read-only by definition (work items batch and WIQL queries).
package azuredevops

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/babashunsuke/azure-devops-mcp/internal/auth"
)

// DefaultBaseURL is the Azure DevOps Services endpoint.
const DefaultBaseURL = "https://dev.azure.com"

// APIVersion is the default REST API version.
const APIVersion = "7.1"

// CommentsAPIVersion is required by the comments API.
const CommentsAPIVersion = "7.1-preview.4"

// ClientOptions configures a Client.
type ClientOptions struct {
	// Organization is the Azure DevOps organization name.
	Organization string
	// DefaultProject is used when a call does not specify a project.
	DefaultProject string
	// AllowedProjects restricts the projects that may be queried. Empty means
	// no restriction.
	AllowedProjects []string
	// BaseURL overrides the default https://dev.azure.com endpoint.
	BaseURL string
	// Auth supplies Azure DevOps credentials. Required.
	Auth auth.Provider
	// HTTPClient is the underlying client. When nil a client with connection
	// reuse and timeouts is created.
	HTTPClient *http.Client
	// RequestTimeout applies per attempt (excluding retries).
	RequestTimeout time.Duration
	// MaxRetries is the number of retries after the first attempt.
	MaxRetries int
	// RetryBaseDelay and RetryMaxDelay configure exponential backoff.
	RetryBaseDelay time.Duration
	RetryMaxDelay  time.Duration
	// MaxBodyBytes limits response bodies read from Azure DevOps.
	MaxBodyBytes int64
	// UserAgent identifies the client.
	UserAgent string
	// Logger is optional.
	Logger Logger
}

// Logger is the minimal logging interface used by the client so that tests can
// observe retries without a full slog logger.
type Logger interface {
	Debug(msg string, args ...any)
	Info(msg string, args ...any)
	Warn(msg string, args ...any)
}

// Client talks to Azure DevOps. It is safe for concurrent use.
type Client struct {
	org            string
	defaultProject string
	// allowedProjects is the lower-cased lookup set; allowedOrder keeps the
	// original spelling so that the project name sent to Azure DevOps is not
	// mangled (project names are case sensitive in request paths).
	allowedProjects map[string]bool
	allowedOrder    []string
	baseURL         *url.URL
	auth            auth.Provider
	http            *http.Client
	requestTimeout  time.Duration
	maxRetries      int
	retryBase       time.Duration
	retryMax        time.Duration
	maxBody         int64
	userAgent       string
	logger          Logger
	requests        atomic.Int64
	retries         atomic.Int64
}

// APIError is returned for non-2xx Azure DevOps responses.
type APIError struct {
	// StatusCode is the HTTP status code.
	StatusCode int
	// Code is the Azure DevOps error code when available.
	Code string
	// Message is a redacted, human readable message.
	Message string
	// Resource is the API path (without query string) that failed.
	Resource string
	// Attempts is the number of attempts made.
	Attempts int
	// RetryAfter is the server requested delay (429/503), when present.
	RetryAfter time.Duration
}

func (e *APIError) Error() string {
	msg := fmt.Sprintf("azure devops API error: status=%d resource=%s", e.StatusCode, e.Resource)
	if e.Code != "" {
		msg += " code=" + e.Code
	}
	if e.Message != "" {
		msg += ": " + e.Message
	}
	return msg
}

// IsNotFound reports whether err is an Azure DevOps 404.
func IsNotFound(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound
}

// IsUnauthorized reports 401.
func IsUnauthorized(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusUnauthorized
}

// IsForbidden reports 403.
func IsForbidden(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusForbidden
}

// IsRateLimited reports 429.
func IsRateLimited(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusTooManyRequests
}

// NewClient validates opts and returns a client.
func NewClient(opts ClientOptions) (*Client, error) {
	if strings.TrimSpace(opts.Organization) == "" {
		return nil, errors.New("azure devops organization is required")
	}
	if strings.ContainsAny(opts.Organization, "/\\ ") {
		return nil, errors.New("azure devops organization must be a single path segment")
	}
	if opts.Auth == nil {
		return nil, errors.New("azure devops authentication provider is required")
	}
	base := strings.TrimRight(strings.TrimSpace(opts.BaseURL), "/")
	if base == "" {
		base = DefaultBaseURL
	}
	bu, err := url.Parse(base)
	if err != nil {
		return nil, fmt.Errorf("parse base url: %w", err)
	}
	if bu.Scheme != "https" && !(bu.Scheme == "http" && isLoopbackHost(bu.Hostname())) {
		return nil, fmt.Errorf("base url must use https (got %q)", bu.Scheme)
	}
	if opts.RequestTimeout <= 0 {
		opts.RequestTimeout = 30 * time.Second
	}
	if opts.MaxBodyBytes <= 0 {
		opts.MaxBodyBytes = 32 << 20
	}
	if opts.RetryBaseDelay <= 0 {
		opts.RetryBaseDelay = 500 * time.Millisecond
	}
	if opts.RetryMaxDelay <= 0 {
		opts.RetryMaxDelay = 15 * time.Second
	}
	allowed := make(map[string]bool, len(opts.AllowedProjects))
	allowedOrder := make([]string, 0, len(opts.AllowedProjects))
	for _, p := range opts.AllowedProjects {
		if p = strings.TrimSpace(p); p != "" {
			key := strings.ToLower(p)
			if !allowed[key] {
				allowedOrder = append(allowedOrder, p)
			}
			allowed[key] = true
		}
	}
	c := &Client{
		org:             opts.Organization,
		defaultProject:  strings.TrimSpace(opts.DefaultProject),
		allowedProjects: allowed,
		allowedOrder:    allowedOrder,
		baseURL:         bu,
		auth:            opts.Auth,
		http:            opts.HTTPClient,
		requestTimeout:  opts.RequestTimeout,
		maxRetries:      opts.MaxRetries,
		retryBase:       opts.RetryBaseDelay,
		retryMax:        opts.RetryMaxDelay,
		maxBody:         opts.MaxBodyBytes,
		userAgent:       opts.UserAgent,
		logger:          opts.Logger,
	}
	if c.http == nil {
		c.http = NewHTTPClient(opts.RequestTimeout)
	}
	if c.userAgent == "" {
		c.userAgent = "azure-devops-mcp/1.0"
	}
	return c, nil
}

// NewHTTPClient builds an http.Client tuned for Azure DevOps:
// connection reuse, bounded idle connections and a redirect policy that never
// forwards credentials to another host.
func NewHTTPClient(timeout time.Duration) *http.Client {
	tr := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		// TLS verification is never disabled.
	}
	return &http.Client{
		Transport: tr,
		Timeout:   timeout + 15*time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return errors.New("stopped after 3 redirects")
			}
			// Never send credentials to a different host.
			if len(via) > 0 && !sameHost(via[0].URL, req.URL) {
				return fmt.Errorf("refusing cross-host redirect to %s", req.URL.Host)
			}
			return nil
		},
	}
}

func sameHost(a, b *url.URL) bool {
	return strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Host, b.Host)
}

func isLoopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Organization returns the configured organization.
func (c *Client) Organization() string { return c.org }

// DefaultProject returns the configured default project.
func (c *Client) DefaultProject() string { return c.defaultProject }

// WebURL returns the browser URL of a work item.
func (c *Client) WebURL(project string, id int) string {
	if id <= 0 {
		return ""
	}
	p := project
	if p == "" {
		p = c.defaultProject
	}
	u := *c.baseURL
	u.Path = "/" + c.org
	if p != "" {
		u.Path += "/" + p
	}
	u.Path += "/_workitems/edit/" + strconv.Itoa(id)
	return u.String()
}

// RequestStats returns the number of API requests and retries performed.
func (c *Client) RequestStats() (requests, retries int64) {
	return c.requests.Load(), c.retries.Load()
}

// ResolveProject validates a per-call project against the allow-list.
func (c *Client) ResolveProject(project string) (string, error) {
	p := strings.TrimSpace(project)
	if p == "" {
		p = c.defaultProject
	}
	if p != "" && strings.ContainsAny(p, "/\\?#") {
		return "", fmt.Errorf("invalid project name %q", p)
	}
	if len(c.allowedProjects) > 0 {
		if p == "" {
			if len(c.allowedOrder) == 1 {
				// Recover the configured spelling, not the lower-cased key.
				p = c.allowedOrder[0]
			} else {
				return "", errors.New("project must be specified: multiple projects are allowed")
			}
		}
		if !c.allowedProjects[strings.ToLower(p)] {
			return "", fmt.Errorf("project %q is not in the allowed project list", p)
		}
		// Normalise to the configured spelling so the request path matches the
		// real project name regardless of the caller's casing.
		for _, name := range c.allowedOrder {
			if strings.EqualFold(name, p) {
				p = name
				break
			}
		}
	}
	return p, nil
}

// request describes one REST call.
type request struct {
	method string
	// path is appended to /{org}/{project}/_apis (project may be empty).
	project string
	// apiPath is e.g. "wit/workItems/1".
	apiPath     string
	query       url.Values
	body        any
	apiVersion  string
	contentType string
	// allowEmptyBody tolerates a 204/empty body.
	allowEmptyBody bool
}

// do executes the request with retries and decodes the JSON body into out.
func (c *Client) do(ctx context.Context, r request, out any) error {
	if r.method == "" {
		r.method = http.MethodGet
	}
	if r.apiVersion == "" {
		r.apiVersion = APIVersion
	}
	if r.query == nil {
		r.query = url.Values{}
	}
	r.query.Set("api-version", r.apiVersion)

	var bodyBytes []byte
	if r.body != nil {
		b, err := json.Marshal(r.body)
		if err != nil {
			return fmt.Errorf("encode request body: %w", err)
		}
		bodyBytes = b
	}

	var lastErr error
	attempts := c.maxRetries + 1
	for attempt := 0; attempt < attempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("request cancelled: %w", err)
		}
		status, hdr, respBody, err := c.attempt(ctx, r, bodyBytes)
		if err != nil {
			// Transport errors (timeouts, connection resets) are retried.
			lastErr = err
			if attempt < attempts-1 && ctx.Err() == nil {
				c.retries.Add(1)
				delay := c.backoff(attempt, 0)
				c.logf("warn", "azure devops request failed, retrying", "attempt", attempt+1, "delay", delay.String(), "error", err.Error())
				if !sleepCtx(ctx, delay) {
					return fmt.Errorf("request cancelled: %w", ctx.Err())
				}
				continue
			}
			return fmt.Errorf("azure devops request failed after %d attempt(s): %w", attempt+1, err)
		}
		if status >= 200 && status < 300 {
			if out == nil || len(bytes.TrimSpace(respBody)) == 0 {
				return nil
			}
			if err := json.Unmarshal(respBody, out); err != nil {
				return fmt.Errorf("decode azure devops response: %w", err)
			}
			return nil
		}
		apiErr := newAPIError(status, hdr, respBody, r)
		apiErr.Attempts = attempt + 1
		lastErr = apiErr
		if !retryableStatus(status) || attempt == attempts-1 {
			return apiErr
		}
		c.retries.Add(1)
		delay := c.backoff(attempt, apiErr.RetryAfter)
		c.logf("warn", "azure devops returned retryable status, backing off",
			"status", status, "attempt", attempt+1, "delay", delay.String())
		if !sleepCtx(ctx, delay) {
			return fmt.Errorf("request cancelled: %w", ctx.Err())
		}
	}
	return lastErr
}

func (c *Client) attempt(ctx context.Context, r request, body []byte) (int, http.Header, []byte, error) {
	u := *c.baseURL
	basePath := "/" + c.org
	if r.project != "" {
		basePath += "/" + r.project
	}
	u.Path = basePath + "/_apis/" + strings.TrimPrefix(r.apiPath, "/")
	u.RawQuery = r.query.Encode()

	var bodyReader io.Reader
	if body != nil {
		bodyReader = bytes.NewReader(body)
	}
	reqCtx := ctx
	var cancel context.CancelFunc
	if c.requestTimeout > 0 {
		reqCtx, cancel = context.WithTimeout(ctx, c.requestTimeout)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(reqCtx, r.method, u.String(), bodyReader)
	if err != nil {
		return 0, nil, nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	if body != nil {
		ct := r.contentType
		if ct == "" {
			ct = "application/json"
		}
		req.Header.Set("Content-Type", ct)
	}
	if err := c.auth.Apply(reqCtx, req); err != nil {
		return 0, nil, nil, fmt.Errorf("apply credentials: %w", err)
	}
	c.requests.Add(1)
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, nil, sanitizeTransportError(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, c.maxBody))
	if err != nil {
		return 0, nil, nil, sanitizeTransportError(err)
	}
	return resp.StatusCode, resp.Header, data, nil
}

// sanitizeTransportError removes credential material from transport errors.
func sanitizeTransportError(err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	if strings.Contains(msg, "Authorization") {
		return errors.New("transport error (details redacted)")
	}
	return errors.New(redactSecrets(msg))
}

var secretPatterns = []string{"Authorization", "Basic ", "Bearer ", "pat="}

// redactSecrets masks anything that could contain a credential.
func redactSecrets(s string) string {
	for _, p := range secretPatterns {
		if idx := strings.Index(strings.ToLower(s), strings.ToLower(p)); idx >= 0 {
			end := idx + len(p) + 40
			if end > len(s) {
				end = len(s)
			}
			s = s[:idx] + p + "****" + s[end:]
		}
	}
	return s
}

func retryableStatus(code int) bool {
	switch {
	case code == http.StatusTooManyRequests:
		return true
	case code == http.StatusRequestTimeout:
		return true
	case code >= 500 && code <= 599:
		return true
	}
	return false
}

// backoff computes exponential backoff with full jitter, honouring Retry-After.
func (c *Client) backoff(attempt int, retryAfter time.Duration) time.Duration {
	if retryAfter > 0 {
		if retryAfter > c.retryMax {
			return c.retryMax
		}
		return retryAfter
	}
	base := float64(c.retryBase) * math.Pow(2, float64(attempt))
	if base > float64(c.retryMax) {
		base = float64(c.retryMax)
	}
	// Full jitter in [base/2, base].
	jitter := base/2 + rand.Float64()*(base/2)
	return time.Duration(jitter)
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return true
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func newAPIError(status int, hdr http.Header, body []byte, r request) *APIError {
	e := &APIError{
		StatusCode: status,
		Resource:   r.apiPath,
		Message:    statusMessage(status),
	}
	if hdr != nil {
		if ra := parseRetryAfter(hdr.Get("Retry-After")); ra > 0 {
			e.RetryAfter = ra
		}
	}
	// Azure DevOps error envelope: {"$id":"1","message":"...","typeKey":"..."}.
	var env struct {
		Message string `json:"message"`
		TypeKey string `json:"typeKey"`
		Code    int    `json:"code"`
	}
	if len(body) > 0 && len(body) < 64<<10 {
		if err := json.Unmarshal(body, &env); err == nil && env.Message != "" {
			e.Message = truncate(redactSecrets(env.Message), 500)
			e.Code = env.TypeKey
		}
	}
	return e
}

func parseRetryAfter(v string) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	if secs, err := strconv.Atoi(v); err == nil {
		if secs < 0 {
			return 0
		}
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		d := time.Until(t)
		if d < 0 {
			return 0
		}
		return d
	}
	return 0
}

func statusMessage(status int) string {
	switch status {
	case http.StatusUnauthorized:
		return "authentication failed (check PAT validity and expiry)"
	case http.StatusForbidden:
		return "access denied (PAT lacks the required Work Items (Read) scope)"
	case http.StatusNotFound:
		return "resource not found"
	case http.StatusTooManyRequests:
		return "rate limited by Azure DevOps"
	}
	return http.StatusText(status)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "...(truncated)"
}

func (c *Client) logf(level, msg string, args ...any) {
	if c.logger == nil {
		return
	}
	switch level {
	case "debug":
		c.logger.Debug(msg, args...)
	case "warn":
		c.logger.Warn(msg, args...)
	default:
		c.logger.Info(msg, args...)
	}
}
