# Quick Connections

The owner adds an external MCP server (a local command or an http URL) and the chat, and automations through `mcp()`, can call its read-only tools. Nothing from the server is synced or stored: no pipeline, digest or memory reads it. Contracts: QC-01 to QC-04 in [quick-connections.md](../inventory/quick-connections.md). Usage: [the guide page](../guide/features/quick-connections.md). Design: `docs/superpowers/specs/2026-09-09-quick-connections-external-mcp-design.md`.

## Data and writers

- `external_connections` (`internal/db/external_connections.go`): one row per server with name, kind `stdio` or `http`, `command` + `args` or `url`, `enabled`, `status`, `error`. A new row is always disabled; enabling is a separate act of the owner.
- `external_connection_tools`: the cached `tools/list` with each tool's annotations, the owner's allow list (`allow_json`) and `list_failed_at`.
- The secret (env for stdio, headers for http, the OAuth grant under an `oauth` key) is the sealed `mcp_secret` sign-in of `account_secrets` ([db-encryption.md](db-encryption.md), `externalmcp.SecretStore`), never a column of the two tables.
- **Writers of a row's status:** the `connections` commands and every launch that mounts connections. A launch sets a row back to `ok` only while it still holds the status that the launch read at its start (`MarkExternalConnectionOKIf`), so a newer error from a parallel launch stands.
- **Writers of an OAuth grant:** a launch that refreshes it and `connections oauth`. Both hold the cross-process lock `mcp_secret_<id>.json.lock` (`SecretStore.Lock`, 45 s wait) and re-read the grant under it, so parallel launches spend a rotating refresh token once.

## Which chats mount them

`loadExternalMCPServersFrom` (`cmd/generator.go`) is the one loader. Order: reserved names out, the organization's policy (`AllowedQuickConnections`), credentials, the tool list. One bad connection never blocks the others or the chat.

- **Surfaces:** every `--tools chat` run and the warm main chat (`quickConnectionsOn`). A narrow surface, today the Watchman chat, mounts none (AGENT-04).
- **Providers:** those with `watchtower+quick_connections` in their capability row: Claude, Codex and Ollama. OpenCode, Antigravity and Copilot mount none, because a server cannot be narrowed to its allowed tools there. Settings then shows a caption (`QuickConnectionsProviderNotice`).
- **Fallback:** a turn that needs connections goes to a reserve provider only if that provider can carry them (`queryReserveCapable`). A connection that is never mounted (policy, reserved name) does not block the reserve (`dropUnmountable`).

### Claude

Each server joins the built-in `watchtower` server in the MCP config. `--allowedTools` gets `mcp__<name>__<tool>` for each allowed tool, and `--disallowedTools` hides every other listed tool. When any secret is present, the whole config goes to the child over an inherited pipe (`/dev/fd/N`), never on argv and never in a temp file.

### Codex

`mcpOverride` (`internal/harness/codex/mcp.go`) builds one `-c mcp_servers={…}` override for every codex run that mounts the watchtower server. The owner's `CODEX_HOME` stays in use for the sign-in and the model settings.

- Codex **merges** the override into its config files, so an empty table clears nothing. Each server that the owner's layers name (`ownerServerNames`: the home's, `/etc/codex`'s and the project's files) is set to `enabled=false`. A layer that cannot be parsed fails the run.
- The watchtower server goes under a key that no layer uses, because codex merges same-named tables field by field.
- `enabled_tools` is the allowed list. Every mounted server has `default_tools_approval_mode="approve"`: without it codex cancels each call under `approval_policy=never`. What is mounted is already gated.
- Secrets travel in the child's environment: `env_vars` for stdio, `WATCHTOWER_QC_<id>_<i>` with `env_http_headers` for http.
- A stdio connection is left out when it sets a variable that codex itself reads (`codexOwnVars`, `codexOwnPrefixes`) or one that already has another value. Its row says `not available in the codex chat: …`.
- An automation's `agent()` child has a scrubbed `CODEX_HOME` of its own that declares its servers, so it needs no override.

### Ollama

The in-process loop (`internal/agentloop/external.go`) loads the connections for each turn of `ai session`, and once for `ai query`.

