package caps

import (
	"strings"
	"testing"
)

func TestModuleRowsFailClosed(t *testing.T) {
	for name, raw := range map[string]string{
		"no JSON":   `<<<<<<< ours`,
		"empty":     ``,
		"no id":     `[{"display_name":"A","caps":{"tools":"none"}}]`,
		"no name":   `[{"id":"a","caps":{"tools":"none"}}]`,
		"zero caps": `[{"id":"a","display_name":"A"}]`,
	} {
		if rows, err := parseModuleRows([]byte(raw)); err == nil {
			t.Errorf("%s: parsed as %+v", name, rows)
		}
	}
}

// A module's row never replaces a row written by hand, nor another module's.
func TestModuleRowsDuplicateIsRefused(t *testing.T) {
	into := map[string]Capabilities{"a": {Tools: ToolsNone}}
	taken := Capabilities{Tools: ToolsWatchtower}
	err := addModuleRows(into, []ModuleRow{{ID: "a", Caps: taken}, {ID: "b", Caps: taken}, {ID: "b"}})
	if err == nil || !strings.Contains(err.Error(), `"a"`) || !strings.Contains(err.Error(), `"b"`) {
		t.Errorf("error %v must name both ids", err)
	}
	if into["a"].Tools != ToolsNone || into["b"] != taken {
		t.Errorf("table %+v", into)
	}
}

func TestModuleRowsAreInTheTable(t *testing.T) {
	for _, r := range ModuleRows() {
		if got, ok := For(r.ID); !ok || got != r.Caps {
			t.Errorf("%s: table row %+v, %v", r.ID, got, ok)
		}
	}
}
