# Connections screens, Jira board search, every Jira field parsed — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Per-service pages in Connections, searchable Jira board lists, and a Jira sync that stores every non-empty custom field by name (plus a one-time resumable refetch of stored issues).

**Architecture:** Go: `searchIssues` asks for `*navigable,-comment,-worklog,-attachment` with `expand=names`; `convertIssue` stores every `customfield_*` under its human name (roles still fill `story_points`/due date); a per-project cursor in `jira_sync_state` drives a one-time refetch after each sync pass. Swift: a Core `JiraBoardFilter` feeds both board lists; `ConnectionsDetailSplit` shows a `KitSegmentedPicker` of `ConnectionPage`s for Jira and Slack.

**Tech Stack:** Go 1.26, goose SQL migrations, SwiftUI (macOS 14), GRDB, design kit.

**Spec:** `docs/superpowers/specs/2026-12-01-connections-screens-jira-fields-design.md` (approved, ask #2013). Mockups: `docs/design/mockups/connections-screens/README.md`.

## Global Constraints

- Stored custom field value: at most 2,000 characters, cut at a character (rune) boundary with `…` appended; ADF values flattened with the existing `extractADFText`.
- Key collision: second and later fields with the same name on one issue (ordered by field id ascending, numeric part compared as a number) get `Name (customfield_N)`.
- Name source order: the page's `names` map → `jira_custom_fields.name` → the field id.
- `raw_json` keeps the whole payload including `customfield_*` members.
- Refetch: `project = X AND id > <cursor> ORDER BY id ASC`, 100 per page, at most 20 pages per account per pass; rewrites only `custom_fields_json` and `raw_json` of existing rows; never touches `last_synced_at`, `updated_at`, status, comment counts; never inserts.
- Migration sets `fields_refetch_pending = 1` only on rows existing at migration time; new rows default 0.
- Jira pages: Accounts, Boards, People, Sync. Slack pages: Workspaces, Reaction commands. Picker only when a service has more than one page (Jira: only once a site is connected). Selected page in memory only.
- Board filter: case-insensitive substring over name and project key; All / Selected; site filter shown with more than one site; selected first, then name (localized case-insensitive). "Selected" for ordering and for the Selected filter is a **pinned snapshot** taken when the list loads, the filter changes or the view appears — ticking a box never moves or hides a row under the cursor.
- Empty filter result copy: `No boards match "<text>".` with a **Clear** button.
- New Desktop UI uses `KitSegmentedPicker` and `SearchField` (`Views/Common/SearchField.swift`); follow `docs/design/desktop-style-guide.md`.
- Public repo: sample data only (`acme`, `example.com`).

## Review Focus

1. A custom field whose value is an empty ADF doc (`{"type":"doc","content":[]}`) → not stored (empty after flattening).
2. A multi-user picker where every user lacks `accountId` (deactivated) → display names stored, no `_people` entry, no crash.
3. A response without `names` (a fake or an older endpoint) → `jira_custom_fields.name`, then id; never an empty key.
4. A board search with leading/trailing spaces (`"  plat "`) → trimmed before matching.
5. Opening Jira via a deep link while a board profile is drilled in → lands on the requested page with the drill-in closed.

Each has its test in the owning task below.

---

### Task 1: Sync stores every custom field by name

**Depends on:** none

**Files:**
- Modify: `internal/jira/client.go` (`searchIssues`, `searchFields` comment), `internal/jira/models.go` (`SearchResult.Names`, `Issue` re-encoding of custom fields), `internal/jira/sync.go` (`syncWithJQL`, `prepareIssueBatch`, `convertIssue`)
- Create: `internal/jira/customfields.go` (pure key/value building), `internal/jira/customfields_test.go`
- Modify tests: `internal/jira/sync_custom_fields_test.go`, fakes matching the search query in `fields_test.go`, `deletions_test.go`, `sync_status_category_test.go`
- Test: `internal/db/atlassian_people_test.go` (picker-only person found/erased under a name key)
- Modify: `internal/db/schema.sql` — the `jira_issues.custom_fields_json` column gets a comment `-- custom field name → readable value; "_people" holds picker account ids` (schema.sql is injected into the chat's AI prompt, so this is the chat's description of the column); regenerate golden + Swift test schema
- Docs: `docs/features/jira-custom-fields.md` (new "Every field stored" section at the top), `docs/features/README.md` summary line

**Interfaces:**
- Produces: `SearchResult.Names map[string]string` (`json:"names"`); `func (c *Client) searchIssues(ctx, jql string, maxResults int, nextPageToken string) (*SearchResult, error)` (no `extraFields`); `func buildCustomFields(values map[string]json.RawMessage, names map[string]string, fallback map[string]string) (fields map[string]any, people map[string][]db.CustomFieldPerson)` in `customfields.go`; `func (s *Syncer) convertIssue(ctx context.Context, issue Issue, boardID int, fieldMap []db.JiraBoardFieldMap, names map[string]string) (db.JiraIssue, []db.JiraIssueLink)`; `const maxCustomFieldValueLen = 2000`.

- [ ] **Step 1: Write failing tests in `customfields_test.go`:** `TestBuildCustomFields_StoresEveryNonEmptyFieldByName` (option, number, string, array of options, date → readable values under names from `names`); `TestBuildCustomFields_SkipsEmpty` (`null`, `""`, `[]`, `{}`, empty ADF doc → absent); `TestBuildCustomFields_NameFallbacks` (no `names` entry → fallback map name → id); `TestBuildCustomFields_SameNameCollision` (`customfield_10010` and `customfield_9` both "Team" → `"Team"` is customfield_9, `"Team (customfield_10010)"`); `TestBuildCustomFields_CapsLongValues` (2,500-rune value → 2,000 runes + `…`, multibyte text not split); `TestBuildCustomFields_FlattensADF`; `TestBuildCustomFields_PickerKeepsPeopleUnderFieldKey` (people under `_people["QA"]`); `TestBuildCustomFields_PickerWithoutAccountIDs` (names stored, no `_people` key).
- [ ] **Step 2:** `go test ./internal/jira -run TestBuildCustomFields` → FAIL (undefined).
- [ ] **Step 3: Implement `buildCustomFields`** reusing `extractDisplayValue`, `extractADFText`, `customFieldUsers`, `customFieldPeopleNames`.
- [ ] **Step 4:** run Step 2 command → PASS.
- [ ] **Step 5: Rewrite sync tests** in `sync_custom_fields_test.go`: `TestSync_MappedCustomFieldsReachTheIssueRow` → `TestSync_EveryCustomFieldReachesTheIssueRow` (keys are field names; `story_points` column still filled from a mapped field); `TestSync_FieldMapWrittenBetweenPassesIsUsed` → `TestSync_UnmappedFieldIsStored`; `TestSync_UserPickerCustomFieldsKeepAccountIDs` expects `_people` keyed by field name; replace `TestSync_PickerFieldsSharingARoleMerge` / `TestSync_PickerAndTextSharingARoleKeepNoPeople` with `TestSync_SameNameFieldsGetDistinctKeys`; add `TestSync_SearchRequestsAllNavigableFieldsWithNames` (query has `fields=*navigable,-comment,-worklog,-attachment` and `expand=names`); add `TestSync_RawJSONKeepsCustomFields`. Keep `TestSync_PlannedEndDueDateRules`, `TestSync_FieldMapReadErrorFailsTheBoard` unchanged.
- [ ] **Step 6:** `go test ./internal/jira -run TestSync_` → FAIL.
- [ ] **Step 7: Wire it:** `searchIssues` sends the new `fields` and `expand=names`; `syncWithJQL` passes each page's `Names` to `prepareIssueBatch` → `convertIssue`; the fallback map comes from `db.GetJiraCustomFields(accountID)` read once per pass next to the field map; `convertIssue` keeps the role switch only for `story_points` and `planned_end` and merges `buildCustomFields`' result into `custom_fields_json`; `Issue` gains a `MarshalJSON` that writes `CustomFields` back into `fields`, so `raw_json` carries them (update the `CustomFields` doc comment).
- [ ] **Step 8:** `go test ./internal/jira ./internal/tools ./internal/db ./internal/atlassianpdr` → PASS (update query-matching fakes as needed; `TestListJiraIssues_LeanRows` must pass unchanged).
- [ ] **Step 9: PDR test** `TestAtlassianPeople_PickerOnlyPersonFoundUnderFieldName` in `internal/db/atlassian_people_test.go`: an issue whose person is only in custom field "QA" (raw_json carries the id) is found by `atlassianCustomFieldIssuesSQL` and erased from `custom_fields_json`. Run `go test ./internal/db -run TestAtlassianPeople` → PASS.
- [ ] **Step 10:** update the docs listed above; `make lint-diff`; commit `feat(jira): store every custom field by name`.

### Task 2: One-time resumable field refetch

**Depends on:** Task 1

**Files:**
- Create: `internal/db/migrations/00214_jira_fields_refetch.sql`
- Modify: `internal/db/schema.sql` (`jira_sync_state` columns), `internal/db/jira.go` (refetch state funcs + `UpdateJiraIssueCustomFields`), `internal/db/models.go` (`JiraSyncState` fields), `internal/jira/sync.go` (call after `syncHistory`)
- Create: `internal/jira/refetch.go`, `internal/jira/refetch_test.go`, `internal/db/jira_refetch_test.go`
- Regenerate: schema golden + `WatchtowerDesktop/Tests/Support/TestDatabase+Schema.swift` (`go test ./internal/db/ -run 'TestSchemaGolden|TestDesktopTestSchema' -update`)
- Docs: `docs/features/jira-custom-fields.md` (refetch paragraph)

**Interfaces:**
- Consumes: Task 1's `searchIssues`, `buildCustomFields`, `convertIssue`.
- Produces: `func (db *DB) JiraFieldRefetchPending(accountID int64) ([]JiraFieldRefetch, error)` — only projects of the account's **selected** boards (`jira_boards.is_selected = 1`, same `account_id`); a deselected board's project stays pending and is walked if the board is selected again with `type JiraFieldRefetch struct{ ProjectKey string; AfterID int64 }`; `func (db *DB) SetJiraFieldRefetchCursor(accountID int64, projectKey string, afterID int64) error`; `func (db *DB) FinishJiraFieldRefetch(accountID int64, projectKey string) error`; `func (db *DB) UpdateJiraIssueCustomFields(accountID int64, rows []JiraIssueFieldsUpdate) (int, error)` with `type JiraIssueFieldsUpdate struct{ Key, CustomFieldsJSON, RawJSON string }` (UPDATE only, by `account_id, key`); `func (s *Syncer) refetchFields(ctx context.Context) error`; `const refetchPagesPerPass = 20`.

- [ ] **Step 1: Migration** `00214_jira_fields_refetch.sql`: Up adds `fields_refetch_after_id INTEGER NOT NULL DEFAULT 0`, `fields_refetch_pending INTEGER NOT NULL DEFAULT 0` to `jira_sync_state`, then `UPDATE jira_sync_state SET fields_refetch_pending = 1;` Down drops both columns. Mirror in `schema.sql`; regenerate golden and Swift test schema.
- [ ] **Step 2: DB tests** in `jira_refetch_test.go`: `TestJiraFieldRefetch_MigrationMarksExistingRowsOnly` (row existing before 00214 → pending; row inserted after via `UpdateJiraSyncState` → not pending); `TestJiraFieldRefetch_CursorAndFinish`; `TestJiraFieldRefetch_PendingOnlyForSelectedBoards` (pending row whose board is deselected → not returned); `TestUpdateJiraIssueCustomFields_UpdatesOnlyExistingRows` (unknown key → 0 rows, no insert; other columns and `updated_at` unchanged). Run `go test ./internal/db -run 'TestJiraFieldRefetch|TestUpdateJiraIssueCustomFields'` → FAIL, implement, → PASS.
- [ ] **Step 3: Refetch tests** in `refetch_test.go` with the package's fake Jira server: `TestRefetch_RewritesStoredIssuesAndFinishes`; `TestRefetch_ResumesFromCursorAfterStop` (stop after page 1 via cancelled ctx → next call requests `id > <last id of page 1>`); `TestRefetch_429KeepsCursor` (fake answers 429 with `Retry-After: 0` on every page-2 call, as `client_more_test.go` does, so the client's retries do not wait on wall-clock → cursor = page 1's last id, pending stays, `Sync` returns no error); `TestRefetch_5xxKeepsCursor` (500 on page 2, same expectations); `TestRefetch_DBWriteErrorKeepsCursor` (`UpdateJiraIssueCustomFields` fails via a closed/readonly handle seam → cursor not advanced past the failed page, error logged, `Sync` returns no error); `TestRefetch_ThenPDREraseRemovesPickerPeople` (after refetch writes `_people` under a field name, the PDR erase removes that person); `TestRefetch_PDREraseCASMissRetries` (erase reads the old value, refetch rewrites, erase's CAS misses → next erase run removes the person); `TestRefetch_PageCapPerPass` (25 pages available → 20 fetched, pending stays); `TestRefetch_NoInsertsNoWatermarkNoUpdatedAt` (issue missing locally not inserted; `last_synced_at`, `updated_at`, `JiraIssueMarks` unchanged → no automation event); `TestRefetch_NewProjectNotWalked`; `TestRefetch_401IsAccountLost` (returns the `accountLost` error like other phases).
- [ ] **Step 4:** `go test ./internal/jira -run TestRefetch_` → FAIL.
- [ ] **Step 5: Implement `refetchFields`:** for each pending project, pages of `searchIssues` with the cursor JQL; build rows with `convertIssue` (only its `CustomFieldsJSON`/`RawJSON` used); `UpdateJiraIssueCustomFields`; store the page's last numeric issue id; an empty page → `FinishJiraFieldRefetch`; stop at the page budget shared across projects. Call it from `sync` after `syncHistory`; a non-`accountLost` error is logged, not returned.
- [ ] **Step 6:** `go test ./internal/jira ./internal/db ./internal/daemon` → PASS; `make lint-diff`; commit `feat(jira): one-time resumable refetch of stored issues' fields`.

