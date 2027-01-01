# Always-on hub: seed, settings and memory copy

How a new always-on host gets the primary's state, how a host that fell too far behind gets it again, and the two things that travel outside the journal: the settings (`config` record) and the memory vault copy. Overview: [always-on-hub.md](always-on-hub.md). Contracts: [AOH-02, AOH-03](../inventory/always-on-hub.md). The journal itself: [always-on-hub-journal.md](always-on-hub-journal.md).

## Seed and reseed

`internal/aoh/seed` (`Seeder`) runs when a host is linked, and again when a host needs a seq that its peer can no longer send. The snapshot is made of ordinary journal seqs, so Pack, Ship, Pull and Apply carry it like any change.

**The exchange** travels in the two `applied/` records. The asker publishes `SeedAsk` (a request id). The producer answers with `Seed` (`journal.SeedOffer`):

- `Skip`: the seq that the asker moves its applied seq to (`journal.SkipTo`). Seqs before the seed may be gone, so nobody waits for them.
- `End`: the last seq that holds a seed row. `Done`: every seed row is packed. An empty seed ends at 0.
- `Mem`: the version of the full vault copy.
- `Wait`: the producer may not log yet.

### The producer

On a new request the producer:

1. Maps its own accounts. Without this, Pack holds back every account's rows.
2. On the primary, waits until its `config` record is in the zone. Nothing ships before it (`TestAOHSeedPublishesConfigFirst`).
3. Plans a full vault copy (`TestAOHSeedShipsFullVault`).
4. Logs the snapshot in one transaction (`journal.SeedLog`): every row that it ships, raw tables within `journal.SeedWindow` (30 days) or kept by `SeedKeep` (open tracker issues), and the watermarks as projection rows (`TestAOHSeedRawWindowIs30Days`, `TestAOHSeedShipsProjections`).

- **An always-on host without the lease** logs nothing, because Pack would void the rows. It answers `Wait`, and the asker hands the lease over through the ordinary hand-back (`TestAOHSeedFromAOHWaitsForLease`, `TestAOHReseedFromFencedAOHHandsTheLeaseOver`). The asker yields once per peer record, so the old record of a quiet peer does not take the lease away again and again (`TestAOHYieldOncePerPeerRecord`).
- **`End` is set** once every seed row is packed, or once Pack came back empty while this host held the lease, before and after the ship. An empty Pack of a fenced host does not count (`TestAOHFencedShipIsNotDrained`). Rows that still wait for a sign-in or an account key ship later, like any change.
- **The seed is cleared** once the asker dropped its ask and applied up to `End`.
- **Seed markers** live in `handback_applied` under writer names that start with `#`. They are never read as a writer (`TestAOHSeedMarkersStayOutOfApplied`).

### The asker

The always-on host asks for its first seed itself. Either host opens a reseed when the peer answers a resend ask with seqs that it no longer stores (`AppliedRecord.ResendGone`); there is no timer. The steps:

1. **Set aside** the rows that it did not ship (`journal.SetAside`). Pack and its own seed skip them. There is no global hold on shipping: two hosts that ask each other would block each other.
2. Ask, skip to `Skip`, apply to `End`.
3. Wait until the config record is applied and the vault copy is moved in.
4. **Replay** the rows that it set aside (`journal.Replay`). The local change that did not ship wins over the snapshot, a deleted row is deleted again, and these rows then ship.

Until step 4 is done the gate refuses every gated phase (`TestAOHSeedGateWaitsForVaultManifest`, `TestAOHExpiredJournalReseedsBeforePhases`). The primary does not ask the lease back during its own reseed (`TestAOHRequestHandbackWaitsForOwnReseed`).

Rules of set aside and replay:

- A seed row is no change of this host. A key that is only in this host's seed ships on. A key that was also changed here is set aside and its seed rows are dropped, because Replay would read them as a newer edit (`TestAOHSetAsideSkipsSeedRows`, `TestAOHSeedSkipsSetAsideKeys`).
- Replay runs only after the skip. It leaves generated columns out and skips a key that was edited here after the set-aside (`TestAOHReplayGeneratedColumnsAndNewerEdit`).

**A tail that is gone without a gap.** When every seq that a host misses is gone from the relay, no pull shows a gap. So the take-over gate asks the giver for the tail after `ResendAfter` without progress; the answer `ResendGone` opens the reseed (`TestAOHHandBackOverExpiredTailAsksAndReseeds`, `TestAOHTakeoverGateAsksTail`). A seq that is incomplete in a pull is asked for from the writer's first seq not applied, not from its own, because a higher ask could hide a lost range below it (`TestAOHTailGoneBelowIncompleteSeqReseeds`).

