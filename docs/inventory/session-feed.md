# Behavior Inventory — Session chat feed

> Each item below is a **behavioral contract** that must be preserved.
> Modifying or weakening the protecting test requires explicit approval
> from @Vadym.
>
> AI assistant: when working in `internal/sessionfeed/`, `internal/db/terminal_session_agent_sessions.go`,
> `cmd/workbench_session_feed.go` or the Desktop session chat, read this file first.
> Any proposed change that would break a guard test or remove a contract must be
> raised as a question before touching code.

**Module:** `internal/sessionfeed/` + `internal/db/terminal_session_agent_sessions.go` + `internal/db/migrations/00127_*.sql` + `cmd/workbench_session_feed.go` + `WatchtowerDesktop/Sources/WatchtowerCore/{Models/SessionFeed.swift,Services/SessionFeedStore.swift,Services/SessionFeedPoller.swift}` + `WatchtowerDesktop/Sources/Views/Workbench/SessionChat*.swift` + the phone path: `internal/hub/slices/sources/session_chat.go` + `internal/hub/actions/handlers/chat_request.go` (the Go hub; the Swift hub's `Services/MobileHub/` was deleted in go hub plan 3 Task 24) + `WatchtowerKit/Sources/WatchtowerKit/Models/SessionChat.swift` (+ `WorkbenchActionParams.swift` `SessionChatRequestParams`) + `WatchtowerKit/Tests/Fixtures/workbench/session_chat*.json` + `WatchtowerMobile/Sources/Features/Workbench/{SessionChatView,SessionChatViewModel,WorkchatView,WorkchatModel}.swift`
**Last full audit:** 2026-10-16

## FEED-01 — No transcript text in SQLite; transcripts are read-only

**Status:** Enforced

**Observable:** (Claude Code transcripts and Codex rollouts alike.) The feed is built on demand from the transcript files and kept only in the hub's memory (`sessionagent.FeedCache`); by design it is never written to disk or the database (no guard test below asserts that of the cache). The ledger (`terminal_session_agent_sessions`) holds agent session ids and times only. The reader opens transcripts for reading only. A zstd-compressed Codex rollout is decompressed in memory only (`internal/rollout`, capped at 256 MiB of decompressed text): nothing is written next to it or anywhere else. The guard tests check that after a build the transcript's size and mtime are unchanged and no sibling file appeared, for a plain and a compressed rollout.

**Why locked:** Transcripts hold the owner's prompts, code and secrets (AGENTLOG-01, AGENTLOG-05 apply the same rule to analytics); a copy in the shared database would travel with backups and sync.

**Test guards:**
- `internal/sessionfeed/feed_test.go::TestFeed01_ReaderLeavesTranscriptUntouched`
- `internal/harness/codex/feed_rollout_test.go::TestFeed01_CodexReaderLeavesTranscriptUntouched`
- `internal/sessionfeed/compressed_test.go::TestFeed01_CompressedRolloutReadLeavesFileUntouched`
- `internal/harness/agy/feed_test.go::TestFeed01_AgyReaderLeavesTranscriptUntouched`
- `internal/db/terminal_session_agent_sessions_test.go::TestTerminalAgentSessions_RecordsEachID`
- `internal/db/terminal_session_agent_sessions_test.go::TestMigration00127_Backfill`

**Locked since:** 2026-10-16

## FEED-02 — Dialog only

**Status:** Enforced

**Observable:** The feed holds owner messages, agent `text`, ask answers, Watchtower-typed lines, the start brief, subagent markers and separators, plus Claude Code notices (`<task-notification>`, `<teammate-message …>` user records) as `event` entries; a notice never appears as an owner entry. No tool call, tool result, meta record, thinking block, system reminder or hook output appears as an entry. An answer that says nothing (blank, or the text a harness writes for an empty reply, `harness.SilentReplier`) gives no entry; an answer that only contains that text does. Streamed duplicates of one assistant message collapse to one entry. A Codex session holds the same dialog whether its rollout is plain or zstd-compressed; a compressed rollout that does not decode yields no entries and is counted under `unknown_records["<zstd>"]` (`"<zstd-too-large>"` past the 256 MiB cap). Codex subagents join the feed's `subagents` list (from the rollout's live agents, the set a drill-in opens, bounded to the live window), not the dialog. Codex writes no queued shape: an owner line typed while a turn runs is an ordinary `user_message` and reads as a plain owner entry.

