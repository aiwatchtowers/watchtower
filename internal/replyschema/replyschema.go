// Package replyschema builds the JSON schema a local model's reply is
// constrained to, from the Go type the reply's parser reads. The server
// compiles the schema to a grammar, so it stays plain: no $ref, no patterns,
// and a null only where the parser means something by it.
package replyschema

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
)

// For infers the schema of T. jsonschema.For alone gives three wrong answers
// here: a slice may be null, a json.RawMessage is an array of bytes, and a
// nullable object is a type list, which some servers compile without its
// properties. A slice is always an array, a json.RawMessage matches nothing
// until Set describes it, and a nullable object is an anyOf.
func For[T any]() *jsonschema.Schema {
	s, err := jsonschema.For[T](&jsonschema.ForOptions{TypeSchemas: map[reflect.Type]*jsonschema.Schema{
		reflect.TypeFor[json.RawMessage](): {Not: &jsonschema.Schema{}},
	}})
	if err != nil {
		panic("replyschema: " + err.Error())
	}
	settleNulls(s)
	return s
}

func settleNulls(s *jsonschema.Schema) {
	if s == nil {
		return
	}
	for _, p := range s.Properties {
		settleNulls(p)
	}
	settleNulls(s.Items)
	if !slices.Contains(s.Types, "null") {
		return
	}
	switch {
	case slices.Contains(s.Types, "array"):
		s.Type, s.Types = "array", nil
	case slices.Contains(s.Types, "object"):
		object := *s
		object.Type, object.Types = "object", nil
		*s = jsonschema.Schema{AnyOf: []*jsonschema.Schema{&object, {Type: "null"}}}
	}
}

// List wraps item for a parser that reads a bare array: the root must be an
// object, and those parsers cut from the first "[" to the last "]", so "items"
// is its only property.
func List(item *jsonschema.Schema) *jsonschema.Schema {
	return &jsonschema.Schema{
		Type:                 "object",
		Properties:           map[string]*jsonschema.Schema{"items": {Type: "array", Items: item}},
		Required:             []string{"items"},
		AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
	}
}

// parentOf returns the object that holds the last name of a dotted path, and
// that name. The path goes through arrays without naming them. An unknown path
// is a mistake in the package's own table, so it panics.
func parentOf(s *jsonschema.Schema, path string) (*jsonschema.Schema, string) {
	names := strings.Split(path, ".")
	for i, name := range names {
		for s.Items != nil {
			s = s.Items
		}
		next, ok := s.Properties[name]
		if !ok {
			panic(fmt.Sprintf("replyschema: no property %q in path %q", name, path))
		}
		if i < len(names)-1 {
			s = next
		}
	}
	return s, names[len(names)-1]
}

// At returns the schema at path.
func At(s *jsonschema.Schema, path string) *jsonschema.Schema {
	parent, name := parentOf(s, path)
	return parent.Properties[name]
}

// Set replaces the schema at path.
func Set(s *jsonschema.Schema, path string, with *jsonschema.Schema) {
	parent, name := parentOf(s, path)
	parent.Properties[name] = with
}

// Enum limits the string at path to values.
func Enum(s *jsonschema.Schema, path string, values ...string) {
	at := At(s, path)
	at.Enum = make([]any, len(values))
	for i, v := range values {
		at.Enum[i] = v
	}
}

// NonEmpty requires at least one element in the array at path.
func NonEmpty(s *jsonschema.Schema, path string) {
	At(s, path).MinItems = jsonschema.Ptr(1)
}

// Require makes the properties at paths required.
func Require(s *jsonschema.Schema, paths ...string) {
	for _, path := range paths {
		parent, name := parentOf(s, path)
		if !slices.Contains(parent.Required, name) {
			parent.Required = append(parent.Required, name)
		}
	}
}

// Optional lets a reply leave out the properties at paths.
func Optional(s *jsonschema.Schema, paths ...string) {
	for _, path := range paths {
		parent, name := parentOf(s, path)
		parent.Required = without(parent.Required, name)
	}
}

// Drop removes the properties at paths: the reply may not carry them.
func Drop(s *jsonschema.Schema, paths ...string) {
	for _, path := range paths {
		parent, name := parentOf(s, path)
		delete(parent.Properties, name)
		parent.Required = without(parent.Required, name)
		parent.PropertyOrder = without(parent.PropertyOrder, name)
	}
}

// without copies: a cloned schema shares these slices with its original.
func without(names []string, name string) []string {
	var kept []string
	for _, n := range names {
		if n != name {
			kept = append(kept, n)
		}
	}
	return kept
}