### Failures and limits

- Each step is one transaction and goes on from its marker. Guards: `TestAOHSeedCrashDuringApplyResumes`, `TestAOHOfflineInboxEditSurvivesReseedCrashBetween`.
- A seed followed by a take-over does not backfill again, because the watermarks came with it (`TestAOHSeedThenTakeoverNoRebackfill`).
- **By design** the always-on host may hand the lease back in the middle of its own reseed; blocking that would be a deadlock. The rows that it set aside wait until it holds the lease again, and are not voided.
- The snapshot holds rows, not their absence. A delete that sat in a skipped seq does not travel, so such a row stays on the asker, also one dropped because it turned private.
- An edit that is not owner state, made on the asker after the set-aside, can lose to the snapshot.
- Not handled: a child whose parent never comes, and a producer that loses its database during the seed.
- No status reason says that shipping waits for the config record.

**Writers.** The `#` markers and `handback_log.payload`: the seeder. `SeedAsk` and `Seed`: the runner. `journal.RequestResend` writes the same record without them, and the runner publishes it again on its next tick.

## Settings: the `config` record

The primary's settings reach the always-on host as one sealed record (`internal/aoh/config`, `peer.ConfigName`).

**In it:**

- The `config.yaml` subtrees in `RecordKeyPaths`: sources and channels, briefing hour, language, feature switches, `ai.provider` and tiers.
- The tables that the class list marks `Config`: customised prompts, owner instructions, Inbox folders and routes, the owner's Inbox rules (`inbox_rules`) and setup row (`inbox_setup`), `user_profile`, `watch_list`, `people_card_exclusions`, notification choices.
- The recipe files, read through `automations.ReadRecipeFile` (never through a symlink). A file over `automations.MaxRecipeBytes` travels as a stand-in that is also over the limit, so the host refuses it as the primary does and does not read it as a removal.
- The accounts that the owner removed.

**Never in it:** account credentials, OAuth clients, Slack tokens, `ai.ollama_url`, `ai.claude_ai`, the background-AI answer (each host has its own), and purged accounts (purges stay per host).

### The primary

`Publisher` is the only writer. Each tick it builds the record and saves it when its hash or the transport changed. There is no hook on saving the config: the hash catches every writer (CLI, Desktop, daemon). A record over `MaxPlainBytes` is not saved; the zone keeps the last one and the log says so once. The values are those of `config.yaml`, never ones that a policy forces (POLICY-03). The Linux host has no policy reader.

### The always-on host

`Applier` applies a record when its hash differs from `aoh-config-applied.json`, when the last apply was partial, or when that state was written by a build that applied another set of tables. For the last case the state keeps `applies`, a fingerprint of the Config tables with their keys, columns and account mapping (`appliesFingerprint`, `TestAOHConfigFingerprintCoversTheMapping`): a build that did not know a table stored the record's hash all the same, so after the host's update the same record is applied once more (`TestAOHConfigAppliesAgainAfterTheHostLearnsATable`). The order is: recipe files, `config.yaml` keys, the owner's account removals, the tables in one transaction, and last the state file.

- **Account removals** go through the source's own remove path, which deletes the stored credentials first and keeps the row when that fails. They run before the tables and also when the files could not be written.
- **Tables** are written directly, not through the stores' compare-and-set writers, so that the whole record lands in one transaction and folder ids stay the primary's. The transaction runs under the journal's no-echo marker, so moved outputs are not logged back. A table for which the record has no array is one its writer did not know (an older Mac) and is left as it is; an empty array deletes (`TestAOHConfigRecordNamesEveryTable`, `TestAOHConfigRecordWithoutATableLeavesIt`).
- **Prompts and folders.** A local customisation that is not in the record is reset. Content of a deleted folder moves to the nearest folder above that still exists.
- **The recipe folder** then holds exactly the record's files. A local recipe that is not in the record is removed; a name that the primary could not have sent (a dotfile, an invalid name) stays. A folder that is a symlink is refused; a file that is a symlink is replaced, never followed.
- **`config.yaml`** is written under the config write lock. In a file with YAML aliases every alias is expanded first, so an anchor's other users keep their values. A file whose aliases expand to more than 100,000 nodes, or into themselves, is refused.
- **Partial apply.** A row whose account or automation is not there yet waits, the row the host has under that key stays as it is, and the record is tried again every `DefaultPartialRetry` (5 min) (`TestAOHConfigPartialApplyCompletesLater`). A reference to an account that is gone drops the row.
  - Meanwhile the table's deletes are skipped only when its natural key names an account (`journal.KeyNamesAccount`: `watch_list`, `people_card_exclusions`), since the key a waiting row has here is not known yet. Any other table deletes at once, so a rule the owner deleted never keeps working here because another rule waits (`TestAOHConfigDeletedRuleGoesWhilePartial`).
