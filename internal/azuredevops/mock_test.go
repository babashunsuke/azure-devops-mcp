package azuredevops_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/babashunsuke/azure-devops-mcp/internal/auth"
	"github.com/babashunsuke/azure-devops-mcp/internal/azuredevops"
)

// MockServer is a configurable fake of the Azure DevOps REST API.
type MockServer struct {
	t   *testing.T
	Srv *httptest.Server

	mu sync.Mutex
	// Items keyed by id.
	Items map[int]*MockItem
	// Comments keyed by work item id.
	Comments map[int][]MockComment
	// Updates keyed by work item id. Each entry is the "fields" map of one
	// revision.
	Updates map[int][]map[string]any
	// UpdateRelations keyed by work item id and revision index; each entry is
	// the "relations" map of that revision. The real API returns the added and
	// removed relations as arrays, so the mock does the same.
	UpdateRelations map[int]map[int]map[string]any
	// Attachments keyed by attachment id.
	Attachments map[string]MockAttachment
	// Requests records every request (method + path).
	Requests []string
	// Handler overrides the default behaviour when non-nil.
	Handler func(w http.ResponseWriter, r *http.Request) bool
	// Failures maps a path substring to a list of status codes returned in
	// order before falling back to normal handling.
	Failures map[string][]int
	// FailuresSeen counts failures served per key.
	FailuresSeen map[string]int
	// Delay is applied to every request.
	Delay time.Duration
	// BatchFails forces the batch endpoint to fail with 500.
	BatchFails bool
	// RequireAuth rejects requests without the expected Basic header.
	RequireAuth string
}

// MockItem is a work item returned by the mock.
type MockItem struct {
	ID        int
	Type      string
	Title     string
	State     string
	Fields    map[string]any
	Relations []map[string]any
}

// MockComment is a comment returned by the mock.
type MockComment struct {
	ID   int
	Text string
}

// MockAttachment is an attachment stored by the mock.
type MockAttachment struct {
	Name    string
	Content []byte
	Size    int64
}

// NewMockServer starts a mock API server.
func NewMockServer(t *testing.T) *MockServer {
	t.Helper()
	m := &MockServer{
		t:               t,
		Items:           map[int]*MockItem{},
		Comments:        map[int][]MockComment{},
		Updates:         map[int][]map[string]any{},
		UpdateRelations: map[int]map[int]map[string]any{},
		Attachments:     map[string]MockAttachment{},
		Failures:        map[string][]int{},
		FailuresSeen:    map[string]int{},
	}
	m.Srv = httptest.NewServer(http.HandlerFunc(m.serve))
	t.Cleanup(m.Srv.Close)
	return m
}

// AddItem registers a work item.
func (m *MockServer) AddItem(it *MockItem) {
	if it.Fields == nil {
		it.Fields = map[string]any{}
	}
	if it.State == "" {
		it.State = "Active"
	}
	it.Fields["System.Id"] = it.ID
	it.Fields["System.WorkItemType"] = it.Type
	it.Fields["System.Title"] = it.Title
	it.Fields["System.State"] = it.State
	m.Items[it.ID] = it
}

// Link adds a relation from one item to another.
func (m *MockServer) Link(from int, rel string, to int) {
	it := m.Items[from]
	it.Relations = append(it.Relations, map[string]any{
		"rel": rel,
		"url": m.workItemURL(to),
		"attributes": map[string]any{
			"name": relName(rel),
		},
	})
}

// Attach adds an AttachedFile relation.
func (m *MockServer) Attach(itemID int, attID, name string, content []byte) {
	m.Attachments[attID] = MockAttachment{Name: name, Content: content, Size: int64(len(content))}
	it := m.Items[itemID]
	it.Relations = append(it.Relations, map[string]any{
		"rel": "AttachedFile",
		"url": fmt.Sprintf("%s/fabrikam/_apis/wit/attachments/%s?fileName=%s", m.Srv.URL, attID, name),
		"attributes": map[string]any{
			"name":         name,
			"comment":      "attached for review",
			"resourceSize": float64(len(content)),
		},
	})
}

// Hyperlink adds a Hyperlink relation (must never be traversed).
func (m *MockServer) Hyperlink(itemID int, target string) {
	it := m.Items[itemID]
	it.Relations = append(it.Relations, map[string]any{
		"rel":        "Hyperlink",
		"url":        target,
		"attributes": map[string]any{"name": "external"},
	})
}

func (m *MockServer) workItemURL(id int) string {
	return fmt.Sprintf("%s/fabrikam/Fabrikam-Fiber-Git/_apis/wit/workItems/%d", m.Srv.URL, id)
}

