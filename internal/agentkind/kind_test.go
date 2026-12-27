package agentkind

import (
	"fmt"
	"strings"
	"testing"
)

func TestAgentKind_ParseAcceptsOnlyAgentKinds(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want Kind
		ok   bool
	}{
		{"claude", Claude, true},
		{"codex", Codex, true},
		{"shell", "", false},
		{"", "", false},
		{"Claude", "", false},
		{"CODEX", "", false},
		{" codex", "", false},
		{"gemini", "", false},
	} {
		got, ok := Parse(tc.in)
		if got != tc.want || ok != tc.ok {
			t.Errorf("Parse(%q) = %q, %v; want %q, %v", tc.in, got, ok, tc.want, tc.ok)
		}
		if IsAgent(tc.in) != tc.ok {
			t.Errorf("IsAgent(%q) = %v, want %v", tc.in, !tc.ok, tc.ok)
		}
	}
}

func TestAgentKind_LabelAndDisplayName(t *testing.T) {
	for _, tc := range []struct {
		k            Kind
		label, title string
	}{
		{Claude, "claude-code", "Claude Code"},
		{Codex, "codex-cli", "Codex"},
		{"shell", "", ""},
		{"", "", ""},
	} {
		if got := tc.k.Label(); got != tc.label {
			t.Errorf("%q.Label() = %q, want %q", tc.k, got, tc.label)
		}
		if got := tc.k.DisplayName(); got != tc.title {
			t.Errorf("%q.DisplayName() = %q, want %q", tc.k, got, tc.title)
		}
	}
}

// SQLKinds lists exactly the kinds Parse accepts, so a new kind cannot be
// added to one and forgotten in the other.
func TestAgentKind_SQLKindsMatchesParse(t *testing.T) {
	if got := SQLKinds(); got != "('claude','codex')" {
		t.Fatalf("SQLKinds() = %q", got)
	}
	inner := strings.TrimSuffix(strings.TrimPrefix(SQLKinds(), "("), ")")
	for quoted := range strings.SplitSeq(inner, ",") {
		s := strings.Trim(quoted, "'")
		if _, ok := Parse(s); !ok || fmt.Sprintf("'%s'", s) != quoted {
			t.Errorf("SQLKinds lists %s, which Parse rejects", quoted)
		}
	}
}

// The registry is the one list: All, Names, Choices and SQLKinds derive
// from it, in its order, and each entry has its label and product name.
func TestAgentKind_RegistryDerivesEveryList(t *testing.T) {
	all := All()
	if len(all) != 2 || all[0] != Claude || all[1] != Codex {
		t.Fatalf("All() = %v", all)
	}
	if got := strings.Join(Names(), ","); got != "claude,codex" {
		t.Errorf("Names() = %q", got)
	}
	if got := Choices("or"); got != "claude or codex" {
		t.Errorf(`Choices("or") = %q`, got)
	}
	for _, d := range Registry() {
		if d.Label == "" || d.DisplayName == "" {
			t.Errorf("agent kind %q: registry entry needs a label and a display name", d.Kind)
		}
		if d.Kind.Label() != d.Label || d.Kind.DisplayName() != d.DisplayName {
			t.Errorf("agent kind %q: accessors disagree with the registry", d.Kind)
		}
	}
}

// choices joins three or more names with commas before the conjunction.
func TestAgentKind_ChoicesJoinsLongLists(t *testing.T) {
	for _, tc := range []struct {
		names []string
		want  string
	}{
		{[]string{"a"}, "a"},
		{[]string{"a", "b"}, "a or b"},
		{[]string{"a", "b", "c"}, "a, b or c"},
	} {
		if got := choices(tc.names, "or"); got != tc.want {
			t.Errorf("choices(%v) = %q, want %q", tc.names, got, tc.want)
		}
	}
}

// An unknown kind is an honest refusal naming the value and what this
// version supports.
func TestAgentKind_UnsupportedNamesTheValue(t *testing.T) {
	err := Unsupported("gemini")
	if err == nil || err.Error() != `agent kind "gemini" is not supported by this version (claude or codex)` {
		t.Fatalf("Unsupported = %v", err)
	}
	if _, err := ParseOrRefuse("gemini"); err == nil || err.Error() != Unsupported("gemini").Error() {
		t.Errorf("ParseOrRefuse(gemini) = %v", err)
	}
	if k, err := ParseOrRefuse("codex"); err != nil || k != Codex {
		t.Errorf("ParseOrRefuse(codex) = %q, %v", k, err)
	}
}

