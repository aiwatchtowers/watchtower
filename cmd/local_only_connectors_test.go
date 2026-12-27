package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/chat"
	"watchtower/internal/chat/connectorpolicy"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/policy/policytest"
	"watchtower/internal/slacklive"
	"watchtower/internal/tools"
)

// localOnlyConfigFile points flagConfig at a config.yaml holding body.
func localOnlyConfigFile(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
	prev := flagConfig
	flagConfig = path
	t.Cleanup(func() { flagConfig = prev })
	return path
}

func tickedYAML(enabled bool, sources ...string) string {
	on := "false"
	if enabled {
		on = "true"
	}
	return "ai:\n  local_only:\n    enabled: " + on + "\n    model: local-model\n    sources: [" + strings.Join(sources, ", ") + "]\n"
}

func tickedConfig(sources ...string) *config.Config {
	cfg := &config.Config{}
	cfg.AI.ClaudeAI.Connectors = true
	cfg.AI.LocalOnly = config.LocalOnlyConfig{Enabled: true, Model: "local-model", Sources: sources}
	return cfg
}

func accountConnector(name string) chat.MCPServerStatus {
	return chat.MCPServerStatus{Name: name, Status: "connected", Source: "claudeai", ConfigType: "claudeai-proxy"}
}

func TestCurrentLocalOnly_UnreadableMeansEverySource(t *testing.T) {
	path := localOnlyConfigFile(t, tickedYAML(true, "slack"))
	assert.True(t, currentLocalOnly().Covers(config.LocalOnlySlack))
	assert.False(t, currentLocalOnly().Covers(config.LocalOnlyEmail))

	for name, body := range map[string]string{
		"broken file":    "ai: [",
		"empty file":     "",
		"cut file":       "ai:\n  provider: claude\n",
		"unknown source": tickedYAML(true, "jira"),
		"two spellings":  tickedYAML(false, "slack") + "ai.local_only.enabled: true\n",
	} {
		require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
		for _, s := range tools.AllLocalSources() {
			assert.True(t, currentLocalOnly().Covers(s), "%s: %s", name, s)
		}
	}

	require.NoError(t, os.Remove(path))
	assert.Len(t, tickedSources(currentLocalOnly()), 3, "the file is gone")

	require.NoError(t, os.WriteFile(path, []byte(tickedYAML(false, "slack")), 0o600))
	assert.False(t, currentLocalOnly().Covers(config.LocalOnlySlack), "the switch is off")
}

// An unreadable setting keeps everything, which may surprise an owner who
// ticked nothing: the log says why once, and so does each refusal.
func TestCurrentLocalOnly_UnreadableSaysSo(t *testing.T) {
	path := localOnlyConfigFile(t, tickedYAML(true, "slack"))
	require.Len(t, tickedSources(currentLocalOnly()), 1)
	refuse := keptConnectorRefusal(currentLocalOnly())
	require.Equal(t, tools.KeptOnThisMac("slack"), refuse("claude.ai Slack", ""))

	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	require.NoError(t, os.WriteFile(path, []byte("ai: ["), 0o600))
	for range 3 {
		currentLocalOnly()
	}
	assert.Equal(t, 1, strings.Count(logged.String(), "every source is kept on this Mac"))

	const unread = "Watchtower's settings can't be read"
	assert.Contains(t, refuse("claude.ai Slack", ""), unread)
	assert.Empty(t, refuse("claude.ai Linear", ""))
	assert.ErrorContains(t, wholeDatabaseRefusal(nil), unread)

	require.NoError(t, os.WriteFile(path, []byte(tickedYAML(true, "slack")), 0o600))
	currentLocalOnly()
	require.NoError(t, os.WriteFile(path, []byte("ai: ["), 0o600))
	currentLocalOnly()
	assert.Equal(t, 2, strings.Count(logged.String(), "every source is kept on this Mac"), "a new trouble is a new line")
}

// A process that never saw the switch on is not held up by a file broken
// elsewhere.
func TestCurrentLocalOnly_BrokenElsewhereIsAsBefore(t *testing.T) {
	path := localOnlyConfigFile(t, "ai: [")
	assert.Empty(t, tickedSources(currentLocalOnly()))
	require.NoError(t, os.WriteFile(path, []byte("ai: [\nlocal_only"), 0o600))
	assert.Len(t, tickedSources(currentLocalOnly()), 3)
}

