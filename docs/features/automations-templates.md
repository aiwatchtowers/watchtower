# Automation templates

The gallery of ready recipes: what ships, how `install-template` fills and writes a copy, and the rules the shipped scripts follow. Overview: [automations.md](automations.md).

The gallery is compiled in: `internal/automations/templates/index.json` and one recipe file per slug (`internal/automations/templates.go`). `TestTemplates_AllParseAndValidate` parses every file; a broken index panics at first use rather than giving an empty gallery.

| Template | Scope | Trigger | Permissions |
|---|---|---|---|
| `new-mail-summary` | personal | event `gmail.new_messages` | `gmail:read@*`, `llm:light` |
| `on-reaction` | personal | event `slack.reaction_added`, one emoji | `slack:read@*` |
| `jira-state-report` | personal | cron, Monday 9:00 | `jira:read@<PROJECT>`, `llm:strong` |
| `team-week-summary` | personal | cron, Friday 17:00 | `jira:read@*`, `people:read`, `slack:read@*`, `llm:strong` |
| `pr-review-rounds` | workbench | cron, 10:00 and 16:00 on weekdays | `shell:"gh pr list …"`, `session:start`, `llm:light` |
| `release-buttons` | workbench | three buttons: `release`, `deploy-test`, `deploy-stage` | `shell:"make <target>"`, `session:start` |

## Installing

`automations install-template <name> [--workbench <id>] [--param KEY=VALUE[,VALUE…]] [--render] [--json]`.

- A copy is indexed **unconfirmed and off** (AUTO-06, `TestInstallTemplate_InstalledUnconfirmedAndDisabled`).
- A workbench template needs `--workbench`; a personal one refuses it (`TestInstallTemplate_WorkbenchScopeRules`).
- An existing `<slug>.md`, or an index row for the slug (a removed one too), refuses the whole install before anything is written (`TestInstallTemplate_RefusesExistingSlug`). `release-buttons` installs its three files or none.
- **Rollback.** After any failure the install removes the files it wrote and their index rows, so a retry is not refused (`TestInstallTemplate_FailedWriteRollsBack`, `TestInstallTemplate_FailedRescanRollsBack`). What it cannot remove is named on stderr.
- A workbench recipe folder with a symlink in its path is refused before anything is created, because the scheduler never scans such a folder (`TestInstallTemplate_RefusesLinkedWorkbenchDir`). `save` has the same rule.

In the Mac app `AutomationTemplatePanelModel` renders the text first (`--render`, 500 ms after the last change), shows its hashed fields, and confirms only when the installed copy has the same hash: "This copy differs from what was shown — review it before confirming." For several files it stops at the first that differs (`testAuto06_TemplateConfirmsOnlyTheShownHash`, `testAuto06_LaterCopyDiffersStopsBeforeIt`).

## Parameters

- A line that holds `<KEY>` is repeated once per value; `<KEY[]>` becomes the values as a JSON array (`TestRenderTemplate_ListParam`). A repeated value is kept once.
- Each value must match `^[A-Za-z0-9_.-]+$`, because it lands in YAML and in JavaScript strings. A bad value or an undeclared key is an error and nothing is written.
- A parameter that is left out takes its default when it has one, else its placeholder stays and the copy does not parse.
- `PROJECT` of `jira-state-report` defaults to every active Jira project of the owner (`db.OwnerActiveJiraProjects`): a synced project of an enabled account with an open issue that the owner reported or is assigned to. With none the install is refused (`ErrNoActiveJiraProject`). Tests: `TestInstallTemplate_JiraProjectFromOwnerData`, `TestOwnerActiveJiraProjects`.

The `--json` keys of `templates` and `install-template` are read by the Mac app and pinned by tests in `cmd/automations_templates_test.go`.

## `new-mail-summary`

The script keeps the ids it has summed up, not a time mark: a time mark skips mail that syncs after a newer message was summed up.

- State is `mail = {base, boxes: {mailbox: {done: {id: minute}, floor?}}}`; minutes count from `base`, to keep an entry small.
- Each run lists the last **two days** of a mailbox, newest first, and pages back with `before` plus one second, so a second split across pages loses nothing. A message is new unless its id is in `done` or it is older than `floor`.
- It sums up at most 600 messages per mailbox, **the oldest first**, in `llm()` calls of 200, and marks only those done, after their summary is filed. Past the cap the title says `N of M messages`.
- **State bound.** All `done` entries share 56 KiB, about 2,400 Gmail ids. A mailbox over its share drops its oldest whole minutes and moves `floor` past them; mail older than `floor` is then skipped.
- The mailbox key is the name that `list_emails` returns in `account`, the same rule as the event's `account`, so one mailbox keeps one state (`testRunNewMailNamedTwoWays`). Old copies' `cursors` are migrated once (`testRunNewMailLegacyCursor`).
- A run by hand or on a schedule has no event and reads the mailboxes in the script's `scheduledAccounts`.
- Limits: past 200 messages in one second the rest of that second is skipped. A label rename, or an IMAP mailbox whose UIDVALIDITY changes, is summed up again once.

## The reports

- `jira-state-report` and `team-week-summary` halve their data until the one strong `llm()` input fits 190 KiB, counted by `inputBytes` as Go's JSON writes it: `<`, `>`, `&` and U+2028/2029 take 6 bytes. A plain byte count goes past the cap on Slack texts.
- `list_jira_issues` returns lean rows on every surface: no raw JSON, the description cut at 512 bytes with `DescriptionTruncated` (`TestListJiraIssues_LeanRows`). `get_jira_issue` has the whole issue.
- `TestTemplates_ProductionSizeReports` runs both over 200 large issues, 40 people cards and 2 KiB messages inside the recipes' budgets.

## Limits

- `pr-review-rounds` moves `last_round` only after a round that leaves no pull request behind. One past the 10-session cap, or whose session did not start, ended `error` or was `not_watched`, is left for the next round. Reviewed ones are marked in the state's `reviewed`, so the review's own comments do not bring them back. It declares `llm:light` and does not use it.
- `on-reaction` finds the text only among the channel's latest 200 messages; else the card names the channel id and has no link.

## Tests

`TestTemplates_DryRunE2E` (the dry-run journal of every template; an event comes from `EnqueueRequest.EventJSON`), `TestTemplates_RunE2E` (bursts, split seconds, late mail, migration, state budget), `TestInstallTemplate_PlaceholdersAndParams`, `TestInstallTemplate_PrintsTemplateNotes`.
