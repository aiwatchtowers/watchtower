# Behavior Inventory — Search indexes

> Each item below is a **behavioral contract** that must be preserved.
> Modifying or weakening the protecting test requires explicit approval
> from @Vadym.
>
> AI assistant: when writing a migration that rebuilds `messages` or
> `meeting_transcripts`, changing the `messages_fts`/`transcripts_fts`
> triggers, or adding a write to `messages`, read this file first. Any
> proposed change that would break a guard test or remove a contract must be
> raised as a question before touching code.

**Module:** `internal/db/migrations/00147_fts_rowid.sql`, `internal/db/migrations/00260_transcripts_prefix_fts.sql`, `internal/db/fts_rebuild.go`, `internal/db/messages.go`, `internal/db/search.go`
**Last full audit:** 2026-10-20

## SEARCHIDX-01 — Search index rows are keyed by their source row's rowid

**Status:** Enforced

**Observable:** `messages_fts` and `transcripts_fts` rows are keyed by their source row's rowid (`messages.rowid`, `meeting_transcripts.id`), and the triggers find a row to replace or remove by that rowid. A migration that rebuilds `messages` copies `rowid` explicitly (`INSERT INTO new(rowid, …) SELECT rowid, …`). No code path writes `messages` with `INSERT OR REPLACE`/`REPLACE INTO`; upserts use `ON CONFLICT … DO UPDATE`, which keeps the rowid. `transcripts_prefix_fts` (migration 00260, unstemmed words for the Meetings tab's search) follows the same rule: its rowid is `meeting_transcripts.id`, and its own three triggers replace or remove a row by it. It is contentless: a wrong row cannot be told from its text.

**Test guards:**
- Guard: `internal/db/search_indexes_contract_test.go::TestSearchIdx01_MigrationsKeepMessagesRowid`, `TestSearchIdx01_NoReplaceIntoMessages`
- Supporting: `internal/db/fts_rowid_test.go::TestMessagesFTS_TriggersKeepOneRowPerIndexableMessage`, `TestMessagesFTS_ReinsertUnderExistingRowidStaysConsistent`, `TestMessagesFTS_UpsertKeepsRowid`, `TestTranscriptsFTS_TriggersKeyedByID`, `TestFTSWrites_UseRowidLookup`, `TestMessagesFTS_WriteCostDoesNotGrowWithIndex`
- Supporting: `internal/db/transcripts_prefix_fts_test.go::TestTranscriptsPrefixFTS_TriggersFollowTheRow`, `TestTranscriptsPrefixFTS_SurvivesCompact`, `internal/dbencrypt/encrypt_test.go::TestEncrypt_KeepsTranscriptsPrefixIndex`

**Why locked:** A rebuild that renumbers `messages`, or a REPLACE that gives a message a new rowid, leaves index rows pointing at the wrong message or at none: search returns other messages' text or misses edits and deletions, silently. Keying by a column instead makes every message write scan the whole index again (quadratic sync batches, hook writes past their lock budget).

**Locked since:** 2026-10-20

## Changelog

- 2026-10-20: file created with SEARCHIDX-01, introduced by the rowid-keyed search indexes (board #872, owner approval in ask #364).
- 2026-12-19: channel stats (Go `GetChannelStats`, Desktop `ChannelStatsQueries.fetchAll`) now read `messages_fts` as the candidate set for the owner's mentions, joined to `messages` by rowid, with a full `LIKE` fallback while the index is pending (board #1286). SEARCHIDX-01 unchanged.
- 2026-12-25 (#274): `transcripts_prefix_fts` joins SEARCHIDX-01, with supporting tests for its triggers, compaction and encryption. `messages_fts`, `transcripts_fts` and their guards unchanged.
