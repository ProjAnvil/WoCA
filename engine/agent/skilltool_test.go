package agent

import (
	"strings"
	"testing"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"
	"github.com/projanvil/langchain-golang/core/schema"
	coretools "github.com/projanvil/langchain-golang/core/tools"
)

// Given the task-list tool family built with its behavioral-contract
// descriptions,
// When each description is inspected,
// Then it still explains the shared task list semantics — task shape,
// status values, claim discipline, and output format — matching the
// task list implementation.
func TestTaskToolDescriptionsCarryContracts(t *testing.T) {
	a := newBypassAgent(t, language.NewFakeChatModel(language.WithResponses(messages.AI("ok"))))
	byName := map[string]coretools.Tool{}
	for _, tool := range a.taskListTools() {
		byName[tool.Name()] = tool
	}
	tests := []struct {
		tool string
		want []string
	}{
		{"TaskCreate", []string{"task-N", "pending", "wakes idle", "depends_on"}},
		{"TaskGet", []string{"(owner)", "description is not included", "Unknown ids error"}},
		{"TaskUpdate", []string{"pending, in_progress, completed, and cancelled", "claims it", "dependencies are incomplete", "lead"}},
		{"TaskList", []string{"sorted by id", "no tasks"}},
	}
	for _, tt := range tests {
		t.Run(tt.tool, func(t *testing.T) {
			tool, ok := byName[tt.tool]
			if !ok {
				t.Fatalf("tool %s not built", tt.tool)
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

// Given the per-field desc tags on the task tool family's argument structs,
// When the arg schemas are generated,
// Then the key fields surface their parameter descriptions in the schema.
func TestTaskToolArgSchemasCarryFieldDescriptions(t *testing.T) {
	a := newBypassAgent(t, language.NewFakeChatModel(language.WithResponses(messages.AI("ok"))))
	byName := map[string]coretools.Tool{}
	for _, tool := range a.taskListTools() {
		byName[tool.Name()] = tool
	}
	tests := []struct {
		tool  string
		field string
	}{
		{"TaskCreate", "subject"},
		{"TaskCreate", "description"},
		{"TaskCreate", "active_form"},
		{"TaskCreate", "depends_on"},
		{"TaskGet", "task_id"},
		{"TaskUpdate", "task_id"},
		{"TaskUpdate", "status"},
	}
	for _, tt := range tests {
		t.Run(tt.tool+"."+tt.field, func(t *testing.T) {
			tool, ok := byName[tt.tool]
			if !ok {
				t.Fatalf("tool %s not built", tt.tool)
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
