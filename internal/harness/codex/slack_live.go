package codex

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"watchtower/internal/llmusage"
)

// The Slack Live probe's Codex dialect (slacklive.CodexProbeDialect): where
// Codex keeps its sign-in and apps cache, the probe's exec arguments and the
// `codex exec --json` line format. The probe's flow stays in slacklive.

// slackLiveHome is the CODEX_HOME the child will see: from env, else the
// process's, else ~/.codex.
func slackLiveHome(env []string) string {
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "CODEX_HOME="); ok && v != "" {
			return v
		}
	}
	if v := os.Getenv("CODEX_HOME"); v != "" && env == nil {
		return v
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".codex")
}

// slackLiveAPIKeyLogin reports a present auth.json whose auth_mode is set and not a ChatGPT
// account (an API key never has the account's apps). A missing or unreadable
// file, or one with no auth_mode, is not a verdict: the call itself decides.
func slackLiveAPIKeyLogin(home string) bool {
	b, err := os.ReadFile(filepath.Join(home, "auth.json"))
	if err != nil {
		return false
	}
	var a struct {
		AuthMode string `json:"auth_mode"`
	}
	if json.Unmarshal(b, &a) != nil {
		return false
	}
	return a.AuthMode != "" && a.AuthMode != "chatgpt"
}

// slackLiveConnectorID reads the Slack app's connector id from Codex's own apps
// cache (<home>/cache/codex_apps_tools/*.json), the app whose listTool it
// lists. Codex-internal and may change: "" means unknown, and Live then
// stays off.
func slackLiveConnectorID(home, listTool string) string {
	files, _ := filepath.Glob(filepath.Join(home, "cache", "codex_apps_tools", "*.json"))
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var cache struct {
			Tools []struct {
				ConnectorID   string `json:"connector_id"`
				ConnectorName string `json:"connector_name"`
				ToolName      string `json:"tool_name"`
			} `json:"tools"`
		}
		if json.Unmarshal(b, &cache) != nil {
			continue
		}
		for _, t := range cache.Tools {
			if t.ConnectorName == "Slack" && t.ToolName == listTool && t.ConnectorID != "" {
				return t.ConnectorID
			}
		}
	}
	return ""
}

// slackLiveExecArgs is the exec shape every probe run uses; apps is the app
// section (the read-only allow-list, or the warm-up's "no tool callable") and
// mcp the override that switches the owner's MCP servers off.
func slackLiveExecArgs(apps, mcp []string) []string {
	args := []string{"exec", "--json", "--ephemeral", "--skip-git-repo-check",
		"-c", "approval_policy=never", "-c", "sandbox_mode=read-only"}
	return append(append(append(args, mcp...), apps...), "-")
}

// slackLiveProbeEvent is slacklive.CodexExecEvent spelled out: the same
// unnamed struct, so this package need not import slacklive (slacklive
// imports chat, whose tests import this package). Keep the two equal; the
// test's var _ slacklive.CodexProbeDialect = module{} fails to build when
// they drift.
type slackLiveProbeEvent = struct {
	Type    string
	Message string
	Error   json.RawMessage
	Item    struct {
		Type   string
		Tool   string
		Status string
		Result json.RawMessage
		Error  json.RawMessage
		Text   string
	}
	Tokens *llmusage.Tokens
}

// slackLiveEvent is a `codex exec --json` line as the probe decodes it: the
// tool call's result and errors stay raw, and so do text, content and
// usage, decoded apart so a field of an unexpected type drops only itself,
// never the line (as the probe's lenient decode and the separate usage
// decode did before the move).
type slackLiveEvent struct {
	Type    string          `json:"type"`
	Message string          `json:"message"`
	Error   json.RawMessage `json:"error"`
	Item    *struct {
		Type    string          `json:"type"`
		Tool    string          `json:"tool"`
		Status  string          `json:"status"`
		Result  json.RawMessage `json:"result"`
		Error   json.RawMessage `json:"error"`
		Text    json.RawMessage `json:"text"`
		Content json.RawMessage `json:"content"`
	} `json:"item"`
	Usage json.RawMessage `json:"usage"`
}

// SlackLiveHome implements slacklive.CodexProbeDialect.
func (module) SlackLiveHome(env []string) string { return slackLiveHome(env) }

// SlackLiveAPIKeyLogin implements slacklive.CodexProbeDialect.
func (module) SlackLiveAPIKeyLogin(home string) bool { return slackLiveAPIKeyLogin(home) }

// SlackLiveConnectorID implements slacklive.CodexProbeDialect.
func (module) SlackLiveConnectorID(home, listTool string) string {
	return slackLiveConnectorID(home, listTool)
}

// SlackLiveExecArgs implements slacklive.CodexProbeDialect: the owner's MCP
// servers off, then the warm-up's app section (connectorID "") or the
// read-only allow-list of tools.
func (module) SlackLiveExecArgs(home, connectorID string, tools []string) ([]string, error) {
	mcp, err := NoMCPServerArgs(home, os.TempDir())
	if err != nil {
		return nil, err
	}
	var apps []string
	if connectorID == "" {
		apps, err = WarmUpAppOverrides(home)
	} else {
		apps, err = ReadOnlyAppOverrides(home, connectorID, tools)
	}
	if err != nil {
		return nil, err
	}
	return slackLiveExecArgs(apps, mcp), nil
}

// SlackLiveEvent implements slacklive.CodexProbeDialect.
func (module) SlackLiveEvent(line string) (slackLiveProbeEvent, bool) {
	var raw slackLiveEvent
	if json.Unmarshal([]byte(line), &raw) != nil {
		return slackLiveProbeEvent{}, false
	}
	ev := slackLiveProbeEvent{Type: raw.Type, Message: raw.Message, Error: raw.Error}
	if it := raw.Item; it != nil {
		ev.Item.Type, ev.Item.Tool, ev.Item.Status = it.Type, it.Tool, it.Status
		ev.Item.Result, ev.Item.Error = it.Result, it.Error
		ev.Item.Text = rawString(it.Text) + rawString(it.Content)
	}
	var u *CodexUsage
	if json.Unmarshal(raw.Usage, &u) == nil && u != nil {
		t := u.Tokens()
		ev.Tokens = &t
	}
	return ev, true
}

// rawString is a raw JSON string's value; "" for anything else.
func rawString(b json.RawMessage) string {
	var v string
	_ = json.Unmarshal(b, &v)
	return v
}