### Task 3: `JiraBoardFilter` in Core

**Depends on:** none

**Files:**
- Create: `WatchtowerDesktop/Sources/WatchtowerCore/Services/JiraBoardFilter.swift`, `WatchtowerDesktop/Tests/Core/JiraBoardFilterTests.swift`

**Interfaces:**
- Produces: `package struct JiraBoardFilter: Equatable { package var query: String; package var selectedOnly: Bool; package var accountID: Int64? ; package init(...) ; package func apply(_ boards: [JiraBoard], pinned: Set<String>) -> [JiraBoard] }` — `pinned` is the rowID snapshot of selected boards (see Global Constraints); the caller retakes it on load, on a filter change and on appear, never on a toggle.

- [ ] **Step 1: Tests:** `testMatchesNameAndKeyCaseInsensitive` (`"plat"` matches name "ACME Platform" and key `PLAT`); `testTrimsQuery` (`"  plat "`); `testSelectedOnly`; `testSiteFilter`; `testSelectedFirstThenName`; `testOrderUsesPinnedSnapshotNotLiveSelection` (a board ticked after the snapshot keeps its place and stays visible under Selected until the snapshot is retaken); `testEmptyQueryReturnsAll`.
- [ ] **Step 2:** `make test-swift FILTER=JiraBoardFilterTests` → FAIL.
- [ ] **Step 3:** implement.
- [ ] **Step 4:** same command → PASS; `make lint-swift`; commit `feat(desktop): JiraBoardFilter`.

