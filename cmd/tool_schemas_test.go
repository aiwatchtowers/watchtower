package cmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/tools"
)

// schemaShape is a tool schema without its descriptions: the types, property
// names, required lists, enums and nested items a client sees.
type schemaShape struct {
	Type       string                  `json:"type,omitempty"`
	Types      []string                `json:"types,omitempty"`
	Required   []string                `json:"required,omitempty"`
	Enum       []any                   `json:"enum,omitempty"`
	Properties map[string]*schemaShape `json:"properties,omitempty"`
	Items      *schemaShape            `json:"items,omitempty"`
	AnyOf      []*schemaShape          `json:"anyOf,omitempty"`
	OneOf      []*schemaShape          `json:"oneOf,omitempty"`
}

func shapeOf(s *jsonschema.Schema) *schemaShape {
	if s == nil {
		return nil
	}
	out := &schemaShape{Type: s.Type, Types: s.Types, Required: s.Required, Enum: s.Enum, Items: shapeOf(s.Items)}
	if len(s.Properties) > 0 {
		out.Properties = map[string]*schemaShape{}
		for name, p := range s.Properties {
			out.Properties[name] = shapeOf(p)
		}
	}
	for _, a := range s.AnyOf {
		out.AnyOf = append(out.AnyOf, shapeOf(a))
	}
	for _, o := range s.OneOf {
		out.OneOf = append(out.OneOf, shapeOf(o))
	}
	return out
}

// toolSchemaShapes is every registry tool the MCP server can mount (the
// registry buildToolRegistry builds plus the dependency-carrying read tools
// the server adds), keyed by name, as indented JSON.
func toolSchemaShapes(t *testing.T) []byte {
	t.Helper()
	reg := buildToolRegistry(&config.Config{ActiveWorkspace: "test-ws"}, openMCPTestDB(t))
	all := append(reg.All(), tools.DependentReadTools(tools.ReadDeps{})...)
	shapes := map[string]*schemaShape{}
	for _, tool := range all {
		shapes[tool.Name] = shapeOf(tool.InputSchema)
	}
	out, err := json.MarshalIndent(shapes, "", "  ")
	require.NoError(t, err)
	return append(out, '\n')
}

// TestToolSchemasUnchanged pins tool names, property names, types and
// required lists against cmd/testdata/tool_schemas.golden.json (spec
// 2026-12-15-lean-agent-context: shorter descriptions move no client-side
// contract). Descriptions are not compared. The golden file has no update
// flag: a schema change edits it by hand, in its own reviewed commit.
func TestToolSchemasUnchanged(t *testing.T) {
	want, err := os.ReadFile(filepath.Join("testdata", "tool_schemas.golden.json"))
	require.NoError(t, err)
	require.JSONEq(t, string(want), string(toolSchemaShapes(t)))
}
