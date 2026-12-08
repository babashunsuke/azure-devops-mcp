package azuredevops_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/babashunsuke/azure-devops-mcp/internal/azuredevops"
	"github.com/babashunsuke/azure-devops-mcp/internal/model"
)

func TestGetWorkItemSingle(t *testing.T) {
	m := NewMockServer(t)
	m.AddItem(&MockItem{ID: 101, Type: "Bug", Title: "Login fails", State: "Active", Fields: map[string]any{
		"System.Description":                       "<p>Login <b>fails</b></p>",
		"Microsoft.VSTS.Common.Priority":           float64(2),
		"Microsoft.VSTS.Common.Severity":           "2 - High",
		"System.AssignedTo":                        map[string]any{"displayName": "Jamal", "uniqueName": "jamal@example.com"},
		"System.AreaPath":                          "Fabrikam\\Area",
		"System.IterationPath":                     "Fabrikam\\Iteration 1",
		"System.Tags":                              "login; bug",
		"Custom.FieldName":                         "custom-value",
		"Microsoft.VSTS.TCM.ReproSteps":            "<ol><li>Open app</li><li>Click login</li></ol>",
		"Microsoft.VSTS.Common.AcceptanceCriteria": "<p>Login works</p>",
	}})
	c := m.Client(t)
	wi, err := c.GetWorkItem(context.Background(), 101, azuredevops.GetWorkItemOptions{})
	if err != nil {
		t.Fatalf("GetWorkItem: %v", err)
	}
	if wi.ID != 101 || wi.Type != "Bug" || wi.Title != "Login fails" {
		t.Fatalf("unexpected item: %+v", wi)
	}
	if got := wi.StringField(model.FieldDescription); got != "<p>Login <b>fails</b></p>" {
		t.Fatalf("description changed: %q", got)
	}
	if wi.IntField(model.FieldPriority) != 2 {
		t.Fatalf("priority = %d", wi.IntField(model.FieldPriority))
	}
	if id := wi.IdentityField(model.FieldAssignedTo); id == nil || id.DisplayName != "Jamal" {
		t.Fatalf("assigned to = %+v", id)
	}
	if _, ok := wi.Fields["Custom.FieldName"]; !ok {
		t.Fatal("custom field lost")
	}
	if !strings.Contains(wi.WebURL, "/_workitems/edit/101") {
		t.Fatalf("web url = %q", wi.WebURL)
	}
}

func TestGetWorkItemNotFound(t *testing.T) {
	m := NewMockServer(t)
	c := m.Client(t)
	_, err := c.GetWorkItem(context.Background(), 999, azuredevops.GetWorkItemOptions{})
	if err == nil {
		t.Fatal("expected error")
	}
	if !azuredevops.IsNotFound(err) {
		t.Fatalf("expected 404, got %v", err)
	}
	var apiErr *azuredevops.APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != 404 {
		t.Fatalf("unexpected error type: %v", err)
	}
}

func TestGetWorkItemForbidden(t *testing.T) {
	m := NewMockServer(t)
	m.Failures["/workItems/101"] = []int{403}
	c := m.Client(t)
	_, err := c.GetWorkItem(context.Background(), 101, azuredevops.GetWorkItemOptions{})
	if err == nil || !azuredevops.IsForbidden(err) {
		t.Fatalf("expected 403, got %v", err)
	}
}