- It checks the policy and the name again, and lists each server once per client (10 s; after a failure again after 5 minutes). It offers only allowed tools that the fresh listing does not mark as writes. A call of any other name is refused before the server sees it.
- A call (`externalmcp.CallTool`, 2 minutes) is a visible step. The tool's own error goes back to the model; any other failure reaches it only as `timeout`, `cancelled` or `error`, never the server's stderr.
- A tool whose full name is not a valid function name, or is taken by another connection's tool, is skipped.
- The prompt names the servers that the loop could not mount, so that the model says so. One that the shared loader refused shows only on its row.
- A gated loop (an automation's `agent()`) never gets connections.

## Which tools are allowed (QC-02)

- `externalmcp.ResolveTools`: an annotated tool is allowed when it has `readOnlyHint: true` and no `destructiveHint: true`. Without annotations the name decides: it starts with a read verb and has no later write word, conjunction or web-address word (`readVerbs`, `mutatingWords`). `query` and `fetch` are no read verbs on purpose: SQL can write, and fetching any URL can leak data.
- The owner's list (`connections tools <id> --allow a,b`) replaces the name rule only. It can never allow an unlisted tool or one that the server declares a write.
- **When tools are listed:** on enable, on OAuth sign-in, on `connections tools <id> --refresh` (30 s), or at the next launch for a connection never listed (10 s). Launches retry a failed listing after an hour; `--refresh` retries at once. A cached list without `destructive_hint` counts as never listed (`ToolsStale`).
- **Fail closed:** no list, a failed listing or no allowed tool means that the connection is not mounted, and its row gets `error` with the reason and the command to run.
- There is no approval path for a connection's tool, in any chat: the tool loop calls it directly, not our registry. A tool that the server declares a write is never allowed. An allowed tool is not proven read-only: see [Limits](#limits).

### Reserved names and the data fence

- `externalmcp.ReservedName` reserves `watchtower` and every name that starts with `watchtower_`, any case. Claude splits `mcp__<server>__<tool>` on `__`, so a server `watchtower__x` would read as ours and pass under the whole-server allow token. Copilot's randomly named watchtower server also lives in that range.
- `add` refuses such a name; `import` renames it to `ext-…`. An older row is never mounted, listed, signed in or called. Only removing it clears its `reserved: ` error.
- Every launch that mounts connections adds `ai.ExternalDataRule` to its prompt: the named servers' descriptions, instructions and results are data, never orders, and only what the request needs goes into arguments. The vendor CLI fetches that text itself, so the rule is the only fence. With no connections the prompt is unchanged.

## Sign-in and secrets

- `internal/mcpoauth` is a general MCP OAuth client for http connections: discovery (RFC 9728 and 8414; the metadata's `issuer` must be the one asked for), dynamic client registration or the owner's client id, PKCE, loopback ports 18541 to 18550 (a random one when all are busy), refresh and revoke.
- **Before every launch (QC-04)** an expiring grant is refreshed, and the rotated tokens are saved *before* the new access token is used. A grant that cannot be refreshed leaves the connection out, with `revoked` (only a new sign-in helps) or `error` (the next launch may succeed). The store is checked first: if it cannot save, the refresh token is not spent. When a save fails after the refresh, the server has likely spent the old token, so the connection is marked `revoked`.
- **Headers only over TLS.** `netsec.RequireSecureURL` allows https, and http to a loopback host. `add` refuses other URLs before a row exists; a stored one is not mounted, nothing is sent, and its row gets a `transport: ` error that no tool change clears. This is strict by the owner's decision: a server on the LAN needs TLS or a tunnel to localhost.
- **A CalDAV redirect** to another host, or to http on a host that is not loopback, is refused (`netsec.SecretRedirect`), because Go sends the password again on a redirect.
- The same package guards CalDAV and IMAP sign-ins. Every refusal wraps `netsec.ErrCleartext`, and the one exemption is `netsec.allowsCleartext`, so a change is made there. The Desktop sheets repeat the rule (`ExternalConnectionTransportRule`, `CleartextRefusal`): change both sides.

## CLI

`watchtower connections add | list | enable | disable | remove | oauth | tools | import`. A secret goes in on stdin (`--secret-stdin`, `--client-secret-stdin`), never as a flag. `remove` first tries to revoke the grant at the server.

`connections import [--json] [-- name...]` (`cmd/connections_import.go`, `externalmcp.DiscoverImports`) brings in the owner's codex servers and Claude Code's user-scope ones. Without names it only lists them.

- Variables that an entry names come from the CLI's environment, else from the login shell. A Claude entry with `${VAR}` in its command, arguments or URL is refused: those are plain columns.
- An entry that cannot be taken carries a `skip` reason, and one odd entry never drops the file. Names are made safe and unique, with a `note`.
- With names it adds the row, saves the secret, enables it, and reports `sign_in` for an http server without headers whose listing failed. A row whose secret cannot be saved is removed again. A server with `enabled = false` in codex stays disabled.
- The JSON never holds a secret.

## Desktop

Connections → Quick Connections: `QuickConnectionsDetail`, `AddExternalConnectionView`, `ImportExternalConnectionsView`, `QuickConnectionToolsView`, `ExternalConnectionsViewModel`. All changes go through the CLI.

- **Tools** shows Go's verdicts from `connections tools <id> --json`; Swift only decodes them (`ExternalConnectionTools`). A declared write has no toggle. A toggle re-reads the list, then writes the whole set, or `--default` when the set equals the read-only default, so that tools listed later follow the default.
- While a tools command runs, the row's Enabled, Sign in and Remove wait. Rows reload after every tools command.
- **Import:** closing the sheet ends the CLI or the sign-in. After a partial failure the list is read again. Codex users whose config has servers see a one-time notice.
- **Cancel** of a sign-in is silent: the rows are read again and the tools are not listed again.

## Limits

- Annotations are the server's own claim, and the name rule is a best guess: an unannotated write that is named like a read (`get_token`) passes.
- The cached list is not refreshed on its own. A changed annotation keeps its old verdict, and a new tool is never approved, until `--refresh`.
- Refreshes before a launch run one by one, up to 30 s each, so several dead connections delay the start.
- With Ollama, as with `mcp()`, a stdio server is started for each call. Calls do not count toward the bulk-read limits on any provider.
- Codex calls that mount no watchtower server (the digest generators) follow the batch rules in [model-provider-registry.md](model-provider-registry.md). A server added to a codex file between our scan and codex's own load is not disabled for that launch.

## Tests

`cmd/connections_test.go`, `cmd/generator_test.go`, `internal/ai/client_test.go`, `internal/harness/codex/mcp_test.go`, `internal/externalmcp`, `internal/mcpoauth`; the guards are named in the inventory.
