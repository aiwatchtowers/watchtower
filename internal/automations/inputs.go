package automations

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// InputType is a start-form field's type (`inputs:`, spec §1).
type InputType string

// Start-form field types.
const (
	InputText     InputType = "text"     // one line
	InputTextarea InputType = "textarea" // keeps newlines
	InputSelect   InputType = "select"   // one of Options
	InputToggle   InputType = "toggle"   // a boolean, default false
	InputNumber   InputType = "number"   // a finite JSON number
)

var inputTypes = []InputType{InputText, InputTextarea, InputSelect, InputToggle, InputNumber}

// Start-form limits (spec §1, §2).
const (
	MaxInputFields      = 10
	MaxInputStringBytes = 4096
	MaxInputJSONBytes   = 16384

	maxInputLabelRunes  = 60
	maxInputOptions     = 20
	maxInputOptionRunes = 80
)

var inputKeyPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

// inputFieldKeys are the keys a field may hold, in the canonical order the
// JSON form (InputsJSON, the approval hash) writes them.
var inputFieldKeys = []string{"key", "label", "type", "options", "default", "required", "min", "max"}

// InputField is one start-form field, normalised: Default is nil (none), a
// string (text, textarea, select), a bool (toggle, always set) or a float64
// (number). Its JSON is the canonical form InputsJSON and the approval hash
// write: keys in inputFieldKeys order, absent optional keys omitted.
type InputField struct {
	Key      string    `json:"key"`
	Label    string    `json:"label"`
	Type     InputType `json:"type"`
	Options  []string  `json:"options,omitempty"`
	Default  any       `json:"default,omitempty"`
	Required bool      `json:"required,omitempty"`
	Min      *float64  `json:"min,omitempty"`
	Max      *float64  `json:"max,omitempty"`
}

// InputsJSON is fields' normalised JSON array, "[]" for none: the column
// automations.inputs_json and the approval hash's "inputs" value.
func InputsJSON(fields []InputField) string {
	if len(fields) == 0 {
		return "[]"
	}
	return canonicalText(fields)
}

// ParseInputsJSON reads automations.inputs_json back; "" and "[]" are nil.
func ParseInputsJSON(s string) ([]InputField, error) {
	if s == "" || s == "[]" {
		return nil, nil
	}
	var fields []InputField
	if err := json.Unmarshal([]byte(s), &fields); err != nil {
		return nil, fmt.Errorf("decoding the start form: %w", err)
	}
	if len(fields) == 0 {
		return nil, nil
	}
	return fields, nil
}

// MissingInputError is a required field nothing fills: no value given and
// no default. Callers prefix the automation's name ("<name> needs its start
// form: <label>").
type MissingInputError struct{ Label string }

func (e *MissingInputError) Error() string { return "needs its start form: " + e.Label }

// MsgWatchTakesNoInput refuses start-form values for a watch recipe (a
// personal recipe with a sync trigger): its slot run fills the form from the
// defaults. `automations run`, `dry-run` and `preview` say the same.
const MsgWatchTakesNoInput = "a watch run takes no start form values; its fields use their defaults"

// MsgStartFormNeededOnPhone refuses a phone's run that carries no start
// form values when a required field has no default (D12): the phone's copy
// of the automation predates its form, or the phone itself does. The hub's
// automation_run and the tower's Inbox Run Now from the phone say it; a
// local caller gets the *MissingInputError text.
const MsgStartFormNeededOnPhone = "This automation now needs its start form — refresh and try again, or update Watchtower on the iPhone"

// errNoStartForm is ValidateInput's refusal of values for a recipe without a
// start form.
var errNoStartForm = errors.New("this automation has no start form")

