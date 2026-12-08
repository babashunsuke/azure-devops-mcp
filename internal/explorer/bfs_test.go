package explorer_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/babashunsuke/azure-devops-mcp/internal/azuredevops"
	"github.com/babashunsuke/azure-devops-mcp/internal/explorer"
	"github.com/babashunsuke/azure-devops-mcp/internal/model"
)

// fakeSource is an in-memory WorkItemSource.
type fakeSource struct {
	mu       sync.Mutex
	items    map[int]*model.WorkItem
	fail     map[int]error
	batches  [][]int
	relErr   error
	relIndex *azuredevops.RelationTypeIndex
}

func newFake() *fakeSource {
	return &fakeSource{
		items:    map[int]*model.WorkItem{},
		fail:     map[int]error{},
		relIndex: azuredevops.NewRelationTypeIndex(azuredevops.FallbackRelationTypes),
	}
}

func (f *fakeSource) add(id int, typ, title string) *model.WorkItem {
	wi := &model.WorkItem{ID: id, Type: typ, Title: title, State: "Active", Fields: map[string]any{
		model.FieldID: id, model.FieldWorkItemType: typ, model.FieldTitle: title, model.FieldState: "Active",
	}}
	f.items[id] = wi
	return wi
}

func (f *fakeSource) link(from int, rel string, to int) {
	wi := f.items[from]
	wi.Relations = append(wi.Relations, model.Relation{
		Rel: rel, URL: fmt.Sprintf("https://dev.azure.com/org/proj/_apis/wit/workItems/%d", to),
		TargetID: to, TargetKind: "workitem",
	})
}

func (f *fakeSource) GetWorkItems(_ context.Context, ids []int, _ string, _ azuredevops.WorkItemExpand) (map[int]*model.WorkItem, map[int]error, error) {
	f.mu.Lock()
	f.batches = append(f.batches, append([]int{}, ids...))
	f.mu.Unlock()
	out := map[int]*model.WorkItem{}
	failed := map[int]error{}
	for _, id := range ids {
		if err, ok := f.fail[id]; ok {
			failed[id] = err
			continue
		}
		wi, ok := f.items[id]
		if !ok {
			failed[id] = fmt.Errorf("work item %d not found", id)
			continue
		}
		out[id] = wi
	}
	return out, failed, nil
}

func (f *fakeSource) LoadRelationTypes(context.Context) (*azuredevops.RelationTypeIndex, error) {
	return f.relIndex, f.relErr
}

func (f *fakeSource) WebURL(_ string, id int) string {
	return fmt.Sprintf("https://dev.azure.com/org/proj/_workitems/edit/%d", id)
}

func (f *fakeSource) Organization() string { return "org" }

func TestExploreTaskToBugRelated(t *testing.T) {
	f := newFake()
	f.add(1, "Task", "task")
	f.add(2, "Bug", "bug")
	f.link(1, azuredevops.RelRelated, 2)
	res, err := explorer.Explore(context.Background(), f, explorer.Options{ID: 1, MaxDepth: 1, MaxItems: 10})
	if err != nil {
		t.Fatal(err)
	}
	if res.Fetched != 2 {
		t.Fatalf("fetched = %d", res.Fetched)
	}
	if len(res.Graph.Edges) != 1 || res.Graph.Edges[0].To != 2 {
		t.Fatalf("edges = %+v", res.Graph.Edges)
	}
	counts := res.Graph.CountByType()
	if counts["Task"] != 1 || counts["Bug"] != 1 {
		t.Fatalf("counts = %v", counts)
	}
}

func TestExploreMixedTypes(t *testing.T) {
	f := newFake()
	f.add(1, "Epic", "epic")
	f.add(2, "Feature", "feature")
	f.add(3, "User Story", "story")
	f.add(4, "Task", "task")
	f.add(5, "Bug", "bug")
	f.link(1, azuredevops.RelHierarchyForward, 2)
	f.link(2, azuredevops.RelHierarchyForward, 3)
	f.link(3, azuredevops.RelHierarchyForward, 4)
	f.link(4, azuredevops.RelRelated, 5)
	res, err := explorer.Explore(context.Background(), f, explorer.Options{ID: 1, MaxDepth: 4, MaxItems: 50})
	if err != nil {
		t.Fatal(err)
	}
	if res.Fetched != 5 {
		t.Fatalf("fetched = %d, want 5", res.Fetched)
	}
	if got := res.Graph.CountByType(); len(got) != 5 {
		t.Fatalf("counts = %v", got)
	}
}

