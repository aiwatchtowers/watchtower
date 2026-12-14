# Session Decisions Journal Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Workbench sessions record each decision with `record_decision`; the owner sees them live, per session / target / workbench, filtered by who decided, and opens a Discuss chat on any of them.

**Architecture:** One append-only table `session_decisions` written only by a new workbench MCP tool that derives `decided_by` itself (same-session answered ask → owner/watchman, verified transcript quote → owner, else agent). The Desktop observes the table through GRDB and renders one list view in three places; Discuss is a second embedded-chat surface modelled on the ask "Not clear?" chat. The skill pack v25 tells sessions to call the tool.

**Tech Stack:** Go (goose SQL migration, `internal/tools`, `internal/sessionfeed`, `internal/devpack`), SwiftUI + GRDB (`WatchtowerCore`, DesignKit, `EmbeddedChatEngine`).

**Spec:** `docs/superpowers/specs/2026-12-04-session-decisions-design.md` (approved, ask #2123)

## Global Constraints

- Migration: next free number at implementation time (00219 on 2026-12-04; 00218 is `coach_signal`). SQL file, `-- +goose Up` / `-- +goose Down`.
- `decision` 1–200 runes, `why` ≤ 300, `if_wrong` ≤ 300, `owner_quote` ≤ 300; trimmed, newlines collapsed to single spaces; over-cap → refused with the cap in the error (never truncated).
- `decided_by` ∈ `owner` | `watchman` | `agent`; never read from tool args (SDEC-01).
- No UPDATE/DELETE of `session_decisions` anywhere except the workbench-delete cascade and the folder-merge re-key (SDEC-02).
- `owner_quote`: ≥ 3 words, or equal to one whole owner turn (whitespace-normalized, case-folded); searched in every transcript of the tab (`terminal_session_agent_sessions`), Claude and Codex, owner entries only.
- `ask_id`: same workbench, not an automation's, filed by the caller's session (`owner_asks.session_id`), answered. `ask_id` and `owner_quote` together → refused.
- Discuss chat: `context_type = 'session_decision_discuss'`, `context_id = "<workbench>:<decision>"`, purpose `decision.discuss`, ledger name "Decision discussions" (Workbench group), `.draftOnly`, strong tier.
- Filter chip labels: `All` · `With you` · `Watchman` · `Agent itself`; who-decided chip labels: `You` · `Watchman` · `Agent`; deleted session row label: `session removed`.
- Zero-decision hint copy: `No decisions recorded in this session — if you chose anything for the owner, record it with record_decision.`
- Swift type names start with `SessionDecision` (the Digests "Decisions" ledger already uses `DecisionLedger*` / `IdeaQueries`).
- Phone, session feed rows, Reverse, edit/delete: out of scope.
- Every task runs only its own inner loop (`go test ./internal/<pkg>`, `make test-swift FILTER=…`, `make lint-diff`, and `make lint-swift` for Swift); the full gate runs once before the PR.

## Review Focus

1. **A quote that appears only inside an agent or ask-answer line** — must be refused, not matched (agent text often repeats the owner's words). Test in Task 2.
2. **A session whose transcript is being written while the tool reads it** (partial last JSONL line) — the parser must skip the torn line, not error. Test in Task 2.
3. **The same decision retried after a timeout** — one row, `duplicate: true`. Test in Task 1 (db) and Task 2 (tool).
4. **A decision whose target was deleted / session removed** — row still renders, target chip hidden, `session removed` label. Test in Task 6.
5. **Folder merge while decisions and Discuss chats exist** — rows and chat context ids follow the surviving workbench. Test in Task 1 and Task 5.

## Dependencies

| task | depends on |
|---|---|
| T0 mockups | none |
| T1 table + db | none |
| T2 tool | T1 |
| T3 skill v25 | T2 |
| T4 finish counts | T1 |
| T5 Discuss Go wiring | T1 |
| T6 Desktop list | T0, T1 |
| T7 Desktop Discuss | T5, T6 |
| T8 docs | T2–T7 |

Parallel lanes: {T0, T1} first; then {T2, T4, T5, T6}; then {T3, T7}; then T8.

---

### Task 0: Mockups

**Files:**
- Create: `docs/design/mockups/session-decisions/` (PNG shots + `README.md`)
- Create: `WatchtowerDesktop/Tests/DesignShots/SessionDecisionsMockShotFixtures.swift`
- Modify: `WatchtowerDesktop/Tests/DesignShots/DesignShotCatalog.swift` (entries `session-decisions-session`, `-target`, `-workbench`, `-empty`, `-discuss`)

**Interfaces:**
- Produces: the static fixture rows Task 6 reuses in its own shot (`SessionDecisionsMockShotFixtures.rows`).

- [ ] **Step 1:** Build the mock list from DesignKit components only (read `docs/design/desktop-style-guide.md` first): filter chip row with counts, rows (who chip, decision, muted "why · if wrong" line, source "ask #N" or quoted owner words, time, target chip, `Discuss`), a `session removed` row, the empty state, the Session-tab line `Decisions: N — agent M`.
- [ ] **Step 2:** `make desktop-shots DESKTOP_SHOTS=docs/design/mockups/session-decisions` and look at every shot.
- [ ] **Step 3:** Commit; the controller files an owner review ask (`kind: review`, doc = the mockups `README.md`) and T6 waits for its approval.

### Task 1: Table, db layer, merge, append-only guard

**Files:**
- Create: `internal/db/migrations/00219_session_decisions.sql` (number per Global Constraints)
- Create: `internal/db/session_decisions.go`, `internal/db/session_decisions_test.go`
- Modify: `internal/db/schema.sql`, `internal/db/*_test.go` (`TestAllTablesExist`), schema golden + `WatchtowerDesktop/Tests/Support/TestDatabase+Schema.swift` (`go test ./internal/db/ -run 'TestSchemaGolden|TestDesktopTestSchema' -update`)
- Modify: `internal/workbenchfolders/merge.go` (`mergeTables`), `internal/workbenchfolders/merge_test.go`
- Create: `internal/db/session_decisions_guard_test.go` (SDEC-02)
- Modify: `docs/inventory/workbench.md` (SDEC-01, SDEC-02 entries)

**Interfaces:**
- Produces:
  - `type SessionDecision struct { ID, WorkbenchID int64; SessionID, TargetID, AskID sql.NullInt64; DecidedBy, Decision, Why, IfWrong, OwnerQuote, CreatedAt string }`
  - `type SessionDecisionInsert struct { WorkbenchID, SessionID int64; TargetID, AskID sql.NullInt64; DecidedBy, Decision, Why, IfWrong, OwnerQuote string }`
  - `func (db *DB) InsertSessionDecision(ctx context.Context, in SessionDecisionInsert) (id int64, duplicate bool, err error)`
  - `type SessionDecisionCounts struct { Total, Owner, Watchman, Agent int }`
  - `func (db *DB) CountSessionDecisions(ctx context.Context, sessionID int64) (SessionDecisionCounts, error)`
  - `func (db *DB) GetSessionDecision(ctx context.Context, id int64) (*SessionDecision, error)`

- [ ] **Step 1: failing tests** in `session_decisions_test.go`:
  - `TestInsertSessionDecision_RoundTrip` — insert, `GetSessionDecision` returns every field.
  - `TestInsertSessionDecision_DuplicateReturnsExisting` — same `(session, decision)` twice → same id, second `duplicate == true`, one row.
  - `TestInsertSessionDecision_CheckRejectsUnknownDecidedBy` — `DecidedBy: "bot"` → error.
  - `TestSessionDecisions_SessionDeleteKeepsRow` — delete the `terminal_sessions` row → row stays, `SessionID.Valid == false`.
  - `TestSessionDecisions_WorkbenchDeleteCascades` — delete the workbench → zero rows.
  - `TestCountSessionDecisions` — 1 owner, 1 watchman, 2 agent → `{4,1,1,2}`.
- [ ] **Step 2:** `go test ./internal/db -run 'SessionDecision'` → FAIL (no table).
- [ ] **Step 3:** Migration with the spec's columns, FKs (`projects` CASCADE; `terminal_sessions`, `targets`, `owner_asks` SET NULL), CHECK on `decided_by`, indexes `(workbench_id, created_at DESC)`, `(session_id, created_at)`, UNIQUE `(session_id, decision)`. Mirror into `schema.sql`; add to `TestAllTablesExist`; regenerate goldens. `InsertSessionDecision` uses `INSERT … ON CONFLICT(session_id, decision) DO NOTHING` then reads the id back (autocommit, no transaction held across reads).
- [ ] **Step 4:** `go test ./internal/db -run 'SessionDecision|TestAllTablesExist|TestSchemaGolden|TestDesktopTestSchema'` → PASS.
- [ ] **Step 5: merge** — add `session_decisions` (`workbench_id`) to `mergeTables`; test `TestMergeMovesSessionDecisions` in `merge_test.go` (a row on the merged-away workbench ends on the survivor). `go test ./internal/workbenchfolders` → PASS incl. `TestMergeCoversEveryWorkbenchKeyedTable`.
- [ ] **Step 6: SDEC-02 guard** `TestSDEC02_SessionDecisionsAreAppendOnly` — walk `internal/` and `cmd/` non-test `.go` and `.sql` files (migrations excluded) and Swift `Sources/`, fail on any `UPDATE session_decisions` / `DELETE FROM session_decisions` / `REPLACE INTO session_decisions` / `INSERT OR REPLACE INTO session_decisions` anywhere — no file is exempt: the merge re-keys through `mergeTables`' generic `UPDATE `+t.table+…` loop and never names the table in SQL. The test also asserts the `mergeTables` entry for `session_decisions` uses the plain re-key op (not `opDrop`/`opDedupe`, which could delete rows; the UNIQUE key has no `workbench_id`, so a re-key cannot clash). Pattern: `TestAskPayloadItemsAreNeverRewritten` (`internal/db/ask_payload_guard_test.go`). Add SDEC-01/02 to `docs/inventory/workbench.md`.
- [ ] **Step 7:** Commit `feat(db): session_decisions table (#2640)`.

### Task 2: `record_decision` tool and owner-quote check

**Files:**
- Create: `internal/tools/workbench_decisions.go`, `internal/tools/workbench_decisions_test.go`
- Create: `internal/sessionfeed/owner_quote.go`, `internal/sessionfeed/owner_quote_test.go`
- Modify: `internal/tools/workbenches.go` (`WorkbenchDeps` gains `OwnerTurns`; `workbenchTools` list), `cmd/actions_registry.go` (wire `OwnerTurns`), `cmd/workbench_session_feed.go` (reuse `sessionFeedConversations`)
- Modify guards: `cmd/actions_registry_test.go` (`pinProjectSurface` + `assert.Len`, never-offered-to-automations list), `internal/mcp/workbench_test.go` (rename to `TestWorkbenchMode_ListsTwentySixToolsUnderTheCurrentNames`, add the name), `internal/agentlog/claude_tools.go` `workbenchTargetTools`
- Modify docs: `docs/inventory/dev-surface.md` (DEV-06 count + changelog), `docs/inventory/agent-actions.md` if it lists write tools

**Interfaces:**
- Consumes: `db.InsertSessionDecision`, `db.SessionDecisionInsert` (Task 1); `askInWorkbench`, `terminalSessionRow`, `targetInWorkbench`, `db.WatchmanAskAnsweredByTwin`.
- Produces:
  - `func NewRecordDecision(sessionEnv func() string, ownerTurns OwnerTurnsFunc) *Tool` — name `record_decision`, `AccessWrite`, `Surfaces: workbenchSurfaces`.
  - `type OwnerTurnsFunc func(ctx context.Context, sess *db.TerminalSession) (turns []string, missing []string, err error)` in `internal/tools`.
  - `func MatchOwnerQuote(quote string, ownerTurns []string) error` in `internal/sessionfeed` — nil when matched; `ErrQuoteNotFound`, `ErrQuoteTooShort`.
  - `func OwnerTurns(convs []Conversation) (turns []string, missing []string, err error)` in `internal/sessionfeed` — opens each conversation's main transcript (`Conversation.Path`) and runs `Parse` / `ParseCodex` on it, keeping `KindOwner` entries only; it never reads subagent transcripts and never calls `Build`. A conversation whose `Path` is empty or does not exist goes to `missing` (its agent session id) and is skipped; `err` only for a read/parse failure of a file that exists.
  - `func SessionConversationsAll(ctx context.Context, d *db.DB, id int64, codex bool, folder, storedPath string, dirs Dirs) ([]Conversation, error)` in `internal/sessionfeed/session.go` — the same resolution as `SessionConversations` (ledger from `ListTerminalAgentSessions`, `LocateCodex` / `LocateAll`), but an id that does not resolve is kept as `Conversation{AgentSessionID: id, Codex: codex}` with an empty `Path` instead of being dropped. `SessionConversations` is left unchanged (the feed's contract).
  - Order in the tool: match the quote against `turns` first; found → `owner` (missing files do not matter). Not found and `missing` non-empty → refused `owner_quote not found; transcripts missing for <ids> (Claude Code may have deleted old transcripts)`. Not found and nothing missing → refused `owner_quote is not in the owner's messages of this session`.
  - Tool result JSON: `{"id": <int>, "decided_by": "<owner|watchman|agent>", "duplicate": <bool>}`.

- [ ] **Step 1: matcher tests** (`owner_quote_test.go`):
  - `TestMatchOwnerQuote_ThreeWordsSubstring` — turns `["ну да, бери свою таблицу и погнали"]`, quote `"бери свою таблицу"` → nil.
  - `TestMatchOwnerQuote_TwoWordFragmentRefused` — same turn, quote `"ну да"` → `ErrQuoteTooShort`.
  - `TestMatchOwnerQuote_TwoWordWholeTurnAccepted` — turns `["ну да"]`, quote `"Ну  да"` → nil.
  - `TestMatchOwnerQuote_NotFound` → `ErrQuoteNotFound`.
  - `TestOwnerTurns_SkipsAgentAndAskAnswerLines` — fixture JSONL where the quote is only in an assistant line and in an ask-answer line → not in the result.
  - `TestOwnerTurns_TornLastLine` — fixture whose last line is cut mid-JSON → no error, earlier owner turns returned.
  - `TestOwnerTurns_StitchesClearedAndCodex` — two conversations (pre-`/clear` Claude + Codex) → turns from both.
  - `TestOwnerTurns_MissingTranscriptReported` — one conversation path absent, another present → turns of the present one, the absent id in `missing`, `err == nil`.
  - `TestSessionConversationsAll_KeepsUnresolvedIDs` — a ledger with one locatable and one unknown id → two conversations, the unknown one with empty `Path`.
  - `TestOwnerTurns_DoesNotReadSubagents` — the fixture's subagent directory is replaced by a file with mode 000; `OwnerTurns` still succeeds.
- [ ] **Step 2:** `go test ./internal/sessionfeed -run 'OwnerQuote|OwnerTurns'` → FAIL; implement; → PASS.
- [ ] **Step 3: tool tests** (`workbench_decisions_test.go`, fake `OwnerTurnsFunc`):
  - `TestRecordDecision_AgentByDefault` → `decided_by: agent`, target = the session's bound target.
  - `TestRecordDecision_AnsweredOwnAskIsOwner`, `…_TwinAnsweredAskIsWatchman` (a `watchman_items` row `ref_kind='ask', state='done', outcome='answered'`).
  - `TestRecordDecision_OpenAskRefused` (error contains `is not answered yet`), `…_OtherSessionAskRefused`, `…_OtherWorkbenchAskRefused`, `…_AutomationAskRefused`.
  - `TestRecordDecision_QuoteMatchedIsOwner`, `…_QuoteMissingRefused`, `…_QuoteTooShortRefused`, `…_TranscriptErrorRefused` (fake returns error → refused with reason).
  - `TestRecordDecision_QuoteFoundDespiteMissingTranscript` (fake: turns contain the quote, `missing` = one old id → `owner`).
  - `TestRecordDecision_QuoteNotFoundWithMissingTranscriptNamesIt` (not found + `missing` → error names the id and `transcripts missing`).
  - `TestRecordDecision_AskAndQuoteTogetherRefused`.
  - `TestRecordDecision_NoSessionRefused` (error `record_decision works only inside a workbench session`).
  - `TestRecordDecision_CapsRefused` (201-rune decision; error names `200`), `…_NewlinesCollapsed`.
  - `TestRecordDecision_DuplicateReturnsExisting`.
  - `TestRecordDecision_ForeignTargetRefused`.
  - `TestRecordDecision_DecidedByArgRejected` (SDEC-01: a call carrying `decided_by` is **refused** as an unknown argument — the args schema has no such field and unknown fields are rejected; no row is written). If the tool layer does not already refuse unknown args, the tool's `Validate` checks the raw arg keys against the struct's fields.
- [ ] **Step 4:** `go test ./internal/tools -run RecordDecision` → FAIL; implement `NewRecordDecision` (copy the `NewAskOwner` shape; validation order: session → caps → sources → target → insert); → PASS.
- [ ] **Step 5:** Register in `workbenchTools` after `NewFinishSession`; wire `OwnerTurns` in `cmd` from `sessionFeedConversations` + `sessionfeed.OwnerTurns`. Update the four guard lists and DEV-06. The `cmd` wiring is `sessionfeed.SessionConversationsAll` (same `sessionagent` kind check and `Dirs` as `sessionFeedConversations`, but **not** `sessionFeedConversations` itself, which drops unresolved ids) followed by `sessionfeed.OwnerTurns`. Add `TestRecordDecisionWiring_MissingTranscriptNamed` in `cmd` (a real session with two ledger ids, one transcript on disk without the quote, one absent → the error names the absent id) and `TestRecordDecisionWiring_QuoteInLiveTranscriptDespiteMissingOld` (quote in the present file → `owner`). Run `go test ./internal/tools ./internal/mcp ./internal/agentlog ./internal/sessionfeed` and `go test ./cmd -run 'Registry|Surface'` → PASS; `make lint-diff` clean.
- [ ] **Step 6:** Commit `feat(workbench): record_decision tool (#2640)`.

### Task 3: Skill pack v25 / flow v15

**Files:**
- Modify: `internal/devpack/workbenchskill/watchtower-workbench/SKILL.md` (Decisions rule, version marker v25), `internal/devpack/workbenchskill/watchtower-flow/SKILL.md` (v15: an SDD ledger decision is also recorded with `record_decision`)
- Create: `internal/devpack/testdata/watchtower-workbench-v24.md` (snapshot of the current text before editing)
- Modify: `internal/devpack/methodology.go` (`v24CoreSHA256`), `internal/devpack/workbench_test.go` (fixture lists, marker assertion), `internal/devpack/workbench_methodology_test.go` (fixture lists), `internal/devpack/workbench_flow_skill_test.go`
- Modify: `.agents/skills/watchtower-workbench/SKILL.md`, `.claude/skills/watchtower-flow/SKILL.md` checked-in copies if they mirror the embedded text

**Interfaces:**
- Consumes: tool name `record_decision`, args `ask_id`, `owner_quote` (Task 2).

- [ ] **Step 1:** Snapshot v24, add the SHA — follow the last bump's commit (`git log -S v23CoreSHA256 --oneline` to find it) step for step.
- [ ] **Step 2: failing test** `TestWorkbenchSkillV25_NamesRecordDecisionRule` — the v25 text contains `record_decision`, `ask_id`, `owner_quote`, `Not for routine steps`; flow v15 contains `record_decision`.
- [ ] **Step 3:** Add the rule text verbatim from the spec's "Rule — the skill" section (with "the owner's words as `owner_quote`"). Bump markers.
- [ ] **Step 4:** `go test ./internal/devpack` → PASS (incl. `TestWorkbenchSkill_NamesOnlyCurrentToolsAndServer`).
- [ ] **Step 5:** Commit `feat(devpack): workbench skill v25 — record decisions (#2640)`.

### Task 4: `finish_session` counts and zero hint

**Files:**
- Modify: `internal/tools/workbench_finish.go` (result map), its test file

**Interfaces:**
- Consumes: `db.CountSessionDecisions` (Task 1).
- Produces: result keys `decisions: {"total","owner","watchman","agent"}` and, when total is 0, `decisions_hint` (copy in Global Constraints).

- [ ] **Step 1: failing tests** `TestFinishSession_ReportsDecisionCounts` (2 agent, 1 owner → `{3,1,0,2}`, no hint) and `TestFinishSession_ZeroDecisionsHint` (hint string exact; finish still succeeds).
- [ ] **Step 2:** `go test ./internal/tools -run FinishSession` → FAIL; implement (count read after the finish write, outside its transaction); → PASS.
- [ ] **Step 3:** Commit `feat(workbench): finish_session reports decisions (#2640)`.

### Task 5: Discuss chat — Go wiring

**Files:**
- Create: `internal/db/session_decision_discuss.go` (+ test)
- Modify: `internal/chatstore/commands.go` (`chat.new` workbench check ~:214), `internal/db/workbenches.go` (workbench-delete chat cleanup ~:440-468), `internal/workbenchfolders/merge.go` (chat context re-key list ~:421-428), `internal/db/chat_knowledge.go` (:94, :98), `internal/kb/source_chat_artifact.go` (:38), `internal/tools/chat_history.go` (:101), `cmd/ai.go` (`queryPurposes` :86, `--purpose` help :208)
- Tests to extend: `internal/db/workbenches_test.go` (:446), `internal/workbenchfolders/merge_test.go` (:379-423), `internal/tools/code_question_guard_test.go` (:124), `internal/memory/code_question_guard_test.go` (:41), `internal/db/chat_knowledge_test.go` (:219), `cmd/ai_purpose_test.go`
- Modify: `docs/features/llm-usage-ledger.md`

**Interfaces:**
- Produces: `const SessionDecisionDiscussContextType = "session_decision_discuss"`, `func SessionDecisionDiscussContextID(workbenchID, decisionID int64) string`, `func SessionDecisionDiscussWorkbenchID(contextID string) (int64, bool)`, draft key prefix constant alongside `AskExplainDraftKeyPrefix`; purpose `decision.discuss`.

- [ ] **Step 1:** Mirror every `AskExplain*` touch point listed above for the new context type — grep `AskExplainContextType` and `owner_ask_explain` across `internal/` and `cmd/` and cover each hit; extend each listed test with a `session_decision_discuss` case first (FAIL), then implement (PASS).
- [ ] **Step 2:** `go test ./internal/db ./internal/chatstore ./internal/workbenchfolders ./internal/kb ./internal/tools ./internal/memory` and `go test ./cmd -run Purpose` → PASS.
- [ ] **Step 3:** Commit `feat(chat): session decision discuss context (#2640)`.

### Task 6: Desktop decisions list

**Files:**
- Create: `WatchtowerDesktop/Sources/WatchtowerCore/Models/SessionDecision.swift`
- Create: `WatchtowerDesktop/Sources/WatchtowerCore/Database/Queries/SessionDecisionQueries.swift`, `WatchtowerDesktop/Tests/Core/SessionDecisionQueriesTests.swift`
- Create: `WatchtowerDesktop/Sources/Views/Workbench/Decisions/SessionDecisionsList.swift`, `SessionDecisionRow.swift`
- Create: `WatchtowerDesktop/Sources/ViewModels/SessionDecisionsViewModel.swift`, `WatchtowerDesktop/Tests/SessionDecisionsViewModelTests.swift`
- Modify: `Views/Workbench/WorkbenchSessionReportView.swift` (line + section), `Views/Workbench/WorkbenchTargetPanel.swift` (section), `Views/Workbench/WorkbenchSessionsPanel.swift` or `WorkbenchPageView.swift` (workbench entry), `Tests/DesignShots/DesignShotCatalog.swift`

**Interfaces:**
- Consumes: table from Task 1; fixtures from Task 0.
- Produces:
  - `struct SessionDecision: FetchableRecord, Decodable, Identifiable` (read-only, no persistence conformance) with `enum DecidedBy: String { case owner, watchman, agent }`, plus joined `sessionTitle: String?`, `targetTitle: String?`.
  - `enum SessionDecisionScope { case session(Int64), target(Int64), workbench(Int64) }`
  - `enum SessionDecisionQueries { static func fetch(_ db: Database, scope: SessionDecisionScope, decidedBy: SessionDecision.DecidedBy?, sessionID: Int64?) throws -> [SessionDecision]; static func counts(_ db: Database, scope: SessionDecisionScope) throws -> [SessionDecision.DecidedBy: Int] }`
  - `@MainActor final class SessionDecisionsViewModel: ObservableObject` — `init(dbManager:scope:)`, `@Published rows`, `@Published counts`, `@Published filter: SessionDecision.DecidedBy?`, `@Published sessionFilter: Int64?`; `ValueObservation`, cancelled on deinit.

- [ ] **Step 1: failing query tests** — `testFetchSessionScopeNewestFirst`, `testFetchTargetScope`, `testFetchWorkbenchScopeWithSessionFilter`, `testFilterByDecidedBy`, `testCounts`, `testDeletedSessionRowHasNilSessionTitle`, `testDeletedTargetRowHasNilTargetTitle`.
- [ ] **Step 2:** `make test-swift FILTER=SessionDecisionQueriesTests` → FAIL; implement; → PASS.
- [ ] **Step 3: failing VM test** `testObservationPicksUpInsertedRow` (insert through the db after start → `rows.count` goes 0 → 1), `testFilterChangesRows`.
- [ ] **Step 4:** Implement VM + views from the approved Task 0 mockups; row shows `session removed` when `sessionTitle == nil` in workbench scope, hides the target chip when `targetTitle == nil`, shows the source (`ask #N` opening the ask drawer, or the quote). View test `testSessionRemovedLabel`. `Discuss` is a disabled placeholder until Task 7.
- [ ] **Step 5:** Session-tab line `Decisions: N — agent M` (hidden when N = 0) opens the section; target panel section; workbench entry with session picker.
- [ ] **Step 6:** `make test-swift FILTER='SessionDecision'`, `make lint-swift`, `make desktop-shots DESKTOP_SHOTS=<scratch>` and compare with the mockups.
- [ ] **Step 7:** Commit `feat(desktop): session decisions list (#2640)`.

### Task 7: Desktop Discuss chat

**Files:**
- Create: `WatchtowerDesktop/Sources/Services/ChatSurfaces/SessionDecisionDiscussSurface.swift`, `WatchtowerDesktop/Sources/WatchtowerCore/Services/SessionDecisionDiscuss/SessionDecisionDiscuss.swift` (key + prompt), `WatchtowerDesktop/Sources/Views/Workbench/Decisions/SessionDecisionDiscussView.swift`
- Modify: `Services/EmbeddedChatWiring.swift` (`savesKnowledge` deny list :128), `WatchtowerCore/Services/LLMPurposeNames.swift` (:108, "Decision discussions"), `SessionDecisionRow.swift` (enable `Discuss`)
- Test: `Tests/SessionDecisionDiscussSurfaceTests.swift`, `Tests/EmbeddedChatWiringTests.swift`

**Interfaces:**
- Consumes: Go constants from Task 5 (mirror `SessionDecisionDiscussKey.contextType == "session_decision_discuss"`, `contextID(workbenchID:decisionID:)`), `SessionDecision` (Task 6).

- [ ] **Step 1: failing tests** — `testContextIDMatchesGo` (`"7:42"`), `testSpecIsDraftOnlyStrongTier`, `testPurposeIsDecisionDiscuss`, `testSystemPromptCarriesDecisionWhyIfWrongDecidedByAskAndTarget` (prompt contains the decision, why, if-wrong, who decided, the owner quote when present, the ask's question and answer when linked, the target's title and intent when linked; and omits the ask/target blocks when absent), `testReadFolderIsSessionFolderElseFirstWorkbenchFolder`, `testDiscussDoesNotSaveKnowledge` (EmbeddedChatWiring).
- [ ] **Step 2:** `make test-swift FILTER='SessionDecisionDiscuss|EmbeddedChatWiring'` → FAIL; implement by mirroring `AskExplainSurface` / `AskExplain.swift` / `AskExplainChatView` (hidden first turn that explains the decision in plain words; `‹ Back to decisions`); → PASS.
- [ ] **Step 3:** `make lint-swift`; shot `session-decisions-discuss`.
- [ ] **Step 4:** Commit `feat(desktop): discuss a session decision (#2640)`.

### Task 8: Docs

**Files:**
- Create: `docs/features/session-decisions.md`
- Modify: `docs/features/README.md` (one-paragraph summary: table, tool, SDEC-01/02, context type, purpose), `CLAUDE.md` (feature list line "Session decisions journal — `session-decisions.md`"), `docs/guide/` page for workbench sessions (a short "Decisions" paragraph, per `docs/guide/WRITING.md`)

- [ ] **Step 1:** Write the note (architecture, writers, failure modes, guards) and the guide paragraph.
- [ ] **Step 2:** `go test ./docs/guide` → PASS (8 KB page cap).
- [ ] **Step 3:** Commit `docs: session decisions journal (#2640)`.