// ValidateInput checks a run's start-form values against schema and returns
// them normalised: absent keys filled with their defaults (an optional
// field without a default stays absent), numbers as float64. raw == nil means
// no values were given: the defaults, or a *MissingInputError for a required
// field without one. Non-nil raw must be a JSON object of at most
// MaxInputJSONBytes without duplicate or unknown keys, each value of its
// field's type; a required text left empty counts as missing. An empty
// schema returns nil for nil raw and refuses any values.
func ValidateInput(schema []InputField, raw []byte) (map[string]any, error) {
	if len(schema) == 0 {
		if raw != nil {
			return nil, errNoStartForm
		}
		return nil, nil
	}
	out := map[string]any{}
	if raw != nil {
		given, err := decodeInputObject(raw)
		if err != nil {
			return nil, err
		}
		for _, key := range slices.Sorted(maps.Keys(given)) { // sorted: the first refusal is stable
			i := slices.IndexFunc(schema, func(f InputField) bool { return f.Key == key })
			if i < 0 {
				return nil, fmt.Errorf("the start form has no field %q", key)
			}
			if out[key], err = inputValue(schema[i], given[key]); err != nil {
				return nil, err
			}
		}
	}
	for _, f := range schema {
		if _, ok := out[f.Key]; !ok && f.Default != nil {
			out[f.Key] = f.Default
		}
		if f.Required && emptyInput(out[f.Key]) {
			return nil, &MissingInputError{Label: f.Label}
		}
	}
	// Defaults can take a small raw object over the limit the stored row
	// keeps; measure what is stored.
	if n := len(InputValuesJSON(out)); n > MaxInputJSONBytes {
		return nil, fmt.Errorf("the start form values are %d bytes; the limit is %d", n, MaxInputJSONBytes)
	}
	return out, nil
}

// InputValuesJSON is the stored form of ValidateInput's values
// (automation_runs.input_json): a JSON object, keys sorted, no HTML
// escaping. values holds only strings, bools and finite numbers.
func InputValuesJSON(values map[string]any) string {
	return canonicalText(values)
}

// emptyInput reports whether a required field's value counts as missing:
// absent, or an empty string.
func emptyInput(v any) bool {
	s, isString := v.(string)
	return v == nil || (isString && s == "")
}

// decodeInputObject decodes raw as one JSON object, refusing duplicate keys
// (encoding/json keeps the last silently) and trailing data. Numbers stay
// json.Number for inputValue.
func decodeInputObject(raw []byte) (map[string]any, error) {
	if len(raw) > MaxInputJSONBytes {
		return nil, fmt.Errorf("the start form values are %d bytes; the limit is %d", len(raw), MaxInputJSONBytes)
	}
	notObject := errors.New("the start form values must be a JSON object")
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, notObject
	}
	out := map[string]any{}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, notObject
		}
		key, _ := tok.(string) // inside an object the decoder yields only string keys
		if _, dup := out[key]; dup {
			return nil, fmt.Errorf("the start form values name %q twice", key)
		}
		var v any
		if err := dec.Decode(&v); err != nil {
			return nil, notObject
		}
		out[key] = v
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return nil, notObject
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, notObject
	}
	return out, nil
}

// inputValue checks one given value against its field and returns it
// normalised.
func inputValue(f InputField, v any) (any, error) {
	switch f.Type {
	case InputText, InputTextarea, InputSelect:
		s, ok := v.(string)
		if !ok {
			if f.Type == InputSelect {
				return nil, fmt.Errorf("%s must be one of %s", f.Label, strings.Join(f.Options, ", "))
			}
			return nil, fmt.Errorf("%s must be text", f.Label)
		}
		return s, checkInputString(f, s)
	case InputToggle:
		b, ok := v.(bool)
		if !ok {
			return nil, fmt.Errorf("%s must be true or false", f.Label)
		}
		return b, nil
	case InputNumber:
		n, ok := v.(json.Number)
		if !ok {
			return nil, fmt.Errorf("%s must be a number", f.Label)
		}
		x, err := strconv.ParseFloat(string(n), 64)
		if err != nil || math.IsInf(x, 0) || math.IsNaN(x) {
			return nil, fmt.Errorf("%s must be a finite number", f.Label)
		}
		return x, checkInputRange(f.Label, x, f.Min, f.Max)
	}
	return nil, fmt.Errorf("%s has an unknown type %q", f.Label, f.Type)
}

// checkInputString is the rule a string value (and a string default) meets.
func checkInputString(f InputField, s string) error {
	switch {
	case f.Type == InputSelect && !slices.Contains(f.Options, s):
		return fmt.Errorf("%s must be one of %s", f.Label, strings.Join(f.Options, ", "))
	case len(s) > MaxInputStringBytes:
		return fmt.Errorf("%s is %d bytes; the limit is %d", f.Label, len(s), MaxInputStringBytes)
	case f.Type == InputText && multiline(s):
		return fmt.Errorf("%s must be one line", f.Label)
	}
	return nil
}

// checkInputRange is the min/max rule for a number value (and default).
func checkInputRange(name string, x float64, lo, hi *float64) error {
	switch {
	case lo != nil && x < *lo:
		return fmt.Errorf("%s must be at least %s", name, formatInputNumber(*lo))
	case hi != nil && x > *hi:
		return fmt.Errorf("%s must be at most %s", name, formatInputNumber(*hi))
	}
	return nil
}

