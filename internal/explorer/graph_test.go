package explorer_test

import (
	"testing"

	"github.com/babashunsuke/azure-devops-mcp/internal/azuredevops"
	"github.com/babashunsuke/azure-devops-mcp/internal/explorer"
)

// TestDetectCycles documents which traversed link patterns are cycles.
func TestDetectCycles(t *testing.T) {
	const (
		fwd = azuredevops.RelHierarchyForward
		rev = azuredevops.RelHierarchyReverse
		rel = azuredevops.RelRelated
		dep = azuredevops.RelDependencyForward
	)
	cases := []struct {
		name  string
		edges []explorer.Edge
		want  int
	}{
		{"hierarchy stored in both directions", []explorer.Edge{{From: 1, To: 2, Rel: fwd}, {From: 2, To: 1, Rel: rev}}, 0},
		{"related stored on both sides", []explorer.Edge{{From: 1, To: 2, Rel: rel}, {From: 2, To: 1, Rel: rel}}, 0},
		{"dependency both directions", []explorer.Edge{{From: 1, To: 2, Rel: dep}, {From: 2, To: 1, Rel: azuredevops.RelDependencyReverse}}, 0},
		{"two parents pointing at the same child", []explorer.Edge{{From: 1, To: 3, Rel: fwd}, {From: 2, To: 3, Rel: fwd}}, 0},
		{"forward hierarchy cycle", []explorer.Edge{{From: 1, To: 2, Rel: fwd}, {From: 2, To: 1, Rel: fwd}}, 1},
		{"related triangle", []explorer.Edge{{From: 1, To: 2, Rel: rel}, {From: 2, To: 3, Rel: rel}, {From: 3, To: 1, Rel: rel}}, 1},
		{"three node hierarchy cycle", []explorer.Edge{{From: 1, To: 2, Rel: fwd}, {From: 2, To: 3, Rel: fwd}, {From: 3, To: 1, Rel: fwd}}, 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			g := explorer.NewGraph(1, 5, 50)
			for _, id := range []int{1, 2, 3} {
				g.Nodes[id] = &explorer.Node{ID: id}
			}
			g.Edges = c.edges
			g.DetectCycles()
			if len(g.Cycles) != c.want {
				t.Fatalf("cycles = %v, want %d", g.Cycles, c.want)
			}
		})
	}
}
