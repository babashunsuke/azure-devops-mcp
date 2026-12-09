// Package mcp registers the Azure DevOps MCP tools on the official Go SDK
// server.
package mcp

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/babashunsuke/azure-devops-mcp/internal/azuredevops"
	"github.com/babashunsuke/azure-devops-mcp/internal/converter"
	"github.com/babashunsuke/azure-devops-mcp/internal/explorer"
	"github.com/babashunsuke/azure-devops-mcp/internal/model"
	"github.com/babashunsuke/azure-devops-mcp/internal/pat"
)

// Tool input types. Field names and jsonschema descriptions are what the LLM
// sees, so they are written for local models: short, explicit, with defaults.

// GetWorkItemInput is the input of get_work_item.
type GetWorkItemInput struct {
	ID                 int      `json:"id" jsonschema:"work item id (required)"`
	Project            string   `json:"project,omitempty" jsonschema:"project name; omit to use the configured default project"`
	OutputFormat       string   `json:"output_format,omitempty" jsonschema:"json or markdown (default markdown)"`
	IncludeComments    bool     `json:"include_comments,omitempty" jsonschema:"also fetch comments"`
	IncludeAttachments bool     `json:"include_attachments,omitempty" jsonschema:"also list attachments (metadata only)"`
	IncludeHistory     bool     `json:"include_history,omitempty" jsonschema:"also fetch the change history"`
	IncludeFields      []string `json:"include_fields,omitempty" jsonschema:"extra field reference names to render (e.g. Custom.FieldName)"`
}

// GetRelatedWorkItemsInput is the input of get_related_work_items.
type GetRelatedWorkItemsInput struct {
	ID                   int      `json:"id" jsonschema:"starting work item id (required)"`
	Project              string   `json:"project,omitempty" jsonschema:"project name; omit to use the configured default project"`
	MaxDepth             int      `json:"max_depth,omitempty" jsonschema:"maximum link hops from the starting item (0 or omitted = server default; -1 = only the item itself)"`
	MaxItems             int      `json:"max_items,omitempty" jsonschema:"maximum number of work items to fetch (0 or omitted = server default)"`
	RelationTypes        []string `json:"relation_types,omitempty" jsonschema:"link types to follow, e.g. Parent, Child, Related, Predecessor, Successor, Duplicate, Duplicate Of, Tested By, Tests. Omit for the default set"`
	ExcludeRelationTypes []string `json:"exclude_relation_types,omitempty" jsonschema:"link types never to follow"`
	Direction            string   `json:"direction,omitempty" jsonschema:"traversal direction: both (default), children or parents"`
	WorkItemTypes        []string `json:"work_item_types,omitempty" jsonschema:"only return these work item types (traversal still passes through other types). Omit for all types"`
	IncludeComments      bool     `json:"include_comments,omitempty" jsonschema:"fetch comments for every returned work item"`
	IncludeAttachments   bool     `json:"include_attachments,omitempty" jsonschema:"list attachments of every returned work item (metadata only)"`
	IncludeHistory       bool     `json:"include_history,omitempty" jsonschema:"fetch change history for every returned work item"`
	IncludeFields        []string `json:"include_fields,omitempty" jsonschema:"extra field reference names to render"`
	OutputFormat         string   `json:"output_format,omitempty" jsonschema:"json or markdown (default markdown)"`
}

// GetWorkItemTreeInput is the input of get_work_item_tree.
type GetWorkItemTreeInput struct {
	ID           int    `json:"id" jsonschema:"starting work item id (required)"`
	Project      string `json:"project,omitempty" jsonschema:"project name; omit to use the configured default project"`
	Direction    string `json:"direction,omitempty" jsonschema:"tree direction: both (default), parents (ancestors) or children (descendants)"`
	MaxDepth     int    `json:"max_depth,omitempty" jsonschema:"maximum tree depth (0 or omitted = server default; -1 = only the starting item)"`
	MaxItems     int    `json:"max_items,omitempty" jsonschema:"maximum number of work items to fetch (0 or omitted = server default)"`
	OutputFormat string `json:"output_format,omitempty" jsonschema:"json or markdown (default markdown)"`
}

// GetWorkItemCommentsInput is the input of get_work_item_comments.
type GetWorkItemCommentsInput struct {
	ID             int    `json:"id" jsonschema:"work item id (required)"`
	Project        string `json:"project,omitempty" jsonschema:"project name; omit to use the configured default project"`
	Top            int    `json:"top,omitempty" jsonschema:"page size requested from Azure DevOps (default 100, max 200)"`
	MaxComments    int    `json:"max_comments,omitempty" jsonschema:"maximum number of comments returned (default all)"`
	IncludeDeleted bool   `json:"include_deleted,omitempty" jsonschema:"include deleted comments"`
	Order          string `json:"order,omitempty" jsonschema:"asc or desc (default asc)"`
	OutputFormat   string `json:"output_format,omitempty" jsonschema:"json or markdown (default markdown)"`
}

// GetWorkItemHistoryInput is the input of get_work_item_history.
type GetWorkItemHistoryInput struct {
	ID                     int    `json:"id" jsonschema:"work item id (required)"`
	Project                string `json:"project,omitempty" jsonschema:"project name; omit to use the configured default project"`
	MaxRevisions           int    `json:"max_revisions,omitempty" jsonschema:"maximum number of revisions returned (default all)"`
	IncludeRelationChanges bool   `json:"include_relation_changes,omitempty" jsonschema:"include added/removed links per revision"`
	OutputFormat           string `json:"output_format,omitempty" jsonschema:"json or markdown (default markdown)"`
}

// GetWorkItemAttachmentsInput is the input of get_work_item_attachments.
type GetWorkItemAttachmentsInput struct {
	ID             int    `json:"id" jsonschema:"work item id (required)"`
	Project        string `json:"project,omitempty" jsonschema:"project name; omit to use the configured default project"`
	IncludeContent bool   `json:"include_content,omitempty" jsonschema:"download and return the content of text attachments (binary content is never returned)"`
	MaxBytes       int64  `json:"max_bytes,omitempty" jsonschema:"maximum attachment size to download in bytes (default from server config)"`
	OutputFormat   string `json:"output_format,omitempty" jsonschema:"json or markdown (default markdown)"`
}

