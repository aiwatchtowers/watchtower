# Chat: claude.ai publishing and connectors

On the Claude provider the main chat can publish private pages, decks and documents to the owner's claude.ai account and use the account's claude.ai connectors. Reads run freely; a connector write waits for the owner's Approve. Contracts: CHAT-02, CHAT-03, CHAT-05 in [chat.md](../inventory/chat.md), AGENT-03 and AGENT-05 in [agent-actions.md](../inventory/agent-actions.md). Design: `docs/superpowers/specs/2026-10-16-chat-claude-ai-tools-design.md`. Recorded wire shapes (`internal/chat/testdata/claude_ai_probe.md` and the `claude_ai_*.jsonl` fixtures) win over that design. The connector as a source for Slack is in [slack-live.md](slack-live.md), the chat's ordinary built-ins and the sandbox of every chat in [chat-workbench-parity.md](chat-workbench-parity.md).

## Where it works

Only the warm main chat (`watchtower ai session --surface main`) on the `claude` provider. Embedded chats, pipelines, automations and the workbench MCP server keep `--strict-mcp-config`. Two exceptions load the connectors to read Slack only: `watchtower slack live probe` and an automation `agent()` of a `slack:live` recipe. Codex has no equivalent of publishing.

`chat.ClaudeAIAvailability` (`internal/chat/claudeai.go`) decides once per `ai session` process. The first match turns the tools off:

1. the organization's policy `AllowClaudeAITools` = false;
2. another provider, or another surface;
3. a child environment or stored key that moves the CLI off the claude.ai login: an API key, Bedrock, Vertex or Foundry (`claude.LoginOverride`). `CLAUDE_CODE_OAUTH_TOKEN` and an `ANTHROPIC_BASE_URL` gateway do not switch it off.

`resolveClaudeAI` (`cmd/ai_session_gate.go`) also needs the file sandbox. Then the child's init event must confirm the login: any `apiKeySource` but `"none"` marks the connector list unavailable for the session's life (`apiKeyUnavailableReason`). The environment passed in must be the child's whole environment, or an inherited key is missed.

## How the child starts

Compared with any other Claude chat (`claudeArgs`, `claudeEnv` in `internal/chat/claude_backend.go`), claude.ai mode:

- drops `--strict-mcp-config`, so the account's connectors load;
- adds `Artifact` to the built-ins (`ai.ClaudeAISessionBuiltinTools`). With the chat built-ins switched off the set is the small legacy one plus `Artifact` and `Write`;
- hides `mcp__claude_ai_<Token>` of every switched-off connector and every connector's sign-in tools;
- strips every `mcp__claude_ai_*` entry from `--allowedTools` (`withoutReservedAllowTokens`). Quick Connections refuse such names too. A pre-allowed tool never reaches the gate, so a local server with that name would pre-allow a real connector's write;
- sets `CLAUDE_CODE_ARTIFACT=1`, `CLAUDE_CODE_ARTIFACT_AUTO_OPEN=0` and `ENABLE_CLAUDEAI_MCP_SERVERS=1|0`. The last one is always set, so that an inherited value never beats the owner's switch.

### Why the sandbox is required

The CLI touches a path that the model chose *before* it asks the gate: it lists a `Write` target's folder, and stats or hashes an `Artifact` source. A touch in `~/Documents` would raise a macOS privacy prompt in Watchtower's name. So the child runs under `sandbox-exec` (`ChildSandbox`, `internal/chat/sandbox.go`), which refuses the guarded folders with `EPERM` and no prompt. Everything the child starts inherits it, MCP servers included.

Without a working sandbox (not macOS, no `sandbox-exec`, a home on a protected root, a profile that does not run) the tools are off with that reason, and a claude.ai backend refuses to spawn.

It is a deny-list of paths. Not caught: a volume mounted outside `/Volumes`, `/Network`, `/home` and `/net`, a Photos library outside `~/Pictures`, a hard link made earlier elsewhere. A folder class that Apple starts to guard later needs a new entry in `protectedHomeDirs`.

## The gate

Every `can_use_tool` request goes through `connectorpolicy.Policy.Decide` (pure, first match wins). Anything it does not know fails closed.

| Call | Verdict |
|---|---|
| `Write`, `Edit`, `Read` inside the publish dir | Allow |
| another built-in, or a file outside the publish dir | the chat's built-in table ([chat-workbench-parity.md](chat-workbench-parity.md)) |
| `Artifact` `publish` or `read` with any path outside the publish dir | Deny |
| `Artifact` `publish` to a `url` this session did not publish, or with `force` or a pin; `pin`, `unpin`, `delete` | Ask |
| any other `Artifact` `publish`; `list`, `open`, `quickstart`; `read` (without an `out_dir` it gets the publish dir) | Allow |
| a connector that is switched off, or not in the account's list after one refresh; any sign-in tool | Deny |
| a row of `overrides.go` (Claude Docs, Slack) | that row |
| a connector tool that is `readOnly` and not `destructive` | Allow |
| any other tool of a listed connector | Ask |

