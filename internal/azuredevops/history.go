package azuredevops

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strconv"

	"github.com/babashunsuke/azure-devops-mcp/internal/model"
)

// HistoryOptions configures revision retrieval.
type HistoryOptions struct {
	Project string
	// Top is the page size (default 200, service maximum 200).
	Top int
	// MaxRevisions bounds the total number of revisions (0 = no bound).
	MaxRevisions int
	// IncludeRelationChanges includes added/removed link changes.
	IncludeRelationChanges bool
}

// HistoryResult is the outcome of a revision retrieval.
type HistoryResult struct {
	Revisions []model.Revision `json:"revisions"`
	// Warnings collects non-fatal decoding problems.
	Warnings []string `json:"warnings,omitempty"`
	// Truncated is true when MaxRevisions stopped the scan early.
	Truncated        bool   `json:"truncated"`
	TruncationReason string `json:"truncation_reason,omitempty"`
}

type rawRevision struct {
	ID          int                    `json:"id"`
	Rev         int                    `json:"rev"`
	RevisedBy   map[string]any         `json:"revisedBy"`
	RevisedDate string                 `json:"revisedDate"`
	Fields      map[string]rawFieldVal `json:"fields"`
	// Relations is kept raw: decoding a map with struct values fails for
	// payloads whose values are arrays ({"added":[...]}), so each entry is
	// decoded explicitly in GetHistory.
	Relations map[string]json.RawMessage `json:"relations"`
	URL       string                     `json:"url"`
}

type rawFieldVal struct {
	OldValue any `json:"oldValue"`
	NewValue any `json:"newValue"`
}

// rawRelChange is one entry of a revision's "relations" object.
//
// The REST API shape is:
//
//	"relations": { "added": [ {rel, url, attributes}, ... ],
//	               "removed": [ ... ] }
//
// so the map key is "added" or "removed" and its value is an array of
// relations. (A map with a struct value cannot decode that array, which is why
// the entries are kept as json.RawMessage and decoded into a slice.)
type rawRelChange []rawRelation

// GetHistory returns the revisions (update history) of a work item.
//
// The updates API is used (each entry carries the changed fields with old and
// new values). When the service returns revision-like entries without field
// diffs, they are still reported with their metadata.
func (c *Client) GetHistory(ctx context.Context, id int, opts HistoryOptions) (*HistoryResult, error) {
	if id <= 0 {
		return nil, fmt.Errorf("invalid work item id %d", id)
	}
	project, err := c.ResolveProject(opts.Project)
	if err != nil {
		return nil, err
	}
	top := opts.Top
	if top <= 0 {
		top = 200
	}
	if top > 200 {
		top = 200
	}
	res := &HistoryResult{}
	skip := 0
	seen := map[int]bool{}
	for {
		q := url.Values{}
		q.Set("$top", strconv.Itoa(top))
		q.Set("$skip", strconv.Itoa(skip))
		q.Set("$expand", "All")
		var resp struct {
			Count int           `json:"count"`
			Value []rawRevision `json:"value"`
		}
		err := c.do(ctx, request{
			project: project,
			apiPath: "wit/workItems/" + strconv.Itoa(id) + "/updates",
			query:   q,
		}, &resp)
		if err != nil {
			if skip == 0 {
				return nil, err
			}
			res.Truncated = true
			res.TruncationReason = fmt.Sprintf("fetching updates at $skip=%d failed: %v", skip, err)
			break
		}
		for _, rr := range resp.Value {
			if seen[rr.Rev] {
				continue
			}
			seen[rr.Rev] = true
			rev := model.Revision{
				ID:          rr.ID,
				Rev:         rr.Rev,
				RevisedBy:   identityDisplay(rr.RevisedBy),
				RevisedDate: rr.RevisedDate,
				URL:         rr.URL,
				Fields:      make(map[string]model.FieldChange, len(rr.Fields)),
			}
			for name, fv := range rr.Fields {
				rev.Fields[name] = model.FieldChange{OldValue: fv.OldValue, NewValue: fv.NewValue}
			}
			if opts.IncludeRelationChanges && len(rr.Relations) > 0 {
				rev.Relations = make(map[string]model.RelationChange, len(rr.Relations))
				for kind, rawChange := range rr.Relations {
					var rels rawRelChange
					if err := json.Unmarshal(rawChange, &rels); err != nil {
						res.Warnings = append(res.Warnings,
							fmt.Sprintf("revision %d: could not decode relation change %q: %v", rr.Rev, kind, err))
						continue
					}
					converted := make([]model.Relation, 0, len(rels))
					for i := range rels {
						converted = append(converted, c.convertRelation(rels[i], project))
					}
					ch := rev.Relations[kind]
					switch kind {
					case "added":
						ch.Added = append(ch.Added, converted...)
					case "removed":
						ch.Removed = append(ch.Removed, converted...)
					default:
						// Unknown change kinds are kept under their own key.
						ch.Added = append(ch.Added, converted...)
					}
					rev.Relations[kind] = ch
				}
			}
			res.Revisions = append(res.Revisions, rev)
			if opts.MaxRevisions > 0 && len(res.Revisions) >= opts.MaxRevisions {
				res.Truncated = true
				res.TruncationReason = fmt.Sprintf("stopped after %d revision(s) (max_revisions)", opts.MaxRevisions)
				break
			}
		}
		if res.Truncated {
			break
		}
		if len(resp.Value) == 0 || resp.Count < top {
			break
		}
		skip += len(resp.Value)
	}
	sort.SliceStable(res.Revisions, func(i, j int) bool { return res.Revisions[i].Rev < res.Revisions[j].Rev })
	return res, nil
}

// GetRevisions returns the revision snapshots of a work item.
func (c *Client) GetRevisions(ctx context.Context, id int, project string) ([]model.Revision, error) {
	proj, err := c.ResolveProject(project)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Count int           `json:"count"`
		Value []rawRevision `json:"value"`
	}
	err = c.do(ctx, request{
		project: proj,
		apiPath: "wit/workItems/" + strconv.Itoa(id) + "/revisions",
		query:   url.Values{"$expand": []string{"All"}},
	}, &resp)
	if err != nil {
		return nil, err
	}
	out := make([]model.Revision, 0, len(resp.Value))
	for _, rr := range resp.Value {
		rev := model.Revision{
			ID:          rr.ID,
			Rev:         rr.Rev,
			RevisedBy:   identityDisplay(rr.RevisedBy),
			RevisedDate: rr.RevisedDate,
			URL:         rr.URL,
			Fields:      make(map[string]model.FieldChange, len(rr.Fields)),
		}
		for name, fv := range rr.Fields {
			rev.Fields[name] = model.FieldChange{OldValue: fv.OldValue, NewValue: fv.NewValue}
		}
		out = append(out, rev)
	}
	return out, nil
}
