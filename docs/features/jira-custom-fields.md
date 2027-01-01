# Jira custom fields

Watchtower stores every non-empty custom field of a synced Jira issue under the field's own name. On top of that, AI finds out which fields matter and gives some of them a role on a board, so that story points and the planned end reach their columns and the board profile knows how a team estimates.

Spec: `docs/superpowers/specs/2026-12-01-connections-screens-jira-fields-design.md` §3.

## Every field is stored

- **Request.** `searchIssues` (`internal/jira/client.go`) asks for `fields=*navigable,-comment,-worklog,-attachment` with `expand=names`, plus the board's mapped field ids by id, since `*navigable` may leave one out. `SearchIssues` and `GetIssue` ask for the same fields.
- **Store.** `buildCustomFields` (`internal/jira/customfields.go`) makes `jira_issues.custom_fields_json`: field name to readable text. It skips empty values, flattens ADF, and cuts a value at 2,000 characters.
- **One builder for every writer.** The sync, the refetch and the write tools' mirror of a new row (`newIssueRow`, `internal/tools`) all use `jira.CustomFieldsJSON`. The mirror of a row that is already stored keeps its `custom_fields_json`.
- **Names.** From the issue's own `names`, then the page's, then `jira_custom_fields.name`, then the field id; never an empty key.
- **Same name twice.** Keys are decided in id order over every field in the payload, empty ones included, so a key does not change when its partner is empty. The first keeps the name, later ones become `Name (customfield_N)`, so no field overwrites another. A field named `_people` gets the suffix too.
- **`raw_json` holds the standard fields only.** `Issue.CustomFields` is never encoded there, so no uncapped custom value reaches `get_jira_issue`.

## People in picker fields

A user picker keeps its people under the reserved key `_people` (`db.CustomFieldPeopleKey`), keyed like the field:

```json
{"QA": "Quinn", "_people": {"QA": [{"id": "<account id>", "name": "Quinn"}]}}
```

- The value is the names joined by ", ". Atlassian Personal Data Reporting ([company-setup.md](company-setup.md)) reports the ids. For a closed account it empties the name and rebuilds the value from the names left.
- A picker whose users all lack an account id keeps the names and gets no `_people` entry. In a mixed picker a user without an id is dropped from the value.
- A person who appears only in a picker is found through `custom_fields_json`: `AtlassianPeople` reads `_people`, and `atlassianCustomFieldIssuesSQL` looks in both columns.

## Roles

- `jira_custom_fields` has one row per account and field: type, `is_useful`, `usage_hint`. `FieldDiscovery.DiscoverFields` (`internal/jira/fields.go`) fills it from `GET /rest/api/2/field`, without the `sd-` types; `ClassifyFields` asks AI which are useful. It is stale after 24 hours (`NeedsDiscovery`).
- `jira_board_field_map` has one role per account, board and field. `MapFieldsForBoard` samples the 20 newest issues of the project, and AI gives each useful field that has values a role. A field that was not in the sample is ignored; an answer with only such fields is an error, and the old map stays.
- `BoardAnalyzer.AnalyzeBoard` runs discovery when it is stale and maps a board that has no map, both best-effort. It passes the fields and roles to the board profile, which sets `EstimationApproach`.
- The sync reads two roles: `story_points` fills the column when the value is a number, and `planned_end` fills an empty due date when the value starts with a date. The other roles only inform the board profile.

`watchtower jira fields` lists the fields, `jira fields discover` runs discovery again, and `jira fields map <board-id>` shows a board's map or makes it (`--force` makes it again). Both AI calls are counted under the purpose `jira.fields`.

## The one-time refetch

Rows stored by an older version hold only role keys (`qa_assignee`). `Syncer.refetchFields` (`internal/jira/refetch.go`) rewrites them after an account's normal pass.

- **State.** `jira_sync_state.fields_refetch_pending` was set by migration `00214` only on the projects of that moment; a project synced first later needs no refetch. `fields_refetch_after_id` is the cursor: the last Jira issue id rewritten. A project waits while none of its boards is selected.
- **Walk.** `project = X AND id > <cursor> ORDER BY id ASC`, 100 issues a page, at most 20 pages (`refetchPagesPerPass`) per account and pass. The cursor is stored after each page; an empty page finishes the project.
- **It writes only `custom_fields_json` and `raw_json` of rows that exist**: no insert, no `updated_at`, no `synced_at`, no watermark. So it causes no automation event and no backfill.
- **Stops, resumes at the next pass:** 408, 429, 5xx, a network failure, an API token replaced during the request, a database write error, a cancelled pass. The sync still succeeds. A lost account fails the sync, as in every other step.
- **Gives the project up:** a failure that would repeat (another 4xx, an answer that does not decode or has no `issues` list, an id that is not a number, a page that does not move the cursor). It is logged, pending is cleared, and the issues keep their old keys until they change in Jira. The next project runs in the same pass.
- **Log lines** name the class of the failure and show the error text only as a fingerprint (FILES-01); a give-up the refetch built from ids alone is logged whole.
- A Personal Data Reporting erase that races a rewrite misses its compare-and-swap and erases the new value on its next run.
