package providerrouting

import (
	"context"
	"errors"
	"slices"
	"testing"

	"watchtower/internal/providers"
	"watchtower/internal/providers/caps"
)

// withThirdLLM installs a registry view with one more LLM module, "third",
// that has a subscription quota (the harness registry installs the real
// view; this package's tests have none).
func withThirdLLM(t *testing.T) {
	t.Helper()
	row := caps.Capabilities{Tools: caps.ToolsNone, Quota: true}
	caps.SetRegistryView(caps.RegistryView{
		IDs: func() []string { return []string{"claude", "codex", "third"} },
		Row: func(id string) (caps.Capabilities, bool) {
			if id == "third" {
				return row, true
			}
			return caps.For(id)
		},
	})
	t.Cleanup(func() { caps.SetRegistryView(caps.RegistryView{}) })
}

// runQuotaThenOK runs req with the preferred provider out of quota and every
// other attempt succeeding; it returns the providers tried and the outcome.
func runQuotaThenOK(req Request) ([]string, Result, error) {
	r := Router{Allowed: func(string) error { return nil }}
	var tried []string
	res, err := r.Run(context.Background(), req, func(_ context.Context, a Attempt) (Result, error) {
		tried = append(tried, a.Provider)
		if a.Provider == req.Preferred {
			return Result{}, quota(a.Provider)
		}
		return Result{Text: "from " + a.Provider}, nil
	})
	return tried, res, err
}

// A custom ai.fallback.peers drives the router: a quota failure on claude
// falls over to the listed "third"; without the list the same pair is
// refused before any attempt, naming the default pair.
func TestRouterCustomPeersDriveTheReserve(t *testing.T) {
	withThirdLLM(t)
	req := request()
	req.Reserve = "third"
	req.Capable = func(string, providers.InvocationProfile) bool { return true }

	req.Peers = []string{"claude", "third"}
	tried, res, err := runQuotaThenOK(req)
	if err != nil || !slices.Equal(tried, []string{"claude", "third"}) || res.Text != "from third" {
		t.Fatalf("custom list: tried %v, result %q, err %v", tried, res.Text, err)
	}

	req.Peers = nil
	tried, _, err = runQuotaThenOK(req)
	if err == nil || err.Error() != "fallback requires a Claude/Codex pair" || len(tried) != 0 {
		t.Fatalf("default list: tried %v, err %v; want a refusal before any attempt", tried, err)
	}
}

// A pair the custom list does not hold never stops AI: the preferred
// provider runs alone, fallback off (diagnostics report the pair as
// "reserve invalid"). Select and Check agree.
func TestRouterCustomPeersInvalidPairRunsPreferredAlone(t *testing.T) {
	withThirdLLM(t)
	req := request()
	req.Capable = func(string, providers.InvocationProfile) bool { return true }
	req.Peers = []string{"claude"} // `config set ai.fallback.peers claude` with codex still the reserve
	req.Reserve = "codex"

	var heard []string
	r := Router{Allowed: func(string) error { return nil }, Diagnostic: func(err error) { heard = append(heard, err.Error()) }}
	var tried []string
	res, err := r.Run(context.Background(), req, func(_ context.Context, a Attempt) (Result, error) {
		tried = append(tried, a.Provider)
		return Result{Text: "from " + a.Provider}, nil
	})
	if err != nil || !slices.Equal(tried, []string{"claude"}) || res.Text != "from claude" {
		t.Fatalf("healthy claude: tried %v, result %q, err %v", tried, res.Text, err)
	}
	if want := []string{"fallback off: claude/codex is not a pair under ai.fallback.peers"}; !slices.Equal(heard, want) {
		t.Fatalf("diagnostics %q; want %q once", heard, want)
	}

	tried, _, err = runQuotaThenOK(req)
	if !slices.Equal(tried, []string{"claude"}) || !isQuota(err) {
		t.Fatalf("claude out of quota: tried %v, err %v; want claude's quota error, no fallback", tried, err)
	}

	req.Peers = []string{"claude", "third"}
	if got, err := r.Select(context.Background(), req); err != nil || got != "claude" {
		t.Fatalf("Select = %q, %v; want claude", got, err)
	}
	if err := r.Check(context.Background(), req); err != nil {
		t.Fatalf("Check: %v", err)
	}
}

// isQuota reports a provider quota failure.
func isQuota(err error) bool {
	var f *providers.Failure
	return errors.As(err, &f) && f.Category == providers.Quota
}

// The default list — absent, empty or spelled out — routes exactly as before
// ai.fallback.peers: claude's quota falls over to codex.
func TestRouterDefaultPeersUnchanged(t *testing.T) {
	var want []string
	var wantText string
	var wantErr error
	for i, peers := range [][]string{nil, {}, {"claude", "codex"}} {
		req := request()
		req.Peers = peers
		tried, res, err := runQuotaThenOK(req)
		if i == 0 {
			want, wantText, wantErr = tried, res.Text, err
			if err != nil || !slices.Equal(tried, []string{"claude", "codex"}) {
				t.Fatalf("default list: tried %v, err %v", tried, err)
			}
			continue
		}
		if !slices.Equal(tried, want) || res.Text != wantText || !errors.Is(err, wantErr) {
			t.Fatalf("peers %v: tried %v %q %v, want %v %q %v", peers, tried, res.Text, err, want, wantText, wantErr)
		}
	}
}
