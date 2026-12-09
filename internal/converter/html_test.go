package converter_test

import (
	"strings"
	"testing"

	"github.com/babashunsuke/azure-devops-mcp/internal/converter"
	"github.com/babashunsuke/azure-devops-mcp/internal/model"
)

func TestHTMLToMarkdownBasics(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want []string
	}{
		{"paragraph", "<p>Hello <b>world</b></p>", []string{"Hello **world**"}},
		{"entities", "<p>a &amp; b &lt;c&gt; &quot;d&quot;</p>", []string{`a & b <c> "d"`}},
		{"japanese", "<p>不具合：ログインできない</p><p>再現手順を確認</p>", []string{"不具合：ログインできない", "再現手順を確認"}},
		{"link", `<p><a href="https://example.com/x?y=1">docs</a></p>`, []string{"[docs](https://example.com/x?y=1)"}},
		{"unordered list", "<ul><li>one</li><li>two</li></ul>", []string{"- one", "- two"}},
		{"ordered list", "<ol><li>first</li><li>second</li></ol>", []string{"1. first", "2. second"}},
		{"table", "<table><tr><th>項目</th><th>値</th></tr><tr><td>a</td><td>b</td></tr></table>", []string{"| 項目 | 値 |", "| --- | --- |", "| a | b |"}},
		{"code block", `<pre><code class="language-go">func main() {}</code></pre>`, []string{"```go", "func main() {}", "```"}},
		{"inline code", "<p>use <code>x</code></p>", []string{"use `x`"}},
		{"line break", "<p>line1<br>line2</p>", []string{"line1", "line2"}},
		{"heading", "<h2>Title</h2>", []string{"## Title"}},
		{"emphasis", "<p><i>it</i> <em>em</em> <strong>st</strong></p>", []string{"*it* *em* **st**"}},
		{"blockquote", "<blockquote><p>quoted</p></blockquote>", []string{"> quoted"}},
		{"nested list", "<ul><li>a<ul><li>b</li></ul></li></ul>", []string{"- a", "  - b"}},
		{"unicode math", "<p>α ≤ β → γ ± δ</p>", []string{"α ≤ β → γ ± δ"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := converter.HTMLToMarkdown(c.in)
			for _, w := range c.want {
				if !strings.Contains(got, w) {
					t.Errorf("HTMLToMarkdown(%q) = %q, missing %q", c.in, got, w)
				}
			}
		})
	}
}

func TestHTMLToMarkdownPreservesTableStructure(t *testing.T) {
	in := `<table><thead><tr><th>Step</th><th>Expected</th></tr></thead><tbody>
<tr><td>1</td><td>画面が開く</td></tr>
<tr><td>2</td><td><b>エラー</b>が出ない</td></tr>
</tbody></table>`
	got := converter.HTMLToMarkdown(in)
	rows := strings.Split(strings.TrimSpace(got), "\n")
	if len(rows) != 4 {
		t.Fatalf("table rows = %d: %q", len(rows), got)
	}
	if !strings.HasPrefix(rows[0], "| Step | Expected |") {
		t.Errorf("header = %q", rows[0])
	}
	if !strings.Contains(rows[3], "**エラー**") {
		t.Errorf("bold inside cell lost: %q", rows[3])
	}
}

func TestHTMLToMarkdownDoesNotAlterPlainText(t *testing.T) {
	plain := "a < b and c > d, 日本語テキスト"
	if got := converter.HTMLToMarkdown(plain); got != plain {
		t.Fatalf("plain text altered: %q", got)
	}
}

func TestHTMLToMarkdownStripsScript(t *testing.T) {
	got := converter.HTMLToMarkdown(`<p>safe</p><script>alert("x")</script><style>p{}</style>`)
	if strings.Contains(got, "alert") || strings.Contains(got, "p{}") {
		t.Fatalf("script/style leaked: %q", got)
	}
	if !strings.Contains(got, "safe") {
		t.Fatalf("content lost: %q", got)
	}
}

func TestHTMLToMarkdownCodeWithBackticks(t *testing.T) {
	got := converter.HTMLToMarkdown("<pre><code>```inner```</code></pre>")
	if !strings.HasPrefix(got, "````") {
		t.Fatalf("fence not extended: %q", got)
	}
}

