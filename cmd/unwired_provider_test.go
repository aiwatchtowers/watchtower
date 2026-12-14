package cmd

import (
	"context"
	"errors"
	"testing"

	"watchtower/internal/automations"
	"watchtower/internal/config"
	"watchtower/internal/harness/harnesstest"
	"watchtower/internal/providers/transport"
)

// A provider the config accepts — a registered LLM harness module — that
// this build has no transport for is refused by every dispatch branch,
// never run on Claude (providers.ByID's fallback) or in the in-process
// loop. HARNESS-02.
func TestHARNESS02_UnwiredProviderRefusedByEveryDispatch(t *testing.T) {
	id := harnesstest.RegisterUnwiredLLM(t)
	if !config.KnownAIProvider(id) {
		t.Fatal("the fake is no known provider; the test proves nothing")
	}
	cfg := &config.Config{}
	cfg.AI.Provider = id
	ctx := context.Background()
	check := func(what string, err error) {
		t.Helper()
		if !errors.Is(err, transport.ErrUnwired) {
			t.Errorf("%s: err = %v, want transport.ErrUnwired", what, err)
		}
	}

	_, err := wiringFor(id).newChatBackend(sessionWiring{cfg: cfg})
	check("newChatBackend", err)
	_, cleanup, err := wiringFor(id).newAgentClient(agentClientWiring{cfg: cfg})
	cleanup()
	check("newAgentClient", err)
	_, err = newSessionBackend(sessionWiring{cfg: cfg})
	check("newSessionBackend", err)
	_, err = buildSessionActual(ctx, nil, cfg, nil, "", nil, "", nil, 0, nil, nil, id, "")
	check("buildSessionActual", err)

	runner := newAutomationAgentRunner(cfg, "", "", nil)
	if runner.Name() != id {
		t.Errorf("automation runner %q, want the refusing runner for %s", runner.Name(), id)
	}
	_, err = runner.Run(ctx, automations.AgentRequest{})
	check("automation agent runner", err)

	_, err = specReviewReadFolder(ctx, cfg, "", t.TempDir(), "system", "user")
	check("spec review", err)

	_, cleanup, err = newQueryClient(cfg, "", transport.Options{})
	cleanup()
	check("newQueryClient", err)

	_, _, _, err = buildGenerator(cfg).Generate(ctx, "s", "u", "")
	check("buildGenerator", err)
}