- **Crash.** The record is marked in progress first, so it is applied again in full (`once` in the state keeps saying that an apply ran to its end before, which the seed's gate reads); each step is safe to repeat (`TestAOHConfigApplyIsAtomicAndRepeatable`, `TestAOHConfigCorruptStateReapplies`).
- **Restart.** The daemon reads `config.yaml` and the built-in recipes only at start. So an apply that changed them, or removed an account, ends the daemon with exit code 75 and systemd starts it again (`TestAOHConfigRestartsOnStartupSettings`). The restart waits until both files and keys are written (`TestAOHConfigNoRestartBeforeConfigWritten`) and still happens when a later step fails (`TestAOHConfigRestartSurvivesFailedApply`). A change of tables only needs none.
- **Who wins.** The applier is the only writer of these paths, tables and files on that host. An edit in its console loses on the next record change.

### The owner's Inbox rules on both hosts

Every writer that adds a message to an Inbox item decides its rule result with the rules its host has ([inbox-rules.md](inbox-rules.md)). Two re-matches keep the hosts in step (`internal/daemon/lease_held.go`):

- **Each time a daemon begins to hold the writer lease** (at the start when unlinked, at the first gated check after the lease arrives or comes back, also when only the epoch changed) it matches every open item again before any gated work. So when a handback ends, the Mac re-matches what the host wrote under an earlier or missing rule, and the changed rows ship as usual.
- **While it keeps the lease**, each gated phase compares the stored rules with the ones of its last re-match (one read, no write lock; the fingerprint is taken in the re-match's own transaction) and matches again when they differ. This is how the host follows a rule that lands later.

Neither runs without the lease. A failed re-match is logged, leaves the phase to run and is tried again at the next gated phase (`TestLeaseBack_RematchesOnce`, `TestLeaseHeld_RematchesWhenTheRulesChange`).

**Limit: an edited rule waits whole.** A rule edited on the Mac so that it names somebody of an account this host is not signed in to waits for that account, and until then the host uses the version it has. Items it writes meanwhile follow that version until the rule lands or the handback ends. A new rule that waits is simply not there yet.

This host never clears the Inbox itself ([inbox-clearing.md](inbox-clearing.md)): it learns the state and the moment from the setup row, and the rest from the journal.

### On This Mac Only on the always-on host

The record carries `local_only` (`config.LocalOnlyCopy`: `on`, `off` or `unread`, the ticked sources and the model), because that host holds raw Slack and mail too. The feature: [local-only-raw-data.md](local-only-raw-data.md).

- **Gotcha: update the host before you switch this on.** An older build ignores the field and can send ticked text to the cloud.
- The host runs the work on its own Ollama when that has the model. Without it the work waits, uses up no attempt and moves no watermark, and the Mac does it once it holds the lease.
- `when_unavailable` does not travel, and this host never sends ticked text to Claude or Codex, whatever its own file says (`HostWaits`, also when the link cannot be read). `on_battery` and the server address are each host's own.
- **An absent field changes nothing** (`TestAOHConfigSilenceDoesNotLowerTheProtection`). Only `off` turns it off, and removes the marker file `config.yaml.local-only`.
- **`unread`** means that the primary could not read its own setting, or that the value is one this build cannot write. A host that is on stays on; any other holds everything until the setting is repaired (`TestAOHConfigDamagedLocalOnlyHoldsTheHostAndNothingElse`).
- The applier compares the setting with its file on every tick, before the hash and before every other step. So a host updated from an older build takes it from the record it already has. When the write fails the daemon holds everything (`TestAOHConfigLocalOnlyThatCannotBeWritten`).
- `ai local set` on that host refuses what the Mac owns and names the Mac.

Limits: a change made while the Mac is offline arrives only when it is back, and the host works by the old setting until then. A `config.yaml` that is not YAML publishes nothing. A failed write holds the daemon only, not other `watchtower` commands. The Mac does not show work that waits on the host. A scheduled recipe whose `llm()` has to wait fails and loses that due time, on a Mac alone too (AUTO-10).

## Memory vault copy

The always-on host has the primary's memory vault as files. It never writes memory itself: the daemon's memory phase is off there, and also on a host whose link cannot be read (`daemon.MemoryOffOnAOH`, `TestAOHMemoryPhaseOffOnAOH`). The CLI commands that write the vault are refused; `reindex`, `index` and read-only commands work (`TestAOHMemoryWritesRefusedOnAOH`). The git history does not travel: the host's own `memory(aoh-copy)` commits are a local log.

**Records** (`internal/aoh/memory`): `mem/<version>/<file>/<part>` holds raw bytes, 512 KiB a part. `mem/manifest/<version>` is written last and lists files with hash and size, plus the removed paths, so a version moves in one step. One version is in flight at a time.

### The primary: `Shipper`

- Each tick it reads the ack and a possible new ask, deletes every `mem/` record except the version in flight, and writes that version or plans the next one from the changed files. The first copy and an asked copy are full.
- It holds the vault lock for the plan's walk and for one file at a time, never across a relay call. A memory run that holds the lock delays the copy; a memory phase that finds the Shipper there skips that cycle.
- A file whose name the host would refuse, or that is not a regular file, is not copied (`TestAOHVaultSkipsNamesTheAOHRefuses`).
- A restart in the middle plans the copy again under a new number (`TestAOHVaultCopyCrashMidShipResumes`). A tick that ran out of time goes on from the last saved part (`TestAOHVaultPartProgressResumes`). A file that changed since its first parts were saved starts again at part 0.
- The ack is recorded before the delete (`TestAOHMemRecordDeletedAfterAck`). Version numbers stay above the host's ack and ask when the state file is new (`TestAOHVaultNewPrimaryStateNumbersPastAck`).

### The always-on host: `Applier`

- It stages parts on disk as they arrive, and moves a version only when its manifest is there, every file matches its hash, and the version is full or based on the applied one (`TestAOHVaultManifestGatesSeed`).
- The move removes dropped paths, renames the files into the vault, commits and reindexes (MEM-02). It never writes or removes through a symlink (`TestAOHVaultNeverWritesThroughSymlink`). A reindex that set a file aside runs once more, so an alias that moved between nodes is indexed in the same copy (`TestAOHVaultAliasMovesBetweenNodes`).
- A marker written before the move lets a restart finish it without the relay (`TestAOHVaultStageCrashMovesOnce`). A damaged marker drops the stage, and the copy is staged or asked for again. The version is acknowledged only after the reindex.
- **Asks again** through `reseed/<aoh>` `{"mem": <version>}`: at once for a wrong hash or base (`TestAOHVaultHashMismatchRefetches`); after `MissingAfter` (10 min) for a missing part or manifest (`TestAOHPartialVaultCopyWaits`, `TestAOHVaultPartsWithoutManifestAsk`). A version is asked for once. A primary that only paused goes on with the same version (`TestAOHVaultPausedCopyCarriesOn`). A manifest of another format waits.
- It writes `reseed/<aoh>` only if nobody changed the record since it read it, keeps fields that it does not know, and never overwrites a record that it cannot open.

Writers: `mem/` records, the primary's Shipper; `reseed/<aoh>` and that host's vault, its Applier; the primary's vault, the memory pipeline and the memory CLI.

Limits:

- Importance flags that the owner edited come from git history, so the host does not have them.
- A full copy whose manifest does not fit one record (several thousand files) fails.
- A copy not acknowledged within the relay's 30 days is sent again only by a reseed.
- A `run:<id>` cause resolves on the primary only, where the commits are (`TestAOHVaultRunCauseResolves`).
- A top-level vault directory that became empty stays, empty, on the host.

## A recording turned private

The snapshot and the journal send recaps and meeting notes of recordings that are not private. When a recording turns private (`meeting_transcripts.private` 0 to 1, by any writer), triggers log a `delete` for its recaps and its event's notes that were shipped or were being saved, so the always-on host drops them (`TestAOHFlipPrivateAfterSeedDropsOnAOH`, `TestAOHFlipPrivateDuringShipLogsDelete`).

- A flip before the first ship logs nothing, as MEETPRIV-02 asks (`TestAOHFlipPrivateBeforeShipLogsNothing`).
- The notes are also withdrawn when a private recording is saved for the event or linked to it (MEETPRIV-03), and given back when it moves away or is deleted (`TestAOHPrivateRecordingAddedWithdrawsNotes`).
- Turned back, the rows ship again; an event's notes only once none of its recordings is private (`TestAOHFlipPrivateTwoRecordingsKeepsNotesWithdrawn`).
- Transcripts and chapters never reach that host at all: `meeting_transcripts` is a `Never` table.

## Tests

`internal/aoh/seed`, `internal/aoh/memory`, `internal/aoh/config`, `internal/aoh/simtest`, `cmd/aoh_config_test.go`.