func TestEffectiveDisabledConnectors(t *testing.T) {
	known := []chat.MCPServerStatus{
		accountConnector("claude.ai Slack (Acme)"), accountConnector("claude.ai acme-SLACK"),
		accountConnector("claude.ai Fastmail"), accountConnector("claude.ai Microsoft 365"),
		accountConnector("claude.ai Notes"),
	}

	untouched := &config.Config{}
	assert.Nil(t, effectiveDisabledConnectors(untouched, known...), "nothing ticked: the owner's own list as it is")
	untouched.AI.ClaudeAI.DisabledConnectors = []string{"Notes"}
	assert.Equal(t, []string{"Notes"}, effectiveDisabledConnectors(untouched, known...))
	untouched.AI.LocalOnly = config.LocalOnlyConfig{Sources: []string{"slack", "email"}}
	assert.Equal(t, []string{"Notes"}, effectiveDisabledConnectors(untouched, known...), "ticked, but the switch is off")

	slack := tickedConfig(config.LocalOnlySlack)
	slack.AI.ClaudeAI.DisabledConnectors = []string{"Notes"}
	assert.Equal(t, []string{"Notes", "Slack", "claude.ai Slack (Acme)", "claude.ai acme-SLACK"},
		effectiveDisabledConnectors(slack, known...))
	assert.Equal(t, []string{"Notes"}, slack.AI.ClaudeAI.DisabledConnectors, "the config itself is not changed")

	assert.Equal(t, []string{"Gmail", "Outlook", "Microsoft 365", "claude.ai Fastmail"},
		effectiveDisabledConnectors(tickedConfig(config.LocalOnlyEmail), known...))
	assert.Empty(t, effectiveDisabledConnectors(tickedConfig(config.LocalOnlyMeetings), known...))
}

// connectorVerdict asks the gate's policy, as a session under cfg builds it,
// about one connector call.
func connectorVerdict(t *testing.T, cfg *config.Config, server, tool string) connectorpolicy.Decision {
	t.Helper()
	claudeAILoginEnv(t)
	conv := &db.ChatConversation{ID: 9}
	w := sessionWiring{cfg: cfg, database: db.OpenTestDB(t), dbPath: filepath.Join(t.TempDir(), "watchtower.db"),
		conv: conv, warn: io.Discard, claudeAI: resolveClaudeAI(cfg, "main", conv.ID, os.Environ(), io.Discard)}
	require.True(t, w.claudeAI.mode.On)
	opts := withClaudeAI(claudeSessionOptions(w, nil), w, nil, newRegistrySink(tools.New(w.database), w.database, conv, io.Discard))
	p := opts.Gate.Policy
	readOnly := true
	srv := accountConnector(server)
	srv.Tools = []chat.MCPToolInfo{{Name: tool, ReadOnly: &readOnly}}
	p.Catalog = chat.ConnectorSnapshot{Available: true, Servers: []chat.MCPServerStatus{srv}}
	return p.Decide(connectorpolicy.Call{Server: server,
		Tool: "mcp__" + connectorpolicy.ServerToken(server) + "__" + tool, Input: json.RawMessage(`{}`)})
}

func TestLocalOnly_GateRefusesTickedConnectors(t *testing.T) {
	for _, tc := range []struct{ source, server, tool string }{
		{config.LocalOnlySlack, "claude.ai Slack", "slack_read_channel"},
		{config.LocalOnlySlack, "claude.ai Slack (Acme)", "slack_read_thread"},
		{config.LocalOnlySlack, "claude.ai my slack", "read"},
		{config.LocalOnlySlack, "claude.ai Bridge", "slack_find_message"},
		{config.LocalOnlyEmail, "claude.ai Gmail", "search_threads"},
		{config.LocalOnlyEmail, "claude.ai Microsoft 365", "outlook_email_search"},
		{config.LocalOnlyEmail, "claude.ai Outlook", "search"},
		{config.LocalOnlyEmail, "claude.ai Bridge", "gmail_find_email"},
	} {
		t.Run(tc.server+"/"+tc.tool, func(t *testing.T) {
			got := connectorVerdict(t, tickedConfig(tc.source), tc.server, tc.tool)
			assert.Equal(t, connectorpolicy.Deny, got.Verdict)
			assert.Equal(t, tools.KeptOnThisMac(tc.source), got.Reason)

			other := config.LocalOnlyMeetings
			assert.Equal(t, connectorpolicy.Allow, connectorVerdict(t, tickedConfig(other), tc.server, tc.tool).Verdict)
			off := tickedConfig(tc.source)
			off.AI.LocalOnly.Enabled = false
			assert.Equal(t, connectorpolicy.Allow, connectorVerdict(t, off, tc.server, tc.tool).Verdict)
		})
	}
	both := tickedConfig(config.LocalOnlySlack, config.LocalOnlyEmail)
	assert.Equal(t, connectorpolicy.Allow, connectorVerdict(t, both, "claude.ai Notes", "search").Verdict)
}

