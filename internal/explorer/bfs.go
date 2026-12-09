package explorer

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/babashunsuke/azure-devops-mcp/internal/azuredevops"
	"github.com/babashunsuke/azure-devops-mcp/internal/model"
)

// WorkItemSource is the subset of the Azure DevOps client used by the
// explorer. It is an interface so the engine can be tested with fakes.
type WorkItemSource interface {
	GetWorkItems(ctx context.Context, ids []int, project string, expand azuredevops.WorkItemExpand) (map[int]*model.WorkItem, map[int]error, error)
	LoadRelationTypes(ctx context.Context) (*azuredevops.RelationTypeIndex, error)
	WebURL(project string, id int) string
	Organization() string
}

// Options configures an exploration.
type Options struct {
	// ID is the root work item.
	ID int
	// Project scopes all API calls.
	Project string
	// MaxDepth is the maximum number of link hops from the root (0 = root only).
	MaxDepth int
	// MaxItems bounds the number of fetched work items (including the root).
	MaxItems int
	// Concurrency bounds parallel batch calls (currently one batch per level).
	Concurrency int
	// Include / Exclude restrict the traversed relation types.
	Include []string
	Exclude []string
	// Direction restricts traversal direction.
	Direction Direction
	// WorkItemTypes restricts which types are collected. An empty list
	// collects every type. Traversal continues through filtered types.
	WorkItemTypes []string
	// IncludeParent / IncludeChildren / IncludeRelated / IncludeDependencies /
	// IncludeTestCases provide a coarse way to restrict links without knowing
	// reference names. Nil means "use the default link set".
	IncludeParent       *bool
	IncludeChildren     *bool
	IncludeRelated      *bool
	IncludeDependencies *bool
	IncludeTestCases    *bool
	// OnProgress is called after each level (optional, used for logging).
	OnProgress func(level, fetched int)
}

// Result is the outcome of an exploration.
type Result struct {
	Graph *Graph `json:"graph"`
	// RelationIndex is used for labels.
	RelationIndex *azuredevops.RelationTypeIndex `json:"-"`
	// Warnings collects non-fatal problems (partial failures, unresolved
	// relation names, missing relation type API, ...).
	Warnings []string `json:"warnings,omitempty"`
	// Fetched counts fetched work items.
	Fetched int `json:"fetched"`
	// Partial is true when some work items could not be fetched.
	Partial bool `json:"partial"`
	// StartedAt / Duration describe the run.
	StartedAt time.Time     `json:"started_at"`
	Duration  time.Duration `json:"duration"`
}

// buildLinkPolicy expands the coarse include flags into relation names.
//
// A nil flag keeps the default set for that group; an explicit false removes
// it. An explicit Include list always wins.
func buildLinkPolicy(opts Options, idx *azuredevops.RelationTypeIndex) *LinkPolicy {
	var include []string
	if len(opts.Include) > 0 {
		include = append(include, opts.Include...)
	} else {
		include = defaultLinkNames(opts)
	}
	return &LinkPolicy{Include: include, Exclude: opts.Exclude, Direction: opts.Direction, Index: idx}
}

// defaultLinkNames applies the coarse include_* flags to the default set.
func defaultLinkNames(opts Options) []string {
	parent, children := true, true
	related, deps, tests := true, true, true
	if opts.IncludeParent != nil {
		parent = *opts.IncludeParent
	}
	if opts.IncludeChildren != nil {
		children = *opts.IncludeChildren
	}
	if opts.IncludeRelated != nil {
		related = *opts.IncludeRelated
	}
	if opts.IncludeDependencies != nil {
		deps = *opts.IncludeDependencies
	}
	if opts.IncludeTestCases != nil {
		tests = *opts.IncludeTestCases
	}
	out := make([]string, 0, len(DefaultRelationTypes))
	for _, name := range DefaultRelationTypes {
		switch name {
		case "Parent":
			if !parent {
				continue
			}
		case "Child":
			if !children {
				continue
			}
		case "Related":
			if !related {
				continue
			}
		case "Predecessor", "Successor":
			if !deps {
				continue
			}
		case "Tested By", "Tests":
			if !tests {
				continue
			}
		}
		out = append(out, name)
	}
	return out
}

