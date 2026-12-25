package automations

import (
	"encoding/json"
	"log"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/tools"
)

// A value a run keeps with state.set outlives the run's journal, which rawReads
// reads. So its origin is kept with it: the sources the run had read by then,
// under stateRawKey of the same JSON object, whatever is ticked at that time (a
// source may be ticked later). A later run that gets the value counts as having
// read them.

// stateRawKey is the engine's own key of an automation's state: an object that
// maps a state key to the sources its value may hold raw text of, an empty list
// for none. Scripts neither see nor write it.
const stateRawKey = "$raw_sources"

// plainNumber is a number as text: a Slack ts, a mail uid.
var plainNumber = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?$`)

// holdsNoText reports whether raw is a value that cannot hold text of a message:
// null, a boolean, a number, or a string that is empty, a number, a date or an
// RFC 3339 time. Cursors are such values, and they carry no source.
func holdsNoText(raw json.RawMessage) bool {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return false
	}
	switch x := v.(type) {
	case nil, bool, float64:
		return true
	case string:
		if x == "" || plainNumber.MatchString(x) {
			return true
		}
		_, dateErr := time.Parse(time.DateOnly, x)
		_, timeErr := time.Parse(time.RFC3339, x)
		return dateErr == nil || timeErr == nil
	}
	return false
}

// entryHoldsNoText is holdsNoText for a state entry. state.all() gives the key
// too, and a script can make one of a mail's subject or sender: a key with a
// space, an @ or a non-ASCII letter in it counts as text. A slug of a subject
// looks like an id and does not.
func entryHoldsNoText(key string, raw json.RawMessage) bool {
	return !strings.ContainsFunc(key, func(r rune) bool {
		return r == '@' || unicode.IsSpace(r) || r > unicode.MaxASCII && unicode.IsLetter(r)
	}) && holdsNoText(raw)
}

// takeStateNotes removes stateRawKey from state and returns what it held. A
// damaged note is no note: its values count as those from before it was kept.
func takeStateNotes(state map[string]json.RawMessage) map[string][]string {
	notes := map[string][]string{}
	raw, ok := state[stateRawKey]
	delete(state, stateRawKey)
	if !ok || json.Unmarshal(raw, &notes) != nil || notes == nil {
		return map[string][]string{}
	}
	return notes
}

// stateNote is the note of a value set now: the sources the run has read so far.
// It is empty for none, and nil (no note) when the recipe may read none either,
// so the state of such a recipe stays as it always was. If it is given a read
// permission later, that value counts as raw until it is set again.
func stateNote(env *Env, reg ToolRegistry) []string {
	read := sourcesOf(rawReads(env.Journal, reg))
	if read == nil && len(env.Manifest.readableRawSources(reg)) > 0 {
		return []string{}
	}
	return read
}

// stateRawSources are the sources whose raw text the values of keys may hold. A
// value without a note was written before the origin was kept: it counts as
// whatever the recipe may read.
func stateRawSources(env *Env, reg ToolRegistry, keys ...string) []string {
	out := []string{}
	for _, key := range keys {
		sources, known := env.Buffer.RawSources(key)
		if !known {
			sources = env.Manifest.readableRawSources(reg)
		}
		out = append(out, sources...)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// readableRawSources are the sources whose raw text the manifest lets a script
// read, by a tool, a primitive or the owner's Slack connector.
func (m *Manifest) readableRawSources(reg ToolRegistry) []string {
	if m == nil || reg == nil {
		return tools.AllLocalSources()
	}
	var out []string
	for _, p := range m.entries {
		switch {
		case p.Capability == kindTool:
			t, ok := reg.Get(p.Tool)
			if !ok {
				return tools.AllLocalSources()
			}
			out = append(out, t.RawSources...)
		case p.Capability == "builtin":
			out = append(out, PrimitiveRawSources[p.Verb]...)
		case p.String() == EntrySlackLive:
			out = append(out, config.LocalOnlySlack)
		}
	}
	for _, t := range reg.List(tools.AutomationSurface) {
		if m.AdmitsTool(t) {
			out = append(out, t.RawSources...)
		}
	}
	return out
}

// RecipeRawSources are the sources whose raw text the script of a may have: what
// its recipe's permissions let it read and what its state was noted to hold,
// which outlives a permission. They are all sources when either cannot be read.
func RecipeRawSources(database *db.DB, a *db.Automation, reg ToolRegistry) []string {
	raw, err := database.GetAutomationState(a.ID)
	if err != nil {
		log.Printf("on this Mac only: automation %d counts as reading every source: %v", a.ID, err)
		return tools.AllLocalSources()
	}
	var state map[string]json.RawMessage
	if json.Unmarshal(raw, &state) != nil {
		return tools.AllLocalSources()
	}
	out := permittedRawSources(a, reg)
	for _, sources := range takeStateNotes(state) {
		out = append(out, sources...)
	}
	return out
}

func permittedRawSources(a *db.Automation, reg ToolRegistry) []string {
	scope := ScopeOf(*a)
	r, err := ParseRecipe(a.Slug, []byte(a.RecipeText), scope)
	if err != nil {
		return tools.AllLocalSources()
	}
	m, err := ParseManifest(r.Permissions, r.Outputs, scope)
	if err != nil {
		return tools.AllLocalSources()
	}
	return m.readableRawSources(reg)
}

// stateRead is the summary of a state.get() or state.all() step whose value can
// hold text: rawReads reads the sources back, also in a resumed run, whose
// value comes from its log and not from the state as it is now. A Cut value is
// the start of the JSON, kept as a string.
type stateRead struct {
	Value      any       `json:"value"`
	RawSources *[]string `json:"raw_sources"`
	Cut        bool      `json:"cut,omitempty"`
}

// finishStateRead closes step with v, the JSON the script gets. The journal cuts
// v as any summary and only then wraps it (wrapStateRead), so a reader sees as
// much of it as of another step (ShownStepResult).
func finishStateRead(step *Step, v json.RawMessage, sources []string) {
	step.stateSources = &sources
	step.OK(v)
}

// wrapStateRead is the summary of a stateRead that gave value, the JSON as the
// journal cut it. The start of a string, an object or an array is never JSON.
func wrapStateRead(value string, sources *[]string) string {
	if !json.Valid([]byte(value)) {
		return marshalForStep(stateRead{Value: value, RawSources: sources, Cut: true})
	}
	return marshalForStep(stateRead{Value: json.RawMessage(value), RawSources: sources})
}

// ShownStepResult is the result of s as its reader sees it: of a stateRead the
// value alone. The app does the same (AutomationRunStep.shownResult).
func ShownStepResult(s db.AutomationRunStep) string {
	if s.Kind != StepKindState || s.Name == "set" {
		return s.ResultSummary
	}
	var read struct {
		Value      json.RawMessage `json:"value"`
		RawSources *[]string       `json:"raw_sources"`
		Cut        bool            `json:"cut"`
	}
	if json.Unmarshal([]byte(s.ResultSummary), &read) != nil || read.RawSources == nil {
		return s.ResultSummary
	}
	var text string
	if read.Cut && json.Unmarshal(read.Value, &text) == nil {
		return text
	}
	return string(read.Value)
}

// stateStepRawSources are the sources a state step gave the script. One that
// gave text and names none is from before they were kept (a run that waited
// through the update): any source counts.
func stateStepRawSources(s db.AutomationRunStep) []string {
	if s.Name == "set" || s.ResultSummary == "" || s.ResultSummary == "{}" || holdsNoText(json.RawMessage(s.ResultSummary)) {
		return nil
	}
	var read stateRead
	if json.Unmarshal([]byte(s.ResultSummary), &read) != nil || read.RawSources == nil {
		return tools.AllLocalSources()
	}
	return *read.RawSources
}
