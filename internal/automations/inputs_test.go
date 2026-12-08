package automations

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// specInputs is spec §1's example start form.
const specInputs = `inputs:
  - key: project
    label: Project
    type: select
    options: [WT, OPS]
    default: WT
    required: true
  - key: note
    label: Note
    type: textarea
  - key: dry
    label: Only draft, do not send
    type: toggle
    default: true
  - key: days
    label: Days back
    type: number
    min: 1
    max: 90
    default: 7
`

// specInputsJSON is specInputs normalised: InputsJSON's bytes and the
// approval hash's "inputs" value.
const specInputsJSON = `[{"key":"project","label":"Project","type":"select","options":["WT","OPS"],"default":"WT","required":true},` +
	`{"key":"note","label":"Note","type":"textarea"},` +
	`{"key":"dry","label":"Only draft, do not send","type":"toggle","default":true},` +
	`{"key":"days","label":"Days back","type":"number","default":7,"min":1,"max":90}]`

func inputsRecipe(trigger, inputs string) []byte {
	return recipeWith("name: Report\ntrigger:\n"+trigger+inputs, "return trigger.input;\n")
}

const manualTrigger = "  manual: true\n"

// replyPerms lets a recipe's Inbox cards carry Reply buttons, whose runs
// carry no form values.
const replyPerms = "permissions: [inbox:reply]\noutputs: [inbox]\n"

func TestRecipe_InputsParse(t *testing.T) {
	r := mustParse(t, inputsRecipe(manualTrigger, specInputs), Scope{Kind: ScopePersonal})
	if len(r.Inputs) != 4 {
		t.Fatalf("inputs = %d; want 4", len(r.Inputs))
	}
	keys := []string{}
	for _, f := range r.Inputs {
		keys = append(keys, f.Key)
	}
	if strings.Join(keys, ",") != "project,note,dry,days" {
		t.Fatalf("keys = %v; want recipe order", keys)
	}
	if r.Inputs[2].Default != true || r.Inputs[1].Default != nil {
		t.Fatalf("dry default = %#v, note default = %#v; want true and nil", r.Inputs[2].Default, r.Inputs[1].Default)
	}
	if got := InputsJSON(r.Inputs); got != specInputsJSON {
		t.Fatalf("InputsJSON:\n got: %s\nwant: %s", got, specInputsJSON)
	}
	toggle := mustParse(t, inputsRecipe(manualTrigger, "inputs:\n  - {key: send, label: Send, type: toggle}\n"), Scope{Kind: ScopePersonal})
	if toggle.Inputs[0].Default != false {
		t.Fatalf("toggle default = %#v; want false", toggle.Inputs[0].Default)
	}
	if got := InputsJSON(toggle.Inputs); got != `[{"key":"send","label":"Send","type":"toggle","default":false}]` {
		t.Fatalf("toggle InputsJSON = %s", got)
	}
	if none := mustParse(t, recipeWith(baseFrontmatter, "x\n"), Scope{Kind: ScopePersonal}); none.Inputs != nil || InputsJSON(none.Inputs) != "[]" {
		t.Fatalf("no inputs: %#v, %s", none.Inputs, InputsJSON(none.Inputs))
	}
	back, err := ParseInputsJSON(specInputsJSON)
	if err != nil || !reflect.DeepEqual(back, r.Inputs) {
		t.Fatalf("ParseInputsJSON = %#v, %v; want the parsed fields", back, err)
	}
	for _, s := range []string{"", "[]"} {
		if f, err := ParseInputsJSON(s); f != nil || err != nil {
			t.Fatalf("ParseInputsJSON(%q) = %#v, %v; want nil", s, f, err)
		}
	}
	if _, err := ParseInputsJSON("{"); err == nil {
		t.Fatal("ParseInputsJSON of garbage: want an error")
	}
}

// TestRecipe_InputsNullDefaultIsNone: `default: ~` (or null) is no default,
// so an optional field stays absent from the values, never "".
func TestRecipe_InputsNullDefaultIsNone(t *testing.T) {
	r := mustParse(t, inputsRecipe(manualTrigger, "inputs:\n  - {key: note, label: Note, type: text, default: ~}\n"+
		"  - {key: body, label: Body, type: textarea, default: null}\n  - {key: p, label: P, type: select, options: [A], default: ~}\n"+
		"  - {key: q, label: Q, type: text, default: NULL}\n  - {key: s, label: S, type: text, default: Null}\n"+
		"  - key: e\n    label: E\n    type: text\n    default:\n  - key: t\n    label: T\n    type: text\n    default: !!null\n"),
		Scope{Kind: ScopePersonal})
	for _, f := range r.Inputs {
		if f.Default != nil {
			t.Fatalf("%s default = %#v; want none", f.Key, f.Default)
		}
	}
	got, err := ValidateInput(r.Inputs, nil)
	if err != nil || len(got) != 0 {
		t.Fatalf("values = %#v, %v; want none", got, err)
	}
	if mustParse(t, inputsRecipe(manualTrigger, "inputs:\n  - {key: send, label: Send, type: toggle, default: ~}\n"), Scope{Kind: ScopePersonal}).Inputs[0].Default != false {
		t.Fatal("a toggle with default ~ must default to false")
	}
}

