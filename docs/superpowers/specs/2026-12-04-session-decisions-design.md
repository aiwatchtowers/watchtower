# Session decisions journal — design (2026-12-04)

Board: target #2640. Status: draft for the owner's review.

## Why

A workbench session makes many small calls on the owner's behalf (what to defer, what to skip, which trade-off to take). Today they live only in the terminal and in the SDD ledger — a local, untracked file in the session's worktree that disappears with the worktree and exists only for SDD runs. The owner wants to see, inside Watchtower, what a session decided: while it runs, and above all at its end — and to tell the calls made **with him** from the calls the agent made **by itself**.

## Goals

- G1. A session records each decision the moment it makes it, in one short line: what, why, what happens if it is wrong.
- G2. Every decision carries who decided: **owner** (an answered ask), **Watchman** (an ask the twin answered), **agent** (no ask).
- G3. The owner sees a session's decisions live and at the session's end, and all decisions of a workbench in one list; both filter by who decided.
- G4. Any decision opens a **Discuss** chat that explains it and talks it through.

## Non-goals (v1)

- **Reverse** (send a verdict back to the session / create a target) — owner: "переиграть пока не надо".
- Editing or deleting a decision; a decision is append-only.
- The iPhone; the session chat feed (FEED-02 stays as is); a CLI or an MCP read tool over decisions; mining decisions out of existing SDD ledgers or transcripts.
- The `ideas` registry: company decisions stay there; session decisions never enter it, knowledge or search.

## Anti-goals

- A wall of noise: an entry longer than a line, or "decisions" that are routine steps. The skill rule and the length caps hold this.
- An agent claiming "with owner" for a call the owner never made: who decided is derived by Go, never sent by the agent.

## Approaches

