package nomodule

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"watchtower/internal/agentkind"
	"watchtower/internal/agentlog"
	"watchtower/internal/agentlogdb"
	"watchtower/internal/coach"
	"watchtower/internal/config"
	"watchtower/internal/db"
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

// A coach_proposals row the copilot module wrote (skill_user owned by
// copilot), read by a build without that module: the row still lists, under
// the "<destination>:<harness>" name, but no destination has that name, and
// the read and the Accept refuse it — nothing is written, neither in
// ~/.copilot nor in any other agent's skill folder, and the proposal stays
// open.
func TestNoModule_StoredCopilotCoachRowIsRefused(t *testing.T) {
	const name = "skill_user:copilot"
	// The codec a build with the copilot module had when it stored the row.
	db.RegisterCoachDestinationCodec(db.CoachDestinationCodec{
		Encode: func(n string) (string, string, bool) { return "skill_user", "copilot", n == name },
	})
	d, err := db.Open(filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	id, err := d.InsertChatCoachProposal(db.CoachProposal{Fingerprint: "copilot-row", Kind: "add", Destination: name,
		Skill: "a", Title: "t", Why: "w", Metric: "corrections", Signal: "none",
		BeforeText: "Read the plan.\n", AfterText: "Read the plan.\nCheck the board.\n"}, nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	// This build's codec: the coach's, which knows no copilot (as
	// internal/harness/all installs it).
	db.RegisterCoachDestinationCodec(coach.DestinationCodec())
	t.Cleanup(func() { db.RegisterCoachDestinationCodec(db.CoachDestinationCodec{}) })

	p, err := d.GetCoachProposal(id)
	if err != nil {
		t.Fatal(err)
	}
	if p.Destination != name {
		t.Fatalf("stored row reads as %q, want %q", p.Destination, name)
	}
	if dest, h, ok := coach.LegacyDestination(p.Destination); ok {
		t.Fatalf("LegacyDestination(%q) = %q, %q, true; want unknown", p.Destination, dest, h)
	}

	home := t.TempDir()
	skills := map[string]string{}
	for _, dir := range []string{".copilot", ".claude", ".agents"} {
		path := filepath.Join(home, dir, "skills", "a", "SKILL.md")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("Read the plan.\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		skills[path] = "Read the plan.\n"
	}
	env := coach.Env{Home: home, Getenv: func(string) string { return "" }}
	// The coach's refusal of a destination no module serves (readCurrent's
	// default case): anything else (a missing database, a missing skill)
	// would pass without proving the destination check.
	const unsupported = "unknown destination"
	if _, err := coach.ReadText(d, env, p.Destination, 0, "", "a"); err == nil || !strings.Contains(err.Error(), unsupported) {
		t.Fatalf("ReadText of the copilot row = %v, want %q", err, unsupported)
	}
	if _, ok := coach.ModuleSkillPath(env, "copilot", "a"); ok {
		t.Fatal("ModuleSkillPath found a copilot skill without the module")
	}
	al, err := agentlogdb.Open(filepath.Join(t.TempDir(), "agentlog.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = al.Close() })
	a := &coach.Applier{DB: d, AgentLog: al, Home: home, Getenv: env.Getenv, Now: time.Now}
	if _, err := a.Accept(id, ""); err == nil || !strings.Contains(err.Error(), unsupported) {
		t.Fatalf("Accept of the copilot row = %v, want %q", err, unsupported)
	}
	if p, err := d.GetCoachProposal(id); err != nil || p.Status != "open" {
		t.Fatalf("after Accept: %+v, %v; want status open", p.Status, err)
	}
	for path, want := range skills {
		if got, err := os.ReadFile(path); err != nil || string(got) != want {
			t.Fatalf("%s = %q, %v; want untouched", path, got, err)
		}
	}
}