func TestLocalOnly_SessionHidesTickedConnectors(t *testing.T) {
	claudeAILoginEnv(t)
	dbPath := filepath.Join(t.TempDir(), "watchtower.db")
	require.NoError(t, chat.WriteConnectorsFile(connectorsFilePath(dbPath), chat.ConnectorSnapshot{
		UpdatedAt: time.Now(), Available: true, Servers: []chat.MCPServerStatus{accountConnector("claude.ai Slack (Acme)")}}))
	hidden := func(cfg *config.Config) []string {
		conv := &db.ChatConversation{ID: 9}
		w := sessionWiring{cfg: cfg, database: db.OpenTestDB(t), dbPath: dbPath, conv: conv, warn: io.Discard,
			claudeAI: resolveClaudeAI(cfg, "main", conv.ID, os.Environ(), io.Discard)}
		opts := withClaudeAI(claudeSessionOptions(w, nil), w, nil, newRegistrySink(tools.New(w.database), w.database, conv, io.Discard))
		return strings.Split(opts.DisallowedTools, ",")
	}
	today := hidden(tickedConfig())
	assert.NotContains(t, today, "mcp__claude_ai_Slack")
	off := tickedConfig(config.LocalOnlySlack, config.LocalOnlyEmail)
	off.AI.LocalOnly.Enabled = false
	assert.Equal(t, today, hidden(off), "with the switch off the list is today's")

	got := hidden(tickedConfig(config.LocalOnlySlack, config.LocalOnlyEmail))
	for _, tok := range []string{"mcp__claude_ai_Slack", "mcp__claude_ai_Slack_Acme", "mcp__claude_ai_Gmail",
		"mcp__claude_ai_Outlook", "mcp__claude_ai_Microsoft_365"} {
		assert.Contains(t, got, tok)
	}
}

func TestLocalOnly_SlackLiveOff(t *testing.T) {
	policytest.Set(t, nil)
	now := time.Now()
	home := codexHomeWith(t, "chatgpt")
	claudeRows := []db.SlackLiveStatus{liveRow("claude", "ok", "", now)}
	codexRows := []db.SlackLiveStatus{liveRow("codex", "ok", "conn_x", now)}
	on := claudeAISetup{mode: chat.ClaudeAIMode{On: true, Connectors: true}}

	email := tickedConfig(config.LocalOnlyEmail)
	assert.True(t, claudeSlackLiveChat(slackLiveChatInput{rows: claudeRows, cfg: email, claudeAI: on}).live)
	assert.Equal(t, "conn_x", codexSlackConnector(email, codexRows, home))
	class, _ := claudeSlackLiveOff(email)
	assert.Empty(t, class)

	slack := tickedConfig(config.LocalOnlySlack)
	assert.False(t, claudeSlackLiveChat(slackLiveChatInput{rows: claudeRows, cfg: slack, claudeAI: on}).live)
	assert.Empty(t, codexSlackConnector(slack, codexRows, home))
	class, why := claudeSlackLiveOff(slack)
	assert.Equal(t, slackLiveClassLocalOnly, class)
	assert.Equal(t, "Slack is kept on this Mac, so Slack Live is off", why)
	for provider, probe := range map[string]slacklive.Probe{"claude": claudeSlackLiveProbe(slack), "codex": codexSlackLiveProbe(slack)} {
		assert.Equal(t, slacklive.Result{Provider: provider, Status: slacklive.StatusNotConnected, ErrorClass: "local_only"},
			probe(t.Context(), "/nonexistent/"+provider, nil))
	}
}

