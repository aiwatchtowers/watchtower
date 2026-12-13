package nomodule

import (
	"context"
	"errors"
	"strings"
	"testing"

	"watchtower/internal/agentkind"
	"watchtower/internal/agentlog"
	"watchtower/internal/harness"
	"watchtower/internal/sessionagent"
	"watchtower/internal/sessionfeed"
	"watchtower/internal/slacklive"
)

func TestNoModule_CodexIsNotRegistered(t *testing.T) {
	if _, err := harness.Lookup(harness.ID(agentkind.Codex)); err == nil {
		t.Fatal("this test binary must not register the codex module")
	}
}

func TestNoModule_SessionAgentCheckNamesTheMissingModule(t *testing.T) {
	err := sessionagent.Check()
	if err == nil || !strings.Contains(err.Error(), "internal/harness/all") {
		t.Fatalf("Check() = %v, want an error naming internal/harness/all", err)
	}
	if _, ok := sessionagent.For(agentkind.Codex); ok {
		t.Fatal("For(codex) found an adapter without the module")
	}
}

func TestNoModule_FeedReadsFailClosed(t *testing.T) {
	if _, err := sessionfeed.ParseCodex(strings.NewReader("{}\n"), 0, "c"); !errors.Is(err, sessionfeed.ErrNoCodexModule) {
		t.Fatalf("ParseCodex err = %v, want ErrNoCodexModule", err)
	}
	if p, ok := sessionfeed.LocateCodex(t.TempDir(), "00000000-0000-0000-0000-000000000000", ""); ok || p != "" {
		t.Fatalf("LocateCodex = %q, %v; want none", p, ok)
	}
}

func TestNoModule_AnalyticsImportFailsClosed(t *testing.T) {
	if _, err := agentlog.ParseCodex(strings.NewReader("{}\n"), 0, agentlog.ParseOptions{}); !errors.Is(err, agentlog.ErrNoCodexModule) {
		t.Fatalf("ParseCodex err = %v, want ErrNoCodexModule", err)
	}
}

func TestNoModule_SlackLiveProbeIsUnavailable(t *testing.T) {
	res := slacklive.ProbeCodex(context.Background(), "/nonexistent/codex", nil)
	if res.Status != slacklive.StatusUnavailable || res.ErrorClass != "module_missing" {
		t.Fatalf("ProbeCodex = %+v, want unavailable/module_missing", res)
	}
}
