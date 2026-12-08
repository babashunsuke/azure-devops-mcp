package azuredevops

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/babashunsuke/azure-devops-mcp/internal/model"
)

// batchChunkSize is the maximum number of ids per work items batch call
// (Azure DevOps accepts at most 200).
const batchChunkSize = 200

// rawWorkItem mirrors the Azure DevOps work item JSON payload.
type rawWorkItem struct {
	ID        int            `json:"id"`
	Rev       int            `json:"rev"`
	Fields    map[string]any `json:"fields"`
	Relations []rawRelation  `json:"relations"`
	Links     map[string]any `json:"_links"`
	URL       string         `json:"url"`
}

type rawRelation struct {
	Rel        string         `json:"rel"`
	URL        string         `json:"url"`
	Attributes map[string]any `json:"attributes"`
}

// WorkItemExpand controls which parts of a work item are returned.
type WorkItemExpand string

const (
	ExpandNone      WorkItemExpand = "None"
	ExpandRelations WorkItemExpand = "Relations"
	ExpandFields    WorkItemExpand = "Fields"
	ExpandAll       WorkItemExpand = "All"
)

// GetWorkItemOptions configures a single work item fetch.
type GetWorkItemOptions struct {
	// Project scopes the request. Empty uses the default project.
	Project string
	// Expand selects additional data (relations are required for exploration).
	Expand WorkItemExpand
	// AsOf returns the item as of the given timestamp (RFC3339).
	AsOf string
}

// GetWorkItem fetches one work item.
func (c *Client) GetWorkItem(ctx context.Context, id int, opts GetWorkItemOptions) (*model.WorkItem, error) {
	if id <= 0 {
		return nil, fmt.Errorf("invalid work item id %d", id)
	}
	project, err := c.ResolveProject(opts.Project)
	if err != nil {
		return nil, err
	}
	q := url.Values{}
	expand := opts.Expand
	if expand == "" {
		expand = ExpandAll
	}
	q.Set("$expand", string(expand))
	if opts.AsOf != "" {
		q.Set("asOf", opts.AsOf)
	}
	var raw rawWorkItem
	err = c.do(ctx, request{
		project: project,
		apiPath: "wit/workItems/" + strconv.Itoa(id),
		query:   q,
	}, &raw)
	if err != nil {
		return nil, err
	}
	return c.convertWorkItem(&raw, project), nil
}

// GetWorkItems fetches several work items using the batch API. The returned
// map is keyed by id. Items that could not be fetched are reported in the
// error map (which is non-nil only when at least one item failed). A non-nil
// error is returned only when the whole operation failed.
func (c *Client) GetWorkItems(ctx context.Context, ids []int, project string, expand WorkItemExpand) (map[int]*model.WorkItem, map[int]error, error) {
	out := make(map[int]*model.WorkItem, len(ids))
	failed := make(map[int]error)
	if len(ids) == 0 {
		return out, nil, nil
	}
	proj, err := c.ResolveProject(project)
	if err != nil {
		return nil, nil, err
	}
	uniq := dedupeIDs(ids)
	if expand == "" {
		expand = ExpandAll
	}
	for start := 0; start < len(uniq); start += batchChunkSize {
		end := start + batchChunkSize
		if end > len(uniq) {
			end = len(uniq)
		}
		chunk := uniq[start:end]
		body := map[string]any{
			"ids":         chunk,
			"$expand":     string(expand),
			"errorPolicy": "omit",
		}
		var resp struct {
			Count int           `json:"count"`
			Value []rawWorkItem `json:"value"`
		}
		err := c.do(ctx, request{
			method:  "POST",
			project: proj,
			apiPath: "wit/workitemsbatch",
			body:    body,
		}, &resp)
		if err != nil {
			// Fall back to individual fetches so a single bad id does not
			// destroy the whole batch.
			if len(uniq) > 1 && !isContextError(err) {
				c.logf("warn", "batch request failed, falling back to individual fetches", "ids", len(chunk), "error", err.Error())
				for _, id := range chunk {
					wi, ierr := c.GetWorkItem(ctx, id, GetWorkItemOptions{Project: proj, Expand: expand})
					if ierr != nil {
						failed[id] = ierr
						continue
					}
					out[id] = wi
				}
				continue
			}
			return out, failed, err
		}
		seen := make(map[int]bool, len(resp.Value))
		for i := range resp.Value {
			raw := &resp.Value[i]
			seen[raw.ID] = true
			out[raw.ID] = c.convertWorkItem(raw, proj)
		}
		for _, id := range chunk {
			if !seen[id] {
				failed[id] = fmt.Errorf("work item %d was not returned by the batch API (it may not exist or may be inaccessible)", id)
			}
		}
	}
	return out, failed, nil
}

