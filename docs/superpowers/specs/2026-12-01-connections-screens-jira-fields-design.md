# Connections screens, Jira board search, every Jira field parsed — design

Board: target #2542. Asks #2008, #2009, #2010.

## Why

The owner sets up Jira across many sites and boards. Three things hurt today:

1. **Connections → Jira is one long scroll by site.** Sites, every board of every site, Confluence spaces per site, Features, User Mapping and Sync are stacked in one `ScrollView` (`JiraConnectionDetail`). The owner wants each connection to have its own screens.
2. **Finding a board is hard.** `JiraBoardsSettingsView` and `JiraBoardChoiceView` list boards grouped by site with no search or filter; with hundreds of boards the only way is scrolling.
3. **New board fields never reach Watchtower.** The sync requests a fixed list of standard fields (`internal/jira/client.go` `searchFields`) plus only the custom fields that already have a role in `jira_board_field_map` (`internal/jira/sync.go` `syncWithJQL`). A field without a role is never stored, so the chat, search and board analysis cannot see it. Getting a role needs three automatic gates (daily site-wide "useful" classification, a non-empty value in the project's last 20 issues, an LLM role pick) and there is no manual way past them.

The owner's own conclusion (conversation after ask #2009): rather than a chat that configures fields, **parse everything**.

## Goals

- Each connection opens as a set of screens instead of one scroll; a Jira site is a filter, not a page section.
- Boards are found by typing; selected boards are easy to see.
- Every non-empty custom field of a synced Jira issue is stored under its human name, readably, with no setup. A field added to a board shows up with the next sync.

## Non-goals

- No chat or agent that configures board parsing (ask #2009's option A is superseded by ask #2010).
- No Fields screen and no manual role editor.
- No change to how the board profile is analysed beyond what it reads (it keeps using roles).
- No change to Linear, Google, Calendar, Email detail content; they only gain the screen picker where they have more than one screen (they have one today, so they look the same).

## Anti-goals

- Re-syncing all issues must not look like a first sync: it must not start a history backfill, move the ideas Jira floor or re-fire `jira.issue_changed` automation events for every issue.
- Storing more people data must not escape Personal Data Reporting erase.
- `jira_issues` must not grow by the full raw payload of every custom field twice.

## Decisions

- Pain in point 1 is the one scroll by site; fix it with per-connection screens — ask #2008.
- Field setup by talking to an agent was the first wish — ask #2008; chat panel on the board screen chosen — ask #2009; both superseded: parse all fields, no setup chat — ask #2010 and conversation.
- Roles stay only for fields the app computes with (estimate → `story_points`, `planned_end` → due date), still assigned automatically — conversation, ask #2010.
- Plan: 1) screens per connection, 2) board search and filters, 3) parse all fields — ask #2010.

## Approaches (point 3)