// Explore runs a breadth-first exploration starting at opts.ID.
//
// Semantics:
//   - Nodes are deduplicated by work item id; a node is fetched at most once.
//   - Cycles are detected and reported, and never expanded twice.
//   - The work item type filter only controls collection (output); traversal
//     continues through filtered types so that e.g. a Bug can be reached
//     through a Feature even when Features are not collected.
//   - Every traversed link is recorded as an edge, including links pointing to
//     already visited nodes.
//   - Partial failures are reported but do not discard fetched data.
func Explore(ctx context.Context, src WorkItemSource, opts Options) (*Result, error) {
	if opts.ID <= 0 {
		return nil, fmt.Errorf("invalid work item id %d", opts.ID)
	}
	if opts.MaxDepth < 0 {
		opts.MaxDepth = 0
	}
	if opts.MaxItems <= 0 {
		opts.MaxItems = 1
	}
	start := time.Now()
	res := &Result{StartedAt: start, Graph: NewGraph(opts.ID, opts.MaxDepth, opts.MaxItems)}

	idx, err := src.LoadRelationTypes(ctx)
	if err != nil {
		// The built-in list covers the standard Azure DevOps relation types, so
		// this is informational rather than a partial failure.
		res.Warnings = append(res.Warnings, "relation types API could not be read; using the built-in relation list: "+err.Error())
		if idx == nil {
			idx = azuredevops.NewRelationTypeIndex(azuredevops.FallbackRelationTypes)
		}
	}
	res.RelationIndex = idx
	policy := buildLinkPolicy(opts, idx)
	policy.init()
	if len(policy.Err) > 0 {
		res.Warnings = append(res.Warnings, "unknown relation type name(s) ignored by the relation type API: "+strings.Join(policy.Err, ", "))
	}
	typeFilter := NewTypeFilter(opts.WorkItemTypes)

	// Level 0: fetch the root.
	rootItems, rootFailed, err := src.GetWorkItems(ctx, []int{opts.ID}, opts.Project, azuredevops.ExpandAll)
	if err != nil {
		return nil, fmt.Errorf("fetch root work item %d: %w", opts.ID, err)
	}
	root, ok := rootItems[opts.ID]
	if !ok {
		reason := "work item not found or not accessible"
		if ferr, has := rootFailed[opts.ID]; has && ferr != nil {
			reason = ferr.Error()
		}
		res.Graph.Failed[opts.ID] = reason
		res.Partial = true
		return res, fmt.Errorf("work item %d: %s", opts.ID, reason)
	}
	rootNode := &Node{ID: root.ID, Depth: 0, WorkItem: root, Collected: typeFilter.Match(root.Type), Expanded: true}
	res.Graph.Nodes[root.ID] = rootNode
	if !rootNode.Collected {
		res.Graph.TypeFiltered = append(res.Graph.TypeFiltered, root.ID)
	}
	res.Fetched = 1

	level := []*Node{rootNode}
	for depth := 0; depth < opts.MaxDepth && len(level) > 0; depth++ {
		if err := ctx.Err(); err != nil {
			res.Warnings = append(res.Warnings, "exploration cancelled: "+err.Error())
			break
		}
		// Collect candidate ids from the current level.
		type candidate struct {
			id   int
			via  int
			rel  string
			down bool
		}
		var candidates []candidate
		// Every traversed link is recorded exactly once (the same target may be
		// reached through several link types and must keep all of them).
		type linkKey struct {
			from int
			to   int
			rel  string
		}
		recorded := map[linkKey]bool{}
		recordEdge := func(from, to int, rel, name string, down bool, depth int) {
			k := linkKey{from: from, to: to, rel: rel}
			if recorded[k] {
				return
			}
			recorded[k] = true
			res.Graph.Edges = append(res.Graph.Edges, Edge{
				From: from, To: to, Rel: rel, Name: name, Downward: down, Depth: depth,
			})
		}
		queued := map[int]bool{}
		for _, n := range level {
			if n.WorkItem == nil {
				continue
			}
			for _, rel := range n.WorkItem.Relations {
				traverse, down := policy.ShouldTraverse(rel)
				if !traverse {
					continue
				}
				target := rel.TargetID
				label := RelationLabel(idx, rel)
				if existing, ok := res.Graph.Nodes[target]; ok {
					// Already known: keep the link but do not re-expand.
					recordEdge(n.ID, target, rel.Rel, label, down, existing.Depth)
					continue
				}
				recordEdge(n.ID, target, rel.Rel, label, down, depth+1)
				if queued[target] {
					continue
				}
				queued[target] = true
				candidates = append(candidates, candidate{id: target, via: n.ID, rel: rel.Rel, down: down})
			}
		}
		sort.Slice(candidates, func(i, j int) bool { return candidates[i].id < candidates[j].id })
		if len(candidates) == 0 {
			break
		}
		// Apply the item limit (the root already counts as fetched).
		var toFetch []int
		requested := make(map[int]bool, len(candidates))
		limitHit := false
		for _, c := range candidates {
			if res.Fetched+len(toFetch) >= opts.MaxItems {
				res.Graph.ItemLimited = append(res.Graph.ItemLimited, c.id)
				limitHit = true
				continue
			}
			toFetch = append(toFetch, c.id)
			requested[c.id] = true
		}
		if limitHit {
			res.Warnings = append(res.Warnings, fmt.Sprintf("max_items (%d) reached at depth %d: %d discovered work item(s) were not fetched", opts.MaxItems, depth+1, len(res.Graph.ItemLimited)))
		}
		if len(toFetch) == 0 {
			break
		}
		items, failed, err := src.GetWorkItems(ctx, toFetch, opts.Project, azuredevops.ExpandAll)
		if err != nil && len(items) == 0 {
			res.Partial = true
			res.Warnings = append(res.Warnings, fmt.Sprintf("fetching depth %d failed: %v", depth+1, err))
			break
		}
		if err != nil {
			res.Partial = true
			res.Warnings = append(res.Warnings, fmt.Sprintf("fetching depth %d partially failed: %v", depth+1, err))
		}
		var next []*Node
		fetchedThisLevel := 0
		for _, c := range candidates {
			if !requested[c.id] {
				// Skipped because max_items was reached: this is reported in
				// ItemLimited, not as a failure.
				continue
			}
			wi, ok := items[c.id]
			if !ok {
				reason := "work item was not returned by the API"
				if ferr, has := failed[c.id]; has && ferr != nil {
					reason = ferr.Error()
				}
				res.Graph.Failed[c.id] = reason
				res.Partial = true
				// The edge was already recorded when the candidate was queued.
				continue
			}
			node := &Node{
				ID: wi.ID, Depth: depth + 1, WorkItem: wi,
				DiscoveredVia: c.via, DiscoveredRel: c.rel,
				Collected: typeFilter.Match(wi.Type),
			}
			if !node.Collected {
				res.Graph.TypeFiltered = append(res.Graph.TypeFiltered, wi.ID)
			}
			res.Graph.Nodes[wi.ID] = node
			res.Fetched++
			fetchedThisLevel++
			if depth+1 < opts.MaxDepth {
				node.Expanded = true
				next = append(next, node)
			} else {
				res.Graph.DepthLimited = append(res.Graph.DepthLimited, wi.ID)
			}
		}
		if opts.OnProgress != nil {
			opts.OnProgress(depth+1, fetchedThisLevel)
		}
		if res.Fetched >= opts.MaxItems {
			level = nil
			break
		}
		level = next
	}
	sort.Ints(res.Graph.DepthLimited)
	sort.Ints(res.Graph.ItemLimited)
	sort.Ints(res.Graph.TypeFiltered)
	res.Graph.detectCycles()
	res.Duration = time.Since(start)
	return res, nil
}

// FetchCommentsFor fetches comments for every collected work item using the
// supplied function, preserving partial results.
func FetchCommentsFor(ctx context.Context, g *Graph, fetch func(ctx context.Context, id int) ([]model.Comment, string, error)) (map[int][]model.Comment, map[int]string, map[int]error) {
	type result struct {
		id       int
		comments []model.Comment
		note     string
		err      error
	}
	ids := g.CollectedIDs()
	results := make(chan result, len(ids))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for _, id := range ids {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			cs, note, err := fetch(ctx, id)
			results <- result{id: id, comments: cs, note: note, err: err}
		}(id)
	}
	wg.Wait()
	close(results)
	comments := map[int][]model.Comment{}
	notes := map[int]string{}
	errs := map[int]error{}
	for r := range results {
		if r.err != nil {
			errs[r.id] = r.err
			continue
		}
		comments[r.id] = r.comments
		if r.note != "" {
			notes[r.id] = r.note
		}
	}
	return comments, notes, errs
}
