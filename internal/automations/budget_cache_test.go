package automations_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"watchtower/internal/automations"
	"watchtower/internal/automations/automationstest"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/harness/claude"
	"watchtower/internal/harness/codex"
	"watchtower/internal/llmusage"
	"watchtower/internal/providerrouting"
)

// llm() debits the same quantity for the same work on claude and codex, with
// provider routing off or on: fresh (uncached) input plus output. The leaves
// are the real generators over fake CLIs: claude reports input_tokens without
// its cache reads and writes, codex's input_tokens includes
// cached_input_tokens. The leaf ledger keeps the full split either way.
func TestLLMBudgetDebitsUncachedInputOnEveryProvider(t *testing.T) {
	const (
		claudeOut = `{"type":"result","subtype":"success","result":"done","usage":{"input_tokens":100,"cache_read_input_tokens":900,"cache_creation_input_tokens":200,"output_tokens":50}}`
		codexOut  = `{"type":"item.completed","item":{"type":"agent_message","text":"done"}}` + "\n" +
			`{"type":"turn.completed","usage":{"input_tokens":1000,"cached_input_tokens":900,"output_tokens":50}}`
	)
	for _, tc := range []struct {
		name     string
		provider string
		routed   bool
	}{
		{"claude/direct", "claude", false},
		{"codex/direct", "codex", false},
		{"claude/routed", "claude", true},
		{"codex/routed", "codex", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			sink := &collectingSink{}
			llmusage.SetSink(sink)
			t.Cleanup(func() { llmusage.SetSink(nil) })
			leaves := map[string]digest.Generator{
				"claude": claude.NewGenerator("haiku", "opus", fakeCLI(t, claudeOut)),
				"codex":  codex.NewCodexGenerator("gpt-light", "gpt-strong", fakeCLI(t, codexOut)),
			}
			gen := leaves[tc.provider]
			if tc.routed {
				cfg := &config.Config{}
				cfg.AI.Provider = tc.provider
				reserve := "codex"
				if tc.provider == "codex" {
					reserve = "claude"
				}
				cfg.AI.Fallback = config.AIFallbackConfig{Enabled: true, Provider: reserve}
				gen = providerrouting.WrapGenerator(cfg, gen, func(p string) digest.Generator { return leaves[p] },
					providerrouting.GeneratorOptions{Router: &providerrouting.Router{Allowed: func(string) error { return nil }}})
			}
			f := newExFixture(t, exOpts{gen: gen})
			a := f.seedText(t, "cache-budget", exRecipeText(`return llm("task")`, ""), false)
			id := f.enqueue(t, a, db.TriggerManual)
			f.step(t, 1)
			run := f.wantRun(t, id, db.RunSucceeded, "")
			require.Equal(t, int64(100), run.InputTokens, "fresh input only")
			require.Equal(t, int64(50), run.OutputTokens)
			require.False(t, run.TokensEstimated)

			calls := sink.snapshot()
			require.Len(t, calls, 1)
			require.Equal(t, tc.provider, calls[0].Provider)
			require.Equal(t, int64(100), calls[0].Input, "the ledger's fresh input")
			require.Equal(t, int64(900), calls[0].CacheRead, "the ledger keeps the cache reads")
		})
	}
}

// fakeCLI is a CLI that drains stdin and prints out, whatever its arguments.
func fakeCLI(t *testing.T, out string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fake-cli")
	script := "#!/bin/sh\ncat >/dev/null\ncat <<'__OUT__'\n" + out + "\n__OUT__\n"
	require.NoError(t, os.WriteFile(path, []byte(script), 0o700))
	return path
}