func formatInputNumber(x float64) string { return strconv.FormatFloat(x, 'g', -1, 64) }

// inputDefaults is the values a run of schema gets without a form: every
// default, nil for an empty schema. Unlike ValidateInput it does not check
// required fields (a draft's dry run is not a run).
func inputDefaults(schema []InputField) map[string]any {
	if len(schema) == 0 {
		return nil
	}
	out := map[string]any{}
	for _, f := range schema {
		if f.Default != nil {
			out[f.Key] = f.Default
		}
	}
	return out
}

// ---- parsing `inputs:` ----

// Refusals of a field no one is there to fill, and of an empty default on a
// required field; the create-automation skill quotes them.
const (
	// UnfilledScheduledFormat: a schedule, event or sync run (D6); %s is the key.
	UnfilledScheduledFormat = "a scheduled run has no one to fill %s; give it a default"
	// UnfilledReplyFormat: a Reply button run (inbox:reply) carries no
	// values either; %s is the key.
	UnfilledReplyFormat = "a Reply button run has no one to fill %s; give it a default"
	// EmptyRequiredDefaultSuffix follows "inputs[<i>].default".
	EmptyRequiredDefaultSuffix = " of a required field cannot be empty"
	// DefaultNotAnOptionFormat: a select's default outside its options; the
	// first %s is "inputs[<i>].default", %q the default.
	DefaultNotAnOptionFormat = "%s %q is not one of the options"
)

// checkReplyInputs refuses a recipe that holds inbox:reply and a required
// field without a default: its Reply button runs take the defaults, like a
// scheduled run. n is the `inputs:` node; it runs once permissions are known.
func checkReplyInputs(n *yaml.Node, r *Recipe, m *Manifest) error {
	if n == nil || !m.has(entryInboxReply) {
		return nil
	}
	for i, f := range r.Inputs {
		if f.Required && f.Default == nil {
			return &ParseError{Line: fileLine(n.Content[i]), Msg: fmt.Sprintf(UnfilledReplyFormat, f.Key)}
		}
	}
	return nil
}

// applyInputs parses `inputs:` into r.Inputs (nil when absent). It runs
// after the trigger is known: a schedule, event or sync run has no one to
// fill a required field without a default (D6).
func applyInputs(n *yaml.Node, r *Recipe) error {
	if n == nil {
		return nil
	}
	if r.Scope.IsBuiltin() {
		return &ParseError{Line: fileLine(n), Msg: "a built-in automation has no start form"}
	}
	if n.Kind != yaml.SequenceNode {
		return &ParseError{Line: fileLine(n), Msg: "inputs must be a list of fields"}
	}
	if len(n.Content) > MaxInputFields {
		return &ParseError{Line: fileLine(n.Content[MaxInputFields]),
			Msg: fmt.Sprintf("inputs has %d fields; the limit is %d", len(n.Content), MaxInputFields)}
	}
	unattended := r.Trigger.Kind == TriggerSchedule || r.Trigger.Kind == TriggerEvent || r.Trigger.Kind == TriggerSync
	fields := make([]InputField, 0, len(n.Content))
	for i, item := range n.Content {
		f, err := parseInputField(item, fmt.Sprintf("inputs[%d].", i))
		if err != nil {
			return err
		}
		if slices.ContainsFunc(fields, func(o InputField) bool { return o.Key == f.Key }) {
			return &ParseError{Line: fileLine(item), Msg: fmt.Sprintf("inputs[%d].key %q is used twice", i, f.Key)}
		}
		if unattended && f.Required && f.Default == nil {
			return &ParseError{Line: fileLine(item), Msg: fmt.Sprintf(UnfilledScheduledFormat, f.Key)}
		}
		fields = append(fields, f)
	}
	// A run without a form stores the defaults: they must fit the row.
	if size := len(InputValuesJSON(inputDefaults(fields))); size > MaxInputJSONBytes {
		return &ParseError{Line: fileLine(n), Msg: fmt.Sprintf("inputs: the defaults alone are %d bytes as values; the limit is %d", size, MaxInputJSONBytes)}
	}
	if len(fields) > 0 {
		r.Inputs = fields
	}
	return nil
}