// bigDefaults is n textarea fields f0…, each with a 4096-byte default.
func bigDefaults(n int) string {
	s := "inputs:\n"
	for i := range n {
		s += fmt.Sprintf("  - {key: f%d, label: F, type: textarea, default: %s}\n", i, strings.Repeat("a", MaxInputStringBytes))
	}
	return s
}

func TestRecipe_InputsRefused(t *testing.T) {
	field := func(lines string) string { return "inputs:\n  - key: f\n    label: F\n" + lines }
	many := "inputs:\n"
	for i := range 11 {
		many += fmt.Sprintf("  - {key: f%d, label: F, type: text}\n", i)
	}
	opts21 := make([]string, 21)
	for i := range opts21 {
		opts21[i] = fmt.Sprintf("o%d", i)
	}
	cases := []struct {
		name, trigger, inputs, want string
		line                        int
	}{
		{"unknown field key", manualTrigger, field("    type: text\n    color: red\n"), `unknown key "inputs[0].color"`, 9},
		{"bad key pattern", manualTrigger, "inputs:\n  - {key: Bad, label: F, type: text}\n", `inputs[0].key "Bad" must match`, 6},
		{"missing key", manualTrigger, "inputs:\n  - {label: F, type: text}\n", `inputs[0].key is required`, 6},
		{"duplicate key", manualTrigger, "inputs:\n  - {key: f, label: F, type: text}\n  - {key: f, label: G, type: text}\n", `inputs[1].key "f" is used twice`, 7},
		{"eleven fields", manualTrigger, many, "inputs has 11 fields; the limit is 10", 16},
		{"bad type", manualTrigger, field("    type: date\n"), "inputs[0].type must be one of text, textarea, select, toggle, number", 8},
		{"select without options", manualTrigger, field("    type: select\n"), "inputs[0].options is required for a select", 6},
		{"21 options", manualTrigger, field("    type: select\n    options: [" + strings.Join(opts21, ", ") + "]\n"), "inputs[0].options must have 1-20 entries", 9},
		{"duplicate option", manualTrigger, field("    type: select\n    options: [WT, WT]\n"), `inputs[0].options[1] "WT" is listed twice`, 9},
		{"long option", manualTrigger, field("    type: select\n    options: [" + strings.Repeat("o", 81) + "]\n"), "inputs[0].options[0] must be 1-80 characters", 9},
		{"options on text", manualTrigger, field("    type: text\n    options: [a]\n"), "inputs[0].options is only for a select", 9},
		{"min on text", manualTrigger, field("    type: text\n    min: 1\n"), "inputs[0].min is only for a number", 9},
		{"min above max", manualTrigger, field("    type: number\n    min: 5\n    max: 1\n"), "inputs[0].min is greater than inputs[0].max", 9},
		{"number default not a number", manualTrigger, field("    type: number\n    default: seven\n"), "inputs[0].default must be a number", 9},
		{"default outside options", manualTrigger, field("    type: select\n    options: [WT]\n    default: XX\n"), `inputs[0].default "XX" is not one of the options`, 10},
		{"default above max", manualTrigger, field("    type: number\n    max: 90\n    default: 91\n"), "inputs[0].default must be at most 90", 10},
		{"default below min", manualTrigger, field("    type: number\n    min: 1\n    default: 0\n"), "inputs[0].default must be at least 1", 10},
		{"required toggle", manualTrigger, field("    type: toggle\n    required: true\n"), "inputs[0].required: a toggle always has a value", 9},
		{"long label", manualTrigger, "inputs:\n  - {key: f, label: " + strings.Repeat("л", 61) + ", type: text}\n", "inputs[0].label must be 1-60 characters", 6},
		{"inputs not a list", manualTrigger, "inputs: {key: f}\n", "inputs must be a list of fields", 5},
		{"text default with a newline", manualTrigger, field("    type: text\n    default: \"a\\nb\"\n"), "inputs[0].default must be one line", 9},
		{"required text with an empty default", manualTrigger, field("    type: text\n    required: true\n    default: \"\"\n"), "inputs[0].default of a required field cannot be empty", 10},
		{"schedule", "  schedule: \"0 9 * * *\"\n", "inputs:\n  - {key: project, label: Project, type: text, required: true}\n", "a scheduled run has no one to fill project; give it a default", 6},
		{"event", "  event:\n    type: slack.new_messages\n", "inputs:\n  - {key: project, label: Project, type: text, required: true}\n", "a scheduled run has no one to fill project; give it a default", 7},
		{"reply button", manualTrigger, replyPerms + "inputs:\n  - {key: f, label: F, type: text}\n  - {key: project, label: Project, type: text, required: true}\n", "a Reply button run has no one to fill project; give it a default", 9},
		// yaml.v3 would coerce these; the start form takes the written type only.
		{"label not a string", manualTrigger, "inputs:\n  - {key: f, label: 123, type: text}\n", "inputs[0].label must be a string", 6},
		{"type not a string", manualTrigger, "inputs:\n  - {key: f, label: F, type: !!binary dGV4dA==}\n", "inputs[0].type must be a string", 6},
		{"required null", manualTrigger, field("    type: text\n    required: null\n"), "inputs[0].required must be true or false", 9},
		{"required as text", manualTrigger, field("    type: text\n    required: \"true\"\n"), "inputs[0].required must be true or false", 9},
		{"text default false", manualTrigger, field("    type: text\n    default: false\n"), "inputs[0].default must be a string", 9},
		{"select default a number", manualTrigger, field("    type: select\n    options: [\"7\"]\n    default: 7\n"), "inputs[0].default must be a string", 10},
		{"binary option", manualTrigger, field("    type: select\n    options: [!!binary V1Q=]\n"), "inputs[0].options[0] must be a string", 9},
		{"number option", manualTrigger, field("    type: select\n    options: [7, 14]\n"), "inputs[0].options[0] must be a string", 9},
		{"tagged null text default", manualTrigger, field("    type: text\n    default: !!null 7\n"), "inputs[0].default must be a string", 9},
		{"tagged null number default", manualTrigger, field("    type: number\n    default: !!null 7\n"), "inputs[0].default must be a number", 9},
		{"label with a line separator", manualTrigger, "inputs:\n  - {key: f, label: \"a\\u2028b\", type: text}\n", "inputs[0].label must be one line", 6},
		{"label with a paragraph separator", manualTrigger, "inputs:\n  - {key: f, label: \"a\\u2029b\", type: text}\n", "inputs[0].label must be one line", 6},
		{"label with a next line", manualTrigger, "inputs:\n  - {key: f, label: \"a\\u0085b\", type: text}\n", "inputs[0].label must be one line", 6},
		{"option with a line separator", manualTrigger, field("    type: select\n    options: [\"a\\u2028b\"]\n"), "inputs[0].options[0] must be 1-80 characters on one line", 9},
		{"text default with a line separator", manualTrigger, field("    type: text\n    default: \"a\\u2028b\"\n"), "inputs[0].default must be one line", 9},
		{"label with a newline", manualTrigger, "inputs:\n  - {key: f, label: \"a\\nb\", type: text}\n", "inputs[0].label must be one line", 6},
		{"defaults over 16 KiB", manualTrigger, bigDefaults(4), "inputs: the defaults alone are 16417 bytes as values; the limit is 16384", 6},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			line, msg := wantParseError(t, inputsRecipe(tc.trigger, tc.inputs), tc.want)
			if line != tc.line {
				t.Errorf("line = %d (%s); want %d", line, msg, tc.line)
			}
		})
	}
	// The same required field on a manual trigger parses: the form fills it.
	mustParse(t, inputsRecipe(manualTrigger, "inputs:\n  - {key: project, label: Project, type: text, required: true}\n"), Scope{Kind: ScopePersonal})
	// A Reply button run takes the defaults: a required field with one parses.
	mustParse(t, inputsRecipe(manualTrigger, replyPerms+"inputs:\n  - {key: project, label: Project, type: text, required: true, default: ACME}\n"), Scope{Kind: ScopePersonal})
}