### Task 4: Board search and filters in both board lists

**Depends on:** Task 3

**Files:**
- Create: `WatchtowerDesktop/Sources/Views/Settings/JiraBoardFilterBar.swift` (search field + All/Selected `KitSegmentedPicker` + site `Menu`, `No boards match` row)
- Modify: `Views/Settings/JiraBoardsSettingsView.swift`, `Views/Settings/JiraBoardChoiceView.swift`
- Test: `WatchtowerDesktop/Tests/JiraBoardFilterBarTests.swift`; design shots `jira-boards-search`, `jira-boards-no-match`, `jira-board-choice-search` (the add-account sheet) in `DesignShotCatalog`
- Docs: `docs/guide/connect/jira.md` board-choice step (per `WRITING.md`), `go test ./docs/guide`

**Interfaces:**
- Consumes: `JiraBoardFilter`.
- Produces: `struct JiraBoardFilterBar: View { @Binding var filter: JiraBoardFilter; let sites: [JiraAccount] }`; `struct JiraBoardNoMatchRow: View { let query: String; let onClear: () -> Void }`.

- [ ] **Step 1: Tests:** `testNoMatchCopy` (`No boards match "zzz".`); `testSiteMenuHiddenWithOneSite`; `testBoardsViewShowsSiteNameOnlyForAllSites` (pure helper `JiraBoardsSettingsView.showsSiteColumn(filter:siteCount:)`).
- [ ] **Step 2:** `make test-swift FILTER=JiraBoardFilterBarTests` → FAIL.
- [ ] **Step 3:** build the bar; in `JiraBoardsSettingsView` replace per-site grouping by `filter.apply(boards, pinned: pinned)` with `pinned` taken from `isSelected` on load, filter change and appear (not on the DB observation a toggle triggers); in `JiraBoardChoiceView` `pinned` = `chosen` at load and on filter change; keep Save semantics untouched.
- [ ] **Step 4:** same command → PASS; `make desktop-shots DESKTOP_SHOTS=<tmp dir>` and look at all three shots; `make lint-swift`; commit `feat(desktop): search and filter Jira boards`.

