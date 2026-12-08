package azuredevops

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/babashunsuke/azure-devops-mcp/internal/model"
)

// SearchQuery describes a work item search expressed with WIQL.
type SearchQuery struct {
	Project       string
	WorkItemTypes []string
	// Keyword is matched against System.Title and System.Description.
	Keyword       string
	States        []string
	AssignedTo    string
	Tags          []string
	AreaPath      string
	IterationPath string
	// CreatedAfter / ChangedAfter use WIQL comparison operators.
	CreatedAfter  time.Time
	CreatedBefore time.Time
	ChangedAfter  time.Time
	ChangedBefore time.Time
	// MaxResults bounds the number of ids returned by WIQL (default 200).
	MaxResults int
	// Top bounds the number of work items fetched and returned.
	Top int
	// IncludeFields lists extra fields to fetch (besides the default set).
	IncludeFields []string
	// RawWIQL overrides the generated query. It is still subject to the
	// read-only guards.
	RawWIQL string
}

// DefaultSearchFields are returned for every search hit.
var DefaultSearchFields = []string{
	model.FieldID,
	model.FieldWorkItemType,
	model.FieldTitle,
	model.FieldState,
	model.FieldAssignedTo,
	model.FieldAreaPath,
	model.FieldIterationPath,
	model.FieldTags,
	model.FieldCreatedDate,
	model.FieldChangedDate,
	model.FieldPriority,
	model.FieldSeverity,
}

