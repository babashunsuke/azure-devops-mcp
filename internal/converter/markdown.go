package converter

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/babashunsuke/azure-devops-mcp/internal/model"
)

// Options controls Markdown rendering of work items.
type Options struct {
	// Fields to render in the "Custom fields" section (reference names).
	// All non-standard fields are rendered when empty.
	CustomFields []string
	// IncludeAllFields renders every field, including the standard ones.
	IncludeAllFields bool
	// MaxRichTextChars bounds each converted rich text block (0 = no bound).
	MaxRichTextChars int
}

// StandardFields are rendered in the header block; they are excluded from the
// "Other fields" section unless IncludeAllFields is set.
var StandardFields = []string{
	model.FieldID, model.FieldWorkItemType, model.FieldTitle, model.FieldState,
	model.FieldReason, model.FieldAssignedTo, model.FieldCreatedBy, model.FieldCreatedDate,
	model.FieldChangedBy, model.FieldChangedDate, model.FieldPriority, model.FieldSeverity,
	model.FieldTags, model.FieldAreaPath, model.FieldIterationPath, model.FieldDescription,
	model.FieldReproSteps, model.FieldAcceptance, model.FieldSystemInfo, model.FieldHistory,
	model.FieldTeamProject, model.FieldRev,
}

// FieldLabels maps reference names to human readable labels.
var FieldLabels = map[string]string{
	model.FieldID:              "ID",
	model.FieldWorkItemType:    "Type",
	model.FieldTitle:           "Title",
	model.FieldState:           "State",
	model.FieldReason:          "Reason",
	model.FieldAssignedTo:      "Assigned To",
	model.FieldCreatedBy:       "Created By",
	model.FieldCreatedDate:     "Created Date",
	model.FieldChangedBy:       "Changed By",
	model.FieldChangedDate:     "Changed Date",
	model.FieldPriority:        "Priority",
	model.FieldSeverity:        "Severity",
	model.FieldTags:            "Tags",
	model.FieldAreaPath:        "Area Path",
	model.FieldIterationPath:   "Iteration Path",
	model.FieldDescription:     "Description",
	model.FieldReproSteps:      "Repro Steps",
	model.FieldAcceptance:      "Acceptance Criteria",
	model.FieldSystemInfo:      "System Info",
	model.FieldHistory:         "History",
	model.FieldTeamProject:     "Project",
	model.FieldRev:             "Revision",
	model.FieldCommentCount:    "Comment Count",
	model.FieldEffort:          "Effort",
	model.FieldRemainingWork:   "Remaining Work",
	model.FieldStoryPoints:     "Story Points",
	model.FieldActivatedDate:   "Activated Date",
	model.FieldResolvedDate:    "Resolved Date",
	model.FieldClosedDate:      "Closed Date",
	model.FieldStateChangeDate: "State Change Date",
	model.FieldBoardColumn:     "Board Column",
}

// FieldLabel returns the display label for a field reference name.
func FieldLabel(name string) string {
	if l, ok := FieldLabels[name]; ok {
		return l
	}
	return name
}

// RichTextFieldsToConvert are the fields converted from HTML to Markdown.
var RichTextFieldsToConvert = []string{
	model.FieldDescription,
	model.FieldReproSteps,
	model.FieldAcceptance,
	model.FieldSystemInfo,
}

// RenderWorkItem renders a work item as Markdown.
func RenderWorkItem(wi *model.WorkItem, opts Options) string {
	var sb strings.Builder
	writeWorkItemHeader(&sb, wi, 2)
	writeRichTextSections(&sb, wi, opts)
	writeRelationSections(&sb, wi)
	writeFieldSection(&sb, wi, opts)
	return sb.String()
}

func writeWorkItemHeader(sb *strings.Builder, wi *model.WorkItem, level int) {
	h := strings.Repeat("#", level)
	title := wi.Title
	if title == "" {
		title = "(no title)"
	}
	fmt.Fprintf(sb, "%s %s #%d: %s\n\n", h, wi.Type, wi.ID, title)
	rows := [][2]string{
		{"ID", strconv.Itoa(wi.ID)},
		{"Type", wi.Type},
		{"State", wi.State},
		{"Reason", wi.Reason},
		{"Assigned To", wi.IdentityField(model.FieldAssignedTo).String()},
		{"Created By", wi.IdentityField(model.FieldCreatedBy).String()},
		{"Created Date", wi.StringField(model.FieldCreatedDate)},
		{"Changed By", wi.IdentityField(model.FieldChangedBy).String()},
		{"Changed Date", wi.StringField(model.FieldChangedDate)},
		{"Priority", intOrEmpty(wi, model.FieldPriority)},
		{"Severity", wi.StringField(model.FieldSeverity)},
		{"Tags", wi.Tags},
		{"Area Path", wi.AreaPath},
		{"Iteration Path", wi.Iteration},
		{"Project", wi.Project},
		{"Revision", strconv.Itoa(wi.Rev)},
		{"URL", wi.WebURL},
	}
	for _, r := range rows {
		if strings.TrimSpace(r[1]) == "" {
			continue
		}
		fmt.Fprintf(sb, "- **%s**: %s\n", r[0], singleLine(r[1]))
	}
	sb.WriteString("\n")
}