// An automation's Codex agent() child reads the setting itself.
func TestLocalOnly_CodexAgentAppsOff(t *testing.T) {
	d := db.OpenTestDB(t)
	home := codexHomeWith(t, "chatgpt")
	require.NoError(t, d.UpsertSlackLiveStatus(liveRow("codex", "ok", "conn_x", time.Now())))
	localOnlyConfigFile(t, tickedYAML(false, "slack"))
	apps, why := codexAgentSlackApps(d, home)
	require.NotEmpty(t, apps, why)

	localOnlyConfigFile(t, tickedYAML(true, "slack"))
	apps, why = codexAgentSlackApps(d, home)
	assert.Empty(t, apps)
	assert.Equal(t, slackLiveLocalOnlyWhy, why)
}

// A local_only verdict says nothing about the connector: it is never reused
// after the owner unticks Slack, and a fresh ok is not reused while ticked.
func TestLocalOnly_VerdictIsNotReused(t *testing.T) {
	now := time.Now()
	kept := db.SlackLiveStatus{Provider: "claude", Status: slacklive.StatusNotConnected, ErrorClass: slackLiveClassLocalOnly, CheckedAt: now}
	_, ok := freshSlackLive([]db.SlackLiveStatus{kept}, "claude", now, time.Hour)
	assert.False(t, ok)
	assert.True(t, claudeSlackLive([]db.SlackLiveStatus{kept}, true, false))

	setupSlackLiveCLI(t, "ok")
	_, started := probeVerdict(t, "claude")
	require.True(t, started, "an ok verdict is stored")
	data, err := os.ReadFile(flagConfig)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(flagConfig, append(data, []byte("\n"+tickedYAML(true, "slack"))...), 0o600))
	stdout, _, err := runRootCmd(t, []*cobra.Command{slackLiveProbeCmd}, "slack", "live", "probe", "--provider", "claude", "--if-older", "24h", "--json")
	require.NoError(t, err)
	assert.Contains(t, stdout, `"error_class":"local_only"`)
	assert.Contains(t, stdout, `"skipped":false`)
}

// recordingBackend is a session backend that records what reached it.
type recordingBackend struct {
	mu                    sync.Mutex
	rule                  config.LocalOnlyConfig
	started, turns, stops int
	cancels               int
}

func (b *recordingBackend) Start(context.Context) (string, error) { b.started++; return "", nil }
func (b *recordingBackend) Turn(_ context.Context, c chat.Command, emit func(chat.Event)) error {
	b.turns++
	emit(chat.Event{Type: chat.EventTurnDone, TurnID: c.TurnID})
	return nil
}
func (b *recordingBackend) Cancel() error { b.mu.Lock(); defer b.mu.Unlock(); b.cancels++; return nil }
func (b *recordingBackend) Close() error  { b.stops++; return nil }

func TestLocalOnlyBackend_RebuildsOnAChangedTick(t *testing.T) {
	path := localOnlyConfigFile(t, tickedYAML(false, "slack"))
	var built []*recordingBackend
	b, err := newLocalOnlyBackend(context.Background(), func(_ context.Context, rule config.LocalOnlyConfig) (chat.Backend, error) {
		r := &recordingBackend{rule: rule}
		built = append(built, r)
		return r, nil
	})
	require.NoError(t, err)
	ctx := context.Background()
	_, err = b.Start(ctx)
	require.NoError(t, err)
	turn := func(id string) { require.NoError(t, b.Turn(ctx, chat.Command{TurnID: id}, func(chat.Event) {})) }

	turn("t1")
	turn("t2")
	require.Len(t, built, 1, "an unchanged setting keeps the warm child")

	require.NoError(t, os.WriteFile(path, []byte(tickedYAML(true, "slack")), 0o600))
	turn("t3")
	require.Len(t, built, 2)
	assert.Equal(t, 1, built[0].stops, "the old child is gone before the new one runs")
	assert.Equal(t, 2, built[0].turns, "it never sees the turn after the tick")
	assert.True(t, built[1].rule.Covers(config.LocalOnlySlack))
	assert.Equal(t, 1, built[1].started)
	assert.Equal(t, 1, built[1].turns)

	require.NoError(t, os.WriteFile(path, []byte(tickedYAML(true, "slack")+"    on_battery: true\n"), 0o600))
	turn("t4")
	require.Len(t, built, 2, "a change that hides nothing keeps the child")

	require.NoError(t, os.WriteFile(path, []byte("ai: ["), 0o600))
	turn("t5")
	require.Len(t, built, 3)
	assert.True(t, built[2].rule.Covers(config.LocalOnlyMeetings), "unreadable: every source")

	require.NoError(t, b.Close())
	assert.Equal(t, 1, built[2].stops)
	require.Error(t, b.Turn(ctx, chat.Command{TurnID: "t6"}, func(chat.Event) {}))
	require.Len(t, built, 3, "nothing starts after Close")
}

