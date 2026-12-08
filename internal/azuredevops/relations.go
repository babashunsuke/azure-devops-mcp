package azuredevops

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/babashunsuke/azure-devops-mcp/internal/model"
)

// Well known Azure DevOps relation reference names. They are used as a
// fallback when the relation types API is unavailable; the API is always
// preferred at runtime.
const (
	RelHierarchyForward  = "System.LinkTypes.Hierarchy-Forward"
	RelHierarchyReverse  = "System.LinkTypes.Hierarchy-Reverse"
	RelRelated           = "System.LinkTypes.Related"
	RelDependencyForward = "System.LinkTypes.Dependency-Forward"
	RelDependencyReverse = "System.LinkTypes.Dependency-Reverse"
	RelDuplicate         = "System.LinkTypes.Duplicate-Forward"
	RelDuplicateOf       = "System.LinkTypes.Duplicate-Reverse"
	RelTestedByForward   = "Microsoft.VSTS.Common.TestedBy-Forward"
	RelTestedByReverse   = "Microsoft.VSTS.Common.TestedBy-Reverse"
	RelAffectsForward    = "Microsoft.VSTS.Common.Affects-Forward"
	RelAffectsReverse    = "Microsoft.VSTS.Common.Affects-Reverse"
	RelAttachedFile      = "AttachedFile"
	RelHyperlink         = "Hyperlink"
	RelArtifactLink      = "ArtifactLink"
)

// FallbackRelationTypes is used when the relation types API cannot be read.
var FallbackRelationTypes = []model.RelationType{
	{ReferenceName: RelHierarchyForward, Name: "Child", ForwardRel: RelHierarchyForward, ReverseRel: RelHierarchyReverse, Usage: "WorkItemLink"},
	{ReferenceName: RelHierarchyReverse, Name: "Parent", ForwardRel: RelHierarchyForward, ReverseRel: RelHierarchyReverse, Usage: "WorkItemLinkReverse"},
	{ReferenceName: RelRelated, Name: "Related", ForwardRel: RelRelated, ReverseRel: RelRelated, Usage: "WorkItemLink"},
	{ReferenceName: RelDependencyForward, Name: "Successor", ForwardRel: RelDependencyForward, ReverseRel: RelDependencyReverse, Usage: "WorkItemLink"},
	{ReferenceName: RelDependencyReverse, Name: "Predecessor", ForwardRel: RelDependencyForward, ReverseRel: RelDependencyReverse, Usage: "WorkItemLinkReverse"},
	{ReferenceName: RelDuplicate, Name: "Duplicate", ForwardRel: RelDuplicate, ReverseRel: RelDuplicateOf, Usage: "WorkItemLink"},
	{ReferenceName: RelDuplicateOf, Name: "Duplicate Of", ForwardRel: RelDuplicate, ReverseRel: RelDuplicateOf, Usage: "WorkItemLinkReverse"},
	{ReferenceName: RelTestedByForward, Name: "Tested By", ForwardRel: RelTestedByForward, ReverseRel: RelTestedByReverse, Usage: "WorkItemLink"},
	{ReferenceName: RelTestedByReverse, Name: "Tests", ForwardRel: RelTestedByForward, ReverseRel: RelTestedByReverse, Usage: "WorkItemLinkReverse"},
	{ReferenceName: RelAffectsForward, Name: "Affects", ForwardRel: RelAffectsForward, ReverseRel: RelAffectsReverse, Usage: "WorkItemLink"},
	{ReferenceName: RelAffectsReverse, Name: "Affected By", ForwardRel: RelAffectsForward, ReverseRel: RelAffectsReverse, Usage: "WorkItemLinkReverse"},
	{ReferenceName: RelAttachedFile, Name: "Attached File", Usage: "FileAttachment"},
	{ReferenceName: RelHyperlink, Name: "Hyperlink", Usage: "Hyperlink"},
	{ReferenceName: RelArtifactLink, Name: "Artifact Link", Usage: "ArtifactLink"},
}

type rawRelationType struct {
	ReferenceName string         `json:"referenceName"`
	Name          string         `json:"name"`
	URL           string         `json:"url"`
	Attributes    map[string]any `json:"attributes"`
}

// ListRelationTypes fetches the relation types of the organization.
//
// This uses the Work Item Tracking relation types API so that custom
// relation types are discovered rather than assumed.
func (c *Client) ListRelationTypes(ctx context.Context) ([]model.RelationType, error) {
	var resp struct {
		Count int               `json:"count"`
		Value []rawRelationType `json:"value"`
	}
	if err := c.do(ctx, request{apiPath: "wit/workitemrelationtypes"}, &resp); err != nil {
		return nil, err
	}
	out := make([]model.RelationType, 0, len(resp.Value))
	for _, rt := range resp.Value {
		converted := model.RelationType{
			ReferenceName: rt.ReferenceName,
			Name:          rt.Name,
			Attributes:    rt.Attributes,
		}
		if rt.Attributes != nil {
			if s, ok := rt.Attributes["usage"].(string); ok {
				converted.Usage = s
			}
			if s, ok := rt.Attributes["forwardName"].(string); ok {
				converted.Name = s
			}
		}
		if converted.Name == "" {
			converted.Name = rt.Name
		}
		out = append(out, converted)
	}
	if len(out) == 0 {
		// An organization always has relation types; an empty answer means the
		// response could not be interpreted. Use the built-in list and report
		// the situation to the caller.
		return FallbackRelationTypes, fmt.Errorf("relation types API returned an empty list; using the built-in relation list")
	}
	return out, nil
}