func TestRenderWorkItemMarkdown(t *testing.T) {
	wi := &model.WorkItem{
		ID: 42, Rev: 7, Type: "Bug", Title: "Login fails", State: "Active", Reason: "New",
		Tags: "auth; urgent", AreaPath: "Proj\\Area", Iteration: "Proj\\Sprint 1", Project: "Proj",
		WebURL: "https://dev.azure.com/org/Proj/_workitems/edit/42",
		Fields: map[string]any{
			model.FieldID:           float64(42),
			model.FieldWorkItemType: "Bug",
			model.FieldTitle:        "Login fails",
			model.FieldState:        "Active",
			model.FieldDescription:  "<p>Login <b>fails</b> on iOS</p>",
			model.FieldReproSteps:   "<ol><li>Open</li><li>Tap login</li></ol>",
			model.FieldAcceptance:   "<p>Login succeeds</p>",
			model.FieldSystemInfo:   "<p>iOS 17</p>",
			model.FieldPriority:     float64(1),
			model.FieldSeverity:     "2 - High",
			model.FieldAssignedTo:   map[string]any{"displayName": "Jamal", "uniqueName": "jamal@example.com"},
			model.FieldCreatedDate:  "2024-01-01T00:00:00Z",
			"Custom.SprintGoal":     "reduce crash rate",
			model.FieldHistory:      "<p>comment-like history</p>",
		},
		Relations: []model.Relation{
			{Rel: "System.LinkTypes.Related", TargetKind: "workitem", TargetID: 43, Name: "Related"},
		},
	}
	got := converter.RenderWorkItem(wi, converter.Options{CustomFields: []string{"Custom.SprintGoal"}})
	for _, want := range []string{
		"## Bug #42: Login fails",
		"- **State**: Active",
		"- **Assigned To**: Jamal <jamal@example.com>",
		"### Description",
		"Login **fails** on iOS",
		"### Repro Steps",
		"1. Open",
		"### Acceptance Criteria",
		"Login succeeds",
		"### System Info",
		"### Custom fields",
		"`Custom.SprintGoal`",
		"reduce crash rate",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("render missing %q\n%s", want, got)
		}
	}
	if strings.Contains(got, "comment-like history") {
		t.Error("history field must not be rendered as rich text")
	}
}

func TestRenderWorkItemMissingFields(t *testing.T) {
	wi := &model.WorkItem{ID: 1, Type: "Task", Fields: map[string]any{}}
	got := converter.RenderWorkItem(wi, converter.Options{})
	if !strings.Contains(got, "Task #1") {
		t.Fatalf("unexpected render: %q", got)
	}
	if strings.Contains(got, "### Description") {
		t.Fatal("empty description section rendered")
	}
}

func TestFormatFieldValue(t *testing.T) {
	if got := converter.FormatFieldValue("System.Tags", "a; b"); got != "a; b" {
		t.Errorf("tags = %q", got)
	}
	if got := converter.FormatFieldValue("X", map[string]any{"displayName": "A", "uniqueName": "a@x"}); got != "A <a@x>" {
		t.Errorf("identity = %q", got)
	}
	if got := converter.FormatFieldValue("X", nil); got != "" {
		t.Errorf("nil = %q", got)
	}
	if got := converter.FormatFieldValue("X", 3.5); got != "3.5" {
		t.Errorf("float = %q", got)
	}
	if got := converter.FormatFieldValue("X", map[string]any{"key": "k", "value": "v"}); got != "v (k)" {
		t.Errorf("picklist = %q", got)
	}
}

func TestTruncateMarkdown(t *testing.T) {
	s := strings.Repeat("line\n", 100)
	got, ok := converter.TruncateMarkdown(s, 50)
	if !ok || len(got) > 50 {
		t.Fatalf("truncate failed: %d %v", len(got), ok)
	}
	if _, ok := converter.TruncateMarkdown("short", 100); ok {
		t.Fatal("unexpected truncation")
	}
}

// TestFormatFieldValueVariants covers the value shapes Azure DevOps returns.
func TestFormatFieldValueVariants(t *testing.T) {
	cases := []struct {
		name  string
		field string
		value any
		want  string
	}{
		{"string", "System.State", "Active", "Active"},
		{"bool", "Custom.Flag", true, "true"},
		{"int-ish float", "Microsoft.VSTS.Common.Priority", float64(2), "2"},
		{"fractional", "Custom.Ratio", 1.25, "1.25"},
		{"identity", "System.AssignedTo", map[string]any{"displayName": "Jamal", "uniqueName": "jamal@example.com"}, "Jamal <jamal@example.com>"},
		{"identity same", "System.AssignedTo", map[string]any{"displayName": "jamal@example.com", "uniqueName": "jamal@example.com"}, "jamal@example.com"},
		{"picklist", "Custom.Env", map[string]any{"key": "prod", "value": "Production"}, "Production (prod)"},
		{"picklist key only", "Custom.Env", map[string]any{"key": "prod"}, "prod"},
		{"object", "Custom.Obj", map[string]any{"a": float64(1)}, `{"a":1}`},
		{"nil", "Custom.Nil", nil, ""},
		{"rich text html", model.FieldDescription, "<p>a <b>b</b></p>", "a **b**"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := converter.FormatFieldValue(c.field, c.value); got != c.want {
				t.Errorf("FormatFieldValue(%s, %#v) = %q, want %q", c.field, c.value, got, c.want)
			}
		})
	}
}
