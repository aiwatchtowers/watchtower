# Always-on hub: the journal

How a change made on one host reaches the other: triggers log it, Pack turns log rows into numbered batches, Ship saves them in the relay, Pull reads them on the other host and Apply writes them. Overview: [always-on-hub.md](always-on-hub.md). What may ship: [tables](always-on-hub-tables.md). Whose row it is: [accounts](always-on-hub-accounts.md). Contracts: [AOH-02, AOH-03, AOH-04, AOH-05](../inventory/always-on-hub.md).

Code: `internal/aoh/journal` (`triggers.go`, `markers.go`, `pack.go`, `ship.go`, `watermark.go`, `apply.go`, `order.go`) and `internal/aoh/peer` (record names and sealing). Only the host runner calls Pack, Ship, Pull and Apply, and never two at once.

## Triggers

- `TriggerSQL(role)` makes `handback_<table>_insert|update|delete` for each `Journal`, `JournalOwner` and `HostScoped` table. `RoleAOH` leaves out the `OneWay` tables.
- **A trigger logs no content**: the natural key, the op and the account. `payload` stays NULL (FILES-01, `TestFILES01_AOHJournalLogsNoRowText`). Gmail logs as `google`, the name that the purge uses.
- It fires only when there is no `handback_applying` row (no echo of an Apply), when the table's `Where` holds, and on a host-scoped table only for this host's own row.
- An update that changes the natural key logs the old key too, so that Pack ships its delete.
- `InstallTriggers` replaces the whole set in one transaction and tries one no-op write per op on every table. A table without a column that a trigger reads fails the install and the old set stays, instead of failing every later write (`TestAOHTriggersFailedInstallKeepsOldSet`).
- A set that is already right is found in a read-only transaction and left alone, so a start takes no write lock and does not change `schema_version` (`TestAOHTriggersCurrentSetNotRewritten`). Any difference takes the full install (`TestAOHTriggersStaleSetReinstalled`).
- `ClearStaleMarker` deletes a `handback_applying` row found at start, because it would silence every trigger. Apply is the only other writer of the marker and sets and clears it inside one transaction.

## Pack

`Writer.Pack(ctx, from)` returns the stored seqs from `from` on, oldest first, at most `MaxPackBatches` (16), after it packed new ones into the room left.

- **It ships current state, not history.** Log rows are grouped by (table, key) and each row is read now. Gone: a `delete`. The `Where` or `db.RecapNotPrivate` no longer holds: nothing, and its log rows are dropped. Else an `upsert`, with the scrub rules applied.
- **A stored seq never changes.** A resend ships exactly its rows and tags, minus what Ship withholds (`TestAOHPackResendIsImmutable`). A seq is never used again, also after a prune or a purge (`TestAOHPackReservedSeqNeverReused`).
- **Size.** A seq is measured with its final encoding, so each sealed record fits `secure.MaxEnvelopeBytes`. A single row that is too large is counted in `handback_skipped` (`oversize`) and never shipped.
- **Cost.** Log rows are read in pages of 5000 in a read-only transaction. The latest log row of each key is a seek on `idx_handback_log_key`, never a log scan (`TestAOHLatestLogQueryUsesKeyIndex`).
- **The account tag and the row come from one snapshot.** A delete takes the account of its key's latest log row, also when that is on a later page (`TestAOHPackDeleteTagAcrossPages`).

### What waits, unpacked

- A row whose NOT NULL parent has a change that is not packed in the same or an earlier seq. A child never ships before its parent, and held children do not starve later rows (`TestAOHPackHoldsChildOfHeldBackParent`, `TestAOHPackHeldChildrenDoNotStarveLaterRows`).
- A row whose nullable reference names a parent deferred in the same Pack (`TestAOHPackNullableChildFollowsDeferredParent`). A conditional reference (`RemapIf`) counts only on rows for which its condition holds.
- A row of an account that has no key yet, or that refers to one.
- A row whose account cannot be read (`?`): a calendar event without its calendar row, an Inbox key without its prefix. It never ships under "no account". It is read again when it changes or after `unresolvedRecheck` (15 min). An unresolved delete can never resolve: it is dropped and counted.
- Without the lease, the fenced rows (below).

Past `maxDeferred` (20000) a row that would wait is left for a later Pack, but the scan goes on: stopping it would never reach a parent logged after its children (`TestAOHPackDeferralCap`).

### Between the read and the write

The write is one short transaction. It stores a group only when every log row that it read is still unpacked and the row still has the same account. Otherwise the group waits for the next Pack, and every group whose NOT NULL parent it is waits with it (`TestAOHPackPurgeBetweenReadAndWrite`, `TestAOHPackWriteLeavesChildWithParent`).

