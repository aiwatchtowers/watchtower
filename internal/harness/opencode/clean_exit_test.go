package opencode

import (
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/harness/acpkit"
	"watchtower/internal/providers"
)

// An agent that exits with status 0 before it answers never finished its
// answer: broken output, not a crash. It leaves one failed row.
func TestOpenCodeLLMCleanExitWithoutAnswerIsInvalidOutput(t *testing.T) {
	f := installLLM(t, []string{"/bin/sh", "-c", cleanExitAgent()}, nil)
	calls := ledger(t)
	_, _, _, err := f.generator("", "").Generate(t.Context(), "", "hi", "")
	assert.Equal(t, providers.InvalidOutput, failureOf(t, err).Category)
	require.NotErrorIs(t, err, ErrTransportCrashed)
	got := calls()
	require.Len(t, got, 1)
	assert.False(t, got[0].OK)
}

func TestOpenCodeOtherExitsStayCrashes(t *testing.T) {
	for _, status := range []string{"exit status 3", "signal: killed"} {
		err := typeFailure(exited(status))
		assert.Equal(t, providers.Transport, failureOf(t, err).Category, status)
		require.ErrorIs(t, err, ErrTransportCrashed, status)
	}
	assert.Equal(t, providers.InvalidOutput, failureOf(t, typeFailure(exited("exit status 0"))).Category)
}

// exited is how acpkit tells of an agent that ended with status.
type exited string

func (e exited) Error() string      { return "acp agent exited (" + string(e) + ")" }
func (exited) Is(target error) bool { return target == acpkit.ErrCrashed }

// cleanExitAgent answers up to the prompt, shows a text and exits.
func cleanExitAgent() string {
	const text = `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses_1","update":` +
		`{"sessionUpdate":"agent_message_chunk","messageId":"m1","content":{"type":"text","text":"Hello"}}}}`
	script := ""
	for id, answer := range []string{helloAnswer, newSession(paidModel), text} {
		script += "read -r _; echo '" + strings.ReplaceAll(answer, "%ID%", strconv.Itoa(id+1)) + "'\n"
	}
	return script + "exit 0"
}
