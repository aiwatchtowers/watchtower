# Catch-Up: absence recap

Catch-Up builds one recap of a period the owner was away for, and one button, **I'm caught up**, that marks the whole period read everywhere. Code: `internal/catchup/`, `internal/db/catchup_store.go`, `cmd/catchup.go`. Contracts: [docs/inventory/catchup.md](../inventory/catchup.md) (CATCHUP-01..04). Design: [2026-09-04-catchup-absence-recap-design.md](../superpowers/specs/2026-09-04-catchup-absence-recap-design.md).

## How a run goes

`Pipeline.Run`: resolve the window, insert a `building` row, top up, gather, compose, validate, persist.

- **Window** (`ResolveWindow`): automatic (from the last *acknowledged* recap's `period_to`, or 24 hours when there is none or it is not in the past), a preset (`today`, `yesterday`, `3d`, `week`), or custom `--from`/`--to`. The limit is 31 days: a longer custom window is an error, a longer automatic one is cut to 31 days and marked `WindowTruncated` in the coverage, so a long absence never turns into a permanent error. An end in the future is cut to now.
- **Top-up**: only when the window ends within 5 minutes of now, and never on a regeneration. It runs the channel-digest and the Gmail and Jira stream-digest pipelines over the tail that has no summary yet, each behind its own feature switch. A failed or skipped top-up is recorded in `coverage_json` and never fails the recap.
- **Compose**: One strong-tier `catchup.compose` call composes eight gathered window areas (digests, streams, meetings, transcripts, decisions, inbox, tracks, targets) into `tldr`, topics, decisions, meetings and `needs_you`. `internal/digest/tier_scan_test.go` cites this sentence. A window with nothing in it gives an empty ready recap and no AI call.
- **Validate**: every `[area#id]` reference is checked against what was gathered. An unknown one is dropped and counted; an item left with no reference is dropped.

## Caught up

`Pipeline.Acknowledge` (CLI `catchup ack`) and the tower's `catchup.acknowledge` (the Mac's button) are one Go writer, `db.AcknowledgeCatchupTx`. It marks the window read on five `read_at` surfaces (channel digests, stream digests, tracks, inbox items, briefings) in one transaction, and a second press changes nothing. Which rows count as inside the window is in CATCHUP-01.

## Feedback and regeneration

- Each topic takes a thumb and a comment (`catchup feedback`, `SubmitTopicFeedback`). A thumb alone is only stored. A comment makes one `catchup.learn` call that derives learned rules for the source pipelines.
- A comment about how the recap is presented rebuilds the whole recap with the correction applied, in a new row with `regen_of_id`.
- The same rating and comment sent again adds no second `feedback` row. If the rebuild it asked for had failed, only the rebuild runs again (`regenFailed`).
- The correction is kept in `coverage_json.correction`, so Retry on a failed regeneration applies it. The always-on journal ships that column (`internal/aoh/journal/tables.go`), so a linked host gets it too.

## Data and failures

- Table `catchup_recaps` (migration 00061). Every run, a regeneration included, inserts a new row.
- A failed run leaves its row `failed` with the error.
- A recap left in `building` because its process died is failed by the next `catchup run` after 30 minutes (`reapStaleRecaps`).

## Dual paths: change both sides

- **Stale recap.** The Desktop applies the same 30 minutes and the same error text when it reads the row (`CatchUpRecap.init(row:now:)`), without writing it.
- **Automatic window.** `CatchUpAutoWindow` (Swift) mirrors the automatic branch of `ResolveWindow` for the caption shown before a build.
