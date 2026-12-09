package mcp_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/babashunsuke/azure-devops-mcp/internal/auth"
	"github.com/babashunsuke/azure-devops-mcp/internal/azuredevops"
	"github.com/babashunsuke/azure-devops-mcp/internal/mcp"
	"github.com/babashunsuke/azure-devops-mcp/internal/pat"
)

// mockADO is a minimal Azure DevOps API used by the MCP tests.
type mockADO struct {
	Srv   *httptest.Server
	items map[int]map[string]any
	rels  map[int][]map[string]any
	// mu guards requests and failPath (collection runs concurrently).
	mu       sync.Mutex
	requests []string
	// failPath makes matching request paths fail with 500.
	failPath map[string]bool
}

func newMockADO(t *testing.T) *mockADO {
	m := &mockADO{items: map[int]map[string]any{}, rels: map[int][]map[string]any{}}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		lp := strings.ToLower(p)
		m.mu.Lock()
		m.requests = append(m.requests, lp)
		fail := false
		for frag := range m.failPath {
			if strings.Contains(lp, frag) {
				fail = true
			}
		}
		m.mu.Unlock()
		if fail {
			http.Error(w, `{"message":"injected failure"}`, http.StatusInternalServerError)
			return
		}
		switch {
		case strings.HasSuffix(lp, "workitemrelationtypes"):
			writeJSON(w, map[string]any{"count": 0, "value": []any{}})
		case strings.HasSuffix(lp, "workitemsbatch"):
			var body struct {
				IDs []int `json:"ids"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			var vals []map[string]any
			for _, id := range body.IDs {
				if _, ok := m.items[id]; ok {
					vals = append(vals, m.itemJSON(id))
				}
			}
			writeJSON(w, map[string]any{"count": len(vals), "value": vals})
		case strings.HasSuffix(lp, "/comments"):
			writeJSON(w, map[string]any{"totalCount": 1, "count": 1, "comments": []map[string]any{{
				"workItemId": 1, "commentId": 1, "text": "<p>a <b>comment</b></p>",
				"createdBy":   map[string]any{"displayName": "Jamal"},
				"createdDate": "2024-01-01T00:00:00Z",
			}}})
		case strings.HasSuffix(lp, "/updates"):
			writeJSON(w, map[string]any{"count": 1, "value": []map[string]any{{
				"id": 1, "rev": 1, "revisedBy": map[string]any{"displayName": "Jamal"},
				"revisedDate": "2024-01-01T00:00:00Z",
				"fields":      map[string]any{"System.State": map[string]any{"oldValue": "New", "newValue": "Active"}},
			}}})
		case strings.HasSuffix(lp, "/wiql"):
			var ids []map[string]any
			for id := range m.items {
				ids = append(ids, map[string]any{"id": id, "url": fmt.Sprintf("%s/_apis/wit/workItems/%d", m.Srv.URL, id)})
			}
			writeJSON(w, map[string]any{"queryType": "flat", "workItems": ids})
		case strings.Contains(lp, "/attachments/"):
			w.Header().Set("Content-Type", "text/plain")
			_, _ = io.WriteString(w, "attachment body\n")
		case strings.Contains(lp, "/workitems/"):
			var id int
			fmt.Sscanf(p[strings.LastIndex(p, "/")+1:], "%d", &id)
			if _, ok := m.items[id]; !ok {
				http.Error(w, `{"message":"not found"}`, http.StatusNotFound)
				return
			}
			writeJSON(w, m.itemJSON(id))
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	})
	m.Srv = httptest.NewServer(mux)
	t.Cleanup(m.Srv.Close)
	return m
}

func (m *mockADO) itemJSON(id int) map[string]any {
	rels := m.rels[id]
	if rels == nil {
		rels = []map[string]any{}
	}
	return map[string]any{"id": id, "rev": 2, "fields": m.items[id], "relations": rels}
}

func (m *mockADO) add(id int, typ, title string) {
	m.items[id] = map[string]any{
		"System.Id": id, "System.WorkItemType": typ, "System.Title": title,
		"System.State": "Active", "System.Description": "<p>desc of <b>" + title + "</b></p>",
	}
}

// link adds a work item link. Azure DevOps stores both directions of a link,
// so the mock returns the forward relation on `from` and the reverse relation
// on `to`.
func (m *mockADO) link(from, to int, rel string) {
	m.rels[from] = append(m.rels[from], map[string]any{
		"rel": rel,
		"url": fmt.Sprintf("%s/fabrikam/Proj/_apis/wit/workItems/%d", m.Srv.URL, to),
	})
	reverse := rel
	switch {
	case strings.HasSuffix(rel, "-Forward"):
		reverse = strings.TrimSuffix(rel, "-Forward") + "-Reverse"
	case strings.HasSuffix(rel, "-Reverse"):
		reverse = strings.TrimSuffix(rel, "-Reverse") + "-Forward"
	}
	m.rels[to] = append(m.rels[to], map[string]any{
		"rel": reverse,
		"url": fmt.Sprintf("%s/fabrikam/Proj/_apis/wit/workItems/%d", m.Srv.URL, from),
	})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func newService(t *testing.T, ado *mockADO) *mcp.Service {
	t.Helper()
	// Each test uses its own mock server. The relation type cache is keyed by
	// organization only, so it is cleared for every new service.
	azuredevops.ResetRelationTypeCache()
	pat, err := auth.NewPATProvider("dummy-pat-token-1234567890")
	if err != nil {
		t.Fatal(err)
	}
	c, err := azuredevops.NewClient(azuredevops.ClientOptions{
		Organization:   "fabrikam",
		DefaultProject: "Proj",
		BaseURL:        ado.Srv.URL,
		Auth:           pat,
		MaxRetries:     1,
		RetryBaseDelay: time.Millisecond,
		RetryMaxDelay:  time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	return &mcp.Service{
		Client:             c,
		MaxDepth:           3,
		MaxItems:           50,
		MaxOutputChars:     100000,
		MaxAttachmentBytes: 1 << 20,
		MaxConcurrency:     4,
		ToolTimeout:        30 * time.Second,
		Now:                func() time.Time { return time.Date(2024, 5, 1, 12, 0, 0, 0, time.UTC) },
	}
}

// TestMain keeps the relation type cache from leaking between tests.
func TestMain(m *testing.M) {
	azuredevops.ResetRelationTypeCache()
	code := m.Run()
	azuredevops.ResetRelationTypeCache()
	os.Exit(code)
}

func silentLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// connectInMemory wires an MCP client to the server over the in-memory
// transport (the same protocol path as stdio).
func connectInMemory(t *testing.T, srv *mcp.Server) *sdk.ClientSession {
	t.Helper()
	ctx := context.Background()
	t1, t2 := sdk.NewInMemoryTransports()
	go func() { _ = srv.MCP.Run(ctx, t1) }()
	client := sdk.NewClient(&sdk.Implementation{Name: "test-client", Version: "0"}, nil)
	cs, err := client.Connect(ctx, t2, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func TestToolsList(t *testing.T) {
	ado := newMockADO(t)
	srv := mcp.NewServer(newService(t, ado), silentLogger())
	cs := connectInMemory(t, srv)
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	want := []string{
		"get_pat_status",
		"get_work_item", "get_related_work_items", "get_work_item_tree",
		"get_work_item_comments", "get_work_item_history", "get_work_item_attachments",
		"search_work_items", "export_work_item_context",
	}
	got := map[string]bool{}
	for _, tool := range res.Tools {
		got[tool.Name] = true
		if tool.InputSchema == nil {
			t.Errorf("tool %s has no input schema", tool.Name)
		}
		if tool.Annotations == nil || tool.Annotations.ReadOnlyHint == false {
			t.Errorf("tool %s is not marked read-only", tool.Name)
		}
	}
	for _, w := range want {
		if !got[w] {
			t.Errorf("tool %s missing", w)
		}
	}
	if len(res.Tools) != len(want) {
		t.Errorf("tools = %d, want %d", len(res.Tools), len(want))
	}
}

func TestPATStatusDoesNotExposeCredentials(t *testing.T) {
	ado := newMockADO(t)
	svc := newService(t, ado)
	path := filepath.Join(t.TempDir(), "metadata.json")
	data := `{"registered_at":"2024-04-01T00:00:00Z","expires_at":"2024-05-03T00:00:00Z","pat":"SENSITIVE"}`
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	svc.PATMetadataFile = path
	cs := connectInMemory(t, mcp.NewServer(svc, silentLogger()))
	res := callTool(t, cs, "get_pat_status", map[string]any{})
	b, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError || strings.Contains(string(b), "SENSITIVE") || !strings.Contains(string(b), "expiring") {
		t.Fatalf("unexpected status: %s", b)
	}
	if err := os.WriteFile(path, []byte(`SENSITIVE invalid metadata`), 0600); err != nil {
		t.Fatal(err)
	}
	res = callTool(t, cs, "get_pat_status", map[string]any{})
	b, _ = json.Marshal(res)
	if !res.IsError || strings.Contains(string(b), "SENSITIVE") {
		t.Fatalf("invalid metadata leaked or accepted: %s", b)
	}
}

func TestPATStatusComparesDiskGenerationWithLoadedCredential(t *testing.T) {
	ado := newMockADO(t)
	svc := newService(t, ado)
	loaded := strings.Repeat("a", 32)
	runtime, err := pat.NewRuntime(loaded, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	svc.PATRuntime = runtime
	path := filepath.Join(t.TempDir(), "metadata.json")
	svc.PATMetadataFile = path
	cs := connectInMemory(t, mcp.NewServer(svc, silentLogger()))
	for _, generation := range []string{loaded, strings.Repeat("b", 32)} {
		metadata := pat.Metadata{SchemaVersion: 2, Generation: generation, RegisteredAt: svc.Now().Add(-time.Hour), ExpiresAt: svc.Now().Add(time.Hour)}
		b, _ := json.Marshal(metadata)
		if err = os.WriteFile(path, b, 0644); err != nil {
			t.Fatal(err)
		}
		res := callTool(t, cs, "get_pat_status", map[string]any{})
		b, err = json.Marshal(res.StructuredContent)
		if err != nil {
			t.Fatal(err)
		}
		var status pat.Status
		if json.Unmarshal(b, &status) != nil || res.IsError {
			t.Fatalf("invalid PAT status: %s", b)
		}
		if status.LoadedGeneration != loaded || status.GenerationMatches == nil || *status.GenerationMatches != (generation == loaded) || status.RemoteVerifiedAt != nil {
			t.Fatalf("incorrect loaded status: %s", b)
		}
	}
}

func callTool(t *testing.T, cs *sdk.ClientSession, name string, args map[string]any) *sdk.CallToolResult {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &sdk.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("CallTool(%s): %v", name, err)
	}
	return res
}

func textOf(res *sdk.CallToolResult) string {
	var sb strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*sdk.TextContent); ok {
			sb.WriteString(tc.Text)
		}
	}
	return sb.String()
}

func TestToolsCallGetWorkItem(t *testing.T) {
	ado := newMockADO(t)
	ado.add(1, "Bug", "Login fails")
	srv := mcp.NewServer(newService(t, ado), silentLogger())
	cs := connectInMemory(t, srv)

	res := callTool(t, cs, "get_work_item", map[string]any{"id": 1})
	if res.IsError {
		t.Fatalf("tool error: %s", textOf(res))
	}
	text := textOf(res)
	for _, want := range []string{"Bug #1: Login fails", "desc of **Login fails**", "Active"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in output:\n%s", want, text)
		}
	}
}

func TestToolsCallJSONFormat(t *testing.T) {
	ado := newMockADO(t)
	ado.add(1, "Bug", "x")
	srv := mcp.NewServer(newService(t, ado), silentLogger())
	cs := connectInMemory(t, srv)
	res := callTool(t, cs, "get_work_item", map[string]any{"id": 1, "output_format": "json"})
	if res.IsError {
		t.Fatalf("tool error: %s", textOf(res))
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(textOf(res)), &payload); err != nil {
		t.Fatalf("json output: %v", err)
	}
	if payload["work_item"] == nil {
		t.Fatal("work_item missing from JSON output")
	}
	if res.StructuredContent == nil {
		t.Fatal("structured content missing")
	}
}

func TestToolsCallRelated(t *testing.T) {
	ado := newMockADO(t)
	ado.add(1, "Task", "task")
	ado.add(2, "Bug", "bug")
	ado.add(3, "Test Case", "test")
	ado.link(1, 2, "System.LinkTypes.Related")
	ado.link(2, 3, "Microsoft.VSTS.Common.TestedBy-Forward")
	srv := mcp.NewServer(newService(t, ado), silentLogger())
	cs := connectInMemory(t, srv)
	res := callTool(t, cs, "get_related_work_items", map[string]any{"id": 1, "max_depth": 3})
	if res.IsError {
		t.Fatalf("tool error: %s", textOf(res))
	}
	text := textOf(res)
	for _, want := range []string{"Bug #2", "Test Case #3", "Work items retrieved: 3", "Relationships", "Task: 1", "Bug: 1"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
}

func TestToolsCallExport(t *testing.T) {
	ado := newMockADO(t)
	ado.add(1, "User Story", "story")
	ado.add(2, "Task", "task")
	ado.link(1, 2, "System.LinkTypes.Hierarchy-Forward")
	srv := mcp.NewServer(newService(t, ado), silentLogger())
	cs := connectInMemory(t, srv)
	res := callTool(t, cs, "export_work_item_context", map[string]any{
		"id": 1, "max_depth": 2, "include_children": true, "include_comments": true,
	})
	if res.IsError {
		t.Fatalf("tool error: %s", textOf(res))
	}
	text := textOf(res)
	for _, want := range []string{
		"Azure DevOps work item context", "Root work item", "Related work items",
		"Relationships", "Comments", "Retrieval summary", "Retrieved at: 2024-05-01T12:00:00Z",
		"Source URL:", "Work items retrieved: 2",
		"User Story: 1", "Task: 1",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
}

func TestToolsCallTree(t *testing.T) {
	ado := newMockADO(t)
	ado.add(1, "Feature", "feature")
	ado.add(2, "User Story", "story")
	ado.add(3, "Task", "task")
	ado.link(1, 2, "System.LinkTypes.Hierarchy-Forward")
	ado.link(2, 3, "System.LinkTypes.Hierarchy-Forward")
	srv := mcp.NewServer(newService(t, ado), silentLogger())
	cs := connectInMemory(t, srv)
	res := callTool(t, cs, "get_work_item_tree", map[string]any{"id": 2, "direction": "both", "max_depth": 3})
	if res.IsError {
		t.Fatalf("tool error: %s", textOf(res))
	}
	text := textOf(res)
	// #1 is the parent of the starting item and is printed as an ancestor;
	// #2 is the root and #3 its child.
	for _, want := range []string{"- #1 [Feature] feature (Active)", "- #2 [User Story] story (Active)", "  - #3 [Task] task (Active)"} {
		if !strings.Contains(text, want) {
			t.Fatalf("tree missing %q:\n%s", want, text)
		}
	}
}

func TestToolsCallCommentsHistoryAttachmentsSearch(t *testing.T) {
	ado := newMockADO(t)
	ado.add(1, "Bug", "x")
	srv := mcp.NewServer(newService(t, ado), silentLogger())
	cs := connectInMemory(t, srv)

	if res := callTool(t, cs, "get_work_item_comments", map[string]any{"id": 1}); res.IsError {
		t.Fatalf("comments error: %s", textOf(res))
	} else if !strings.Contains(textOf(res), "a **comment**") {
		t.Fatalf("comment not converted: %s", textOf(res))
	}
	if res := callTool(t, cs, "get_work_item_history", map[string]any{"id": 1}); res.IsError {
		t.Fatalf("history error: %s", textOf(res))
	} else if !strings.Contains(textOf(res), "System.State") {
		t.Fatalf("history field missing: %s", textOf(res))
	}
	if res := callTool(t, cs, "get_work_item_attachments", map[string]any{"id": 1}); res.IsError {
		t.Fatalf("attachments error: %s", textOf(res))
	}
	if res := callTool(t, cs, "search_work_items", map[string]any{"keyword": "x"}); res.IsError {
		t.Fatalf("search error: %s", textOf(res))
	} else if !strings.Contains(textOf(res), "WIQL:") {
		t.Fatalf("search output missing WIQL: %s", textOf(res))
	}
}

func TestToolsCallErrors(t *testing.T) {
	ado := newMockADO(t)
	srv := mcp.NewServer(newService(t, ado), silentLogger())
	cs := connectInMemory(t, srv)

	// Missing work item -> tool error (not a protocol error).
	res := callTool(t, cs, "get_work_item", map[string]any{"id": 999})
	if !res.IsError {
		t.Fatal("expected tool error for missing item")
	}
	if !strings.Contains(textOf(res), "not found") {
		t.Fatalf("unexpected error text: %s", textOf(res))
	}
	// Invalid id.
	res = callTool(t, cs, "get_work_item", map[string]any{"id": 0})
	if !res.IsError {
		t.Fatal("expected tool error for invalid id")
	}
	// Invalid arguments type.
	res = callTool(t, cs, "get_work_item", map[string]any{"id": "abc"})
	if !res.IsError {
		t.Fatal("expected tool error for invalid argument type")
	}
}

func TestStreamableHTTPAuth(t *testing.T) {
	ado := newMockADO(t)
	ado.add(1, "Bug", "x")
	srv := mcp.NewServer(newService(t, ado), silentLogger())
	ac, err := auth.NewStaticBearerAccessControl("0123456789abcdef-token")
	if err != nil {
		t.Fatal(err)
	}
	handler, err := srv.NewHTTPHandler(mcp.HTTPOptions{Endpoint: "/mcp", AccessControl: ac, Logger: silentLogger()})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(handler)
	defer ts.Close()

	initBody := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"c","version":"1"}}}`
	// No token -> 401.
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/mcp", strings.NewReader(initBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status without token = %d, want 401", resp.StatusCode)
	}
	// Wrong token -> 401.
	req2, _ := http.NewRequest(http.MethodPost, ts.URL+"/mcp", strings.NewReader(initBody))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("Accept", "application/json, text/event-stream")
	req2.Header.Set("Authorization", "Bearer wrong-token-1234567890")
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status with wrong token = %d, want 401", resp2.StatusCode)
	}
	// Health endpoint needs no auth.
	hresp, err := http.Get(ts.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	hresp.Body.Close()
	if hresp.StatusCode != http.StatusOK {
		t.Fatalf("healthz = %d", hresp.StatusCode)
	}
}