// TestRecipe_InputsSyncAndBuiltinRefused: a sync recipe gets D6's message,
// and a built-in declares no start form.
func TestRecipe_InputsSyncAndBuiltinRefused(t *testing.T) {
	data := recipeWith("name: Watch\ntrigger:\n  sync: custom_tracks\npermissions: [track:scan]\n"+
		"inputs:\n  - {key: project, label: Project, type: text, required: true}\n", "x\n")
	_, err := ParseRecipe("ok", data, Scope{Kind: ScopePersonal})
	if err == nil || !strings.Contains(err.Error(), "a scheduled run has no one to fill project; give it a default") {
		t.Fatalf("sync recipe: err = %v", err)
	}
	_, err = ParseRecipe("ok", inputsRecipe(manualTrigger, "inputs:\n  - {key: f, label: F, type: text}\n"), builtinScope)
	if err == nil || !strings.Contains(err.Error(), "a built-in automation has no start form") {
		t.Fatalf("built-in: err = %v", err)
	}
}

func TestValidateInput(t *testing.T) {
	schema := mustParse(t, inputsRecipe(manualTrigger, specInputs), Scope{Kind: ScopePersonal}).Inputs
	noDefault := mustParse(t, inputsRecipe(manualTrigger, strings.Replace(specInputs, "    default: WT\n", "", 1)), Scope{Kind: ScopePersonal}).Inputs
	text := mustParse(t, inputsRecipe(manualTrigger, "inputs:\n  - {key: line, label: Line, type: text}\n  - {key: body, label: Body, type: textarea}\n"), Scope{Kind: ScopePersonal}).Inputs
	emoji := strings.Repeat("😀", 1024) // 4096 bytes
	cases := []struct {
		name   string
		schema []InputField
		raw    []byte
		want   map[string]any
		errHas string
	}{
		{"nil raw fills defaults", schema, nil, map[string]any{"project": "WT", "dry": true, "days": float64(7)}, ""},
		{"given value kept, defaults filled", schema, []byte(`{"project":"WT"}`), map[string]any{"project": "WT", "dry": true, "days": float64(7)}, ""},
		{"every value", schema, []byte(`{"project":"OPS","note":"a\nb","dry":false,"days":7.5}`),
			map[string]any{"project": "OPS", "note": "a\nb", "dry": false, "days": 7.5}, ""},
		{"select outside options", schema, []byte(`{"project":"XX"}`), nil, "Project must be one of WT, OPS"},
		{"days zero", schema, []byte(`{"days":0}`), nil, "Days back must be at least 1"},
		{"days 91", schema, []byte(`{"days":91}`), nil, "Days back must be at most 90"},
		{"number_as_string", schema, []byte(`{"days":"7"}`), nil, "Days back must be a number"},
		{"number out of range", schema, []byte(`{"days":1e400}`), nil, "Days back must be a finite number"},
		{"toggle as string", schema, []byte(`{"dry":"yes"}`), nil, "Only draft, do not send must be true or false"},
		{"null value", schema, []byte(`{"note":null}`), nil, "Note must be text"},
		{"unknown key", schema, []byte(`{"zzz":1}`), nil, `the start form has no field "zzz"`},
		{"duplicate key", schema, []byte(`{"days":2,"days":3}`), nil, `the start form values name "days" twice`},
		{"null", schema, []byte(`null`), nil, "must be a JSON object"},
		{"array", schema, []byte(`[]`), nil, "must be a JSON object"},
		{"string", schema, []byte(`"x"`), nil, "must be a JSON object"},
		{"number", schema, []byte(`7`), nil, "must be a JSON object"},
		{"trailing data", schema, []byte(`{} {}`), nil, "must be a JSON object"},
		{"broken", schema, []byte(`{"days":`), nil, "must be a JSON object"},
		{"multibyte_boundary", schema, []byte(`{"note":"` + emoji + `"}`), map[string]any{"project": "WT", "note": emoji, "dry": true, "days": float64(7)}, ""},
		{"multibyte_boundary over", schema, []byte(`{"note":"` + emoji + `x"}`), nil, "Note is 4097 bytes; the limit is 4096"},
		{"text with a newline", text, []byte(`{"line":"a\nb"}`), nil, "Line must be one line"},
		{"text with a line separator", text, []byte(`{"line":"a b"}`), nil, "Line must be one line"},
		{"text with a next line", text, []byte(`{"line":"a\u0085b"}`), nil, "Line must be one line"},
		{"textarea with a newline", text, []byte(`{"body":"a\nb"}`), map[string]any{"body": "a\nb"}, ""},
		{"too large", text, []byte(`{"body":"` + strings.Repeat("a", MaxInputJSONBytes-10) + `"}`), nil, "the start form values are 16385 bytes; the limit is 16384"},
		{"empty schema", nil, []byte(`{}`), nil, "this automation has no start form"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ValidateInput(tc.schema, tc.raw)
			if tc.errHas != "" {
				if err == nil || !strings.Contains(err.Error(), tc.errHas) {
					t.Fatalf("err = %v; want %q", err, tc.errHas)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %#v, %v; want %#v", got, err, tc.want)
			}
		})
	}
	for _, raw := range [][]byte{nil, []byte(`{}`), []byte(`{"note":"x"}`)} {
		_, err := ValidateInput(noDefault, raw)
		var me *MissingInputError
		if !errors.As(err, &me) || me.Label != "Project" || err.Error() != "needs its start form: Project" {
			t.Fatalf("raw %s: err = %#v; want *MissingInputError{Project}", raw, err)
		}
	}
	required := mustParse(t, inputsRecipe(manualTrigger, "inputs:\n  - {key: who, label: Who, type: text, required: true}\n"), Scope{Kind: ScopePersonal}).Inputs
	var me *MissingInputError
	if _, err := ValidateInput(required, []byte(`{"who":""}`)); !errors.As(err, &me) || me.Label != "Who" {
		t.Fatalf("empty required text: err = %v; want *MissingInputError{Who}", err)
	}
	// Three 4-KiB defaults parse (under 16 KiB together); a fourth 4-KiB
	// value given in a small raw object takes the stored values over the
	// limit, measured as InputValuesJSON writes them.
	big := mustParse(t, inputsRecipe(manualTrigger, bigDefaults(3)+"  - {key: f3, label: G, type: textarea}\n"), Scope{Kind: ScopePersonal}).Inputs
	raw := []byte(`{"f3":"` + strings.Repeat("a", MaxInputStringBytes) + `"}`)
	if _, err := ValidateInput(big, raw); err == nil || err.Error() != "the start form values are 16417 bytes; the limit is 16384" {
		t.Fatalf("normalised over the limit: err = %v", err)
	}
	if got, err := ValidateInput(big, nil); err != nil || len(InputValuesJSON(got)) > MaxInputJSONBytes {
		t.Fatalf("defaults only: %v", err)
	}
	if got := InputValuesJSON(map[string]any{"b": "<&>", "a": float64(7), "c": true}); got != `{"a":7,"b":"<&>","c":true}` {
		t.Fatalf("InputValuesJSON = %s", got)
	}
	if got, err := ValidateInput(nil, nil); got != nil || err != nil {
		t.Fatalf("empty schema, nil raw = %#v, %v; want nil, nil", got, err)
	}
	optional := mustParse(t, inputsRecipe(manualTrigger, "inputs:\n  - {key: note, label: Note, type: text}\n"), Scope{Kind: ScopePersonal}).Inputs
	if got, err := ValidateInput(optional, nil); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("optional field, nil raw = %#v, %v; want an empty, non-nil map", got, err)
	}
}

