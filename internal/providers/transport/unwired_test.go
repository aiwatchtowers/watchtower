package transport

import (
	"context"
	"errors"
	"sync"
	"testing"

	"watchtower/internal/config"
	"watchtower/internal/harness"
	"watchtower/internal/providers"
	"watchtower/internal/providers/caps"
)

// unwiredLLM is a registered LLM harness module no transport builds.
type unwiredLLM struct{}

func (unwiredLLM) ID() harness.ID                          { return "unwired-llm" }
func (unwiredLLM) Info() harness.Info                      { return harness.Info{Label: "Unwired", DisplayName: "Unwired"} }
func (unwiredLLM) Setup() harness.Setup                    { return nil }
func (unwiredLLM) ClassifyFailure(error) providers.Failure { return providers.Failure{} }
func (unwiredLLM) Caps() harness.Caps {
	return harness.Caps{LLM: caps.Capabilities{Tools: caps.ToolsNone, Quota: true}, Quota: true}
}

var registerUnwired sync.Once

// TestHARNESS02_TransportRefusesUnwiredModule: an id the config accepts —
// a registered LLM harness module — that no transport builds is refused
// with ErrUnwired, never run on the default provider. An id nothing knows
// keeps resolving to the default row (TestFor_UnknownIsDefault).
func TestHARNESS02_TransportRefusesUnwiredModule(t *testing.T) {
	registerUnwired.Do(func() { harness.Register(unwiredLLM{}) })
	const id = "unwired-llm"
	if !config.KnownAIProvider(id) {
		t.Fatal("the registered module is not a known AI provider; the test proves nothing")
	}
	if !Unwired(id) || Unwired("claude") || Unwired("") || Unwired("no-such-provider") {
		t.Fatal("Unwired")
	}

	tr := For(id)
	if tr.ID != id {
		t.Fatalf("For(%s).ID = %q, want the id itself, never the default", id, tr.ID)
	}
	_, _, _, err := tr.NewGenerator(Options{Config: &config.Config{}}).Generate(context.Background(), "s", "u", "")
	if !errors.Is(err, ErrUnwired) {
		t.Fatalf("Generate err = %v, want ErrUnwired", err)
	}
	q := tr.NewQuerier(Options{Config: &config.Config{}})
	if _, _, err := q.QuerySync(context.Background(), "s", "u", ""); !errors.Is(err, ErrUnwired) {
		t.Fatalf("QuerySync err = %v, want ErrUnwired", err)
	}
	chunks, errs, _ := q.Query(context.Background(), "s", "u", "")
	for range chunks {
		t.Fatal("a refused query streamed a chunk")
	}
	if err := <-errs; !errors.Is(err, ErrUnwired) {
		t.Fatalf("Query err = %v, want ErrUnwired", err)
	}
}
