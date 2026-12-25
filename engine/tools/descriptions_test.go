package tools

import (
	"strings"
	"testing"

	"github.com/projanvil/langchain-golang/core/schema"
)

// Given the built-in tools registered with their behavioral-contract
// descriptions,
// When each description is inspected,
// Then it still carries the contract lines the model needs — truncation
// limits, recovery discipline, and output shape — exactly as the
// implementations behave.
func TestBuiltinDescriptionsCarryContracts(t *testing.T) {
	reg := NewRegistry(t.TempDir())
	tests := []struct {
		tool string
		want []string
	}{
		{"Read", []string{"line numbers", "truncated", "limit", "image block"}},
		{"Write", []string{"Overwrites an existing file entirely", "creating parent directories"}},
		{"Edit", []string{"appear exactly once", "replace_all", "Read the file", "must already exist"}},
		{"Glob", []string{"at most 200", "No files matched", "basenames at any depth"}},
		{"Grep", []string{"RE2", "at most 200", "No matches found."}},
		{"ListDir", []string{`"/"`, "not a directory"}},
		{"WebFetch", []string{"20000 characters", "JavaScript never executes", "SSRF"}},
		{"WebSearch", []string{"No results found", "zero hits"}},
		{"TodoWrite", []string{"pending, in_progress, completed, or cancelled", "replaced wholesale", "active_form"}},
		{"NotebookEdit", []string{"takes precedence", "out of range"}},
		{"AskUserQuestion", []string{"multi_select", "pauses the run"}},
		{"EnterPlanMode", []string{"approval before writing code"}},
		{"ExitPlanMode", []string{"full plan", "only when in plan mode"}},
		{"LSP", []string{"WOCA_LSP_SERVER", "sandboxed runs"}},
	}
	for _, tt := range tests {
		t.Run(tt.tool, func(t *testing.T) {
			tool, ok := reg.Get(tt.tool)
			if !ok {
				t.Fatalf("tool %s not registered", tt.tool)
			}
			desc := tool.Description()
			for _, w := range tt.want {
				if !strings.Contains(desc, w) {
					t.Errorf("%s description lacks contract line %q", tt.tool, w)
				}
			}
		})
	}
}

// Given the per-field desc tags on the Read and Edit argument structs,
// When the arg schemas are generated,
// Then each field surfaces its parameter description in the schema.
func TestArgSchemasCarryFieldDescriptions(t *testing.T) {
	reg := NewRegistry(t.TempDir())
	tests := []struct {
		tool  string
		field string
	}{
		{"Read", "offset"},
		{"Read", "limit"},
		{"Edit", "old_string"},
		{"Edit", "replace_all"},
	}
	for _, tt := range tests {
		t.Run(tt.tool+"."+tt.field, func(t *testing.T) {
			tool, ok := reg.Get(tt.tool)
			if !ok {
				t.Fatalf("tool %s not registered", tt.tool)
			}
			props, ok := tool.ArgsSchema()["properties"].(map[string]any)
			if !ok {
				t.Fatalf("%s schema has no properties map: %v", tt.tool, tool.ArgsSchema())
			}
			field, ok := props[tt.field].(schema.Schema)
			if !ok {
				t.Fatalf("%s.%s missing from schema properties", tt.tool, tt.field)
			}
			if d, _ := field["description"].(string); d == "" {
				t.Errorf("%s.%s carries no field description", tt.tool, tt.field)
			}
		})
	}
}
