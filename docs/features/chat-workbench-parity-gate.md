# Chat permission gate

Decides which Claude Code built-in calls a chat may make without asking, which need the owner's card, and which are refused. Part of [chat-workbench-parity.md](chat-workbench-parity.md). User view: [AI chat permissions](../guide/features/ai-chat-permissions.md).

Specs: [the gate](../superpowers/specs/2026-12-03-chat-workbench-parity-design.md), [Bash lines](../superpowers/specs/2026-12-12-chat-gate-compound-bash-design.md), [compact cards](../superpowers/specs/2026-12-06-chat-compact-action-cards-design.md).

Code: `internal/chat/connectorpolicy` (the decision), `internal/chat/gate.go` and `cmd/ai_session_gate.go` (the card and its row), `internal/chatsandbox` (paths and secrets), `internal/shellread` (reading one command), `internal/tools/builtin_tool_call.go`.

## How a call is decided

- Claude provider only (`providers.CapsOf(...).ChatGate`). Every chat child, warm or one-shot, runs with `--permission-prompt-tool stdio`, and both share `connectorpolicy.Decide`.
- The set is `ai.ChatBuiltinTools`; claude.ai mode adds `Artifact`. Anything outside it is denied. `ai.chatBuiltinsOn` is the switch that turns the built-ins off.

| Tool | Decision |
| --- | --- |
| `ToolSearch`, `WebSearch`, `TodoWrite`, `Agent` | no card (`chatPreAllowed`); a sub-agent's own calls still reach the gate |
| `Read`, `Grep`, `Glob`, `LS` | no card inside the chat's folder or its own `chat-work` folder; a card elsewhere |
| `Edit`, `Write`, `NotebookEdit` | no card inside its own `chat-work/<id>`; a card in the workbench folder; a card with no **Allow always** elsewhere |
| `Skill` | a card; the rule is for that exact skill; a call with no name is denied |
| `Bash`, `BashOutput`, `KillShell`, `WebFetch` | a card, unless a rule matches |

- **Allow always** on a read covers the path's folder. It is never offered for `/`, a folder directly under it, a home, `~/Documents`, `~/Desktop`, `~/Downloads`, or a folder that holds a secret.
- An edit that touches `.git`, `.claude`, `.mcp.json`, `.vscode` or `.idea` always gets a card and never a rule.
- A read of a file with more than one hard link gets a card with no rule: it may be another name of a secret.
- WebFetch rules are per punycoded host. No rule for an IP address, a numeric host, `localhost`, `*.local`, `*.internal`, a one-label host or a port that is not the default.

## Secrets