- **A. Request every field, store custom ones by name (chosen).** The sync asks for `*navigable` minus heavy fields, keeps each non-empty `customfield_*` as `name → display value`. Zero setup; slightly bigger rows.
- **B. Keep roles, let the owner add fields by hand or by chat.** Rejected by the owner (ask #2010): it keeps the setup step he wants gone.
- **C. Store only `raw_json` with everything, read it at query time.** Rejected: values stay Jira objects (option ids, user objects), every reader has to decode them, and PDR erase would have to rewrite raw payloads.

## Design

### 1. Screens per connection

- `ConnectionsDetailSplit` gains a page picker above a service's detail (a segmented control from the design kit), shown only when the service has more than one page. Selection is per service in `AppState` (not persisted), defaults to the first page, and survives switching services within the tab.
- **Jira** pages: **Accounts** (sites with their accounts, and each site's Confluence spaces), **Boards**, **People** (User Mapping), **Sync** (Sync info and Jira Features). Before a site is connected only Accounts exists, so no picker shows. A board's profile still opens in place inside **Boards** with a back button.
- **Slack** pages: **Workspaces** (Slack mode, setup rows, connect section, accounts, the legacy workspace block) and **Reaction commands**. The shared-app banner stays above the picker.
- Other services keep one page.
- Every existing deep link (Choose Jira boards, Home's Jira card, `connect_jira_board` card, a day plan's Jira item) opens Jira on **Boards**; purge/reconnect links open **Accounts**.

### 2. Board search and filters

Applies to both `JiraBoardsSettingsView` (the Boards page) and `JiraBoardChoiceView` (adding an account).

- A search field matches board name and project key, case-insensitive, substring.
- Filter: **All / Selected**, and a site menu (All sites, or one site) shown when more than one site is connected. On the Boards page the site menu is the site filter that replaces per-site sections.
- Selected boards sort first, then by name. A row still shows its site's name when "All sites" is on.
- Empty result: "No boards match "<text>"" with **Clear**.
- Pure filtering lives in a small Core type (`JiraBoardFilter`) so it is unit-tested without views.

### 3. Every custom field parsed

**Request.** `searchIssues` asks for `*navigable,-comment,-worklog,-attachment` (comments already come through `getIssueComments`) and `expand=names`, which returns the page's `id → name` map. `extraFields` from the field map is no longer needed for requesting; the field map is still read for roles.

**Store.** `convertIssue` walks every `customfield_*` in `Issue.CustomFields`:

- skip `null`, empty string, empty array, empty object;
- key = the field's name from the page's `names` map, falling back to `jira_custom_fields.name`, then to the id; two fields with the same name on one issue get `Name (customfield_N)` for the second and later ones (ordered by id, so keys are stable across syncs);
- value = `extractDisplayValue` (today's readable text: option values, user display names, dates, joined arrays);
- user pickers keep their people under `_people`, keyed by the same field key, as today's roles do — so `atlassianpdr` reports and erases them unchanged (its erase rewrites by key and does not care whether a key is a role or a name);
- roles still apply on top: a field mapped to `story_points` still fills `jira_issues.story_points`, `planned_end` still fills an empty due date. Role-only keys (`qa_assignee`, …) are no longer written; the field's own name carries the value.

**Raw payload.** `raw_json` drops the `customfield_*` members before storing (they are already in `custom_fields_json` in readable form), so a row does not grow by the full payload twice.

**Readers.** `get_jira_issue` already returns `custom_fields_json` whole; `list_jira_issues` stays lean (AGENT-04 note, `TestListJiraIssues_LeanRows`). The board analyzer keeps reading roles from `jira_board_field_map`. The chat's Jira prompt section names `custom_fields_json` as "field name → value".

**One-time refetch of stored issues.** Existing rows hold only role keys until each issue is updated in Jira. A one-time per-account **field refetch** brings them over:

- migration adds `jira_accounts.fields_refetched_at TEXT NOT NULL DEFAULT ''`;
- after an account's normal sync pass, if it is empty, the syncer walks each synced board's project (`project = X`, paginated, newest first) with the same request and rewrites **only** `custom_fields_json` and `raw_json` of rows that already exist (no inserts, no other columns, no watermark change, no event published), then stamps `fields_refetched_at`;
- it runs in the daemon's normal Jira phase, to completion for the account in one pass; if the pass is cut short (daemon restart, error) the next pass starts over — rewriting a row twice is harmless.

## Failure, writers, races

- **Host closes mid-refetch / daemon restarts:** `fields_refetched_at` is stamped only after the last page, so the next pass starts over; rewrites are idempotent. Test: refetch stopped after page 1 → next pass rewrites all and stamps.
- **Jira fails mid-refetch (401/429/5xx):** the pass stops the refetch without stamping and without failing the normal sync; a 401 goes through today's `ErrAuthRevoked` path. Test with a fake client returning 500 on page 2.
- **`names` missing from a response:** fall back to `jira_custom_fields.name`, then the id. Test.
- **Writers of `custom_fields_json`:** the syncer (normal pass and refetch, one at a time per account under the daemon's Jira phase) and the PDR erase (`atlassian_people.go`, compare-and-swap on the old value). A refetch rewrite racing an erase: the erase's CAS misses and retries on its next run, which then sees the new value with the same `_people` and erases it. Sync wins over a concurrent refetch by construction (same goroutine, sequential). Test: erase after refetch removes picker people stored under a field name.
- **Account removed mid-refetch:** rows are updated, not inserted, so a purge that already deleted them leaves nothing to update.
- **Board page picker state:** in memory only; a relaunch opens the first page. No persistence, no migration.

## Guard tests and existing tests

- No `docs/inventory/` entry covers `convertIssue`, `searchIssues`, `custom_fields_json` keys or the Jira/Slack detail views (checked by grep). AGENT-04's `TestListJiraIssues_LeanRows` is unaffected (lean rows already omit `CustomFieldsJSON`).
- `internal/jira/sync_custom_fields_test.go`: `TestSync_MappedCustomFieldsReachTheIssueRow`, `TestSync_UserPickerCustomFieldsKeepAccountIDs` change their expected keys from roles to field names (rewritten, not weakened); `TestSync_FieldMapWrittenBetweenPassesIsUsed` changes to "an unmapped field is stored"; `TestSync_PickerFieldsSharingARoleMerge` and `TestSync_PickerAndTextSharingARoleKeepNoPeople` are replaced by same-name collision tests; `TestSync_PlannedEndDueDateRules` and `TestSync_FieldMapReadErrorFailsTheBoard` stay.
- `internal/jira/fields_test.go`, `deletions_test.go`, `sync_status_category_test.go`: request shape changes (`fields=*navigable…`, `expand=names`) — fakes that match on the query string are updated.
- `internal/db` atlassian people tests: unchanged contract; new test for name keys.
- Swift: `ConnectionsTabTests.testJiraDetailHoldsTheBoardsOnceASiteIsConnected` becomes "Jira shows Accounts/Boards/People/Sync pages once a site is connected"; `JiraConnectionDetailTests`, `CompanyEntryPointsTests` and the deep-link tests are checked for the page they land on; design shots `connections-*` regenerate.

## Promises → tasks → tests

| Promise | Task | Test |
|---|---|---|
| Page picker per service, Jira/Slack pages | Desktop screens | `ConnectionsTabTests` page tests, deep-link landing tests |
| Board search/filter/selected-first | Board search | `JiraBoardFilterTests` (Core) |
| Every non-empty custom field stored by name | Sync parse-all | `sync_custom_fields_test.go` rewritten |
| Name collisions stable | Sync parse-all | collision test |
| Pickers keep `_people`, erase works | Sync parse-all | picker + PDR erase test |
| `raw_json` without `customfield_*` | Sync parse-all | raw payload test |
| Refetch: one-time, no watermark/event/backfill, resumable | Field refetch | refetch tests (stamp, restart, 500, no events, no inserts) |
| Migration mirrored | Field refetch | `TestSchemaGolden`, `TestDesktopTestSchema` |
| Docs | each task | `docs/features/connections-tab.md`, `jira-custom-fields.md`, guide page for Connections/Jira |

## Left to the builder

- Exact segmented control and placement from the design kit.
- Whether the refetch page size is 100 (today's) or larger.
- Wording of empty states, following `docs/guide/WRITING.md`.
