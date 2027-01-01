# Memory

Memory is the assistant's durable memory: a folder of markdown pages (people, channels, concepts, episodes, beliefs) that a daemon phase builds from Slack, mail, calendar, issues, targets and chats. It is off by default (`memory.enabled`). The contracts are MEM-01 to MEM-17 in [docs/inventory/memory.md](../inventory/memory.md), which also holds the long list of accepted limits: read both before you touch `internal/memory/`. Design: [secretary memory](../superpowers/specs/2026-07-15-secretary-memory-design.md).

## The vault and the index

- The vault is `Config.WorkspaceDir()/memory`, a go-git repository of markdown nodes: entities, episodes, rollups and beliefs, with YAML frontmatter and `[[id|label]]` links. Obsidian can open it; nothing requires it.
- **The files and their git history are the source of truth.** The SQLite index (`memory_nodes`, `memory_aliases`, `memory_fts`, `memory_provenance`) is derived, and `watchtower memory reindex` rebuilds it (MEM-02).
- `memory_provenance(node_id, scheme, channel_id, ts_raw, ts_unix)` is filled per node inside `UpsertMemoryNode` and cleared by `DropMemoryIndex`. `ListEpisodesForChannelWindow` reads it to find the episodes of a channel in a time window.
- Side tables are runtime state, not derivable from the files, and excluded from MEM-02: `memory_node_stats`, `memory_step_state`, `memory_engagement`, `memory_entity_hints`, `memory_dispute_flags`, `memory_focus_matches` and the two shadow tables. A reindex clears `memory_node_stats` and `memory_dispute_flags` and does not bring them back (`DropMemoryIndex`): a flag left behind would break the reindex on its foreign key. It leaves the others, `memory_engagement` and `memory_entity_hints` on purpose.

## When it runs

`phaseMemory` runs in the daemon cycle after `phaseInbox` and before `phaseNextStep`. It skips the cycle when:

- `memory.enabled` is off;
- this Mac is the always-on host of a workspace link: its vault is a copy of the primary's. A link that cannot be read also keeps it off, and the CLI commands that write the vault refuse for the same reason (`daemon.MemoryOffOnAOH`);
- the first history backfill is still running (`memoryWaitsForBackfill`, see [history-backfill.md](history-backfill.md)). The wait applies only until memory has succeeded once and lasts at most 24 hours. The Desktop mirrors the rule in `FeatureReadiness.memoryWaitsForHistory`: change both;
- a CLI command holds the vault lock (`memory.ErrLocked`).

The daemon opens the vault lazily (`SetMemoryPipelineOpener`, wired by `wireMemoryPipeline` in `cmd/memory.go`), so a failure at start does not disable Memory until a restart. While the vault will not open, every cycle tries again. The failure is recorded as a failed `memory` row in `pipeline_runs` plus one log line: at once for a new error text, then at most once an hour for the same one (`recordMemoryOpenFailure`, `memoryOpenFailureRepeat`). Usage shows it because `PipelineRunQueries.fetchByDate` lists failed runs without tokens for `memory` only.

## The order of one run

`Pipeline.Run` in `internal/memory/pipeline.go`:

1. Commit the owner's own edits as a separate commit (MEM-03), then reconcile the index.
2. Focus (`memory.focus.enabled`): parse `focus.md` and boost the matching nodes. When the gate is off, `runFocusDisable` removes the leftovers of an earlier enabled run.
3. Seed entities mechanically: people, channels, Jira keys, and the gated mail senders and calendar series. No AI.
4. Calendar, target and track mirrors, Jira, Linear: mechanical, no AI.
5. Extract episodes from Slack (`memory.extract_episodes`, light tier), then from Gmail.
6. The semantic tier, when its gate is on.
7. Render `index.md` (mechanical) and `map.md`.
8. The digest compare, when its gate is on.

A seeding or Slack extraction error fails the run. The gated sources are isolated: their error is logged, never fails the run and never touches another source's watermark. A cancelled run stops cleanly and skips the renders.

## Sources

