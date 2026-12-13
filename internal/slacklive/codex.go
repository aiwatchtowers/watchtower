package slacklive

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"

	"watchtower/internal/agentkind"
	"watchtower/internal/harness"
	"watchtower/internal/llmusage"
)

const codexListTool = "slack_list_workspaces"

const codexProbePrompt = `Call the slack_list_workspaces tool exactly once, then reply with the single word done. Do not call any other tool.`

var teamIDPattern = regexp.MustCompile(`\bT[A-Z0-9]{7,}\b`)

func hasDigit(s string) bool { return strings.ContainsAny(s, "0123456789") }

// workspaceTeamIDs reads the team ids of a slack_list_workspaces result:
// structured_content.teams[].id; only when structured_content is absent does
// it fall back to scanning the raw result for team-id-shaped tokens.
func workspaceTeamIDs(result json.RawMessage) []string {
	var r struct {
		Structured *struct {
			Teams []struct {
				ID string `json:"id"`
			} `json:"teams"`
		} `json:"structured_content"`
	}
	if json.Unmarshal(result, &r) == nil && r.Structured != nil {
		var ids []string
		for _, t := range r.Structured.Teams {
			if t.ID != "" {
				ids = append(ids, t.ID)
			}
		}
		return ids
	}
	var ids []string
	for _, id := range teamIDPattern.FindAllString(string(result), -1) {
		if hasDigit(id) {
			ids = append(ids, id)
		}
	}
	return ids
}

// CodexExecEvent is one `codex exec --json` line as the probe reads it:
// the Codex harness module decodes the line (CodexProbeDialect.SlackLiveEvent).
// It is an alias of an unnamed struct so the module can spell the same type
// without importing this package (slacklive imports chat, whose tests
// import the module); the module's copy must stay field-for-field equal,
// which its test pins (var _ slacklive.CodexProbeDialect = module{}).
type CodexExecEvent = struct {
	Type    string          // item.completed, turn.completed, turn.failed, error, ...
	Message string          // a top-level error event's text
	Error   json.RawMessage // turn.failed's error, raw
	Item    struct {
		Type   string          // mcp_tool_call, agent_message, ...
		Tool   string          // an mcp_tool_call's tool
		Status string          // a tool item's state
		Result json.RawMessage // a tool call's result, raw
		Error  json.RawMessage // a tool call's error, raw
		Text   string          // an agent message's text (Text and the older Content, concatenated)
	}
	// Tokens is a turn.completed line's usage as the ledger counts it; nil
	// when the line reports none.
	Tokens *llmusage.Tokens
}

// CodexProbeDialect is what the Codex probe needs from the Codex harness
// module (internal/harness/codex): where Codex keeps its state, the exec
// arguments and the stream's line format. The probe's flow, its timeouts
// and its verdicts stay here.
type CodexProbeDialect interface {
	// SlackLiveHome is the CODEX_HOME the child will see: from env, else
	// the process's (only when env is nil), else ~/.codex.
	SlackLiveHome(env []string) string
	// SlackLiveAPIKeyLogin reports a home signed in with an API key, which
	// never has the account's apps.
	SlackLiveAPIKeyLogin(home string) bool
	// SlackLiveConnectorID is the Slack app's connector id from Codex's own
	// apps cache, found by its listTool; "" = unknown.
	SlackLiveConnectorID(home, listTool string) string
	// SlackLiveExecArgs is one probe run's exec arguments, read from stdin,
	// with the owner's MCP servers off: connectorID "" is the warm-up run
	// (no tool callable), otherwise only tools of that app are callable. An
	// error means the owner's Codex config could not be read.
	SlackLiveExecArgs(home, connectorID string, tools []string) ([]string, error)
	// SlackLiveEvent decodes one stream line; false = not an event.
	SlackLiveEvent(line string) (CodexExecEvent, bool)
}

// ErrNoCodexModule is a Codex probe in a binary without the Codex harness
// module registered.
var ErrNoCodexModule = errors.New("slacklive: the codex harness module is not registered")

// codexDialect looks the Codex harness module up in the registry;
// ErrNoCodexModule without one.
func codexDialect() (CodexProbeDialect, error) {
	h, err := harness.Lookup(harness.ID(agentkind.Codex))
	if err != nil {
		return nil, ErrNoCodexModule
	}
	d, ok := harness.As[CodexProbeDialect](h)
	if !ok {
		return nil, ErrNoCodexModule
	}
	return d, nil
}

const codexWarmupPrompt = `Reply with the single word ok. Do not call any tool.`

