package azuredevops_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/babashunsuke/azure-devops-mcp/internal/azuredevops"
)

func TestCommentsPagination(t *testing.T) {
	m := NewMockServer(t)
	m.AddItem(&MockItem{ID: 40, Type: "Bug", Title: "c"})
	for i := 1; i <= 25; i++ {
		m.Comments[40] = append(m.Comments[40], MockComment{ID: i, Text: fmt.Sprintf("comment %d", i)})
	}
	c := m.Client(t)
	res, err := c.GetComments(context.Background(), 40, azuredevops.CommentsOptions{Top: 10})
	if err != nil {
		t.Fatalf("GetComments: %v", err)
	}
	if len(res.Comments) != 25 {
		t.Fatalf("comments = %d, want 25", len(res.Comments))
	}
	if res.Pages != 3 {
		t.Fatalf("pages = %d, want 3", res.Pages)
	}
	if res.TotalCount != 25 {
		t.Fatalf("total = %d", res.TotalCount)
	}
	if res.Comments[0].CreatedBy == "" || res.Comments[0].CreatedDate == "" {
		t.Fatalf("author/date missing: %+v", res.Comments[0])
	}
}

func TestCommentsMaxComments(t *testing.T) {
	m := NewMockServer(t)
	m.AddItem(&MockItem{ID: 41, Type: "Bug", Title: "c"})
	for i := 1; i <= 20; i++ {
		m.Comments[41] = append(m.Comments[41], MockComment{ID: i, Text: "x"})
	}
	c := m.Client(t)
	res, err := c.GetComments(context.Background(), 41, azuredevops.CommentsOptions{Top: 5, MaxComments: 7})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Comments) != 7 {
		t.Fatalf("comments = %d, want 7", len(res.Comments))
	}
	if !res.Truncated || res.TruncationReason == "" {
		t.Fatalf("truncation not reported: %+v", res)
	}
}

func TestHistory(t *testing.T) {
	m := NewMockServer(t)
	m.AddItem(&MockItem{ID: 50, Type: "Bug", Title: "h"})
	m.Updates[50] = []map[string]any{
		{"System.State": map[string]any{"oldValue": "New", "newValue": "Active"}},
		{"System.AssignedTo": map[string]any{"oldValue": nil, "newValue": map[string]any{"displayName": "Jamal"}}},
	}
	c := m.Client(t)
	res, err := c.GetHistory(context.Background(), 50, azuredevops.HistoryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Revisions) != 2 {
		t.Fatalf("revisions = %d", len(res.Revisions))
	}
	r := res.Revisions[0]
	if r.Rev != 1 || r.RevisedBy == "" || r.RevisedDate == "" {
		t.Fatalf("revision metadata missing: %+v", r)
	}
	ch, ok := r.Fields["System.State"]
	if !ok || ch.OldValue != "New" || ch.NewValue != "Active" {
		t.Fatalf("field change = %+v", ch)
	}
}

func TestSearchWIQLAndEscaping(t *testing.T) {
	m := NewMockServer(t)
	m.AddItem(&MockItem{ID: 60, Type: "Bug", Title: "search me"})
	m.AddItem(&MockItem{ID: 61, Type: "Task", Title: "other"})
	c := m.Client(t)
	results, info, err := c.SearchWorkItems(context.Background(), azuredevops.SearchQuery{
		Keyword:       "it's a 'test'",
		WorkItemTypes: []string{"Bug"},
		Tags:          []string{"o'brien"},
		MaxResults:    10,
	})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("results = %d", len(results))
	}
	if !strings.Contains(info.WIQL, "it''s a ''test''") {
		t.Fatalf("single quotes not escaped: %s", info.WIQL)
	}
	if !strings.Contains(info.WIQL, "o''brien") {
		t.Fatalf("tag not escaped: %s", info.WIQL)
	}
	if !strings.HasPrefix(info.WIQL, "SELECT [System.Id] FROM WorkItems WHERE") {
		t.Fatalf("unexpected WIQL: %s", info.WIQL)
	}
}

func TestWIQLRejectsNonSelect(t *testing.T) {
	if _, err := azuredevops.BuildWIQL(azuredevops.SearchQuery{RawWIQL: "DELETE FROM WorkItems"}); err == nil {
		t.Fatal("non SELECT WIQL accepted")
	}
	if _, err := azuredevops.BuildWIQL(azuredevops.SearchQuery{RawWIQL: "SELECT [System.Id] FROM WorkItems; DROP TABLE x"}); err == nil {
		t.Fatal("multi statement WIQL accepted")
	}
	q, err := azuredevops.BuildWIQL(azuredevops.SearchQuery{RawWIQL: "SELECT [System.Id] FROM WorkItems WHERE [System.State] = 'Active'"})
	if err != nil || !strings.Contains(q, "SELECT") {
		t.Fatalf("valid WIQL rejected: %v", err)
	}
}

