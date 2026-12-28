package replyschema

import (
	"encoding/json"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type inner struct {
	Name string `json:"name"`
}

type outer struct {
	Kind  string          `json:"kind"`
	List  []inner         `json:"list"`
	Maybe *inner          `json:"maybe"`
	ID    *int            `json:"id"`
	Raw   json.RawMessage `json:"raw"`
}

func rendered(t *testing.T, s *jsonschema.Schema) string {
	t.Helper()
	b, err := json.Marshal(s)
	require.NoError(t, err)
	return string(b)
}

// Why For exists: the library alone describes raw JSON as an array of bytes.
func TestLibraryRendersRawMessageAsBytes(t *testing.T) {
	s, err := jsonschema.For[outer](nil)
	require.NoError(t, err)
	assert.Equal(t, "integer", s.Properties["raw"].Items.Type)
	assert.Contains(t, s.Properties["list"].Types, "null")
}

func TestFor_SettlesNullsAndRefusesUndescribedRaw(t *testing.T) {
	assert.JSONEq(t, `{
		"type": "object",
		"properties": {
			"kind": {"type": "string"},
			"list": {"type": "array", "items": {"type": "object", "properties": {"name": {"type": "string"}},
				"required": ["name"], "additionalProperties": false}},
			"maybe": {"anyOf": [{"type": "object", "properties": {"name": {"type": "string"}},
				"required": ["name"], "additionalProperties": false}, {"type": "null"}]},
			"id": {"type": ["null", "integer"]},
			"raw": false
		},
		"required": ["kind", "list", "maybe", "id", "raw"],
		"additionalProperties": false
	}`, rendered(t, For[outer]()))
}

func TestEdits(t *testing.T) {
	s := For[outer]()
	Drop(s, "maybe", "id")
	Optional(s, "raw")
	Enum(s, "kind", "a", "b")
	NonEmpty(s, "list")
	Set(s, "raw", &jsonschema.Schema{Type: "string"})
	Optional(s, "list.name")
	Require(s, "list.name", "list.name")
	assert.JSONEq(t, `{"type": "object", "properties": {"items": {"type": "array", "items": {
		"type": "object",
		"properties": {
			"kind": {"type": "string", "enum": ["a", "b"]},
			"list": {"type": "array", "minItems": 1, "items": {"type": "object",
				"properties": {"name": {"type": "string"}}, "required": ["name"], "additionalProperties": false}},
			"raw": {"type": "string"}
		},
		"required": ["kind", "list"],
		"additionalProperties": false
	}}}, "required": ["items"], "additionalProperties": false}`, rendered(t, List(s)))
}

func TestEditsOfACloneLeaveTheOriginal(t *testing.T) {
	s := For[outer]()
	before := rendered(t, s)
	c := s.CloneSchemas()
	Drop(c, "kind", "list.name")
	assert.Equal(t, before, rendered(t, s))
}

func TestUnknownPathPanics(t *testing.T) {
	assert.Panics(t, func() { Drop(For[outer](), "list.nope") })
}
