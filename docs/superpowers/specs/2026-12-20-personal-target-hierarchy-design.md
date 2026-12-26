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

- **`create_personal_targets`** — `items[]` of `{key?, text, intent?, priority?, tags?, due?, parent_id?, parent_key?, move_ids?}`, at most 30 per call (see the card rule below), all-or-nothing. `parent_key` nests under an earlier item of the call; `move_ids` lists existing personal targets to move under the new one. This is what lets an agent create a folder and fill it in one proposal, without waiting for the new id.
- **`update_personal_target`** — `{target_id, text?, intent?, priority?, status?, tags?, due?, parent_id?}`. `parent_id` 0 = top level. `status` is one of todo, in_progress, blocked, done, dismissed — never `in_review` (workbench-only) and never `snoozed`: snoozing stays the owner's own gesture (ask #1311). A closed (done/dismissed) target is a valid `parent_id`. `tags` replaces the list.
- **`delete_personal_target`** — `{target_id}`. Its children move to the top level (`ON DELETE SET NULL`, as the Desktop's Delete does today). At propose, `NormalizeBound` records the target's direct children (`children: [ids]`) into the stored args, so the card says what happens to them; Execute fails the row ("the target's sub-targets changed since the proposal") when the live children differ from the recorded ones, instead of silently scattering a subtree the owner did not see.

The card must show every line it approves: nothing is clipped. `create_personal_targets` is capped at 30 items (and 30 `move_ids` per item) so one card stays readable; a larger reorganisation is several cards, approved together with Approve all.

Every tool takes a one-sentence `reason`, shown on the card.

**Validate** (at propose, read-only): every id exists and is a personal target (`project_id IS NULL`); enums; text ≤ 200 runes; a move never puts a target under itself or its own descendant (`checkParentCycle`). Failure = a `ValidationError`, no row.

**Execute** (after Approve): one write transaction; existence and cycles are re-checked against the live rows, because the tree may have changed since the proposal (an earlier card of the same pile may have applied). Parent progress is recomputed for every old and new parent, as `db.UpdateTarget` does today (needs a Tx variant reusing `checkParentCycle`). Status writes go through `UpdateTargetStatusAsTx` with actor `agent`. `create_personal_targets` returns the created ids by key. `NormalizeBound` stores a random `proposal_id` (UUID; display never shows it) and each created item carries `source_id` `personal_targets:<proposal_id>:<index>` (read back in the apply's write transaction; outside `action:`, which the hub journal remaps), so a reclaimed apply (`actions apply --force` after a commit whose process died) answers the first apply's ids and creates or moves nothing again (AGENT-05).

`--targets` also mounts the read tool `get_action`, so the agent can see whether its proposals were approved and read the created ids before the next step.

### `watchtower mcp --targets`

- New flag in `cmd/mcp.go`. Like `--chat`: skips `SetReadOnly`, takes the owner-write busy timeout, mounts every plain read tool plus the three write tools and `get_action`. Proposals bind with `Surface: "targets"` and no conversation.
- Refused together with `--chat`, `--workbench`, `--connect` and the automation flags.
- `watchtower integrate claude-code` also registers `watchtower-targets -- watchtower mcp --targets` (`--remove` takes it out).
- AGENT-06's guard extended: the read tools on a `--targets` connection write nothing (asserting it is writable first).

### Inbox: cards and Approve all

- Card text has two implementations that change together: Go `inboxfeed.ApprovalTextOf` (Inbox feed, phone) and Swift `ChatWire.ActionSummaryLines` (the Mac's `MacAgentActionCard`), pinned by the shared fixture `internal/inboxfeed/testdata/approval_text_cases.json` (`TestInboxFeedCases`/`approvaltext_test.go` in Go, `ApprovalTextParityTests` on the Mac). Each tool gets a case there, one line per change, targets named `#id text`, no clipping:

```
Move #12 Offer letter under #40 Hiring
Rename #14 "Q1 stuff" → "Q1 planning"; status todo → done
Create "Hiring" at top level, with #12 Offer letter, #13 Interview loop moved into it
Delete #15 Old idea — its 2 sub-targets (#16, #17) move to the top level
Reason: grouping the hiring targets
```
- **Approve all** — layout: one secondary button in the header of the group of these cards, the cards' own Approve stays the primary action of each card, so the screen keeps one prominent action per card:

```
Needs approval
┌ Targets · Claude Code · 12 changes ──── [Approve all (12)] ┐
│ Move #12 Offer letter under #40 Hiring   [Reject] [Approve] │
│ Delete #15 Old idea — its 2 sub-targets… [Reject] [Approve] │
│ …                                                           │
└─────────────────────────────────────────────────────────────┘
```

  Approve all covers **one agent's** proposals (ask #1311): each `watchtower mcp --targets` process makes a random connection id at start (by design a restarted agent starts a new group: two buttons for one interrupted reorganisation is acceptable, and the owner can press both) and binds every proposal with `ContextType: "mcp_targets"`, `ContextID: <connection id>`; the group header names the client from the MCP `initialize` `clientInfo.name` (stored in the args' display, never trusted for anything else). Proposals of two agents are two groups with two buttons. In Needs approval, when a group has two or more pending proposals, the Mac shows its **Approve all (N)**. It approves and applies them in the order they were proposed (oldest first), through the same owner-only path a single Approve uses (`inbox.act` approval, AGENT-07). Each row's own args hash is checked as today. A row that fails stops nothing (ask #1311): the others still apply; the failed one stays with its error and Retry/Reject, and the button reports "N applied, M failed".
- Implementation choice left to the builder: a new `inbox.act` verb `approve_all` taking the ids and their args hashes, or the client calling `approve` per row. The server-side verb is preferred (one owner gesture, one round trip), and must apply in proposal order.

### Targets tab: Move to

In `TargetsListView`'s row context menu: **Move to…** and, when the row has a parent, **Move to Top Level**. **Move to…** opens a small sheet: a search field over a tree of personal targets (the row itself and its descendants left out), so a list of hundreds stays usable. A **Show closed** toggle adds done/dismissed targets (dimmed) as possible folders (ask #1311). Return or a click picks; Esc cancels. Built from DesignKit components (sheet, search field, list), one primary button.

```
┌ Move "Offer letter" to… ──────────────────┐
│ 🔍 hir                                     │
│ ▾ Team                                     │
│     Hiring                        ← match  │
│ ▸ Personal                                 │
│                                            │
│                       [Cancel]  [Move]     │
└────────────────────────────────────────────┘
```

The write is a new tower screen command `targets.move {id, parent_id|null}` next to `targets.set_status` (`RegisterScreens`, guarded, added to `screen_writes.json`), called from `TargetsViewModel` through `TowerPresses`; Go does the cycle check and the progress recompute. The list reloads; the tree already renders.

### CLI

`watchtower targets update <id> --parent N` (`0` = top level), cycle-checked, in one transaction (a failure changes nothing). For a personal target it moves through the personal path only (`MovePersonalTargetTx`: a workbench parent is refused). A workbench target keeps the CLI's existing within-board move (PROJ-09's board checks; controller ruling on Task 1, so no inventory contract changes): it is never moved through the personal path, and a personal parent is refused for it. Do not "fix" this back to refusing workbench targets outright without an owner ask.

## Acceptance and tests

| Promise | Test |
|---|---|
| Plain `watchtower mcp` still read-only | `TestDev06_PlainMCPStaysReadOnly` unchanged and green |
| `--targets` mounts exactly the plain read tools + the three tools + `get_action` | `TestAgent08_TargetsModeMountsExactSet` (`cmd`) |
| Read tools on `--targets` write nothing | AGENT-06 guard extended to a `--targets` connection |
| Propose writes no target row; Apply only after Approve; never `execute` trust | per-tool tests in `internal/tools/personal_targets_test.go`; `SetTrust` refuses `targets` |
| A workbench target id is refused | same file, one case per tool |
| 31 items or 31 `move_ids` on one item are refused at propose, no row | limit cases in the same file |
| Proposals of two `--targets` connections form two Approve all groups; Approve all of one leaves the other pending | `inboxfeed` grouping case + `inbox.act` case |
| A move under itself or a descendant is refused at propose and at apply (tree changed in between) | cycle cases, incl. "valid at propose, cyclic at apply" |
| `create_personal_targets` with `move_ids` is all-or-nothing | a failing item mid-call leaves no created row and no moved row |
| Delete fails when the children changed since propose | delete case with a child added after propose |
| Parent progress recomputed on both old and new parent | move case checks both parents' progress |
| Card text equal in Go and Swift | new cases in `approval_text_cases.json` |
| Approve all applies in proposal order, failure handling as decided, owner-only (AGENT-07 refusal under agent markers) | `inbox.act` tests + `inbox_writes.json` cases |
| Move to refuses a cycle, recomputes progress | `targets.move` cases in `screen_writes.json` (Go + Mac fake replay) |
| Move to sheet lists no self/descendants, filters by search | Swift unit test on the sheet's model |
| `targets update --parent` moves, `0` to top, refuses a cycle; a personal target never goes under a workbench one, and a workbench target moves only within its own board | `cmd/targets_test.go` (`TestTargetsUpdate_ParentWorkbenchMovesWithinItsBoard`) |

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
- `move_ids`: create a folder and move existing targets into it in one card — ask #1311.
- Approve all applies the rest when one fails — ask #1311.
- Approve all covers one agent's proposals (one connection), not every targets proposal — ask #1311.
- Closed targets are valid folders (Move to's Show closed); the agent never snoozes — ask #1311.
- Approve all stays above the one selected card (no list of all N changes under the header) — ask #1329.
- Delete keeps its strict children guard: a folder whose children changed since the card (fewer or more) is refused — ask #1329.

## Left to the builder

- Exact Tx helper names; whether the executor lives in `internal/targets` or `internal/tools`.
- `approve_all` verb vs per-row calls (verb preferred, see above).
- Guide page update (`docs/guide/`) for Move to, Approve all and the `--targets` server; a line in `docs/features/README.md`.
