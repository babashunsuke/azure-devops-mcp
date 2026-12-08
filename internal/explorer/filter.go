// Package explorer implements the recursive work item exploration engine.
package explorer

import (
	"fmt"
	"sort"
	"strings"

	"github.com/babashunsuke/azure-devops-mcp/internal/azuredevops"
	"github.com/babashunsuke/azure-devops-mcp/internal/model"
)

// Direction restricts which way the traversal moves through the link graph.
type Direction string

const (
	// DirectionBoth follows all configured links in both directions.
	DirectionBoth Direction = "both"
	// DirectionChildren follows only links pointing "down" (Parent → Child,
	// Task → Successor, ...).
	DirectionChildren Direction = "children"
	// DirectionParents follows only links pointing "up" (Child → Parent, ...).
	DirectionParents Direction = "parents"
)

// ParseDirection validates a direction string.
func ParseDirection(s string) (Direction, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "both":
		return DirectionBoth, nil
	case "children", "child", "down", "descendants":
		return DirectionChildren, nil
	case "parents", "parent", "up", "ancestors":
		return DirectionParents, nil
	}
	return "", fmt.Errorf("invalid direction %q (expected both, children or parents)", s)
}

// LinkPolicy decides which links are traversed.
type LinkPolicy struct {
	// Include lists relation reference names or display names to follow.
	// When empty every work item link is followed (see DefaultRelationTypes).
	Include []string
	// Exclude lists relation reference names or display names never to follow.
	Exclude []string
	// Direction restricts traversal direction.
	Direction Direction
	// Index resolves relation names; may be nil.
	Index *azuredevops.RelationTypeIndex

	includeRefs map[string]bool
	excludeRefs map[string]bool
	initialized bool
	// Err records relation names that could not be resolved.
	Err []string
}

// DefaultRelationTypes is the set used when the caller does not restrict
// links: hierarchy, related, dependency, duplicate and test links.
var DefaultRelationTypes = []string{
	"Parent", "Child", "Related", "Predecessor", "Successor",
	"Duplicate", "Duplicate Of", "Tested By", "Tests",
}

func (p *LinkPolicy) init() {
	if p.initialized {
		return
	}
	p.initialized = true
	if p.Direction == "" {
		p.Direction = DirectionBoth
	}
	idx := p.Index
	if idx == nil {
		idx = azuredevops.NewRelationTypeIndex(azuredevops.FallbackRelationTypes)
	}
	// Always copy: the policy must not share storage with caller supplied
	// slices or package level defaults.
	var include []string
	if len(p.Include) == 0 {
		include = append(include, DefaultRelationTypes...)
	} else {
		include = append(include, p.Include...)
	}
	var exclude []string
	if len(p.Exclude) > 0 {
		exclude = append(exclude, p.Exclude...)
	}
	p.includeRefs = resolveNames(idx, include, &p.Err)
	p.excludeRefs = resolveNames(idx, exclude, nil)
}

func resolveNames(idx *azuredevops.RelationTypeIndex, names []string, unresolved *[]string) map[string]bool {
	out := make(map[string]bool, len(names))
	for _, n := range names {
		refs := idx.ResolveName(n)
		if len(refs) == 0 {
			if unresolved != nil {
				*unresolved = append(*unresolved, n)
			}
			// Accept the raw value as a reference name so custom relation types
			// given in full are still honoured.
			out[strings.ToLower(strings.TrimSpace(n))] = true
			continue
		}
		for _, r := range refs {
			out[strings.ToLower(r)] = true
		}
	}
	return out
}

// ShouldTraverse reports whether the relation should be followed and whether
// the link points "down" (child direction).
func (p *LinkPolicy) ShouldTraverse(rel model.Relation) (traverse bool, downward bool) {
	p.init()
	if rel.TargetKind != "workitem" || rel.TargetID <= 0 {
		return false, false
	}
	ref := strings.ToLower(rel.Rel)
	if p.excludeRefs[ref] {
		return false, false
	}
	if !p.includeRefs[ref] {
		return false, false
	}
	idx := p.Index
	if idx == nil {
		idx = azuredevops.NewRelationTypeIndex(azuredevops.FallbackRelationTypes)
	}
	// Direction of the link as stored on the source work item. The suffix is
	// the documented encoding (System.LinkTypes.Hierarchy-Reverse is the
	// "Parent" link, i.e. pointing up). Display names are not used because the
	// same name can occur on both directions of a link.
	down := !strings.HasSuffix(rel.Rel, "-Reverse")
	switch p.Direction {
	case DirectionChildren:
		return down, down
	case DirectionParents:
		return !down, down
	default:
		return true, down
	}
}

// RelationLabel returns a stable, human readable label of a relation.
func RelationLabel(idx *azuredevops.RelationTypeIndex, rel model.Relation) string {
	if rel.Name != "" {
		return rel.Name
	}
	if idx != nil {
		return idx.Name(rel.Rel)
	}
	return rel.Rel
}

// TypeFilter restricts which work item types are collected (returned) while
// still allowing traversal through them.
type TypeFilter struct {
	types map[string]bool
	all   bool
}

// NewTypeFilter builds a type filter. An empty list means "all types".
func NewTypeFilter(types []string) *TypeFilter {
	f := &TypeFilter{types: map[string]bool{}, all: len(types) == 0}
	for _, t := range types {
		t = strings.ToLower(strings.TrimSpace(t))
		if t != "" {
			f.types[t] = true
		}
	}
	if len(f.types) == 0 {
		f.all = true
	}
	return f
}

// All reports whether every type is collected.
func (f *TypeFilter) All() bool { return f.all }

// Match reports whether the work item type is collected.
func (f *TypeFilter) Match(workItemType string) bool {
	if f == nil || f.all {
		return true
	}
	return f.types[strings.ToLower(strings.TrimSpace(workItemType))]
}

// Types returns the configured types, sorted.
func (f *TypeFilter) Types() []string {
	out := make([]string, 0, len(f.types))
	for t := range f.types {
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}