// A failed rebuild fails the turn; the old child is not used again, and the
// next turn tries anew.
func TestLocalOnlyBackend_FailedRebuildNeverFallsBack(t *testing.T) {
	path := localOnlyConfigFile(t, "")
	var built []*recordingBackend
	fail := false
	b, err := newLocalOnlyBackend(context.Background(), func(_ context.Context, rule config.LocalOnlyConfig) (chat.Backend, error) {
		if fail {
			return nil, errors.New("no child")
		}
		r := &recordingBackend{rule: rule}
		built = append(built, r)
		return r, nil
	})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, []byte(tickedYAML(true, "email")), 0o600))
	fail = true
	require.ErrorContains(t, b.Turn(context.Background(), chat.Command{TurnID: "t1"}, func(chat.Event) {}), "no child")
	assert.Zero(t, built[0].turns)
	fail = false
	require.NoError(t, b.Turn(context.Background(), chat.Command{TurnID: "t2"}, func(chat.Event) {}))
	require.Len(t, built, 2)
	assert.Equal(t, 1, built[1].turns)
}

// Stop while the new child is being prepared stops the turn.
func TestLocalOnlyBackend_CancelDuringRebuild(t *testing.T) {
	path := localOnlyConfigFile(t, "")
	var b *localOnlyBackend
	var built []*recordingBackend
	b, err := newLocalOnlyBackend(context.Background(), func(_ context.Context, rule config.LocalOnlyConfig) (chat.Backend, error) {
		if len(built) == 1 {
			require.NoError(t, b.Cancel())
		}
		r := &recordingBackend{rule: rule}
		built = append(built, r)
		return r, nil
	})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, []byte(tickedYAML(true, "slack")), 0o600))
	require.ErrorIs(t, b.Turn(context.Background(), chat.Command{TurnID: "t1"}, func(chat.Event) {}), context.Canceled)
	assert.Zero(t, built[1].turns)
	assert.Equal(t, 1, built[1].stops)
	require.NoError(t, b.Turn(context.Background(), chat.Command{TurnID: "t2"}, func(chat.Event) {}), "the Stop is not carried over")
	assert.Equal(t, 1, built[2].turns)
}

// argvSessionClaude is fakeSessionClaude that also records its arguments, one
// line per started child.
const argvSessionClaude = `#!/bin/sh
printf '%s ' "$@" | tr '\n' ' ' >> "$LOCAL_ONLY_ARGV"
printf '\n' >> "$LOCAL_ONLY_ARGV"
while IFS= read -r line; do
  case "$line" in *'"type":"user"'*)
    printf '%s\n' '{"type":"result","subtype":"success","is_error":false,"result":"ok","session_id":"s","usage":{"input_tokens":1,"output_tokens":1}}'
  ;; esac
done
`