**Why locked:** Noise and duplicates are the failure the feature exists to remove.

**Test guards:**
- `internal/sessionfeed/parse_test.go::TestParse_OwnerAndAgentOnly`
- `internal/sessionfeed/parse_test.go::TestParse_StreamedMessageOnce`
- `internal/sessionfeed/parse_test.go::TestParse_StripsSystemReminder`
- `internal/sessionfeed/parse_test.go::TestParse_NoticesAreEvents`
- `internal/harness/codex/feed_rollout_test.go::TestParseCodex_OwnerAgentBriefAskAnswer` (Codex: dialog only)
- `internal/sessionfeed/compressed_test.go::TestParseCodex_CompressedRolloutGivesEntries` (Codex: the same dialog from a compressed rollout)
- `internal/sessionfeed/compressed_test.go::TestParseCodex_QueuedOwnerLine` (Codex: no queued shape)
- `internal/sessionfeed/silent_test.go::TestFeed02_SilentTurnGivesNoEntry`, `TestFeed02_SilentTurnOfASubagent` (an answer that says nothing is no entry)
- `internal/sessionagent/feedcache_test.go::TestFeedCacheReadOnEqualsReadWhole` (the hub's cached feed leaves it out too)
- the conformance cell `feed/silent-turn` (`internal/harness/conformance`, every harness module)

**Locked since:** 2026-10-16

## FEED-03 — Pinned JSON keys

**Status:** Enforced

**Observable:** `workbench session-feed --json` emits `session_id`, `cursor`, `entries`, `activity`, `subagents`, `skipped`, `unknown_records`; `live`, `live_ok` and optional `live_error` are additive Desktop hint fields (ask #932, 2026-11-02); `live` also carries `steps` and `steps_more` (additive, spec 2026-11-19); `transcript_dirs` (conversation id → transcript directory, Claude Code only, omitted when empty and on `--subagent`) is additive (#2201, 2026-11-24, owner approved in ask #1830); `activity` is `null` or `{tool, summary, started_at, more}` (the agent's open tool call, read from the transcript tail at request time, independent of `--after`); `replaced` (conversation ids, omitted when empty) names the conversations an `--after` answer holds whole again, so the reader puts them in place of the ones it has instead of appending (additive, #3395, 2026-12-24, owner approved in ask #3030); an entry has `id`, `kind`, `at`, `text`, `conversation` and, when set, `ask_id`, `title`, `via`, `event_type`, `subagent`, `task` (a task-notification event only: `task_id`, `tool_use_id`, `status`, `summary`, `result`, `output_file`, `tokens`, `tool_uses`, `duration_ms`, `kind` `agent`|`command`, `exit_code` omitted when absent; additive, 2026-11-24), `peer` (another agent's message: `direction`, `kind`, `session_id`, `title`, `folder`, `worktree`, `error`; additive, 2026-11-18); a `subagent` object has `tool_use_id`, `agent_id`, `type`, `description`, `status`. With `--tail N [--before ID]`, `entries` is the page, `cursor` and `subagents` stay those of a full read, and `before` (the id of the page's first entry) is printed, omitted when empty; a `subagents` item's `subagent` object also carries `started_at` (entries keep the five keys). The Desktop decodes these; renaming a key breaks the app silently.

**Test guards:**
- `cmd/workbench_session_feed_test.go::TestSessionFeedJSON_PinnedKeys`
- `cmd/workbench_session_feed_test.go::TestSessionFeed_CodexSessionReturnsEntries` (same keys for Codex)

**Locked since:** 2026-10-16

## FEED-04 — An ask answer comes only from the session's own workbench

**Status:** Enforced

**Observable:** A typed `Ask #N answered` line is joined to `owner_asks` only when ask N belongs to the session's workbench. An ask of another workbench leaves the bare line: no title, no answer text.

**Why locked:** The line is an id typed into a transcript; without the scope check any session could read another workbench's answers.

**Test guards:**
- `cmd/workbench_session_feed_test.go::TestSessionFeed_AskFromOwnWorkbenchOnly`

**Locked since:** 2026-10-16

## FEED-05 — The chat reaches the phone only on request

**Status:** Enforced

**Observable:** A `session_chat` record (kind `session_chat`, record `session_chat-<session id>` or `session_chat-<session id>-<agent id>`) exists, sealed, in the owner's iCloud or on the Relay server (whichever transport the hub runs on; the rules are the same on both) only for a session or subagent the phone asked for with `session_chat_request` in the last 5 minutes, and only while a phone is linked. It holds FEED-02 entries only (no tool call, tool output, thinking or hook text), at most 300 entries, 4000 characters per text and 600 000 bytes. With no watch the slice publishes nothing; when the watch expires the entries leave the window and the publisher deletes the record from the zone, in iCloud or on the Relay server; a delete that failed, or that a hub restart came before, is done by a later cycle, except for a record that reached iCloud or the Relay server but has no row in `slice_state`, because the hub never recorded any save of it: no delete is scheduled for that one. The hub keeps the payload in memory only: not in `watchtower.db` (FEED-01) and not in the hub sidecar. Stopping the hub or unlinking the last phone drops it. Amended 2026-12-08: this is the hub side and it is unchanged (payloads in memory only, dropped when the watch ends; a cold open of a chat of more than 40 phone-feed entries (owner, agent, ask answer, Watchtower line, brief, subagent marker and separator entries; not `event` notices) stores a 40-entry tail first and the full chat right after, unless a later read replaces the tail before the publisher takes it; both are inside the watch and under these caps; the tail alone carries the additive optional key `partial: true`). Amended 2026-12-13 (owner approval ask #2453, decision #99): the full payload of a live session's main chat also carries one additive optional object, `activity`, whose key set is closed: always `turn_active`; optionally `turn_at`, `current` and `latest` (each omitted when unknown); where `current` and `latest` hold always `tool` and `summary` (at most 200 characters) and optionally `started_at` and `completed_at` (omitted when unknown); times are unix seconds; no `observed_at`, steps, agents or tool output, and no other key. It is absent from the cold-open tail, from a subagent's payload and from a failed activity read; it lives in memory and under the same watch and lifetime as the entries. Amended 2026-12-31 (owner approval ask #3509, spec approval ask #3521): beside the payloads, the parsed entries of the main feeds of opened sessions stay in the hub's memory past the watch end (`FeedCache`, at most 8 sessions and 64 MiB of entry text) and are read on about once a minute; nothing of that is published, and unlinking the last phone or stopping the hub drops it. The cache is designed to live in memory only, with nothing written to disk or the database (how it is built; no guard test asserts it). What the phone does with a record it received is FEED-06.

**Why locked:** The mobile POC's I-4 forbids publishing transcript text. The owner amended it (ask #379, 2026-10-18) for exactly this exception: dialog entries, on request, short-lived. Widening any of those (background publishing, tool output, longer lifetime) reopens the privacy decision.

**Test guards:**
- The Go hub (phase 1, **ask #807**; the only hub since go hub plan 3 Task 24): `internal/hub/slices/sources/session_chat_test.go::TestFeed05_NoWatchPublishesNothing`, `internal/hub/slices/sources/session_chat_test.go::TestFeed05_ExpiredWatchLeavesWindow`, `internal/hub/slices/sources/session_chat_test.go::TestFeed05_UnlinkedPhoneDropsPayloadsForGood`, `internal/hub/slices/sources/session_chat_test.go::TestFeed05_MatchesKitFixtureKeys`, `internal/hub/slices/sources/session_chat_test.go::TestFeed05_OnlyFeedKindsPublished`
- The delete on the Relay server (2027-01-01, ask #3551): `internal/hub/slices/sources/session_chat_relay_test.go::TestFeed05_ExpiredWatchDeletesTheRecordFromTheRelay`, `internal/hub/slices/sources/session_chat_relay_test.go::TestFeed05_FailedRelayDeleteIsRetried`, `internal/hub/slices/sources/session_chat_relay_test.go::TestFeed05_RestartStillDeletesTheRecordFromTheRelay`
- The hub's feed cache (amendment of 2026-12-31): `internal/sessionagent/feedcache_test.go::TestFeedCacheSessionBound`, `internal/sessionagent/feedcache_test.go::TestFeedCacheByteCap`, `internal/sessionagent/feedcache_test.go::TestFeedCacheDropAll`, `internal/hub/slices/sources/session_chat_cache_test.go::TestSessionChatKeepWarmPublishesNothing`, `internal/hub/slices/sources/session_chat_cache_test.go::TestSessionChatUnlinkEmptiesTheCache`

**Locked since:** 2026-10-18

## FEED-06 — Kept chats stay on the phone

**Status:** Enforced

**Observable:** The phone keeps the last `session_chat` record it received for each session or subagent chat, so the next open shows it at once. The copy is the hub's sealed envelope exactly as the replica holds it (ciphertext at rest, never the opened payload), in the replica database of that hub (`kept_chats`). Display limits: the newest 20 chats, none older than 7 days (age from the hub's write time of the record); an expired row is refused on read. Physical deletion of expired or surplus rows happens at the next apply or indexing pass (`pruneKeptChats`). While the phone is locked, a chat deleted before it was indexed waits as sealed ciphertext in `kept_candidates` (up to 100 extra envelopes) until the unlock indexing pass. It is decoded only into memory, shown with its own "as of N min ago" line under the entries, and replaced in place when the fresh record arrives (the record always wins on read). A copy that no longer opens (its keys are gone) is dropped and the screen waits as for no chat; the 60 s "Is it awake?" wait still runs under a kept copy. Deleting the relay record (the watch ended) leaves the kept copy. It leaves the phone only with the hub's data (unlink, hub removed, sign-out), when the hub is frozen (the Mac removed this phone or revoked its keybox: both kept tables are emptied and the WAL checkpointed, and a latch in the replica keeps any later write from keeping or stashing a chat, while the rest of the frozen replica stays readable), with a replica format change, or by age and count; an indexing pass with nothing to open still prunes by age and count. A record that does not open falls back to the kept copy. A fresh record marked `partial` shows at once; when the screen shows kept entries and the two overlap (every kept entry from the tail's first one to the kept copy's end equals the tail's in id, kind and time), the kept entries older than the tail stay above it, with no "as of" line, until the full chat replaces them. The record shows alone when they do not overlap, when a borrowed entry would reuse the id of a different entry (one equal in id, kind and time counts as a repeat and is left out), and when no older kept entry remains above the tail. Kept entries on screen, borrowed ones included, leave it when the copy passes 7 days or a wipe removes its row. It is never written to the relay, iCloud, a backup of the clear text or the Mac, and the ask screen never reads it. An upgraded replica keeps nothing until a chat's next version arrives.

**Why locked:** FEED-05 keeps the chat off every shared store past the 5-minute watch. The phone's own ciphertext copy is the one place a transcript outlives it; widening it (plaintext, more chats, longer, another store or kind) reopens the privacy decision.

**Test guards:**
- `WatchtowerKit/Tests/WatchtowerSyncTests/KeptChatsTests.swift::testTheKeptRowIsCiphertextAtRest`, `testPrunesToTheNewestTwenty`, `testPrunesPastSevenDaysOnTheNextApply`, `testAnExpiredRowIsNotServedWithoutAnyWrite`, `testOtherKindsAreNotKept`, `testTheKeptCopySurvivesTheRecordsDeletion`, `testANewerRecordReplacesTheKeptOne`, `testAKeptRowThatDoesNotOpenReadsUnopenableAndDropGoesWithIt`, `testDropAllKeptChatsEmptiesBothTables`, `testAnIndexPassWithNothingToOpenStillPrunes`, `testAFormatChangeDropsTheKeptTables`, `testAfterTheDropTheStoreKeepsNoChat`
- `WatchtowerMobile/Tests/MultiHubEnvironmentTests.swift::testTheFreezeDropsTheKeptChats`, `testAFrozenHubsIndexPassKeepsNoChat`
- `WatchtowerMobile/Tests/SessionChatWiringTests.swift::testKeptCopyShowsAtOnceTheReplicaRowReplacesIt`, `testRecordDeletedUnderAnOpenScreenKeepsTheKeptCopy`, `testTheWaitForTheRecordRunsUnderAKeptCopy`, `testAKeptCopyThatNoLongerOpensIsDroppedAndTheScreenWaits`, `testAKeptCopyWhoseKeysWereDroppedGoesAtTheNextChatWrite`, `testAKeptCopyOnScreenGoesWhenItAgesOut`, `testAPartialRecordJoinsTheFullerKeptCopyUntilTheFullChat`, `testAJoinedKeptCopyAgesOutToThePartialRecord`, `testAWipeRemovesTheJoinedKeptHistory`

**Locked since:** 2026-12-08

## FEED-07 — Copilot's event log is only read

**Status:** Enforced

**Observable:** the feed and turn readers of a Copilot session leave its `events.jsonl` as it is: the same bytes, the same modification time and no file beside it.

**Why locked:** Copilot is the file's only writer and resumes from it; a write of ours could cost the owner the conversation. It is FEED-01's read-only rule for a third transcript format.

**Test guards:**
- `internal/harness/copilot/feed_events_test.go::TestFeed01_CopilotReaderLeavesTranscriptUntouched`

**Locked since:** 2026-12-25

## Changelog

- 2027-01-01 (#4271, owner approval in conversation): FEED-02 strengthened, no guard relaxed — an answer that says nothing (blank, or a harness's stand-in for an empty reply, `harness.SilentReplier`) gives no entry, for every harness. Guards added as listed.
- 2027-01-01 (final review, #4182; owner approval: ask #3563): **FEED-05** text only: names the one record a later cycle does not delete, one the hub never recorded any save of; no guard relaxed.
- 2027-01-01 (owner approval: ask #3551): **FEED-05** text corrected: the sealed record is in the owner's iCloud or on the Relay server, under the same request and expiry rules; every other promise stays. Strengthening, no guard relaxed: `TestFeed05_ExpiredWatchDeletesTheRecordFromTheRelay`, `TestFeed05_FailedRelayDeleteIsRetried` and `TestFeed05_RestartStillDeletesTheRecordFromTheRelay` added. **FEED-03**: `TestSessionFeedJSON_PinnedKeys` now also pins the `peer` object's keys and its absence on other entries.
- 2027-01-01 (contract text check, #4178; owner approval: ask #3551): **FEED-03** the entry's additive `peer` object is listed (in the output since 2026-11-18, #2003); no Go test pinned its keys at that point (the line above adds the pin); no guard relaxed.
- 2026-12-31 (session open speed, #4098; owner approval of the contract change ask #3509, spec approval ask #3521; spec `docs/superpowers/specs/2026-12-31-session-open-speed-design.md`): FEED-01 amended — the feed is kept in the hub's memory (`FeedCache`) instead of nowhere. FEED-05 amended — the parsed main feeds stay in hub memory past the watch; the record's lifetime and content are unchanged, and so are its earlier guards; added to them: `TestFeedCacheSessionBound`, `TestFeedCacheByteCap`, `TestFeedCacheDropAll`, `TestSessionChatKeepWarmPublishesNothing`, `TestSessionChatUnlinkEmptiesTheCache`. FEED-06 amended — a partial record shows at once, joined under the kept copy's older entries, instead of hiding behind a fuller kept copy. FEED-06 guards: `testAWipeReleasesTheHeldKeptCopy` is now `testAWipeRemovesTheJoinedKeptHistory` (there is no held copy any more); `testAPartialRecordJoinsTheFullerKeptCopyUntilTheFullChat` and `testAJoinedKeptCopyAgesOutToThePartialRecord` (the renamed `…KeepsTheFuller…` and `…AHeldKeptCopy…` tests) are listed.
- 2026-12-25 (Copilot documentation, #3084): FEED-07 added for Copilot's `events.jsonl`; its guard exists since the Copilot feed reader. No other entry changed.
- 2026-12-13 (phone live feedback, #2935-#2939, owner approval ask #2453, decision #99; spec `docs/superpowers/specs/2026-12-13-phone-live-feedback-design.md`): FEED-05 amended — the payload gains the additive `activity` object (exact keys in the text above). Strengthening of the guard, none relaxed: `TestFeed05_MatchesKitFixtureKeys` now pins `activity` against the Kit fixture (every key, nested), its presence on a live main chat and its absence on the tail and on a subagent payload. The 5-minute watch, in-memory payloads, FEED-02 kinds and the caps are unchanged.
- 2026-12-08 (board #2713, final review fix wave; owner-delegated rulings in the plan ledger): strengthening, no guard relaxed. FEED-05: the tail carries `partial: true` (`TestFeed05_MatchesKitFixtureKeys` now also pins its presence on the tail and absence on the full and short payloads; Kit fixture `session_chat.json` gains the key). FEED-06: a frozen hub (Mac removed the phone / keybox revoked) drops the kept chats and candidates, a format wipe drops them, an idle index pass still prunes, an unreadable record falls back to the kept copy, a partial record leaves a fuller kept copy on screen, a copy on screen ages out; guards added as listed. `testRecordDeletedUnderAnOpenScreenKeepsTheKeptCopy` now counts only the record's 60 s waits (the kept copy's age-out recheck sleeps through the same seam), a stricter check.

- 2026-12-08 (board #2713, owner approval in conversation and ask #2208; spec `docs/superpowers/specs/2026-12-08-mobile-workchat-fast-open-design.md`): FEED-05 amended — the hub side is unchanged, and the phone now keeps ciphertext of the last chat it received. FEED-06 added for that copy. FEED-05 guards unchanged. Tail-first guards added in `internal/hub/slices/sources/session_chat_tail_test.go`: `TestSessionChatColdOpenPublishesTailThenFull`, `TestSessionChatWarmWatchSkipsTheTail`, `TestSessionChatTailThenFullParsesOnce`, `TestSessionChatStopBetweenTailAndFullDropsBoth`; timing lines: `TestSessionChatOpenLogsOneLinePerWatch`.

- 2026-11-03 (go hub plan 3 Task 24, spec `docs/superpowers/specs/2026-10-31-go-hub-design.md` §13 "Ported guards", approved with the spec; asks #807, #812, #813, #814): the Swift hub is deleted, and FEED-05's five Swift guards go with it. Each keeps its same-meaning Go twin, already listed since phase 1: `testNoWatchPublishesNothing` → `TestFeed05_NoWatchPublishesNothing`, `testExpiredWatchLeavesWindow` → `TestFeed05_ExpiredWatchLeavesWindow`, `testUnlinkedPhoneDropsPayloadsForGood` → `TestFeed05_UnlinkedPhoneDropsPayloadsForGood`, `testMatchesKitFixtureKeys` → `TestFeed05_MatchesKitFixtureKeys`, `testOnlyFeedKindsPublished` → `TestFeed05_OnlyFeedKindsPublished` (all in `internal/hub/slices/sources/session_chat_test.go`). The module's phone path now names the Go files. Text unchanged.
- 2026-10-31 (Go hub phase 1, board #1284, **ask #807**): strengthening, no guard relaxed. FEED-05's Go twins added for the Go hub's `session_chat` source (`internal/hub/slices/sources/session_chat.go`): the payload stays in the hub's memory (not in `watchtower.db`, not in the hub sidecar). Text unchanged. Note `docs/features/go-hub.md`.

- 2026-10-16 (board #477..#485): file created, FEED-01..04. Spec `docs/superpowers/specs/2026-10-16-session-chat-feed-design.md`.
- 2026-10-17: FEED-01..03 now cover Codex sessions (`ParseCodex`/`LocateCodex`, agent instructions Task 6); `codex sessions are not supported yet` refusal removed.
- 2026-10-18 (board #486, final review): FEED-05 guard `testOnlyFeedKindsPublished` added (the payload filters to the FEED-02 kinds before the cut); text unchanged.
- 2026-10-18 (board #486, owner approval ask #379): FEED-05 added; mobile POC I-4 amended (session chat exception). Spec `docs/superpowers/specs/2026-10-18-session-chat-iphone-design.md`.

- 2026-10-19 (board #711, owner approval ask #400): FEED-02 amended — Claude Code notices are event entries. FEED-03 lists `event_type`. Spec `docs/superpowers/specs/2026-10-18-workchat-design.md`.
- 2026-10-21 (board #846; the owner's decisions ask #481, spec approval ask #482): FEED-03 gains `activity`. Spec `docs/superpowers/specs/2026-10-21-workchat-polish-design.md`.

- 2026-11-02 (board #1481, asks #932/#933): FEED-03 additive `live`/`live_ok`/`live_error` envelope, keeping existing activity/entry semantics. Current/last actions and bounded agent lifecycle never become tool entries, database text or mobile activity. Guards added: `internal/sessionfeed/live_test.go::TestLiveCompletedActionSurvivesPollingAndNewTurnResets`, `TestLiveClaudeBackgroundSurvivesLaunchResultAndMainEnd`, `TestLiveCodexLifecycleAndSafeDrillIn`, `TestLiveUnavailableInputsNeverReportZeroAgents`; Desktop `WorkchatLivePresentationTests` and `SessionFeedStoreTests.testLiveEnvelopeFailureKeepsSnapshotButNeverMasqueradesAsFresh`.

- 2026-11-05 (LLM transport independence, Task G6; decision ask #507, N1 signed off in ask #514): FEED-01 amended — a zstd-compressed Codex rollout is decompressed in memory only, guard `TestFeed01_CompressedRolloutReadLeavesFileUntouched` added. FEED-02 amended — Codex dialog is the same from a compressed rollout (`TestParseCodex_CompressedRolloutGivesEntries`), Codex subagents join `subagents`, and Codex records no queued owner line (`TestParseCodex_QueuedOwnerLine`).
- 2026-11-19 (board #2065, spec approval): FEED-03 additive live.steps/steps_more; no guard changed.
- 2026-11-19 (#2065, Task 3): FEED-03 additive `before` (only with `--tail`, `omitempty`) and `started_at` inside the `subagent` object of `subagents` list items only; `TestSessionFeedJSON_PinnedKeys` unchanged. Guards added: `cmd/workbench_session_feed_test.go::TestSessionFeed_TailPagesWithBeforeAndKeepsCursor`, `TestSessionFeed_SubagentsItemsCarryStartedAt`, `internal/sessionfeed/feed_tail_test.go`.
- 2026-11-24, ask #1757: FEED-03 additive `task` object on task-notification event entries (omitted elsewhere); no key renamed or removed, no guard weakened. `TestSessionFeedJSON_PinnedKeys` now also pins the `task` key set on the event and its absence on other entries. Guards added: `internal/sessionfeed/parse_test.go::TestNoticeTask_Fields`, `TestNoticeTask_Command`, `TestNoticeTask_NoUsage`, `TestNoticeTask_Truncated`, `internal/sessionfeed/feed_test.go::TestBuild_TaskResultFromHandback`.
- 2026-11-24 (#2201 Task 4, fix round 4): FEED-03 additive top-level `transcript_dirs` on main reads (omitempty; absent on `--subagent` and Codex reads); no key renamed or removed, no guard weakened. `TestSessionFeedJSON_PinnedKeys` now pins `transcript_dirs` in the main read's key set and its value; `TestSessionFeed_SubagentDrillIn`'s key set is unchanged; `TestSessionFeed_CodexSessionReturnsEntries` asserts its absence. Owner approved in ask #1830.
- 2026-11-25 (#2393, owner in conversation): FEED-03 semantics narrowed for Claude main sessions only — `agents_state` stays `known` when the transcript is longer than the live window or more than 128 finished agents exist, since the sidecar metadata lists every launched agent; Codex and sidechain cuts stay `unknown`. `TestLiveUnavailableInputsNeverReportZeroAgents` unchanged. Tests added: `internal/sessionfeed/live_agents_count_test.go`.
- 2026-12-24 (#3395, OpenCode feed; owner approved in ask #3030): FEED-03 additive top-level `replaced` (omitempty; set only on an `--after` read of a rebuilt conversation, so Claude Code, Codex and Ollama output is unchanged); no key renamed or removed, no guard changed. Tests: `internal/sessionfeed::TestPulledFeedNamesAReplacedConversation`, `SessionFeedStoreTests` (`testReplacedConversation…`).
- 2026-12-27 (#3033, Antigravity feed): FEED-01 guard `internal/harness/agy/feed_test.go::TestFeed01_AgyReaderLeavesTranscriptUntouched` added. No contract changed; the JSON keys of FEED-03 are the same (`cmd/workbench_session_feed_test.go::TestSessionFeed_AgySessionReturnsEntries`).
