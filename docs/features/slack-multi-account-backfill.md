# Slack backfill of one account

`watchtower slack backfill --account N --from D --to D` fetches up to 31 local days of one Slack account again and digests only what no digest covered. It repairs a gap, for example after an account was signed in to a wrong team. It is not the history backfill of a new account, which is [history-backfill.md](history-backfill.md).

Part of [slack-multi-account.md](slack-multi-account.md). Code: `internal/slackbackfill`, `cmd/slack_backfill.go`.

## One run

1. It takes the 2-day chunks of the history backfill, newest first (`historybackfill.NextChunk`), and runs `BackfillSearch` for each.
2. With `digest.enabled` it then digests, per channel and UTC day, the messages that no digest covered (`RunBackfillWindowChannels`), and rebuilds the day's rollup (`RunBackfillDayRollups`).
3. The chunk line counts the channel days whose messages lay inside an existing digest: they are saved but not digested again.

**What it does not write:** no `history_backfill` row (BACKFILL-01), no receipt (`history_backfill_considered`, `history_backfill_daily`), no watermark and no inbox items. Without receipts a later run over the same day sees what was fetched since and builds the rollup again.

## What counts as covered

`coveredChannels` (`coverage.go`) is the one place of the rule. A channel's UTC day is covered when both are true:

- one of the channel's digests that overlap the whole day already existed when the day was decided (its id is at most the ledger's `digest_id_max`);
- the period of that digest held one of the day's messages stored before the first fetch of the range.

The second part exists because the first forward digest after a gap starts at the end of the previous digest. It spans days of which it never saw a message, so it is excluded.

## The ledger

`<workspace>/slack_backfill_ledger.json` holds, for each account and day, `excluded` (digest ids), `digest_id_max`, `rollup_pending` and `decided_at`. Ids and dates only.

- It is written at the first run over a day, with digests on or off, for every UTC day the searches can store (`sync.BackfillSearchDays`). A later run finds the messages that the first one stored, so it could not compute the decision again.
- A day decided before the account's latest finished purge is decided again, because the purge deletes the digests but not this file (PURGE-02). Its pending rollup stays.
- One run per workspace holds `slack_backfill_ledger.json.lock`. A second run is refused.

## What gets digested

- Nothing above the channel's forward mark (`db.ChannelForwardMarks`, else the first-run lookback): that belongs to the forward digest (BACKFILL-02).
- Periods of digests written since the decision are cut out (`uncovered`), the backfill's own included, so a second run digests nothing.
- A span loads `(from, to]`: a message exactly on `from` belongs to the day or digest that ends there.
- The channel's digests are read again under the digest lock at every pass. One that covers the start of the span moves the start. One that starts inside the span holds the channel, leaves the day unfinished and makes the run ask for another run. So nothing is digested twice and nothing before such a digest is skipped.
- `rollup_pending` is saved before the first digest and cleared only after the rollup succeeds.

## Failures

- It refuses a removed, disabled, revoked or purged account. It also stops when the account's purge runs or finished since the start. It checks before each chunk and each digest day (PURGE-01).
- It stops at the first chunk it cannot finish (rate limit, digest lock) and names the `--to` that continues there. The next run keeps the decisions.
- `AllowedSources` guards it like every Slack command.

## Limit

On a UTC day that already has a digest for a channel, fetched messages are stored and searchable but not digested, also those outside every digest period. A digest written after the decision does not cover the day, but messages inside its period are not digested either.
