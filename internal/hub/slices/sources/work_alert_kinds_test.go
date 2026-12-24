package sources

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	notifyrules "watchtower/internal/notify"
)

// eventConst names a work alert event constant (eventAsk, EventChatAnswer…)
// and eventValue is an event's wire form (a calendar event's column list is
// no event).
var (
	eventConst = regexp.MustCompile(`^[eE]vent[A-Z]`)
	eventValue = regexp.MustCompile(`^[a-z][a-z_]*$`)
)

// TestKindOfEvent_EveryEventHasAHubNativeKind: every work alert event the
// package declares maps to a hub-native catalog kind. An event KindOfEvent
// missed would be not_capable for the rules, so muted for good. The notice
// event is the exception: a notice carries its own kind.
func TestKindOfEvent_EveryEventHasAHubNativeKind(t *testing.T) {
	events := declaredEvents(t)
	if len(events) < 5 {
		t.Fatalf("found events %v: the scan is broken", events)
	}
	for name, event := range events {
		if event == EventNotice {
			continue
		}
		id := KindOfEvent(event)
		k, ok := notifyrules.Lookup(id)
		if id == "" || !ok || !k.HubNative || !k.PhoneCapable {
			t.Errorf("%s (%q) maps to kind %q (in catalog %v, %+v)", name, event, id, ok, k)
		}
	}
}

// declaredEvents reads the package's non-test files for string constants
// named event*/Event* whose value is a wire word.
func declaredEvents(t *testing.T) map[string]string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(wd, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	fset := token.NewFileSet()
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.CONST {
				continue
			}
			for _, spec := range gd.Specs {
				vs := spec.(*ast.ValueSpec)
				for i, n := range vs.Names {
					if !eventConst.MatchString(n.Name) || i >= len(vs.Values) {
						continue
					}
					lit, ok := vs.Values[i].(*ast.BasicLit)
					if !ok || lit.Kind != token.STRING {
						continue
					}
					v, err := strconv.Unquote(lit.Value)
					if err != nil {
						t.Fatal(err)
					}
					if eventValue.MatchString(v) {
						out[n.Name] = v
					}
				}
			}
		}
	}
	return out
}