// parseInputField parses one `inputs:` item; prefix is "inputs[<i>]." for
// error messages.
func parseInputField(item *yaml.Node, prefix string) (InputField, error) {
	var f InputField
	if item.Kind != yaml.MappingNode {
		return f, &ParseError{Line: fileLine(item), Msg: strings.TrimSuffix(prefix, ".") + " must be a map {key, label, type, ...}"}
	}
	m, err := mappingFields(item, prefix, inputFieldKeys)
	if err != nil {
		return f, err
	}
	if f.Key, err = inputScalar(m["key"], item, prefix+"key"); err != nil {
		return f, err
	}
	if !inputKeyPattern.MatchString(f.Key) {
		return f, &ParseError{Line: fileLine(m["key"]), Msg: fmt.Sprintf("%skey %q must match %s", prefix, f.Key, inputKeyPattern)}
	}
	if f.Label, err = inputScalar(m["label"], item, prefix+"label"); err != nil {
		return f, err
	}
	if f.Label = strings.TrimSpace(f.Label); utf8.RuneCountInString(f.Label) < 1 || utf8.RuneCountInString(f.Label) > maxInputLabelRunes {
		return f, &ParseError{Line: fileLine(m["label"]), Msg: fmt.Sprintf("%slabel must be 1-%d characters", prefix, maxInputLabelRunes)}
	}
	if multiline(f.Label) {
		return f, &ParseError{Line: fileLine(m["label"]), Msg: prefix + "label must be one line"}
	}
	typ, err := inputScalar(m["type"], item, prefix+"type")
	if err != nil {
		return f, err
	}
	if f.Type = InputType(typ); !slices.Contains(inputTypes, f.Type) {
		names := make([]string, len(inputTypes))
		for i, t := range inputTypes {
			names[i] = string(t)
		}
		return f, &ParseError{Line: fileLine(m["type"]), Msg: fmt.Sprintf("%stype must be one of %s", prefix, strings.Join(names, ", "))}
	}
	if err := parseInputOptions(m, item, prefix, &f); err != nil {
		return f, err
	}
	if err := parseInputBounds(m, prefix, &f); err != nil {
		return f, err
	}
	if v := m["required"]; v != nil {
		if v.Kind != yaml.ScalarNode || v.ShortTag() != "!!bool" {
			return f, &ParseError{Line: fileLine(v), Msg: prefix + "required must be true or false"}
		}
		if err := decodeField(v, prefix+"required", "true or false", &f.Required); err != nil {
			return f, err
		}
		if f.Required && f.Type == InputToggle {
			return f, &ParseError{Line: fileLine(v), Msg: prefix + "required: a toggle always has a value; drop required"}
		}
	}
	return f, parseInputDefault(m["default"], prefix, &f)
}

// inputScalar decodes a required string key of a field.
func inputScalar(n, item *yaml.Node, name string) (string, error) {
	if n == nil {
		return "", &ParseError{Line: fileLine(item), Msg: name + " is required"}
	}
	return inputString(n, name)
}

// inputString decodes a string scalar as written: yaml.v3 would turn a bool,
// a number, a null or !!binary into a string, and the form takes none of
// them (quote the value to mean the text).
func inputString(n *yaml.Node, name string) (string, error) {
	var s string
	if n.Kind != yaml.ScalarNode || n.ShortTag() != "!!str" {
		return "", &ParseError{Line: fileLine(n), Msg: name + " must be a string"}
	}
	return s, decodeField(n, name, "a string", &s)
}

func parseInputOptions(m map[string]*yaml.Node, item *yaml.Node, prefix string, f *InputField) error {
	n := m["options"]
	switch {
	case n == nil && f.Type == InputSelect:
		return &ParseError{Line: fileLine(item), Msg: prefix + "options is required for a select"}
	case n == nil:
		return nil
	case f.Type != InputSelect:
		return &ParseError{Line: fileLine(n), Msg: prefix + "options is only for a select"}
	case n.Kind != yaml.SequenceNode:
		return &ParseError{Line: fileLine(n), Msg: prefix + "options must be a list of strings"}
	case len(n.Content) < 1 || len(n.Content) > maxInputOptions:
		return &ParseError{Line: fileLine(n), Msg: fmt.Sprintf("%soptions must have 1-%d entries", prefix, maxInputOptions)}
	}
	for i, o := range n.Content {
		name := fmt.Sprintf("%soptions[%d]", prefix, i)
		s, err := inputString(o, name)
		if err != nil {
			return err
		}
		if c := utf8.RuneCountInString(s); c < 1 || c > maxInputOptionRunes || multiline(s) {
			return &ParseError{Line: fileLine(o), Msg: fmt.Sprintf("%s must be 1-%d characters on one line", name, maxInputOptionRunes)}
		}
		if slices.Contains(f.Options, s) {
			return &ParseError{Line: fileLine(o), Msg: fmt.Sprintf("%s %q is listed twice", name, s)}
		}
		f.Options = append(f.Options, s)
	}
	return nil
}