func TestStreamableHTTPOriginValidation(t *testing.T) {
	ado := newMockADO(t)
	srv := mcp.NewServer(newService(t, ado), silentLogger())
	handler, err := srv.NewHTTPHandler(mcp.HTTPOptions{
		Endpoint:       "/mcp",
		AccessControl:  auth.AllowAllAccessControl{},
		AllowedOrigins: []string{"https://claude.ai"},
		Logger:         silentLogger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(handler)
	defer ts.Close()
	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"c","version":"1"}}}`
	for origin, want := range map[string]int{
		"https://evil.example": http.StatusForbidden,
		"https://claude.ai":    0, // not 403
	} {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/mcp", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Origin", origin)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if want != 0 && resp.StatusCode != want {
			t.Errorf("origin %s status = %d, want %d", origin, resp.StatusCode, want)
		}
		if want == 0 && resp.StatusCode == http.StatusForbidden {
			t.Errorf("allowed origin was rejected")
		}
	}
}

func TestStreamableHTTPClientSession(t *testing.T) {
	ado := newMockADO(t)
	ado.add(1, "Bug", "over http")
	srv := mcp.NewServer(newService(t, ado), silentLogger())
	ac, _ := auth.NewStaticBearerAccessControl("0123456789abcdef-token")
	handler, err := srv.NewHTTPHandler(mcp.HTTPOptions{Endpoint: "/mcp", AccessControl: ac, Logger: silentLogger()})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(handler)
	defer ts.Close()

	client := sdk.NewClient(&sdk.Implementation{Name: "http-test", Version: "0"}, nil)
	transport := &sdk.StreamableClientTransport{
		Endpoint: ts.URL + "/mcp",
		HTTPClient: &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
			r = r.Clone(r.Context())
			r.Header.Set("Authorization", "Bearer 0123456789abcdef-token")
			return http.DefaultTransport.RoundTrip(r)
		})},
		DisableStandaloneSSE: true,
	}
	cs, err := client.Connect(context.Background(), transport, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer cs.Close()
	res, err := cs.CallTool(context.Background(), &sdk.CallToolParams{Name: "get_work_item", Arguments: map[string]any{"id": 1}})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if res.IsError || !strings.Contains(textOf(res), "over http") {
		t.Fatalf("unexpected result: %s", textOf(res))
	}
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestVersionOverride guards that the build version reaches the MCP server
// info and /healthz (they previously reported a hard coded constant).
func TestVersionOverride(t *testing.T) {
	ado := newMockADO(t)
	// main.go calls SetVersion before building the server, because the SDK
	// snapshots the implementation during NewServer.
	mcp.SetVersion("v9.9.9-test")
	defer mcp.SetVersion("")
	srv := mcp.NewServer(newService(t, ado), silentLogger())

	handler, err := srv.NewHTTPHandler(mcp.HTTPOptions{
		Endpoint:      "/mcp",
		AccessControl: auth.AllowAllAccessControl{},
		Logger:        silentLogger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(handler)
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "v9.9.9-test") {
		t.Fatalf("healthz does not report the build version: %s", body)
	}

	client := sdk.NewClient(&sdk.Implementation{Name: "v", Version: "0"}, nil)
	cs, err := client.Connect(context.Background(), &sdk.StreamableClientTransport{
		Endpoint:             ts.URL + "/mcp",
		DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	if got := cs.InitializeResult().ServerInfo.Version; got != "v9.9.9-test" {
		t.Fatalf("server info version = %q", got)
	}
}

// TestGetWorkItemJSONFetchesOnce guards against fetching the work item twice
// when JSON output is requested (one fetch must serve both formats).
func TestGetWorkItemJSONFetchesOnce(t *testing.T) {
	ado := newMockADO(t)
	ado.add(1, "Bug", "once")
	srv := mcp.NewServer(newService(t, ado), silentLogger())
	cs := connectInMemory(t, srv)
	res := callTool(t, cs, "get_work_item", map[string]any{"id": 1, "output_format": "json"})
	if res.IsError {
		t.Fatalf("tool error: %s", textOf(res))
	}
	// The mock counts requests by path; the root item is fetched once.
	ado.mu.Lock()
	requests := append([]string{}, ado.requests...)
	ado.mu.Unlock()
	itemCalls := 0
	for _, r := range requests {
		if strings.Contains(strings.ToLower(r), "/_apis/wit/workitems/1") {
			itemCalls++
		}
	}
	if itemCalls != 1 {
		t.Fatalf("work item fetched %d times, want 1 (requests: %v)", itemCalls, requests)
	}
}

// TestExplorationCommentHistoryFailuresMerged checks that a work item that
// fails in more than one collection keeps every reason.
func TestExplorationCommentHistoryFailuresMerged(t *testing.T) {
	ado := newMockADO(t)
	ado.add(1, "Bug", "root")
	ado.add(2, "Task", "child")
	ado.link(1, 2, "System.LinkTypes.Hierarchy-Forward")
	// Both comment and history endpoints fail for item 2.
	ado.failPath = map[string]bool{"/workitems/2/comments": true, "/workitems/2/updates": true}
	srv := mcp.NewServer(newService(t, ado), silentLogger())
	cs := connectInMemory(t, srv)
	res := callTool(t, cs, "export_work_item_context", map[string]any{
		"id": 1, "max_depth": 2, "include_children": true,
		"include_comments": true, "include_history": true, "output_format": "json",
	})
	if res.IsError {
		t.Fatalf("tool error: %s", textOf(res))
	}
	var payload struct {
		Failed  map[string]string `json:"failed"`
		Partial bool              `json:"partial"`
	}
	if err := json.Unmarshal([]byte(textOf(res)), &payload); err != nil {
		t.Fatalf("json: %v", err)
	}
	if !payload.Partial {
		t.Fatal("partial must be true when items fail")
	}
	reason := payload.Failed["2"]
	if !strings.Contains(reason, "comments") || !strings.Contains(reason, "history") {
		t.Fatalf("failure reasons were not merged: %q", reason)
	}
}

// TestExplorationCancelled checks that a cancelled context stops collection and
// is reported rather than silently returning incomplete data.
func TestExplorationCancelled(t *testing.T) {
	ado := newMockADO(t)
	for i := 1; i <= 5; i++ {
		ado.add(i, "Bug", "b")
	}
	svc := newService(t, ado)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, err := svc.ExportContext(ctx, mcp.ExportWorkItemContextInput{ID: 1, MaxDepth: 1, IncludeComments: true})
	if err == nil {
		t.Fatal("expected an error for a cancelled context")
	}
}

// TestExplorationConcurrentCollection exercises comment/history collection for
// several work items; run with -race to verify the map writes are safe.
func TestExplorationConcurrentCollection(t *testing.T) {
	ado := newMockADO(t)
	ado.add(1, "Epic", "root")
	for i := 2; i <= 9; i++ {
		ado.add(i, "Bug", "child")
		ado.link(1, i, "System.LinkTypes.Hierarchy-Forward")
	}
	svc := newService(t, ado)
	svc.MaxConcurrency = 4
	out, _, err := svc.ExportContext(context.Background(), mcp.ExportWorkItemContextInput{
		ID: 1, MaxDepth: 2, IncludeComments: true, IncludeHistory: true, OutputFormat: "json",
	})
	if err != nil {
		t.Fatal(err)
	}
	export := out.(*mcp.ExportOutput)
	if len(export.Comments) != 9 {
		t.Fatalf("comments collected for %d items, want 9", len(export.Comments))
	}
	if len(export.History) != 9 {
		t.Fatalf("history collected for %d items, want 9", len(export.History))
	}
}

// TestExportOmittedFlagsUseDefaultSet guards the documented contract: omitting
// the include_* flags must traverse the default link set rather than nothing.
func TestExportOmittedFlagsUseDefaultSet(t *testing.T) {
	ado := newMockADO(t)
	ado.add(1, "Epic", "root")
	ado.add(2, "Feature", "child")
	ado.link(1, 2, "System.LinkTypes.Hierarchy-Forward")
	srv := mcp.NewServer(newService(t, ado), silentLogger())
	cs := connectInMemory(t, srv)
	res := callTool(t, cs, "export_work_item_context", map[string]any{
		"id": 1, "max_depth": 2, "output_format": "json",
	})
	if res.IsError {
		t.Fatalf("tool error: %s", textOf(res))
	}
	var payload struct {
		Total int `json:"total_count"`
	}
	if err := json.Unmarshal([]byte(textOf(res)), &payload); err != nil {
		t.Fatalf("json: %v", err)
	}
	if payload.Total != 2 {
		t.Fatalf("omitted flags traversed %d items, want 2 (default link set)", payload.Total)
	}
}

// TestExportExplicitFalseDisablesGroup verifies that an explicit false still
// removes a link group.
func TestExportExplicitFalseDisablesGroup(t *testing.T) {
	ado := newMockADO(t)
	ado.add(1, "Epic", "root")
	ado.add(2, "Feature", "child")
	ado.link(1, 2, "System.LinkTypes.Hierarchy-Forward")
	srv := mcp.NewServer(newService(t, ado), silentLogger())
	cs := connectInMemory(t, srv)
	res := callTool(t, cs, "export_work_item_context", map[string]any{
		"id": 1, "max_depth": 2, "include_children": false, "output_format": "json",
	})
	if res.IsError {
		t.Fatalf("tool error: %s", textOf(res))
	}
	var payload struct {
		Total int `json:"total_count"`
	}
	if err := json.Unmarshal([]byte(textOf(res)), &payload); err != nil {
		t.Fatalf("json: %v", err)
	}
	if payload.Total != 1 {
		t.Fatalf("include_children=false traversed %d items, want 1", payload.Total)
	}
}

// TestRelatedAndTreeHonourOutputCap ensures every exploration tool applies
// MAX_OUTPUT_CHARS (previously only export_work_item_context did).
func TestRelatedAndTreeHonourOutputCap(t *testing.T) {
	ado := newMockADO(t)
	ado.add(1, "Epic", "root title that is long enough to matter")
	for i := 2; i <= 8; i++ {
		ado.add(i, "Bug", "child title that is long enough to matter")
		ado.link(1, i, "System.LinkTypes.Hierarchy-Forward")
	}
	svc := newService(t, ado)
	svc.MaxOutputChars = 400
	srv := mcp.NewServer(svc, silentLogger())
	cs := connectInMemory(t, srv)

	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{"get_related_work_items", map[string]any{"id": 1, "max_depth": 2}},
		{"get_work_item_tree", map[string]any{"id": 1, "max_depth": 2, "direction": "children"}},
	} {
		res := callTool(t, cs, tc.tool, tc.args)
		if res.IsError {
			t.Fatalf("%s: tool error: %s", tc.tool, textOf(res))
		}
		text := textOf(res)
		if len(text) > svc.MaxOutputChars+400 {
			t.Fatalf("%s: output is %d chars, cap is %d", tc.tool, len(text), svc.MaxOutputChars)
		}
		if !strings.Contains(text, "Output truncated") {
			t.Fatalf("%s: truncation note missing:\n%s", tc.tool, text)
		}
	}
}

// TestRelatedIncludesCommentsInMarkdown checks that the collected comments are
// rendered (the render config previously dropped them).
func TestRelatedIncludesCommentsInMarkdown(t *testing.T) {
	ado := newMockADO(t)
	ado.add(1, "Bug", "root")
	srv := mcp.NewServer(newService(t, ado), silentLogger())
	cs := connectInMemory(t, srv)
	res := callTool(t, cs, "get_related_work_items", map[string]any{
		"id": 1, "max_depth": 1, "include_comments": true,
	})
	if res.IsError {
		t.Fatalf("tool error: %s", textOf(res))
	}
	if !strings.Contains(textOf(res), "## Comments") {
		t.Fatalf("comments missing from markdown output:\n%s", textOf(res))
	}
}
