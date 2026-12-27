package ollama

import (
	"context"
	"errors"
	"fmt"
	"net"
	"reflect"
	"testing"

	"watchtower/internal/harness"
	"watchtower/internal/providers"
	"watchtower/internal/providers/caps"
)

// The module registers itself at init: Lookup finds it, it plays the LLM
// facet and no session facet, and its rows are today's provider rows (D7:
// no visible change).
func TestModule_RegisteredWithTodaysRows(t *testing.T) {
	h, err := harness.Lookup("ollama")
	if err != nil {
		t.Fatalf("Lookup(ollama): %v", err)
	}
	if _, ok := harness.As[harness.LLM](h); !ok {
		t.Fatal("the ollama module does not implement the LLM facet")
	}
	if _, ok := harness.As[harness.SessionAgent](h); ok {
		t.Fatal("the ollama module implements SessionAgent; it has no workbench session")
	}
	// Today's row, written out: Caps() reads caps.For, so comparing the two
	// alone would pin nothing.
	want := caps.Capabilities{Tools: caps.ToolsWithConnections, ToolEvents: true, TextStream: "token", Usage: "totals",
		ReadFolder: caps.ReadFolderNone, TurnCap: "native", Interrupt: "kill_turn", Connect: caps.ConnectNone, LocalServer: true}
	if row, _ := caps.For("ollama"); row != want {
		t.Fatalf("caps.For(ollama) = %+v, want today's row %+v", row, want)
	}
	if got := h.Caps(); !reflect.DeepEqual(got, harness.Caps{LLM: want, Unsupported: unsupported}) {
		t.Fatalf("Caps() = %+v, want only the transport row %+v", got, want)
	}
	if got := providers.ByID("ollama").Caps; got != want {
		t.Fatalf("providers.ByID(ollama).Caps = %+v under the registry view, want %+v", got, want)
	}
	p := providers.ByID("ollama")
	if info := h.Info(); info.DisplayName != p.DisplayName || info.ProductName != p.ReportName {
		t.Fatalf("Info() = %+v, want DisplayName %q and ProductName %q", info, p.DisplayName, p.ReportName)
	}
	if path, bare := h.Setup().Binary(harness.Env{}); path != "" || bare != "" {
		t.Fatalf("Setup().Binary = %q, %q; an HTTP server has no CLI", path, bare)
	}
	if argv := h.Setup().LoginArgv(); argv != nil {
		t.Fatalf("Setup().LoginArgv = %v, want nil (no sign-in)", argv)
	}
	if st := h.Setup().AuthStatus(context.Background(), harness.Env{}); st != harness.AuthUnknown {
		t.Fatalf("Setup().AuthStatus = %q, want unknown (nothing to sign in to)", st)
	}
}

// ClassifyFailure keeps a typed failure the client raised, and types an
// untyped one the way the client's own request path does
// (providers.OllamaRequestFailure). A nil error is the zero Failure.
func TestModule_ClassifyFailure(t *testing.T) {
	llm, _ := harness.As[harness.LLM](New())
	typed := providers.OllamaFailure(429, "slow down", errors.New("ollama returned 429"))
	cases := []struct {
		name string
		err  error
		want providers.ErrorCategory
	}{
		{"typed status", typed, providers.RateLimit},
		{"typed, wrapped", fmt.Errorf("turn: %w", typed), providers.RateLimit},
		{"cancelled", context.Canceled, providers.Cancelled},
		{"deadline", context.DeadlineExceeded, providers.Timeout},
		{"network", &net.OpError{Op: "dial", Err: errors.New("refused")}, providers.Transport},
		{"plain", errors.New("something odd"), providers.Unknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := llm.ClassifyFailure(tc.err)
			if f.Provider != "ollama" || f.Category != tc.want || f.Cause == nil {
				t.Fatalf("ClassifyFailure = %+v, want provider ollama, category %q and the cause kept", f, tc.want)
			}
		})
	}
	if f := llm.ClassifyFailure(nil); f.Provider != "" || f.Category != "" || f.Cause != nil {
		t.Fatalf("ClassifyFailure(nil) = %+v, want the zero Failure", f)
	}
}