| Source | Gate (`memory.sources.*`) | How it becomes memory | Cursor |
|---|---|---|---|
| Slack | none | per-channel windows, several windows in one AI call, one or more episodes | `workspace.memory_last_extracted_ts` |
| Gmail (`gmail_extract.go`) | `gmail` | one thread is one episode with `mail:<message_id>` refs; senders become person entities, joined by email alias | `google_accounts.memory_gmail_last_extracted_ts` |
| Calendar (`calendar_ingest.go`) | `calendar` | an ended event is at most one episode; a meeting recap is folded in, never written again by AI; a series is a `calseries:<recurringEventId>` entity | `memory_calendar_last_extracted_ts` |
| Targets and tracks (`mirror_ingest.go`) | `operational` | one long-lived entity per row, alias `target:<id>` or `track:<id>` | none |
| Jira and Linear issues | `jira` (both) | one episode per issue | one watermark per connected account |
| Chats (`chat_ingest.go`) | `memory.surfaces.chat` | owner turns become owner-rank evidence for beliefs, not episodes | `memory_chat_turn_floor` |

- **Slack watermark.** It moves only past messages whose window was committed. A failed AI call freezes its window; after `extractBatchAttempts` failures the window is quarantined (`memory_extract_failures`) so that one bad window does not stop memory (MEM-04).
- **Calendar look-back.** The calendar sync keeps about 24 hours of past events, and a recap can come late, so each run scans the last 2 days again. The `calevent:<event_id>` alias and an equality check make the repeat a no-op.
- **Mirrors have no watermark on purpose.** `targets` and `tracks` are small and edited in place, so each run reads them all and writes only what changed. `## Current` is replaced wholesale. `## Open loops` is filled while the row is open and emptied when it is closed.
- **"Mirror, don't absorb" (MEM-05).** Memory never becomes a writer of `targets`, `tracks`, `day_plans` or `day_plan_items`.
- **Jira and Linear** keep a whole-second watermark and load rows strictly newer than it. An issue updated in the watermark's exact second but synced after the run is rebuilt only on its next change. This is accepted for both, see [linear.md](linear.md).
- A source the owner keeps on this Mac goes to the local model, see [local-only-raw-data.md](local-only-raw-data.md).

## Provenance

- Every write-time check of a source ref goes through a resolver registry in `provenance.go` (MEM-12), one resolver per scheme: a plain Slack message ref, `chat:`, `mail:`, `act:`, `cal:`, `jira:`, `linear:`. There is no global registry: each write site builds one with only its own schemes, and a ref of any other scheme is refused.
- A ref that does not resolve is dropped and counted, never written (MEM-01). Eviction and merges keep every ref (MEM-07).
- A numeric prefix (`1:C…`) is an account prefix of a Slack id, not a scheme (`schemeOf`).

## The semantic tier

Gate `memory.semantic.enabled`. `semanticSteps` in `semantic.go` runs in this order:

1. Stage owner chat turns (`memory.surfaces.chat`). The floor advances only after a clean belief pass that was not cut by its cap.
2. Merge duplicate episodes, then promote recurring concept hints to entities.
3. Rewrite entity pages (`memory.entity_rewrite`, strong tier), each page once per 7 days and at most `memory.semantic.rewrite_max_entities` (10) a run; the next run goes on with the rest. Mirror entities (aliased `target:` or `track:`) are never rewritten. A cancelled run starts no more calls and commits the pages it finished.
4. Revise beliefs (`memory.revise_beliefs`, strong tier).
5. Age old episodes, then evict cold ones into monthly rollups.
6. Reflect (`memory.surfaces.reflection`, `memory.reflect`, strong tier), once a week: read the vault's git log and the `## History` sections, flag beliefs that flap, and add a dated note to `## Current` of the entity.

Strong-tier steps stop starting once the run passed `memory.semantic.output_budget` output tokens (200,000). After a cancel the remaining steps are recorded as `skipped`. `map.md` is written by the strong tier when this gate is on and the budget allows, otherwise mechanically.

**The "done" memo.** `dueForRewrite` and `dueForReflect` only know the day, so without a memo each daemon cycle of that day would pay for the same pages again. `memory_step_state(step, node_id)` stops that:

- rewrite and reflect are stamped **on attempt**, not on success: an outage must not retry every cycle;
- the map stores a sha256 `fingerprint` of its prompt input **on success only**, and is rendered again when `map.md` is missing even if the fingerprint matches.

## Beliefs

