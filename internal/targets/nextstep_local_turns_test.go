package targets

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// TestBuildNextStepPrompt_LocalTurnsStayOut: while a source is kept on this Mac
// the prompt has no turn the local model answered.
func TestBuildNextStepPrompt_LocalTurnsStayOut(t *testing.T) {
	p, d := makeTestPipeline(t, &mockGenerator{})
	id, err := d.CreateTarget(db.Target{Text: "Ship the v2 API", Status: "in_progress", Ownership: "mine",
		Priority: "high", SourceType: "manual", PeriodStart: "2026-07-01"})
	require.NoError(t, err)
	seedTargetChat(t, d, id, [][2]string{
		{"user", "cloud question"}, {"assistant", "cloud answer"},
		{"user", "local question"}, {"assistant", "local answer"},
	})
	_, err = d.Exec(`UPDATE chat_messages SET provider = CASE text WHEN 'local answer' THEN 'ollama' ELSE 'claude' END
		WHERE role = 'assistant'`)
	require.NoError(t, err)
	target, err := d.GetTargetByID(int(id))
	require.NoError(t, err)

	t.Cleanup(func() { db.LeaveOutLocalTurns = nil })
	for _, ticked := range []bool{true, false} {
		db.LeaveOutLocalTurns = func() bool { return ticked }
		prompt := p.buildNextStepPrompt(target)
		assert.Contains(t, prompt, "cloud question")
		assert.Contains(t, prompt, "cloud answer")
		for _, text := range []string{"local question", "local answer"} {
			if ticked {
				assert.NotContains(t, prompt, text)
			} else {
				assert.Contains(t, prompt, text)
			}
		}
	}
}
