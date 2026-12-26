package codex

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"watchtower/internal/agentkind"
	"watchtower/internal/config"
	"watchtower/internal/harness"
	"watchtower/internal/providers"
	"watchtower/internal/providers/caps"
)

func TestModule_RegisteredWithCodexRows(t *testing.T) {
	h, err := harness.Lookup(harness.ID(agentkind.Codex))
	if err != nil {
		t.Fatalf("the codex module is not registered: %v", err)
	}
	if h.ID() != ID {
		t.Fatalf("ID = %q, want %q", h.ID(), ID)
	}
	c := h.Caps()
	llm, ok := caps.For("codex")
	if !ok || c.LLM != llm {
		t.Fatalf("LLM caps = %+v, want the caps row %+v", c.LLM, llm)
	}
	if !c.LaunchViaCLI || !c.Quota {
		t.Fatalf("caps = %+v, want LaunchViaCLI and Quota", c)
	}
	if !reflect.DeepEqual(c.Session, (adapter{}).Caps()) {
		t.Fatalf("session caps = %+v, want the adapter's", c.Session)
	}
	if got := h.Info().WireAgent; got != (adapter{}).WireAgent() {
		t.Fatalf("WireAgent = %q", got)
	}
	for name, ok := range map[string]bool{
		"SessionAgent": asOK[harness.SessionAgent](h), "Feed": asOK[harness.Feed](h), "LLM": asOK[harness.LLM](h),
		"PlanUsage": asOK[harness.PlanUsage](h), "Analytics": asOK[harness.Analytics](h), "Coach": asOK[harness.Coach](h),
		"WorkbenchSetup": asOK[harness.WorkbenchSetup](h), "SlackLive": asOK[harness.SlackLive](h),
	} {
		if !ok {
			t.Errorf("the module lacks the %s facet", name)
		}
	}
}

func asOK[T any](h harness.Harness) bool { _, ok := harness.As[T](h); return ok }

func envWith(cfg *config.Config, bin func() (string, error), home string) harness.Env {
	return harness.Env{Config: cfg, Overrides: map[harness.ID]harness.Override{ID: {Binary: bin, Home: func() string { return home }}}}
}

func TestSetup_BinaryConfigFileOverrideOrNone(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "codex")
	if err := os.WriteFile(file, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	found := func() (string, error) { return "/found/codex", nil }
	missing := func() (string, error) { return "", errors.New("not found") }
	for _, tc := range []struct {
		name string
		cfg  *config.Config
		find func() (string, error)
		want string
	}{
		{"configured file wins", &config.Config{CodexPath: file}, found, file},
		{"configured folder is not a binary", &config.Config{CodexPath: dir}, found, "/found/codex"},
		{"configured path gone", &config.Config{CodexPath: filepath.Join(dir, "gone")}, found, "/found/codex"},
		{"no config, finder", nil, found, "/found/codex"},
		{"finder fails", nil, missing, ""},
	} {
		got, bare := setup{}.Binary(envWith(tc.cfg, tc.find, dir))
		if got != tc.want || bare != "codex" {
			t.Errorf("%s: Binary = %q, %q; want %q, codex", tc.name, got, bare, tc.want)
		}
	}
}

// The install ways: the vendor's installer, and the cask and npm package
// the Desktop's updater upgrades; the sign-in argv names its command.
func TestSetup_InstallAndLogin(t *testing.T) {
	want := harness.Install{BrewCask: "codex", NPM: "@openai/codex",
		Native: "curl -fsSL https://chatgpt.com/codex/install.sh | sh"}
	if got := (setup{}).InstallRecipe(); got != want {
		t.Errorf("InstallRecipe = %+v, want %+v", got, want)
	}
	if got := (setup{}).LoginArgv(); !slices.Equal(got, []string{"codex", "login"}) {
		t.Errorf("LoginArgv = %v", got)
	}
}