func parseInputBounds(m map[string]*yaml.Node, prefix string, f *InputField) error {
	for _, b := range []struct {
		key string
		dst **float64
	}{{"min", &f.Min}, {"max", &f.Max}} {
		n := m[b.key]
		if n == nil {
			continue
		}
		if f.Type != InputNumber {
			return &ParseError{Line: fileLine(n), Msg: prefix + b.key + " is only for a number"}
		}
		x, err := inputNumber(n, prefix+b.key)
		if err != nil {
			return err
		}
		*b.dst = &x
	}
	if f.Min != nil && f.Max != nil && *f.Min > *f.Max {
		return &ParseError{Line: fileLine(m["min"]), Msg: prefix + "min is greater than " + prefix + "max"}
	}
	return nil
}

// inputNumber decodes a finite YAML number (an int or a float scalar).
func inputNumber(n *yaml.Node, name string) (float64, error) {
	var x float64
	if n.Kind != yaml.ScalarNode || (n.ShortTag() != "!!int" && n.ShortTag() != "!!float") {
		return 0, &ParseError{Line: fileLine(n), Msg: name + " must be a number"}
	}
	if err := decodeField(n, name, "a number", &x); err != nil {
		return 0, err
	}
	if math.IsInf(x, 0) || math.IsNaN(x) {
		return 0, &ParseError{Line: fileLine(n), Msg: name + " must be a finite number"}
	}
	return x, nil
}

// parseInputDefault decodes `default` by the field's type and checks it
// meets the rule a value would; `default: ~` (null) is no default, and a
// toggle without one defaults to false.
func parseInputDefault(n *yaml.Node, prefix string, f *InputField) error {
	name := prefix + "default"
	if n == nil || isYAMLNull(n) {
		if f.Type == InputToggle {
			f.Default = false
		}
		return nil
	}
	if n.Kind != yaml.ScalarNode {
		return &ParseError{Line: fileLine(n), Msg: name + " must be a single value"}
	}
	switch f.Type {
	case InputToggle:
		var b bool
		if n.ShortTag() != "!!bool" {
			return &ParseError{Line: fileLine(n), Msg: name + " must be true or false"}
		}
		if err := decodeField(n, name, "true or false", &b); err != nil {
			return err
		}
		f.Default = b
	case InputNumber:
		x, err := inputNumber(n, name)
		if err != nil {
			return err
		}
		if err := checkInputRange(name, x, f.Min, f.Max); err != nil {
			return &ParseError{Line: fileLine(n), Msg: err.Error()}
		}
		f.Default = x
	default:
		s, err := inputString(n, name)
		if err != nil {
			return err
		}
		if err := checkInputDefaultString(f, s, name); err != nil {
			return &ParseError{Line: fileLine(n), Msg: err.Error()}
		}
		f.Default = s
	}
	return nil
}

// isYAMLNull reports whether n is a written null: `~`, null/Null/NULL or
// no value, with or without a !!null tag. A tagged non-null value (`!!null
// 7`) is not; the type's own check refuses it.
func isYAMLNull(n *yaml.Node) bool {
	if n.Kind != yaml.ScalarNode || n.ShortTag() != "!!null" {
		return false
	}
	switch n.Value {
	case "", "~", "null", "Null", "NULL":
		return true
	}
	return false
}

// lineBreaks are the characters that break a line on screen: CR, LF, NEL
// and the Unicode line and paragraph separators.
const lineBreaks = "\r\n\u0085  "

// multiline reports whether s would show as more than one line.
func multiline(s string) bool { return strings.ContainsAny(s, lineBreaks) }

func checkInputDefaultString(f *InputField, s, name string) error {
	switch {
	case f.Type == InputSelect && !slices.Contains(f.Options, s):
		return fmt.Errorf(DefaultNotAnOptionFormat, name, s)
	case f.Required && s == "":
		return errors.New(name + EmptyRequiredDefaultSuffix)
	case len(s) > MaxInputStringBytes:
		return fmt.Errorf("%s is %d bytes; the limit is %d", name, len(s), MaxInputStringBytes)
	case f.Type == InputText && multiline(s):
		return errors.New(name + " must be one line")
	}
	return nil
}