func intOrEmpty(wi *model.WorkItem, field string) string {
	if _, ok := wi.Fields[field]; !ok {
		return ""
	}
	if n, ok := wi.FloatField(field); ok {
		return strconv.FormatFloat(n, 'f', -1, 64)
	}
	return wi.StringField(field)
}

func writeRichTextSections(sb *strings.Builder, wi *model.WorkItem, opts Options) {
	for _, field := range RichTextFieldsToConvert {
		raw, ok := wi.Fields[field]
		if !ok || raw == nil {
			continue
		}
		s, ok := raw.(string)
		if !ok || strings.TrimSpace(s) == "" {
			continue
		}
		md := HTMLToMarkdown(s)
		if opts.MaxRichTextChars > 0 && len(md) > opts.MaxRichTextChars {
			md = md[:opts.MaxRichTextChars] + "\n\n...(truncated at " + strconv.Itoa(opts.MaxRichTextChars) + " characters)"
		}
		if strings.TrimSpace(md) == "" {
			continue
		}
		fmt.Fprintf(sb, "### %s\n\n%s\n\n", FieldLabel(field), md)
	}
}

func writeRelationSections(sb *strings.Builder, wi *model.WorkItem) {
	groups := map[string][]model.Relation{}
	var order []string
	for _, rel := range wi.Relations {
		if rel.TargetKind != "workitem" {
			continue
		}
		name := rel.Name
		if name == "" {
			name = rel.Rel
		}
		if _, ok := groups[name]; !ok {
			order = append(order, name)
		}
		groups[name] = append(groups[name], rel)
	}
	if len(order) == 0 {
		return
	}
	sort.Strings(order)
	sb.WriteString("### Links\n\n")
	for _, name := range order {
		rels := groups[name]
		fmt.Fprintf(sb, "- **%s** (%s): ", name, rels[0].Rel)
		parts := make([]string, 0, len(rels))
		for _, r := range rels {
			parts = append(parts, "#"+strconv.Itoa(r.TargetID))
		}
		sb.WriteString(strings.Join(parts, ", "))
		sb.WriteString("\n")
	}
	sb.WriteString("\n")
}

func writeFieldSection(sb *strings.Builder, wi *model.WorkItem, opts Options) {
	standard := map[string]bool{}
	for _, f := range StandardFields {
		standard[f] = true
	}
	wanted := map[string]bool{}
	for _, f := range opts.CustomFields {
		wanted[f] = true
	}
	names := wi.FieldNames()
	var rows [][2]string
	for _, name := range names {
		// Selection rule: an explicitly requested field is always rendered;
		// otherwise standard fields only appear when IncludeAllFields is set
		// (they are already in the header / rich text sections).
		if !wanted[name] && standard[name] && !opts.IncludeAllFields {
			continue
		}
		if model.RichTextFieldNames[name] {
			continue // rendered as rich text above
		}
		val := FormatFieldValue(name, wi.Fields[name])
		if strings.TrimSpace(val) == "" {
			continue
		}
		rows = append(rows, [2]string{name, val})
	}
	if len(rows) == 0 {
		return
	}
	title := "Custom fields"
	if opts.IncludeAllFields {
		title = "All fields"
	}
	fmt.Fprintf(sb, "### %s\n\n", title)
	for _, r := range rows {
		fmt.Fprintf(sb, "- **%s** (`%s`): %s\n", FieldLabel(r[0]), r[0], singleLine(r[1]))
	}
	sb.WriteString("\n")
}

// FormatFieldValue renders a raw field value as compact text.
func FormatFieldValue(name string, v any) string {
	if v == nil {
		return ""
	}
	if model.RichTextFieldNames[name] {
		if s, ok := v.(string); ok {
			return HTMLToMarkdown(s)
		}
	}
	switch t := v.(type) {
	case string:
		return t
	case bool:
		return strconv.FormatBool(t)
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case map[string]any:
		if dn, ok := t["displayName"].(string); ok {
			if un, ok := t["uniqueName"].(string); ok && un != "" && un != dn {
				return dn + " <" + un + ">"
			}
			return dn
		}
		if k, ok := t["key"].(string); ok {
			if n, ok := t["value"].(string); ok {
				return n + " (" + k + ")"
			}
			return k
		}
		b, err := json.Marshal(t)
		if err != nil {
			return fmt.Sprint(t)
		}
		return string(b)
	default:
		b, err := json.Marshal(t)
		if err != nil {
			return fmt.Sprint(t)
		}
		return string(b)
	}
}

func singleLine(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	if strings.Contains(s, "\n") {
		s = strings.ReplaceAll(s, "\n", " / ")
	}
	return strings.TrimSpace(s)
}