// runCodex runs one exec with prompt on stdin until handle says stop, the
// turn completes or the child closes its output. It returns the child's
// stderr.
func runCodex(ctx context.Context, d CodexProbeDialect, bin string, args, env []string, prompt string, handle func(CodexExecEvent)) (stderr string, err error) {
	c, err := startChild(ctx, bin, args, env, nil, newMeter("codex", func(line string, call *probeCall) {
		codexUsageLine(d, line, call)
	}))
	if err != nil {
		return "", err
	}
	defer c.stop()
	_ = c.ask(prompt, prompt)
	_ = c.stdin.Close()
	for {
		select {
		case <-ctx.Done():
			return c.stderr.String(), nil
		case line, ok := <-c.lines:
			if !ok {
				return c.stderr.String(), nil
			}
			ev, ok := d.SlackLiveEvent(line)
			if !ok {
				continue
			}
			handle(ev)
			if ev.Type == "turn.completed" {
				return c.stderr.String(), nil
			}
		}
	}
}

// ProbeCodex runs the real read call through the Codex Slack app, with only
// slack_list_workspaces callable. The app's connector id comes from Codex's
// own cache; when it is not cached yet one warm-up run (no tool callable)
// fills it, and a still-missing id fails closed. A cancelled ctx returns a
// zero-status Result; a binary without the Codex harness module is
// unavailable with "module_missing".
func ProbeCodex(ctx context.Context, codexBin string, env []string) Result {
	res := Result{Provider: "codex"}
	d, err := codexDialect()
	if err != nil {
		res.Status, res.ErrorClass = StatusUnavailable, "module_missing"
		return res
	}
	home := d.SlackLiveHome(env)
	if d.SlackLiveAPIKeyLogin(home) {
		res.Status, res.ErrorClass = Classify(SentinelAPIKeyLogin, false, false)
		return res
	}
	pctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	cancelled := func() bool { return ctx.Err() != nil }
	failed := func(stderr, tool string, connected, readOK bool) Result {
		if pctx.Err() != nil {
			tool += " timeout"
		}
		res.Status, res.ErrorClass = classify(tool, stderr, connected, readOK)
		return res
	}

	id := d.SlackLiveConnectorID(home, codexListTool)
	if id == "" {
		warm, err := d.SlackLiveExecArgs(home, "", nil)
		if err != nil {
			res.Status, res.ErrorClass = StatusUnavailable, "config_unreadable"
			return res
		}
		var tool strings.Builder
		stderr, err := runCodex(pctx, d, codexBin, warm, env, codexWarmupPrompt, func(ev CodexExecEvent) {
			if ev.Type == "error" {
				tool.WriteString(" " + ev.Message)
			}
		})
		if cancelled() {
			return Result{Provider: "codex"}
		}
		if err != nil {
			res.Status, res.ErrorClass = StatusNotConnected, "cli_missing"
			return res
		}
		if id = d.SlackLiveConnectorID(home, codexListTool); id == "" {
			if pctx.Err() != nil {
				return failed(stderr, tool.String(), false, false)
			}
			res.Status, res.ErrorClass = StatusNotConnected, "connector_id_unknown"
			return res
		}
	}
	args, err := d.SlackLiveExecArgs(home, id, []string{codexListTool})
	if err != nil {
		res.Status, res.ErrorClass = StatusUnavailable, "config_unreadable"
		return res
	}

	connected, readOK := false, false
	var tool strings.Builder
	seen := map[string]bool{}
	stderr, err := runCodex(pctx, d, codexBin, args, env, codexProbePrompt, func(ev CodexExecEvent) {
		switch {
		case ev.Type == "item.completed" && ev.Item.Type == "mcp_tool_call" &&
			strings.HasSuffix(ev.Item.Tool, codexListTool):
			connected = true
			if ev.Item.Status == "completed" {
				readOK = true
				for _, tid := range workspaceTeamIDs(ev.Item.Result) {
					if !seen[tid] {
						seen[tid] = true
						res.Teams = append(res.Teams, tid)
					}
				}
			} else {
				tool.WriteString(" " + string(ev.Item.Error) + " " + string(ev.Item.Result))
			}
		case ev.Type == "error":
			tool.WriteString(" " + ev.Message)
		case ev.Type == "turn.failed":
			tool.WriteString(" " + string(ev.Error))
		}
	})
	if cancelled() {
		return Result{Provider: "codex"}
	}
	if err != nil {
		res.Status, res.ErrorClass = StatusNotConnected, "cli_missing"
		return res
	}
	res = failed(stderr, tool.String(), connected, readOK)
	if res.Status == StatusOK {
		res.ConnectorID = id
	}
	return res
}