- A connector call counts only when the request's own server is `claude.ai X` and its token matches the tool name.
- **Claude Docs:** create, update and comment are free only inside a doc this session created (`OwnDoc`). These always ask: a share, a delete, a mention of anyone but the owner, a reply to a comment thread, a comment parent given as a bare id, a payload the policy cannot read, any other doc.
- Allow returns the request's own input byte for byte, because an `Artifact` input carries the CLI's hash pin. The one exception is an `Artifact` `read` without `out_dir`, where the gate fills it in (`UpdatedInput`). Deny sends its reason to the model. A malformed request is denied.

### Publish dir

`<chat work dir>/publish/<conversation id>-<pid>`, mode 0700, removed on `Close` (`internal/chat/publishdir.go`). The pid is there because the Desktop's and the hub's sessions of one conversation share the work dir, and each may remove only its own folder. `Check` reads the path's text and the entries inside the dir: `..`, a symlink, a hard link, a special file, another user's entry and a swapped level are refused. Only `ErrOutsidePublishDir` falls through to the built-in table; any other refusal is a denial.

## A connector write: one approval row

An Ask becomes an `agent_actions` row of the tool `claude_ai_connector_call` (`External`, `AlwaysAsk`, `AppliedBySession`; `internal/tools/connector_call.go`, `registry_session.go`). Only the session that proposed it can run it. Swift reads it by its class `connector_call` ([adding-a-harness.md](adding-a-harness.md)).

1. The gate commits the row (`ProposeSessionCall`; plain `Propose` refuses the tool), sends `tool_wait`, and polls every second for up to 15 minutes (`GateApprovalTimeout`; the prompt's number is pinned to it).
2. Approved: `ClaimSessionCall` moves it to `executing`, and the CLI gets the stored input, the owner's edits included. `FinishSessionCall` records `applied` or `failed`.
3. Rejected, timed out or stopped: denied. Approve and Stop race by conditional update, so exactly one wins.

- **Writers:** `session_token` names the `ai session` process. Every claim, finish, cancel and expire needs it; another process of the same conversation gets `ErrNotThisSession`. `actions approve` stops at `approved`, `actions apply` refuses the tool even with `--force`, and the Desktop offers no Retry.
- **A dead session's rows never run.** Before its first spawn a session runs `ExpireSessionCalls`. A row whose session still holds its lease is left alone, one whose lease is free is failed. When the lease cannot tell, the rows of its own conversation and other rows older than 20 minutes are failed. Texts: `session ended before approval`, or `session ended while the call ran; outcome unknown` for an executing one. An executing `builtin_tool_call` row gets `interrupted` instead, which is settled.
- **"Outcome unknown" waits on the owner:** the write may have happened, so the row counts on the Inbox badge until **Dismiss** (`actions dismiss <id>`, an AGENT-07 gesture, stamps `dismissed_at`; the status stays `failed`). Every other failed call is settled and never counts.
- A helper's call adds `Asked by: <description>` to the reason and waits on the helper's step ([unified-chat.md](unified-chat.md)).
- The Desktop card's status lines key off Go's reason texts (`TestGate_RowReasonTextsMatchTheCard`): change both together. Approve is offered only while the live session runs that row's turn. Bulk approve skips session calls.

## Connector list and switches

- After the spawn the backend asks `mcp_status` every second for up to 10 s, keeps the answer for the gate and writes `claude-ai-connectors.json` beside the database (0600, temp file and rename; contract at the top of `internal/chat/connectors.go`). A Claude main chat without the tools writes the unavailable form with its reason. Codex and Ollama chats, embedded chats and a failed publish dir leave the file alone.
- Config: `ai.claude_ai.connectors` (default true) and `ai.claude_ai.disabled_connectors` (display names, comma-separated). A change applies at the next session.
- **Settings → Profile → claude.ai tools** (`AssistantConnectorsSection`, `AssistantConnectorsModel`) shows `watchtower chat connectors --json` and writes the switches with `config set`. An unreadable file exits non-zero and the section keeps its last list. Its texts and switch keys come from the provider registry (`harness.ConnectorsCopy`).

## Prompt and events

- `claudeAIBlock` (`internal/chat/prompt_sections.go`) has four forms: on, connectors off, other provider, unavailable with its reason. Pages, decks and documents stay in-app artifacts; the chat publishes only when the owner asks for claude.ai.
- `tool_wait` is live only and always carries its four fields (`testdata/events_v2_tool_wait.jsonl`).
- A published page is a `tool_end` source of kind `claude_ai_published`: the first `https://claude.ai/…` link in the result that was not in the input. `PublishedLinkPartView` opens it only when the scheme is `https` and the host is exactly `claude.ai` (`PublishedLink`).

## Limits

- What a session published or created is remembered per process (`gate.own`). After an idle end or an app restart, updating an older page or doc asks.
- Sessions share one connector file, so one started before a switch change may write the older state until the next start.
- A connector whose name contains a comma cannot be switched off.
- Docs node ids are trusted through the session's own document. The publish result's format was never recorded, hence the "first new link" rule.
- A process that ends early can leave an empty publish folder behind.
- `ArtifactComments`, `ArtifactData` and `ArtifactCheck` stay hidden, and there is no Publish button in the app.