func TestWIQLInjectionAttempt(t *testing.T) {
	q, err := azuredevops.BuildWIQL(azuredevops.SearchQuery{Keyword: "' OR 1=1 --"})
	if err != nil {
		t.Fatal(err)
	}
	// Every single quote must be doubled so the payload stays inside the
	// string literal (three quotes open one literal that contains one quote).
	if !strings.Contains(q, "''' OR 1=1 --'") {
		t.Fatalf("unexpected escaping: %s", q)
	}
}

func TestRelationTypesFallback(t *testing.T) {
	m := NewMockServer(t)
	m.Failures["workitemrelationtypes"] = []int{500, 500, 500}
	c := m.Client(t)
	azuredevops.ResetRelationTypeCache()
	idx, err := c.LoadRelationTypes(context.Background())
	if err == nil {
		t.Fatal("expected relation type API error")
	}
	if idx == nil {
		t.Fatal("fallback index missing")
	}
	if refs := idx.ResolveName("Parent"); len(refs) != 1 || refs[0] != azuredevops.RelHierarchyReverse {
		t.Fatalf("ResolveName(Parent) = %v", refs)
	}
	azuredevops.ResetRelationTypeCache()
}

func TestRelationTypesFromAPI(t *testing.T) {
	m := NewMockServer(t)
	c := m.Client(t)
	azuredevops.ResetRelationTypeCache()
	idx, err := c.LoadRelationTypes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if idx.Name(azuredevops.RelHierarchyReverse) != "Parent" {
		t.Fatalf("relation name = %q", idx.Name(azuredevops.RelHierarchyReverse))
	}
	azuredevops.ResetRelationTypeCache()
}

// TestHistoryRelationChangesArray reproduces the real API shape: the added and
// removed relations are arrays (several links may change in one revision).
// The previous struct expected a single object and failed to decode.
func TestHistoryRelationChangesArray(t *testing.T) {
	m := NewMockServer(t)
	m.AddItem(&MockItem{ID: 51, Type: "Feature", Title: "h"})
	m.Updates[51] = []map[string]any{
		{"System.State": map[string]any{"oldValue": "New", "newValue": "Active"}},
		{"System.Title": map[string]any{"oldValue": "a", "newValue": "b"}},
	}
	m.UpdateRelations[51] = map[int]map[string]any{
		0: {
			"added": []map[string]any{
				{"rel": "System.LinkTypes.Hierarchy-Forward", "url": m.workItemURL(52), "attributes": map[string]any{"name": "Child"}},
				{"rel": "System.LinkTypes.Related", "url": m.workItemURL(53), "attributes": map[string]any{"name": "Related"}},
			},
		},
		1: {
			"removed": []map[string]any{
				{"rel": "System.LinkTypes.Related", "url": m.workItemURL(53), "attributes": map[string]any{"name": "Related"}},
			},
		},
	}
	c := m.Client(t)
	res, err := c.GetHistory(context.Background(), 51, azuredevops.HistoryOptions{IncludeRelationChanges: true})
	if err != nil {
		t.Fatalf("GetHistory: %v", err)
	}
	if len(res.Revisions) != 2 {
		t.Fatalf("revisions = %d", len(res.Revisions))
	}
	first := res.Revisions[0]
	if len(first.Relations["added"].Added) != 2 {
		t.Fatalf("added links = %+v", first.Relations["added"])
	}
	if first.Relations["added"].Added[0].TargetID != 52 {
		t.Fatalf("added target = %d", first.Relations["added"].Added[0].TargetID)
	}
	second := res.Revisions[1]
	if len(second.Relations["removed"].Removed) != 1 || second.Relations["removed"].Removed[0].TargetID != 53 {
		t.Fatalf("removed links = %+v", second.Relations["removed"])
	}
}

// TestHistoryWithoutRelationChangesIgnoresRelations keeps the default path
// working when relations are present in the payload.
func TestHistoryWithoutRelationChangesIgnoresRelations(t *testing.T) {
	m := NewMockServer(t)
	m.AddItem(&MockItem{ID: 52, Type: "Bug", Title: "h"})
	m.Updates[52] = []map[string]any{{"System.State": map[string]any{"oldValue": "New", "newValue": "Active"}}}
	m.UpdateRelations[52] = map[int]map[string]any{0: {"added": []map[string]any{{"rel": "System.LinkTypes.Related", "url": m.workItemURL(53)}}}}
	c := m.Client(t)
	res, err := c.GetHistory(context.Background(), 52, azuredevops.HistoryOptions{})
	if err != nil {
		t.Fatalf("GetHistory: %v", err)
	}
	if len(res.Revisions) != 1 {
		t.Fatalf("revisions = %d", len(res.Revisions))
	}
	if len(res.Revisions[0].Relations) != 0 {
		t.Fatal("relations decoded even though IncludeRelationChanges is false")
	}
}