// RenderComments renders comments as Markdown.
func RenderComments(wi *model.WorkItem, comments []model.Comment, truncatedNote string, level int) string {
	var sb strings.Builder
	h := strings.Repeat("#", level)
	fmt.Fprintf(&sb, "%s Comments for #%d (%d)\n\n", h, wi.ID, len(comments))
	if len(comments) == 0 {
		sb.WriteString("_No comments._\n\n")
	}
	for _, c := range comments {
		meta := c.CreatedBy
		if c.CreatedDate != "" {
			meta += ", " + c.CreatedDate
		}
		if c.ModifiedDate != "" && c.ModifiedDate != c.CreatedDate {
			meta += " (edited " + c.ModifiedDate + ")"
		}
		if c.IsDeleted {
			meta += " [deleted]"
		}
		fmt.Fprintf(&sb, "#### Comment %d — %s\n\n", c.ID, strings.TrimSpace(meta))
		md := HTMLToMarkdown(c.Text)
		if md == "" {
			md = "_empty_"
		}
		sb.WriteString(md)
		sb.WriteString("\n\n")
	}
	if truncatedNote != "" {
		fmt.Fprintf(&sb, "> %s\n\n", truncatedNote)
	}
	return sb.String()
}

// RenderHistory renders revisions as Markdown.
func RenderHistory(wi *model.WorkItem, revs []model.Revision, truncatedNote string, level int) string {
	var sb strings.Builder
	h := strings.Repeat("#", level)
	fmt.Fprintf(&sb, "%s Change history for #%d (%d revisions)\n\n", h, wi.ID, len(revs))
	if len(revs) == 0 {
		sb.WriteString("_No revisions._\n\n")
	}
	for _, r := range revs {
		fmt.Fprintf(&sb, "#### Revision %d — %s, %s\n\n", r.Rev, r.RevisedBy, r.RevisedDate)
		names := make([]string, 0, len(r.Fields))
		for n := range r.Fields {
			names = append(names, n)
		}
		sort.Strings(names)
		if len(names) == 0 {
			sb.WriteString("_No field changes recorded._\n\n")
		}
		for _, n := range names {
			ch := r.Fields[n]
			oldV := FormatFieldValue(n, ch.OldValue)
			newV := FormatFieldValue(n, ch.NewValue)
			fmt.Fprintf(&sb, "- `%s` (%s): %s → %s\n", n, FieldLabel(n), quoteOrEmpty(oldV), quoteOrEmpty(newV))
		}
		if len(r.Relations) > 0 {
			keys := make([]string, 0, len(r.Relations))
			for k := range r.Relations {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				rc := r.Relations[k]
				for i := range rc.Added {
					rel := &rc.Added[i]
					fmt.Fprintf(&sb, "- link added: %s → %s\n", rel.Rel, relationTarget(rel))
				}
				for i := range rc.Removed {
					rel := &rc.Removed[i]
					fmt.Fprintf(&sb, "- link removed: %s → %s\n", rel.Rel, relationTarget(rel))
				}
			}
		}
		sb.WriteString("\n")
	}
	if truncatedNote != "" {
		fmt.Fprintf(&sb, "> %s\n\n", truncatedNote)
	}
	return sb.String()
}

func relationTarget(r *model.Relation) string {
	if r.TargetID > 0 {
		return "#" + strconv.Itoa(r.TargetID)
	}
	return r.URL
}

func quoteOrEmpty(s string) string {
	if strings.TrimSpace(s) == "" {
		return "_(empty)_"
	}
	return "`" + strings.ReplaceAll(singleLine(s), "`", "'") + "`"
}

// RenderAttachments renders attachment metadata as Markdown.
func RenderAttachments(wi *model.WorkItem, atts []model.Attachment, level int) string {
	var sb strings.Builder
	h := strings.Repeat("#", level)
	fmt.Fprintf(&sb, "%s Attachments for #%d (%d)\n\n", h, wi.ID, len(atts))
	if len(atts) == 0 {
		sb.WriteString("_No attachments._\n\n")
	}
	for _, a := range atts {
		fmt.Fprintf(&sb, "- **%s**\n", a.Name)
		fmt.Fprintf(&sb, "  - attachment id: `%s`\n", a.ID)
		if a.HasSize {
			fmt.Fprintf(&sb, "  - size: %d bytes\n", a.Size)
		}
		if a.ContentType != "" {
			fmt.Fprintf(&sb, "  - content type: %s\n", a.ContentType)
		}
		if a.Comment != "" {
			fmt.Fprintf(&sb, "  - comment: %s\n", singleLine(a.Comment))
		}
		if a.URL != "" {
			fmt.Fprintf(&sb, "  - api url: %s\n", a.URL)
		}
	}
	sb.WriteString("\n")
	return sb.String()
}

// TruncateMarkdown truncates s to maxChars at a line boundary and appends a
// note. It returns the (possibly truncated) text and whether truncation
// happened.
func TruncateMarkdown(s string, maxChars int) (string, bool) {
	if maxChars <= 0 || len(s) <= maxChars {
		return s, false
	}
	cut := maxChars
	if idx := strings.LastIndex(s[:maxChars], "\n"); idx > maxChars/2 {
		cut = idx
	}
	return s[:cut], true
}

// FormatTimestamp renders a time in a stable, timezone explicit format.
func FormatTimestamp(t time.Time) string {
	return t.UTC().Format(time.RFC3339)
}