func relName(rel string) string {
	switch rel {
	case "System.LinkTypes.Hierarchy-Forward":
		return "Child"
	case "System.LinkTypes.Hierarchy-Reverse":
		return "Parent"
	case "System.LinkTypes.Related":
		return "Related"
	case "System.LinkTypes.Dependency-Forward":
		return "Successor"
	case "System.LinkTypes.Dependency-Reverse":
		return "Predecessor"
	case "Microsoft.VSTS.Common.TestedBy-Forward":
		return "Tested By"
	case "Microsoft.VSTS.Common.TestedBy-Reverse":
		return "Tests"
	}
	return rel
}

// Client builds a client pointing at the mock.
func (m *MockServer) Client(t *testing.T, opts ...func(*azuredevops.ClientOptions)) *azuredevops.Client {
	t.Helper()
	pat, err := auth.NewPATProvider("dummy-pat-token-1234567890")
	if err != nil {
		t.Fatal(err)
	}
	co := azuredevops.ClientOptions{
		Organization:   "fabrikam",
		DefaultProject: "Fabrikam-Fiber-Git",
		BaseURL:        m.Srv.URL,
		Auth:           pat,
		MaxRetries:     2,
		RetryBaseDelay: time.Millisecond,
		RetryMaxDelay:  5 * time.Millisecond,
	}
	for _, o := range opts {
		o(&co)
	}
	c, err := azuredevops.NewClient(co)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (m *MockServer) serve(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	m.Requests = append(m.Requests, r.Method+" "+r.URL.Path)
	delay := m.Delay
	handler := m.Handler
	batchFails := m.BatchFails
	requireAuth := m.RequireAuth
	m.mu.Unlock()

	if delay > 0 {
		time.Sleep(delay)
	}
	if requireAuth != "" && r.Header.Get("Authorization") != requireAuth {
		http.Error(w, `{"message":"unauthorized"}`, http.StatusUnauthorized)
		return
	}
	if handler != nil && handler(w, r) {
		return
	}
	// Failure injection: match on path suffix.
	m.mu.Lock()
	for key, codes := range m.Failures {
		if strings.Contains(r.URL.Path, key) {
			idx := m.FailuresSeen[key]
			if idx < len(codes) {
				m.FailuresSeen[key]++
				code := codes[idx]
				m.mu.Unlock()
				if code == http.StatusTooManyRequests {
					w.Header().Set("Retry-After", "0")
				}
				w.WriteHeader(code)
				_, _ = w.Write([]byte(`{"message":"injected failure"}`))
				return
			}
		}
	}
	m.mu.Unlock()

	path := r.URL.Path
	switch {
	case strings.HasSuffix(path, "/_apis/wit/workitemrelationtypes"):
		m.writeJSON(w, map[string]any{"count": 2, "value": []map[string]any{
			{"referenceName": "System.LinkTypes.Hierarchy-Forward", "name": "Child", "attributes": map[string]any{"usage": "WorkItemLink", "forwardName": "Child"}},
			{"referenceName": "System.LinkTypes.Hierarchy-Reverse", "name": "Parent", "attributes": map[string]any{"usage": "WorkItemLinkReverse", "forwardName": "Parent"}},
		}})
		return
	case strings.HasSuffix(path, "/_apis/wit/workitemsbatch"):
		if batchFails {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"message":"batch broken"}`))
			return
		}
		var body struct {
			IDs    []int  `json:"ids"`
			Expand string `json:"$expand"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		var values []map[string]any
		m.mu.Lock()
		for _, id := range body.IDs {
			if it, ok := m.Items[id]; ok {
				values = append(values, m.itemJSON(it))
			}
		}
		m.mu.Unlock()
		if values == nil {
			values = []map[string]any{}
		}
		m.writeJSON(w, map[string]any{"count": len(values), "value": values})
		return
	case strings.Contains(path, "/comments/"):
		parts := strings.Split(path, "/")
		cid, _ := strconv.Atoi(parts[len(parts)-1])
		m.mu.Lock()
		var out map[string]any
		for _, c := range m.Comments[atoiSafe(parts[len(parts)-3])] {
			if c.ID == cid {
				out = m.commentJSON(atoiSafe(parts[len(parts)-3]), c)
			}
		}
		m.mu.Unlock()
		if out == nil {
			http.Error(w, `{"message":"not found"}`, http.StatusNotFound)
			return
		}
		m.writeJSON(w, out)
		return
	case strings.HasSuffix(path, "/comments"):
		parts := strings.Split(path, "/")
		id := atoiSafe(parts[len(parts)-2])
		top := 100
		if v := r.URL.Query().Get("$top"); v != "" {
			top, _ = strconv.Atoi(v)
		}
		token := r.URL.Query().Get("continuationToken")
		start := 0
		if token != "" {
			start, _ = strconv.Atoi(token)
		}
		m.mu.Lock()
		all := m.Comments[id]
		m.mu.Unlock()
		end := start + top
		if end > len(all) {
			end = len(all)
		}
		var page []map[string]any
		if start < len(all) {
			for _, c := range all[start:end] {
				page = append(page, m.commentJSON(id, c))
			}
		}
		resp := map[string]any{"totalCount": len(all), "count": len(page), "comments": page}
		if end < len(all) {
			resp["continuationToken"] = strconv.Itoa(end)
		}
		m.writeJSON(w, resp)
		return
	case strings.HasSuffix(path, "/updates"):
		parts := strings.Split(path, "/")
		id := atoiSafe(parts[len(parts)-2])
		m.mu.Lock()
		ups := m.Updates[id]
		m.mu.Unlock()
		var values []map[string]any
		for i, u := range ups {
			entry := map[string]any{
				"id":          i + 1,
				"workItemId":  id,
				"rev":         i + 1,
				"revisedBy":   map[string]any{"displayName": "Jamal Hartnett", "uniqueName": "jamal@example.com"},
				"revisedDate": "2024-01-0" + strconv.Itoa(i+1) + "T10:00:00Z",
				"fields":      u,
				"url":         fmt.Sprintf("%s/_apis/wit/workItems/%d/updates/%d", m.Srv.URL, id, i+1),
			}
			if rels, ok := m.UpdateRelations[id][i]; ok {
				entry["relations"] = rels
			}
			values = append(values, entry)
		}
		if values == nil {
			values = []map[string]any{}
		}
		m.writeJSON(w, map[string]any{"count": len(values), "value": values})
		return
	case strings.HasSuffix(path, "/revisions"):
		parts := strings.Split(path, "/")
		id := atoiSafe(parts[len(parts)-2])
		m.mu.Lock()
		it, ok := m.Items[id]
		m.mu.Unlock()
		if !ok {
			http.Error(w, `{"message":"not found"}`, http.StatusNotFound)
			return
		}
		m.writeJSON(w, map[string]any{"count": 1, "value": []map[string]any{{"id": id, "rev": 1, "fields": it.Fields}}})
		return
	case strings.HasSuffix(path, "/_apis/wit/wiql"):
		var body struct {
			Query string `json:"query"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		var wis []map[string]any
		m.mu.Lock()
		for _, it := range m.Items {
			wis = append(wis, map[string]any{"id": it.ID, "url": m.workItemURL(it.ID)})
		}
		m.mu.Unlock()
		m.writeJSON(w, map[string]any{"queryType": "flat", "queryResultType": "workItem", "workItems": wis})
		return
	case strings.Contains(path, "/_apis/wit/attachments/"):
		id := path[strings.LastIndex(path, "/")+1:]
		m.mu.Lock()
		att, ok := m.Attachments[id]
		m.mu.Unlock()
		if !ok {
			http.Error(w, `{"message":"not found"}`, http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.FormatInt(int64(len(att.Content)), 10))
		_, _ = w.Write(att.Content)
		return
	case strings.Contains(path, "/_apis/wit/workItems/"):
		id := atoiSafe(path[strings.LastIndex(path, "/")+1:])
		m.mu.Lock()
		it, ok := m.Items[id]
		var payload map[string]any
		if ok {
			payload = m.itemJSON(it)
		}
		m.mu.Unlock()
		if !ok {
			http.Error(w, `{"message":"work item not found"}`, http.StatusNotFound)
			return
		}
		m.writeJSON(w, payload)
		return
	}
	http.Error(w, `{"message":"unhandled mock path"}`, http.StatusNotFound)
}

func (m *MockServer) itemJSON(it *MockItem) map[string]any {
	rels := it.Relations
	if rels == nil {
		rels = []map[string]any{}
	}
	return map[string]any{
		"id":        it.ID,
		"rev":       3,
		"fields":    it.Fields,
		"relations": rels,
		"_links":    map[string]any{},
		"url":       m.workItemURL(it.ID),
	}
}

func (m *MockServer) commentJSON(workItemID int, c MockComment) map[string]any {
	return map[string]any{
		"workItemId":   workItemID,
		"commentId":    c.ID,
		"version":      1,
		"text":         c.Text,
		"createdBy":    map[string]any{"displayName": "Jamal Hartnett", "uniqueName": "jamal@example.com"},
		"createdDate":  "2024-01-01T00:00:00Z",
		"modifiedBy":   map[string]any{"displayName": "Jamal Hartnett", "uniqueName": "jamal@example.com"},
		"modifiedDate": "2024-01-02T00:00:00Z",
		"isDeleted":    false,
		"url":          fmt.Sprintf("%s/_apis/wit/workItems/%d/comments/%d", m.Srv.URL, workItemID, c.ID),
	}
}

func (m *MockServer) writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// CountRequests counts requests matching substr.
func (m *MockServer) CountRequests(substr string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, r := range m.Requests {
		if strings.Contains(r, substr) {
			n++
		}
	}
	return n
}

func atoiSafe(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}