- **The model proposes, Go disposes (MEM-08).** The model returns operations (`propose-new`, `confirm`, `weaken`, `shake`, `retire`); `applyOp` and `belief_math.go` decide confidence, status and stability. Evidence weight halves every 180 days.
- **Ranks:** observed 0.6, owner-action 0.8, owner 1.0. Fresh owner evidence protects a belief: observation can shake it but never retire or flip it (MEM-06, `hasFreshOwnerSupport`).
- **Owner rank is minted by code only (MEM-09),** from a `role='user'` chat turn or a `memory(owner-edit)` commit. The operation JSON has no rank field.
- **Old evidence changes nothing.** `filterNewEvidence` drops the evidence lines a belief already stores, compared as whole lines. A `confirm`, `weaken` or `shake` with nothing new left is a no-op: no confidence step, no history line, no commit. So a shaken belief confirmed again with old evidence stays shaken. `retire` is outside this gate because it already needs enough evidence, and a ref cited twice is not weighed twice there.
- **Which chats count.** `chatContextTypes` allows `situation` chats, and with `memory.sources.chats` also `target` and `track` chats. In a target or track chat only a message that starts with `remember:` or `remember this:` is staged (`parseRememberCommand`): the rest is drafting, so it is consumed and not staged. Such a chat maps to its own mirror entity once the mirror exists.
- **Dispute flags.** The belief pass and `reflect.go` set `memory_dispute_flags` when an owner belief is challenged or flaps. The flags are shown only: the Desktop Memory badge (`MemoryQueries.fetchDisputedCount`), the marker in the Memory views and `DisputePending` on nodes loaded in Go. Memory never writes an inbox table (MEM-05).

**Parts that have no input today.** Nothing in the app feeds the owner-action rank, the `act:` scheme (MEM-15), `memory_engagement` or the OWNER ACTIONS block behind `memory.semantic.preferences`: the step that filled them went away with the old inbox. They are kept on purpose, waiting for an owner decision to feed them again or remove them.

## Where memory is read

All gates are `memory.surfaces.*` and off by default. Each is a prompt slot that always gets a string, so with the gate off the prompt is byte-identical. All of them are pure readers (MEM-11) and present the text as the model's notes, not as the owner's words.

- `chat`: a MEMORY block in the embedded chats.
- `briefing`: a list of recent belief changes in `internal/briefing` (`gatherMemoryRevisions`).
- `day_plan`: open loops in `internal/dayplan`, next to its direct read of `targets`.
- `meeting_prep`: pages and beliefs of the attendees in `internal/meeting` (`gatherMemoryContext`).
- MCP and chat tools `memory_map`, `memory_open`, `memory_recall` in `internal/tools/memory.go`.
- The Desktop Memory tab, through `MemoryQueries`.

## Compare modes

Two features run next to the live ones, only to measure. Neither changes what the owner sees.

- **Digest compare** (`memory.renders.digest_compare`, `digest_compare.go`). For each channel window with a recent digest, `renderChannelDigest` writes the same digest from episodes, with raw messages only for what the episodes miss (`memory.render_channel_digest`, light tier). A ref that is neither in the episodes nor a real message of the window is dropped and counted in `render_refs_rejected`. The result and the differences go to `memory_digest_shadow`. The digest pipeline stays the authority; `TestDigestCompare_LegacyTablesByteIdentical` proves its tables do not change.
- **Retrieval compare** (`memory.retrieve.{recall,briefing,meeting_prep}_compare`, `retrieve.go`, MEM-17). `RankByImportance` is the one place that mixes relevance and importance; the three surfaces still use their own ranking and write the difference to `memory_retrieve_shadow`.

## Settings

All gates under `memory.*` default to off and are independent. The numbers and their defaults are in `internal/config/config.go` (`MemoryConfig`). `semantic.*` and `renders.*` need `memory.enabled`; `semantic.preferences` and `surfaces.reflection` also need `semantic.enabled`.

## CLI

`watchtower memory` (`cmd/memory.go`): `status`, `index`, `open <ref>`, `recall <query>`, `reindex`, `consolidate`, `seed`, `digest-compare`, `retrieve-compare`, and two repair commands:

- `reset-to <commit>` rewinds the vault to an ancestor commit, rebuilds the index and moves the extraction watermarks forward.
- `migrate-slack-ids` adds the account prefix to bare Slack ids in aliases and provenance.

`seed`, `reset-to` and `migrate-slack-ids` have `--dry-run`.

## Tests

The guard tests carry the contract number (`TestMemory04_…`) and live in `internal/memory/`. Retired numbers live on in test names: MEM-10 and MEM-14 are now part of MEM-05, MEM-13 of MEM-01.
