package automations

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"

	"watchtower/internal/aiconsent"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/harness/localserver"
	"watchtower/internal/localonly"
	"watchtower/internal/tools"
)

// primitiveModelCalls are the tags of the model calls each primitive makes with
// the script's text in the prompt. A new primitive needs its entry here; a tag
// with no raw source in digest's table has no local model, so the call is
// refused once the script read a ticked source. The list is kept by hand: a
// second model call added inside a primitive does not fail the test, but it is
// no leak, since the guard decides for the real call.
var primitiveModelCalls = map[string][]string{
	"brief.compose":     {"briefing.daily"},
	"plan.compose":      {"day_plan.generate"},
	"tracks.extract":    {"tracks.extract_batch"},
	"ideas.consolidate": {"ideas.consolidate"},
	"reaction.compose":  {"reactioncmd.command"},
	"track.scan":        {"customtrack.shortlist", "customtrack.run"},

	PrimitiveAttentionWaiting: nil,
	PrimitiveApprovalsList:    nil,
}

type tagGen struct{ calls int }

func (g *tagGen) Generate(context.Context, string, string, string) (string, *digest.Usage, string, error) {
	g.calls++
	return `{}`, &digest.Usage{}, "", nil
}

// guardedPrimitive is a primitive that makes its model calls through the guard
// before the cloud.
func guardedPrimitive(t *testing.T, ticked []string, tags []string) (fn PrimitiveFunc, cloud, local *tagGen) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	cfg := &config.Config{ActiveWorkspace: "acme"}
	if err := os.MkdirAll(cfg.WorkspaceDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg.AI.LocalOnly = config.LocalOnlyConfig{Enabled: true, Sources: ticked, Model: "local-model"}
	cloud, local = &tagGen{}, &tagGen{}
	ready := func(context.Context, string, string) (localserver.State, error) {
		return localserver.State{Reachable: true, Installed: true, OnThisMac: true, ContextTokens: 64_000}, nil
	}
	gen := localonly.Wrap(cfg, cloud, localonly.Deps{
		Settings:   func() (config.AIConfig, error) { return cfg.AI, nil },
		Schema:     func(string) *jsonschema.Schema { return &jsonschema.Schema{Type: "object"} },
		Consent:    func(context.Context) error { return nil },
		Allowed:    func() error { return nil },
		OnBattery:  func() (bool, error) { return false, nil },
		CheckLocal: ready, CheckOnThisMac: ready,
		NewLocal: func(string, string) digest.Generator { return local },
		Logf:     t.Logf,
	})
	return func(ctx context.Context, call PrimitiveCall) (PrimitiveResult, error) {
		for _, tag := range tags {
			if _, _, _, err := gen.Generate(digest.WithSource(ctx, tag), "", call.Prompt, ""); err != nil {
				return PrimitiveResult{}, err
			}
		}
		return PrimitiveResult{Status: primitiveDone}, nil
	}, cloud, local
}

