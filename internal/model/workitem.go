// Package model contains transport-agnostic data types that are shared by the
// Azure DevOps client, the exploration engine and the MCP tool layer.
//
// The types are deliberately close to the Azure DevOps REST representation
// (field reference names are preserved) so that no information is lost or
// silently re-interpreted. Human friendly rendering happens in the converter
// package.
package model

import (
	"sort"
	"strconv"
	"strings"
	"time"
)

// Well known Azure DevOps field reference names.
const (
	FieldID               = "System.Id"
	FieldWorkItemType     = "System.WorkItemType"
	FieldTitle            = "System.Title"
	FieldDescription      = "System.Description"
	FieldState            = "System.State"
	FieldReason           = "System.Reason"
	FieldAssignedTo       = "System.AssignedTo"
	FieldCreatedBy        = "System.CreatedBy"
	FieldCreatedDate      = "System.CreatedDate"
	FieldChangedBy        = "System.ChangedBy"
	FieldChangedDate      = "System.ChangedDate"
	FieldPriority         = "Microsoft.VSTS.Common.Priority"
	FieldSeverity         = "Microsoft.VSTS.Common.Severity"
	FieldTags             = "System.Tags"
	FieldAreaPath         = "System.AreaPath"
	FieldIterationPath    = "System.IterationPath"
	FieldReproSteps       = "Microsoft.VSTS.TCM.ReproSteps"
	FieldAcceptance       = "Microsoft.VSTS.Common.AcceptanceCriteria"
	FieldSystemInfo       = "Microsoft.VSTS.TCM.SystemInfo"
	FieldHistory          = "System.History"
	FieldCommentCount     = "System.CommentCount"
	FieldBoardColumn      = "System.BoardColumn"
	FieldTeamProject      = "System.TeamProject"
	FieldRev              = "System.Rev"
	FieldWatermark        = "System.Watermark"
	FieldActivatedDate    = "Microsoft.VSTS.Common.ActivatedDate"
	FieldResolvedDate     = "Microsoft.VSTS.Common.ResolvedDate"
	FieldClosedDate       = "Microsoft.VSTS.Common.ClosedDate"
	FieldStateChangeDate  = "Microsoft.VSTS.Common.StateChangeDate"
	FieldStackRank        = "Microsoft.VSTS.Common.StackRank"
	FieldEffort           = "Microsoft.VSTS.Scheduling.Effort"
	FieldRemainingWork    = "Microsoft.VSTS.Scheduling.RemainingWork"
	FieldStoryPoints      = "Microsoft.VSTS.Scheduling.StoryPoints"
	FieldIntegrationBuild = "Microsoft.VSTS.Build.IntegrationBuild"
)

// Well known HTML rich-text fields. Their values are converted to Markdown.
var RichTextFieldNames = map[string]bool{
	FieldDescription:           true,
	FieldReproSteps:            true,
	FieldAcceptance:            true,
	FieldSystemInfo:            true,
	FieldHistory:               true,
	"Microsoft.VSTS.TCM.Steps": true,
}

// Identity is an Azure DevOps identity (user or group).
type Identity struct {
	DisplayName string `json:"display_name"`
	UniqueName  string `json:"unique_name,omitempty"`
	ID          string `json:"id,omitempty"`
	Descriptor  string `json:"descriptor,omitempty"`
}

// String renders the identity as "Display Name <uniqueName>" when possible.
func (i *Identity) String() string {
	if i == nil {
		return ""
	}
	if i.DisplayName != "" && i.UniqueName != "" && i.DisplayName != i.UniqueName {
		return i.DisplayName + " <" + i.UniqueName + ">"
	}
	if i.DisplayName != "" {
		return i.DisplayName
	}
	return i.UniqueName
}

