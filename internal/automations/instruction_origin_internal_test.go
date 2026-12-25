package automations

import (
	"strings"
	"testing"
)

// The approval hash covers the mark, so the run snapshot kept for a hash has it,
// and a recipe without it hashes as before the key existed.
func TestRecipe_InstructionOrigin(t *testing.T) {
	personal := Scope{Kind: ScopePersonal}
	const fm = "name: A\ntrigger:\n  manual: true\n"
	plain := mustParse(t, recipeWith(fm, "log(1);\n"), personal)
	marked := mustParse(t, recipeWith(fm+InstructionOriginLine+"\n", "log(1);\n"), personal)
	if plain.InstructionOrigin != "" || marked.InstructionOrigin != "unknown" {
		t.Fatalf("origins = %q, %q", plain.InstructionOrigin, marked.InstructionOrigin)
	}
	if got := string(approvalCanonical(plain)); strings.Contains(got, "instruction_origin") {
		t.Errorf("canonical without the mark = %s", got)
	}
	want := strings.TrimSuffix(string(approvalCanonical(plain)), "}") + `,"instruction_origin":"unknown"}`
	if got := string(approvalCanonical(marked)); got != want {
		t.Errorf("canonical = %s; want %s", got, want)
	}
	last := func(r *Recipe) ApprovalField { f := ApprovalFields(r); return f[len(f)-1] }
	if got := last(plain); got != (ApprovalField{"instruction_origin", ""}) {
		t.Errorf("field without the mark = %+v", got)
	}
	if got := last(marked); got != (ApprovalField{"instruction_origin", "unknown"}) {
		t.Errorf("field = %+v", got)
	}
	for _, bad := range []string{"instruction_origin: owner", "instruction_origin: [unknown]", "instruction_origin:"} {
		if _, err := ParseRecipe("a", recipeWith(fm+bad+"\n", "log(1);\n"), personal); err == nil {
			t.Errorf("%q is accepted", bad)
		}
	}
}
