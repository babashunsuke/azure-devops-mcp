package azuredevops

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/babashunsuke/azure-devops-mcp/internal/model"
)

// Attachment content handling limits.
const (
	// maxTextPreviewBytes is the maximum number of attachment bytes decoded as
	// text and returned to the MCP client.
	maxTextPreviewBytes = 512 * 1024
	// maxDownloadBytes is a hard ceiling independent of configuration.
	maxDownloadBytes = 64 * 1024 * 1024
)

// ErrAttachmentTooLarge is returned when an attachment exceeds the configured
// size limit.
var ErrAttachmentTooLarge = errors.New("attachment exceeds the configured size limit")

// ErrBinaryAttachment is returned when an attachment cannot be represented as
// text and must not be returned to the LLM.
var ErrBinaryAttachment = errors.New("attachment is binary and cannot be returned as text")

// textExtensions lists file extensions treated as text. The list is
// deliberately explicit: unknown types are treated as binary.
var textExtensions = map[string]string{
	".txt": "text/plain", ".log": "text/plain", ".text": "text/plain",
	".md": "text/markdown", ".markdown": "text/markdown",
	".json": "application/json", ".jsonl": "application/json",
	".xml": "application/xml", ".xsd": "application/xml", ".xslt": "application/xml",
	".csv": "text/csv", ".tsv": "text/tab-separated-values",
	".yaml": "application/yaml", ".yml": "application/yaml",
	".ini": "text/plain", ".cfg": "text/plain", ".conf": "text/plain",
	".go": "text/x-go", ".py": "text/x-python", ".c": "text/x-c", ".h": "text/x-c",
	".cpp": "text/x-c++", ".hpp": "text/x-c++", ".cs": "text/x-csharp", ".java": "text/x-java",
	".js": "text/javascript", ".ts": "text/typescript", ".sh": "text/x-sh",
	".sql": "text/x-sql", ".html": "text/html", ".htm": "text/html",
	".css": "text/css", ".diff": "text/x-diff", ".patch": "text/x-diff",
	".rst": "text/plain", ".toml": "application/toml",
}

// textMIMEPrefixes lists MIME type prefixes considered text.
var textMIMEPrefixes = []string{"text/", "application/json", "application/xml", "application/yaml", "application/toml"}

// AttachmentContent is the result of an attachment download.
type AttachmentContent struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	ContentType string `json:"content_type,omitempty"`
	Size        int64  `json:"size,omitempty"`
	HasSize     bool   `json:"-"`
	// IsText reports whether Content holds decoded text.
	IsText bool `json:"is_text"`
	// Content holds the text when IsText is true.
	Content string `json:"content,omitempty"`
	// Truncated is true when only a prefix of the file is returned.
	Truncated bool `json:"truncated,omitempty"`
	// Note explains any limitation (binary, truncated, ...).
	Note string `json:"note,omitempty"`
}

// ListAttachments returns the attachments of a work item (metadata only).
func (c *Client) ListAttachments(ctx context.Context, id int, project string) ([]model.Attachment, error) {
	wi, err := c.GetWorkItem(ctx, id, GetWorkItemOptions{Project: project, Expand: ExpandRelations})
	if err != nil {
		return nil, err
	}
	return AttachmentsOf(wi), nil
}

// AttachmentsOf extracts attachments from a work item's relations.
func AttachmentsOf(wi *model.WorkItem) []model.Attachment {
	var out []model.Attachment
	for _, rel := range wi.Relations {
		if rel.TargetKind != "attachment" || rel.Attachment == nil {
			continue
		}
		att := *rel.Attachment
		if att.ContentType == "" {
			att.ContentType = GuessContentType(att.Name)
		}
		out = append(out, att)
	}
	return out
}

// GuessContentType returns a best-effort MIME type for a file name.
func GuessContentType(name string) string {
	ext := strings.ToLower(path.Ext(SanitizeFileName(name)))
	if ct, ok := textExtensions[ext]; ok {
		return ct
	}
	if ct := mime.TypeByExtension(ext); ct != "" {
		return ct
	}
	return "application/octet-stream"
}