// Relation is a link between a work item and another artifact.
type Relation struct {
	// Rel is the reference name of the relation type, e.g. "System.LinkTypes.Hierarchy-Forward".
	Rel string `json:"rel"`
	// Name is the display name of the relation type, e.g. "Child".
	Name string `json:"name,omitempty"`
	// URL is the raw target URL as reported by Azure DevOps.
	URL string `json:"url,omitempty"`
	// TargetID is the work item id parsed from URL (0 when not a work item link).
	TargetID int `json:"target_id,omitempty"`
	// TargetKind describes what the link points at: "workitem", "attachment",
	// "hyperlink" or "artifact".
	TargetKind string `json:"target_kind"`
	// Attributes holds relation attributes (e.g. comment, name, resource size).
	Attributes map[string]any `json:"attributes,omitempty"`
	// Attachment metadata (only for AttachedFile relations).
	Attachment *Attachment `json:"attachment,omitempty"`
}

// Attachment describes a file attached to a work item.
type Attachment struct {
	Name        string `json:"name"`
	ID          string `json:"id"`
	URL         string `json:"url,omitempty"`
	Size        int64  `json:"size,omitempty"`
	HasSize     bool   `json:"-"`
	ContentType string `json:"content_type,omitempty"`
	Comment     string `json:"comment,omitempty"`
	CreatedBy   string `json:"created_by,omitempty"`
	CreatedDate string `json:"created_date,omitempty"`
}

// WorkItem is a normalized work item.
type WorkItem struct {
	ID        int    `json:"id"`
	Rev       int    `json:"rev"`
	Project   string `json:"project,omitempty"`
	Type      string `json:"type"`
	Title     string `json:"title"`
	State     string `json:"state,omitempty"`
	Reason    string `json:"reason,omitempty"`
	AreaPath  string `json:"area_path,omitempty"`
	Iteration string `json:"iteration_path,omitempty"`
	Tags      string `json:"tags,omitempty"`
	// Fields holds every field of the work item keyed by reference name.
	// Values are the JSON-decoded values returned by Azure DevOps.
	Fields map[string]any `json:"fields"`
	// Relations holds all links of the work item (including attachments and
	// hyperlinks).
	Relations []Relation `json:"relations,omitempty"`
	// WebURL is the browser URL of the work item.
	WebURL string `json:"web_url,omitempty"`
	// APIVersion used to fetch the item (informational).
	APIVersion string `json:"api_version,omitempty"`
}

// IdentityField extracts an identity valued field.
func (w *WorkItem) IdentityField(name string) *Identity {
	v, ok := w.Fields[name]
	if !ok || v == nil {
		return nil
	}
	switch t := v.(type) {
	case string:
		if strings.TrimSpace(t) == "" {
			return nil
		}
		return &Identity{DisplayName: t}
	case map[string]any:
		id := &Identity{}
		if s, ok := t["displayName"].(string); ok {
			id.DisplayName = s
		}
		if s, ok := t["uniqueName"].(string); ok {
			id.UniqueName = s
		}
		if s, ok := t["id"].(string); ok {
			id.ID = s
		}
		if s, ok := t["descriptor"].(string); ok {
			id.Descriptor = s
		}
		if id.DisplayName == "" && id.UniqueName == "" {
			return nil
		}
		return id
	}
	return nil
}

// StringField extracts a string field.
func (w *WorkItem) StringField(name string) string {
	v, ok := w.Fields[name]
	if !ok || v == nil {
		return ""
	}
	switch t := v.(type) {
	case string:
		return t
	case map[string]any:
		if s, ok := t["displayName"].(string); ok {
			return s
		}
		if s, ok := t["name"].(string); ok {
			return s
		}
	}
	return ""
}

// IntField extracts an integer field (returns 0 when absent or not numeric).
func (w *WorkItem) IntField(name string) int {
	v, ok := w.Fields[name]
	if !ok || v == nil {
		return 0
	}
	switch t := v.(type) {
	case float64:
		return int(t)
	case int:
		return t
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(t))
		if err != nil {
			return 0
		}
		return n
	}
	return 0
}

// FloatField extracts a float field.
func (w *WorkItem) FloatField(name string) (float64, bool) {
	v, ok := w.Fields[name]
	if !ok || v == nil {
		return 0, false
	}
	switch t := v.(type) {
	case float64:
		return t, true
	case int:
		return float64(t), true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(t), 64)
		if err != nil {
			return 0, false
		}
		return f, true
	}
	return 0, false
}

