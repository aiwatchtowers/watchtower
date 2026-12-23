# Chats — finish, stage 1 — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** In the Chats tab an artifact changes by passages instead of a full rewrite, helpers of an answer are visible, the left panel shows what waits, and the right panel lists the chat's artifacts.

**Architecture:** A local write tool `artifact_edit` replaces passages in the current version of an artifact; "current" is worked out per visible branch by one function in `internal/db` that every reader uses. The Claude translator turns lines of helpers into `helper_*` events, `chatstore` stores them in two new tables, and the Mac draws them with the live views Workchat already has.

**Tech Stack:** Go 1.26 (`database/sql`, goose, SQLCipher), SwiftUI (macOS 14), GRDB, `WatchtowerChat` (`ChatWire`, `ChatUI`), DesignKit.

**Spec:** `docs/superpowers/specs/2026-12-19-chat-finish-spec.md` (approved, ask #2783). Design: `docs/superpowers/specs/2026-12-19-chat-finish-design.md` (ask #2775). Mockups: `docs/design/mockups/chat-finish/`.

**Board:** #3245. **Umbrella:** `feature/chat-finish`. Merge `origin/main` into it before Task 1. Each task runs in its own worktree and branch off the umbrella and is merged into it locally. One pull request, umbrella → `main`.

**Not in this plan:** repeating a browser task, by hand or on a schedule. The approved design leaves it to stage 2 (#3247), which gets its own spec. In stage 1 the owner starts a browser task by asking for it in the chat; the browser itself comes with #3215.

## Global Constraints

- The repository is public: every fixture, golden and screenshot is synthetic (`acme`, `example.com`). The recorded Claude stream of Task 8 is scrubbed by hand and read in full before the commit.
- A migration number is claimed (`claim migration:NNNNN`) when its task starts, never taken from this plan. Follow the `add-migration` skill: `schema.sql`, `TestAllTablesExist`, goldens, Swift test schema.
- Write transactions are short: no network, model call or render inside one.
- JSON keys are added with `omitempty` and decoded with `decodeIfPresent`; none is renamed or removed, except the operation `comment_reanchor`.
- `parts.json` does not change. `relay_ops.json` does not gain `chat_helper`. The phone gets no new screen.
- Inventory contracts are extended only. An existing guard that seems to need a weaker assertion stops the work: ask the owner.
- The text of the owner, of an artifact or of a helper is shown, stored in its own table, and never written to a log.
- Limits, exact: 50 edits; artifact 1,048,576 bytes; helper 500 events and 256 KB of text; task and result 64 KB each; 50 helpers and 20 edited artifacts per message; 20 replay lines; 200 events per `chat_helper` page; stranded row 10 minutes.
- Left panel: default 300 pt, range 200…480, open by default.
- Tests take `now` as an argument. None waits on the wall clock.
- A task runs only the tests of what it touched: `go test ./internal/<pkg>`, `make test-swift FILTER=…`, `make lint-diff` (Go), `make lint-swift` (Swift). Commands below give the packages. The full gate runs once, before the task's branch is merged into the umbrella, and once on the umbrella before the pull request.
- Swift views use DesignKit and `docs/design/desktop-style-guide.md`. Swift conventions: `docs/review/review-rules.md`.
- Commits end with the attribution line of the session that makes them.

## Review Focus

1. `old_text` whose matches overlap (`"aa"` in `"aaa"`): it is ambiguous, so it counts as 2 matches and is refused. `strings.Count` would say 1 and edit the wrong place — `TestApply_OverlappingMatches` (Task 3).
2. The window closes, or the app goes to the background, while the pointer is over the left panel: the order must not stay frozen — `ChatPanelModelTests.testFreezeEndsWithoutPointerExit` (Task 14).
3. An `Agent` call that is denied or fails before any helper starts: no helper row, the answer's step shows the error — `TestClaudeTranslator_AgentCallFailedBeforeStart` (Task 8).
4. Cancel while "See v5" is on screen: the draft goes and v5 stays shown, not the old base — `ArtifactPanelModelTests.testCancelWhileViewingNewVersion` (Task 6).
5. A helper's description with line breaks, control characters or Markdown: the approval shows one plain line of at most 120 characters, so it cannot imitate the rest of the card — `TestAskedBy_OnePlainLine` (Task 9).

## Corrections to the spec

Found while reading the code for this plan. None changes what the owner sees, except the separator in the last one.

- **§8 names `ChatListSections` for the Waiting section. The Mac's panel does not use it**; it uses `ChatHistoryGrouping` in `WatchtowerCore`. The new kind goes there. `ChatListSections`, which only the phone uses, is not touched, so no `showsWaiting` argument is needed. P-T1 goes to `ChatHistoryGroupingTests`.
- **§2 says the "Interrupted" state is worked out on read.** The feed's action has no time in it, so Go works it out and sends `interrupted` (Task 4).

- **§3 says `get_chat_artifact`'s description names `artifact_edit`. Its text today orders a full rewrite, and all chats share it**, also those without `artifact_edit`. Task 5 replaces that sentence with one that is true in both.
- **The browser line: the mockup has "flights.example.com — reading the results", spec §9 has "<site> · <action>".** The spec wins: `·` is the separator the app's other lines use. Site = the full host. Action = the text #3215 publishes, unchanged.

## Tasks, dependencies and lanes

| Task | Spec §12 | Depends on | Weight |
|---|---|---|---|
| 1 Current version of an artifact: migration A, functions, Go readers, sweep | 1 | none | hard |
| 2 The owner's save, comments and the Mac's panel follow the branch | 1 | 1 | hard |
| 3 Tool `artifact_edit` | 2 | 1 | hard |
| 4 End of the answer, step arguments, late approval, feed field | 3 | 3 | hard |
| 5 Prompt, tool texts, replay lines | 4 | 3 | mechanical |
| 6 Edit card and editor warning | 5 | 2, 4 | hard |
| 7 Migration B and the store's helper writes | 6 | 4 | hard |
| 8 Claude process options, translator, limits | 7 | 7 | hard |
| 9 Who asks: the helper's name on an approval | 8 | 8 | hard |
| 10 Reading helpers: feed, `chat_helper`, phone filter, restart | 8 | 8 | hard |
| 11 Shared live views | 9 | none | mechanical |
| 12 Live line, agents list and helper feed in the chat | 10 | 9, 10, 11 | hard |
| 13 List fields | 11 | 1, 7 | mechanical |
| 14 Left panel | 12 | 13 | hard |
| 15 Artifact list and tabs | 13 | 6, #3215 | hard |
| 16 Show changes | 14 | 15 | hard |
| 17 Browser in the live line | 15 | 12, 15 | mechanical |
| 18 Guide, feature notes, inventory | 16 | the last task of each part | mechanical |

Lanes that may run together: {1 → 3 → 4 → 7 → 8}, {2 after 1}, {5 after 3}, {11}, then {9, 10} and {6, 13 → 14}. Never two implementers in one worktree. If #3215 is not in `main` when 1–14 are done, 18 runs for A, H and P, they ship, and 15–17 become their own umbrella.

---

### Task 1: Current version of an artifact

**Depends on:** none. **Weight:** hard.

**Files:**
- Create: `internal/db/migrations/NNNNN_chat_artifact_edits.sql`, `internal/db/chat_artifacts.go`, `internal/db/chat_artifacts_test.go`, `internal/db/testdata/current_artifacts_cases.json`
- Modify: `internal/db/schema.sql`, `internal/db/chat.go` (share the branch SQL of `activeBranchCTE`), `internal/db/agent_actions_close.go`, `internal/daemon/artifact_edit_scrub.go` (new), `internal/daemon/daemon.go`, `internal/tools/chat_history.go`, `internal/chatengine/feed.go` (`chatFeedArtifactsTx`), `internal/chatstore/turn.go` (`saveArtifactVersionTx`), the LIVE-01 reader list in `internal/db/live01_test.go`
- Test: the packages `internal/db`, `internal/daemon`, `internal/tools`, `internal/chatengine`, `internal/chatstore`, `internal/kb` (unchanged, must pass)

**Interfaces:**
- Produces, package `db`:
  - `type ChatQuerier interface { QueryContext(context.Context, string, ...any) (*sql.Rows, error); QueryRowContext(context.Context, string, ...any) *sql.Row }` (reuse an equal interface if the package has one)
  - `type ChatArtifactHead struct { ID, MessageID int64; Key, Kind, Title string; Version int; Edited bool; EditPassages *int; CreatedAt float64 }`
  - `type ChatArtifact struct { ChatArtifactHead; Content, AttributesJSON string; EditRequest *string }` (the field for attributes takes the name and type of today's column)
  - `func CurrentChatArtifacts(ctx context.Context, q ChatQuerier, conv int64) ([]ChatArtifactHead, error)`, sorted by `created_at` descending, then `id`
  - `func CurrentChatArtifact(ctx context.Context, q ChatQuerier, conv int64, key string) (*ChatArtifact, error)`, nil without an error when there is none
  - `func CanReplaceChatArtifact(ctx context.Context, q ChatQuerier, a *ChatArtifact, answerID int64) (bool, error)`
  - `func MessageOnVisibleBranch(ctx context.Context, q ChatQuerier, conv, messageID int64) (bool, error)`
  - `func (db *DB) ScrubStrandedArtifactEdits(now time.Time) (int64, error)`
  - `const StrandedArtifactEditAge = 10 * time.Minute`

- [ ] **Step 1: Write the fixture.** `current_artifacts_cases.json`: a list of `{name, messages:[{id,parent,role}], leaf, artifacts:[{key,version,message,edited}], want:[{key,version}]}`. Cases: one answer; two versions on one branch; two sibling answers with v2 and v3 and the leaf on the first (want v2); the leaf on the second (want v3); an owner's version on the hidden branch; a NULL leaf (highest of all); a leaf that does not exist (highest of all); an artifact only on the hidden branch (not listed); two keys with different answers.
- [ ] **Step 2: Write failing tests.**
  - `TestCurrentChatArtifacts_Cases` (`internal/db`): each case of the fixture equals `want`, and `CurrentChatArtifact` gives the same version per key, nil for a key that is not listed.
  - `TestCanReplaceChatArtifact`: true only with all five conditions of the spec's in-place rule; one subtest removes each condition (a higher version on another branch, another answer, `edited = 1`, a comment on V, V kept in knowledge) and expects false.
  - `TestArtifactEditTrigger`: for `applied`, `failed` and `rejected` the row's `args_json` equals `{"key":"q4","base_version":3,"edit_count":2}`; for `approved` it is untouched; another tool's row is untouched; invalid JSON in `args_json` does not fail the update; a second status change keeps `edit_count` 2.
  - `TestAgent05_ScrubStrandedArtifactEditKeepsStatus`: rows in `approved` and `executing` at 9 min 59 s keep the text, at 10 min lose it, and `status` is the same; age counts from `decided_at`, else `created_at`; another tool's row is untouched; a second run changes 0 rows.
  - `TestCurrentChatArtifact_Branches` in `internal/tools` (list, get) and `internal/chatengine` (feed): after a regenerated answer the older sibling's version is shown when the leaf is on it.
  - `TestListChatArtifacts_DescriptionMatchesScope` (`internal/tools`): the descriptions and the argument schemas of both artifact tools say "current", and have neither "latest" nor "every branch".
  - `TestFinalize_DoesNotReplaceCommentedOrKeptVersion` (`internal/chatstore`): a full text at the end of the answer makes the next version when the answer's own version is commented on or kept, and replaces it in place otherwise, with `edit_passages` and `edit_request` NULL.
  - A daemon test: `phaseArtifactEditScrub` scrubs a stranded row with and without the writer lease, and an error of the scrub does not stop the cycle.
- [ ] **Step 3: Run them.** `go test ./internal/db ./internal/daemon ./internal/tools ./internal/chatengine ./internal/chatstore` — expected: FAIL, undefined names.
- [ ] **Step 4: Write the migration** exactly as in spec §2 "Migration A", Down included. `updated_at` in the trust row takes the form of the earlier seed rows of `tool_trust`.
- [ ] **Step 5: Implement the functions** and move the readers: `list_chat_artifacts`, `get_chat_artifact` without a version, `missingArtifact`, `chatFeedArtifactsTx`, `saveArtifactVersionTx`. `get_chat_artifact` with a version keeps reading any branch. In the description of `list_chat_artifacts`, "made in this chat — every branch of it — the latest version of each" becomes "made in this chat, as the answers now shown have them: the current version of each"; in `get_chat_artifact`, "the latest version" becomes "the current version", and in its argument schema (`chat_history.go:74`) `artifact version, 0 = the latest` becomes `artifact version, 0 = the current one`. Comments with the old rule follow: `chat_history.go` (`NewListChatArtifacts`, `readChatArtifact`), `chatstore/comments.go`, `chatstore/turn.go` (`saveArtifactVersionTx`), `chatengine/feed.go` (file header, `chatFeedArtifactsTx`). The scrub is one `UPDATE` with the same `json_object` as the trigger and a `WHERE` that skips rows without `$.edits`.
- [ ] **Step 6: Update goldens** — `go test ./internal/db/ -run 'TestSchemaGolden|TestDesktopTestSchema' -update`; add each new function to the LIVE-01 list with its reason.
- [ ] **Step 7: Run** the command of Step 3 plus `./internal/kb` — expected: PASS. `make lint-diff` clean.
- [ ] **Step 8: Commit** `feat(chat): an artifact's current version follows the visible branch`.

### Task 2: The owner's save, comments and the Mac's panel follow the branch

**Depends on:** Task 1. **Weight:** hard.

**Files:**
- Modify (Go): `internal/chatengine/artifacts.go` (`editArtifactTx`; remove `ArtifactCommentReanchor`, `Moved`, `Lost` and their case), `internal/chatstore/comments.go`, tests beside them, `ops_mac_test.go`
- Modify (Swift): `ChatArtifactQueries.swift`, `ArtifactPanelModel.swift`, `ArtifactCommentReanchor.swift`, `ArtifactCommentsModel.swift`, `ChatArtifactWriter.swift` (remove `reanchor`), `Views/Chat/ArtifactCommentsView.swift`, `WatchtowerChat/Sources/ChatWire/Models/ChatRequests.swift` (remove `commentReanchor`)
- Modify (docs that name the removed write): `docs/features/db-lock-metrics.md`, `docs/features/workbench.md`
- Test: `WatchtowerDesktop/Tests/Core/{ChatArtifactQueriesTests,ArtifactPanelModelTests,ArtifactCommentReanchorTests,ArtifactCommentsModelTests,ArtifactCommentQueriesTests}.swift`, `WatchtowerChat/Tests/ChatWireTests/ChatOperationTests.swift`

**Interfaces:**
- Consumes: Task 1's `CurrentChatArtifact`, `MessageOnVisibleBranch`, the fixture file.
- Produces (Swift, `package`):
  - `ChatArtifactQueries.versions(_ db: Database, conversationID: Int64, key: String) throws -> [ChatArtifact]` — same signature, only versions on the visible branch, ascending
  - `ChatArtifactQueries.highestVersion(_ db: Database, conversationID: Int64, key: String) throws -> Int?`
  - `enum ArtifactCommentPlace: Equatable { case live(Range<Int>), outdated, hidden }` — `live` keeps the range type `ArtifactCommentReanchor.Plan` uses today if it is not `Range<Int>`
  - `ArtifactCommentReanchor.places(_ comments: [ArtifactComment], versions: [ArtifactVersionText], csv: Bool) -> [Int64: ArtifactCommentPlace]` with `struct ArtifactVersionText { id: Int64; version: Int; text: String }` (replaces `plan` and `applied`)

- [ ] **Step 1: Failing Go tests.**
  - `TestEditArtifact_BaseLeftTheBranch`: base on the visible branch → the new version has the base's `message_id`; base on a hidden branch and another current version → the current version's `message_id`; no version on the branch → the base's. Each time the owner's text is stored whole and the version is `MAX + 1` over the conversation.
  - `TestCommentMessage_CurrentVersionOnBranch`: the text for the model names the visible version's title and number, not the sibling's.
  - `TestArtifactComments_HiddenBranchNotSent`: the send gives `ErrInvalid`, every comment stays `open`, no owner message is written.
  - `ops_mac_test.go`: `comment_reanchor` gives "invalid" and changes no row.
- [ ] **Step 2: Failing Swift tests.**
  - `ChatArtifactQueriesTests.testCurrentVersionCases`: every case of `current_artifacts_cases.json`; the last of `versions` is `want`.
  - `ArtifactPanelModelTests.testVersionsFollowTheBranch`: a leaf change and `reload()` show the other answer's version; an open draft is kept; `writingOverVersion` uses `highestVersion`.
  - `ArtifactCommentsModelTests.testCommentIsJudgedPerBranch`: a comment on v1, shared by two answers, v2 (answer A) keeps the quote and v3 (answer B) drops it → live on A, outdated on B, live again on A, and the comment rows are byte-equal before and after. Also: a comment on B's own version is `hidden` on A; a quote missing in v2 and back in v4 stays outdated; an open outdated comment offers Delete, a sent one Resolve; an outdated one is not in the batch; a stored `outdated` row stays outdated.
  - Rewrite the cases of the three existing comment test files to check what is shown. Keep every case (moved, lost, comes back, resolved, CSV).
- [ ] **Step 3: Run.** `go test ./internal/chatengine ./internal/chatstore` and `make test-swift FILTER='ChatArtifactQueriesTests|ArtifactPanelModelTests|ArtifactCommentReanchorTests|ArtifactCommentsModelTests|ArtifactCommentQueriesTests'` — expected: FAIL.
- [ ] **Step 4: Implement.** `places` walks the visible versions from the comment's own to the last; not found in one → `outdated`, own version not listed → `hidden`. Cache rendered texts by version id and content hash. Remove every write of a place.
- [ ] **Step 5: Run** Step 3's commands and `cd WatchtowerChat && swift test --filter ChatOperationTests` — expected: PASS. `grep -rn "comment_reanchor\|commentReanchor" internal WatchtowerDesktop WatchtowerChat WatchtowerKit --include='*.go' --include='*.swift'` finds only the refused-operation test.
- [ ] **Step 6: Commit** `feat(chat): the artifact panel and its comments follow the visible answer`.

### Task 3: Tool `artifact_edit`

**Depends on:** Task 1. **Weight:** hard. Extra packages to run (registry change): `./cmd -run 'Registry|Actions|Tools'`, `./internal/mcp`, `./internal/inboxfeed`, `./internal/features`, `./internal/aoh/journal`.

**Files:**
- Create: `internal/chatartifact/{artifact,validate}.go` and tests, `internal/tools/artifact_edit.go`, `internal/tools/artifact_edit_test.go`
- Modify: `cmd/actions_registry.go:236`, `writerLeaseInserts` in `cmd/actions_writer_lease_test.go`, `internal/mcp/actions_test.go`, `internal/inboxfeed/approvaltext.go` with `testdata/approval_text_cases.json`, the Swift copy that `ApprovalTextParityTests` checks, the Swift tool catalog that `ChatToolCatalogTests` checks, `internal/features/fastforward.go`

**Interfaces:**
- Consumes: Task 1's functions, `boundConversation`, `tools.Permanent`.
- Produces, package `chatartifact` (standard library only):
  - `type Artifact struct { Kind, Title, Text string; Attributes map[string]string }`
  - `type Edit struct { OldText string \`json:"old_text"\`; NewText string \`json:"new_text"\` }`
  - `type Change struct { Edits []Edit; Title *string; Attributes map[string]string }`
  - `type LineRange [2]int` (from, to; from 1; in the new text)
  - `func Apply(base Artifact, change Change) (Artifact, []LineRange, error)`
  - `func Validate(a Artifact) error`; `func AttributeKeys(kind string) []string`
  - `const MaxEdits = 50`, `const MaxBytes = 1 << 20`
- Produces, package `tools`: `func NewArtifactEdit() *Tool`; `const ArtifactEditTool = "artifact_edit"`; result keys `key, kind, title, version, passages, changed_lines`.

- [ ] **Step 1: Failing tests of the pure part** (table tests, spec A-T15).
  - `TestApply_Edits`: one edit; two edits in order where the second matches text the first made; deletion; insertion; an edit at the first and at the last byte. Assert the text and the line ranges; ranges that touch are merged.
  - `TestApply_Matches`: 0 and 2 matches give exactly `edit 2: old_text matches 0 times, must match exactly once; nothing was changed` (and `2 times`), and the base is unchanged.
  - `TestApply_OverlappingMatches`: `aa` in `aaa` → 2 matches, refused.
  - `TestApply_Limits`: 50 edits pass, 51 are refused; 1,048,576 bytes pass, one more gives "the artifact would be larger than 1 MB"; the same text and attributes give "nothing to change".
  - `TestValidate`: each row of the spec's table of kinds, good and bad. `TestApply_BaseAlreadyInvalid`: an uneven table can be edited; a good one cannot be made uneven.
  - `TestApply_Attributes`: an unknown name is refused with the allowed list; an empty value removes; `start` of an event cannot be removed.
- [ ] **Step 2: Run** `go test ./internal/chatartifact` — expected: FAIL. Implement. Count matches with overlaps. Run — expected: PASS. Commit `feat(chat): apply passage edits to an artifact`.
- [ ] **Step 3: Failing tests of the tool**, names from spec §4:
  - `TestArtifactEdit_OwnerSaveWins` (error text `changed since v3, read v4`), `TestArtifactEdit_ThenOwnerSave`, `TestArtifactEdit_ConcurrentCalls` (two goroutines, one database file: one new version and one refusal, or both in place with both passages present), `TestArtifactEdit_CommentedOrKeptIsNotReplaced`, `TestArtifactEdit_DeletedConversation`, `TestArtifactEdit_CrashBeforeCommit` (the transaction is rolled back: the old version and the row's status are intact), `TestArtifactEdit_RepeatAfterCommit` (replacement and insertion; new version and in place; text `already applied as v4`), `TestArtifactEdit_LateApproval` (no lease → a new version under the original answer; base moved → refused; answer off the branch → refused).
  - `TestArtifactEdit_InPlaceNeedsRunningAnswer`: a lease of another turn id → a new version.
  - `TestArtifactEdit_InputSchema`: unknown field, empty `old_text`, `base_version` 0 → refused, no row in `chat_artifacts`.
  - `TestArtifactEdit_OtherSurfaces`: target, automation_editor and inbox_tuning list it (AGENT-04: every full chat surface mounts main's set), and a call there, or in a main-surface conversation with a context type, is refused with no `agent_actions` row; watchman, reaction, inbox, project and the automation run do not list it.
  - `TestArtifactEdit_ResultHasNoText`: the stored result has only the keys above; no `title` when the conversation has `live_slack_since`.
  - `TestArtifactEdit_ApplyAfterScrub`: a row whose text the scrub removed, then `actions apply` and `--force` → refused by the argument check, no row in `chat_artifacts`, the text does not come back.
  - `TestApproval01_RefusedArtifactEditNeverWaits`: after each refusal the row is `failed` and dismissed, and `AwaitingOwnerClause` does not count it.
- [ ] **Step 4: Run** `go test ./internal/tools -run 'ArtifactEdit|Approval01'` — expected: FAIL.
- [ ] **Step 5: Implement `NewArtifactEdit`**: eight steps in the order of spec §3 in one immediate transaction; every error through `tools.Permanent`; `edit_request` = sha256 of the arguments after decoding and encoding with sorted keys; an in-place write also sets `created_at`. Register it with `NeedsWriterLease: false` and `false` in `writerLeaseInserts`: the always-on host does not journal `chat_artifacts`, so no id can collide.
- [ ] **Step 6: Approval text.** Title "Update artifact". While the text is there: `<key>, from v<base>`, then per edit its old and its new text, whole: the owner must not approve text the card does not show. After it is gone: `<key>, from v<base>, N passages`. Add both cases to `approval_text_cases.json`.
- [ ] **Step 7: Run** `go test ./internal/tools ./internal/mcp ./internal/inboxfeed ./internal/features ./internal/aoh/journal`, `go test ./cmd -run 'Registry|Actions|Tools'`, `make test-swift FILTER='ApprovalTextParityTests|ChatToolCatalogTests'` — expected: PASS.
- [ ] **Step 8: Commit** `feat(chat): artifact_edit changes an artifact by passages`.

### Task 4: End of the answer, step arguments, late approval, feed field

**Depends on:** Task 3. **Weight:** hard.

**Files:**
- Create: `internal/chat/step_args.go` and test, `internal/chatengine/edit_rows.go` and test
- Modify: `internal/chatstore/turn.go` (`stepStarted`), `internal/chatengine/feed.go`, `internal/chatengine/pool.go` (start and stop of the reader), `WatchtowerChat/Sources/ChatWire/Models/ChatFeed.swift`

**Interfaces:**
- Produces:
  - `func chat.StepArgs(name string, args json.RawMessage) json.RawMessage` — for `artifact_edit` (also with its MCP prefix) `{"key","base_version","edit_count"}`; another name: the same bytes; arguments that do not parse: `{}`
  - `FeedMessage.EditedArtifacts []FeedEditedArtifact \`json:"edited_artifacts,omitempty"\``; `type FeedEditedArtifact struct { Key, Kind, Title string; Version, Passages int }` (snake_case keys)
  - `FeedAction.Interrupted bool \`json:"interrupted,omitempty"\`` — an `artifact_edit` row in `approved` or `executing` older than `db.StrandedArtifactEditAge`
  - `func (e *Engine) checkEditRows(now time.Time) error`, one pass; a ticker calls it once a second
  - Swift: `ChatFeed.Message.editedArtifacts: [ChatFeed.EditedArtifact]`, `ChatFeed.Action.interrupted: Bool`, both with empty defaults

- [ ] **Step 1: Failing tests.**
  - `TestStepArgs`: as above; `TestTurn_ArtifactEditStepHasNoText`: after `tool_start` neither `chat_turn_steps.args_json` nor the step of the live feed has the text.
  - `TestTurnFinalize_FullTextReplacesEdit`: an edit and then a full text for the same key in one answer → one version with the full text, `edit_passages` NULL.
  - `TestFeed_EditedArtifacts`: v4 with 2 passages is on its message; an owner's version is not; 21 edits give 20; the same after the database is opened again; `parts.json` is unchanged.
  - `TestFeed_EditedArtifactOfStoppedAnswer`: a stopped answer still lists it, with the message's status `partial`.
  - `TestFeed_InterruptedEdit`: 9 min 59 s false, 10 min true; another tool never.
  - `TestEngine_LateApprovalWakesFeed`: a pending row and a subscriber; a second database handle settles the row; one `checkEditRows` calls `changed(conv)` once, the next call does not. Without a subscriber, or with only a row older than 10 minutes in `executing`, it makes no read of that conversation. A `pending` row has no age limit.
  - `TestLIVE01_ArtifactEditLeavesNoTextInActions`: a marker string is in no column of `agent_actions` after applied, failed, rejected, 7-day close, `--force`, and the scrub; and in no `chat_turn_steps` row.
- [ ] **Step 2: Run** `go test ./internal/chat ./internal/chatstore ./internal/chatengine` — expected: FAIL.
- [ ] **Step 3: Implement.** `chatFeedActionsTx` gains a `now time.Time` argument. The ticker runs only while a subscribed conversation has an open `artifact_edit` row and stops with the engine. The age limit counts from the decision, so a card left pending for an hour still wakes the feed.
- [ ] **Step 4: Run** Step 2's command, and `cd WatchtowerChat && swift test --filter 'ChatFeed'` with a decoding case for an older engine (both fields missing) — expected: PASS.
- [ ] **Step 5: Commit** `feat(chat): the feed shows edits of artifacts`.

### Task 5: Prompt, tool texts, replay lines

**Depends on:** Task 3. **Weight:** mechanical.

**Files:**
- Modify: `internal/chat/artifacts_contract.go`, `internal/chat/prompt.go:100`, `internal/chat/replay.go`, `internal/tools/chat_history.go` (description of `get_chat_artifact`)
- Test: `internal/chat/{artifacts_contract_test,prompt_test,replay_test}.go`, `system_prompt_main.golden`, `actions_contract_main.txt` and its pin test

**Interfaces:**
- Consumes: `db.CurrentChatArtifacts`.
- Produces: `func ArtifactsContract(canEdit bool) string`; `func artifactVersionLines(current []db.ChatArtifactHead, shown map[string]int) []string`.

- [ ] **Step 1: Failing tests.**
  - `TestArtifactsContract_CannotEditIsTodaysText`: `ArtifactsContract(false)` equals the text before this task, pinned by its sha256.
  - `TestArtifactsContract_CanEdit`: it has `artifact_edit`, `get_chat_artifact`, the near-total rewrite rule and "never both for one key in one answer", and is under 4,500 characters.
  - `TestBuildSystemPrompt_ArtifactEditOnlyOnMain`: main with Watchtower tools → the edit text; main without tools, target, automation and tuning → today's text.
  - `TestBuildReplay_ArtifactVersionLines`: exactly `artifact "q4" is now at v5; read it with get_chat_artifact` when the history shows v4; none when it shows v5; 25 keys → the 20 newest; the result stays inside `ReplayCapChars`.
  - `TestGetChatArtifact_DescriptionHasOneRule` (`internal/tools`): it has the new sentences, and "To revise it, emit it again in full" is gone.
  - `TestReplayFromDB_VersionOnBranch`: the number comes from the visible branch.
- [ ] **Step 2: Run** `go test ./internal/chat ./internal/tools` — expected: FAIL.
- [ ] **Step 3: Implement.** `canEdit` is true when the surface is `main` and the prompt lists Watchtower tools. A test for each rule line is enough; keep the wording of spec §3 "Prompt". In `get_chat_artifact`'s description the sentence "To revise it, emit it again in full with the same key and these attributes." is **replaced** by: "To change a part of it, use artifact_edit if you have that tool; its old_text must match this text exactly. Without that tool, or to rewrite nearly all of it, emit it again in full with the same key and these attributes." The description is one text for every chat, so it must be right with and without the tool.
- [ ] **Step 4: Update** the two goldens on purpose and read their diff: only the artifact rule and the new tool may change.
- [ ] **Step 5: Run** `go test ./internal/chat ./internal/tools ./docs/guide` — expected: PASS.
- [ ] **Step 6: Commit** `feat(chat): the model edits artifacts by passages`.

### Task 6: Edit card and editor warning

**Depends on:** Tasks 2 and 4. **Weight:** hard.

**Files:**
- Create: `WatchtowerChat/Sources/ChatUI/Parts/EditedArtifactCard.swift`
- Modify: `WatchtowerChat/Sources/ChatUI/Parts/ArtifactPartView.swift` (share the card's body), the view in `ChatUI` that draws a message's parts, the action card drawn from `ChatUI/Feed/ChatFeedView.swift`, `ArtifactPanelModel.swift`, `Views/Chat/ArtifactPanelView.swift`
- Test: `WatchtowerChat/Tests/ChatUITests/EditedArtifactCardTests.swift`, `WatchtowerDesktop/Tests/Core/ArtifactPanelModelTests.swift`

**Interfaces:**
- Consumes: `ChatFeed.Message.editedArtifacts`, `ChatFeed.Action.interrupted`.
- Produces:
  - `EditedArtifactCard.subtitle(_ a: ChatFeed.EditedArtifact, stopped: Bool) -> String`
  - `ArtifactPanelModel.editConflict: ArtifactEditConflict?`, `enum ArtifactEditConflict: Equatable { case newVersion(Int), changedInPlace(Int) }`, `var message: String`
  - `ArtifactPanelModel.viewNewVersion()`, `backToEdit()`, `isViewingOverDraft: Bool`

- [ ] **Step 1: Failing card tests.** `"Updated · v4 · 2 passages changed"`, `"Updated · v4 · 1 passage changed"`, `"Updated · v4 · answer stopped"`. Open sends the artifact's key and version to `openArtifact`. A message without `editedArtifacts` draws what it draws today. An interrupted action reads `Interrupted. Check the artifact's current version.` A failed `artifact_edit` card has no Retry.
- [ ] **Step 2: Failing panel tests.**
  - `testSaveMineAfterNewVersion`: base v4, v5 appears → `.newVersion(5)`, message "v5 appeared while you were editing"; `saveEdit()` writes the owner's text with base v4's id and it becomes the next version.
  - `testInPlaceChangeWhileEditingWarns`: the same id, another text → `.changedInPlace(5)`, "v5 was changed while you were editing".
  - `testSeeNewVersionKeepsDraft`: `viewNewVersion()` shows v5 and keeps the draft; `backToEdit()` restores it byte for byte.
  - `testCancelWhileViewingNewVersion`: the draft is gone, v5 is shown, `editConflict` is nil.
  - `testNoWarningWithoutChange`: a reload with equal rows gives no conflict.
- [ ] **Step 3: Run** `cd WatchtowerChat && swift test --filter EditedArtifactCardTests`, `make test-swift FILTER=ArtifactPanelModelTests` — expected: FAIL.
- [ ] **Step 4: Implement.** The model keeps the id and the text of the base at `beginEdit()`. While `editConflict` is set, the line with **Save mine** and **See v5** stands in the place of Save; while the owner looks at v5 it has **Back to my edit**. `keyToAutoOpen` does not change: an edit never opens the panel.
- [ ] **Step 5: Run** Step 3's commands and `make test-swift FILTER='ArtifactChat05ScanTests|ChatViewModelShellTests'` — expected: PASS. Look at the card and both lines with `make desktop-shots DESKTOP_SHOTS=<scratch dir>`.
- [ ] **Step 6: Commit** `feat(desktop): edit cards and a warning when the artifact changed under the editor`.

### Task 7: Migration B and the store's helper writes

**Depends on:** Task 4 (`StepArgs`). **Weight:** hard.

**Files:**
- Create: `internal/db/migrations/NNNNN_chat_turn_helpers.sql`, `internal/chatstore/turn_helpers.go`, `internal/chatstore/turn_helpers_test.go`
- Modify: `internal/chat/events.go`, `internal/chatstore/turn.go` (`Apply`, `finalize`, `usedSlackConnector`), `internal/db/chat_lease.go` (`MarkChatTurnSessionLost`), `internal/db/schema.sql`, `TestAllTablesExist`, the purge coverage test, `internal/db/live01_test.go` (the pattern gains `chat_turn_helper`), `WatchtowerDesktop/Tests/**/ChatTablesWriteGuardTests.swift`

**Interfaces:**
- Produces, package `chat`:
  - Constants `EventHelperStart = "helper_start"`, `EventHelperText = "helper_text"`, `EventHelperToolStart = "helper_tool_start"`, `EventHelperToolWait = "helper_tool_wait"`, `EventHelperToolEnd = "helper_tool_end"`, `EventHelperEnd = "helper_end"`
  - Fields of `Event`, all `omitempty`: `HelperID` (`helper_id`), `AgentID` (`agent_id`), `HelperType` (`helper_type`), `Description` (`description`), `Task` (`task`), `EventKey` (`event_key`), `Dropped int` (`dropped`), `DroppedStep bool` (`dropped_step`: this event is over the limit), `Error` (`error`). `Status` and `Summary` are reused.
  - `const HelperDone, HelperFailed, HelperStopped = "done", "failed", "stopped"`
- Produces, package `chatstore`: `func (t *Turn) applyHelper(ev chat.Event) error`; `func closeHelpersTx(tx *sql.Tx, messageID int64, status, reason string, at float64) error`

- [ ] **Step 1: Failing tests.**
  - `TestTurn_HelperEventBeforeStart`: text for an unknown helper makes a row of type "Helper"; a later `helper_start` fills type, description and task and keeps `seq` and `started_at`.
  - `TestTurn_HelperEventsTwiceAreOneRow`: the same events applied twice by a new `Turn` give equal rows (compare whole rows); a step that has ended stays ended; `dropped` is the maximum; `extra_sources_json` has no repeats and at most 200 entries.
  - `TestTurn_StopMarksHelpersStopped` (`stopped` for a stopped answer, `failed` with "the helper did not finish" for another end), and a helper that already ended keeps its status.
  - `TestMarkChatTurnSessionLost_ClosesHelpers`: running helpers of that message → `failed`, "the chat stopped before it finished", open steps ended; helpers of another answer untouched; an error in the second update leaves the message's code unset too.
  - `TestLIVE01_HelperSlackStepMarksOnStart`, `TestLIVE01_HelperStepOverLimitMarks` (`dropped_step` true: no event row, `used_live_slack` = 1, the conversation marked), `TestLIVE01_HelperBackstopAtFinalize` (the mark removed by hand comes back at the end).
  - `TestTurn_HelperSourcesPastLimit`: the sources of a dropped step are in `extra_sources_json`.
  - `TestTurn_HelperWriteFails`: goes through `failWrite`; the answer's text is still stored.
  - `TestTurn_HelperOfDeletedConversation`: rows gone by the cascade; a later event gives no error and no row.
  - `TestChat02_HelperStepsPersistedOnStart`: after `helper_tool_start` alone, a second handle reads the step with `ended_at` NULL, and `chat_turn_steps` has no new row.
  - `TestLIVE01_ArtifactEditLeavesNoTextInActions` gains the helper's step.
- [ ] **Step 2: Run** `go test ./internal/chatstore ./internal/db` — expected: FAIL.
- [ ] **Step 3: Write migration B** exactly as in spec §6. Down drops both tables, events first.
- [ ] **Step 4: Implement.** One short transaction per event through `t.write`. The upserts are on `(message_id, tool_id)` and `(helper_id, event_key)`; the key of a tool step is the call's id. Arguments go through `chat.StepArgs`. `finalize` calls `closeHelpersTx` inside its own transaction.
- [ ] **Step 5: Goldens and guards** — the `-update` command of Task 1; new functions join the LIVE-01 list with their reasons.
- [ ] **Step 6: Run** `go test ./internal/chatstore ./internal/db ./internal/chat ./internal/chatengine ./internal/purge`, `make test-swift FILTER='ChatTablesWriteGuardTests|DatabaseManagerChatFloorTests|LiveSlack01GuardTests'` — expected: PASS.
- [ ] **Step 7: Commit** `feat(chat): store the helpers of an answer`.

### Task 8: Claude process options, translator, limits

**Depends on:** Task 7. **Weight:** hard.

**Files:**
- Create: `internal/chat/claude_helpers.go` and test, `internal/chat/testdata/claude_helpers.ndjson`
- Modify: `internal/chat/claude_translate.go` (`claudeLine`, `Feed`, `translate`, `toolResults`, `closeLost`), `internal/chat/claude_backend.go` (`claudeArgs`, `claudeEnv`, the spawn)

**Interfaces:**
- Consumes: Task 7's events.
- Produces: `func (t *ClaudeTranslator) HelperByAgent(agentID string) (helperID, description string, ok bool)`; `const maxHelperEvents = 500, maxHelperText = 256 << 10, maxHelperTask = 64 << 10`; a backend option `ForwardHelpers bool`, set only for the main surface's warm session.

- [ ] **Step 1: Record the fixture.** One real run of the installed CLI in an empty folder with two helpers side by side (`--forward-subagent-text`), prompts about `acme`. Replace ids, paths, the session and the account. It must hold `task_started`, `task_notification`, interleaved results and one `uuid` per line. Run `bash scripts/leak-check.sh origin/main..HEAD` after the commit.
- [ ] **Step 2: Failing translator tests.**
  - `TestClaudeTranslator_Helpers`: each event has the right `helper_id`; two starts, two ends with the result of `task_notification.summary`; the prompt is not repeated as text; no `output_file` path in any event; `event_key` is `<uuid>:<index>`.
  - `TestChat02_HelperResultIsNotAChatStep`: the chat's own `tool_start` and `tool_end` events are the two `Agent` calls only, and no `tool_end` has an empty name.
  - `TestClaudeTranslator_HelperLineBeforeStart`; `TestClaudeTranslator_HelperResultFallback` (summary, else last text, else the call's result).
  - `TestClaudeTranslator_TurnEndClosesHelpers`: interrupted → no `helper_end` (`finalize` decides by the owner's Stop); else `failed`, "the helper did not finish"; `closeLost` ends their open steps.
  - `TestClaudeTranslator_AgentCallFailedBeforeStart`: no `helper_start`, one failed step of the chat.
  - `TestClaudeTranslator_NestedHelper`: a helper's own `Agent` call gives a second flat helper.
  - `TestClaudeTranslator_HelperLimits`: 500 events pass, the 501st text is dropped and counted; 256 KB pass; one more byte inside a two-byte letter is cut before the letter (`utf8.ValidString`); a tool over the limit keeps name and sources, loses arguments and has `dropped_step`; task and result are cut at 64 KB.
- [ ] **Step 3: Failing process tests.** Argument and environment tests: the flag and `CLAUDE_CODE_DISABLE_BACKGROUND_TASKS=1` for the main warm session, and the owner's own `=0` loses; an embedded chat's arguments are unchanged; the existing CHAT-04 guard passes. `TestClaudeBackend_NoForwardFlag` with a stub CLI: it exits with `unknown option '--forward-subagent-text'` → started once more without it, no error event; a second session of the same binary starts without the flag at once; a changed modification time tries the flag again; another early exit is not retried. The stub's process group is killed in `t.Cleanup`.
- [ ] **Step 4: Run** `go test ./internal/chat` — expected: FAIL.
- [ ] **Step 5: Implement.** `translate` sends a line with `parent_tool_use_id` to the helper branch first, whatever its type. The memory of binaries without the flag is per process: path and modification time.
- [ ] **Step 6: Run** `go test ./internal/chat ./internal/chatstore ./internal/chatengine` — expected: PASS.
- [ ] **Step 7: Commit** `feat(chat): helpers of an answer are events, not nameless steps`.

### Task 9: Who asks — the helper's name on an approval

**Depends on:** Task 8. **Weight:** hard.

**Files:**
- Modify: `internal/chat/controlproto.go`, `internal/chat/gate.go` (`ConnectorCall`, `BuiltinCall`, `ask`, `connectorCall`), `internal/chat/claude_backend.go` (wire the translator to the gate), `cmd/ai_session_gate.go:226,238`
- Test: `internal/chat/{gate_test,controlproto_test}.go`, `cmd/ai_session_gate_test.go`

**Interfaces:**
- Consumes: `HelperByAgent`.
- Produces: `permissionRequest.AgentID string`; `AskedBy string` on `ConnectorCall` and `BuiltinCall`; `GateOptions.Helper func(agentID string) (helperID, description string, ok bool)`; `func askedBy(description string) string`; in `cmd`: `func reasonWithAsker(reason, askedBy string) string`.

- [ ] **Step 1: Failing tests.**
  - `TestGate_AskedByHelper`: two helpers wait at once → two rows, each with its own name; each helper's step gets `helper_tool_wait` with its `action_id`, and no `tool_wait` is sent; allowing one leaves the other waiting. A request without `agent_id` is as today.
  - `TestGate_UnknownAgent`: "Asked by: a helper", and a plain `tool_wait`.
  - `TestAskedBy_OnePlainLine`: line breaks, tabs and control characters become one space; bidirectional control characters are removed; 120 characters at most, not bytes; an empty description gives "a helper".
  - `TestReasonWithAsker`: `Asked by: X` alone when the reason is empty, else on a new line after it.
  - `TestGate_AskedByIsNeverPolicy`: the decision, `AlwaysKey` and `AlwaysKeys` are equal with and without a description.
- [ ] **Step 2: Run** `go test ./internal/chat -run 'Gate|AskedBy|Control'` and `go test ./cmd -run 'SessionGate|ReasonWithAsker'` — expected: FAIL. Implement. Run — expected: PASS.
- [ ] **Step 3:** If the Mac's connector card compares `reason` with fixed texts (`ConnectorCallProposal`), prove with a case in its test that a reason with the new line still draws the same card.
- [ ] **Step 4: Commit** `feat(chat): an approval says which helper asked`.

### Task 10: Reading helpers — feed, `chat_helper`, phone filter, restart

**Depends on:** Task 8. **Weight:** hard.

**Files:**
- Create: `internal/chatengine/helpers.go` and test
- Modify: `internal/chatengine/{feed,parts,ops_mac}.go`, `internal/hub/slices/sources/chat_feed.go`, `WatchtowerChat/Sources/ChatWire/Models/{ChatFeed,ChatRequests}.swift`, `internal/db/live01_test.go`

**Interfaces:**
- Produces:
  - `FeedMessage.Helpers []FeedHelper \`json:"helpers,omitempty"\``, `HelpersMore int \`json:"helpers_more,omitempty"\``
  - `type FeedHelper struct { ID int64; ToolID, Type, Description, Status string; StartedAt wiretime.Time; EndedAt *wiretime.Time; Action string; Steps int; Rev, Error string }` — `tool_id` joins the helper to the answer's `Agent` step
  - Operation `chat_helper`: `{conversation_id, helper_id, after_seq}` → `type HelperPage struct { Task, Status, Result, Error string; Dropped int; Events []HelperEvent; NextSeq int64; HasMore bool }`
  - `type HelperEvent struct { Seq int64; Kind, Text, Name string; Args json.RawMessage; OK *bool; Waiting bool; Summary string; Sources []chat.Source; StartedAt wiretime.Time; EndedAt *wiretime.Time }`
  - Swift: `ChatFeed.Helper`, `ChatHelperPage`, request `chatHelper(conversationID:helperID:afterSeq:)`

- [ ] **Step 1: Failing tests.**
  - `TestFeed_Helpers`: order by `seq`; `action` is the open step's label; `rev` changes when a step ends without a new event; 51 helpers → 50 and `helpers_more` 1.
  - `TestChatHelper_Pages`: 450 events in pages of 200, 200 and 50; an event before `after_seq` that was open at the last read and has ended is sent again; a helper of another conversation and an unknown one give `not_found`.
  - `TestSourcesPart_Helpers`: the chat's sources, then the helpers', then `extra_sources_json`, without repeats.
  - `TestFilterFeed_PhoneHasNoHelpers`; `TestChatFeedSource_NoHelpers`: the encoded phone feed with and without helpers is byte-equal, so the size limit sees no difference. The relay operations list has no `chat_helper`.
  - `TestReattach_HelperReplayIsIdempotent`: a child replays its turn to a new engine; the rows equal a run without the restart.
- [ ] **Step 2: Run** `go test ./internal/chatengine ./internal/hub/slices/sources` — expected: FAIL.
- [ ] **Step 3: Implement.** "Changed since": the client sends the lowest `seq` it holds as open, minus 1, as `after_seq`, and replaces rows by `seq`; the server needs no state. Write that in the operation's comment and test it.
- [ ] **Step 4: Run** Step 2's command, `go test ./internal/db -run LIVE01`, `cd WatchtowerChat && swift test --filter 'ChatFeed|ChatOperation'` (an older engine without the fields decodes) — expected: PASS.
- [ ] **Step 5: Commit** `feat(chat): read the helpers of an answer`.

### Task 11: Shared live views

**Depends on:** none. **Weight:** mechanical. Workchat must not change.

**Files:**
- Move: `Views/Workbench/{WorkchatLiveLine,WorkchatStepsList}.swift` → `Views/Shared/Live/{LiveWorkLine,LiveStepsList,LiveAgentsList}.swift`
- Create: `WatchtowerCore/Models/LiveWorkSnapshot.swift`, `Views/Shared/Live/AgentFeedChrome.swift` (header and footer of `SessionChatSubagentView`)
- Modify: `WatchtowerCore/Services/WorkchatLivePresentation.swift`, `Views/Workbench/SessionChatSubagentView.swift`, the callers of the moved views

**Interfaces:**
- Produces (`package`):
  - `struct LiveWorkSnapshot: Equatable, Sendable` with `observedAt`, `conversation`, `startedAt`, `active`, `current`, `latest`, `agents`, `agentsState`, `agentsMore`, `steps`, `stepsMore`. The elements stay `SessionLiveAction` and `SessionLiveAgent`.
  - `LiveWorkSnapshot.init(_ live: SessionFeedLive)`
  - `LiveWorkLine`, with the arguments of `WorkchatLiveLine` and `snapshot: LiveWorkSnapshot?`
  - `AgentFeedHeader(backTitle: String, title: String, status: String, onBack: () -> Void)`, `AgentFeedFooter(text: String)`

- [ ] **Step 1: Screenshots before.** `make desktop-shots DESKTOP_SHOTS=<scratch>/before`, the Workchat screens only if the target can filter.
- [ ] **Step 2: Failing test** `LiveWorkSnapshotTests.testAdapterKeepsEveryField` (a `SessionFeedLive` with every field set). Run `make test-swift FILTER=LiveWorkSnapshotTests` — expected: FAIL.
- [ ] **Step 3: Move and adapt.** In `WorkchatLiveLineTests`, `WorkchatLivePresentationTests`, `WorkchatStepsPresentationTests`, `WorkchatAgentsListTests`, `SessionFeedSubagentObservationTests`, `SessionFeedSubagentTerminalTests` and `SessionSubagentLifecycleTests` only the construction of inputs may change. `git diff` of these files shows no changed `XCTAssert` line.
- [ ] **Step 4: Run** `make test-swift FILTER='LiveWorkSnapshotTests|WorkchatLive|WorkchatSteps|WorkchatAgents|SessionFeedSubagent|SessionSubagentLifecycle'` — expected: PASS.
- [ ] **Step 5: Screenshots after**, compared with Step 1: equal. Name a difference in the report instead of accepting it.
- [ ] **Step 6: Commit** `refactor(desktop): Workchat's live views are shared`.

### Task 12: Live line, agents list and helper feed in the chat

**Depends on:** Tasks 9, 10, 11. **Weight:** hard.

**Files:**
- Create: `WatchtowerCore/Services/Chat/{ChatLiveWork,ChatHelperFeedModel}.swift`, `Views/Chat/ChatHelperFeedView.swift`
- Modify: `Views/Chat/{ChatThreadView,ChatView}.swift`, `ViewModels/ChatViewModel.swift`, the step row in `ChatUI` (an `Agent` step with a helper opens it)
- Test: `WatchtowerDesktop/Tests/Core/{ChatLiveLineTests,ChatHelperFeedTests}.swift`

**Interfaces:**
- Consumes: `LiveWorkSnapshot`, `LiveWorkLine`, `AgentFeedHeader`, `AgentFeedFooter`, `ChatFeed.Helper`, `chatHelper(...)`.
- Produces:
  - `enum ChatLiveWork { static func snapshot(messages: [ChatFeed.Message], running: Bool, now: Date) -> LiveWorkSnapshot?; static func finishedHelpers(_ messages: [ChatFeed.Message]) -> [ChatFeed.Helper] }`
  - `@MainActor @Observable final class ChatHelperFeedModel { init(conversationID: Int64, helperID: Int64, load: @escaping (Int64) async throws -> ChatHelperPage); func refresh(rev: String) async; var page: …; var droppedLine: String? }`
  - `ChatViewModel.openHelperID: Int64?`, `openHelper(_ id: Int64)`, `closeHelper()`

- [ ] **Step 1: Failing tests.** `ChatLiveLineTests`: while the answer runs, the current action; after it, the line only when it used helpers, with their number; nothing when the next answer starts; agents: working first by start, finished under "2 finished", a failed one with its reason; a target or an embedded chat has no line. `ChatHelperFeedTests`: opening reads the page; a new `rev` reads only from the lowest open `seq`; two refreshes at once make one request at a time and the last `rev` wins; "12 events not shown"; switch of the chat, deletion and regeneration set `openHelperID` to nil; a read error shows Retry and keeps the rows; a waiting helper shows "Waiting for your approval in the chat" and **Show** closes the helper and goes to the card; a helper of an older answer opens from its step.
- [ ] **Step 2: Run** `make test-swift FILTER='ChatLiveLineTests|ChatHelperFeedTests'` — expected: FAIL.
- [ ] **Step 3: Implement** to mockup and spec §7: 22 pt line above the composer; Esc and a second click close the list; the helper feed stands in the place of the feed and the composer, with **‹ chat name** and the text "This helper works for the chat. Write in the chat itself."; no Stop on a helper.
- [ ] **Step 4: Feed position.** If target #3250 is in `main`, use its saved place. If not, keep the feed mounted under the helper view, hidden and not interactive. Either way a test opens and closes a helper and finds the same reading place. Warn session #534 before changing `ChatThreadView`.
- [ ] **Step 5: Run** Step 2's command and `make test-swift FILTER='ChatViewModelShellTests|WorkchatLiveLineTests'` — expected: PASS. Compare screenshots with the mockups in light and dark.
- [ ] **Step 6: Commit** `feat(desktop): an answer's helpers are visible in the chat`.

### Task 13: List fields

**Depends on:** Tasks 1 and 7. **Weight:** mechanical.

**Files:**
- Modify: `internal/chatengine/list.go`, `internal/chatengine/list_test.go`, `WatchtowerChat/Sources/ChatWire/Models/ChatList.swift`, `internal/db/live01_test.go`
- Test: `WatchtowerChat/Tests/ChatWireTests/ChatListDecodingTests.swift` (create)

**Interfaces:**
- Produces: `ListConversation.ArtifactCount int` (`artifact_count`), `AgentsRunning int` (`agents_running`), `PendingAt *wiretime.Time` (`pending_at`), `PendingTitle string` (`pending_title`), all `omitempty`; Swift `artifactCount: Int`, `agentsRunning: Int`, `pendingAt: Date?`, `pendingTitle: String?`.

- [ ] **Step 1: Failing tests.**
  - `TestReadList_ArtifactCountFollowsBranch`: every case of `current_artifacts_cases.json`; the count is the number of keys in `want`.
  - `TestReadList_AgentsRunningNeedsLiveLease`: live lease → 2; heartbeat older than 60 s, or the lease of another turn → absent.
  - `TestReadList_PendingTitle`: the title of `inboxfeed.ApprovalTextOf`, on one line, clipped by `maxLabel`; a tool without a text → `inboxfeed.ToolTitle`; with two pending rows the oldest is shown, and after it settles the second.
  - `TestReadList_NoScanOfArtifacts`: `EXPLAIN QUERY PLAN` has no `SCAN` of `chat_artifacts` or `chat_turn_helpers`.
  - `ChatListDecodingTests`: an older engine's row decodes with 0, 0, nil, nil.
- [ ] **Step 2: Run** `go test ./internal/chatengine -run ReadList` — expected: FAIL.
- [ ] **Step 3: Implement** in the query of `chatListRows`, joined on its `path` CTE; a NULL or missing leaf takes all messages of that chat, as `last_answer` does. `chatengine` may import `inboxfeed`: `inboxfeed` does not import it.
- [ ] **Step 4: Run** `go test ./internal/chatengine ./internal/hub/... `, `go test ./internal/db -run LIVE01`, `cd WatchtowerChat && swift test --filter ChatListDecodingTests` — expected: PASS.
- [ ] **Step 5: Commit** `feat(chat): the chat list counts artifacts and helpers`.

### Task 14: Left panel

**Depends on:** Task 13. **Weight:** hard.

**Files:**
- Create: `WatchtowerCore/Services/Chat/ChatPanelLayout.swift`, `Views/Chat/ChatWaitingCard.swift`
- Modify: `WatchtowerCore/Services/Chat/ChatHistoryGrouping.swift`, `ViewModels/ChatPanelModel.swift`, `Views/Chat/{ChatView,ChatSidebarView,ChatSidebarRow}.swift`
- Test: `WatchtowerDesktop/Tests/Core/{ChatHistoryGroupingTests,ChatPanelLayoutTests}.swift`, `WatchtowerDesktop/Tests/ChatPanelModelTests.swift` (create)

**Interfaces:**
- Consumes: Task 13's Swift fields.
- Produces:
  - `ChatHistorySectionKind.waiting`, first in `allCases`, title "Waiting for you"
  - `enum ChatPanelLayout { static let defaultWidth = 300.0; static let range = 200.0...480.0; static func width(stored: Double, available: Double) -> Double }`
  - `ChatPanelModel.pointerInside: Bool` (set by the view), `releaseFreeze()`, `isAnswered(_ id: Int64) -> Bool`

- [ ] **Step 1: Failing tests.**
  - `ChatHistoryGroupingTests`: a pinned chat that waits is listed once, in Waiting; the order there is the oldest `pendingAt` first, no `pendingAt` last; `state == .waiting` decides, so an older engine still fills the section; without a waiting chat the sections equal today's. The raw values of the kinds are not stored anywhere (grep before changing the order).
  - `ChatPanelLayoutTests`: 90 → 200, 2000 → 480, not a number → 300; not enough room → narrower, never under 200, and the stored value is unchanged; a stored `chat.historyVisible = false` stays false, and no stored value gives true.
  - `ChatPanelModelTests`: with the pointer inside, an update that would move or re-sort rows keeps the order and the sections, while title, counts and a deletion still apply; an approval answered elsewhere keeps its card with "Answered" and no **Open**; a new chat appears after the pointer leaves, one the owner made appears at once; ↑ and ↓ follow the order shown; the model's own write (pin, delete, Undo) applies at once.
  - `testFreezeEndsWithoutPointerExit`: `releaseFreeze()` gives the live order. The view calls it when the window resigns key, closes or hides, and when the panel is hidden.
- [ ] **Step 2: Run** `make test-swift FILTER='ChatHistoryGroupingTests|ChatPanelLayoutTests|ChatPanelModelTests'` — expected: FAIL.
- [ ] **Step 3: Implement.** `@AppStorage("chat.historyWidth")` and `PanelResizeHandle`. A waiting card has title, `pendingTitle` (else the tool's title), age and **Open**; no approve and no reject. A row shows helpers, then artifacts; zero is not drawn; the labels are "2 helpers working" and "3 artifacts", with singular forms. Under 240 pt the project name goes first.
- [ ] **Step 4: Run** Step 2's command and `make test-swift FILTER=ChatViewModelShellTests` — expected: PASS. Screenshots at 200, 240, 300 and 480 pt against the mockup.
- [ ] **Step 5: Commit** `feat(desktop): the chats panel is wider and shows what waits for you`.

### Task 15: Artifact list and tabs

**Depends on:** Task 6 and #3215 in `main`. **Weight:** hard.

Compared with what #3215 merged (`4ee52c7054`); spec §9 holds the result. The task also takes board #3301: another chat is never shown expanded, a failed save's line shows above an expanded panel, the browser opens behind an open edit.

**Files:**
- Create: `Views/Chat/ArtifactListView.swift`, `WatchtowerCore/Services/Chat/{ArtifactListPresentation,ChatArtifactListModel}.swift` and tests
- Modify: `ChatArtifactQueries.swift`, `ChatInspectorPolicy.swift`, `ArtifactPanelModel.swift`, `ViewModels/ChatViewModel.swift`, `Views/Chat/{ChatView,ChatInspectorContent,ArtifactPanelView,ChatSourcesPanelView}.swift`, `Views/AgentBrowser/BrowserPanelModel.swift`, `ArtifactChat05ScanTests.swift` (the scan gains the new views)

**Interfaces:**
- Produces:
  - `ChatArtifactQueries.currentList(_ db: Database, conversationID: Int64) throws -> [ChatArtifactRow]`; `struct ChatArtifactRow { id, key, kind, title, version, createdAt, edited, inLastAnswer, rowCount: Int? }`
  - `ArtifactListPresentation.fact(_ row: ChatArtifactRow) -> String?`
  - `enum ChatArtifactsPlace: Equatable { case list, artifact(key: String) }`, kept per chat in `ChatViewModel`
  - `ArtifactPanelModel.readyVersion: Int?`, `showReadyVersion()`
  - `ChatArtifactListModel` (`rows`, `failure`, `load(conversationID:)`): the rows of the chat on screen, read off the main actor

- [ ] **Step 1: Failing tests.**
  - `ChatArtifactQueriesTests.testCurrentListCases`: the shared fixture; the order is the newest `created_at` first.
  - `ArtifactListPresentationTests`: "edited by you", then "changed in the last answer", then "12 rows" ("1 row"); a document with none of them has nil.
  - `ChatInspectorPolicyTests` (changed on purpose): open with nothing selected shows the list; Artifacts and Sources are always there; Browser only by #3215's rule, never in a target or an embedded chat; width and open state come back after a restart; the header button opens the list, and closes the panel when that tab shows; no number without artifacts.
  - `ArtifactPanelModelTests.testFollowsOnlyTheNewest`: on the newest, not editing → moves to v5; on an old one → `readyVersion` 5 and nothing moves, **Show** moves; while editing Task 6's line wins.
  - `ArtifactPanelModelTests.testBranchSwitchWithOpenArtifact`: that branch's version, else the list. The place is remembered per chat; Open from the feed goes to the artifact; "‹ All 4" to the list.
- [ ] **Step 2: Run** `make test-swift FILTER='ChatArtifactQueriesTests|ArtifactListPresentationTests|ChatInspectorPolicyTests|ArtifactPanelModelTests|ArtifactChat05ScanTests'` — expected: FAIL. Implement. Run — expected: PASS. Count rows of a table off the main actor.
- [ ] **Step 3: Screenshots** against the mockup: list, empty list, one artifact, three tabs.
- [ ] **Step 4: Commit** `feat(desktop): the list of a chat's artifacts`.

### Task 16: Show changes

**Depends on:** Task 15. **Weight:** hard.

**Files:**
- Create: `WatchtowerCore/Services/Chat/ArtifactDiff.swift`, `Views/Chat/ArtifactDiffView.swift`, `WatchtowerDesktop/Tests/Core/ArtifactDiffTests.swift`
- Modify: `ArtifactPanelModel.swift`, `ArtifactPanelView.swift`, `ArtifactChat05ScanTests.swift`

**Interfaces:**
- Produces:
  - `enum ArtifactDiff { static func lines(old: String, new: String) -> [Line]; static func table(oldCSV: String, newCSV: String) -> [Row]; static func isAvailable(kind: String, hasPrevious: Bool, isEditing: Bool) -> Bool; static let maxWordLines = 20_000 }`
  - `struct Line { enum Kind { case same, added, removed }; kind; text: String; changed: [Range<Int>] }` (character offsets)
  - `ArtifactPanelModel.showsChanges: Bool`, `changes: ArtifactChanges?`

- [ ] **Step 1: Failing tests.** Equal texts → only `same`; empty old and empty new; one changed word in a line → a removed and an added line with only that word in `changed`; emoji and combined letters give valid ranges; a table: changed cell, added row, removed row, added column; 20,001 lines → whole lines, `changed` empty; not available for `html`, `event`, a first version and while editing. Model: the previous version is the one before it **on the visible branch** (v2 and v5 when v3 and v4 belong to another answer); a version change cancels the running comparison and its result is never shown; leaving and returning computes again.
- [ ] **Step 2: Run** `make test-swift FILTER='ArtifactDiffTests|ArtifactPanelModelTests|ArtifactChat05ScanTests'` — expected: FAIL.
- [ ] **Step 3: Implement.** `CollectionDifference` over lines; a removed run and the added run after it are paired by position, and words are compared inside a pair; detached task. `CollectionDifference` is slow on texts with nothing in common: cut the equal head and tail first, and when more than 20,000 lines are left in the middle, show it as one removed and one added block.
- [ ] **Step 4: Run** — expected: PASS. Screenshots of a document, code and a table, light and dark.
- [ ] **Step 5: Commit** `feat(desktop): show what changed in an artifact`.

### Task 17: Browser in the live line

**Depends on:** Tasks 12 and 15. **Weight:** mechanical.

**Files:**
- Modify: `WatchtowerCore/Services/Chat/ChatLiveWork.swift`, `Views/Chat/ChatThreadView.swift`, `WatchtowerDesktop/Tests/Core/ChatLiveLineTests.swift`

**Interfaces:**
- Consumes: `ChatViewModel.browserPanel` (`BrowserPanelModel`: `browser`, `status`, `address`, `lastAct`).
- Produces: `ChatLiveWork.snapshot(messages:running:browser:now:)`, where `browser: ChatBrowserActivity?` is `struct ChatBrowserActivity { site: String; action: String }`, made from that state by one adapter.

- [ ] **Step 1: Failing tests** in `ChatLiveLineTests`: site `flights.example.com` and action `Reading the results` give "flights.example.com · Reading the results" while this chat's browser works, the action text unchanged; another chat's browser is not shown; a closed browser or a failed app part → the line without the site; only the host is shown, never the path or the query; no second Stop.
- [ ] **Step 2: Run** `make test-swift FILTER=ChatLiveLineTests` — expected: FAIL. Implement. Run — expected: PASS.
- [ ] **Step 3: Commit** `feat(desktop): the live line says what the browser does`.

### Task 18: Guide, feature notes, inventory

**Depends on:** the last task of each part that ships. **Weight:** mechanical.

**Files:**
- Modify: `docs/guide/features/{ai-chat,ai-chat-artifacts}.md` (after `docs/guide/WRITING.md`), `docs/features/{chat-redesign,unified-chat,chat-workbench-parity,session-chat-feed}.md`, their summaries in `docs/features/README.md`, `docs/inventory/{chat,agent-actions}.md`

- [ ] **Step 1: Guide.** Editing by passages, the warning line, helpers and their approvals, Waiting for you, the artifact list, Show changes. Say that helpers work only in Claude chats. New screenshots have no live data.
- [ ] **Step 2: Inventory.** Changelog entries only: CHAT-02 (helper steps; guards `TestChat02_HelperResultIsNotAChatStep`, `TestChat02_HelperStepsPersistedOnStart`), LIVE-01 (helper steps mark; settled edits hold no text), AGENT-05 (one sentence on the scrub; guard `TestAgent05_ScrubStrandedArtifactEditKeepsStatus`). No existing sentence is weakened.
- [ ] **Step 3: Run** `go test ./docs/guide/ ./internal/kb/ ./internal/learn/`, `bash scripts/leak-check.sh origin/main..HEAD` — expected: PASS, clean.
- [ ] **Step 4: Commit** `docs(chat): artifact edits, helpers and the new panels`.

---

## Before the pull request (controller)

- [ ] Merge `origin/main` into the umbrella; renumber a migration that collides and release its claim.
- [ ] Run every job of `.github/workflows/*.yml` locally once, the phone's build and tests included (`ChatWire` and `ChatUI` changed). Name the jobs that cannot run here.
- [ ] Review of the whole branch, with `codex-review` beside it.
- [ ] By hand, in a build of the umbrella with a copy of synthetic data: (1) a document of about 30 KB edited in two places, and the same request as a full rewrite; write both times into the pull request; (2) two helpers at once, one of them asks for approval; (3) the app is closed while a helper works, then opened; (4) Workchat with agents beside it.
- [ ] `annotate_changes`, the pull request, green CI, merge, cleanup.
