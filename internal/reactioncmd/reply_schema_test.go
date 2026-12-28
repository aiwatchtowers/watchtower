package reactioncmd

import (
	"context"
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/replyschema/schematest"
	"watchtower/internal/tools"
)

// commandSamples is one full reply per tool and the keys it may leave out.
var commandSamples = map[string]struct {
	reply    string
	optional []string
}{
	"create_target": {`{"text":"Ship it","intent":"The release waits","priority":"high","reason":"Asked for"}`, []string{"intent", "priority"}},
	"create_track":  {`{"text":"The rollout","context":"It may slip","reason":"Asked for"}`, []string{"context"}},
	"create_idea":   {`{"title":"Canary","essence":"Roll out slowly","reason":"Worth keeping"}`, []string{"title"}},
	"remind_me":     {`{"remind_at":"2026-01-02T09:00:00+02:00","note":"Check it","reason":"Asked for"}`, []string{"note"}},
	"brief_context": {`{"summary":"The rollout started","reason":"Asked for"}`, nil},
	"create_jira_issue": {`{"project_key":"ENG","issue_type":"Task","summary":"Ship it","description":"Details","reason":"Asked for"}`,
		[]string{"description"}},
	"create_linear_issue": {`{"team":"ENG","account_id":1,"title":"Ship it","description":"Details","priority":"urgent","reason":"Asked for"}`,
		[]string{"account_id", "description", "priority"}},
}

func reactionTools() map[string]*tools.Tool {
	byName := map[string]*tools.Tool{}
	for _, tool := range commandTools() {
		byName[tool.Name] = tool
	}
	return byName
}

func TestCommandSchema_FullSamplePerTool(t *testing.T) {
	assert.ElementsMatch(t, slices.Collect(maps.Keys(commandSamples)), slices.Collect(maps.Keys(reactionTools())))
	for name, tool := range reactionTools() {
		t.Run(name, func(t *testing.T) {
			schematest.Full(t, CommandSchema(tool), commandSamples[name].reply, commandSamples[name].optional...)
		})
	}
}

// guideArg is one argument line of argGuide: its name and whether it is required.
var guideArg = regexp.MustCompile(`(?m)^- "(\w+)" \((required)?`)

// The schema offers exactly the arguments the prompt describes: a tool's own
// schema also holds fields a reaction may not set (parent_id, effect_key).
func TestCommandSchema_OffersWhatTheGuideDescribes(t *testing.T) {
	for name, tool := range reactionTools() {
		var offered, required []string
		for _, m := range guideArg.FindAllStringSubmatch(argGuide(name), -1) {
			offered = append(offered, m[1])
			if m[2] != "" {
				required = append(required, m[1])
			}
		}
		s := CommandSchema(tool)
		assert.ElementsMatch(t, offered, slices.Collect(maps.Keys(s.Properties)), name)
		assert.ElementsMatch(t, required, s.Required, name)
	}
}

// The reply reaches the registry's own checks and is proposed as written. The
// issue tools need a connected tracker; their samples are checked above.
func TestCommandSchema_SamplesAreProposed(t *testing.T) {
	database, err := db.Open(":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { _ = database.Close() })
	reg := tools.New(database)
	for name, tool := range reactionTools() {
		if isIssueTool(name) {
			continue
		}
		require.NoError(t, reg.Register(tool))
		receipt, err := reg.Propose(context.Background(), name, json.RawMessage(commandSamples[name].reply), tools.Binding{
			Surface: reactionSurface, ContextType: "reaction", ContextID: "1:C1@1700000000.000100",
		})
		require.NoError(t, err, name)
		row, err := database.GetAgentAction(receipt.ActionID)
		require.NoError(t, err)
		assert.JSONEq(t, commandSamples[name].reply, row.ArgsJSON, name)
	}
}

func TestCommandSchema_RefusesOtherFieldsAndValues(t *testing.T) {
	byName := reactionTools()
	target := CommandSchema(byName["create_target"])
	schematest.Refuses(t, target, `{"text":"Ship it","reason":"Asked for","parent_id":3}`)
	schematest.Refuses(t, target, `{"text":"Ship it","reason":"Asked for","priority":"urgent"}`)
	schematest.Refuses(t, CommandSchema(byName["create_jira_issue"]),
		`{"project_key":"ENG","issue_type":"Task","summary":"Ship it","reason":"Asked for","effect_key":"x"}`)
	schematest.Refuses(t, CommandSchema(byName["create_linear_issue"]),
		`{"team":"ENG","title":"Ship it","reason":"Asked for","priority":"none"}`)
}

// A tool with no guide of its own gets its whole input schema, and the tool's
// schema is left as it was.
func TestCommandSchema_UnlistedToolAndNoSideEffect(t *testing.T) {
	other := tools.NewDismissTracks()
	got, err := json.Marshal(CommandSchema(other))
	require.NoError(t, err)
	want, err := json.Marshal(other.InputSchema)
	require.NoError(t, err)
	assert.JSONEq(t, string(want), string(got))

	target := tools.NewCreateTarget()
	before, err := json.Marshal(target.InputSchema)
	require.NoError(t, err)
	CommandSchema(target)
	after, err := json.Marshal(target.InputSchema)
	require.NoError(t, err)
	assert.Equal(t, string(before), string(after))
}

func TestReplySchemas_CommandTakesAnyReactionTool(t *testing.T) {
	s := ReplySchemas()["reactioncmd.command"]
	assert.Equal(t, "object", s.Type)
	for _, sample := range commandSamples {
		schematest.Accepts(t, s, sample.reply)
	}
	schematest.Refuses(t, s, `{}`)
	schematest.Refuses(t, s, `{"text":"Ship it"}`)
	schematest.Refuses(t, s, `{"channel":"C1","text":"Hello","reason":"Asked for"}`)
}