// The whole session: a tick between two messages replaces the warm child, and
// the new one starts with the ticked source's connectors hidden.
func TestLocalOnly_WarmSessionFollowsTheTick(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	t.Cleanup(cleanup)
	resetAISessionFlags(t)
	policytest.Set(t, nil)
	claudeAILoginEnv(t)
	argv := filepath.Join(t.TempDir(), "argv")
	t.Setenv("LOCAL_ONLY_ARGV", argv)
	cfg, err := config.Load(flagConfig)
	require.NoError(t, err)
	cfg.AI.Provider, cfg.AI.ClaudeAI.Connectors = "claude", true
	cfg.ClaudePath = filepath.Join(t.TempDir(), "claude")
	require.NoError(t, os.WriteFile(cfg.ClaudePath, []byte(argvSessionClaude), 0o755))
	dbPath := filepath.Join(t.TempDir(), "chat.db")
	database, err := db.Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = database.Close() })
	_, err = database.Exec(`INSERT INTO chat_conversations(id,created_at,updated_at) VALUES(1,1,1)`)
	require.NoError(t, err)
	conv, err := database.GetChatConversation(1)
	require.NoError(t, err)
	cmd := &cobra.Command{}
	cmd.SetErr(io.Discard)
	cmd.Flags().String("model", "", "")
	b, err := routedSessionBackend(cmd, cfg, database, dbPath, conv, "", nil, 0, nil, func() {})
	require.NoError(t, err)
	t.Cleanup(func() { _ = b.Close() })
	ctx := context.Background()
	_, err = b.Start(ctx)
	require.NoError(t, err)
	turn := func(id string) {
		require.NoError(t, b.Turn(ctx, chat.Command{TurnID: id, Text: "question"}, func(chat.Event) {}))
	}
	children := func() []string {
		data, err := os.ReadFile(argv)
		require.NoError(t, err)
		return strings.Split(strings.TrimSpace(string(data)), "\n")
	}

	turn("one")
	turn("two")
	require.Len(t, children(), 1)
	assert.NotContains(t, children()[0], "mcp__claude_ai_Slack")

	data, err := os.ReadFile(flagConfig)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(flagConfig, append(data, []byte("\n"+tickedYAML(true, "slack"))...), 0o600))
	turn("three")
	require.Len(t, children(), 2)
	assert.Contains(t, children()[1], "mcp__claude_ai_Slack")
	assert.NotContains(t, children()[1], "mcp__claude_ai_Gmail")
}

func TestLocalOnly_AskAndREPLRefuse(t *testing.T) {
	refused := func(cfg *config.Config) error { return refuseWholeDatabaseAI(cfg.AI.LocalOnly) }
	require.NoError(t, refused(&config.Config{}))
	require.NoError(t, refused(tickedConfig()), "on with nothing ticked")
	off := tickedConfig(config.LocalOnlySlack)
	off.AI.LocalOnly.Enabled = false
	require.NoError(t, refused(off))
	for _, s := range tools.AllLocalSources() {
		err := refused(tickedConfig(s))
		require.ErrorContains(t, err, tools.KeptOnThisMac(s))
		require.ErrorContains(t, err, "chat")
	}

	// Through the commands: refused before the database is even opened. A home
	// of its own: the last call creates a workspace, which a later test's load
	// without a config would find.
	t.Setenv("HOME", t.TempDir())
	localOnlyConfigFile(t, "active_workspace: acme\n"+tickedYAML(true, "meetings"))
	require.ErrorContains(t, askCmd.RunE(askCmd, []string{"what happened"}), "Meetings is kept on this Mac")
	require.ErrorContains(t, runREPL(rootCmd, nil), "Meetings is kept on this Mac")
	localOnlyConfigFile(t, "active_workspace: acme\n"+tickedYAML(false, "meetings"))
	require.ErrorContains(t, askCmd.RunE(askCmd, []string{"what happened"}), "no workspace data found", "today's path")
}

// A tick made while the REPL is open reaches its next question.
func TestLocalOnly_REPLChecksPerCall(t *testing.T) {
	policytest.Set(t, nil)
	path := localOnlyConfigFile(t, "")
	inner := &countingProvider{}
	p := wholeDatabaseProvider{inner: inner}
	_, _, err := p.QuerySync(context.Background(), "", "", "")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, []byte(tickedYAML(true, "slack")), 0o600))
	_, _, err = p.QuerySync(context.Background(), "", "", "")
	require.ErrorContains(t, err, "Slack is kept on this Mac")
	_, errs, _ := p.Query(context.Background(), "", "", "")
	require.ErrorContains(t, <-errs, "Slack is kept on this Mac")
	assert.Equal(t, 1, inner.calls)
	assert.IsType(t, wholeDatabaseProvider{}, replAIProvider(&config.Config{}))
}