// RelationTypeIndex indexes relation types by lower-cased reference name and
// display name, and resolves forward/reverse pairs.
type RelationTypeIndex struct {
	byRef  map[string]model.RelationType
	byName map[string][]model.RelationType
	// Pairs maps a reference name to the reference name of its opposite.
	Pairs map[string]string
	// All holds every relation type in API order.
	All []model.RelationType
}

var (
	relationTypeCacheMu sync.Mutex
	relationTypeCache   = map[string]*RelationTypeIndex{}
)

// NewRelationTypeIndex builds an index from the relation type list.
func NewRelationTypeIndex(types []model.RelationType) *RelationTypeIndex {
	idx := &RelationTypeIndex{
		byRef:  make(map[string]model.RelationType, len(types)),
		byName: make(map[string][]model.RelationType),
		Pairs:  make(map[string]string),
		All:    types,
	}
	for _, t := range types {
		if t.ReferenceName == "" {
			continue
		}
		idx.byRef[strings.ToLower(t.ReferenceName)] = t
		name := strings.ToLower(strings.TrimSpace(t.Name))
		if name != "" {
			idx.byName[name] = append(idx.byName[name], t)
		}
	}
	// Azure DevOps encodes forward/reverse pairs with -Forward / -Reverse.
	for _, t := range types {
		ref := t.ReferenceName
		switch {
		case strings.HasSuffix(ref, "-Forward"):
			idx.Pairs[ref] = strings.TrimSuffix(ref, "-Forward") + "-Reverse"
		case strings.HasSuffix(ref, "-Reverse"):
			idx.Pairs[ref] = strings.TrimSuffix(ref, "-Reverse") + "-Forward"
		}
	}
	return idx
}

// Lookup returns the relation type by reference name.
func (idx *RelationTypeIndex) Lookup(ref string) (model.RelationType, bool) {
	t, ok := idx.byRef[strings.ToLower(ref)]
	return t, ok
}

// Name returns the display name of a relation reference, falling back to the
// reference name itself.
func (idx *RelationTypeIndex) Name(ref string) string {
	if t, ok := idx.Lookup(ref); ok && t.Name != "" {
		return t.Name
	}
	return ref
}

// ResolveName resolves a user supplied relation name ("Parent", "Child",
// "System.LinkTypes.Related", ...) to a set of reference names.
func (idx *RelationTypeIndex) ResolveName(name string) []string {
	n := strings.ToLower(strings.TrimSpace(name))
	if n == "" {
		return nil
	}
	if t, ok := idx.Lookup(n); ok {
		return []string{t.ReferenceName}
	}
	var refs []string
	for _, t := range idx.byName[n] {
		refs = append(refs, t.ReferenceName)
	}
	// Common aliases.
	switch n {
	case "parent":
		refs = append(refs, RelHierarchyReverse)
	case "child", "children":
		refs = append(refs, RelHierarchyForward)
	case "related":
		refs = append(refs, RelRelated)
	case "predecessor":
		refs = append(refs, RelDependencyReverse)
	case "successor":
		refs = append(refs, RelDependencyForward)
	case "duplicate":
		refs = append(refs, RelDuplicate)
	case "duplicate of", "duplicate_of":
		refs = append(refs, RelDuplicateOf)
	case "tested by", "tested_by":
		refs = append(refs, RelTestedByForward)
	case "tests":
		refs = append(refs, RelTestedByReverse)
	}
	return dedupeStrings(refs)
}

// IsHierarchyForward reports whether ref is the child direction.
func (idx *RelationTypeIndex) IsHierarchyForward(ref string) bool {
	if strings.EqualFold(ref, RelHierarchyForward) {
		return true
	}
	if t, ok := idx.Lookup(ref); ok {
		return strings.EqualFold(t.Name, "Child") || strings.EqualFold(t.Name, "Children")
	}
	return false
}

// IsHierarchyReverse reports whether ref is the parent direction.
func (idx *RelationTypeIndex) IsHierarchyReverse(ref string) bool {
	if strings.EqualFold(ref, RelHierarchyReverse) {
		return true
	}
	if t, ok := idx.Lookup(ref); ok {
		return strings.EqualFold(t.Name, "Parent")
	}
	return false
}

func dedupeStrings(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		k := strings.ToLower(s)
		if s == "" || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, s)
	}
	return out
}

// LoadRelationTypes fetches relation types and builds an index, caching the
// result per organization/project. When the API call fails the built-in
// fallback list is used and the error is reported to the caller so it can be
// surfaced as a partial failure.
func (c *Client) LoadRelationTypes(ctx context.Context) (*RelationTypeIndex, error) {
	key := c.org + "|" + c.defaultProject
	relationTypeCacheMu.Lock()
	idx, ok := relationTypeCache[key]
	relationTypeCacheMu.Unlock()
	if ok {
		return idx, nil
	}
	types, err := c.ListRelationTypes(ctx)
	if err != nil {
		return NewRelationTypeIndex(FallbackRelationTypes), err
	}
	idx = NewRelationTypeIndex(types)
	relationTypeCacheMu.Lock()
	relationTypeCache[key] = idx
	relationTypeCacheMu.Unlock()
	return idx, nil
}

// ResetRelationTypeCache clears the process-wide cache (used by tests).
func ResetRelationTypeCache() {
	relationTypeCacheMu.Lock()
	relationTypeCache = map[string]*RelationTypeIndex{}
	relationTypeCacheMu.Unlock()
}