func TestSetup_AuthStatus(t *testing.T) {
	found := func() (string, error) { return "/found/codex", nil }
	missing := func() (string, error) { return "", errors.New("not found") }
	write := func(t *testing.T, body string) string {
		home := t.TempDir()
		if body != "" {
			if err := os.WriteFile(filepath.Join(home, "auth.json"), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return home
	}
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		find func() (string, error)
		body string
		want harness.AuthState
	}{
		{"no binary", missing, `{"auth_mode":"chatgpt"}`, harness.AuthNotInstalled},
		{"no auth file", found, "", harness.AuthSignedOut},
		{"signed in", found, `{"auth_mode":"chatgpt"}`, harness.AuthSignedIn},
		{"no mode", found, `{"tokens":{}}`, harness.AuthUnknown},
		{"not json", found, `not json`, harness.AuthUnknown},
	} {
		if got := (setup{}).AuthStatus(ctx, envWith(nil, tc.find, write(t, tc.body))); got != tc.want {
			t.Errorf("%s: AuthStatus = %q, want %q", tc.name, got, tc.want)
		}
	}
	// An auth.json that cannot be read (a folder in its place) is unknown,
	// never signed out.
	home := t.TempDir()
	if err := os.Mkdir(filepath.Join(home, "auth.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	if got := (setup{}).AuthStatus(ctx, envWith(nil, found, home)); got != harness.AuthUnknown {
		t.Errorf("unreadable auth.json: AuthStatus = %q, want unknown", got)
	}
}

func TestModule_ClassifyFailure(t *testing.T) {
	typed := &providers.Failure{Provider: "codex", Category: providers.Quota}
	if got := (module{}).ClassifyFailure(errors.Join(errors.New("wrap"), typed)); got.Category != providers.Quota {
		t.Fatalf("typed failure = %+v, want quota", got)
	}
	cause := errors.New("boom")
	got := (module{}).ClassifyFailure(cause)
	if got.Provider != "codex" || got.Category != providers.Unknown || !errors.Is(got.Cause, cause) {
		t.Fatalf("plain error = %+v, want an unknown codex failure with its cause", got)
	}
}

func TestModule_PathsFollowTheEnvHome(t *testing.T) {
	home := t.TempDir()
	e := envWith(nil, nil, home)
	if got := (module{}).TranscriptDir(e); got != home {
		t.Fatalf("TranscriptDir = %q, want %q", got, home)
	}
	roots := (module{}).AnalyticsRoots(e)
	if len(roots) != 2 || roots[0] != filepath.Join(home, "sessions") || roots[1] != filepath.Join(home, "archived_sessions") {
		t.Fatalf("AnalyticsRoots = %v", roots)
	}
	paths := (module{}).HookConfigPaths("/f")
	if len(paths) != 2 || paths[0] != filepath.Join("/f", ".codex", "hooks.json") || paths[1] != filepath.Join("/f", ".codex", "config.toml") {
		t.Fatalf("HookConfigPaths = %v", paths)
	}
	if got := (module{}).InstructionFiles(); len(got) != 1 || got[0] != "AGENTS.md" {
		t.Fatalf("InstructionFiles = %v", got)
	}
	if got := (module{}).SlackLiveBinary(envWith(nil, func() (string, error) { return "/x/codex", nil }, home)); got != "/x/codex" {
		t.Fatalf("SlackLiveBinary = %q", got)
	}
}

func TestModule_ReadPlanUsageWithoutBinaryIsCLIMissing(t *testing.T) {
	e := envWith(nil, func() (string, error) { return "", errors.New("not found") }, t.TempDir())
	_, err := (module{}).ReadPlanUsage(context.Background(), e)
	var ue *UsageError
	if !errors.As(err, &ue) || ue.Code != "cli_missing" {
		t.Fatalf("err = %v, want cli_missing", err)
	}
}

func TestUsageBuckets_GenericShape(t *testing.T) {
	reset := int64(1_700_000_000)
	got := usageBuckets(UsageSnapshot{Quotas: []UsageQuota{
		{Key: "primary", Name: "5 h", UsedPercent: 42, ResetsAt: &reset},
		{Key: "weekly", Name: "week", UsedPercent: 7},
	}})
	want := []harness.UsageBucket{
		{ID: "primary", Label: "5 h", Used: 42, Limit: 100, ResetsAt: time.Unix(reset, 0).UTC()},
		{ID: "weekly", Label: "week", Used: 7, Limit: 100},
	}
	if len(got) != len(want) {
		t.Fatalf("buckets = %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("bucket %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// TestModule_LegacyHookCommandsCoverTheLaunchHooks: every launch hook line
// (codexHookSpecs) is one of LegacyHookCommands, so a running launch's line
// always finds its module and event.
func TestModule_LegacyHookCommandsCoverTheLaunchHooks(t *testing.T) {
	sa, ok := harness.As[harness.SessionAgent](module{})
	if !ok {
		t.Fatal("the codex module has no SessionAgent facet")
	}
	declared := map[string]bool{}
	for _, l := range sa.LegacyHookCommands() {
		if !slices.Contains(harness.HookEvents(), l.Event) {
			t.Errorf("%q: unknown event %q", l.Command, l.Event)
		}
		declared[l.Command] = true
	}
	for _, s := range codexHookSpecs {
		if line := s.Subcommand + s.Flags; !declared[line] {
			t.Errorf("launch hook line %q is not in LegacyHookCommands", line)
		}
	}
}
