# Personal Target Hierarchy Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The owner moves personal targets into folders from the Targets tab; an external agent creates, updates (incl. moves) and deletes personal targets through `watchtower mcp --targets`, each change behind Approve, with Approve all per agent in the Inbox.

**Architecture:** Go owns every write: one Tx move helper in `internal/db`, three `AlwaysAsk` tools on a new `targets` surface, a new MCP mode that only records proposals, an `inbox.act` verb that approves one agent's pile in order, and a `targets.move` screen command. The Mac adds a Move to sheet and an Approve all button; card text changes in Go and its Swift twin together.

**Tech Stack:** Go 1.26 (`internal/db`, `internal/tools`, `internal/inboxfeed`, `internal/tower`, `cmd`), SwiftUI + GRDB (WatchtowerDesktop, WatchtowerChat `ChatWire`).

**Spec:** `docs/superpowers/specs/2026-12-20-personal-target-hierarchy-design.md`

## Global Constraints

- Personal targets only: every id the new code writes has `project_id IS NULL`; a workbench id is refused (PROJ-01).
- Plain `watchtower mcp` unchanged and read-only (DEV-01, `TestDev06_PlainMCPStaysReadOnly` untouched).
- The three tools are `AccessWrite`, `AlwaysAsk`, `Surfaces: ["targets"]`; `tools.TargetsSurface = "targets"` is not a trust place.
- `create_personal_targets`: at most 30 items per call and 30 `move_ids` per item; all-or-nothing.
- Agent `status` ∈ todo, in_progress, blocked, done, dismissed; never `in_review` or `snoozed`. A done/dismissed target is a valid parent.
- Card text is never clipped; Go `ApprovalTextOf` and Swift `ActionSummaryLines` match through `approval_text_cases.json`.
- Approve all: one agent's group (`ContextType "mcp_targets"`, `ContextID` = connection id), proposal order oldest first, a failure does not stop the rest, owner-only (AGENT-07).
- UI strings English; repo text English; no live-install data in fixtures.
- Inner loop only per task (`go test ./internal/<pkg>`, `make test-swift FILTER=…`, `make lint-diff`); full gate once before the PR.

## Review Focus

- A target deleted or re-parented between propose and Approve: apply must re-check and fail that row only, never write a cycle — tests in Task 2.
- Approve all while a new proposal of the same agent arrives mid-press: only the ids the owner saw (sent with their args hashes) are applied — test in Task 5.
- Move to with the tree changed by an agent since the sheet opened: Go refuses a cycle, the sheet shows the error — test in Task 6.
- `move_ids` naming a target that is also an ancestor of the new folder's parent (cycle through the new node) — refused at propose — test in Task 2.
- A `--targets` server started on a workspace whose Mac never opened Inbox (no grouping rows): cards still show singly with Approve — test in Task 5.

---

### Task 1: Move helper in `internal/db` + CLI `--parent`

**Depends on:** none

**Files:**
- Modify: `internal/db/targets.go` (add `MovePersonalTargetTx`), `internal/db/targets_board.go` (reuse `checkParentCycle`)
- Modify: `cmd/targets.go` (`targets update --parent`)
- Test: `internal/db/targets_move_test.go`, `cmd/targets_test.go`

**Interfaces:**
- Produces: `func (db *DB) MovePersonalTargetTx(tx *sql.Tx, id int64, parent sql.NullInt64) error` — refuses a missing id, a workbench target or parent (`ErrNotPersonalTarget`), a cycle (existing cycle error), recomputes progress of the old and the new parent inside the tx. `var ErrNotPersonalTarget = errors.New("not a personal target")`.

- [ ] **Step 1: Failing tests** — `TestMovePersonalTargetTx_MovesAndRecomputesBothParents` (A under P1 → under P2; P1 and P2 progress match `RecomputeParentProgress` results), `TestMovePersonalTargetTx_TopLevel` (Valid=false), `TestMovePersonalTargetTx_RefusesCycle` (P under its grandchild → error, no change), `TestMovePersonalTargetTx_RefusesWorkbenchTarget` (either side → `ErrNotPersonalTarget`), `TestMovePersonalTargetTx_ClosedParentAllowed` (parent status done).
- [ ] **Step 2:** `go test ./internal/db -run MovePersonalTarget` → FAIL (undefined).
- [ ] **Step 3: Implement** with a Tx-capable progress recompute (add `recomputeParentProgressTx` if `RecomputeParentProgress` is not Tx-aware; keep `UpdateTarget` calling the shared code).
- [ ] **Step 4:** tests pass.
- [ ] **Step 5: CLI** — `targets update <id> --parent N` (`0` = top level; flag unset = unchanged, use `cmd.Flags().Changed`) through `MovePersonalTargetTx` in one tx. Tests `TestTargetsUpdate_Parent`, `_ParentZeroTopLevel`, `_ParentCycleRefused`, `_ParentWorkbenchRefused`. `go test ./cmd -run TestTargetsUpdate`.
- [ ] **Step 6: Commit** `feat(targets): move a personal target under another one`.

