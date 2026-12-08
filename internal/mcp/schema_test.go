package mcp

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestInputSchemasAreValidObjectSchemas checks every tool input type produces a
// usable JSON Schema after the switch to pointer booleans for the include_*
// flags (a nil pointer must be optional and a boolean when present).
func TestInputSchemasAreValidObjectSchemas(t *testing.T) {
	inputs := map[string]any{
		"get_work_item":             GetWorkItemInput{},
		"get_related_work_items":    GetRelatedWorkItemsInput{},
		"get_work_item_tree":        GetWorkItemTreeInput{},
		"get_work_item_comments":    GetWorkItemCommentsInput{},
		"get_work_item_history":     GetWorkItemHistoryInput{},
		"get_work_item_attachments": GetWorkItemAttachmentsInput{},
		"search_work_items":         SearchWorkItemsInput{},
		"export_work_item_context":  ExportWorkItemContextInput{},
	}
	for name, in := range inputs {
		schema := inputSchemaFor(in)
		b, err := json.Marshal(schema)
		if err != nil {
			t.Fatalf("%s: marshal schema: %v", name, err)
		}
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatalf("%s: unmarshal schema: %v", name, err)
		}
		if m["type"] != "object" {
			t.Errorf("%s: schema type = %v, want object", name, m["type"])
		}
		props, _ := m["properties"].(map[string]any)
		if len(props) == 0 {
			t.Errorf("%s: schema has no properties", name)
		}
		if req, ok := m["required"].([]any); ok {
			for _, r := range req {
				if r == "include_parent" || r == "include_children" {
					t.Errorf("%s: optional flag %v marked required", name, r)
				}
			}
		}
	}
}

// TestDecodeIncludeFlags checks the pointer semantics of the include_* flags:
// absent stays nil, false is preserved as an explicit false.
func TestDecodeIncludeFlags(t *testing.T) {
	var omitted ExportWorkItemContextInput
	if err := decodeArgs([]byte(`{"id":1}`), &omitted); err != nil {
		t.Fatal(err)
	}
	if omitted.IncludeChildren != nil {
		t.Fatal("omitted include_children must stay nil (use the default set)")
	}

	var explicit ExportWorkItemContextInput
	if err := decodeArgs([]byte(`{"id":1,"include_children":false}`), &explicit); err != nil {
		t.Fatal(err)
	}
	if explicit.IncludeChildren == nil || *explicit.IncludeChildren {
		t.Fatal("explicit false was not preserved")
	}

	var yes ExportWorkItemContextInput
	if err := decodeArgs([]byte(`{"id":1,"include_children":true}`), &yes); err != nil {
		t.Fatal(err)
	}
	if yes.IncludeChildren == nil || !*yes.IncludeChildren {
		t.Fatal("explicit true was not preserved")
	}
}

// TestDecodeRejectsUnknownField keeps typos visible instead of silently ignored.
func TestDecodeRejectsUnknownField(t *testing.T) {
	var in GetWorkItemInput
	err := decodeArgs([]byte(`{"id":1,"include_childern":true}`), &in)
	if err == nil || !strings.Contains(err.Error(), "unknown field") {
		t.Fatalf("unknown field accepted: %v", err)
	}
}
