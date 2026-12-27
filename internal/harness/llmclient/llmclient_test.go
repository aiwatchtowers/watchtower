package llmclient

import (
	"testing"

	"watchtower/internal/config"
	"watchtower/internal/harness"
)

type fakeBuilder struct {
	harness.Harness
	Builder
	id harness.ID
}

func (f fakeBuilder) ID() harness.ID { return f.id }

func TestWithBuilders(t *testing.T) {
	name := func(h harness.Harness, _ Builder) string { return "module " + string(h.ID()) }
	got := addBuilders(map[string]string{"a": "static"}, []harness.Harness{fakeBuilder{id: "b"}}, name)
	if len(got) != 2 || got["a"] != "static" || got["b"] != "module b" {
		t.Errorf("rows %v", got)
	}
	defer func() {
		if recover() == nil {
			t.Error("a module took over a provider that has a transport")
		}
	}()
	addBuilders(map[string]string{"a": "static"}, []harness.Harness{fakeBuilder{id: "a"}}, name)
}

func TestOptionsModel(t *testing.T) {
	o := Options{Config: &config.Config{}, Model: "pinned"}
	if l, s := o.ModelsFor("claude"); l != "pinned" || s != "pinned" || o.ModelFor("claude") != "pinned" {
		t.Errorf("models %q %q", l, s)
	}
	o.Model = ""
	if l, s := o.ModelsFor("claude"); l == "" || s == "" || o.ModelFor("claude") != s {
		t.Errorf("resolved models %q %q", l, s)
	}
}