1. **Own table + MCP tool + Desktop list (chosen).** Durable, filterable, live through GRDB observation; the cost is one migration and one tool, the screen is needed anyway.
2. **Decisions as a special comment kind on the board.** Cheap UI, but a decision without a target has no home, per-session filtering and Discuss do not fit comments. Dropped.
3. **A viewer over SDD ledgers (owner's proposal, conversation).** Dropped: the ledger dies with the worktree at cleanup, only SDD sessions write one, its free format makes the "with owner / by itself" filter a fragile parser, and live view would need file watching in foreign worktrees. The owner's "a Watchtower skill makes sessions write there" is kept — as the rule that makes sessions call the tool.

## Design

### Data — migration 00218 `session_decisions`

| column | |
|---|---|
| `id` | INTEGER PK |
| `workbench_id` | → `projects(id)` ON DELETE CASCADE |
| `session_id` | → `terminal_sessions(id)` ON DELETE SET NULL (the journal outlives the session row) |
| `target_id` | → `targets(id)` ON DELETE SET NULL, nullable |
| `ask_id` | → `owner_asks(id)` ON DELETE SET NULL, nullable |
| `decided_by` | TEXT CHECK IN (`owner`,`watchman`,`agent`) — set by Go at write |
| `decision` | TEXT, 1–200 runes, one line |
| `why` | TEXT, ≤ 300 runes, may be empty |
| `if_wrong` | TEXT, ≤ 300 runes, may be empty |
| `created_at` | TEXT ISO-8601 |

Indexes: `(workbench_id, created_at DESC)`, `(session_id, created_at)`. UNIQUE `(session_id, decision)` for retry idempotency. Mirrored into `schema.sql`, `TestAllTablesExist`, the schema golden and `TestDesktopTestSchema`; added to `mergeTables` (folder merge re-keys `workbench_id`).

### Writer — MCP tool `record_decision` (`internal/tools/workbench_decisions.go`)

- Args: `decision` (required), `why`, `if_wrong`, `ask_id`, `target_id`. Surface `project`, `AccessWrite`, applied immediately, one `agent_actions` row like every write tool.
- Session: `terminalSessionOf(...)`; a call with no session of this workbench is refused ("record_decision works only inside a workbench session").
- `target_id` absent → the session's bound target (`terminal_sessions.target_id`), may stay NULL. Present → `targetInWorkbench`.
- `decided_by`: no `ask_id` → `agent`. With `ask_id`: `askInWorkbench` (refuses another workbench's and an automation's ask); the ask must be answered, else refused ("ask #N is not answered yet — record it after the answer"); `db.WatchmanAskAnsweredByTwin(ask)` → `watchman`, else `owner`. Computed once at write: an answered ask's answerer never changes, so the stored value stays true.
- Text: trimmed, newlines collapsed to spaces, over-cap refused with the cap in the error (no silent truncation).
- Duplicate `(session_id, decision)` → no new row, returns the existing id with `duplicate: true`.
- Result: `{id, decided_by}`.

**Writers of the table and races.** Only `record_decision` inserts; nothing updates; deletes come only from the workbench-delete cascade; the folder merge re-keys `workbench_id`. Two sessions writing at once insert independent rows — no conflict. A retry racing its own first attempt hits the UNIQUE key: one row wins, the second returns it. Merge vs insert: both are write transactions under `BEGIN IMMEDIATE`; the insert either lands before the merge (and is re-keyed) or after it, when the source workbench's row no longer exists → FK failure → tool error, the agent retries against the merged workbench's session (the session row was re-keyed too).

**Failures.**
- Host closes / the MCP process dies mid-call: one autocommit INSERT — either the row exists or not. A retry is safe through the UNIQUE key.
- The session is deleted later: `session_id` → NULL; the row stays in the workbench list as "session removed".
- The ask is deleted later: `ask_id` → NULL, `decided_by` keeps the truth.
- The workbench is deleted: rows and their Discuss chats go with it.

### Rule — the skill (pack v24 → v25)

`watchtower-workbench/SKILL.md` gains a short **Decisions** rule: "When you choose something the owner did not spell out — a trade-off, a deferral, a scope cut, a default — call `record_decision` right away, one line: what, why, what happens if you are wrong. After an answered ask, record what it settled with `ask_id`. Not for routine steps." `watchtower-flow/SKILL.md` (v15): an SDD ledger decision is also recorded with `record_decision`. Pack bump follows the earlier pattern (testdata snapshot of v24, core SHA, fixture lists, marker, a v25 text test).

### `finish_session`

The result gains `decisions: {total, owner, watchman, agent}` for the session. The session report (Session tab) shows a line "Decisions: N — agent M" above "On you" that opens the session's list. `finish_summary` itself is untouched.

### Desktop

- One view `SessionDecisionsList` (scope: a session or the whole workbench), observed through GRDB `ValueObservation` — live while the session runs. A row: who-decided chip (You / Watchman / Agent), the decision, a muted "why · if wrong" line, time, the target chip, **Discuss**.
- Filter chips: All · With you · Watchman · Agent itself; in workbench scope also a session picker.
- Where: a **Decisions** section in the session's Session tab (report), and a **Decisions** entry on the workbench page next to the sessions panel. Built from the DesignKit; mockups in `docs/design/mockups/session-decisions/` before the plan.

```
Decisions  [All] [With you 3] [Watchman 1] [Agent 9]
 Agent   Lock file is created 0600 — the app is single-user        10:42  #2617  Discuss
         why: shared repos across users are out · if wrong: a 2nd user gets EACCES
 You     Learn card links nav:projects (ask #1801)                 11:05  #2619  Discuss
```

### Discuss — chat surface `session_decision_discuss`

Modelled on the ask "Not clear?" chat. `context_type = 'session_decision_discuss'`, `context_id = "<workbench>:<decision>"`, purpose `decision.discuss` (ledger name "Decision discussions", Workbench group), `toolAccess: .draftOnly`, strong tier, `readFolder` = the session's folder (else the workbench's first folder). The system prompt carries the decision, why, if-wrong, who decided, the ask's question and answer when linked, the target's title and intent. A hidden first turn explains the decision in plain words. Touch points (from recon): `internal/db` constants and id parser, `chat.new` workbench check, workbench-delete chat cleanup, folder-merge re-key list, the knowledge/history exclusion lists (`chat_knowledge.go`, `kb/source_chat_artifact.go`, `tools/chat_history.go`), `queryPurposes` + help text, `EmbeddedChatWiring.savesKnowledge` deny list, `LLMPurposeNames`.

