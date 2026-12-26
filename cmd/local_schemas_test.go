package cmd

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/digest"
)

func TestLocalReplySchemas_EverySchemaTagHasOne(t *testing.T) {
	schemas := localReplySchemas()
	for _, tag := range digest.LocalCallTags() {
		call, _ := digest.LocalCallFor(tag)
		// An image is never described locally: the local provider takes no
		// images, so the call is held back and its reply needs no schema.
		want := call.Reply == digest.ReplySchema && tag != "media.describe"
		if _, has := schemas[tag]; has != want {
			t.Errorf("%s: has a schema = %v, want %v", tag, has, want)
		}
	}
	for tag := range schemas {
		if _, ok := digest.LocalCallFor(tag); !ok {
			t.Errorf("schema %q matches no call", tag)
		}
	}
}

// The local server compiles each schema to a grammar: what it is sent must
// have an object at the root, say what every value is, and use only keywords
// every compiler knows.
func TestLocalReplySchemas_PlainEnoughForAGrammar(t *testing.T) {
	known := map[string]bool{
		"type": true, "properties": true, "required": true, "additionalProperties": true, "items": true,
		"minItems": true, "enum": true, "anyOf": true, "minimum": true, "maximum": true, "description": true,
	}
	var check func(at string, node any)
	check = func(at string, node any) {
		s, ok := node.(map[string]any)
		if !ok {
			t.Errorf("%s: %v is not a described value", at, node)
			return
		}
		for keyword := range s {
			if !known[keyword] {
				t.Errorf("%s: keyword %q", at, keyword)
			}
		}
		if s["type"] == nil && s["anyOf"] == nil {
			t.Errorf("%s: has no type", at)
		}
		if alts, ok := s["anyOf"].([]any); ok {
			for _, alt := range alts {
				check(at+"|", alt)
			}
		} else if s["type"] == "object" && s["additionalProperties"] != false {
			t.Errorf("%s: allows other properties", at)
		}
		if props, ok := s["properties"].(map[string]any); ok {
			for name, p := range props {
				check(at+"."+name, p)
			}
		}
		if s["type"] == "array" && s["enum"] == nil {
			check(at+"[]", s["items"])
		}
	}
	for tag, s := range localReplySchemas() {
		raw, err := json.Marshal(s)
		require.NoError(t, err)
		var node map[string]any
		require.NoError(t, json.Unmarshal(raw, &node))
		assert.Equal(t, "object", node["type"], tag)
		check(tag, node)
	}
}

// Properties are written in the order the prompt asks for them: the model
// fills them in the schema's order.
func TestLocalReplySchemas_KeepFieldOrder(t *testing.T) {
	raw, err := json.Marshal(localReplySchemas()["people.reduce"])
	require.NoError(t, err)
	assert.Less(t, strings.Index(string(raw), `"summary":`), strings.Index(string(raw), `"tactics":`))
	assert.Less(t, strings.Index(string(raw), `"highlights":`), strings.Index(string(raw), `"accomplishments":`))
}

func TestLocalReplySchemas_CallersGetTheirOwn(t *testing.T) {
	localReplySchemas()["people.reduce"].Properties["summary"] = &jsonschema.Schema{Type: "integer"}
	assert.Equal(t, "string", localReplySchemas()["people.reduce"].Properties["summary"].Type)
}