func TestExploreParentDirection(t *testing.T) {
	f := newFake()
	f.add(1, "Bug", "bug")
	f.add(2, "User Story", "story")
	f.add(3, "Task", "sibling")
	f.link(1, azuredevops.RelHierarchyReverse, 2)
	// Story has another child: it must not be followed in the parents direction.
	f.link(2, azuredevops.RelHierarchyForward, 3)
	res, err := explorer.Explore(context.Background(), f, explorer.Options{ID: 1, MaxDepth: 3, MaxItems: 10, Direction: explorer.DirectionParents})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := res.Graph.Nodes[3]; ok {
		t.Fatal("sibling task reached through the parent; direction control failed")
	}
	if _, ok := res.Graph.Nodes[2]; !ok {
		t.Fatal("parent not fetched")
	}
}

func TestExploreDepthLimit(t *testing.T) {
	f := newFake()
	for i := 1; i <= 5; i++ {
		f.add(i, "Task", fmt.Sprintf("t%d", i))
		if i > 1 {
			f.link(i-1, azuredevops.RelRelated, i)
		}
	}
	res, err := explorer.Explore(context.Background(), f, explorer.Options{ID: 1, MaxDepth: 2, MaxItems: 100})
	if err != nil {
		t.Fatal(err)
	}
	if res.Fetched != 3 {
		t.Fatalf("fetched = %d, want 3 (depth 0,1,2)", res.Fetched)
	}
	if len(res.Graph.DepthLimited) != 1 || res.Graph.DepthLimited[0] != 3 {
		t.Fatalf("depth limited = %v", res.Graph.DepthLimited)
	}
}

func TestExploreItemLimit(t *testing.T) {
	f := newFake()
	f.add(1, "Task", "root")
	for i := 2; i <= 10; i++ {
		f.add(i, "Bug", "b")
		f.link(1, azuredevops.RelRelated, i)
	}
	res, err := explorer.Explore(context.Background(), f, explorer.Options{ID: 1, MaxDepth: 2, MaxItems: 4})
	if err != nil {
		t.Fatal(err)
	}
	if res.Fetched != 4 {
		t.Fatalf("fetched = %d, want 4", res.Fetched)
	}
	if len(res.Graph.ItemLimited) != 6 {
		t.Fatalf("item limited = %v", res.Graph.ItemLimited)
	}
}

func TestExploreCycle(t *testing.T) {
	f := newFake()
	f.add(1, "Task", "a")
	f.add(2, "Task", "b")
	f.add(3, "Task", "c")
	f.link(1, azuredevops.RelRelated, 2)
	f.link(2, azuredevops.RelRelated, 3)
	f.link(3, azuredevops.RelRelated, 1)
	res, err := explorer.Explore(context.Background(), f, explorer.Options{ID: 1, MaxDepth: 10, MaxItems: 100})
	if err != nil {
		t.Fatal(err)
	}
	if res.Fetched != 3 {
		t.Fatalf("cycle caused refetch: fetched=%d", res.Fetched)
	}
	if len(res.Graph.Cycles) != 1 {
		t.Fatalf("cycles = %v", res.Graph.Cycles)
	}
	// The closing link is still recorded.
	found := false
	for _, e := range res.Graph.Edges {
		if e.From == 3 && e.To == 1 {
			found = true
		}
	}
	if !found {
		t.Fatal("link closing the cycle was dropped")
	}
	// Every id must be fetched exactly once.
	seen := map[int]int{}
	for _, b := range f.batches {
		for _, id := range b {
			seen[id]++
		}
	}
	for id, n := range seen {
		if n > 1 {
			t.Fatalf("work item %d fetched %d times", id, n)
		}
	}
}

func TestExploreDuplicateLinks(t *testing.T) {
	f := newFake()
	f.add(1, "Task", "a")
	f.add(2, "Bug", "b")
	f.link(1, azuredevops.RelRelated, 2)
	f.link(1, azuredevops.RelTestedByForward, 2)
	res, err := explorer.Explore(context.Background(), f, explorer.Options{ID: 1, MaxDepth: 1, MaxItems: 10})
	if err != nil {
		t.Fatal(err)
	}
	if res.Fetched != 2 {
		t.Fatalf("duplicate link caused extra fetch: %d", res.Fetched)
	}
	if len(res.Graph.Edges) != 2 {
		t.Fatalf("both links must be kept: %+v", res.Graph.Edges)
	}
}