### Task 5: Pages per connection (Jira, Slack)

**Depends on:** none

**Files:**
- Create: `WatchtowerDesktop/Sources/WatchtowerCore/Models/ConnectionPage.swift`
- Modify: `App/AppState.swift` (`connectionPages: [ConnectionService: ConnectionPage]`), `App/AppState+Connections.swift` (`openConnections(_:page:)`), `Views/Connections/ConnectionsTabView.swift` (`ConnectionsDetailSplit` picker), `Views/Settings/JiraConnectionDetail.swift` (pages; drill-in only inside Boards/Sync), `Views/Settings/SlackConnectionDetail.swift` (split body into `workspacesPage` / `reactionCommandsPage`, banner above), callers: `App/AppState+Home.swift:119`, `App/AppState+Navigation.swift:136`, `Views/Inbox/ActionStripView.swift:160` (→ `.boards`), `openAccountConnection` (→ `.accounts`)
- Test: `WatchtowerDesktop/Tests/ConnectionsTabTests.swift`, `JiraConnectionDetailTests.swift`, `CompanyEntryPointsTests.swift`; design shots `connections-jira-pages`, `connections-slack-pages`
- Docs: `docs/features/connections-tab.md` (Jira section → pages; new "Pages" section), `docs/features/README.md` summary, guide Connections page, `go test ./docs/guide`