// The harness registry's view replaces a table row by kind and adds a new
// kind after the table; an empty or unset view leaves the table.
func TestSetView_OverlaysAndAppends(t *testing.T) {
	t.Cleanup(func() { SetView(nil) })
	SetView(func() []Descriptor { return nil })
	if got := Names(); len(got) != 2 {
		t.Fatalf("empty view: Names() = %v, want the table", got)
	}
	SetView(func() []Descriptor {
		return []Descriptor{
			{Kind: "newagent", Label: "new-cli", DisplayName: "New"},
			{Kind: Codex, Label: "codex-module", DisplayName: "Codex (module)"},
		}
	})
	if got := strings.Join(Names(), ","); got != "claude,codex,newagent" {
		t.Fatalf("Names() = %s, want claude,codex,newagent", got)
	}
	if Codex.Label() != "codex-module" || Claude.Label() != "claude-code" {
		t.Fatalf("labels = %q, %q; want the module's for codex, the table's for claude", Codex.Label(), Claude.Label())
	}
	if !IsAgent("newagent") || SQLKinds() != "('claude','codex','newagent')" {
		t.Fatalf("IsAgent(newagent) = %v, SQLKinds = %s", IsAgent("newagent"), SQLKinds())
	}
}

// A kind nothing guards is left out of the armed-session queries by name; with
// none the condition is empty, so the SQL of the guarded kinds is unchanged.
func TestSQLGuarded_LeavesOutUnguardedKinds(t *testing.T) {
	t.Cleanup(func() { SetView(nil) })
	if got := SQLGuarded("kind"); got != "" {
		t.Fatalf("SQLGuarded with the table alone = %q, want none", got)
	}
	SetView(func() []Descriptor {
		return []Descriptor{{Kind: "newagent", Label: "new-cli", DisplayName: "New", Unguarded: true}}
	})
	if got := SQLGuarded("ts.kind"); got != " AND ts.kind NOT IN ('newagent')" {
		t.Fatalf("SQLGuarded = %q", got)
	}
	if !Kind("newagent").Unguarded() || Claude.Unguarded() || Codex.Unguarded() || Kind("shell").Unguarded() {
		t.Fatal("Unguarded is true for newagent alone")
	}
}

// A kind whose launch is not built yet stays an agent kind (rows, hooks,
// feeds) but no start may pick it: LaunchError says why, ParseLaunchable
// refuses it, and the launch choices leave it out.
func TestNotLaunchableKind(t *testing.T) {
	t.Cleanup(func() { SetView(nil) })
	SetView(func() []Descriptor {
		return []Descriptor{{Kind: "newagent", Label: "new-cli", DisplayName: "New", NotLaunchable: "not wired"}}
	})
	if !IsAgent("newagent") || !strings.Contains(SQLKinds(), "'newagent'") {
		t.Fatalf("a pending kind must stay an agent kind: IsAgent = %v, SQLKinds = %s", IsAgent("newagent"), SQLKinds())
	}
	err := Kind("newagent").LaunchError()
	if err == nil || !strings.Contains(err.Error(), "New sessions are not available yet") || !strings.Contains(err.Error(), "not wired") {
		t.Fatalf("LaunchError = %v", err)
	}
	if _, err := ParseLaunchable("newagent"); err == nil {
		t.Fatal("ParseLaunchable accepted a pending kind")
	}
	if _, err := ParseLaunchable("gemini"); err == nil || !strings.Contains(err.Error(), "not supported") {
		t.Fatalf("ParseLaunchable(gemini) = %v", err)
	}
	if k, err := ParseLaunchable("codex"); err != nil || k != Codex {
		t.Fatalf("ParseLaunchable(codex) = %q, %v", k, err)
	}
	if got := LaunchChoices("or"); got != "claude or codex" {
		t.Fatalf("LaunchChoices = %q", got)
	}
	if Claude.LaunchError() != nil || Codex.LaunchError() != nil {
		t.Fatal("claude and codex must stay launchable")
	}
	// The refusal names the launchable kinds once: the unknown value's own
	// error, which lists them too, is not repeated; a pending kind's reason
	// rides along.
	_, unknownErr := ParseLaunchable("gemini")
	if got := LaunchRefusal("--agent", "gemini", unknownErr).Error(); got != `--agent must be claude or codex, got "gemini"` {
		t.Fatalf("LaunchRefusal(gemini) = %q", got)
	}
	_, pendingErr := ParseLaunchable("newagent")
	got := LaunchRefusal("--agent", "newagent", pendingErr).Error()
	if strings.Count(got, "claude or codex") != 1 || !strings.Contains(got, "not wired") {
		t.Fatalf("LaunchRefusal(newagent) = %q", got)
	}
}

// KeepView puts the view back, not a copy of the rows it answered: a row the
// view gains later is still listed.
func TestKeepViewKeepsTheViewLive(t *testing.T) {
	t.Cleanup(KeepView())
	var rows []Descriptor
	SetView(func() []Descriptor { return rows })
	restore := KeepView()
	SetView(func() []Descriptor { return []Descriptor{{Kind: "marked"}} })
	restore()
	rows = append(rows, Descriptor{Kind: "later"})
	names := Names()
	if last := names[len(names)-1]; last != "later" {
		t.Fatalf("Names() = %v, want the row the restored view gained", names)
	}
}