// ModelAttemptUsage debits fresh input plus output; a leaf that reported only
// cached input is authoritative (zero input, not estimated), and only a leaf
// that reported nothing at all and is estimated gets an estimate. Aggregate
// usage (no leaf calls) with no input or output tokens is an estimate.
func TestModelAttemptUsageDebitsFreshInput(t *testing.T) {
	a := providerrouting.Attempt{InputBytes: 400}
	for _, tc := range []struct {
		name          string
		o             providerrouting.Outcome
		wantIn        int64
		wantOut       int64
		wantEstimated bool
	}{
		{"claude leaf", providerrouting.Outcome{Calls: []llmusage.Call{{Tokens: llmusage.Tokens{Input: 100, CacheRead: 900, CacheWrite5m: 200, Output: 50}}}}, 100, 50, false},
		{"codex leaf", providerrouting.Outcome{Calls: []llmusage.Call{{Tokens: llmusage.Tokens{Input: 100, CacheRead: 900, Output: 50}}}}, 100, 50, false},
		{"cache only leaf", providerrouting.Outcome{Calls: []llmusage.Call{{Tokens: llmusage.Tokens{CacheRead: 900}}}}, 0, 0, false},
		{"estimated cache only leaf", providerrouting.Outcome{Calls: []llmusage.Call{{Tokens: llmusage.Tokens{CacheRead: 900, Estimated: true}}}}, 0, 0, true},
		{"estimated empty leaf", providerrouting.Outcome{Calls: []llmusage.Call{{Tokens: llmusage.Tokens{Estimated: true}}}}, 100, 0, true},
		{"aggregate none", providerrouting.Outcome{Result: providerrouting.Result{Usage: &digest.Usage{Tokens: llmusage.Tokens{CacheRead: 900}}}}, 100, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := automations.ModelAttemptUsage(a, tc.o)
			require.Equal(t, tc.wantIn, u.InputTokens)
			require.Equal(t, tc.wantOut, u.OutputTokens)
			require.Equal(t, tc.wantEstimated, u.Estimated)
		})
	}
}

// AUTO-08 (ask #488): a run's budget debits fresh input plus output on every
// provider, on the direct path (the generator's usage block) and the routed
// one (the leaf ledger's calls); cache reads and writes are never debited.
// The shapes are each leaf's: claude splits its cache reads and writes off
// the fresh input, codex its cache reads, runtime B (Ollama) has no cache
// split and fills Input whole.
func TestAuto08_DebitIsFreshPlusOutputOnEveryProvider(t *testing.T) {
	for _, tc := range []struct {
		provider string
		tokens   llmusage.Tokens
	}{
		{"claude", llmusage.Tokens{Input: 100, CacheRead: 900, CacheWrite5m: 150, CacheWrite1h: 50, Output: 50}},
		{"codex", llmusage.Tokens{Input: 100, CacheRead: 900, Output: 50}},
		{"ollama", llmusage.Tokens{Input: 100, Output: 50}},
	} {
		t.Run(tc.provider+"/routed", func(t *testing.T) {
			call := llmusage.Call{Provider: tc.provider, Tokens: tc.tokens}
			u := automations.ModelAttemptUsage(providerrouting.Attempt{InputBytes: 4000}, providerrouting.Outcome{Calls: []llmusage.Call{call}})
			require.Equal(t, int64(100), u.InputTokens, "fresh input only")
			require.Equal(t, int64(50), u.OutputTokens)
			require.False(t, u.Estimated)
		})
		t.Run(tc.provider+"/direct", func(t *testing.T) {
			gen := &automationstest.FakeGenerator{Replies: []string{"done"}, Usage: []digest.Usage{{Model: "m", Tokens: tc.tokens}}}
			f := newExFixture(t, exOpts{gen: gen})
			a := f.seedText(t, "debit-"+tc.provider, exRecipeText(`return llm("task")`, ""), false)
			id := f.enqueue(t, a, db.TriggerManual)
			f.step(t, 1)
			run := f.wantRun(t, id, db.RunSucceeded, "")
			require.Equal(t, int64(100), run.InputTokens, "fresh input only")
			require.Equal(t, int64(50), run.OutputTokens)
			require.False(t, run.TokensEstimated)
		})
	}
}
