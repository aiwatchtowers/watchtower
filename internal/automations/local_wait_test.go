package automations_test

import (
	"testing"

	"watchtower/internal/automations/automationstest"
	"watchtower/internal/digest"
	"watchtower/internal/llmusage"
	"watchtower/internal/localonly"
)

// A call that a local model never got costs nothing, and the run can go on.
func TestLLM_PromptThatWasNotSentIsNotCharged(t *testing.T) {
	const script = `try { llm("first") } catch (e) {}; return llm("second")`
	for name, err := range map[string]error{
		"waiting":  &localonly.Waiting{Reason: localonly.OnBattery},
		"too long": &localonly.ItemError{Kind: localonly.TooLong},
	} {
		t.Run(name, func(t *testing.T) {
			gen := &automationstest.FakeGenerator{Replies: []string{"ok"}, Errors: []error{err},
				Usage: []digest.Usage{{}, {Tokens: llmusage.Tokens{Input: 10, Output: 5}}}}
			r := mustReturn(t, script, sdkCase{perms: []string{"llm:light"}, gen: gen}, "ok")
			if tot := r.env.Journal.Totals(); tot.InputTokens+tot.OutputTokens != 15 {
				t.Fatalf("debited %d tokens; want the second call's 15", tot.InputTokens+tot.OutputTokens)
			}
		})
	}
}
