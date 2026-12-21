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

// nameKeyed lists the schema keywords whose object keys are names chosen by
// the schema (a property called "description" stays), not keywords.
var nameKeyed = map[string]bool{"properties": true, "patternProperties": true, "$defs": true, "definitions": true, "dependentSchemas": true}

// literalKeyed keywords hold accepted input values, not schemas: their
// content is compared untouched, a "description" key inside included.
var literalKeyed = map[string]bool{"enum": true, "const": true, "default": true, "examples": true}

// withoutDescriptions drops every "description" keyword from a decoded
// schema, recursively; everything else (types, required, enums, bounds,
// formats, defaults) stays.
func withoutDescriptions(v any, names bool) any {
	switch x := v.(type) {
	case map[string]any:
		out := map[string]any{}
		for k, child := range x {
			if !names && k == "description" {
				continue
			}
			if !names && literalKeyed[k] {
				out[k] = child // literal data: compared as is
				continue
			}
			out[k] = withoutDescriptions(child, !names && nameKeyed[k])
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, child := range x {
			out[i] = withoutDescriptions(child, false)
		}
		return out
	default:
		return v
	}
}

func shapeOf(t *testing.T, s *jsonschema.Schema) any {
	t.Helper()
	raw, err := json.Marshal(s)
	require.NoError(t, err)
	var decoded any
	require.NoError(t, json.Unmarshal(raw, &decoded))
	return withoutDescriptions(decoded, false)
}

// toolSchemaShapes is every registry tool the MCP server can mount (the
// registry buildToolRegistry builds plus the dependency-carrying read tools
// the server adds), keyed by name, as indented JSON.
func toolSchemaShapes(t *testing.T) []byte {
	t.Helper()
	reg := buildToolRegistry(&config.Config{ActiveWorkspace: "test-ws"}, openMCPTestDB(t))
	all := append(reg.All(), tools.DependentReadTools(tools.ReadDeps{})...)
	shapes := map[string]any{}
	for _, tool := range all {
		shapes[tool.Name] = shapeOf(t, tool.InputSchema)
	}
	out, err := json.MarshalIndent(shapes, "", "  ")
	require.NoError(t, err)
	return append(out, '\n')
}

// TestToolSchemasUnchanged pins every tool's full input schema, with only
// the "description" keywords removed (names, types, required lists, enums,
// bounds and the rest), against cmd/testdata/tool_schemas.golden.json (spec
// 2026-12-15-lean-agent-context: shorter descriptions move no client-side
// contract). Descriptions are not compared. The golden file has no update
// flag: a schema change edits it by hand, in its own reviewed commit.
func TestToolSchemasUnchanged(t *testing.T) {
	want, err := os.ReadFile(filepath.Join("testdata", "tool_schemas.golden.json"))
	require.NoError(t, err)
	require.JSONEq(t, string(want), string(toolSchemaShapes(t)))
}

// TestWithoutDescriptionsKeepsLiterals pins the helper: a schema keyword
// "description" goes, a property named "description" and a "description"
// key inside a literal value (enum, const, default, examples) stay.
func TestWithoutDescriptionsKeepsLiterals(t *testing.T) {
	in := map[string]any{
		"description": "dropped",
		"properties": map[string]any{
			"description": map[string]any{"type": "string", "description": "dropped too"},
		},
		"enum":     []any{map[string]any{"description": "kept"}},
		"const":    map[string]any{"description": "kept"},
		"default":  map[string]any{"description": "kept"},
		"examples": []any{map[string]any{"description": "kept"}},
	}
	want := map[string]any{
		"properties": map[string]any{
			"description": map[string]any{"type": "string"},
		},
		"enum":     []any{map[string]any{"description": "kept"}},
		"const":    map[string]any{"description": "kept"},
		"default":  map[string]any{"description": "kept"},
		"examples": []any{map[string]any{"description": "kept"}},
	}
	require.Equal(t, want, withoutDescriptions(in, false))
}
