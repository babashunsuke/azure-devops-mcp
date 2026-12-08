package explorer

import (
	"sort"
	"strconv"
	"strings"

	"github.com/babashunsuke/azure-devops-mcp/internal/model"
)

// Edge is a traversed link between two work items.
type Edge struct {
	From     int    `json:"from"`
	To       int    `json:"to"`
	Rel      string `json:"rel"`
	Name     string `json:"name"`
	Downward bool   `json:"downward"`
	// Depth is the depth of the target node.
	Depth int `json:"depth"`
}

// Node is a work item discovered during exploration.
type Node struct {
	ID            int             `json:"id"`
	Depth         int             `json:"depth"`
	DiscoveredVia int             `json:"discovered_via,omitempty"`
	DiscoveredRel string          `json:"discovered_rel,omitempty"`
	WorkItem      *model.WorkItem `json:"work_item,omitempty"`
	// Collected is true when the node's type matched the type filter (i.e. it
	// is part of the output set).
	Collected bool `json:"collected"`
	// Expanded is true when its links were followed.
	Expanded bool `json:"expanded"`
	// Cycle is true when the node was reached again from a different parent
	// and the link forms a cycle.
	Cycle bool `json:"cycle,omitempty"`
}

// Graph is the result of an exploration.
type Graph struct {
	RootID int           `json:"root_id"`
	Nodes  map[int]*Node `json:"nodes"`
	Edges  []Edge        `json:"edges"`
	// Cycles lists detected cycles as id paths.
	Cycles [][]int `json:"cycles,omitempty"`
	// DepthLimited holds ids that were discovered at the depth limit and were
	// therefore not expanded.
	DepthLimited []int `json:"depth_limited,omitempty"`
	// ItemLimited holds ids that were discovered but not fetched because the
	// item limit was reached.
	ItemLimited []int `json:"item_limited,omitempty"`
	// TypeFiltered holds ids that were traversed but not collected because of
	// the work item type filter.
	TypeFiltered []int `json:"type_filtered,omitempty"`
	// Failed holds ids that could not be fetched, with the reason.
	Failed map[int]string `json:"failed,omitempty"`
	// MaxDepth and MaxItems echo the effective limits.
	MaxDepth int `json:"max_depth"`
	MaxItems int `json:"max_items"`
}

// NewGraph creates an empty graph.
func NewGraph(rootID, maxDepth, maxItems int) *Graph {
	return &Graph{
		RootID:   rootID,
		Nodes:    map[int]*Node{},
		Failed:   map[int]string{},
		MaxDepth: maxDepth,
		MaxItems: maxItems,
	}
}

// CollectedIDs returns the ids of collected nodes in BFS order (root first).
func (g *Graph) CollectedIDs() []int {
	type item struct {
		id    int
		depth int
		seq   int
	}
	var items []item
	for i, n := range g.Nodes {
		if n.Collected && n.WorkItem != nil {
			items = append(items, item{id: n.ID, depth: n.Depth, seq: i})
		}
	}
	sort.Slice(items, func(a, b int) bool {
		if items[a].depth != items[b].depth {
			return items[a].depth < items[b].depth
		}
		return items[a].id < items[b].id
	})
	out := make([]int, 0, len(items))
	for _, it := range items {
		out = append(out, it.id)
	}
	return out
}

// AllIDs returns every discovered node id, sorted.
func (g *Graph) AllIDs() []int {
	out := make([]int, 0, len(g.Nodes))
	for id := range g.Nodes {
		out = append(out, id)
	}
	sort.Ints(out)
	return out
}

// CountByType counts collected work items per type.
func (g *Graph) CountByType() map[string]int {
	out := map[string]int{}
	for _, n := range g.Nodes {
		if n.Collected && n.WorkItem != nil {
			t := n.WorkItem.Type
			if t == "" {
				t = "unknown"
			}
			out[t]++
		}
	}
	return out
}

// detectCycles inspects the traversed edges for cycles using DFS from the root.
//
// Azure DevOps stores every work item link in both directions, so the same
// relation appears twice: as "<base>-Forward" on one item and "<base>-Reverse"
// on the other (Related is symmetric and appears as "Related" on both). Such a
// mirrored pair is one link, not a cycle. Any other return to a work item on
// the current DFS stack is a real cycle.
// DetectCycles analyses the recorded edges and fills g.Cycles. It is called at
// the end of an exploration and is also used directly by tests.
func (g *Graph) DetectCycles() {
	g.detectCycles()
}

func (g *Graph) detectCycles() {
	type arc struct {
		to int
		id int
	}
	adj := map[int][]arc{}
	// reverseOf maps an edge index to the index of its mirrored counterpart.
	reverseOf := map[int]int{}
	for i := range g.Edges {
		e := g.Edges[i]
		adj[e.From] = append(adj[e.From], arc{to: e.To, id: i})
	}
	for i := range g.Edges {
		for j := range g.Edges {
			if i == j || reverseOf[i] != 0 && reverseOf[j] != 0 {
				continue
			}
			a, b := g.Edges[i], g.Edges[j]
			if a.From == b.To && a.To == b.From && mirrorRel(a.Rel, b.Rel) {
				reverseOf[i] = j + 1
				reverseOf[j] = i + 1
			}
		}
	}
	for k := range adj {
		sort.Slice(adj[k], func(i, j int) bool { return adj[k][i].to < adj[k][j].to })
	}
	const (
		white = 0
		gray  = 1
		black = 2
	)
	color := map[int]int{}
	var stack []int
	seen := map[string]bool{}
	var dfs func(n, fromEdge int)
	dfs = func(n, fromEdge int) {
		color[n] = gray
		stack = append(stack, n)
		for _, a := range adj[n] {
			// Going back along the mirrored side of the edge we arrived on is
			// the same link seen from the other end.
			if fromEdge >= 0 && reverseOf[fromEdge] == a.id+1 {
				continue
			}
			switch color[a.to] {
			case white:
				dfs(a.to, a.id)
			case gray:
				idx := -1
				for i, s := range stack {
					if s == a.to {
						idx = i
						break
					}
				}
				if idx >= 0 {
					path := append([]int{}, stack[idx:]...)
					path = append(path, a.to)
					key := cycleKey(path)
					if !seen[key] {
						seen[key] = true
						g.Cycles = append(g.Cycles, path)
						if node, ok := g.Nodes[a.to]; ok {
							node.Cycle = true
						}
					}
				}
			}
		}
		stack = stack[:len(stack)-1]
		color[n] = black
	}
	if _, ok := g.Nodes[g.RootID]; ok {
		dfs(g.RootID, -1)
	}
}

// mirrorRel reports whether two relation names describe the two sides of the
// same link.
func mirrorRel(a, b string) bool {
	if a == b {
		// Symmetric relations (Related) are stored identically on both sides.
		return !strings.HasSuffix(a, "-Forward") && !strings.HasSuffix(a, "-Reverse")
	}
	baseA := strings.TrimSuffix(strings.TrimSuffix(a, "-Forward"), "-Reverse")
	baseB := strings.TrimSuffix(strings.TrimSuffix(b, "-Forward"), "-Reverse")
	return baseA == baseB && a != b
}

func cycleKey(path []int) string {
	// Normalise by rotating to the smallest id so the same cycle found from a
	// different start is recorded once.
	if len(path) == 0 {
		return ""
	}
	minIdx := 0
	for i, v := range path {
		if v < path[minIdx] {
			minIdx = i
		}
	}
	rot := append(append([]int{}, path[minIdx:]...), path[:minIdx]...)
	key := ""
	for _, v := range rot {
		key += strconv.Itoa(v) + ","
	}
	return key
}
