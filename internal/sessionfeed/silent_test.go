package sessionfeed

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/harness"
)

const silentPhrase = "No response requested."

func silentLine(id, model, text string) string {
	return `{"type":"assistant","timestamp":"2026-10-12T12:00:05.000Z","uuid":"u-` + id + `","message":{"id":"` + id +
		`","model":"` + model + `","role":"assistant","content":[{"type":"text","text":"` + text + `"}]}}` + "\n"
}

const wakeLine = `{"type":"user","timestamp":"2026-10-12T12:00:04.000Z","uuid":"wake","message":{"role":"user","content":"<task-notification>\n<task-id>b1</task-id>\n<status>completed</status>\n<summary>Background build finished</summary>\n</task-notification>"}}` + "\n"

func agentTexts(entries []Entry) []string {
	var out []string
	for _, e := range entries {
		if e.Kind == KindAgent {
			out = append(out, e.Text)
		}
	}
	return out
}

// TestFeed02_SilentTurnGivesNoEntry: an answer the agent writes only to end a
// turn it had nothing to say in is no chat line, whoever wrote it (the CLI or
// the model), on a whole read and on one from a cursor. An answer that only
// contains the phrase, and the CLI's other own messages, stay.
func TestFeed02_SilentTurnGivesNoEntry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	head := silentLine("m1", "example", "build started") + wakeLine
	quoting := "The log says: " + silentPhrase
	body := head +
		silentLine("m2", "<synthetic>", silentPhrase) +
		silentLine("m3", "example", silentPhrase+`\n`) +
		silentLine("m4", "<synthetic>", "API Error: overloaded") +
		silentLine("m5", "example", quoting)
	convs := []Conversation{{AgentSessionID: "s", Path: path}}

	require.NoError(t, os.WriteFile(path, []byte(head), 0o600))
	first, err := Build(convs, nil, nil)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
	whole, err := Build(convs, nil, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"build started", "API Error: overloaded", quoting}, agentTexts(whole.Entries))
	assert.Equal(t, int64(len(body)), whole.Cursor.Offset)
	assert.Equal(t, KindEvent, whole.Entries[1].Kind, "the wake-up itself stays")

	rest, err := Build(convs, &first.Cursor, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"API Error: overloaded", quoting}, agentTexts(rest.Entries))
	assert.Equal(t, whole.Cursor, rest.Cursor)
}

// TestFeed02_SilentTurnOfASubagent: the same in a subagent's own feed.
func TestFeed02_SilentTurnOfASubagent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "s.jsonl")
	launch := `{"type":"assistant","timestamp":"2026-10-12T12:00:01.000Z","uuid":"l","message":{"id":"m0","role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"Agent","input":{"subagent_type":"Explore","description":"look","prompt":"look"}}]}}` + "\n"
	require.NoError(t, os.WriteFile(path, []byte(launch), 0o600))
	subs := filepath.Join(dir, "s", "subagents")
	require.NoError(t, os.MkdirAll(subs, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(subs, "agent-a1.meta.json"), []byte(`{"agentType":"Explore","description":"look","toolUseId":"toolu_1"}`), 0o600))
	side := strings.ReplaceAll(silentLine("m1", "example", "found it")+silentLine("m2", "example", silentPhrase), `{"type":"assistant"`, `{"isSidechain":true,"agentId":"a1","type":"assistant"`)
	require.NoError(t, os.WriteFile(filepath.Join(subs, "agent-a1.jsonl"), []byte(side), 0o600))

	res, _, err := FindSubagent([]Conversation{{AgentSessionID: "s", Path: path}}, "toolu_1")
	require.NoError(t, err)
	assert.Equal(t, []string{"found it"}, agentTexts(res.Entries))
}

type fakeSilent struct{ fakePulled }

func (fakeSilent) SilentReplies() []string { return []string{"(nothing to add)"} }

// TestSilentTurnOfAPulledFeed: the rule is the feed's, the phrase the
// module's: a module that names none loses blank answers only, and the
// module's own result is left as it was.
func TestSilentTurnOfAPulledFeed(t *testing.T) {
	answer := func() *Result {
		return &Result{Entries: []Entry{
			{ID: "1", Kind: KindOwner, Text: "(nothing to add)"},
			{ID: "2", Kind: KindAgent, Text: "(nothing to add)"},
			{ID: "3", Kind: KindAgent, Text: " \n"},
			{ID: "4", Kind: KindAgent, Text: silentPhrase},
		}}
	}
	own := answer()
	fake := fakePulled{sub: answer(), afters: &[]*Cursor{},
		read: func(context.Context, Conversation) (*Result, error) { return own, nil }}
	c := Conversation{AgentSessionID: "s", Path: "x", Harness: fakePulledID}

	for name, tc := range map[string]struct {
		module harness.Harness
		want   []string
	}{
		"names a phrase": {fakeSilent{fake}, []string{silentPhrase}},
		"names none":     {fake, []string{"(nothing to add)", silentPhrase}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Cleanup(harness.RegisterTemporary(tc.module))
			res, err := readConversation(context.Background(), c, nil)
			require.NoError(t, err)
			assert.Equal(t, tc.want, agentTexts(res.Entries))
			assert.Equal(t, KindOwner, res.Entries[0].Kind, "an owner line is never silent")
			assert.Equal(t, answer(), own)

			sub, _, err := FindSubagent([]Conversation{c}, "any")
			require.NoError(t, err)
			assert.Equal(t, tc.want, agentTexts(sub.Entries))
		})
	}
}
