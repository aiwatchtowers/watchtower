// Package schematest checks a reply schema against a full sample reply and the
// value the pipeline's own parser made of it.
package schematest

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
)

// Accepts fails the test unless s allows reply.
func Accepts(t testing.TB, s *jsonschema.Schema, reply string) {
	t.Helper()
	if err := validate(t, s, decode(t, reply)); err != nil {
		t.Errorf("schema refuses %s: %v", reply, err)
	}
}

// Refuses fails the test when s allows reply.
func Refuses(t testing.TB, s *jsonschema.Schema, reply string) {
	t.Helper()
	if validate(t, s, decode(t, reply)) == nil {
		t.Errorf("schema allows %s", reply)
	}
}

// Full checks a sample that holds every property s offers: s allows it, and
// refuses it once any key is taken out, except the keys named in optional
// (dotted paths, arrays not named).
func Full(t testing.TB, s *jsonschema.Schema, sample string, optional ...string) {
	t.Helper()
	Accepts(t, s, sample)

	offered := map[string]bool{}
	offeredPaths(s, "", offered)
	present := map[string]bool{}
	eachKey(decode(t, sample), "", func(path string, _ map[string]any, _ string) { present[path] = true })
	for path := range offered {
		if !present[path] {
			t.Errorf("the schema offers %q, the sample does not hold it", path)
		}
	}
	for _, path := range optional {
		if !present[path] {
			t.Errorf("optional key %q is not in the sample", path)
		}
	}

	root := decode(t, sample)
	eachKey(root, "", func(path string, object map[string]any, key string) {
		value := object[key]
		delete(object, key)
		refused := validate(t, s, root) != nil
		object[key] = value
		if want := !slices.Contains(optional, path); refused != want {
			t.Errorf("reply without %q: refused = %v, want %v", path, refused, want)
		}
	})
}

// Filled fails the test for every field of parsed that is still zero, except
// the ones named in except (dotted JSON names): the parser did not read it. A
// list is filled when each of its fields is filled in at least one element.
func Filled(t testing.TB, parsed any, except ...string) {
	t.Helper()
	filled := map[string]bool{}
	walkFields(reflect.ValueOf(parsed), "", filled)
	for path, ok := range filled {
		if !ok && !slices.Contains(except, path) {
			t.Errorf("the parser left %q empty", path)
		}
	}
}

func decode(t testing.TB, reply string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(reply), &v); err != nil {
		t.Fatalf("reply is not JSON: %v\n%s", err, reply)
	}
	return v
}

func validate(t testing.TB, s *jsonschema.Schema, v any) error {
	t.Helper()
	rs, err := s.Resolve(nil)
	if err != nil {
		t.Fatalf("schema does not resolve: %v", err)
	}
	return rs.Validate(v)
}

func join(path, name string) string { return strings.TrimPrefix(path+"."+name, ".") }

func offeredPaths(s *jsonschema.Schema, path string, into map[string]bool) {
	if s == nil {
		return
	}
	for name, p := range s.Properties {
		into[join(path, name)] = true
		offeredPaths(p, join(path, name), into)
	}
	offeredPaths(s.Items, path, into)
	for _, alt := range s.AnyOf {
		offeredPaths(alt, path, into)
	}
}

func eachKey(v any, path string, visit func(path string, object map[string]any, key string)) {
	switch v := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		for _, k := range keys {
			visit(join(path, k), v, k)
			eachKey(v[k], join(path, k), visit)
		}
	case []any:
		for _, e := range v {
			eachKey(e, path, visit)
		}
	}
}

func walkFields(v reflect.Value, path string, filled map[string]bool) {
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() {
			walkFields(v.Elem(), path, filled)
		}
	case reflect.Slice:
		for i := range v.Len() {
			walkFields(v.Index(i), path, filled)
		}
	case reflect.Struct:
		for i := range v.NumField() {
			name, _, _ := strings.Cut(v.Type().Field(i).Tag.Get("json"), ",")
			at := join(path, name)
			f := v.Field(i)
			empty := f.IsZero() || (f.Kind() == reflect.Slice && f.Len() == 0)
			filled[at] = filled[at] || !empty
			walkFields(f, at, filled)
		}
	default: // a plain value holds no fields
	}
}