### Task 2: The three tools on the `targets` surface

**Depends on:** Task 1

**Files:**
- Create: `internal/tools/personal_targets.go`, `internal/tools/personal_targets_test.go`
- Modify: `internal/tools/registry.go` (`TargetsSurface`, trust refusal like `InboxSurface`), `cmd/actions_registry.go` (register the three; update `TestBuildToolRegistry_PinsWriteToolsReadToolsAndSurfaces`)

**Interfaces:**
- Consumes: `MovePersonalTargetTx`, `ErrNotPersonalTarget`, `checkParentCycle` semantics.
- Produces: `const TargetsSurface = "targets"`; `NewCreatePersonalTargets()`, `NewUpdatePersonalTarget()`, `NewDeletePersonalTarget()` `*Tool`. Arg JSON (stored and shown on cards — Task 4 reads these exact keys):
  - create: `{"reason": str, "items": [{"key"?, "text", "intent"?, "priority"?, "tags"?: [str], "due"?: "YYYY-MM-DDTHH:MM", "parent_id"?: int, "parent_key"?: str, "move_ids"?: [int]}]}`
  - update: `{"reason", "target_id", "text"?, "intent"?, "priority"?, "status"?, "tags"?, "due"?, "parent_id"?: int|null}` (0 = top level)
  - delete: `{"reason", "target_id", "children": [int]}` — `children` written by `NormalizeBound`, never trusted from the agent (overwritten).
  - Every tool: `NormalizeBound` also writes `"titles": {"<id>": "<text>"}` for every existing target the call names (`target_id`, `parent_id`, `move_ids`, `children`) and the current values of fields an update changes (`"was": {"text"?, "status"?, …}`), overwriting whatever the agent sent. The card text (Task 4) reads only the stored args, so Go and Swift need no database lookup. `titles` is display only. `was` is also a guard, like `children`: Execute compares each `was` field with the live row and fails the row ("the target changed since the proposal") on a difference, so the owner never approves a stale "todo → done"; the agent re-proposes.
  - Execute result: create `{"created": {"<key or index>": id}}`; update/delete `{"target_id": id}`.

- [ ] **Step 1: Failing tests** (one each): propose writes no `targets` row and leaves the action `pending` even with an `execute` trust row present (AlwaysAsk); `SetTrust(..., "targets")` refused; workbench id refused per tool; 31 items refused; 31 `move_ids` refused; status `snoozed`/`in_review` refused; text 201 runes refused; cycle at propose refused incl. `move_ids` containing an ancestor of the new item's `parent_id`; create with `parent_key` + `move_ids` applies all, and a failing item mid-call (id deleted after propose) leaves no created and no moved row; "valid at propose, cyclic at apply" → row `failed`, tree unchanged; delete with a child added after propose → `failed` with "the target's sub-targets changed since the proposal"; delete moves recorded children to top level; update status writes `status_actor='agent'` through `UpdateTargetStatusAsTx`; closed target accepted as `parent_id`; create under a parent recomputes that parent's progress; delete recomputes the deleted target's parent's progress; `titles`/`was`/`client` sent by the agent are overwritten (client: the binding's name clipped to 40 runes, a 50-rune name stored as 40); an update whose target was renamed by an earlier applied proposal fails with "the target changed since the proposal" and writes nothing.
- [ ] **Step 2:** `go test ./internal/tools -run PersonalTarget` → FAIL.
- [ ] **Step 3: Implement.** Each Execute runs in one write tx (`BEGIN IMMEDIATE` via the driver default); create inserts in item order resolving `parent_key`, then moves `move_ids` with `MovePersonalTargetTx`. Delete reuses the Desktop's delete path semantics (`ON DELETE SET NULL`); compare live children to `children` first.
- [ ] **Step 4:** tests pass; `go test ./cmd -run TestBuildToolRegistry` passes.
- [ ] **Step 5: Commit** `feat(tools): personal target create/update/delete behind Approve`.

### Task 3: `watchtower mcp --targets` + integrate + guards