func TestExploreTypeFilterStillTraverses(t *testing.T) {
	f := newFake()
	f.add(1, "Task", "root")
	f.add(2, "Feature", "feature")
	f.add(3, "Bug", "bug")
	f.link(1, azuredevops.RelHierarchyReverse, 2)
	f.link(2, azuredevops.RelHierarchyForward, 3)
	res, err := explorer.Explore(context.Background(), f, explorer.Options{
		ID: 1, MaxDepth: 3, MaxItems: 10, WorkItemTypes: []string{"Bug", "Task"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := res.Graph.Nodes[3]; !ok {
		t.Fatal("bug behind the filtered feature was not reached")
	}
	if n := res.Graph.Nodes[2]; n.Collected {
		t.Fatal("feature must not be collected")
	}
	ids := res.Graph.CollectedIDs()
	for _, id := range ids {
		if id == 2 {
			t.Fatal("filtered type in collected set")
		}
	}
	if len(res.Graph.TypeFiltered) != 1 {
		t.Fatalf("type filtered = %v", res.Graph.TypeFiltered)
	}
}

func TestExploreRelationTypeFilter(t *testing.T) {
	f := newFake()
	f.add(1, "Task", "a")
	f.add(2, "Bug", "b")
	f.add(3, "Bug", "c")
	f.link(1, azuredevops.RelRelated, 2)
	f.link(1, azuredevops.RelTestedByForward, 3)
	res, err := explorer.Explore(context.Background(), f, explorer.Options{
		ID: 1, MaxDepth: 1, MaxItems: 10, Include: []string{"Related"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := res.Graph.Nodes[3]; ok {
		t.Fatal("excluded relation type was traversed")
	}
	if _, ok := res.Graph.Nodes[2]; !ok {
		t.Fatal("included relation type was not traversed")
	}
}

func TestExplorePartialFailure(t *testing.T) {
	f := newFake()
	f.add(1, "Task", "a")
	f.add(2, "Bug", "b")
	f.link(1, azuredevops.RelRelated, 2)
	f.link(1, azuredevops.RelRelated, 99)
	f.fail[99] = errors.New("access denied")
	res, err := explorer.Explore(context.Background(), f, explorer.Options{ID: 1, MaxDepth: 1, MaxItems: 10})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Partial {
		t.Fatal("partial failure not reported")
	}
	if _, ok := res.Graph.Nodes[2]; !ok {
		t.Fatal("successful item lost")
	}
	if res.Graph.Failed[99] == "" {
		t.Fatal("failure reason missing")
	}
}

func TestExploreRootMissing(t *testing.T) {
	f := newFake()
	_, err := explorer.Explore(context.Background(), f, explorer.Options{ID: 404, MaxDepth: 2, MaxItems: 10})
	if err == nil {
		t.Fatal("expected error for missing root")
	}
}

func TestExploreRelationTypeAPIUnavailable(t *testing.T) {
	f := newFake()
	f.relErr = errors.New("500")
	f.add(1, "Task", "a")
	f.add(2, "Bug", "b")
	f.link(1, azuredevops.RelHierarchyForward, 2)
	res, err := explorer.Explore(context.Background(), f, explorer.Options{ID: 1, MaxDepth: 1, MaxItems: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Warnings) == 0 {
		t.Fatal("relation type API failure must be reported")
	}
	if len(res.Graph.Edges) != 1 {
		t.Fatal("fallback relation types did not work")
	}
}

func TestExploreBatchUsage(t *testing.T) {
	f := newFake()
	f.add(1, "Task", "root")
	for i := 2; i <= 20; i++ {
		f.add(i, "Bug", "b")
		f.link(1, azuredevops.RelRelated, i)
	}
	if _, err := explorer.Explore(context.Background(), f, explorer.Options{ID: 1, MaxDepth: 1, MaxItems: 100}); err != nil {
		t.Fatal(err)
	}
	// One call for the root, one batched call for all children.
	if len(f.batches) != 2 {
		t.Fatalf("batches = %v", f.batches)
	}
	if len(f.batches[1]) != 19 {
		t.Fatalf("children were not batched: %v", f.batches[1])
	}
}

// TestExploreCoarseIncludeFlags guards the include_* flags: omitting a flag
// keeps the default, false removes the group, and the removal of one group
// must never remove another.
func TestExploreCoarseIncludeFlags(t *testing.T) {
	tr, fa := true, false
	cases := []struct {
		name     string
		opts     explorer.Options
		wantEdge bool
	}{
		{"default follows child", explorer.Options{}, true},
		{"include_children=true", explorer.Options{IncludeChildren: &tr}, true},
		{"include_children=false", explorer.Options{IncludeChildren: &fa}, false},
		{"include_parent=false keeps child", explorer.Options{IncludeParent: &fa}, true},
		{"parent=false child=false", explorer.Options{IncludeParent: &fa, IncludeChildren: &fa}, false},
		{"all flags true", explorer.Options{IncludeParent: &tr, IncludeChildren: &tr, IncludeRelated: &tr, IncludeDependencies: &tr, IncludeTestCases: &tr}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFake()
			f.add(1, "User Story", "story")
			f.add(2, "Task", "task")
			f.link(1, azuredevops.RelHierarchyForward, 2)
			opts := c.opts
			opts.ID = 1
			opts.MaxDepth = 2
			opts.MaxItems = 10
			res, err := explorer.Explore(context.Background(), f, opts)
			if err != nil {
				t.Fatal(err)
			}
			_, reached := res.Graph.Nodes[2]
			if reached != c.wantEdge {
				t.Fatalf("child reached = %v, want %v (edges=%v)", reached, c.wantEdge, res.Graph.Edges)
			}
		})
	}
}

// TestExploreBidirectionalLinkIsNotCycle: Azure DevOps stores both directions
// of a link; that must not be reported as a cycle.
func TestExploreBidirectionalLinkIsNotCycle(t *testing.T) {
	f := newFake()
	f.add(1, "Epic", "epic")
	f.add(2, "Feature", "feature")
	f.link(1, azuredevops.RelHierarchyForward, 2)
	f.link(2, azuredevops.RelHierarchyReverse, 1)
	res, err := explorer.Explore(context.Background(), f, explorer.Options{ID: 1, MaxDepth: 2, MaxItems: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Graph.Cycles) != 0 {
		t.Fatalf("bidirectional link reported as cycle: %v", res.Graph.Cycles)
	}
	// Both links are still recorded.
	if len(res.Graph.Edges) != 2 {
		t.Fatalf("edges = %+v", res.Graph.Edges)
	}
}

// TestExploreForwardCycleStillDetected keeps real cycles detectable.
func TestExploreForwardCycleStillDetected(t *testing.T) {
	f := newFake()
	f.add(1, "Epic", "a")
	f.add(2, "Feature", "b")
	f.link(1, azuredevops.RelHierarchyForward, 2)
	f.link(2, azuredevops.RelHierarchyForward, 1)
	res, err := explorer.Explore(context.Background(), f, explorer.Options{ID: 1, MaxDepth: 3, MaxItems: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Graph.Cycles) == 0 {
		t.Fatal("forward cycle not detected")
	}
}

// TestRelationNameResolution covers the name to reference name mapping used by
// the relation_types argument, including custom and unknown names.
func TestRelationNameResolution(t *testing.T) {
	idx := azuredevops.NewRelationTypeIndex(append(
		append([]model.RelationType{}, azuredevops.FallbackRelationTypes...),
		model.RelationType{ReferenceName: "Custom.LinkTypes.Blocks", Name: "Blocks", Usage: "WorkItemLink"},
	))
	cases := map[string]string{
		"Parent":                             azuredevops.RelHierarchyReverse,
		"parent":                             azuredevops.RelHierarchyReverse,
		"System.LinkTypes.Hierarchy-Forward": azuredevops.RelHierarchyForward,
		"Duplicate Of":                       azuredevops.RelDuplicateOf,
		"tested by":                          azuredevops.RelTestedByForward,
		"Blocks":                             "Custom.LinkTypes.Blocks",
	}
	for in, want := range cases {
		refs := idx.ResolveName(in)
		if len(refs) == 0 || refs[0] != want {
			t.Errorf("ResolveName(%q) = %v, want %q", in, refs, want)
		}
	}
	if got := idx.ResolveName("no such link"); len(got) != 0 {
		t.Errorf("unknown name resolved to %v", got)
	}
	if got := idx.Name("Custom.LinkTypes.Blocks"); got != "Blocks" {
		t.Errorf("Name = %q", got)
	}
	if got := idx.Name("Unknown.Ref"); got != "Unknown.Ref" {
		t.Errorf("fallback Name = %q", got)
	}
}

// TestItemLimitDoesNotReportFailures guards against reporting work items that
// were skipped by max_items as "not returned by the API".
func TestItemLimitDoesNotReportFailures(t *testing.T) {
	f := newFake()
	f.add(1, "Feature", "root")
	for i := 2; i <= 10; i++ {
		f.add(i, "Bug", "b")
		f.link(1, azuredevops.RelHierarchyForward, i)
	}
	res, err := explorer.Explore(context.Background(), f, explorer.Options{ID: 1, MaxDepth: 2, MaxItems: 4})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Graph.Failed) != 0 {
		t.Fatalf("items skipped by max_items were reported as failures: %v", res.Graph.Failed)
	}
	if res.Partial {
		t.Fatal("result marked partial although only the item limit applied")
	}
	if res.Fetched != 4 {
		t.Fatalf("fetched = %d, want 4", res.Fetched)
	}
	if len(res.Graph.ItemLimited) != 6 {
		t.Fatalf("item limited = %v", res.Graph.ItemLimited)
	}
}
