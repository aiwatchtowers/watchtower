# Feature: Jira Custom Fields Discovery & Mapping

## Every field stored

The issue sync stores **every** non-empty custom field of an issue, not only the fields a board maps to a role (spec: `docs/superpowers/specs/2026-12-01-connections-screens-jira-fields-design.md` §3).

- **Request.** `searchIssues` asks for `fields=*navigable,-comment,-worklog,-attachment` (comments come through `getIssueComments`) and `expand=names`, plus the board's mapped field ids by id (a non-navigable `story_points`/`planned_end` field still arrives); `SearchResult.Names` carries the page's field id → name map. The exported `SearchIssues` (the create tool's landed-issue check) shares this request, and `GetIssue` (the write tools' mirror refresh) asks for the same fields with `expand=names`, so a row the write tools create (`newIssueRow` in `internal/tools`) gets its `custom_fields_json` from the same `jira.CustomFieldsJSON` the sync and the refetch use; a row already stored keeps its `custom_fields_json`.
- **Store.** `buildCustomFields` (`internal/jira/customfields.go`) builds `jira_issues.custom_fields_json`: field name → readable value. It skips `null`, `""`, `[]`, `{}` and an ADF doc with no text; flattens ADF (`extractADFText`); reads everything else through `extractDisplayValue`; caps a value at 2,000 characters (rune boundary, then `…`). The name comes from the page's `names`, then `jira_custom_fields.name` (`Syncer.storedFieldNames`, read once per issue search next to the field map), then the field id — never an empty key. Keys are decided over every field in the payload, empty ones included, in id order (numeric part as a number): the first keeps the name, later ones get `Name (customfield_N)`, suffixed again with the id while the key is taken (so no field overwrites another); a field named `_people` is suffixed the same way. Names come from the page-level `names` or a per-issue `issues[].names` (`Issue.Names`, which wins unless blank), whichever the response carries.
- **People.** A user picker's people with an account id go under `_people`, keyed by the same field key: `{"QA": "Quinn", "_people": {"QA": [{"id": "<account id>", "name": "Quinn"}]}}`; the value is their names joined by ", ". A picker whose users all lack an account id (deactivated) keeps the display names and no `_people` entry; in a mixed picker a user without an id is dropped from the value. Personal Data Reporting erases by key, so name keys work like the old role keys did.
- **Roles on top.** The board field map still drives `story_points` (the column) and `planned_end` (an empty due date). Role-only keys (`qa_assignee`, …) are no longer written; rows synced before keep them until rewritten.
- **raw_json.** `raw_json` keeps the standard fields only: `Issue.CustomFields` is never re-encoded, so no uncapped custom value reaches `get_jira_issue`. A person named only in a picker field is found through `custom_fields_json` — `AtlassianPeople` reads `_people`, and the PDR issue lookup (`atlassianCustomFieldIssuesSQL`) matches `instr(raw_json, id)` or `instr(custom_fields_json, id)`.
- **One-time refetch of stored issues.** Rows stored before this change hold only role keys, so migration `00214` adds `jira_sync_state.fields_refetch_after_id` (cursor: the last Jira issue id rewritten) and `fields_refetch_pending`, set to 1 only on the rows existing at migration time (a project first synced later already stores every field and is never walked). After an account's normal pass (after `syncHistory`), `Syncer.refetchFields` (`internal/jira/refetch.go`) walks each pending project of a selected board (`JiraFieldRefetchPending`; a deselected board's project stays pending until it is selected again) with `project = X AND id > <cursor> ORDER BY id ASC`, 100 issues a page and the same request as the sync (mapped ids included, `loadFieldNames` read first), and rewrites only `custom_fields_json` and `raw_json` of rows that exist (`UpdateJiraIssueCustomFields`, UPDATE by `account_id, key`): no insert, no `updated_at`/`synced_at`/status change, no watermark, so no automation event and no backfill. The cursor is stored after each page (`SetJiraFieldRefetchCursor`); an empty `issues` list clears pending (`FinishJiraFieldRefetch`). At most `refetchPagesPerPass` = 20 pages per account per pass, shared across projects. A 408/429/5xx (after the client's retries), a network failure or a response cut off mid-transfer, a 401 for an API token replaced mid-request, a database write error or a cancelled pass stops the refetch for that pass with the cursor kept — logged, the sync still succeeds — and the next pass resumes from the cursor; a lost account (`accountLost`, e.g. `ErrAuthRevoked`) fails the sync like every other phase. A failure the project itself causes and would repeat (a 4xx other than 408 and 429, a scope 401 included; a 200 that does not decode or has no `issues` list; a non-numeric issue id; a page that does not move the cursor) gives that project up: logged, pending cleared, its issues keep their old keys until they change in Jira, and the next project runs in the same pass. The refetch's log lines name the failure's class (status, account lost, cancelled, database write, …) and show the error text only as a fingerprint (FILES-01); a give-up the refetch built from ids alone is logged whole. A PDR erase racing a rewrite misses its compare-and-swap and erases the new value on its next run.

The sections below are the original design; where they say "role" for `custom_fields_json` keys, read "field name".

## Problem
Jira boards use custom fields extensively — story points, T-shirt sizes, QA assignee, environments, severity, etc. Currently Watchtower ignores ALL custom fields during issue sync. The `story_points` column in `jira_issues` is always NULL. Board profile analysis reports "no estimation field" for every board.

## Goal
Automatically discover and map useful custom fields per board, so that:
1. Story points / estimation are synced into `jira_issues.story_points`
2. Board profile knows which custom fields matter for this board
3. Other useful custom fields (QA, severity, environment, etc.) are stored and available for analysis

## Design

### Phase 1: Field Discovery

**1.1 Fetch all custom fields from Jira API**
- Endpoint: `GET /rest/api/2/field` (already works with current scopes)
- Returns ~100+ custom fields with: `id`, `name`, `schema.type`, `schema.items`
- Store in new DB table `jira_custom_fields`:
  ```sql
  CREATE TABLE jira_custom_fields (
    id TEXT PRIMARY KEY,           -- "customfield_10016"
    name TEXT NOT NULL,            -- "Story point estimate"  
    field_type TEXT NOT NULL,      -- "number", "option", "user", "array", etc.
    items_type TEXT NOT NULL DEFAULT '',  -- for arrays: "option", "user", etc.
    is_useful INTEGER NOT NULL DEFAULT 0,
    usage_hint TEXT NOT NULL DEFAULT '',  -- LLM-generated: "estimation", "assignee_role", "categorization", etc.
    synced_at TEXT NOT NULL
  );
  ```
- Run during `jira sync` or `jira boards analyze` if table is empty or stale (>24h)

**1.2 LLM-based field classification**
- Send the list of custom fields (id, name, type) to LLM
- LLM classifies each as useful/not-useful and assigns a `usage_hint`:
  - `estimation` — story points, t-shirt size, effort
  - `assignee_role` — QA, developer, PM, delivery manager
  - `categorization` — area, environment, severity, discipline
  - `tracking` — branch, merge request, checklist progress
  - `planning` — planned start/end, kick-off, delivery commitment
  - `skip` — internal Jira fields, SLA, rank, color, form metadata
- Store `is_useful` and `usage_hint` in `jira_custom_fields`

### Phase 2: Board-Level Field Mapping

**2.1 Per-board field mapping table**
```sql
CREATE TABLE jira_board_field_map (
  board_id INTEGER NOT NULL,
  field_id TEXT NOT NULL,        -- "customfield_10016"
  role TEXT NOT NULL,            -- "story_points", "qa_assignee", "severity", etc.
  PRIMARY KEY (board_id, field_id)
);
```

**2.2 Auto-mapping during board analysis**
- During `AnalyzeBoard()`, after fetching raw data:
  - Sample 10-20 issues from the board with `fields=*all`
  - Check which `is_useful` custom fields have non-null values
  - LLM decides per-board mapping: which field_id maps to which role
  - Store in `jira_board_field_map`
- The estimation field mapping feeds into `BoardProfile.EstimationApproach`

### Phase 3: Sync Custom Field Values

**3.1 Extract values during issue sync**
- In `upsertIssue()`, after parsing standard fields:
  - Look up board's field map from `jira_board_field_map`
  - For `story_points` role: extract numeric value → `issue.StoryPoints`
  - For other roles: store in a new `custom_fields_json TEXT` column on `jira_issues`
    ```json
    {"qa": "John Doe", "severity": "Critical", "environment": "Production", "branch": "feature/xyz"}
    ```
  - A user-picker role (a user object, or an array of them, carrying `accountId`) also keeps its people under the reserved key `_people` (`db.CustomFieldPeopleKey`; a role mapped under that name is skipped): `{"qa": "John Doe", "_people": {"qa": [{"id": "<account id>", "name": "John Doe"}]}}`. The display value stays the names joined by ", " (picker fields sharing a role merge their people; a role that also holds a non-picker value keeps no `_people` entry, so its ids are not reported from that role). Atlassian Personal Data Reporting (`docs/features/company-setup.md`) reports these ids and, for a closed account, empties its `name` (the bare id stays) and rebuilds the role's display value from the names left. Rows synced before the key existed carry no ids until their next sync.

**3.2 Update board profile with estimation info**
- If a `story_points` mapping exists → `EstimationApproach.Type = "story_points"`, `Field = fieldID`
- Feed custom field summary into LLM prompt for richer board analysis

## API / CLI

```
watchtower jira fields                    # list discovered custom fields
watchtower jira fields discover           # force re-discover from API
watchtower jira fields map <board-id>     # show/edit field mapping for board
```

## Files to Modify

### New files:
- `internal/jira/fields.go` — field discovery, LLM classification, board mapping
- `cmd/jira_fields.go` — CLI commands

### Modified files:
- `internal/db/schema.sql` — new tables: `jira_custom_fields`, `jira_board_field_map`; new column `custom_fields_json` on `jira_issues`
- `internal/db/jira.go` — CRUD for new tables
- `internal/db/models.go` — new structs
- `internal/jira/sync.go` — extract custom field values during issue sync
- `internal/jira/board_analyzer.go` — integrate field mapping into board analysis
- `internal/jira/models.go` — raw issue fields parsing

## Implementation Order
1. DB schema (tables + migration)
2. Field discovery from API + LLM classification
3. Board-level auto-mapping during analyze
4. Custom field extraction during issue sync  
5. CLI commands
6. Desktop UI (future — show custom fields in board profile)