// The script writes a primitive's prompt, so after it read a ticked source no
// primitive sends anything to the cloud: its calls run on this Mac, or it is
// refused. Without a read of the ticked source each call goes its usual way.
func TestPrimitives_NoCloudModelAfterARawRead(t *testing.T) {
	readers := map[string]string{config.LocalOnlySlack: "list_messages", config.LocalOnlyEmail: "list_emails", config.LocalOnlyMeetings: "get_transcript"}
	reg := tools.New(nil)
	for _, tool := range []*tools.Tool{tools.NewListMessages(), tools.NewListEmails(), tools.NewGetTranscript()} {
		if err := reg.Register(tool); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range sdkPrimitiveNames {
		tags, decided := primitiveModelCalls[name]
		if !decided || (len(tags) > 0) != PrimitiveUsesAI[name] {
			t.Errorf("%s: no entry in primitiveModelCalls says which model calls it makes", name)
			continue
		}
		if len(tags) == 0 {
			continue
		}
		cloudOnly := slices.ContainsFunc(tags, func(tag string) bool {
			row, ok := digest.LocalCallFor(tag)
			if !ok {
				t.Errorf("%s: %s has no row in digest's table", name, tag)
			}
			return len(row.Raw) == 0
		})
		for source, reader := range readers {
			fn, cloud, local := guardedPrimitive(t, []string{source}, tags)
			err := callAfterRead(t, name, reader, fn, reg)
			switch {
			case cloud.calls != 0:
				t.Errorf("%s after %s: %d calls went to the cloud", name, reader, cloud.calls)
			case cloudOnly && (err == nil || !strings.Contains(err.Error(), name+"(): ") || !strings.Contains(err.Error(), "with "+reader)):
				t.Errorf("%s after %s: err = %v; want a refusal that names both", name, reader, err)
			case !cloudOnly && (err != nil || local.calls != len(tags)):
				t.Errorf("%s after %s: %d local calls, %v; want %d", name, reader, local.calls, err, len(tags))
			}

			// Nothing ticked, or nothing read: as before.
			fn, cloud, _ = guardedPrimitive(t, nil, tags)
			if err := callAfterRead(t, name, reader, fn, reg); err != nil || cloud.calls != len(tags) {
				t.Errorf("%s, nothing ticked: %d cloud calls, %v; want %d", name, cloud.calls, err, len(tags))
			}
			fn, cloud, local = guardedPrimitive(t, []string{source}, tags)
			if err := callAfterRead(t, name, "", fn, reg); err != nil || cloud.calls+local.calls != len(tags) {
				t.Errorf("%s, nothing read: %d cloud and %d local calls, %v; want %d", name, cloud.calls, local.calls, err, len(tags))
			}
		}
	}
}

// callAfterRead calls primitive name in a run whose journal holds a read by the
// tool reader ("" = none).
func callAfterRead(t *testing.T, name, reader string, fn PrimitiveFunc, reg ToolRegistry) error {
	t.Helper()
	scope := Scope{Kind: ScopePersonal}
	if slices.Contains(BuiltinPrimitiveNames, name) {
		scope.BuiltinID = "morning-brief"
	}
	m, err := ParseManifest([]string{CapabilityForPrimitive(name)}, nil, scope)
	if err != nil {
		t.Fatal(err)
	}
	env := &Env{
		Ctx: aiconsent.WithAdmitted(context.Background(), "test"), Run: &db.AutomationRun{ID: 1, Trigger: db.TriggerSync},
		Automation: &db.Automation{ID: 1, Origin: db.OriginBuiltin, BuiltinID: "morning-brief"},
		Recipe:     &Recipe{Scope: scope}, Manifest: m, Journal: NewMemoryJournal(),
		Meter: NewMeter(Budget{Tokens: 50000, Minutes: 5}, RealClock{}),
	}
	if reader != "" {
		if _, err := env.Call(StepKindTool, reader, map[string]any{}, func(*Step) (any, error) { return nil, nil }); err != nil {
			t.Fatal(err)
		}
	}
	b := Backends{Registry: reg, Primitives: map[string]PrimitiveFunc{name: fn}}
	_, err = newBuiltinSDK(b).call(env, name, map[string]any{promptKeyOf(name): "P"}, nil)
	return err
}

func TestRecipeRawSources(t *testing.T) {
	d := db.OpenTestDB(t)
	reg := tools.New(nil)
	for _, tool := range []*tools.Tool{tools.NewListMessages(), tools.NewListEmails()} {
		if err := reg.Register(tool); err != nil {
			t.Fatal(err)
		}
	}
	recipe := func(permission string) string {
		return "---\nname: Watch\ntrigger: {sync: custom_tracks}\npermissions:\n  - track:scan\n" + permission +
			"---\nWatches.\n\n```js\ntrack.scan({ instruction: \"x\" });\n```\n"
	}
	for text, want := range map[string][]string{
		recipe(""):                       nil,
		recipe("  - tool:list_emails\n"): {config.LocalOnlyEmail},
		recipe("  - tool:gone\n"):        tools.AllLocalSources(),
		"not a recipe":                   tools.AllLocalSources(),
	} {
		got := RecipeRawSources(d, &db.Automation{Slug: "watch-1", Scope: string(ScopePersonal), RecipeText: text}, reg)
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(slices.Compact(got), want) {
			t.Errorf("%.90q: %v, want %v", text, got, want)
		}
	}
}

// The notes do not use up the owner's room in the state.
func TestCommitBuffer_NotesAreNotCounted(t *testing.T) {
	b := NewCommitBuffer(nil)
	// {"k":"…"} is 8 bytes and the text.
	if err := b.Set("k", strings.Repeat("x", MaxStateBytes-8), "slack", "email"); err != nil {
		t.Fatalf("a state of exactly the limit: %v", err)
	}
	stored := b.Commit().StateJSON
	if len(stored) <= MaxStateBytes {
		t.Fatalf("stored %d bytes; want the note beside a full state", len(stored))
	}
	next := NewCommitBuffer(stored)
	if sources, known := next.RawSources("k"); !known || !slices.Equal(sources, []string{"slack", "email"}) {
		t.Errorf("sources = %v, %v", sources, known)
	}
	if err := next.Set("n", 1); err == nil {
		t.Error("the owner's own keys still count")
	}
}

// The owner reads the value in a step, never the sources kept beside it: byte
// for byte what a step without them keeps, a cut value too.
func TestShownStepResult(t *testing.T) {
	for _, value := range []string{
		`"text"`, `"{\"cut\":\"a"`, `{"mail":"a \u003cb\u003e","n":1.50}`, `["a"]`, `null`,
		`"` + strings.Repeat("x", StepClipBytes-2) + `"`,
		`"` + strings.Repeat("x", StepClipBytes-1) + `"`,
		`"` + strings.Repeat(`\"`, StepClipBytes) + `"`,
		`{"k":"` + strings.Repeat("é", StepClipBytes) + `"}`,
	} {
		j := NewMemoryJournal()
		j.Begin(StepKindState, "get", nil).OK(json.RawMessage(value))
		step := j.Begin(StepKindState, "get", nil)
		step.holdFinish() // as Env.Call does: the step is closed twice
		finishStateRead(step, json.RawMessage(value), []string{"email"})
		step.releaseFinish(nil)
		plain, read := j.Steps()[0], j.Steps()[1]
		if got := ShownStepResult(read); got != plain.ResultSummary {
			t.Errorf("%.20q: shown as %d bytes, %.40q; want %d bytes", value, len(got), got, len(plain.ResultSummary))
		}
		if got := stepRawSources(read, nil); !slices.Equal(got, []string{"email"}) {
			t.Errorf("%.20q: sources %v", value, got)
		}
	}
	const looksLike = `{"value":"x","raw_sources":["email"]}`
	for _, s := range []db.AutomationRunStep{
		{Kind: StepKindTool, Name: "get", ResultSummary: looksLike},
		{Kind: StepKindState, Name: "set", ResultSummary: looksLike},
		{Kind: StepKindState, Name: "get", ResultSummary: `"1758000000.000100"`},
		{Kind: StepKindState, Name: "all", ResultSummary: `{"value":"before the update"}`},
		{Kind: StepKindState, Name: "get"},
	} {
		if got := ShownStepResult(s); got != s.ResultSummary {
			t.Errorf("%+v: shown as %q", s, got)
		}
	}
}

// A state step says what it gave, however long the value; one from before the
// update says nothing, and its text counts as any source's.
func TestStateStep_KeepsWhatItGave(t *testing.T) {
	summary := func(v any, sources ...string) string {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		j := NewMemoryJournal()
		finishStateRead(j.Begin(StepKindState, "get", nil), raw, append([]string{}, sources...))
		return j.Steps()[0].ResultSummary
	}
	email := []string{"email"}
	for name, tc := range map[string]struct {
		step, summary string
		want          []string
	}{
		"text":                         {"get", summary("text", "email"), email},
		"long text":                    {"get", summary(strings.Repeat("\"", 3*StepClipBytes), "email"), email},
		"long text of no source":       {"all", summary(map[string]any{"k": strings.Repeat("x", 3*StepClipBytes)}), nil},
		"undefined, or an error":       {"get", "", nil},
		"a cursor":                     {"get", `"1758000000.000100"`, nil},
		"nothing kept":                 {"all", "{}", nil},
		"text, before the update":      {"get", `"text"`, tools.AllLocalSources()},
		"an object, before it":         {"all", `{"mail":"text"}`, tools.AllLocalSources()},
		"cut text, before it":          {"get", `"text`, tools.AllLocalSources()},
		"set gives the script nothing": {"set", `"text"`, nil},
	} {
		got := stepRawSources(db.AutomationRunStep{Kind: StepKindState, Name: tc.step, ResultSummary: tc.summary}, nil)
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v; want %v", name, got, tc.want)
		}
	}
}
