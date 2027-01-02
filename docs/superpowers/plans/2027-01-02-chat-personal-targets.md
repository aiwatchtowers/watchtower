# Personal Targets From the Chat Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** the owner can create, change, move and delete personal targets from every full chat, each change applied only on Approve.

**Architecture:** the three existing tools gain the four full chat surfaces beside `targets`; no new tool and no new loader. `create_personal_targets` gains one guard, `was_parents`, so that a late Approve never undoes the owner's move. The chat prompt gains one line for all three tools; the harness's own tool search keeps their schemas out of the standing context where it exists.

**Tech Stack:** Go 1.26 (`internal/tools`, `internal/chat`, `cmd`), Swift (`WatchtowerCore`, `ChatWire`).

**Spec:** docs/superpowers/specs/2027-01-02-chat-personal-targets-design.md (approved, ask #3597; amended after plan review round 1)

## Global Constraints

- The tools are `create_personal_targets`, `update_personal_target`, `delete_personal_target`; their surfaces are exactly `append(AllChatSurfaces(), TargetsSurface)`. Never on `watchman`, `reaction`, `automation`, `inbox`, `project`.
- All three stay `AlwaysAsk`. No trust level can apply them without Approve.
- Two contracts change: AGENT-08 (owner permission, in the conversation) and TGT-BRIEF-01 (ask #3600). The owner answered "yes, all four chats". Change only what the spec's sections on them say.
- If another contract's text becomes untrue, or its guard test fails, stop: that needs a new owner decision.
- The guard tests the spec lists under "Stay green, unedited" are not edited.
- The standing Claude context of a chat grows by at most 300 tokens; above that the merge is blocked.
- The repository is public: neutral sample data only ("Offer letter", "acme").
- Use a repo-built CLI only on a temporary database, never on the live one.
- Inner loop: only the touched packages. The full gate runs once, at the end.

## Review Focus

The first four lines are pinned in Task 1, the last in Task 2.

1. The owner moves a target away and back before Approve → the create applies: the guard compares parents, not times (`TestPersonalTargets_CreateLosesToTheOwnersMove/moved_back`).
2. Two creates in one chat turn move the same target, and the owner approves both → the second fails whole and names the target; the first stays (`…/second_proposal`).
3. The owner deletes the old parent while the card waits, so the target goes to the top level → the create fails whole (`…/old_parent_deleted`).
4. One create moves both a parent and its child → applies; the guard runs before the first write, so the proposal never trips over itself (`…/parent_and_child_in_one_call`).
5. A tool step arrives with broken or empty args → the step label still reads as words (`ChatToolCatalogTests.testPersonalTargetSteps`).

## Order

Task 1 is first, because Task 2's prompt line names the `brief` argument it adds. Task 3 is last. One branch, one PR into main.

---

### Task 1: Surfaces and the `was_parents` guard

**Weight:** hard
**Depends on:** none

**Files:**
- Modify: `internal/tools/personal_targets.go` (header comment, `Surfaces` of the three tools, create's args, `NormalizeBound`, `executeCreatePersonalTargets`)
- Modify: `internal/tools/targets.go:106-111` (stale comment "Never on the target chat"; `create_target` still makes top-level tasks only)
- Modify: `internal/inboxfeed/approvaltext_targets.go:8` (comment "`mcp --targets` only")
- Modify: `cmd/actions_registry_test.go` (`pinTargetsSurface`), `cmd/testdata/tool_schemas.golden.json` (by `-update`)
- Modify: `internal/tools/targets_read.go` (`list_targets` `brief`)
- Test: `internal/tools/personal_targets_test.go`, `internal/tools/targets_read_test.go`, `internal/mcp/server_test.go`

**Interfaces:**
- Consumes: `AllChatSurfaces() []string`, `TrustSurfaces(*Tool) []string`, `idKey(int64) string`, `d.GetTargetByID(int)`, `d.GetTargetByIDTx(tx, int64)`, `errTargetChangedMsg`.
- Produces: stored arg `was_parents` (`map[string]int64`, target id → parent id, 0 = top level). Also `list_targets` with `brief: true`, which Task 2's prompt line names.

- [ ] **Step 1: Give the fixture a binding.** Add `proposeAs(t, b Binding, tool, args string) int64` and `refusedAs(t, b Binding, tool, args, want string)`; `propose` and `refused` call them with `targetsBinding()`. Add `chatBinding(surface string) Binding` = `Binding{Surface: surface, ConversationID: 1, ContextType: surface, ContextID: "1"}`; if a foreign key needs the conversation, seed one.

- [ ] **Step 2: Amend the two guards (the owner's permission covers them).**

Rename `TestAgent08_PersonalTargetsAreAlwaysAskOnTheTargetsSurfaceOnly` to `TestAgent08_PersonalTargetsAreAlwaysAskOnTheChatsAndTargets`. Per tool:

```go
want := []string{"main", "target", "automation_editor", "inbox_tuning", "targets"}
assert.Equal(t, want, tool.Surfaces, name)
assert.Equal(t, want[:4], TrustSurfaces(tool), name)
for _, s := range want {
	assert.ErrorIs(t, f.reg.SetTrust(name, s, TrustExecute), ErrAlwaysAsk, "%s on %s", name, s)
}
assert.ErrorIs(t, f.reg.SetTrust(name, TargetsSurface, TrustAsk), ErrSurfaceNotOffered, name)
```

Keep its `AccessWrite` and `AlwaysAsk` assertions. In `pinTargetsSurface` make the same `Surfaces` and `TrustSurfaces` change, update its comment, and assert that `surfaceNamesOf(reg, s, tools.AccessWrite)` has none of the three for `reaction`, `automation`, `inbox`, `project` and `watchman` (use the surface constants).

- [ ] **Step 3: Write the chat tests.** In each, `chats` is `AllChatSurfaces()`.

  - `TestAgent08_PersonalTargetsFromAChatWaitForApprove`: for each chat × each tool, on a fresh fixture: propose → row `pending`, `TrustAtCreate == "ask"`, `Surface` = the chat, targets unchanged; then `approveApply` → `applied` and the change is there (create: new target with the moved one under it; update: new text and parent; delete: the row is gone).
  - `TestPersonalTargets_ChatProposalAppliesAfterRestart` (F1): propose from `main`; build a new `Registry` on the same database with the three tools; approve and apply there → `applied`, the target exists.
  - `TestPersonalTargets_ChatProposalLosesToTheOwnersEdit` (F4): propose an update of the text from `main`; the owner changes the text in the database; apply → `failed`, `row.Error` contains `the target changed since the proposal`, the owner's text stays.
  - `TestPersonalTargets_InAChatBoundToAWorkbench` (F6a): register `list_targets` too; binding = `chatBinding("main")` with `ChatProjectID` set to the board's workbench. `list_targets` through `CallRead` returns the board card and not the personal target; a board id in `move_ids` is refused with `is on a workbench board`; a create without ids is accepted and, applied, has no `WorkbenchID`.
  - In `TestPersonalTargets_RefuseWorkbenchTargets` (F6): run the existing five refusals for `targetsBinding()` and for `chatBinding("main")`.
  - In `TestPersonalTargets_ProposeWritesNoTargetEvenWithExecuteTrust` (F7): loop over every chat surface and `targets`; the trust row is written on that surface; the context assertions compare with the binding used.

- [ ] **Step 4: Write `TestPersonalTargets_CreateLosesToTheOwnersMove` (F4a)** with these subtests. "Fails whole" means: status `failed`, `row.Error` contains `the target changed since the proposal`, the target's id and `ask for a new proposal`, the count of targets is unchanged, no parent is changed by the apply.

| Subtest | Setup after the proposal | Expected |
|---|---|---|
| `moved` | the owner moves the target under another one | fails whole; the owner's parent stays |
| `moved_back` | moved away, then back | `applied` |
| `second_proposal` | two creates move the same target, both proposed first, then approved in turn | first `applied`, second fails whole |
| `old_parent_deleted` | the old parent is deleted through `delete_personal_target` | fails whole; the target is at the top level |
| `parent_and_child_in_one_call` | nothing; items move P and its child C under two new targets | `applied`, both moved |
| `row_without_was_parents` | `was_parents` removed from `args_json` by SQL before Approve, the owner moves the target | `applied`, as before this change |

- [ ] **Step 5: Extend `TestPersonalTargets_StoredDisplayKeysAreWatchtowers`:** a forged `"was_parents":{"1":999}` is replaced by the real parents.

- [ ] **Step 5a: Write the brief list tests.**
  - `TestListTargetsBriefAnswerStaysSmall` (F6c) in `internal/mcp/server_test.go`, through `newTestSession` and `textContent`, so it measures the indented text the agent gets. Seed 200 personal targets with five-digit ids, each with a parent, status `in_progress`, priority `medium`, due date `2027-01-02T10:00`, a 300-character Cyrillic text, a long intent and notes. Calling `list_targets` with `{"brief":true,"limit":200}` returns 200 rows and `len(text) < 60_000` (about 55,400 expected).
  - `TestListTargets_BriefRow` in `internal/tools/targets_read_test.go`: a text of 61 characters comes back as 60 with "…" last, one of 60 comes back whole; the keys are exactly `id`, `text`, `parent_id`, `status`, `priority`, `due_date`, and without a parent and a date those two are absent.
  - `TestListTargets_BriefKeepsFiltersAndScope`, same file: with personal and workbench targets, `brief` returns the same ids in the same order as the full list, for a personal binding, a workbench binding and a `priority` filter; with no match it returns `[]`.

- [ ] **Step 6: Run and see them fail.**

Run: `go test ./internal/tools ./internal/mcp -run 'PersonalTarget|ListTargets_?Brief' 2>&1 | tail -40`
Expected: FAIL — the surfaces differ, chat proposals are refused, and `moved` ends `applied`.

- [ ] **Step 7: Implement.**
  - The three tools: `Surfaces: append(AllChatSurfaces(), TargetsSurface)`.
  - `createPersonalTargetsArgs` gains `WasParents any` with tag `json:"was_parents,omitempty" jsonschema:"set by Watchtower; any value sent is replaced"`; `storedCreatePersonalTargets` gains `WasParents map[string]int64` with tag `json:"was_parents,omitempty"`.
  - `NormalizeBound` of create fills it for every `move_ids` target, in the loop that fills the titles.
  - `func checkMoveParents(d *db.DB, tx *sql.Tx, a storedCreatePersonalTargets) error`, called in `executeCreatePersonalTargets` after the `len(done) > 0` return and before `insertPersonalItems`. A nil map returns nil (a row from before this change). A target that no longer exists is skipped, so `MovePersonalTargetTx` gives its present error. A parent that differs returns a `*ValidationError` with the text `items[<i>].move_ids: the target changed since the proposal (target <id>); ask for a new proposal`. The last words matter: the stored parents never change, so **Retry** on that card fails again until the target is back under its old parent.
  - Comments: the file header names the chats as well as `mcp --targets`, and says `was_parents` is a guard; correct the two other comments listed under Files.

- [ ] **Step 7a: Implement `brief`.** Add `Brief bool` (`json:"brief,omitempty"`, schema text "only id, text (cut), parent_id, status, priority, due_date: for long lists") to `listTargetsArgs`. After the query, map the rows to a new `briefTarget` struct, its text cut to 60 characters by `clipRunes` if that function gives the result the test wants. The query does not change, and without `brief` the tool returns what it returns today.

- [ ] **Step 8: Run the touched packages.**

```bash
go test ./cmd -run TestToolSchemasUnchanged -update
git diff --stat cmd/testdata   # one file; the only changes in it are was_parents and brief
go test ./internal/tools ./internal/mcp ./internal/inboxfeed ./internal/automations ./internal/watchmangoal ./internal/aoh/journal
go test ./cmd -run 'Agent0|TargetsMode|BuildToolRegistry|ToolSchemas|Surface|Dev0|MCPChat|ActionsWriter|Automations'
make lint-diff
```

Expected: PASS and no new lint issue. If the `-update` diff holds anything but `was_parents` and `brief`, stop and find out why.

- [ ] **Step 9: Commit** — `feat(tools): personal target tools on every full chat; a create guards its moves (#4308)`

---

### Task 2: Prompt line, Swift twin, step labels

**Weight:** mechanical
**Depends on:** Task 1

**Files:**
- Modify: `internal/chat/actions_contract.go` (`mainWriteTools`, `targetCoexistence`)
- Modify: `WatchtowerDesktop/Sources/WatchtowerCore/Services/Actions/AgentToolsContract.swift` (byte-identical twin)
- Modify: `WatchtowerDesktop/Sources/WatchtowerCore/Services/Chat/ChatToolCatalog+Actions.swift`
- Modify, comments only: `WatchtowerChat/Sources/ChatWire/Actions/ActionToolCatalog.swift:175`, `ChatAgentAction.swift:245-254` and `ActionSummaryLines.swift:354` in the same folder
- Regenerate: `internal/chat/testdata/actions_contract_{main,target,automation_editor,inbox_tuning}.txt`, `internal/chat/testdata/system_prompt_main.golden`, `internal/inboxtune/testdata/system_tools.txt`
- Test: `internal/chat/actions_contract_pin_test.go`, `WatchtowerDesktop/Tests/Core/ChatToolCatalogTests.swift`

**Interfaces:**
- Consumes: from Task 1 the tool names and the `brief` argument of `list_targets`.
- Produces: the prompt text Task 3 measures.

- [ ] **Step 1: Extend `TestActionsContract_ListsEveryWriteToolOfTheSurface`.**

```go
const personalLine = "- create_personal_targets, update_personal_target, delete_personal_target — reorganise the owner's tasks."
const coexistence = "Never use create_personal_targets, update_personal_target or delete_personal_target for them, and never propose one change both ways."
for _, s := range []string{"main", "target", "automation_editor", "inbox_tuning"} {
	assert.Contains(t, ActionsContract(s), personalLine, s)
	assert.Equal(t, s == "target", strings.Contains(ActionsContract(s), coexistence), s)
}
```

Add `TestPersonalTargets_DescriptionsCarryTheRules` in `internal/tools`: the create and update descriptions contain "list_targets (brief, limit 200) first; if it returns 200" and "send the owner to the main chat"; the delete description contains "To delete a parent you are emptying, call this only after its moves are applied."

- [ ] **Step 2: Add `testPersonalTargetSteps` to `ChatToolCatalogTests`**, calling the catalog as the neighbouring tests do, with args `{}` and with args `not json`: `create_personal_targets` → "Proposing new targets", `update_personal_target` → "Proposing a target change", `delete_personal_target` → "Proposing to delete a target". The icons are `text.badge.plus`, `square.and.pencil` and `trash`.

- [ ] **Step 3: Run and see them fail.**

Run: `go test ./internal/chat -run TestActionsContract 2>&1 | tail -20` and `make test-swift FILTER=ChatToolCatalogTests`
Expected: FAIL on the missing line and on the labels.

- [ ] **Step 4: Implement.** Append to the descriptions in `internal/tools/personal_targets.go`, exactly: to `create_personal_targets` and `update_personal_target` "Read the list with list_targets (brief, limit 200) first; if it returns 200, filter by status or priority for the rest and tell the owner the list may be incomplete. Done and dismissed targets are listed only with that status filter. In a chat tied to a workbench list_targets shows only its board: if you need the id of a personal target, send the owner to the main chat." (one shared constant), to `delete_personal_target` "To delete a parent you are emptying, call this only after its moves are applied." In `mainWriteTools`, in Go and in Swift, the `create_target` line and a new one after it are exactly (the prompt limit of 40,000 characters leaves no room for more):

```
- create_target — propose a new task or reminder (a task with a due date).
- create_personal_targets, update_personal_target, delete_personal_target — reorganise the owner's tasks.
```

Add to `targetCoexistence`, in Go and in Swift, one sentence exactly: `Never use create_personal_targets, update_personal_target or delete_personal_target for them, and never propose one change both ways.` It goes directly after the first sentence (the one that ends "(TASK ACTIONS above).") and before "Anything else the owner asks for", so "them" means this task and its vertical line.

Add the three labels and icons to `ChatToolCatalog+Actions.swift`; if the switch passes the SwiftLint complexity limit, split as `linearActionLabel` does. Correct the three comments: the tools are on the full chats and on `mcp --targets`.

- [ ] **Step 5: Regenerate and check.**

```bash
go test ./internal/chat ./internal/inboxtune -update
git diff --stat -- internal/chat/testdata internal/inboxtune/testdata   # only the files listed above
go test ./internal/chat ./internal/inboxtune
go test ./cmd -run 'ChatContract|InboxTuning|AutomationEditor'
make test-swift FILTER='ChatToolCatalogTests|AgentToolsContractTests'
make chat-test FILTER=AgentActionCardModelTests
make lint-diff && make lint-swift
```

Expected: PASS, no new lint issue.

- [ ] **Step 6: Commit** — `feat(chat): the prompt and step labels name the personal target tools (#4308)`

---

### Task 3: AGENT-08, TGT-BRIEF-01, notes, guide, context measurement

**Weight:** mechanical
**Depends on:** Task 1, Task 2

**Files:**
- Modify: `docs/inventory/agent-actions.md` (AGENT-08 and the changelog), and its line in `docs/inventory/README.md` if that names the old title
- Modify: `docs/inventory/targets.md` (TGT-BRIEF-01 and the changelog)
- Modify: `docs/features/agent-actions.md:31-33`, `docs/features/target-brief-chat.md` where untrue, `docs/features/chat-workbench-parity.md:15`; `docs/features/mcp-server.md` and `docs/features/README.md` only where a statement is now untrue
- Modify: `docs/guide/features/ai-chat-actions.md`, `docs/guide/features/targets.md`

**Interfaces:**
- Consumes: the surfaces and test names of Task 1, the prompt of Task 2.
- Produces: the before and after token figures for the PR text.

- [ ] **Step 1: Rewrite AGENT-08** as the spec's section "AGENT-08 after the change" says: title "Personal target tools only propose"; the five surfaces; a chat row is an ordinary chat proposal and is in no `--targets` group; `was_parents`. Keep every sentence about the `mcp --targets` server that is still true. Update the guard names (the renamed test, `TestAgent08_PersonalTargetsFromAChatWaitForApprove`, `TestPersonalTargets_CreateLosesToTheOwnersMove`). Add a changelog entry at the file's end: the date, board #4308, the owner's permission in the conversation, asks #3594 and #3597, and the two guards amended. The 2026-12-20 spec is history: do not edit it.

- [ ] **Step 2: Amend TGT-BRIEF-01** in `docs/inventory/targets.md` with the three changes of the spec's section "TGT-BRIEF-01 after the change", and nothing else in that contract. Its guard tests are not edited. Run the one that pins the prompt: `make test-swift FILTER=TargetChatViewModelTests`, expected PASS.

- [ ] **Step 3: Update the feature notes.** `agent-actions.md`: the tools are on the four full chats too, and `was_parents` guards a create. `chat-workbench-parity.md`: a bound chat can propose personal targets but lists only its board. State the known limit from F6b: a target chat's task blocks do not compare old values. Correct `target-brief-chat.md` if a sentence there says this chat cannot change other targets.

- [ ] **Step 4: Update the guide**, following `docs/guide/WRITING.md`. In `ai-chat-actions.md` add under "Using it" a section "### Organise your targets" with a learn card (`id: actions-personal-targets`, `area: assistant`, `level: next`, `kind: feature`, `action: nav:chat`, `since:` = the next release as neighbouring new cards write it): one real request ("put my hiring targets under one parent"), the card, **Approve**, and the limits: a chat tied to a workbench sees only its board; delete an emptied parent after the move is applied; a list over 200 targets is read in parts; if you moved a target while the card waited, the card fails and **Retry** will not help, so ask the chat for a new proposal. The learn card is required: WRITING.md says a new user-facing capability brings its card in the same PR.

In `targets.md` replace "It never touches siblings or unrelated targets, and never acts between your messages." with: "It changes siblings or unrelated targets only if you ask, and each such change waits for your **Approve**. It never acts between your messages." Add one sentence that links to the new section. Each page stays under 8,192 bytes without its cards; shorten nearby text if needed.

- [ ] **Step 5: Check the documents.**

Run: `go test ./docs/... ./internal/connectplay` and, after the commit, `bash scripts/leak-check.sh origin/main..HEAD`
Expected: PASS.

- [ ] **Step 6: Measure the context (the controller runs this, not the implementer).** Build the finished CLI into the scratchpad. With the same temporary database, config and one-word Claude prompt as before the work, compare the chat MCP server of the old binary with the new one. Measure both on the same day, because the harness itself may have changed. Also compare the two `internal/chat/testdata/system_prompt_main.golden` versions (`git show origin/main:…`) as system prompts, because the one-word prompt does not carry them. The sum of both growths must be ≤ 300 tokens; above it the merge is blocked and the line is shortened through the owner.

- [ ] **Step 7: Commit** — `docs: AGENT-08, TGT-BRIEF-01, notes and guide for personal targets from the chat (#4308)`

---

## Gate and merge (controller)

Once, after the last review: `make test`, `make test-swift`, `make lint-all`, `go test ./cmd/... -timeout 20m`, every other job of `.github/workflows/*.yml` that runs locally, and `scripts/leak-check.sh origin/main..HEAD`. `ChatWire` changes reach the phone, so `make mobile-test` too. Name in the PR each job that cannot run locally. Then one PR into main with the token figures; merge on green CI.