### Watermarks ship last

Pack places projection rows last, and only while no row logged before the watermark's latest log row is still unpacked. Otherwise the peer would take over a watermark whose rows it never got. Ship checks the same before the first save and before each record, and a withheld row takes back every watermark after it. Rows of an unreadable account (`?`) do not hold it. Limit: the wait is not per account, so one row that waits for its account's key holds every watermark logged after it. Tests: `internal/aoh/journal/projection_order_test.go`.

## Ship

`Writer.Ship(ctx, saver, seq)` saves one record per tag under `jr/<baseline>/<host>/<seq>/<tag>`. `TransportSaver` seals it into the peer zone. The seq is marked shipped only after every save succeeded.

- **A seq not shipped yet is checked again, row by row.** Fenced without the lease, or the account lost its key or changed its tag: withheld, and it waits. The `Where` no longer holds: withheld for good. A tag without rows left ships an empty record, so the receiver never waits on a gap.
- **A shipped seq is final.** A resend ignores the fence and the keys; only a purge and privacy take rows out (`TestAOHShipResendOfShippedSeqIgnoresFence`).
- **The first save is kept.** A record already in the relay is never overwritten, even when its text differs, so a second save keeps the first relay order (`TestAOHTransportSaverKeepsFirstSave`). `applied/<self>` is overwritten each time.
- **One exception: a fence void** that takes rows of a record which may already be in the relay (`handback_ship_saving` names its seq). The void notes (seq, tag) in `handback_ship_replace` and Ship replaces the record with the rows left. The replacement carries `orig_seq`, the first relay order, so later edits merge the same for a peer that applied either copy (`TestAOHShipVoidReplacesSavedRecord`, `TestAOHFenceReplaceKeepsMergeOrder`). A peer that already applied the voided copy keeps it.
- `Prune` deletes seqs up to the peer's `applied_seq`, with their log rows. A seq saved but not marked stays until Ship marks it (`TestAOHPruneKeepsSavedUnmarkedSeq`).

## Fence: what ships without the lease

Only `Journal` rows are fenced. `JournalOwner` and `HostScoped` rows ship whoever holds the lease.

- **On the primary** the fenced rows wait until it holds the lease again. Not fenced are the tables that it writes without the lease (`primaryUnleased`): `meeting_recaps`, `meeting_notes`, `media_items` descriptions, `target_links`, `target_status_history`, `inbox_learned_rules`.
- **On the always-on host** each key with an unshipped change written after the cut-off is void as a whole: its rows in every unshipped seq and all its unshipped log rows are deleted and counted as `fenced_void`. The whole key goes because Pack ships current state, so its earlier changes would carry content from after the loss (`TestAOHPackVoidIsPerKey`). Other keys wait.
- **The cut-off is `Fence.VoidAfter()`**: the local time of the last renewal that the relay confirmed. Relay time and local time are never compared (`TestAOHFenceCutOffInLocalClock`). Zero voids nothing.
- Shipped log rows are never deleted by Pack or Ship (`TestAOHPackVoidKeepsShippedRows`). Guard: `TestAOHFencedHostShipsNoHolderRows`.

## Voided watermarks and sync cursors are rewound

A watermark of the always-on host already covers the void window. Shipped with its next change, it would make the peer skip a window that nobody shipped. So a void of such a key is sticky:

1. The void sets `handback_watermarks.voided_at`, and Pack leaves the key's log rows unpacked, with or without the lease.
2. When the host holds the lease again and no phase of the lost hold is open, `RewindVoidedWatermarks` puts each watermark back to `safe`, the furthest value that the peer has, or to empty when there is none. It deletes the key's unpacked log rows and clears the mark. The rewind never raises a watermark and is not journalled. The void pass waits for such an open phase too (`TestAOHVoidPassWaitsForLostHoldPhase`).
3. The runner's gate stays shut until no key is marked. The next sync processes the window again, and that ships.