// SearchWorkItemsInput is the input of search_work_items.
type SearchWorkItemsInput struct {
	Project       string   `json:"project,omitempty" jsonschema:"project name; omit to use the configured default project"`
	WorkItemTypes []string `json:"work_item_types,omitempty" jsonschema:"work item types to match, e.g. Bug, Task, User Story"`
	Keyword       string   `json:"keyword,omitempty" jsonschema:"text searched in title and description"`
	State         []string `json:"state,omitempty" jsonschema:"states to match, e.g. Active, Closed"`
	AssignedTo    string   `json:"assigned_to,omitempty" jsonschema:"assignee display name, unique name or @Me"`
	Tags          []string `json:"tags,omitempty" jsonschema:"tags; every tag must be present"`
	AreaPath      string   `json:"area_path,omitempty" jsonschema:"area path (the item must be at or under it)"`
	IterationPath string   `json:"iteration_path,omitempty" jsonschema:"iteration path (the item must be at or under it)"`
	CreatedAfter  string   `json:"created_after,omitempty" jsonschema:"created on/after this date (RFC3339 or YYYY-MM-DD)"`
	CreatedBefore string   `json:"created_before,omitempty" jsonschema:"created on/before this date"`
	ChangedAfter  string   `json:"changed_after,omitempty" jsonschema:"changed on/after this date"`
	ChangedBefore string   `json:"changed_before,omitempty" jsonschema:"changed on/before this date"`
	MaxResults    int      `json:"max_results,omitempty" jsonschema:"maximum number of work items returned (default 50, max 1000)"`
	WIQL          string   `json:"wiql,omitempty" jsonschema:"advanced: a full read-only WIQL SELECT query that replaces the generated query"`
	OutputFormat  string   `json:"output_format,omitempty" jsonschema:"json or markdown (default markdown)"`
}

// ExportWorkItemContextInput is the input of export_work_item_context.
type ExportWorkItemContextInput struct {
	ID                       int      `json:"id" jsonschema:"starting work item id (required)"`
	Project                  string   `json:"project,omitempty" jsonschema:"project name; omit to use the configured default project"`
	MaxDepth                 int      `json:"max_depth,omitempty" jsonschema:"maximum link hops (0 or omitted = server default; -1 = only the starting item)"`
	MaxItems                 int      `json:"max_items,omitempty" jsonschema:"maximum number of work items (0 or omitted = server default)"`
	IncludeParent            *bool    `json:"include_parent,omitempty" jsonschema:"follow links to parents (omit to use the default link set)"`
	IncludeChildren          *bool    `json:"include_children,omitempty" jsonschema:"follow links to children (omit to use the default link set)"`
	IncludeRelated           *bool    `json:"include_related,omitempty" jsonschema:"follow related links (omit to use the default link set)"`
	IncludeDependencies      *bool    `json:"include_dependencies,omitempty" jsonschema:"follow predecessor/successor links (omit to use the default link set)"`
	IncludeTestCases         *bool    `json:"include_test_cases,omitempty" jsonschema:"follow tested-by/tests links (omit to use the default link set)"`
	RelationTypes            []string `json:"relation_types,omitempty" jsonschema:"explicit link types to follow (overrides the include_* flags)"`
	WorkItemTypes            []string `json:"work_item_types,omitempty" jsonschema:"only return these work item types (traversal still passes through others)"`
	IncludeComments          bool     `json:"include_comments,omitempty" jsonschema:"include comments"`
	IncludeAttachments       bool     `json:"include_attachments,omitempty" jsonschema:"include attachment metadata"`
	IncludeAttachmentContent bool     `json:"include_attachment_content,omitempty" jsonschema:"also include the text content of attachments"`
	IncludeHistory           bool     `json:"include_history,omitempty" jsonschema:"include change history"`
	IncludeFields            []string `json:"include_fields,omitempty" jsonschema:"extra field reference names to render"`
	OutputFormat             string   `json:"output_format,omitempty" jsonschema:"json or markdown (default markdown)"`
	MaxOutputChars           int      `json:"max_output_chars,omitempty" jsonschema:"maximum number of output characters (default from server config)"`
}

// Service executes tool logic. It is independent from the MCP transport so it
// can be unit tested directly.
type Service struct {
	Client          *azuredevops.Client
	PATMetadataFile string
	PATRuntime      *pat.Runtime
	// Defaults from configuration.
	MaxDepth           int
	MaxItems           int
	MaxOutputChars     int
	MaxAttachmentBytes int64
	MaxConcurrency     int
	ToolTimeout        time.Duration
	// Now returns the current time (overridable in tests).
	Now func() time.Time
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// maxDepth resolves the effective depth: 0 means "use the server default",
// -1 means "only the starting item" (depth 0).
func (s *Service) maxDepth(v int) int {
	switch {
	case v == 0:
		return s.MaxDepth
	case v < 0:
		return 0
	default:
		return v
	}
}

// maxItems resolves the effective item limit (0 = server default).
func (s *Service) maxItems(v int) int {
	if v > 0 {
		return v
	}
	return s.MaxItems
}

func (s *Service) maxOutput(v int) int {
	if v > 0 {
		return v
	}
	return s.MaxOutputChars
}

func normalizeFormat(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "json":
		return "json"
	default:
		return "markdown"
	}
}

// ---------------------------------------------------------------------------
// get_work_item

// WorkItemDetail is the JSON payload of get_work_item.
type WorkItemDetail struct {
	WorkItem    *model.WorkItem    `json:"work_item"`
	Comments    []model.Comment    `json:"comments,omitempty"`
	CommentNote string             `json:"comments_note,omitempty"`
	Attachments []model.Attachment `json:"attachments,omitempty"`
	History     []model.Revision   `json:"history,omitempty"`
	HistoryNote string             `json:"history_note,omitempty"`
	RetrievedAt string             `json:"retrieved_at"`
	URL         string             `json:"url"`
	Warnings    []string           `json:"warnings,omitempty"`
}