## Guard tests touched (grep before the spec)

| guard | fails? | fix |
|---|---|---|
| `cmd/actions_registry_test.go` `pinProjectSurface` list + `assert.Len` | yes | add `record_decision`, bump count |
| `cmd/actions_registry_test.go` never-offered-to-automations list | yes | add the tool |
| `internal/mcp/workbench_test.go` `TestWorkbenchMode_ListsTwentyFiveTools…` | yes | rename to Twenty-Six, add the name |
| `internal/devpack/workbench_skill_tools_test.go` names-only-current-tools | no (tool exists) | — |
| `internal/devpack` pack-version fixtures/markers (`workbench_test.go`, `workbench_methodology_test.go`, `methodology.go`) | yes | v25 pattern |
| `internal/workbenchfolders/merge_test.go` `TestMergeCoversEveryWorkbenchKeyedTable` | yes | add to `mergeTables` |
| `internal/workbenchfolders/merge_test.go` chat re-key test, `internal/db/workbenches_test.go` delete test | yes | extend lists/cases |
| `code_question_guard_test.go` (tools, memory), `db/chat_knowledge_test.go` exclusions | yes | add the context type |
| `cmd/ai_purpose_test.go`, `EmbeddedChatWiringTests` | yes | add the purpose / surface |
| `TestSchemaGolden`, `TestDesktopTestSchema`, `TestAllTablesExist` | yes | regenerate / add table |
| FEED-02..05 (session feed) | no | feed untouched |
| `internal/agentlog/claude_tools.go` `workbenchTargetTools` | — | add (takes `target_id`) |

Inventory: DEV-06 tool count + changelog (`docs/inventory/dev-surface.md`), `docs/inventory/workbench.md` gains SDEC-01 (`decided_by` derived by Go, never from args) and SDEC-02 (append-only: no UPDATE/DELETE of `session_decisions` outside cascade and merge — a SQL-grep guard like `TestAskPayloadItemsAreNeverRewritten`).

## Promise → task → test

| promise | task | test |
|---|---|---|
| G1 write, caps, idempotent retry, refused outside a session | T1 migration + T2 tool | tool tests: caps, duplicate, no session |
| G2 who decided derived, unanswered ask refused, Watchman via twin | T2 | owner / watchman / agent / open-ask / foreign-ask cases; SDEC-01 |
| append-only | T1 | SDEC-02 SQL guard |
| merge + delete keep/clean rows and chats | T1, T5 | merge coverage + delete tests |
| G1 sessions actually call it | T3 skill v25 | v25 text test |
| finish counts | T4 | `finish_session` result test |
| G3 live list + filter | T6 Desktop | `SessionDecisionQueries` tests (scope, filter, observation), shot |
| G4 Discuss | T5 Go surface wiring, T7 Swift chat | exclusion guards, prompt test, surface test |
| docs | T8 | feature note `session-decisions.md`, README summary, guide page |

## Decisions

- D1. Own table, not the `ideas` registry and not SDD files — conversation.
- D2. A Watchtower skill rule makes every session record decisions — conversation (owner's proposal).
- D3. Who decided = owner / Watchman / agent, filterable — conversation ("со мной или ты сам", filter); the Watchman value is my call from recon (the twin answers asks in phase 2).
- D4. View live and at session end — conversation.
- D5. No "Reverse" in v1 — conversation ("переиграть пока не надо").
- D6. Discuss = the standard embedded chat — conversation.
- My calls: append-only; caps 200/300/300; unanswered ask refused; feed untouched (Decisions list instead of feed rows); no phone in v1.