// TestApprovalHash_InputsGoldenCanonicalBytes: a recipe with a start form
// hashes it after artifacts; the hex was computed outside Go (Python
// hashlib over these bytes).
func TestApprovalHash_InputsGoldenCanonicalBytes(t *testing.T) {
	r := mustParse(t, recipeWith("name: Report\ntrigger:\n  manual: true\npermissions: [llm:light]\noutputs: [inbox]\nbudget: {tokens: 20000, minutes: 5}\nartifacts: living\n"+specInputs,
		"return trigger.input;\n"), Scope{Kind: ScopePersonal})
	wantCanonical := `{"permissions":["llm:light"],"outputs":["inbox"],"scope":"personal","script":"return trigger.input;\n",` +
		`"trigger":{"manual":true},"missed":"run_once","budget":{"tokens":20000,"minutes":5},"concurrency":1,` +
		`"artifacts":"living","inputs":` + specInputsJSON + `}`
	if got := string(approvalCanonical(r)); got != wantCanonical {
		t.Fatalf("canonical bytes:\n got: %s\nwant: %s", got, wantCanonical)
	}
	const wantHex = "9e01944637ee55a27734a5f70e55b1c4f875782f7277468e6908bffeb09873bc"
	if got := ApprovalHash(r); got != wantHex {
		t.Fatalf("ApprovalHash = %s, want %s", got, wantHex)
	}
	fields := map[string]string{}
	for _, f := range ApprovalFields(r) {
		fields[f.Name] = f.Value
	}
	if fields["inputs"] != specInputsJSON {
		t.Fatalf("ApprovalFields inputs = %s", fields["inputs"])
	}
}