// SanitizeFileName removes path components so that a file name can never be
// used for path traversal.
func SanitizeFileName(name string) string {
	name = strings.ReplaceAll(name, "\\", "/")
	name = path.Base(name)
	name = strings.TrimSpace(name)
	name = strings.Map(func(r rune) rune {
		switch r {
		case 0, '/', '\\', ':', '*', '?', '"', '<', '>', '|':
			return '_'
		}
		return r
	}, name)
	if name == "." || name == ".." || name == "" {
		return "attachment"
	}
	return name
}

// DownloadAttachment fetches an attachment. Text attachments are decoded; the
// body is bounded by maxBytes (0 uses the hard ceiling). Binary content is
// never returned.
func (c *Client) DownloadAttachment(ctx context.Context, project, attachmentID, fileName string, maxBytes int64) (*AttachmentContent, error) {
	if strings.TrimSpace(attachmentID) == "" {
		return nil, errors.New("attachment id is required")
	}
	if strings.ContainsAny(attachmentID, "/\\?#") {
		return nil, fmt.Errorf("invalid attachment id %q", attachmentID)
	}
	if maxBytes <= 0 || maxBytes > maxDownloadBytes {
		maxBytes = maxDownloadBytes
	}
	proj, err := c.ResolveProject(project)
	if err != nil {
		return nil, err
	}
	safeName := SanitizeFileName(fileName)
	ct := GuessContentType(safeName)
	result := &AttachmentContent{
		ID:          attachmentID,
		Name:        safeName,
		ContentType: ct,
	}
	if !isTextContentType(ct) {
		result.IsText = false
		result.Note = "binary attachment: content is not returned to avoid sending binary data to the model (metadata only)"
		return result, nil
	}
	body, size, truncated, err := c.download(ctx, proj, attachmentID, safeName, maxBytes)
	if err != nil {
		return nil, err
	}
	result.Size = size
	result.HasSize = size > 0
	result.Truncated = truncated
	limit := int64(maxTextPreviewBytes)
	if len(body) > int(limit) {
		body = body[:limit]
		result.Truncated = true
	}
	if !utf8.Valid(body) {
		result.IsText = false
		result.Note = "attachment is not valid UTF-8 text; content withheld"
		return result, nil
	}
	result.IsText = true
	result.Content = string(body)
	if result.Truncated {
		result.Note = "content truncated: only the leading bytes are returned"
	}
	return result, nil
}

func (c *Client) download(ctx context.Context, project, attachmentID, fileName string, maxBytes int64) ([]byte, int64, bool, error) {
	u := c.attachmentURL(project, attachmentID, fileName)
	reqCtx := ctx
	var cancel context.CancelFunc
	if c.requestTimeout > 0 {
		reqCtx, cancel = context.WithTimeout(ctx, c.requestTimeout)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, u, nil)
	if err != nil {
		return nil, 0, false, fmt.Errorf("build attachment request: %w", err)
	}
	req.Header.Set("User-Agent", c.userAgent)
	if err := c.auth.Apply(reqCtx, req); err != nil {
		return nil, 0, false, fmt.Errorf("apply credentials: %w", err)
	}
	c.requests.Add(1)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, 0, false, sanitizeTransportError(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		limited, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
		apiErr := newAPIError(resp.StatusCode, resp.Header, limited, request{apiPath: "wit/attachments/" + attachmentID})
		return nil, 0, false, apiErr
	}
	if resp.ContentLength > maxBytes {
		return nil, resp.ContentLength, true, fmt.Errorf("%w (%d bytes > limit %d bytes)", ErrAttachmentTooLarge, resp.ContentLength, maxBytes)
	}
	var buf bytes.Buffer
	n, err := io.Copy(&buf, io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, 0, false, sanitizeTransportError(err)
	}
	if n > maxBytes {
		return nil, n, true, fmt.Errorf("%w (>%d bytes)", ErrAttachmentTooLarge, maxBytes)
	}
	return buf.Bytes(), n, false, nil
}

func isTextContentType(ct string) bool {
	ct = strings.ToLower(strings.TrimSpace(strings.Split(ct, ";")[0]))
	for _, p := range textMIMEPrefixes {
		if strings.HasPrefix(ct, p) {
			return true
		}
	}
	return false
}

// IsTextFile reports whether the file name has a known text extension.
func IsTextFile(name string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	_, ok := textExtensions[ext]
	return ok
}
