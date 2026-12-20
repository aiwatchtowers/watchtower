# Personal target hierarchy — Move to in the Targets tab, agent management over `watchtower mcp --targets`

**Board:** #1320. **Size:** small (cut-down v1, ask #1308).

## Why

The owner has many flat personal targets (the Targets tab, `project_id IS NULL`) and wants them organised as a tree: a target acts as a folder for other targets. Today neither the owner nor an agent can do it:

- The Targets list already renders `parent_id` as an indented tree, but there is no way to move an existing target under another one. Only the AI "Suggest links" sheet can set a parent, one target at a time, and only when the AI proposes it.
- An external coding agent (Claude Code, Codex) reaches Watchtower through plain `watchtower mcp`, which is read-only by contract (DEV-01): `list_targets`/`get_target` only. It cannot move, rename, close or delete anything.
- CLI `watchtower targets update` has no `--parent` (only `create` has one).

Workbench boards are out of scope: they already have **Move to** on the card (#186) and `update_target` with `parent_id` on the workbench MCP. So is the in-app chat: it has its own Approve / Approve all.

## Goals

1. The owner moves a personal target under another one, or to the top level, from the Targets tab.
2. An external agent proposes a whole reorganisation — new folder targets, moves, renames, status, priority, tags, deletes — in **one call**. The owner sees it as **one** Inbox approval card and approves it once. It applies all-or-nothing.
3. `watchtower targets update <id> --parent N` (0 = top level).

## Non-goals / anti-goals

- No multi-parent. A target sits in at most one folder; "in two places" is a tag (`targets.tags`, already there).
- No drag-and-drop, no multi-select, no before→after tree rendering in v1 (text list of operations).
- No change to plain `watchtower mcp`: it stays read-only (DEV-01 untouched).
- No direct writes by an agent: every change waits for the owner's Approve (AGENT-01/07). Anti-goal: an agent reshaping the owner's targets without the owner seeing it.
- Workbench targets are never touched by the new tool (PROJ-01): every id in a batch must be a personal target.

## Approaches considered

- **(a) New mode `watchtower mcp --targets` — picked (ask #1308).** A writable connection like `--chat`, but its only write is recording `agent_actions` proposals for one tool. Plain mode keeps `query_only`. `integrate claude-code` registers it next to the plain server.
- (b) Let plain `watchtower mcp` record proposals. Less setup, but breaks DEV-01 "read-only forever" and its guard `TestDev06_PlainMCPStaysReadOnly`. Rejected.
- Per-operation tools (`move_target`, `rename_target`, …) each behind its own Approve: 150 moves = 150 cards. Rejected for the bulk case; a single change is the same batch tool with one operation.

## Design

### Tool `organize_targets` (`internal/tools/targets_organize.go`)

`AccessWrite`, `AlwaysAsk` (never `execute` trust, never applied without Approve), `Surfaces: ["targets"]` — a new surface constant `tools.TargetsSurface = "targets"`, mounted only by `watchtower mcp --targets`. Not a trust place (like `inbox`/`project`): `SetTrust` refuses it.

Args:

```json
{
  "reason": "one sentence for the owner",
  "ops": [
    {"op": "create",  "key": "hiring", "text": "Hiring", "intent": "", "priority": "medium",
     "parent_id": 0, "parent_key": "", "tags": ["team"]},
    {"op": "move",    "id": 12, "parent_id": 40},          // 0 = top level
    {"op": "move",    "id": 13, "parent_key": "hiring"},   // under a target created earlier in this batch
    {"op": "update",  "id": 14, "text": "...", "intent": "...", "priority": "high",
     "status": "todo|in_progress|blocked|done|dismissed", "tags": ["a","b"]},
    {"op": "delete",  "id": 15}
  ]
}
```

- At most 200 ops per call.
- `create` keys are unique in the call; `parent_key` names an earlier `create`.
- `update.tags` replaces the tag list; absent fields are unchanged.
- `status` never takes `in_review` (workbench-only by schema CHECK) or `snoozed`.

**Validate** (at propose time, read-only): every `id` exists and is a personal target (`project_id IS NULL`); no op touches a target deleted by an earlier op in the same batch; enums; text ≤ 200 runes; the final tree after all moves has no cycle (simulated in memory over the current parent map). A failure is a `ValidationError` naming the op index, with no row written.

**Execute** (after Approve): one write transaction (`BEGIN IMMEDIATE`), ops in order, re-checking existence and cycles against the live rows (the tree may have changed since propose); any failure rolls back everything and the row lands `failed` with the op index in the error. Parent progress is recomputed for every old and new parent touched, as `db.UpdateTarget` does today (needs a Tx variant, e.g. `MoveTargetTx`, reusing `checkParentCycle`). Delete uses the existing delete path (children move to the top level by `ON DELETE SET NULL`, as today). Status writes go through `UpdateTargetStatusAsTx` with actor `agent`. Result: created ids by key, counts per op kind.

### Approval card text

`inboxfeed.ApprovalTextOf` gets a case for `organize_targets`: title "Reorganise targets (N changes)", body = the reason plus one line per op, targets named by `#id text` (e.g. `#12 Offer letter → under #40 Hiring`, `create "Hiring" at top level`, `delete #15 Old idea`), clipped by the existing rules. Desktop and phone render it through the existing approval card; no new Swift view.

### `watchtower mcp --targets`

- New flag in `cmd/mcp.go`. Like `--chat`, skips `SetReadOnly` and takes the owner-write busy timeout; mounts every plain read tool plus `organize_targets` only; proposals bind with `Surface: "targets"`, no conversation (`ContextType` empty).
- Refused together with `--chat`, `--workbench`, `--connect` and the automation flags.
- `watchtower integrate claude-code` also registers `watchtower-targets -- watchtower mcp --targets` (and `--remove` takes it out).
- The read tools on this connection must not write: extend AGENT-06's guard to run `readOnlyGuardCalls` on a `--targets` connection (asserting it is writable first).

### Targets tab: Move to

In `TargetsListView`'s row context menu, under the status items: **Move to ▸** listing the open personal targets (excluding the row itself and its descendants), plus **Move to Top Level** when it has a parent. The write goes through the same Go path the Desktop uses for other target edits (tower command if one exists for targets, else `TargetsViewModel`'s current writer), with the cycle check. The list reloads; the tree already renders.

### CLI

`watchtower targets update <id> --parent N` (`0` = top level), cycle-checked, refused for a workbench target.

## Contracts

- **DEV-01:** unchanged; its scope note gains one line — `--targets` is not the plain surface.
- **AGENT-01/03/06/07:** a new writable mode. `organize_targets` is `AlwaysAsk`; the mode writes only `agent_actions` rows; read tools on it are guarded. New inventory entry in `docs/inventory/agent-actions.md` for the `--targets` mode (amendment approved in ask #1308).
- **PROJ-01:** the tool refuses any workbench target id.

## Decisions

- Personal targets only, not workbench boards — conversation.
- In two places = a tag, not a second parent — conversation.
- In-app chat is out of scope (it has Approve all) — conversation.
- Every agent change behind the owner's Approve — conversation.
- Cut-down v1 (batch tool + Move to + CLI `--parent`; no drag-and-drop, multi-select or tree diff) — ask #1308.
- Separate mode `watchtower mcp --targets`; plain `watchtower mcp` stays read-only — ask #1308.

## Left to the builder

- Exact Tx helper names and where the batch executor lives (`internal/targets` vs `internal/tools`).
- Whether the Desktop Move to goes through an existing tower command or a new `targets.move` one.
- Guide page update (`docs/guide/`) for Move to and the `--targets` server; feature note line in `docs/features/README.md`.
