package nomodule

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"

	"watchtower/internal/agentkind"
	"watchtower/internal/agentlog"
	"watchtower/internal/config"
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

func TestNoModule_CompressedRolloutFailsClosed(t *testing.T) {
	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = enc.Close() }()
	path := filepath.Join(t.TempDir(), "rollout-x.jsonl")
	if err := os.WriteFile(path, enc.EncodeAll([]byte("{}\n"), nil), 0o600); err != nil {
		t.Fatal(err)
	}
	c := sessionfeed.Conversation{AgentSessionID: "A", Path: path, Harness: harness.ID(agentkind.Codex)}
	if _, err := sessionfeed.Build([]sessionfeed.Conversation{c}, nil, nil); !errors.Is(err, sessionfeed.ErrNoCodexModule) {
		t.Fatalf("Build err = %v, want ErrNoCodexModule (not a silent <zstd> unknown)", err)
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

// HARNESS-02 for the copilot id: without its module the id is unknown —
// Lookup and Resolve refuse it, never falling back to another harness.
func TestNoModule_CopilotIsNotRegistered(t *testing.T) {
	const id harness.ID = "copilot"
	if _, err := harness.Lookup(id); !errors.Is(err, harness.ErrUnknown) {
		t.Fatalf("Lookup(copilot) err = %v, want ErrUnknown", err)
	}
	h, err := harness.Resolve(id, nil)
	if !errors.Is(err, harness.ErrUnknown) || h != nil {
		t.Fatalf("Resolve(copilot) = %v, %v; want nil, ErrUnknown", h, err)
	}
	// A config whose default agent is copilot does not fall back either.
	cfg := &config.Config{}
	cfg.Workbench.DefaultAgent = string(id)
	if h, err := harness.Resolve("", cfg); !errors.Is(err, harness.ErrUnknown) || h != nil {
		t.Fatalf("Resolve(\"\", default copilot) = %v, %v; want nil, ErrUnknown", h, err)
	}
}