// GetWorkItem implements the get_work_item tool.
func (s *Service) GetWorkItem(ctx context.Context, in GetWorkItemInput) (any, string, error) {
	wi, err := s.Client.GetWorkItem(ctx, in.ID, azuredevops.GetWorkItemOptions{Project: in.Project, Expand: azuredevops.ExpandAll})
	if err != nil {
		return nil, "", err
	}
	detail := &WorkItemDetail{
		WorkItem:    wi,
		RetrievedAt: converter.FormatTimestamp(s.now()),
		URL:         wi.WebURL,
	}
	if in.IncludeComments {
		res, err := s.Client.GetComments(ctx, in.ID, azuredevops.CommentsOptions{Project: in.Project})
		if err != nil {
			detail.Warnings = append(detail.Warnings, "comments could not be fetched: "+err.Error())
		} else {
			detail.Comments = res.Comments
			detail.CommentNote = res.TruncationReason
		}
	}
	if in.IncludeAttachments {
		detail.Attachments = azuredevops.AttachmentsOf(wi)
	}
	if in.IncludeHistory {
		res, err := s.Client.GetHistory(ctx, in.ID, azuredevops.HistoryOptions{Project: in.Project})
		if err != nil {
			detail.Warnings = append(detail.Warnings, "history could not be fetched: "+err.Error())
		} else {
			detail.History = res.Revisions
			detail.HistoryNote = res.TruncationReason
		}
	}
	md := s.renderWorkItemDetail(detail, in)
	if normalizeFormat(in.OutputFormat) == "json" {
		return detail, md, nil
	}
	return detail, md, nil
}

func (s *Service) renderWorkItemDetail(d *WorkItemDetail, in GetWorkItemInput) string {
	var sb strings.Builder
	sb.WriteString(converter.RenderWorkItem(d.WorkItem, converter.Options{CustomFields: in.IncludeFields}))
	if len(d.Attachments) > 0 {
		sb.WriteString(converter.RenderAttachments(d.WorkItem, d.Attachments, 3))
	}
	if in.IncludeComments {
		sb.WriteString(converter.RenderComments(d.WorkItem, d.Comments, d.CommentNote, 3))
	}
	if in.IncludeHistory {
		sb.WriteString(converter.RenderHistory(d.WorkItem, d.History, d.HistoryNote, 3))
	}
	if len(d.Warnings) > 0 {
		sb.WriteString("### Warnings\n\n")
		for _, w := range d.Warnings {
			sb.WriteString("- " + w + "\n")
		}
		sb.WriteString("\n")
	}
	return sb.String()
}

// ---------------------------------------------------------------------------
// exploration based tools

func (s *Service) exploreOptions(in explorationInput) (explorer.Options, error) {
	dir, err := explorer.ParseDirection(in.direction())
	if err != nil {
		return explorer.Options{}, err
	}
	return explorer.Options{
		ID:            in.workItemID(),
		Project:       in.project(),
		MaxDepth:      s.maxDepth(in.depth()),
		MaxItems:      s.maxItems(in.items()),
		Concurrency:   s.MaxConcurrency,
		Include:       in.relationTypes(),
		Exclude:       in.excludeRelationTypes(),
		Direction:     dir,
		WorkItemTypes: in.workItemTypes(),
	}, nil
}

// explorationInput abstracts the two exploration tool inputs.
type explorationInput interface {
	workItemID() int
	project() string
	depth() int
	items() int
	direction() string
	relationTypes() []string
	excludeRelationTypes() []string
	workItemTypes() []string
}

type relatedAdapter struct{ in GetRelatedWorkItemsInput }

func (a relatedAdapter) workItemID() int                { return a.in.ID }
func (a relatedAdapter) project() string                { return a.in.Project }
func (a relatedAdapter) depth() int                     { return a.in.MaxDepth }
func (a relatedAdapter) items() int                     { return a.in.MaxItems }
func (a relatedAdapter) direction() string              { return a.in.Direction }
func (a relatedAdapter) relationTypes() []string        { return a.in.RelationTypes }
func (a relatedAdapter) excludeRelationTypes() []string { return a.in.ExcludeRelationTypes }
func (a relatedAdapter) workItemTypes() []string        { return a.in.WorkItemTypes }

// ExplorationOutput is the JSON payload of exploration tools.
type ExplorationOutput struct {
	Root               *model.WorkItem                          `json:"root,omitempty"`
	WorkItems          []*model.WorkItem                        `json:"work_items"`
	Counts             map[string]int                           `json:"counts_by_type"`
	Total              int                                      `json:"total_count"`
	Edges              []explorer.Edge                          `json:"edges"`
	Cycles             [][]int                                  `json:"cycles,omitempty"`
	DepthLimited       []int                                    `json:"depth_limited,omitempty"`
	ItemLimited        []int                                    `json:"item_limited,omitempty"`
	TypeFiltered       []int                                    `json:"type_filtered,omitempty"`
	Failed             map[int]string                           `json:"failed,omitempty"`
	Warnings           []string                                 `json:"warnings,omitempty"`
	Comments           map[int][]model.Comment                  `json:"comments,omitempty"`
	Attachments        map[int][]model.Attachment               `json:"attachments,omitempty"`
	AttachmentContents map[int][]*azuredevops.AttachmentContent `json:"attachment_contents,omitempty"`
	History            map[int][]model.Revision                 `json:"history,omitempty"`
	RetrievedAt        string                                   `json:"retrieved_at"`
	Organization       string                                   `json:"organization"`
	Project            string                                   `json:"project,omitempty"`
	Limits             map[string]int                           `json:"limits"`
	Truncated          bool                                     `json:"truncated"`
	TruncationNote     string                                   `json:"truncation_note,omitempty"`
	Partial            bool                                     `json:"partial"`
}

// GetRelatedWorkItems implements the get_related_work_items tool.
func (s *Service) GetRelatedWorkItems(ctx context.Context, in GetRelatedWorkItemsInput) (any, string, error) {
	opts, err := s.exploreOptions(relatedAdapter{in})
	if err != nil {
		return nil, "", err
	}
	res, err := explorer.Explore(ctx, s.Client, opts)
	if err != nil {
		return nil, "", err
	}
	out := s.buildExplorationOutput(res, opts)
	if in.IncludeComments {
		s.collectComments(ctx, res, out, in.Project)
	}
	if in.IncludeAttachments {
		s.collectAttachments(res, out)
	}
	if in.IncludeHistory {
		s.collectHistory(ctx, res, out, in.Project)
	}
	md := s.renderExploration(res, out, renderConfig{
		IncludeFields:      in.IncludeFields,
		MaxOutputChars:     s.MaxOutputChars,
		IncludeComments:    in.IncludeComments,
		IncludeAttachments: in.IncludeAttachments,
		IncludeHistory:     in.IncludeHistory,
	})
	if normalizeFormat(in.OutputFormat) == "json" {
		return out, md, nil
	}
	return out, md, nil
}