`safe` is merged from the projection rows that this host shipped (at Ship's mark) and applied. Email `last_uid` and `uidvalidity` move as a pair: with no safe UID known under the present `uidvalidity`, `last_uid` goes to 0.

**Sync cursors of Journal tables** have the same rule (`cursorColumns`): `sync_state`, `jira_sync_state`, `linear_sync_state`, `history_backfill`, `history_backfill_considered`, `ideas_extraction_windows`.

- `safe` is the peer's latest copy, not the largest, because `oldest_synced_ts` runs down. With no copy the row is deleted and the cursor starts afresh.
- `history_backfill` goes back to its start instead, because a delete would cascade to its receipts. It drops its `chunk_failures`, and a run that the lost position had finished is `running` again; the owner's `paused` and `off` stay.
- `jira_changelog_sync` and `history_backfill_daily` need no rewind (`TestAOHCursorHoleAbsent`). The first writes the whole changelog with its cursor in one transaction; the second is insert-once, and the peer covers that day itself.

**`workspace.ideas_transcript_floor` is not rewound** (`hostLocalFloors`). It points at transcript ids, which never travel; lowering it would mine old meetings again (IDEA-01, `TestAOHRewindKeepsHostLocalFloors`).

**A seed under a rewind.** While a rewind is owed the seeder runs as fenced: a new seed waits, and a primary that asks for a reseed still hands the lease over (`TestAOHSeedWaitsForRewind`, `TestAOHReseedHandsTheLeaseOverWithRewindOwed`). When a seed is stored, the rewind logs each rewound key once more, because the void took its row out of the seed (`TestAOHRewindRelogsUnderSeed`). With no seed stored nothing is logged again. The seed has no end until the rewind ran (`TestAOHSeedEndWaitsForLeaseAfterVoid`).

Cost and limits:

- Work that the host already shipped from the window may be processed again. Done-once stamps without a `safe` run their seed or prune again.
- A first-run floor without a `safe`, such as Linear's `ideas_floor`, starts from now and skips the window.
- An IMAP window older than the initial-history days is not recovered after `last_uid` went to 0.
- The rewind takes the cursor back, not the outputs of the window. Digests, receipts or ideas that the host wrote there stay local and do not ship again.
- The wait sees only the runner's own phases. A `watchtower sync` started by hand before the loss is not waited for.

Guards: `internal/aoh/journal/cursor_void_test.go`, `TestAOHFencedHostShipsNoWatermark`, `TestAOHVoidStaysUntilRewound`, `TestAOHRegainedLeaseRewindsVoidedWatermark`, `TestAOHRewindWaitsForLostHoldPhase`, `TestAOHRewindOwedAcrossRestart`.

## Pull

- `Pull` pages the peer zone's changes and skips its own records and every seq at or below `applied_seq`, before it opens them. It returns a batch once every record named in the seq's `Tags` is there. It writes nothing, so a crash reads again from the caller's cursor.
- The cursor stays below the first record of an incomplete seq. A gap or an incomplete seq older than `ResendAfter` (10 minutes of relay time) asks again with `RequestResend` (`applied/<self>` with `resend_from`).
- Two copies of a record never mix: the newest by relay order gives both rows and order (`TestAOHPullTakesNewestCopyOfARecord`). A `Reset` page drops what earlier pages gave.
- Only a record under a key epoch that this host lacks holds the cursor, because the key may arrive. A malformed record is logged, counted and leaves its seq incomplete (`TestAOHPullHoldsCursorOnlyForMissingKeys`).

## Apply

`Apply` writes one seq in one `BEGIN IMMEDIATE` transaction: read `handback_applied`, set the marker, write the rows, raise `applied_seq`, clear the marker. A seq already applied is a no-op and a failure rolls all of it back (AOH-02).

**It waits** for an earlier seq (`WaitGap`), for an account not mapped here (`WaitUnmappedAccount`), for a NOT NULL parent that is not here (`WaitMissingParent`), and for its own begun ship (`WaitShipPending`, below).

**It skips, and never lets one row stop its writer:**

- Each row runs under a savepoint. One that the database refuses is recorded in `handback_apply_skipped` as `row_error` (`TestAOHApplySkipsRowTheDatabaseRefuses`). A FOREIGN KEY failure counts as a missing parent and waits.
- **A card's Inbox folder does not wait on the primary** (`automation_outputs.folder_id`, `outputFolderGone`). The primary owns the folder tree, so a folder it lacks was deleted there: a new card is inserted with no folder of its own and follows its automation's route, else the root (`TestApply_CardIntoADeletedFolder`); a card already here keeps its folder (`TestApply_ChangeOfACardMovedOffADeletedFolder`). On the always-on host the folder may still come with the config record, so there the batch waits (`TestApply_CardIntoAFolderStillToCome`).
- A missing parent waits until `OrphanAfter` (1 hour of relay time) after the resend ask, then its rows are recorded as `orphan` and the rest applies. The hour counts from the ask, not the save, so a seq saved days ago still gets its resend (`TestAOHApplySkipsOrphansAnHourAfterTheResendAsk`).
- `OneWay` rows are taken from the primary only, and rows of a class that never ships are dropped.
- A row that left the `Where` here (a target moved into a workbench) keeps the local state (`TestAOHApplySkipsRowThatLeftTheWhere`).

**It matches rows** by natural key. `[host, origin_id]` of this host maps to the local id, any other key gets a new local id (`TestAOHHostScopedRowsNeverCollide`). Special cases:

- `AltKey`: a living automation output updates the receiver's output of the same (automation, `output_key`).
- `target_links` is keyed by its UNIQUE columns. `target_status_history` keeps its id, because its only writers are workbench triggers whose rows never ship.
- An imported `llm_calls` row keeps its writer's `host`, so it never ships back.
- An owner recipe missing on the always-on host is inserted at its file in `ApplyHost.RecipeDir`. Missing on the primary, it was deleted there: it and its rows are skipped as `task21`. An update on the primary keeps its own file-derived columns.
- A nullable reference to a missing parent is written NULL and is not linked again when the parent arrives in a later seq.

**It marks `kb_dirty`** for messages, mail, Jira issues and comments, ideas and idea mentions (`TestAOH02_ApplyMarksKbDirty`, `TestAOHApplyMarksIdeas`).

`journal.ResolveRunCause` maps a `run:<id>` cause of the primary to the local run.

## Who wins

| Rows | Winner |
|---|---|
| Fenced `Journal` tables | The lease holder; the other host's rows are withheld |
| `primaryUnleased` tables | The primary; the always-on host does not write them while the primary does |
| `HostScoped` | The row's own host |
| `JournalOwner` (read, done, dismissed) | The later change in relay order |

Rules for owner state:

- **Relay order, never a host clock** (`TestAOHMergeOrderIgnoresHostClocks`). `handback_row_order` keeps the order of the change that the host holds. Ship and Apply write it and only raise it. On an equal order the primary wins (`TestAOHMergeTieGoesToPrimary`).
- **A local change not shipped yet wins outright**, because it will be saved later (`TestAOHApplySkipsRowWithNewerLocalChange`).
- **An edit that a peer made before it took this host's delete wins.** The peer skips the delete because it holds an unshipped edit. Its edit comes later in relay order, and the row comes back under its own id on both hosts (`TestAOHEditAfterPeerDeleteRestoresOwnRow`).
- **A seq saved but not marked already has an order.** Ship holds `shipApplyMu` from its first save to the mark. After a crash in that window `handback_ship_saving` makes Apply return `WaitShipPending` for a batch with owner state until Ship marks the seq (`TestAOHApplyAfterCrashedSaveWaitsForTheMark`). The wait has no time bound.

## Who writes the journal's tables

- `handback_log`: only the triggers insert, in the writer's own transaction. Pack pins rows to a seq and drops the ones that never ship. Ship unpacks withheld rows. Prune and the account purge delete.
- `handback_batches`, `handback_batch_rows`, `handback_ship_state`: Pack creates; Ship marks and deletes withheld rows; the purge deletes an account's rows. **The purge wins over both**, which write only rows that are still there (`TestAOHPackPurgeRaceLeavesRowsOut`, `TestAOHShipPurgeBetweenTagSaves`).
- `handback_watermarks`: the voids set the mark; Ship, Apply and `ProjectCursors` set `safe`; the rewind clears the mark; the purge and `journal.Leave` delete.
- `handback_applying`: Apply and the rewind, inside their transaction, and `ClearStaleMarker`.

## Failures

- **The host closes mid-ship, or the relay's answer is lost:** nothing is marked. The next Pack returns the same seq and Ship saves it again (`TestAOHShipDropMidSaveResendsAbsentSave`, `TestAOHShipRestartAfterUnmarkedSaveResends`).
- **Crash between Pack's read and write:** nothing is pinned.
- **Lease lost between Pack and Ship:** Ship withholds the fenced rows and ships every tag (`TestAOHShipLostLeaseWithholds`).
- **Crash with a void, a mark or a rewind open:** each is one transaction, so the key stays marked and the rewind is owed after the restart.
- **An always-on host that never holds the lease again** ships nothing of a voided key, and the peer keeps its own watermark (`TestAOHVoidHostGoneForGood`).

## Limits

- A row that leaves its `Where` by an update is not logged. The peer's copy of a recording turned private is withdrawn in another way: see [a recording turned private](always-on-hub-seed.md#a-recording-turned-private).
- A cascade delete of a child whose parent's `Where` no longer holds is not logged; the receiver cascades itself.
- A 900 KB seq holds the write lock well under 200 ms (`TestAOHApplyHoldsWriteLockUnder200ms`); keep row work inside Apply cheap.
