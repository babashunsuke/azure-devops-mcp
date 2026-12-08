package azuredevops

import (
	"context"
	"fmt"
	"net/url"
	"strconv"

	"github.com/babashunsuke/azure-devops-mcp/internal/model"
)

// CommentsOptions configures comment retrieval.
type CommentsOptions struct {
	Project string
	// Top is the page size requested from the service (default 100, max 200).
	Top int
	// MaxPages bounds the number of pages fetched (0 = no bound).
	MaxPages int
	// MaxComments bounds the total number of comments returned (0 = no bound).
	MaxComments int
	// IncludeDeleted includes soft-deleted comments.
	IncludeDeleted bool
	// Order is "asc" or "desc" (empty uses service default).
	Order string
}

// CommentsResult is the outcome of a paginated comment retrieval.
type CommentsResult struct {
	Comments []model.Comment `json:"comments"`
	// TotalCount is the total reported by the service on the first page.
	TotalCount int `json:"total_count"`
	// Pages is the number of pages fetched.
	Pages int `json:"pages"`
	// Truncated is true when a bound stopped pagination early.
	Truncated bool `json:"truncated"`
	// TruncationReason explains why pagination stopped early.
	TruncationReason string `json:"truncation_reason,omitempty"`
}

type rawComment struct {
	WorkItemID   int            `json:"workItemId"`
	CommentID    int            `json:"commentId"`
	Version      int            `json:"version"`
	Text         string         `json:"text"`
	CreatedBy    map[string]any `json:"createdBy"`
	CreatedDate  string         `json:"createdDate"`
	ModifiedBy   map[string]any `json:"modifiedBy"`
	ModifiedDate string         `json:"modifiedDate"`
	IsDeleted    bool           `json:"isDeleted"`
	URL          string         `json:"url"`
}

type rawCommentList struct {
	TotalCount        int          `json:"totalCount"`
	Count             int          `json:"count"`
	Comments          []rawComment `json:"comments"`
	ContinuationToken string       `json:"continuationToken"`
	NextPage          string       `json:"nextPage"`
}

// GetComments retrieves every page of comments for a work item.
//
// Pagination follows the continuationToken contract of the comments API
// (api-version 7.1-preview.4). Every page is requested until the token is
// empty, so comments are not silently dropped.
func (c *Client) GetComments(ctx context.Context, id int, opts CommentsOptions) (*CommentsResult, error) {
	if id <= 0 {
		return nil, fmt.Errorf("invalid work item id %d", id)
	}
	project, err := c.ResolveProject(opts.Project)
	if err != nil {
		return nil, err
	}
	top := opts.Top
	if top <= 0 {
		top = 100
	}
	if top > 200 {
		top = 200
	}
	res := &CommentsResult{}
	seenTokens := map[string]bool{}
	token := ""
	seenIDs := map[int]bool{}
	for page := 0; ; page++ {
		if opts.MaxPages > 0 && page >= opts.MaxPages {
			res.Truncated = true
			res.TruncationReason = fmt.Sprintf("stopped after %d page(s) (max_pages)", opts.MaxPages)
			break
		}
		q := url.Values{}
		q.Set("$top", strconv.Itoa(top))
		if token != "" {
			q.Set("continuationToken", token)
		}
		if opts.IncludeDeleted {
			q.Set("includeDeleted", "true")
		}
		if opts.Order != "" {
			q.Set("order", opts.Order)
		}
		var raw rawCommentList
		err := c.do(ctx, request{
			project:    project,
			apiPath:    "wit/workItems/" + strconv.Itoa(id) + "/comments",
			query:      q,
			apiVersion: CommentsAPIVersion,
		}, &raw)
		if err != nil {
			if page == 0 {
				return nil, err
			}
			// Keep the pages already retrieved.
			res.Truncated = true
			res.TruncationReason = fmt.Sprintf("page %d failed: %v", page+1, err)
			return res, nil
		}
		res.Pages++
		if page == 0 {
			res.TotalCount = raw.TotalCount
		}
		for _, rc := range raw.Comments {
			if seenIDs[rc.CommentID] {
				continue
			}
			seenIDs[rc.CommentID] = true
			res.Comments = append(res.Comments, model.Comment{
				ID:           rc.CommentID,
				WorkItemID:   rc.WorkItemID,
				Version:      rc.Version,
				Text:         rc.Text,
				CreatedBy:    identityDisplay(rc.CreatedBy),
				CreatedDate:  rc.CreatedDate,
				ModifiedBy:   identityDisplay(rc.ModifiedBy),
				ModifiedDate: rc.ModifiedDate,
				IsDeleted:    rc.IsDeleted,
				URL:          rc.URL,
			})
		}
		if opts.MaxComments > 0 && len(res.Comments) >= opts.MaxComments {
			if len(res.Comments) > opts.MaxComments {
				res.Comments = res.Comments[:opts.MaxComments]
			}
			if raw.ContinuationToken != "" || (res.TotalCount > 0 && len(res.Comments) < res.TotalCount) {
				res.Truncated = true
				res.TruncationReason = fmt.Sprintf("stopped after %d comment(s) (max_comments)", opts.MaxComments)
			}
			break
		}
		next := raw.ContinuationToken
		if next == "" {
			break
		}
		if seenTokens[next] {
			res.Truncated = true
			res.TruncationReason = "continuation token repeated; stopping to avoid an infinite loop"
			break
		}
		seenTokens[next] = true
		token = next
		if raw.Count == 0 {
			break
		}
	}
	return res, nil
}

// GetComment fetches a single comment.
func (c *Client) GetComment(ctx context.Context, workItemID, commentID int, project string) (*model.Comment, error) {
	proj, err := c.ResolveProject(project)
	if err != nil {
		return nil, err
	}
	var raw rawComment
	err = c.do(ctx, request{
		project:    proj,
		apiPath:    fmt.Sprintf("wit/workItems/%d/comments/%d", workItemID, commentID),
		apiVersion: CommentsAPIVersion,
	}, &raw)
	if err != nil {
		return nil, err
	}
	return &model.Comment{
		ID:           raw.CommentID,
		WorkItemID:   raw.WorkItemID,
		Version:      raw.Version,
		Text:         raw.Text,
		CreatedBy:    identityDisplay(raw.CreatedBy),
		CreatedDate:  raw.CreatedDate,
		ModifiedBy:   identityDisplay(raw.ModifiedBy),
		ModifiedDate: raw.ModifiedDate,
		IsDeleted:    raw.IsDeleted,
		URL:          raw.URL,
	}, nil
}

func identityDisplay(m map[string]any) string {
	if m == nil {
		return ""
	}
	dn, _ := m["displayName"].(string)
	un, _ := m["uniqueName"].(string)
	switch {
	case dn != "" && un != "" && dn != un:
		return dn + " <" + un + ">"
	case dn != "":
		return dn
	default:
		return un
	}
}