// GetWorkItemTree implements the get_work_item_tree tool.
func (s *Service) GetWorkItemTree(ctx context.Context, in GetWorkItemTreeInput) (any, string, error) {
	dir, err := explorer.ParseDirection(in.Direction)
	if err != nil {
		return nil, "", err
	}
	var include []string
	switch dir {
	case explorer.DirectionParents:
		include = []string{"Parent"}
	case explorer.DirectionChildren:
		include = []string{"Child"}
	default:
		include = []string{"Parent", "Child"}
	}
	opts := explorer.Options{
		ID:          in.ID,
		Project:     in.Project,
		MaxDepth:    s.maxDepth(in.MaxDepth),
		MaxItems:    s.maxItems(in.MaxItems),
		Concurrency: s.MaxConcurrency,
		Include:     include,
		Direction:   dir,
	}
	res, err := explorer.Explore(ctx, s.Client, opts)
	if err != nil {
		return nil, "", err
	}
	out := s.buildExplorationOutput(res, opts)
	var sb strings.Builder
	fmt.Fprintf(&sb, "# Work item tree for #%d (%s)\n\n", in.ID, dir)
	sb.WriteString(s.renderTree(res))
	sb.WriteString("\n")
	md := sb.String() + s.renderExplorationSummary(res, out)
	if truncated, ok := converter.TruncateMarkdown(md, s.MaxOutputChars); ok {
		md = truncated + fmt.Sprintf("\n\n> Output truncated at %d characters. Increase MAX_OUTPUT_CHARS to see more.\n", s.MaxOutputChars)
		out.Truncated = true
		out.TruncationNote = fmt.Sprintf("output truncated at %d characters", s.MaxOutputChars)
	}
	if normalizeFormat(in.OutputFormat) == "json" {
		return out, md, nil
	}
	return out, md, nil
}

func (s *Service) buildExplorationOutput(res *explorer.Result, opts explorer.Options) *ExplorationOutput {
	g := res.Graph
	out := &ExplorationOutput{
		Counts:       g.CountByType(),
		Edges:        g.Edges,
		Cycles:       g.Cycles,
		DepthLimited: g.DepthLimited,
		ItemLimited:  g.ItemLimited,
		TypeFiltered: g.TypeFiltered,
		Failed:       g.Failed,
		Warnings:     res.Warnings,
		RetrievedAt:  converter.FormatTimestamp(s.now()),
		Organization: s.Client.Organization(),
		Project:      opts.Project,
		Partial:      res.Partial,
		Limits: map[string]int{
			"max_depth": opts.MaxDepth,
			"max_items": opts.MaxItems,
		},
	}
	for _, id := range g.CollectedIDs() {
		n := g.Nodes[id]
		if n == nil || n.WorkItem == nil {
			continue
		}
		if id == g.RootID {
			out.Root = n.WorkItem
		}
		out.WorkItems = append(out.WorkItems, n.WorkItem)
	}
	out.Total = len(out.WorkItems)
	if out.Edges == nil {
		out.Edges = []explorer.Edge{}
	}
	return out
}

// collectComments fetches the comments of every collected work item.
//
// The requests run in parallel up to MaxConcurrency because comment fetching is
// one API call per work item and a deep exploration can easily cover dozens of
// items. Results are written under a mutex so the maps stay consistent.
func (s *Service) collectComments(ctx context.Context, res *explorer.Result, out *ExplorationOutput, project string) {
	out.Comments = map[int][]model.Comment{}
	ids := res.Graph.CollectedIDs()
	var (
		mu        sync.Mutex
		wg        sync.WaitGroup
		sem       = make(chan struct{}, maxInt(s.MaxConcurrency, 1))
		cancelled bool
	)
	for _, id := range ids {
		if ctx.Err() != nil {
			cancelled = true
			break
		}
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			r, err := s.Client.GetComments(ctx, id, azuredevops.CommentsOptions{Project: project})
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				recordFailure(out, id, "comments: "+err.Error())
				return
			}
			out.Comments[id] = r.Comments
			if r.TruncationReason != "" {
				out.Warnings = append(out.Warnings, fmt.Sprintf("comments of #%d: %s", id, r.TruncationReason))
			}
		}(id)
	}
	wg.Wait()
	if cancelled || ctx.Err() != nil {
		out.Warnings = append(out.Warnings, "comment collection stopped early: "+contextReason(ctx))
	}
}

func (s *Service) collectAttachments(res *explorer.Result, out *ExplorationOutput) {
	out.Attachments = map[int][]model.Attachment{}
	for _, id := range res.Graph.CollectedIDs() {
		n := res.Graph.Nodes[id]
		if n == nil || n.WorkItem == nil {
			continue
		}
		atts := azuredevops.AttachmentsOf(n.WorkItem)
		if len(atts) > 0 {
			out.Attachments[id] = atts
		}
	}
}

// collectHistory fetches the revision history of every collected work item,
// in parallel up to MaxConcurrency.
func (s *Service) collectHistory(ctx context.Context, res *explorer.Result, out *ExplorationOutput, project string) {
	out.History = map[int][]model.Revision{}
	ids := res.Graph.CollectedIDs()
	var (
		mu        sync.Mutex
		wg        sync.WaitGroup
		sem       = make(chan struct{}, maxInt(s.MaxConcurrency, 1))
		cancelled bool
	)
	for _, id := range ids {
		if ctx.Err() != nil {
			cancelled = true
			break
		}
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			r, err := s.Client.GetHistory(ctx, id, azuredevops.HistoryOptions{Project: project})
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				recordFailure(out, id, "history: "+err.Error())
				return
			}
			out.History[id] = r.Revisions
			if r.TruncationReason != "" {
				out.Warnings = append(out.Warnings, fmt.Sprintf("history of #%d: %s", id, r.TruncationReason))
			}
		}(id)
	}
	wg.Wait()
	if cancelled || ctx.Err() != nil {
		out.Warnings = append(out.Warnings, "history collection stopped early: "+contextReason(ctx))
	}
}

