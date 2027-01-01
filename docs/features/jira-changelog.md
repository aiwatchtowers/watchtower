# Jira status history and time in status

Watchtower keeps the status and assignee history of Jira issues and answers "how long was this in progress, and with whom" from it. Watchtower syncs no Jira worklogs, so this is its only time signal. There is no screen: the data and two read-only chat tools, and the model does the rest.

Spec: `docs/superpowers/specs/2026-10-02-jira-changelog-design.md`. Linear has its own history table and tools ([linear.md](linear.md)).

## Data and writers

All three tables are written only by `Syncer.syncHistory` (`internal/jira/changelog.go`, queries in `internal/db/jira_changelog.go`), carry `account_id` with `ON DELETE CASCADE`, and hold timestamps in `db.FormatJiraTime` UTC.

- `jira_issue_changelog`: one row per changed `status` or `assignee` field of one change. `*_value` is the status id or the account id, `*_string` the name. The rows of an issue are replaced as a whole.
- `jira_changelog_sync`: the cursor of an issue, the `updated_at` its stored history belongs to. An issue is due when it has no row or its `updated_at` moved.
- `jira_linked_issues`: a slim copy of link targets that are not in `jira_issues`; `fetch_error` is set for a key the site did not return.

Linked issues stay **out of `jira_issues` on purpose**: its readers (inbox Jira detector, memory, ideas, knowledge index, briefing, digests) must not see other teams' issues.

`UpsertJiraIssueBatch` replaces an issue's `jira_issue_links` rows by `source_key`, so a link removed in Jira goes away when the issue syncs again. A link between two synced issues is stored once, owned by the side written last, so link expansion follows both directions.

## The sync step

`syncHistory` runs near the end of `Syncer.Sync`, after issues, sprints and releases:

1. Prune linked rows that are now in `jira_issues` or that nothing links to. The unlinked ones lose their history too.
2. Refresh up to 200 linked issues (`linkedIssuesPerPass`), never fetched first, then oldest `synced_at`, with `POST /rest/api/3/issue/bulkfetch`. An issue returned under a key that was not asked for is dropped.
3. Fetch the history of due issues, newest `updated_at` first, with `POST /rest/api/3/changelog/bulkfetch`: 100 issues a request, at most 50 pages (past that nothing is stored).

`jira.changelog_issues_per_sync` caps step 3: default 500, `0` turns the whole of `syncHistory` off. `Syncer`'s own default is 0, and only the daemon's sync sets it (`SetChangelogLimit` in `cmd/sync.go`), so `watchtower jira sync` skips the step.

The scope is `read:jira-work`. In the steady state a pass costs about one changelog request per 100 changed issues and at most two linked-issue requests.

## Failures

- Only a lost account or a cancelled pass leaves the step. Anything else is logged and keeps the cursors, so the issues stay due.
- A batch that Jira rejects (a 4xx other than 429) is split in halves to isolate the bad issue, with at most 32 extra calls a pass (`splitCallsPerPass`). An outage is not split.
- The step never touches the project watermark. That watermark is the moment the project's pass **started** (`syncProject`, `InitialLoad`) and is stamped only after the comments are in. The next search overlaps it by two minutes only, so a stamp taken at the end would skip every issue updated during a long comment pass.

## The tools

`internal/tools/jira_history.go`, in `ReadTools()`, so on the main chat, the project MCP and the dev MCP.

- `get_jira_status_history`: at most 50 keys. Events with author and time, derived intervals, and `history` = `synced`, `stale` (the issue changed since) or `missing`.
- `get_jira_time_in_status`: by board, project or keys. `include_linked` is on by default, done statuses are left out by default, the period defaults to the last 30 days. Totals per assignee and status, per assignee, and the raw intervals clipped to the period (300 by default, 2,000 at most; the totals cover everything).
- Every answer carries a `note`: wall-clock time in a status, **not hours worked**.
- The timeline starts at `created_at`. The state before a field's first change is that change's `from`; without a change it is the current value.
- An issue without synced history is left out and listed. A done issue last updated before `since` is skipped, unless the caller asks for done time.

## Limits

- Wall-clock time only, no business hours. One hop of links, no parent, epic or sub-task.
- Two sites can hold the same key; `account_id` narrows, as in `get_jira_issue`.
- The history of an issue that left the selected boards stays until the account is deleted.
- A linked issue that moved to another key stays invisible until the issue that links to it changes and syncs again.
- A status seen only in history has no category and is listed in `statuses_without_category`.
