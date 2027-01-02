# The MCP server

`watchtower mcp` serves Watchtower's data and actions over the Model Context Protocol, on stdio. One binary serves very different callers: an outside agent, a workbench session, the app's own chats, an automation. The flags choose the mode, and the mode decides what can be written.

How a user connects Claude Code, Codex or another client is in the [guide](../guide/features/claude-code-integration.md). What a coding agent gets on top, the skills, is in [developer-surface.md](developer-surface.md).

## Modes

| Flags | For | Writes |
|---|---|---|
| none | Any MCP client | Nothing. The database handle is `query_only` (DEV-01). |
| `--targets` | An agent that manages the owner's personal targets | Proposals only: `create_personal_targets`, `update_personal_target`, `delete_personal_target`. Each waits for **Approve** (AGENT-08) |
| `--workbench N [--agent <kind>]` | A session in a workbench folder | Workbench tools apply at once, only to workbench N, with an `agent_actions` row. Tools that act outside Watchtower, such as `send_slack_message`, stay proposals (DEV-06) |
| `--chat --surface <surface>` | The app's own chats | Proposals, tied to a turn and a conversation. A tool whose trust is `execute` is applied at once; tools that act outside Watchtower and `AlwaysAsk` tools always ask |
| `--chat --surface automation --automation-run N --automation-tools …` | The `agent()` call of a running automation | The recipe chooses the tools; every write is a pending proposal ([automations.md](automations.md)) |
| `--connect <service>` | The connect assistant ([agent-connect.md](agent-connect.md)) | No database and no config. Calls go to the app over a socket |
| `--read-folder <path>`, with `--folder-only` or not | A chat that reads a folder | Nothing. Adds `folder_list`, `folder_search` and `folder_read`; with `--folder-only` there is nothing else, and no database |

With `memory.retrieve.recall_compare` on, `memory_recall` writes comparison rows through a second handle in every mode but an automation run.

`watchtower integrate claude-code` registers the modes meant for outside clients. Do not register `--chat` or `--connect` by hand: they trust the app that starts them.

Other flags: `--db-path`, `--workspace`, `--ready-file` (a file made once the client has finished its handshake). The app passes more flags with `--chat`; `cmd/mcp.go` lists them.

The server applies pending migrations when it opens the database, before it becomes read-only.

## Where tools come from

There is one registry, `internal/tools`. The MCP server, the built-in loop for Ollama and the `watchtower tools` command all use it, so a tool is written once. `internal/mcp/server.go` (`NewServer`) mounts it:

- the read tools of `tools.NewReadRegistry`;
- the tools that need more than the database (`DependentReadTools`): `memory_*` and `load_skill`. They are always there; without a memory vault or a skills folder they answer that it is not available;
- write tools, only when the mode passes a registry that has them (`WithRegistry`).

To see the tools, ask the product, not a list in a document: `watchtower tools list`. It starts the same server inside its own process (`internal/mcp/local.go`), in the plain read-only mode, so the write tools of the other modes are not in it. How a write becomes a proposal, a card and then exactly one action is in [agent-actions.md](agent-actions.md).

## What guards a call

| Guard | What it does |
|---|---|
| Mode | Chooses which tools exist. A write tool that is not mounted cannot be called |
| `SetReadOnly` | In plain mode SQLite refuses a write, whatever a tool does |
| Read budget (READ-01) | Limits how much company data one session can read, and logs it. A session is a terminal session, a chat conversation, an automation run, or else the server process ([bulk-read-limits.md](bulk-read-limits.md)) |
| Hidden sources | Raw text of sources marked On This Mac Only is left out ([local-only-raw-data.md](local-only-raw-data.md)) |
| Surface | A tool names the chat surfaces it is for (`Surfaces`); a narrow surface (`NarrowSurface`) gets only its own tools ([chat-workbench-parity.md](chat-workbench-parity.md)) |
| Tool filter | `--targets` and `--surface automation` mount only the tools that the mode or the recipe admits (`WithToolFilter`) |

## Serving and stopping

`internal/mcp/serve.go`, on top of `modelcontextprotocol/go-sdk`.

- When the client leaves, calls that wait for the owner and folder reads are cancelled at once. Other calls finish, so that a write is not cut in half.
- On a stop signal running calls get 5 s, and then 2 s more to end.
- JSON-RPC batches are refused from protocol 2025-06-18 on, which removed them.

## Code

| Path | Holds |
|---|---|
| `cmd/mcp.go`, `cmd/mcp_folder.go` | Flags, the checks between them, one function per mode |
| `internal/mcp/` | The server, serving, the in-process client |
| `internal/tools/` | The registry and every tool |
| `internal/connectmcp/` | The connect assistant's server |
| `cmd/tools.go` | `watchtower tools` |

Contracts: DEV-01 and DEV-06 in [dev-surface.md](../inventory/dev-surface.md); AGENT-02, AGENT-08 and READ-01 in [agent-actions.md](../inventory/agent-actions.md).

## Limits

- Only stdio. There is no network port.
- One server serves one workspace: for another one, register a second server with `--workspace`.
- Read tools answer from what the daemon has stored, so they are as fresh as the last sync.