// recordFailure notes a partial failure without discarding an earlier reason
// for the same work item.
func recordFailure(out *ExplorationOutput, id int, reason string) {
	if out.Failed == nil {
		out.Failed = map[int]string{}
	}
	if prev, ok := out.Failed[id]; ok && prev != "" {
		out.Failed[id] = prev + "; " + reason
	} else {
		out.Failed[id] = reason
	}
	out.Partial = true
}

// contextReason renders the cancellation reason.
func contextReason(ctx context.Context) string {
	if err := ctx.Err(); err != nil {
		return err.Error()
	}
	return "cancelled"
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

type renderConfig struct {
	IncludeFields            []string
	MaxOutputChars           int
	IncludeComments          bool
	IncludeAttachments       bool
	IncludeAttachmentContent bool
	IncludeHistory           bool
}

// renderExploration renders an exploration as Markdown.
func (s *Service) renderExploration(res *explorer.Result, out *ExplorationOutput, cfg renderConfig) string {
	var sb strings.Builder
	g := res.Graph
	sb.WriteString("# Azure DevOps work item context\n\n")
	if out.Root != nil {
		sb.WriteString("## Root work item\n\n")
		sb.WriteString(converter.RenderWorkItem(out.Root, converter.Options{CustomFields: cfg.IncludeFields}))
	}
	sb.WriteString("## Related work items\n\n")
	if len(out.WorkItems) <= 1 {
		sb.WriteString("_No related work items were collected._\n\n")
	}
	for _, wi := range out.WorkItems {
		if out.Root != nil && wi.ID == out.Root.ID {
			continue
		}
		node := g.Nodes[wi.ID]
		depth := 0
		if node != nil {
			depth = node.Depth
		}
		fmt.Fprintf(&sb, "### Depth %d\n\n", depth)
		sb.WriteString(converter.RenderWorkItem(wi, converter.Options{CustomFields: cfg.IncludeFields}))
	}
	sb.WriteString("## Relationships\n\n")
	sb.WriteString(renderEdges(g, res.RelationIndex))
	if cfg.IncludeAttachments && len(out.Attachments) > 0 {
		sb.WriteString("## Attachments\n\n")
		ids := sortedIntKeys(out.Attachments)
		for _, id := range ids {
			wi := g.Nodes[id].WorkItem
			sb.WriteString(converter.RenderAttachments(wi, out.Attachments[id], 3))
		}
	}
	if cfg.IncludeAttachmentContent && len(out.AttachmentContents) > 0 {
		sb.WriteString("## Attachment contents\n\n")
		ids := sortedIntKeys(out.AttachmentContents)
		for _, id := range ids {
			fmt.Fprintf(&sb, "### Work item #%d\n\n", id)
			for _, c := range out.AttachmentContents[id] {
				fmt.Fprintf(&sb, "#### %s\n\n", c.Name)
				if !c.IsText {
					fmt.Fprintf(&sb, "_%s_\n\n", c.Note)
					continue
				}
				fence := "```"
				for strings.Contains(c.Content, fence) {
					fence += "`"
				}
				fmt.Fprintf(&sb, "%s\n%s\n%s\n\n", fence, c.Content, fence)
				if c.Note != "" {
					fmt.Fprintf(&sb, "_%s_\n\n", c.Note)
				}
			}
		}
	}
	if cfg.IncludeComments && len(out.Comments) > 0 {
		sb.WriteString("## Comments\n\n")
		for _, id := range sortedIntKeys(out.Comments) {
			node := g.Nodes[id]
			if node == nil || node.WorkItem == nil {
				continue
			}
			sb.WriteString(converter.RenderComments(node.WorkItem, out.Comments[id], "", 3))
		}
	}
	if cfg.IncludeHistory && len(out.History) > 0 {
		sb.WriteString("## Change history\n\n")
		for _, id := range sortedIntKeys(out.History) {
			node := g.Nodes[id]
			if node == nil || node.WorkItem == nil {
				continue
			}
			sb.WriteString(converter.RenderHistory(node.WorkItem, out.History[id], "", 3))
		}
	}
	sb.WriteString(s.renderExplorationSummary(res, out))
	text := sb.String()
	if cfg.MaxOutputChars > 0 {
		if truncated, ok := converter.TruncateMarkdown(text, cfg.MaxOutputChars); ok {
			text = truncated + fmt.Sprintf("\n\n> Output truncated at %d characters. Increase max_output_chars or reduce max_depth / max_items to see more.\n", cfg.MaxOutputChars)
			out.Truncated = true
			out.TruncationNote = fmt.Sprintf("output truncated at %d characters", cfg.MaxOutputChars)
		}
	}
	return text
}

func (s *Service) renderExplorationSummary(res *explorer.Result, out *ExplorationOutput) string {
	var sb strings.Builder
	sb.WriteString("## Retrieval summary\n\n")
	fmt.Fprintf(&sb, "- Organization: %s\n", out.Organization)
	if out.Project != "" {
		fmt.Fprintf(&sb, "- Project: %s\n", out.Project)
	}
	fmt.Fprintf(&sb, "- Retrieved at: %s\n", out.RetrievedAt)
	fmt.Fprintf(&sb, "- Source URL: %s\n", s.Client.WebURL(out.Project, res.Graph.RootID))
	fmt.Fprintf(&sb, "- Work items retrieved: %d\n", out.Total)
	types := make([]string, 0, len(out.Counts))
	for t := range out.Counts {
		types = append(types, t)
	}
	sort.Strings(types)
	for _, t := range types {
		fmt.Fprintf(&sb, "  - %s: %d\n", t, out.Counts[t])
	}
	fmt.Fprintf(&sb, "- Exploration limits: max_depth=%d, max_items=%d\n", out.Limits["max_depth"], out.Limits["max_items"])
	if len(out.Cycles) > 0 {
		fmt.Fprintf(&sb, "- Cycles detected: %d\n", len(out.Cycles))
		for _, c := range out.Cycles {
			sb.WriteString("  - " + joinIDs(c, " → ") + "\n")
		}
	}
	if len(out.DepthLimited) > 0 {
		fmt.Fprintf(&sb, "- Not expanded because max_depth was reached: %s\n", joinIDs(out.DepthLimited, ", "))
	}
	if len(out.ItemLimited) > 0 {
		fmt.Fprintf(&sb, "- Not fetched because max_items was reached: %s\n", joinIDs(out.ItemLimited, ", "))
	}
	if len(out.TypeFiltered) > 0 {
		fmt.Fprintf(&sb, "- Traversed but excluded by the work item type filter: %s\n", joinIDs(out.TypeFiltered, ", "))
	}
	if len(out.Failed) > 0 {
		sb.WriteString("- Items that could not be retrieved:\n")
		keys := make([]int, 0, len(out.Failed))
		for id := range out.Failed {
			keys = append(keys, id)
		}
		sort.Ints(keys)
		for _, id := range keys {
			fmt.Fprintf(&sb, "  - #%d: %s\n", id, out.Failed[id])
		}
	}
	for _, w := range out.Warnings {
		fmt.Fprintf(&sb, "- Warning: %s\n", w)
	}
	if out.Truncated {
		fmt.Fprintf(&sb, "- Output was truncated: %s\n", out.TruncationNote)
	}
	if out.Partial {
		sb.WriteString("- Result is PARTIAL: some items could not be retrieved (see above).\n")
	}
	sb.WriteString("\n")
	return sb.String()
}

func renderEdges(g *explorer.Graph, idx *azuredevops.RelationTypeIndex) string {
	if len(g.Edges) == 0 {
		return "_No links were traversed._\n\n"
	}
	edges := append([]explorer.Edge{}, g.Edges...)
	sort.Slice(edges, func(i, j int) bool {
		if edges[i].From != edges[j].From {
			return edges[i].From < edges[j].From
		}
		if edges[i].To != edges[j].To {
			return edges[i].To < edges[j].To
		}
		return edges[i].Rel < edges[j].Rel
	})
	var sb strings.Builder
	for _, e := range edges {
		label := e.Name
		if label == "" && idx != nil {
			label = idx.Name(e.Rel)
		}
		fmt.Fprintf(&sb, "- #%d --%s (%s)--> #%d\n", e.From, label, e.Rel, e.To)
	}
	sb.WriteString("\n")
	return sb.String()
}

func (s *Service) renderTree(res *explorer.Result) string {
	g := res.Graph
	// Build parent→children maps for hierarchy links only.
	children := map[int][]explorer.Edge{}
	parents := map[int][]explorer.Edge{}
	for _, e := range g.Edges {
		switch {
		case strings.HasSuffix(e.Rel, "-Forward"):
			children[e.From] = append(children[e.From], e)
		case strings.HasSuffix(e.Rel, "-Reverse"):
			// The edge goes child -> parent: the child (e.From) has parent
			// e.To, so index it by the child.
			parents[e.From] = append(parents[e.From], e)
		}
	}
	var sb strings.Builder
	// Ancestors first: walk up using the reverse (parent) edges, stopping on a
	// cycle or when no parent remains.
	ancestors := []int{}
	visited := map[int]bool{g.RootID: true}
	cur := g.RootID
	for len(ancestors) < 50 {
		ps := parents[cur]
		if len(ps) == 0 {
			break
		}
		sort.Slice(ps, func(i, j int) bool { return ps[i].To < ps[j].To })
		next := ps[0].To
		if visited[next] {
			break
		}
		visited[next] = true
		ancestors = append(ancestors, next)
		cur = next
	}
	// Ancestors are printed top-down as an indented chain above the root.
	for i := len(ancestors) - 1; i >= 0; i-- {
		sb.WriteString(strings.Repeat("  ", len(ancestors)-1-i))
		sb.WriteString(treeLine(g, ancestors[i]) + "\n")
	}
	base := len(ancestors)
	var walk func(id, indent int, seen map[int]bool)
	walk = func(id, indent int, seen map[int]bool) {
		sb.WriteString(strings.Repeat("  ", indent))
		sb.WriteString(treeLine(g, id) + "\n")
		if seen[id] {
			return
		}
		seen[id] = true
		cs := children[id]
		sort.Slice(cs, func(i, j int) bool { return cs[i].To < cs[j].To })
		for _, e := range cs {
			walk(e.To, indent+1, seen)
		}
	}
	walk(g.RootID, base, map[int]bool{})
	return sb.String()
}

func treeLine(g *explorer.Graph, id int) string {
	n := g.Nodes[id]
	if n == nil || n.WorkItem == nil {
		reason := g.Failed[id]
		if reason == "" {
			reason = "not retrieved"
		}
		return fmt.Sprintf("- #%d (%s)", id, reason)
	}
	return fmt.Sprintf("- #%d [%s] %s (%s)", n.WorkItem.ID, n.WorkItem.Type, n.WorkItem.Title, n.WorkItem.State)
}

func sortedIntKeys[T any](m map[int]T) []int {
	keys := make([]int, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Ints(keys)
	return keys
}

func joinIDs(ids []int, sep string) string {
	parts := make([]string, 0, len(ids))
	for _, id := range ids {
		parts = append(parts, "#"+strconv.Itoa(id))
	}
	return strings.Join(parts, sep)
}

// ---------------------------------------------------------------------------
// comments / history / attachments / search

// CommentsOutput is the JSON payload of get_work_item_comments.
type CommentsOutput struct {
	WorkItemID       int             `json:"work_item_id"`
	URL              string          `json:"url"`
	Comments         []model.Comment `json:"comments"`
	TotalCount       int             `json:"total_count"`
	Pages            int             `json:"pages"`
	Truncated        bool            `json:"truncated"`
	TruncationReason string          `json:"truncation_reason,omitempty"`
	RetrievedAt      string          `json:"retrieved_at"`
}

// GetComments implements the get_work_item_comments tool.
func (s *Service) GetComments(ctx context.Context, in GetWorkItemCommentsInput) (any, string, error) {
	res, err := s.Client.GetComments(ctx, in.ID, azuredevops.CommentsOptions{
		Project:        in.Project,
		Top:            in.Top,
		MaxComments:    in.MaxComments,
		IncludeDeleted: in.IncludeDeleted,
		Order:          in.Order,
	})
	if err != nil {
		return nil, "", err
	}
	out := &CommentsOutput{
		WorkItemID:       in.ID,
		URL:              s.Client.WebURL(in.Project, in.ID),
		Comments:         res.Comments,
		TotalCount:       res.TotalCount,
		Pages:            res.Pages,
		Truncated:        res.Truncated,
		TruncationReason: res.TruncationReason,
		RetrievedAt:      converter.FormatTimestamp(s.now()),
	}
	if out.Comments == nil {
		out.Comments = []model.Comment{}
	}
	wi := &model.WorkItem{ID: in.ID}
	md := converter.RenderComments(wi, out.Comments, out.TruncationReason, 2)
	md += fmt.Sprintf("_total: %d, pages fetched: %d, retrieved at %s_\n", out.TotalCount, out.Pages, out.RetrievedAt)
	if normalizeFormat(in.OutputFormat) == "json" {
		return out, md, nil
	}
	return out, md, nil
}

// HistoryOutput is the JSON payload of get_work_item_history.
type HistoryOutput struct {
	WorkItemID       int              `json:"work_item_id"`
	URL              string           `json:"url"`
	Revisions        []model.Revision `json:"revisions"`
	Truncated        bool             `json:"truncated"`
	TruncationReason string           `json:"truncation_reason,omitempty"`
	RetrievedAt      string           `json:"retrieved_at"`
}

// GetHistory implements the get_work_item_history tool.
func (s *Service) GetHistory(ctx context.Context, in GetWorkItemHistoryInput) (any, string, error) {
	res, err := s.Client.GetHistory(ctx, in.ID, azuredevops.HistoryOptions{
		Project:                in.Project,
		MaxRevisions:           in.MaxRevisions,
		IncludeRelationChanges: in.IncludeRelationChanges,
	})
	if err != nil {
		return nil, "", err
	}
	out := &HistoryOutput{
		WorkItemID:       in.ID,
		URL:              s.Client.WebURL(in.Project, in.ID),
		Revisions:        res.Revisions,
		Truncated:        res.Truncated,
		TruncationReason: res.TruncationReason,
		RetrievedAt:      converter.FormatTimestamp(s.now()),
	}
	if out.Revisions == nil {
		out.Revisions = []model.Revision{}
	}
	wi := &model.WorkItem{ID: in.ID}
	md := converter.RenderHistory(wi, out.Revisions, out.TruncationReason, 2)
	md += fmt.Sprintf("_retrieved at %s_\n", out.RetrievedAt)
	if normalizeFormat(in.OutputFormat) == "json" {
		return out, md, nil
	}
	return out, md, nil
}

// AttachmentsOutput is the JSON payload of get_work_item_attachments.
type AttachmentsOutput struct {
	WorkItemID  int                              `json:"work_item_id"`
	URL         string                           `json:"url"`
	Attachments []model.Attachment               `json:"attachments"`
	Contents    []*azuredevops.AttachmentContent `json:"contents,omitempty"`
	Warnings    []string                         `json:"warnings,omitempty"`
	RetrievedAt string                           `json:"retrieved_at"`
}

// GetAttachments implements the get_work_item_attachments tool.
func (s *Service) GetAttachments(ctx context.Context, in GetWorkItemAttachmentsInput) (any, string, error) {
	atts, err := s.Client.ListAttachments(ctx, in.ID, in.Project)
	if err != nil {
		return nil, "", err
	}
	out := &AttachmentsOutput{
		WorkItemID:  in.ID,
		URL:         s.Client.WebURL(in.Project, in.ID),
		Attachments: atts,
		RetrievedAt: converter.FormatTimestamp(s.now()),
	}
	if out.Attachments == nil {
		out.Attachments = []model.Attachment{}
	}
	maxBytes := in.MaxBytes
	if maxBytes <= 0 {
		maxBytes = s.MaxAttachmentBytes
	}
	if in.IncludeContent {
		for _, a := range atts {
			if err := ctx.Err(); err != nil {
				return nil, "", err
			}
			if !azuredevops.IsTextFile(a.Name) {
				out.Warnings = append(out.Warnings, fmt.Sprintf("%s: binary attachment, content not returned", a.Name))
				continue
			}
			c, err := s.Client.DownloadAttachment(ctx, in.Project, a.ID, a.Name, maxBytes)
			if err != nil {
				out.Warnings = append(out.Warnings, fmt.Sprintf("%s: %v", a.Name, err))
				continue
			}
			out.Contents = append(out.Contents, c)
		}
	}
	wi := &model.WorkItem{ID: in.ID}
	md := converter.RenderAttachments(wi, out.Attachments, 2)
	if len(out.Contents) > 0 {
		md += "## Attachment contents\n\n"
		for _, c := range out.Contents {
			md += fmt.Sprintf("### %s\n\n", c.Name)
			if !c.IsText {
				md += fmt.Sprintf("_%s_\n\n", c.Note)
				continue
			}
			fence := "```"
			for strings.Contains(c.Content, fence) {
				fence += "`"
			}
			md += fence + "\n" + c.Content + "\n" + fence + "\n\n"
			if c.Note != "" {
				md += "_" + c.Note + "_\n\n"
			}
		}
	}
	if len(out.Warnings) > 0 {
		md += "## Warnings\n\n"
		for _, w := range out.Warnings {
			md += "- " + w + "\n"
		}
	}
	if normalizeFormat(in.OutputFormat) == "json" {
		return out, md, nil
	}
	return out, md, nil
}

// SearchOutput is the JSON payload of search_work_items.
type SearchOutput struct {
	Results     []model.SearchResult    `json:"results"`
	Total       int                     `json:"total_count"`
	Search      *azuredevops.SearchInfo `json:"search"`
	RetrievedAt string                  `json:"retrieved_at"`
}

// SearchWorkItems implements the search_work_items tool.
func (s *Service) SearchWorkItems(ctx context.Context, in SearchWorkItemsInput) (any, string, error) {
	parseDate := func(field, v string) (time.Time, error) {
		v = strings.TrimSpace(v)
		if v == "" {
			return time.Time{}, nil
		}
		if t, ok := model.ParseTime(v); ok {
			return t, nil
		}
		return time.Time{}, fmt.Errorf("%s: invalid date %q (use RFC3339 or YYYY-MM-DD)", field, v)
	}
	createdAfter, err := parseDate("created_after", in.CreatedAfter)
	if err != nil {
		return nil, "", err
	}
	createdBefore, err := parseDate("created_before", in.CreatedBefore)
	if err != nil {
		return nil, "", err
	}
	changedAfter, err := parseDate("changed_after", in.ChangedAfter)
	if err != nil {
		return nil, "", err
	}
	changedBefore, err := parseDate("changed_before", in.ChangedBefore)
	if err != nil {
		return nil, "", err
	}
	maxResults := in.MaxResults
	if maxResults <= 0 {
		maxResults = 50
	}
	results, info, err := s.Client.SearchWorkItems(ctx, azuredevops.SearchQuery{
		Project:       in.Project,
		WorkItemTypes: in.WorkItemTypes,
		Keyword:       in.Keyword,
		States:        in.State,
		AssignedTo:    in.AssignedTo,
		Tags:          in.Tags,
		AreaPath:      in.AreaPath,
		IterationPath: in.IterationPath,
		CreatedAfter:  createdAfter,
		CreatedBefore: createdBefore,
		ChangedAfter:  changedAfter,
		ChangedBefore: changedBefore,
		MaxResults:    maxResults,
		Top:           maxResults,
		RawWIQL:       in.WIQL,
	})
	if err != nil {
		return nil, "", err
	}
	out := &SearchOutput{Results: results, Total: len(results), Search: info, RetrievedAt: converter.FormatTimestamp(s.now())}
	if out.Results == nil {
		out.Results = []model.SearchResult{}
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "# Search results (%d)\n\n", out.Total)
	if out.Total == 0 {
		sb.WriteString("_No work items matched._\n\n")
	}
	for _, r := range out.Results {
		url := s.Client.WebURL(info.Project, r.ID)
		fmt.Fprintf(&sb, "- #%d [%s] %s (%s) — %s\n", r.ID, r.Type, r.Title, r.State, url)
	}
	if info.TruncatedByTop || info.TruncatedByWIQL {
		sb.WriteString("\n_Results were truncated by max_results._\n")
	}
	sb.WriteString("\nWIQL: `" + strings.ReplaceAll(info.WIQL, "`", "'") + "`\n")
	if normalizeFormat(in.OutputFormat) == "json" {
		return out, sb.String(), nil
	}
	return out, sb.String(), nil
}

// ---------------------------------------------------------------------------
// export_work_item_context

// ExportOutput is the JSON payload of export_work_item_context.
type ExportOutput struct {
	ExplorationOutput
	Context *ContextSummary `json:"context"`
}

// ContextSummary describes the provenance of an export.
type ContextSummary struct {
	RootID       int            `json:"root_id"`
	Organization string         `json:"organization"`
	Project      string         `json:"project,omitempty"`
	URL          string         `json:"url"`
	RetrievedAt  string         `json:"retrieved_at"`
	Total        int            `json:"total_work_items"`
	Counts       map[string]int `json:"counts_by_type"`
}

// ExportContext implements the export_work_item_context tool.
func (s *Service) ExportContext(ctx context.Context, in ExportWorkItemContextInput) (any, string, error) {
	dir, err := explorer.ParseDirection("")
	if err != nil {
		return nil, "", err
	}
	opts := explorer.Options{
		ID:            in.ID,
		Project:       in.Project,
		MaxDepth:      s.maxDepth(in.MaxDepth),
		MaxItems:      s.maxItems(in.MaxItems),
		Concurrency:   s.MaxConcurrency,
		Include:       in.RelationTypes,
		Direction:     dir,
		WorkItemTypes: in.WorkItemTypes,
		// nil means "use the default link set"; false disables the group.
		IncludeParent:       in.IncludeParent,
		IncludeChildren:     in.IncludeChildren,
		IncludeRelated:      in.IncludeRelated,
		IncludeDependencies: in.IncludeDependencies,
		IncludeTestCases:    in.IncludeTestCases,
	}
	res, err := explorer.Explore(ctx, s.Client, opts)
	if err != nil {
		return nil, "", err
	}
	out := s.buildExplorationOutput(res, opts)
	if in.IncludeComments {
		s.collectComments(ctx, res, out, in.Project)
	}
	if in.IncludeAttachments {
		s.collectAttachments(res, out)
	}
	if in.IncludeAttachments && in.IncludeAttachmentContent {
		out.AttachmentContents = map[int][]*azuredevops.AttachmentContent{}
		for _, id := range sortedIntKeys(out.Attachments) {
			for _, a := range out.Attachments[id] {
				if err := ctx.Err(); err != nil {
					return nil, "", err
				}
				if !azuredevops.IsTextFile(a.Name) {
					out.Warnings = append(out.Warnings, fmt.Sprintf("#%d %s: binary attachment, content not returned (metadata only)", id, a.Name))
					continue
				}
				c, err := s.Client.DownloadAttachment(ctx, in.Project, a.ID, a.Name, s.MaxAttachmentBytes)
				if err != nil {
					out.Warnings = append(out.Warnings, fmt.Sprintf("#%d %s: %v", id, a.Name, err))
					continue
				}
				out.AttachmentContents[id] = append(out.AttachmentContents[id], c)
			}
		}
	}
	if in.IncludeHistory {
		s.collectHistory(ctx, res, out, in.Project)
	}
	maxChars := s.maxOutput(in.MaxOutputChars)
	md := s.renderExploration(res, out, renderConfig{
		IncludeFields:            in.IncludeFields,
		MaxOutputChars:           maxChars,
		IncludeComments:          in.IncludeComments,
		IncludeAttachments:       in.IncludeAttachments,
		IncludeAttachmentContent: in.IncludeAttachmentContent,
		IncludeHistory:           in.IncludeHistory,
	})
	export := &ExportOutput{
		ExplorationOutput: *out,
		Context: &ContextSummary{
			RootID:       in.ID,
			Organization: out.Organization,
			Project:      out.Project,
			URL:          s.Client.WebURL(out.Project, in.ID),
			RetrievedAt:  out.RetrievedAt,
			Total:        out.Total,
			Counts:       out.Counts,
		},
	}
	if normalizeFormat(in.OutputFormat) == "json" {
		return export, md, nil
	}
	return export, md, nil
}