**Depends on:** Task 2

**Files:**
- Modify: `cmd/mcp.go` (flag `--targets`, `mcpTargetsOptions`), `cmd/integrate.go` (register/remove `watchtower-targets`), `internal/mcp/server.go` if `clientInfo.name` must be read for the binding
- Test: `cmd/mcp_test.go`, `internal/mcp/actions_test.go`
- Docs: `docs/inventory/agent-actions.md` (new entry for the mode), `docs/inventory/dev-surface.md` (DEV-01 scope line), `docs/features/agent-actions.md` + `docs/features/README.md` summary

**Interfaces:**
- Consumes: Task 2 tools, `TargetsSurface`.
- Produces: proposals bound `tools.Binding{Surface: "targets", ContextType: "mcp_targets", ContextID: <uuid per process>}`; `ContextID` is the bare uuid (the group key). The MCP `initialize` `clientInfo.name`, clipped to 40 runes, is written by the tools' `NormalizeBound` into the stored args as `"client"` (overwriting any agent value) — display only, never part of a key or a check. Pass it to the registry through a new `Binding.ClientName string`.

- [ ] **Step 1: Failing tests** — `TestMCP_TargetsModeMountsExactSet` (plain read tools ∪ {create_personal_targets, update_personal_target, delete_personal_target, get_action}, nothing else); `TestMCP_TargetsFlagRefusedWith` chat / workbench / connect / automation flags; `TestAgent06_TargetsModeReadToolsDoNotWrite` (asserts writable first, runs `readOnlyGuardCalls`); `TestDev06_PlainMCPStaysReadOnly` still green, unchanged; two server instances get different `ContextID`s; `TestIntegrateClaudeCode_RegistersTargetsServer` and `--remove` removes it.
- [ ] **Step 2:** `go test ./cmd -run 'TestMCP_Targets|TestIntegrateClaudeCode'` and `go test ./internal/mcp -run TestAgent06` → FAIL.
- [ ] **Step 3: Implement** like `mcpChatOptions`: skip `SetReadOnly`, `SetBusyTimeout(ownerWriteBusyTimeout)`, registry from `buildToolRegistry` narrowed to the set above.
- [ ] **Step 4:** pass. Inventory: new AGENT entry text "`watchtower mcp --targets` writes only `agent_actions` rows of the three AlwaysAsk tools (ask #1308)", guard names listed; DEV-01 scope gains "`--targets` is not the plain surface".
- [ ] **Step 5: Commit** `feat(mcp): --targets mode for personal target proposals`.

### Task 4: Card text in Go and Swift

**Depends on:** Task 2 (arg shapes above; may start in parallel from the Interfaces block)

**Files:**
- Modify: `internal/inboxfeed/approvaltext.go`, `internal/inboxfeed/testdata/approval_text_cases.json`, `WatchtowerChat/Sources/ChatWire/Actions/ActionSummaryLines.swift`
- Test: `internal/inboxfeed/approvaltext_test.go`, `WatchtowerDesktop/Tests/ApprovalTextParityTests.swift`

**Interfaces:**
- Consumes: Task 2 args, including the `titles`, `was`, `children` and `client` keys `NormalizeBound` stores. Every existing target is named `#id text` from `titles`; no database lookup on either side, so the fixture is args-only. Lines (exact copy from the spec):
  - `Move #12 Offer letter under #40 Hiring` / `Move #12 Offer letter to the top level`
  - `Rename #14 "Q1 stuff" → "Q1 planning"; status todo → done` (only changed fields, `; `-joined)
  - `Create "Hiring" at top level, with #12 Offer letter, #13 Interview loop moved into it` (one line per item; `under #40 Hiring` / `under "Team"` for `parent_key`)
  - `Delete #15 Old idea — its 2 sub-targets (#16, #17) move to the top level` / `Delete #15 Old idea`
  - last line `Reason: <reason>`

- [ ] **Step 1:** add fixture cases for every line form above (incl. 30 items, no clipping); Go and Swift parity tests FAIL.
- [ ] **Step 2: Implement** both sides.
- [ ] **Step 3:** `go test ./internal/inboxfeed -run 'ApprovalText|InboxFeedCases'`; `make test-swift FILTER=ApprovalTextParityTests` pass.
- [ ] **Step 4: Commit** `feat(inbox): card text for personal target proposals`.

### Task 5: Approve all per agent

**Depends on:** Task 3 (binding), Task 4 (cards)