- One table with two kinds (`secretSpecs` in `internal/chatsandbox/secrets.go`), expanded under each home of the account and its resolved spelling.
- **Sandbox-denied:** `.ssh`, `.aws`, `.gnupg`, `.netrc`, `.config/gh`, `.docker/config.json`, `.kube`.
- **Gate-denied**, because the chat's own processes need them: Watchtower's config, data and Application Support folders (except the chat's own `chat-work/<id>`), Claude's and Codex's credential files, `Library/Keychains`.
- A file tool that names either is denied. A Bash command that names either gets a marked card, with no **Allow always**, and no rule matches it.
- `chatsandbox.Walk` resolves a path physically: real `..`, symlinks up to 40 hops, firmlink spelling folded. A protected component or a dangling link is refused.
- Secrets match without regard to case, grants exactly.

## The card

- `builtin_tool_call` is AccessWrite, External, AlwaysAsk, `AppliedBySession` and NoRetry, on all chat surfaces. `ChatAgentAction.sessionAppliedTools` keeps it out of **Approve all** and Retry.
- It waits 15 minutes (`GateApprovalTimeout`). Then the CLI gets a denial and the row is `rejected`; the card says **Expired**.
- A clipped call never hides that: it always has **Show all** (AGENT-07). A call clipped on its way to the phone offers no Allow there. Go refuses an edited approve of this row.
- The Mac orders Deny, Allow always, Allow; the phone stacks Allow, Allow always, Deny, and needs the `permissions` grant.
- On a final reply the feed folds settled cards (applied, rejected, failed) into the steps part as rows (`ChatFeedLayout.fold`, `ActionHeadline`). A running reply folds nothing (CHAT-02), nor does a card the Mac marked for review. Swift only; Go's part order does not change.
- Embedded panels draw the same cards (`feedDrawsActionCards`). Chats kept in memory have no feed.
- A helper's card is the chat's and ends with **Asked by** and the helper's task. The asker never reaches the policy or a rule.

## Allow always

- A rule is a row in `chat_tool_rules` (`tool`, `pattern`). It has no folder: it applies in every chat of this database, and the path checks run on each call.
- **Only an owner's press writes one:** `watchtower actions approve <id> --args-sha256 <sha> --always`, or the phone's and the Inbox's press with `always: true`. It is saved in the approve's own transaction (`Registry.ApproveSeenAlways`), pinned to the digest the owner saw. A stale digest or a card without a rule saves nothing.
- If the rule cannot be saved, the call is still approved once and the card says so (`rule_error`).
- The Settings list and Remove use `watchtower chat-rules list|remove`. There is no verb that adds a rule, and the Desktop never writes the table.

## Bash rules

- `connectorpolicy` splits a line at top-level `&&`, `||`, `;` and `|` into at most 8 parts. The line runs without a card when every part has a rule. `shellread.Simple` still reads one simple command; Watchman's hard limits use the same code, so do not widen it.
- **Unreadable, so always a card with no rule:** a backtick, `$(`, `${`, a heredoc, an expansion, a newline, and any redirect except `>/dev/null`, `1>/dev/null`, `2>/dev/null` and `2>&1`.
- After a `|` only `cat head tail wc grep jq` can have a rule.
- A leading `cd X` sets the folder for the later parts and is never a rule. It needs `&&` after it, later separators may be only `&&` and `|`, and X must be inside the chat's folders, or under an owner's Read rule, and then every later part must be read-only.

| Kind (exact lowercase names in `builtin.go`) | A rule covers |
| --- | --- |
| `subcommandPrograms` (`git`, `go`, `gh`, `npm`, `make`, `docker`, …) | one subcommand: `git log` |
| `plainPrograms` (`ls`, `cat`, `grep`, `rg`, `jq`, `mkdir`, …) | the program |
| `hostPrograms` (`curl`, `wget`) | one host: `curl example.com` |

- **Never a rule:** programs that delete, move or pack (`rm`, `mv`, `cp`, `chmod`, `ln`, `tar`, …), `watchtower`, `pushd` and `popd`, a program named by a path, `go run`, interpreters, wrappers (`sh`, `env`, `sudo`, `xargs`), a flag or a path as the subcommand, `@file` and `file:` operands.
- Options that run a program keep a part off a rule (`refusedOptions`: `rg --pre`, `fd -x`, `sort --compress-program`, `git grep -O`).
- One press saves one rule for each pattern still missing (`AlwaysKeys`), all in the approve's transaction; the label names them.
- **A line that changes files and has another part with an argument gets no Allow always** (`canWrite`: neither in `readOnlyPrograms` nor in `nonWriters`; a `head` or `tail` line count is no argument). Otherwise a ruled read could ride along with a change.
- Every word is checked as a path. All candidates must be inside the chat's folders; a part of `readOnlyPrograms` may also reach a folder under an owner's Read rule.
- Under a Read rule, options that walk past the folder are refused (`walkOption`), `diff` has a strict list of options and takes regular files only, and git has repository checks (`gitPastRule`). Read rules come only from a Read card.

### curl and wget

- Both have a strict option list; read it in `builtin.go` before you change it. Any other option, `--`, `@` in a word that is not the URL, a `Host` header, a proxy variable, a curlrc or wgetrc, or no home gives a card with no rule. `-q` / `--disable` first (curl) or `--no-config` (wget) lifts the rc-file refusal. wget must start with `--max-redirect=0`.
- A rule covers everything the listed options allow on that host, sending data and writing the output file included.
- A URL with `?`, `&` or `#` is never read, so such a line asks every time.

### Code that a ruled program runs

- A ruled program may run code that the repository names: `make` runs the Makefile, `git log` uses the repository's git config and in a partial clone may fetch a missing object. This is accepted, not blocked: a rule trusts what the program runs from the chat's folders. The label says "Allow any “…” command always".

## Browser verbs

- In the main chat one plain `watchtower browser <verb>` line (`open`, `read`, `act`, `eval`, `screenshot`, `login`) runs without a card (`browserCall`). The owner's grant is the permission: [agent-browser.md](agent-browser.md).
- The program must be the running binary (a bare `watchtower` is replaced by its quoted path), the child carries its conversation id, no word names a secret, and the flags are only `--json --mode --find --offset --max-chars`.
- After the verb a word may be one pair of single quotes around printable text. The tests run each allowed line through real zsh and bash.
- Anything else, the owner's verbs (`enable`, `disable`, `status`, `log`) included, gets the usual card.

## Liveness leases

- Every gated run holds an exclusive flock on `<db dir>/chat-leases/<db file name>/<token>.lock`. A leftover file is free.
- A gate start sweeps the open rows (`ExpireSessionCalls`). A held lease keeps the row. A free one expires it at once: a pending row expires, an executing one becomes `failed: interrupted` and never runs again.
- Only when liveness is unknown (no token, no lease file) age decides: the same conversation's rows at any age, another's after 20 minutes. A lease that cannot be checked keeps its rows.

## Who writes what

| Data | Writers | Who wins |
| --- | --- | --- |
| a `builtin_tool_call` row in `agent_actions` | the gate, the owner's press, the timeout, the sweeps, the chat process | each step is a conditional `UPDATE`; the first wins, the loser sees "expired" or "already answered" |
| `chat_tool_rules` | the owner's press, Remove in Settings | adding is idempotent; the last statement wins; a removed rule stops at the next call |

## Limits

- Path checks are made at decision time. A symlink created before the CLI's access is not seen, but the sandbox still denies its list.
- A Grep or Glob over a folder, and a ruled `cat`, read a hard-linked file without the extra card.
- A Bash command that the owner approves can read the gate-denied secrets; the card marks it. WebSearch, Quick Connections and approved writes can carry text out.
- A background sub-agent's request that arrives after the turn's `result` is refused: there is no card for it.
- A card whose stored output is exactly "stopped" or "interrupted" can show that word as its state.

## Tests

- `internal/chat/connectorpolicy`: `TestBashRules_…`, `TestBashRule_UnreadableNeverMatches`, `TestBashRules_CompoundBrowserVerb…`.
- `TestAllowedTools_NeverPreAllowsGatedTools`, `TestBuiltinGate_TimeoutDenies`, `TestBuiltinCall_…` (`TestBuiltinCall_OrphanExpiredAtStart`, `TestBuiltinCall_InterruptedNeverRetried`), `TestAllowAlways_RuleWriteFailureStillAllowsOnce`.
- Swift: `BuiltinCallCardTests`, `BuiltinCallProposalTests`, `ChatToolRulesSettingsTests`, `MacBuiltinCallRowTests`.
- `TestChatGate_Live…` use a real CLI and are opt-in.
