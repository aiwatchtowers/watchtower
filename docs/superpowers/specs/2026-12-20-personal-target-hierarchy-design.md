# Personal target hierarchy — Move to in the Targets tab, agent management over `watchtower mcp --targets`

**Board:** #1320. **Size:** small (cut-down v1, ask #1308; plain tools instead of a batch tool, conversation 2026-12-20).

## Why

The owner has many flat personal targets (the Targets tab, `project_id IS NULL`) and wants them organised as a tree: a target acts as a folder for other targets. Today neither the owner nor an agent can do it:

- The Targets list already renders `parent_id` as an indented tree, but there is no way to move an existing target under another one. Only the AI "Suggest links" sheet can set a parent, one target at a time, when the AI proposes it.
- An external coding agent (Claude Code, Codex) reaches Watchtower through plain `watchtower mcp`, which is read-only by contract (DEV-01): `list_targets`/`get_target` only. It cannot create, move, rename, close or delete anything. `create_target` exists only in the in-app chat, top level only.
- CLI `watchtower targets update` has no `--parent` (only `create` has one).

Workbench boards are out of scope: they already have **Move to** on the card (#186) and `update_target` with `parent_id` on the workbench MCP. So is the in-app chat (it has its own Approve all).

## Goals

1. The owner moves a personal target under another one, or to the top level, from the Targets tab.
2. An external agent has full management of personal targets through ordinary tools — create, update (incl. moving), delete — each change behind the owner's Approve.
3. The owner approves a pile of such changes at once with **Approve all** in the Inbox.
4. `watchtower targets update <id> --parent N` (0 = top level).

## Non-goals / anti-goals

- No multi-parent. A target sits in at most one folder; "in two places" is a tag (`targets.tags`, already there).
- No drag-and-drop or multi-select in the Targets tab in v1.
- No change to plain `watchtower mcp`: it stays read-only (DEV-01 untouched).
- No direct writes by an agent: every change waits for the owner's Approve (AGENT-01/07). Anti-goal: an agent reshaping the owner's targets without the owner seeing it.
- Workbench targets are never touched by the new tools (PROJ-01).
- Approve all on the phone: not in v1 (the phone approves card by card, as today).

## Approaches considered

- **Separate mode `watchtower mcp --targets` — picked (ask #1308).** A writable connection like `--chat`, whose only write is recording `agent_actions` proposals. Plain mode keeps `query_only`.
- Let plain `watchtower mcp` record proposals: breaks DEV-01 "read-only forever" and its guard `TestDev06_PlainMCPStaysReadOnly`. Rejected (ask #1308).
- One batch tool with its own operation format (`organize_targets`): rejected by the owner as needless complexity — the agent gets the same kind of tools as on a workbench board.
- Approve without Approve all (one tap per card) or no Approve at all: rejected; the owner wants Approve, and a reorganisation is dozens of calls.

## Design

### Tools (`internal/tools/personal_targets.go`)

Three write tools, `AccessWrite`, `AlwaysAsk` (never `execute` trust; never applied without Approve), `Surfaces: ["targets"]` — a new surface `tools.TargetsSurface = "targets"`, mounted only by `watchtower mcp --targets`; not a trust place (`SetTrust` refuses it, like `inbox` and `project`). Names differ from the workbench ones because the registry keys tools by name:

- **`create_personal_targets`** — `items[]` of `{key?, text, intent?, priority?, tags?, due?, parent_id?, parent_key?, move_ids?}`, at most 100 per call, all-or-nothing. `parent_key` nests under an earlier item of the call; `move_ids` lists existing personal targets to move under the new one. This is what lets an agent create a folder and fill it in one proposal, without waiting for the new id.
- **`update_personal_target`** — `{target_id, text?, intent?, priority?, status?, tags?, due?, parent_id?}`. `parent_id` 0 = top level. `status` is one of todo, in_progress, blocked, done, dismissed (never `in_review` or `snoozed`). `tags` replaces the list.
- **`delete_personal_target`** — `{target_id}`. Its children move to the top level (`ON DELETE SET NULL`, as the Desktop's Delete does today).

Every tool takes a one-sentence `reason`, shown on the card.

**Validate** (at propose, read-only): every id exists and is a personal target (`project_id IS NULL`); enums; text ≤ 200 runes; a move never puts a target under itself or its own descendant (`checkParentCycle`). Failure = a `ValidationError`, no row.

**Execute** (after Approve): one write transaction; existence and cycles are re-checked against the live rows, because the tree may have changed since the proposal (an earlier card of the same pile may have applied). Parent progress is recomputed for every old and new parent, as `db.UpdateTarget` does today (needs a Tx variant reusing `checkParentCycle`). Status writes go through `UpdateTargetStatusAsTx` with actor `agent`. `create_personal_targets` returns the created ids by key.

`--targets` also mounts the read tool `get_action`, so the agent can see whether its proposals were approved and read the created ids before the next step.

### `watchtower mcp --targets`

- New flag in `cmd/mcp.go`. Like `--chat`: skips `SetReadOnly`, takes the owner-write busy timeout, mounts every plain read tool plus the three write tools and `get_action`. Proposals bind with `Surface: "targets"` and no conversation.
- Refused together with `--chat`, `--workbench`, `--connect` and the automation flags.
- `watchtower integrate claude-code` also registers `watchtower-targets -- watchtower mcp --targets` (`--remove` takes it out).
- AGENT-06's guard extended: the read tools on a `--targets` connection write nothing (asserting it is writable first).

### Inbox: cards and Approve all

- `inboxfeed.ApprovalTextOf` gets a case per tool: "Move #12 Offer letter under #40 Hiring", "Create 3 targets under #40 Hiring", "Delete #15 Old idea", "Rename #14 …", with the reason. Desktop and phone render it through the existing approval card.
- **Approve all:** in Needs approval, when two or more `targets`-surface proposals are pending, the Mac shows one **Approve all (N)** button above them. It approves and applies them in the order they were proposed (oldest first), through the same owner-only path a single Approve uses (`inbox.act` approval, AGENT-07). Each row's own args hash is checked as today. A row that fails stops nothing: the others still apply; the failed one stays with its error and Retry/Reject, and the button reports "N applied, M failed".
- Implementation choice left to the builder: a new `inbox.act` verb `approve_all` taking the ids and their args hashes, or the client calling `approve` per row. The server-side verb is preferred (one owner gesture, one round trip), and must apply in proposal order.

### Targets tab: Move to

In `TargetsListView`'s row context menu: **Move to ▸** listing the open personal targets (excluding the row itself and its descendants), plus **Move to Top Level** when it has a parent. The write goes through Go with the cycle check (an existing tower command for target edits if one fits, else a new `targets.move`). The list reloads; the tree already renders.

### CLI

`watchtower targets update <id> --parent N` (`0` = top level), cycle-checked, refused for a workbench target.

## Contracts

- **DEV-01:** unchanged; its scope note gains one line — `--targets` is not the plain surface.
- **AGENT-01/03/06/07:** a new writable mode. The three tools are `AlwaysAsk`; the mode writes only `agent_actions` rows; read tools on it are guarded; Approve all is an owner gesture like Approve. New entry in `docs/inventory/agent-actions.md` for the `--targets` mode (ask #1308).
- **APPROVAL-01:** Needs approval's contents are unchanged; Approve all only adds a gesture over rows already listed.
- **PROJ-01:** the tools refuse any workbench target id.

## Decisions

- Personal targets only, not workbench boards — conversation.
- In two places = a tag, not a second parent — conversation.
- In-app chat is out of scope (it has Approve all) — conversation.
- Every agent change behind the owner's Approve — conversation.
- Separate mode `watchtower mcp --targets`; plain `watchtower mcp` stays read-only — ask #1308.
- Cut-down v1: no drag-and-drop or multi-select — ask #1308.
- Ordinary create / update / delete tools, not a batch tool with its own format — conversation.
- Approve all in the Inbox for a pile of these proposals — conversation.

## Left to the builder

- Exact Tx helper names; whether the executor lives in `internal/targets` or `internal/tools`.
- `approve_all` verb vs per-row calls (verb preferred, see above).
- Guide page update (`docs/guide/`) for Move to, Approve all and the `--targets` server; a line in `docs/features/README.md`.
