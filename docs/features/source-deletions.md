# Source deletions and edits

A message, mail, comment or Jira issue that is deleted or edited at its source disappears or updates in Watchtower's raw tables, full-text search and the knowledge index. AI text made from it (digests, memory, ideas, briefings) stays as it is.

Spec: [`2026-10-17-source-deletions-design.md`](../superpowers/specs/2026-10-17-source-deletions-design.md). Contracts: SRCDEL-01..03 in [`docs/inventory/source-deletions.md`](../inventory/source-deletions.md).

## What each source detects, and when

| Source | Mechanism | Cadence |
|---|---|---|
| Slack | A `search.messages` listing compared with the stored rows (`internal/sync/deletions.go`); a missing row becomes a tombstone | The live window every cycle (UTC today up to now − 2 h, `liveDiffLag`), plus one stored past day per cycle (the sweep); both only after a completed live search |
| Gmail | Stored message ids compared with the account's full id listing, all mail except trash and spam (`internal/gmail/deletions.go`); archived mail stays | Once a day per account (`google_accounts.deletions_checked_at`); an incomplete listing leaves no stamp and is tried again next cycle |
| IMAP | UIDs compared with the synced folder, plus cleanup of rows stored under an old UIDVALIDITY (`reconcileDeletions`, `internal/imap/sync.go`) | Every sync |
| Jira comments | An issue's comments are replaced by what the refetch returns (`internal/jira/sync.go`) | Whenever the issue is refetched |
| Jira issues | A key-only `project = X` listing compared with the stored keys; each missing key is confirmed by `GET /issue/{key}` (404 or a new key = gone), then deleted with its comments, changelog and issue links; the inbox's text copies are blanked (`internal/jira/deletions.go`, `db.DeleteJiraIssues`) | Once a day per project, after a clean Jira pass of the account; the stamp is in memory, so a daemon restart checks again. A listing error, an incomplete listing or a failed confirm is tried again after 1 hour |
| Confluence | `extsync` reconciles it (a deleted comment stamps its page's `children_changed_at`) | Its own sync |

Linear has no such check: its sync flags archived and trashed issues, and a permanent deletion is not detected ([linear.md](linear.md)).

## The shared guard

`internal/sourcediff.Check(stored, listed, missing, floors)` refuses a diff when the listing returned 0 of at least `EmptyMin` stored rows, or when more than half of at least `HalfMin` stored rows would go. Floors (`EmptyMin`, `HalfMin`): `SlackFloors` {5, 10}, `MailFloors` {1, 1}, `IssueFloors` {1, 10}.

- **A complete listing comes first.** No API error and every page fetched. For Slack, matched ≥ `Total`, because Slack caps `pages` at 100 and reaching the last page proves nothing. For Jira, a listing that reports itself complete; a missing `total` means incomplete.
- **Every skip is logged** with source, account, range and reason.
- **Jira comments do not use `Check`.** A complete comment listing may be empty, and then it removes all stored comments of the issue.

## Slack

### The live window and the sweep

- The live window is clamped to what the forward query's `after:` date provably covers (`liveDiffWindow`). It starts no earlier than `after:` + 1 day at 12:00Z, the latest that a day in a profile's timezone can start (UTC−12).
- The sweep's cursor is `slack_accounts.deletion_sweep_day`, one per account. It walks from the newest stored day to the oldest, then starts over. It moves on after a finished day, a guard refusal or a skipped day, and holds on a rate limit or partial pages. The sweep also refreshes edited text.
- The sweep's query covers about three days around the swept day (`sweepSearchRange`), so the UTC day is covered in any timezone. `sweepMaxPages = 10` applies to that wider query; a bigger day is skipped and logged.

### Rows that are never judged

- Rows that search cannot see: with a subtype, bot posts, with an empty author or an author without a `users` row.
- Rows of other accounts or outside the range, and every channel that the listing returned nothing from in the range. The half rule counts only listed channels, so a small listed channel can lose more than half its rows in one cycle.
- A missing row whose ts lies between one page's last match and the next page's first match. Offset paging can skip a match there when the result set shifts between pages; the log counts these.

### Tombstones

- `db.TombstoneSlackMessages` keeps the row. It sets `is_deleted = 1`, blanks `text`, sets `raw_json = '{}'` and deletes the message's `reactions`, `files` and `media_items` rows. `ts`, `user_id` and `thread_ts` stay, so threads and ids still resolve.
- **It heals itself.** A later fetch that returns the message restores the text and `is_deleted = 0`, and the knowledge document gets the text back.
- **Readers skip tombstones** (`TestMessageReaders_SkipTombstones`). `GetOldestMessagesByTimeRange` keeps them on purpose: the digest's considered-mark needs them.
- **Inbox items** made from the message stay, but their text copies (`snippet`, `raw_text`, `context`, the message's entry in a channel item's mentions JSON) are blanked with the tombstone, and healing does not restore them. The `context` of other inbox items may still hold copies.

## Mail

- Mail is deleted, not kept as a tombstone. `DeleteGmailMessages`, `DeleteImapMessages` and `DeleteImapMessagesOutsideUIDValidity` blank `snippet`, `context` and `raw_text` of the inbox items made from it in the same transaction.
- Items are matched by channel prefix (`GmailChannelPrefix`, `ImapChannelPrefix`) plus the message id or UID as `message_ts`. A cleanup of an old UIDVALIDITY blanks every item of the account outside the current one.
- Gmail skips rows without a date; a store with only such rows skips the listing.

## Jira issues

- An empty listing never deletes, even for a small project: a project that the user can no longer see may list empty and answer 404 for each key.
- **Complete** means that a page reports `isLast` (`searchIssueKeys`, `fields=key`, `maxResults=5000`). A page with neither `isLast` nor a token, an issue without a key, a repeated token or more than 200 pages makes it incomplete.
- The stored keys are read before the listing, so an issue synced meanwhile is never judged. Only a project with `jira_sync_state.last_synced_at` is checked. A board whose project key is not a valid Jira key is skipped with a log line.
- **Confirming.** A refused diff sends no lookup and stamps the project for the day. An accepted one confirms at most `maxIssueConfirms` = 100 missing keys per project per check; the rest waits for the next day.
- An issue that Jira still returns under the same key is kept and remembered for the daemon run. Remembered keys are looked up after the ones not yet checked, longest-unchecked first, so they never hold a real deletion behind the cap.
- **What stays:** targets made from the issue, memory notes (their `jira:` refs fail closed), `issue_slack_links`, `jira_linked_issues` and AI text. Jira inbox items carry the bare key as `channel_id`, so their text copies stay while another account still stores a live issue under that key.

## The knowledge index follows

`kb_dirty(source, key, gen)` is filled by AFTER triggers in the same statement as the change, so every writer is covered: `messages_kb_dirty` (a change of text or `is_deleted`; marks the thread or channel-day key, for both OLD and NEW), `gmail_messages_kb_dirty` and `jira_comments_kb_dirty` (delete). Images have their own ([media-knowledge.md](media-knowledge.md)).

- The trigger key expressions and the Go key builders are a dual path, pinned by `TestSRCDEL03_TriggerKeysMatchSourceKeys`.
- `drainDirty` (`internal/kb/dirty.go`) renders each marked document again and deletes the mark only if its `gen` is unchanged (`TestDrainDirty_ReMarkDuringRenderSurvives`). A mark whose source document is gone is a delete.
- IMAP needs no mark: its key is one message, and every source but Slack reconciles in each run.
- A deleted Jira issue's document leaves through its comments' marks, or through the Jira reconcile when it had none (`TestRun_DeletedJiraIssueLeavesIndex`).

## Limits

- **Slack:** a rate-limited or incomplete search skips the live diff and the sweep for that cycle. The sweep's own 429 does not set `searchRateLimited`. A persistent database error tries the same day again.
- **Slack:** a day whose wider query needs more than 10 pages (about 1000 searchable messages) is skipped by the sweep; the live window has no cap. East of UTC after local midnight, the early hours of the UTC day before the live window are left to the sweep.
- **Losing access is not deletion** (owner decision). A Slack channel that the listing returned nothing from is never judged, so a channel the token can no longer search (left, archived) keeps its rows. For the same reason, deleting every message of a channel in a checked range is not detected.
- **Slack:** a message that search never indexes keeps its row until a full sync; a bot post is never tombstoned. `BackfillSearch` passes no listing and never tombstones (`TestBackfillSearch_NeverTombstones`).
- **Knowledge index:** a change of `thread_ts` alone does not mark `kb_dirty`. A hard-deleted Slack document waits for the daily reconcile.
- **IMAP:** a mail moved out of the synced folder counts as deleted.
- **Gmail:** mail restored from trash or spam after the daily check removed it may not come back. The forward sync queries `in:inbox after:<watermark>` on the message date, and the history backfill covers each date window once.
- **Jira:** an issue whose permission is restored, or that moved back, returns only when it is updated again. A project that the user can no longer see keeps its issues. Deleting every issue of a project, or more than half of ten or more, is not detected. Issues of a board that is no longer selected stay. `jira_linked_issues` (the cache of other boards) is not compared.

## Tests

`internal/sourcediff/guard_test.go`; `internal/sync/deletions_test.go`, `deletions_sweep_test.go`; `internal/db/kb_dirty_test.go`, `slack_deletions_test.go`, `mail_deletions_test.go`, `jira_deletions_test.go`; `internal/kb/dirty_test.go`; `internal/gmail/deletions_test.go`; `internal/imap/sync_test.go`; `internal/daemon/jira_deletions_test.go`; in `internal/jira`, `TestSyncComments_*`, `TestCheckDeletedIssues_*`, `TestSearchIssueKeys_*`, `TestIssueCurrentKey`.