**Files:**
- Modify: `internal/tower/api/inbox.go` (card field `ApprovalGroup *ApprovalGroup {Key string; Client string}`; act verb types), `internal/inboxfeed/approvals.go`/`cards.go` (fill the group for `mcp_targets` rows), `internal/inboxfeed/act_approval.go` (verb `approve_all`), `internal/inboxfeed/testdata/inbox_writes.json`; run `make gen-interface`
- Modify: Mac Inbox Needs approval stack (`WatchtowerDesktop/Sources/Views/Inbox/InboxReadingPane.swift` `stackedInApprovals()` and `InboxCardButtons.swift`) — a group header "Targets · <client> · N changes" with **Approve all (N)** as `.buttonStyle(.kitSecondary)`; each card keeps its own primary Approve. After the press the header shows "N applied, M failed" until the next feed read; a failed card keeps Retry/Reject as today
- Test: `internal/inboxfeed/act_test.go`, `groups_test.go`, `TestInboxWritesCases`, a Swift test on the header's model

**Interfaces:**
- Produces: `inbox.act` verb `approve_all` with `{"items": [{"id": int, "args_sha256": str}]}`; result `{"applied": n, "failed": m, "results": [{"id", "status", "error"?}]}`. Applies the listed ids only, sorted by `created_at`, through the same per-row approve+apply path; ids of different groups in one call → refused. Owner gesture: gated exactly like single `approve` (`ownerGesture`, AGENT-07).

- [ ] **Step 1: Failing tests** — two connections → two groups with their own counts; `approve_all` applies in created order; one row failing (its target deleted) → others applied, result counts `1 failed`; an id not in the request (newer proposal of the same agent) stays pending; mixed-group ids refused; agent marker → refused; a group of one shows no Approve all (Swift model); the header model shows "3 applied, 1 failed" from a result with one failure, and the failed card still offers Retry (Swift); rows without `mcp_targets` context have no group.
- [ ] **Step 2:** run → FAIL. **Step 3:** implement; `make gen-interface`. **Step 4:** `go test ./internal/inboxfeed ./internal/tower/...`, `make interface-test`, `make test-swift FILTER=<header test class>` pass; `make desktop-shots` of the Inbox with a group to look at before review.
- [ ] **Step 5: Commit** `feat(inbox): Approve all for one agent's target proposals`.

### Task 6: Move to in the Targets tab

**Depends on:** Task 1

**Files:**
- Modify: `internal/tower/api/screens.go`, `internal/inboxfeed/screens.go` (`targets.move {id, parent_id|null}`), `internal/inboxfeed/testdata/screen_writes.json`; `make gen-interface`
- Modify: `WatchtowerDesktop/Sources/ViewModels/TargetsViewModel.swift` (`func move(_ id: Int, under parentID: Int?) async -> Bool` through `presses`), `WatchtowerDesktop/Sources/Views/Targets/TargetsListView.swift` (context menu **Move to…**, **Move to Top Level** when parented)
- Create: `WatchtowerDesktop/Sources/Views/Targets/TargetMoveSheet.swift` (+ its model `TargetMovePickerModel` in WatchtowerCore if pure)
- Test: `screen_writes.json` cases (Go + `ScreenTowerWritesFixtureTests`), `Tests/Core/TargetMovePickerModelTests.swift`
- Docs: `docs/guide/` Targets page (Move to; the `--targets` server and Approve all), `docs/features/README.md` line

**Interfaces:**
- Consumes: `MovePersonalTargetTx`.
- Produces: screen command `targets.move`; refusal code for a cycle shown as the press's error text.

- [ ] **Step 1: Failing tests** — fixture: move, to top (null), cycle refused, workbench refused, closed parent ok, old and new parent progress recomputed after the move; picker model: excludes self and descendants, search filters by title case-insensitively and keeps matches' ancestors visible, Show closed off hides done/dismissed.
- [ ] **Step 2:** FAIL. **Step 3:** implement with DesignKit components (sheet, search field, list), one primary button **Move**; Return or a double-click on a row picks the selected target, Esc cancels (picker model test: `submit()` with a selection returns its id, without one returns nil). **Step 4:** `go test ./internal/inboxfeed -run Screen`, `make test-swift FILTER='TargetMovePickerModelTests|ScreenTowerWritesFixtureTests'`; `make desktop-shots` of the sheet.
- [ ] **Step 5: Commit** `feat(targets): Move to in the Targets tab`.

---

**Lanes:** Task 1 first; then Tasks 2 and 6 in parallel; Task 4 in parallel with 2–3; Task 3 after 2; Task 5 after 3 and 4.