func TestGetWorkItemsBatchAndFallback(t *testing.T) {
	m := NewMockServer(t)
	for _, id := range []int{1, 2, 3} {
		m.AddItem(&MockItem{ID: id, Type: "Task", Title: "task"})
	}
	c := m.Client(t)
	items, failed, err := c.GetWorkItems(context.Background(), []int{1, 2, 3, 4}, "", azuredevops.ExpandAll)
	if err != nil {
		t.Fatalf("batch: %v", err)
	}
	if len(items) != 3 {
		t.Fatalf("got %d items", len(items))
	}
	if _, ok := failed[4]; !ok {
		t.Fatal("missing item 4 should be reported as failed")
	}
	if n := m.CountRequests("workitemsbatch"); n != 1 {
		t.Fatalf("batch calls = %d", n)
	}

	// When the batch endpoint is broken, individual fetches are used.
	m2 := NewMockServer(t)
	m2.BatchFails = true
	m2.AddItem(&MockItem{ID: 7, Type: "Task", Title: "t"})
	m2.AddItem(&MockItem{ID: 8, Type: "Bug", Title: "b"})
	c2 := m2.Client(t)
	items, _, err = c2.GetWorkItems(context.Background(), []int{7, 8}, "", azuredevops.ExpandAll)
	if err != nil {
		t.Fatalf("fallback: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("fallback items = %d", len(items))
	}
}

func TestRetryOn429AndServerError(t *testing.T) {
	m := NewMockServer(t)
	m.AddItem(&MockItem{ID: 5, Type: "Bug", Title: "b"})
	m.Failures["/workItems/5"] = []int{http.StatusTooManyRequests, http.StatusInternalServerError}
	c := m.Client(t)
	wi, err := c.GetWorkItem(context.Background(), 5, azuredevops.GetWorkItemOptions{})
	if err != nil {
		t.Fatalf("expected success after retries: %v", err)
	}
	if wi.ID != 5 {
		t.Fatalf("id = %d", wi.ID)
	}
	if n := m.CountRequests("/workItems/5"); n != 3 {
		t.Fatalf("attempts = %d", n)
	}
}

func TestRetryExhaustedReturnsRateLimit(t *testing.T) {
	m := NewMockServer(t)
	m.Failures["/workItems/6"] = []int{429, 429, 429}
	c := m.Client(t)
	_, err := c.GetWorkItem(context.Background(), 6, azuredevops.GetWorkItemOptions{})
	if err == nil || !azuredevops.IsRateLimited(err) {
		t.Fatalf("expected 429, got %v", err)
	}
}

func TestTimeout(t *testing.T) {
	m := NewMockServer(t)
	m.AddItem(&MockItem{ID: 9, Type: "Bug", Title: "slow"})
	m.Delay = 200 * time.Millisecond
	c := m.Client(t, func(o *azuredevops.ClientOptions) {
		o.RequestTimeout = 30 * time.Millisecond
		o.MaxRetries = 0
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := c.GetWorkItem(ctx, 9, azuredevops.GetWorkItemOptions{})
	if err == nil {
		t.Fatal("expected timeout error")
	}
	if !strings.Contains(err.Error(), "timeout") && !strings.Contains(err.Error(), "deadline") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestContextCancellation(t *testing.T) {
	m := NewMockServer(t)
	m.AddItem(&MockItem{ID: 10, Type: "Bug", Title: "x"})
	m.Delay = 100 * time.Millisecond
	c := m.Client(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := c.GetWorkItem(ctx, 10, azuredevops.GetWorkItemOptions{})
	if err == nil {
		t.Fatal("expected cancellation error")
	}
}

func TestCredentialsNeverLeak(t *testing.T) {
	m := NewMockServer(t)
	m.AddItem(&MockItem{ID: 11, Type: "Bug", Title: "x"})
	// The mock rejects everything: the error must not contain the PAT.
	m.RequireAuth = "Basic bogus"
	c := m.Client(t)
	_, err := c.GetWorkItem(context.Background(), 11, azuredevops.GetWorkItemOptions{})
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), "dummy-pat-token") {
		t.Fatalf("PAT leaked in error: %v", err)
	}
	if strings.Contains(err.Error(), "Basic ") {
		t.Fatalf("credentials leaked in error: %v", err)
	}
}

func TestProjectAllowList(t *testing.T) {
	m := NewMockServer(t)
	c := m.Client(t, func(o *azuredevops.ClientOptions) {
		o.AllowedProjects = []string{"ProjectA"}
	})
	if _, err := c.ResolveProject("ProjectA"); err != nil {
		t.Fatalf("allowed project rejected: %v", err)
	}
	if _, err := c.ResolveProject("ProjectB"); err == nil {
		t.Fatal("disallowed project accepted")
	}
	if _, err := c.ResolveProject("../evil"); err == nil {
		t.Fatal("path traversal project accepted")
	}
}

func TestClientRequiresHTTPS(t *testing.T) {
	_, err := azuredevops.NewClient(azuredevops.ClientOptions{
		Organization: "org",
		BaseURL:      "http://example.com",
		Auth:         stubAuth{},
	})
	if err == nil {
		t.Fatal("plain http to a remote host must be rejected")
	}
}

type stubAuth struct{}

func (stubAuth) Name() string { return "stub" }
func (stubAuth) Apply(_ context.Context, r *http.Request) error {
	r.Header.Set("Authorization", "Basic stub")
	return nil
}
func (stubAuth) Redacted() string { return "stub:****" }

func TestAttachmentDownloadTextAndBinary(t *testing.T) {
	m := NewMockServer(t)
	m.AddItem(&MockItem{ID: 20, Type: "Bug", Title: "att"})
	m.Attach(20, "11111111-1111-1111-1111-111111111111", "log.txt", []byte("line1\nline2\n"))
	m.Attach(20, "22222222-2222-2222-2222-222222222222", "image.png", []byte{0x89, 0x50, 0x4e, 0x47, 0x00, 0x01})
	c := m.Client(t)

	atts, err := c.ListAttachments(context.Background(), 20, "")
	if err != nil {
		t.Fatalf("ListAttachments: %v", err)
	}
	if len(atts) != 2 {
		t.Fatalf("attachments = %d", len(atts))
	}
	for _, a := range atts {
		if a.Size != int64(len([]byte(a.Name))) && a.Size == 0 {
			t.Fatalf("attachment size missing: %+v", a)
		}
	}

	text, err := c.DownloadAttachment(context.Background(), "", "11111111-1111-1111-1111-111111111111", "log.txt", 1<<20)
	if err != nil {
		t.Fatalf("download text: %v", err)
	}
	if !text.IsText || text.Content != "line1\nline2\n" {
		t.Fatalf("unexpected text attachment: %+v", text)
	}

	bin, err := c.DownloadAttachment(context.Background(), "", "22222222-2222-2222-2222-222222222222", "image.png", 1<<20)
	if err != nil {
		t.Fatalf("download binary: %v", err)
	}
	if bin.IsText || bin.Content != "" {
		t.Fatalf("binary content must not be returned: %+v", bin)
	}
}

func TestAttachmentSizeLimit(t *testing.T) {
	m := NewMockServer(t)
	m.AddItem(&MockItem{ID: 21, Type: "Bug", Title: "att"})
	big := make([]byte, 4096)
	for i := range big {
		big[i] = 'a'
	}
	m.Attach(21, "33333333-3333-3333-3333-333333333333", "big.txt", big)
	c := m.Client(t)
	_, err := c.DownloadAttachment(context.Background(), "", "33333333-3333-3333-3333-333333333333", "big.txt", 1024)
	if err == nil {
		t.Fatal("expected size limit error")
	}
	if !errors.Is(err, azuredevops.ErrAttachmentTooLarge) {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestAttachmentInvalidID(t *testing.T) {
	m := NewMockServer(t)
	c := m.Client(t)
	if _, err := c.DownloadAttachment(context.Background(), "", "../../etc/passwd", "x.txt", 100); err == nil {
		t.Fatal("path traversal attachment id accepted")
	}
	if _, err := c.DownloadAttachment(context.Background(), "", "", "x.txt", 100); err == nil {
		t.Fatal("empty attachment id accepted")
	}
}

func TestSanitizeFileName(t *testing.T) {
	cases := map[string]string{
		"../../etc/passwd":      "passwd",
		`..\..\windows\cmd.exe`: "cmd.exe",
		"normal.txt":            "normal.txt",
		"":                      "attachment",
	}
	for in, want := range cases {
		if got := azuredevops.SanitizeFileName(in); got != want {
			t.Errorf("SanitizeFileName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestExternalRelationNeverFetched(t *testing.T) {
	m := NewMockServer(t)
	m.AddItem(&MockItem{ID: 30, Type: "Bug", Title: "x"})
	m.Hyperlink(30, "http://169.254.169.254/latest/meta-data/")
	c := m.Client(t)
	wi, err := c.GetWorkItem(context.Background(), 30, azuredevops.GetWorkItemOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var external []string
	for _, r := range wi.Relations {
		if r.TargetKind == "hyperlink" {
			external = append(external, r.URL)
		}
	}
	if len(external) != 1 {
		t.Fatalf("hyperlink not preserved: %+v", wi.Relations)
	}
	// The client must never issue a request to the external host.
	for _, req := range m.Requests {
		if strings.Contains(req, "169.254.169.254") {
			t.Fatal("external URL was requested")
		}
	}
}

// TestResolveProjectKeepsConfiguredSpelling guards against lower-casing the
// project name: Azure DevOps request paths are case sensitive.
func TestResolveProjectKeepsConfiguredSpelling(t *testing.T) {
	m := NewMockServer(t)
	c := m.Client(t, func(o *azuredevops.ClientOptions) {
		o.DefaultProject = ""
		o.AllowedProjects = []string{"Payments", "Billing"}
	})
	// A single allowed project is used when none is given, with its spelling.
	single := m.Client(t, func(o *azuredevops.ClientOptions) {
		o.DefaultProject = ""
		o.AllowedProjects = []string{"Payments"}
	})
	if got, err := single.ResolveProject(""); err != nil || got != "Payments" {
		t.Fatalf("single allowed project = %q, %v", got, err)
	}
	if got, err := c.ResolveProject("PAYMENTS"); err != nil || got != "Payments" {
		t.Fatalf("case normalisation = %q, %v", got, err)
	}
	if got, err := c.ResolveProject("billing"); err != nil || got != "Billing" {
		t.Fatalf("case normalisation = %q, %v", got, err)
	}
	if _, err := c.ResolveProject(""); err == nil {
		t.Fatal("ambiguous default project must require an explicit choice")
	}
	if _, err := c.ResolveProject("Other"); err == nil {
		t.Fatal("project outside the allow-list accepted")
	}
}

// TestRedirectPolicyRejectsCrossHost ensures credentials are never forwarded to
// another host by a redirect.
func TestRedirectPolicyRejectsCrossHost(t *testing.T) {
	// The target server records whether it is ever reached.
	reached := make(chan string, 1)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached <- r.Host
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()

	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/stolen", http.StatusFound)
	}))
	defer origin.Close()

	client := azuredevops.NewHTTPClient(5 * time.Second)
	req, _ := http.NewRequest(http.MethodGet, origin.URL+"/start", nil)
	req.SetBasicAuth("", "secret-pat")
	_, err := client.Do(req)
	if err == nil {
		t.Fatal("expected the cross-host redirect to be refused")
	}
	if !strings.Contains(err.Error(), "cross-host redirect") {
		t.Fatalf("unexpected error: %v", err)
	}
	select {
	case host := <-reached:
		t.Fatalf("redirect target was contacted: %s", host)
	default:
	}
}

// TestRedirectLimit stops redirect loops.
func TestRedirectLimit(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, srv.URL+"/loop", http.StatusFound)
	}))
	defer srv.Close()
	client := azuredevops.NewHTTPClient(5 * time.Second)
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/loop", nil)
	if _, err := client.Do(req); err == nil {
		t.Fatal("redirect loop was not stopped")
	}
}

// TestRetryAfterHeaderIsHonoured checks that a 429 with Retry-After is retried
// and the delay is bounded by RetryMaxDelay.
func TestRetryAfterHeaderIsHonoured(t *testing.T) {
	m := NewMockServer(t)
	m.AddItem(&MockItem{ID: 77, Type: "Bug", Title: "rl"})
	m.Failures["/workItems/77"] = []int{http.StatusTooManyRequests}
	c := m.Client(t, func(o *azuredevops.ClientOptions) {
		o.RetryMaxDelay = 50 * time.Millisecond
	})
	start := time.Now()
	if _, err := c.GetWorkItem(context.Background(), 77, azuredevops.GetWorkItemOptions{}); err != nil {
		t.Fatalf("expected success after Retry-After: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("retry delay not bounded: %v", elapsed)
	}
}

// TestUnhandledStatusIsNotRetried keeps 4xx (other than 429) from being retried.
func TestUnhandledStatusIsNotRetried(t *testing.T) {
	m := NewMockServer(t)
	m.Failures["/workItems/78"] = []int{http.StatusBadRequest, http.StatusBadRequest}
	c := m.Client(t)
	if _, err := c.GetWorkItem(context.Background(), 78, azuredevops.GetWorkItemOptions{}); err == nil {
		t.Fatal("expected an error")
	}
	if n := m.CountRequests("/workItems/78"); n != 1 {
		t.Fatalf("400 was retried %d times", n-1)
	}
}

// TestErrorDoesNotLeakAuthHeader checks the redaction helper on transport
// errors that mention the Authorization header.
func TestErrorDoesNotLeakAuthHeader(t *testing.T) {
	c, err := azuredevops.NewClient(azuredevops.ClientOptions{
		Organization: "org",
		BaseURL:      "https://127.0.0.1:1",
		Auth:         stubAuth{},
		MaxRetries:   0,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.GetWorkItem(context.Background(), 1, azuredevops.GetWorkItemOptions{})
	if err == nil {
		t.Fatal("expected a connection error")
	}
	if strings.Contains(err.Error(), "Basic stub") {
		t.Fatalf("credentials leaked: %v", err)
	}
}