**Interfaces:**
- Produces: `package enum ConnectionPage: String, Hashable, CaseIterable { case accounts, boards, people, sync, workspaces, reactionCommands; package var title: String }`; `package static func pages(for service: ConnectionService, hasJiraSite: Bool) -> [ConnectionPage]` (Jira with a site → `[.accounts, .boards, .people, .sync]`, without → `[.accounts]`; Slack → `[.workspaces, .reactionCommands]`; others → `[]`); `func openConnections(_ service: ConnectionService? = nil, page: ConnectionPage? = nil)` (sets the page and clears a Jira drill-in through `AppState.jiraDrillInResetToken` or equivalent observable).

- [ ] **Step 1: Tests:** `testJiraPagesOnceASiteIsConnected` (replaces `testJiraDetailHoldsTheBoardsOnceASiteIsConnected`); `testJiraWithoutSiteHasNoPicker`; `testSlackPages`; `testOtherServicesHaveNoPicker`; `testBoardsLinksOpenBoardsPage` (Home Jira card, action strip `.boards`, navigation link); `testReconnectOpensAccountsPage`; `testDeepLinkClosesDrillIn` (Review Focus 5); `testPageSurvivesSwitchingServices`.
- [ ] **Step 2:** `make test-swift FILTER='ConnectionsTabTests|JiraConnectionDetailTests|CompanyEntryPointsTests'` → FAIL.
- [ ] **Step 3:** implement: picker above the detail in `ConnectionsDetailSplit` when `pages.count > 1` (Slack's shared-app banner moves above it); Jira Accounts = sites + Confluence sections, Boards = `JiraBoardsSettingsView` + board drill-in, People = `JiraUserMappingSettingsView`, Sync = `JiraSyncInfoView` + `JiraFeaturesSettingsView` + features drill-in.
- [ ] **Step 4:** same command → PASS; also `make test-swift FILTER='HomeLinkTests|NotificationRouteTests|EmptyStateCopyCoverageTests'`; regenerate and look at shots; `make lint-swift`; commit `feat(desktop): pages per connection`.

## Phase gate (controller, once, before merge)

Full `make test`, `make test-swift`, `make lint-all`, `go test ./cmd/...`, `scripts/leak-check.sh`, every other `.github/workflows/*.yml` job locally.