// TimeField extracts a date/time field.
func (w *WorkItem) TimeField(name string) (time.Time, bool) {
	s := w.StringField(name)
	if s == "" {
		return time.Time{}, false
	}
	return ParseTime(s)
}

// ParseTime parses the ISO-8601 timestamps returned by Azure DevOps.
func ParseTime(s string) (time.Time, bool) {
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05Z0700", "2006-01-02"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// FieldNames returns all field reference names, sorted.
func (w *WorkItem) FieldNames() []string {
	names := make([]string, 0, len(w.Fields))
	for k := range w.Fields {
		names = append(names, k)
	}
	sort.Strings(names)
	return names
}

// Comment is a work item comment.
type Comment struct {
	ID           int    `json:"id"`
	WorkItemID   int    `json:"work_item_id"`
	Version      int    `json:"version,omitempty"`
	Text         string `json:"text"`
	CreatedBy    string `json:"created_by,omitempty"`
	CreatedDate  string `json:"created_date,omitempty"`
	ModifiedBy   string `json:"modified_by,omitempty"`
	ModifiedDate string `json:"modified_date,omitempty"`
	IsDeleted    bool   `json:"is_deleted,omitempty"`
	URL          string `json:"url,omitempty"`
}

// CommentPage is one page of comments.
type CommentPage struct {
	TotalCount        int       `json:"total_count"`
	Count             int       `json:"count"`
	ContinuationToken string    `json:"continuation_token,omitempty"`
	Comments          []Comment `json:"comments"`
}

// FieldChange is a single field update in a work item revision.
type FieldChange struct {
	OldValue any `json:"old_value,omitempty"`
	NewValue any `json:"new_value,omitempty"`
}

// Revision is one revision (history entry) of a work item.
type Revision struct {
	ID          int                    `json:"id"`
	Rev         int                    `json:"rev"`
	RevisedBy   string                 `json:"revised_by,omitempty"`
	RevisedDate string                 `json:"revised_date,omitempty"`
	Fields      map[string]FieldChange `json:"fields"`
	// Relations changes (added/removed links) when available.
	Relations map[string]RelationChange `json:"relations,omitempty"`
	URL       string                    `json:"url,omitempty"`
}

// RelationChange is an added or removed relation in a revision.
type RelationChange struct {
	// Added and Removed hold every link changed in the same revision.
	Added   []Relation `json:"added,omitempty"`
	Removed []Relation `json:"removed,omitempty"`
}

// RelationType is an Azure DevOps work item relation type definition.
type RelationType struct {
	ReferenceName string `json:"reference_name"`
	Name          string `json:"name"`
	// ForwardRel / ReverseRel reference names.
	ForwardRel string `json:"forward_rel,omitempty"`
	ReverseRel string `json:"reverse_rel,omitempty"`
	// Usage is e.g. "WorkItemLink", "WorkItemLinkReverse", "FileAttachment",
	// "Hyperlink", "ArtifactLink".
	Usage string `json:"usage,omitempty"`
	// Attributes of the relation type, e.g. directed, singleTarget.
	Attributes map[string]any `json:"attributes,omitempty"`
}

// WorkItemLinkType returns true when the relation type links work items.
func (r *RelationType) IsWorkItemLink() bool {
	u := strings.ToLower(r.Usage)
	return u == "workitemlink" || u == "workitemlinkreverse"
}

// IsAttachment returns true for file attachment relation types.
func (r *RelationType) IsAttachment() bool {
	u := strings.ToLower(r.Usage)
	return u == "fileattachment"
}

// SearchResult is a work item returned by a WIQL query.
type SearchResult struct {
	ID    int    `json:"id"`
	Type  string `json:"type,omitempty"`
	Title string `json:"title,omitempty"`
	State string `json:"state,omitempty"`
	// Fields holds the fields selected by the query (column refs).
	Fields map[string]any `json:"fields,omitempty"`
}

// ArtifactURL builds the Azure DevOps web URL of a work item.
func ArtifactURL(org, project string, id int) string {
	if org == "" || id == 0 {
		return ""
	}
	base := "https://dev.azure.com/" + org
	if project != "" {
		base += "/" + project
	}
	return base + "/_workitems/edit/" + strconv.Itoa(id)
}