func dedupeIDs(ids []int) []int {
	seen := make(map[int]bool, len(ids))
	out := make([]int, 0, len(ids))
	for _, id := range ids {
		if id <= 0 || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	sort.Ints(out)
	return out
}

func isContextError(err error) bool {
	if err == nil {
		return false
	}
	s := err.Error()
	return strings.Contains(s, "context canceled") || strings.Contains(s, "context deadline exceeded") ||
		strings.Contains(s, "request cancelled")
}

func (c *Client) convertWorkItem(raw *rawWorkItem, project string) *model.WorkItem {
	wi := &model.WorkItem{
		ID:         raw.ID,
		Rev:        raw.Rev,
		Project:    project,
		Fields:     raw.Fields,
		APIVersion: APIVersion,
	}
	if wi.Fields == nil {
		wi.Fields = map[string]any{}
	}
	wi.Type = wi.StringField(model.FieldWorkItemType)
	wi.Title = wi.StringField(model.FieldTitle)
	wi.State = wi.StringField(model.FieldState)
	wi.Reason = wi.StringField(model.FieldReason)
	wi.AreaPath = wi.StringField(model.FieldAreaPath)
	wi.Iteration = wi.StringField(model.FieldIterationPath)
	wi.Tags = wi.StringField(model.FieldTags)
	if p := wi.StringField(model.FieldTeamProject); p != "" {
		wi.Project = p
	}
	wi.WebURL = c.WebURL(wi.Project, wi.ID)
	if len(raw.Relations) > 0 {
		wi.Relations = make([]model.Relation, 0, len(raw.Relations))
		for _, rr := range raw.Relations {
			wi.Relations = append(wi.Relations, c.convertRelation(rr, wi.Project))
		}
	}
	return wi
}

// convertRelation normalizes a raw relation. Work item links are recognized by
// their URL shape; attachments and hyperlinks by the relation reference name.
func (c *Client) convertRelation(rr rawRelation, project string) model.Relation {
	rel := model.Relation{
		Rel:        rr.Rel,
		URL:        rr.URL,
		Attributes: rr.Attributes,
	}
	// Display name attribute is used by Azure DevOps itself for the link name.
	if rr.Attributes != nil {
		if n, ok := rr.Attributes["name"].(string); ok && n != "" {
			rel.Name = n
		}
	}
	lower := strings.ToLower(rr.Rel)
	switch {
	case strings.HasSuffix(lower, "attachedfile"):
		rel.TargetKind = "attachment"
		att := &model.Attachment{}
		if rr.Attributes != nil {
			if n, ok := rr.Attributes["name"].(string); ok {
				att.Name = n
			}
			if s, ok := rr.Attributes["comment"].(string); ok {
				att.Comment = s
			}
			if f, ok := rr.Attributes["resourceSize"].(float64); ok {
				att.Size = int64(f)
				att.HasSize = true
			}
			if s, ok := rr.Attributes["authorizedDate"].(string); ok {
				att.CreatedDate = s
			}
		}
		att.ID = attachmentIDFromURL(rr.URL)
		att.URL = rr.URL
		rel.Attachment = att
	case strings.HasSuffix(lower, "hyperlink"):
		rel.TargetKind = "hyperlink"
	case strings.HasSuffix(lower, "artifactlink"):
		rel.TargetKind = "artifact"
	default:
		rel.TargetKind = "workitem"
	}
	if id := workItemIDFromURL(rr.URL); id > 0 {
		rel.TargetID = id
		rel.TargetKind = "workitem"
	}
	return rel
}

// workItemIDFromURL extracts the id from
// https://dev.azure.com/{org}/{project}/_apis/wit/workItems/{id}.
func workItemIDFromURL(raw string) int {
	u, err := url.Parse(raw)
	if err != nil {
		return 0
	}
	p := strings.TrimSuffix(u.Path, "/")
	lower := strings.ToLower(p)
	idx := strings.LastIndex(lower, "/workitems/")
	if idx < 0 {
		return 0
	}
	idStr := p[idx+len("/workitems/"):]
	if i := strings.IndexAny(idStr, "/?"); i >= 0 {
		idStr = idStr[:i]
	}
	id, err := strconv.Atoi(idStr)
	if err != nil || id <= 0 {
		return 0
	}
	return id
}

// attachmentIDFromURL extracts the attachment guid from
// https://dev.azure.com/{org}/{project}/_apis/wit/attachments/{guid}?fileName=...
func attachmentIDFromURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	p := strings.TrimSuffix(u.Path, "/")
	idx := strings.LastIndex(strings.ToLower(p), "/attachments/")
	if idx < 0 {
		return ""
	}
	return p[idx+len("/attachments/"):]
}

// WorkItemURLs holds the API URLs needed to build an attachment download URL.
func (c *Client) attachmentURL(project, attachmentID, fileName string) string {
	u := *c.baseURL
	path := "/" + c.org
	if project != "" {
		path += "/" + project
	}
	u.Path = path + "/_apis/wit/attachments/" + url.PathEscape(attachmentID)
	q := url.Values{}
	if fileName != "" {
		q.Set("fileName", fileName)
	}
	q.Set("api-version", APIVersion)
	u.RawQuery = q.Encode()
	return u.String()
}

// AttachmentWebURL returns a browser URL for an attachment (informational).
func (c *Client) AttachmentWebURL(project, attachmentID, fileName string) string {
	return c.attachmentURL(project, attachmentID, fileName)
}