var wiqlForbidden = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\b(delete|destroy|remove|insert|update|merge|drop|alter|create)\b`),
}

// escapeWIQLString escapes a user supplied string for inclusion in a WIQL
// string literal. WIQL uses single-quoted literals in which a single quote is
// escaped by doubling it.
func escapeWIQLString(s string) string {
	s = strings.ReplaceAll(s, "\x00", "")
	s = strings.ReplaceAll(s, "'", "''")
	// Control characters other than tab are not valid in WIQL literals.
	s = strings.Map(func(r rune) rune {
		if r < 0x20 && r != '\t' {
			return -1
		}
		return r
	}, s)
	return s
}

func wiqlQuote(s string) string { return "'" + escapeWIQLString(s) + "'" }

func wiqlStringList(values []string) string {
	parts := make([]string, 0, len(values))
	for _, v := range values {
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		parts = append(parts, wiqlQuote(v))
	}
	return strings.Join(parts, ", ")
}

// BuildWIQL renders the query. The result is deterministic (used in tests).
func BuildWIQL(q SearchQuery) (string, error) {
	if strings.TrimSpace(q.RawWIQL) != "" {
		return validateRawWIQL(q.RawWIQL)
	}
	var conds []string
	if len(q.WorkItemTypes) > 0 {
		if list := wiqlStringList(q.WorkItemTypes); list != "" {
			conds = append(conds, "[System.WorkItemType] IN ("+list+")")
		}
	}
	if len(q.States) > 0 {
		if list := wiqlStringList(q.States); list != "" {
			conds = append(conds, "[System.State] IN ("+list+")")
		}
	}
	if a := strings.TrimSpace(q.AssignedTo); a != "" {
		if strings.EqualFold(a, "@Me") {
			conds = append(conds, "[System.AssignedTo] = @Me")
		} else {
			conds = append(conds, "[System.AssignedTo] = "+wiqlQuote(a))
		}
	}
	if len(q.Tags) > 0 {
		for _, t := range q.Tags {
			t = strings.TrimSpace(t)
			if t == "" {
				continue
			}
			// Tags are stored as a delimited string; CONTAINS is the documented
			// way to match a single tag.
			conds = append(conds, "[System.Tags] CONTAINS "+wiqlQuote(t))
		}
	}
	if a := strings.TrimSpace(q.AreaPath); a != "" {
		conds = append(conds, "[System.AreaPath] UNDER "+wiqlQuote(a))
	}
	if i := strings.TrimSpace(q.IterationPath); i != "" {
		conds = append(conds, "[System.IterationPath] UNDER "+wiqlQuote(i))
	}
	if k := strings.TrimSpace(q.Keyword); k != "" {
		quoted := wiqlQuote(k)
		conds = append(conds, "([System.Title] CONTAINS "+quoted+" OR [System.Description] CONTAINS "+quoted+")")
	}
	dateCond := func(field string, after, before time.Time) {
		if !after.IsZero() {
			conds = append(conds, "["+field+"] >= "+wiqlQuote(after.UTC().Format("2006-01-02T15:04:05Z")))
		}
		if !before.IsZero() {
			conds = append(conds, "["+field+"] <= "+wiqlQuote(before.UTC().Format("2006-01-02T15:04:05Z")))
		}
	}
	dateCond("System.CreatedDate", q.CreatedAfter, q.CreatedBefore)
	dateCond("System.ChangedDate", q.ChangedAfter, q.ChangedBefore)

	query := "SELECT [System.Id] FROM WorkItems"
	if len(conds) > 0 {
		query += " WHERE " + strings.Join(conds, " AND ")
	}
	query += " ORDER BY [System.ChangedDate] DESC"
	return validateRawWIQL(query)
}

func validateRawWIQL(query string) (string, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return "", fmt.Errorf("WIQL query is empty")
	}
	if len(q) > 20000 {
		return "", fmt.Errorf("WIQL query is too long")
	}
	upper := strings.ToUpper(q)
	if !strings.HasPrefix(upper, "SELECT") {
		return "", fmt.Errorf("WIQL query must be a SELECT statement")
	}
	if strings.Contains(q, ";") {
		return "", fmt.Errorf("WIQL query must not contain multiple statements")
	}
	for _, re := range wiqlForbidden {
		if re.MatchString(q) {
			return "", fmt.Errorf("WIQL query contains a non read-only keyword")
		}
	}
	return q, nil
}

// SearchWorkItems runs a WIQL query and returns the matching work items.
func (c *Client) SearchWorkItems(ctx context.Context, q SearchQuery) ([]model.SearchResult, *SearchInfo, error) {
	project, err := c.ResolveProject(q.Project)
	if err != nil {
		return nil, nil, err
	}
	query, err := BuildWIQL(q)
	if err != nil {
		return nil, nil, err
	}
	maxResults := q.MaxResults
	if maxResults <= 0 {
		maxResults = 200
	}
	if maxResults > 1000 {
		maxResults = 1000
	}
	var resp struct {
		QueryType string `json:"queryType"`
		Columns   []struct {
			ReferenceName string `json:"referenceName"`
			Name          string `json:"name"`
		} `json:"columns"`
		WorkItems []struct {
			ID  int    `json:"id"`
			URL string `json:"url"`
		} `json:"workItems"`
	}
	err = c.do(ctx, request{
		method:  "POST",
		project: project,
		apiPath: "wit/wiql",
		query:   url.Values{"$top": []string{strconv.Itoa(maxResults)}},
		body:    map[string]string{"query": query},
	}, &resp)
	if err != nil {
		return nil, nil, err
	}
	info := &SearchInfo{
		WIQL:            query,
		MatchedIDs:      len(resp.WorkItems),
		Project:         project,
		MaxResults:      maxResults,
		TruncatedByWIQL: len(resp.WorkItems) >= maxResults,
	}
	ids := make([]int, 0, len(resp.WorkItems))
	for _, w := range resp.WorkItems {
		if w.ID > 0 {
			ids = append(ids, w.ID)
		}
	}
	top := q.Top
	if top <= 0 {
		top = len(ids)
	}
	if top > len(ids) {
		top = len(ids)
	}
	info.ReturnedIDs = top
	if top < len(ids) {
		info.TruncatedByTop = true
	}
	fields := append([]string{}, DefaultSearchFields...)
	fields = append(fields, q.IncludeFields...)
	results := make([]model.SearchResult, 0, top)
	for start := 0; start < top; start += batchChunkSize {
		end := start + batchChunkSize
		if end > top {
			end = top
		}
		items, failed, err := c.GetWorkItems(ctx, ids[start:end], project, ExpandFields)
		if err != nil {
			if len(results) > 0 {
				info.PartialError = err.Error()
				break
			}
			return nil, info, err
		}
		for id := start; id < end; id++ {
			wi, ok := items[ids[id]]
			if !ok {
				continue
			}
			results = append(results, model.SearchResult{
				ID:     wi.ID,
				Type:   wi.Type,
				Title:  wi.Title,
				State:  wi.State,
				Fields: wi.Fields,
			})
		}
		if len(failed) > 0 {
			info.PartialError = fmt.Sprintf("%d work item(s) could not be fetched", len(failed))
		}
	}
	return results, info, nil
}

// SearchInfo describes how a search was executed.
type SearchInfo struct {
	WIQL            string `json:"wiql"`
	Project         string `json:"project,omitempty"`
	MatchedIDs      int    `json:"matched_ids"`
	ReturnedIDs     int    `json:"returned_ids"`
	MaxResults      int    `json:"max_results"`
	TruncatedByWIQL bool   `json:"truncated_by_wiql_limit"`
	TruncatedByTop  bool   `json:"truncated_by_max_results"`
	PartialError    string `json:"partial_error,omitempty"`
}
