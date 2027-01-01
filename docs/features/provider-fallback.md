# Claude ↔ Codex quota routing

When the owner's preferred AI provider is out of subscription quota, Watchtower can run the work on a reserve provider. The reserve is off until the owner turns it on. Routing switches only on a confirmed quota block and never replays a turn that has started.

Spec: `docs/superpowers/specs/2026-11-02-provider-fallback-design.md`. For the user: [AI providers](../guide/concepts/ai-providers-and-cost.md).

Parts:

- This file: the fallback list, the router, deferred background work, automations, failures and writers.
- [provider-fallback-chat.md](provider-fallback-chat.md): chats and other calls with tools, sticky reserve, the routing card.
- [provider-fallback-settings.md](provider-fallback-settings.md): agent paths, config writes, connection test, limits check, how the daemon applies a saved change.

## The fallback list

`ai.fallback.peers` lists the providers that may stand in for each other. Absent, empty or `[claude, codex]` is the default pair, and `TestRoutingRevisionDefaultPeers` pins that these give the same routing revision hash.

- **Who decides.** Every reserve decision reads the list: `providers.ReservePeer`, `providers.PairsFor` in the router, and `providers.CatalogPeer` for the chat's catalog and `ai models --json`.
- **Who counts.** An entry counts only when its harness module has the `LLM` facet and `Caps.Quota`. A harness outside the list is never picked (`TestRouterCustomPeersDriveTheReserve`).
- **OpenCode** reports no quota, so it is never a reserve and has none (`TestOpenCodeNeverTakesOverClaudeQuota`). **Antigravity** has a quota but is a reserve only when the owner lists it (`TestFallbackDefaultPairOnly`).
- **A custom list never fails config load**, so a pair that the Desktop writes cannot lock the owner out. A reserve outside the list, an enabled fallback without a reserve, or an unknown entry is reported as "reserve invalid" (`config.FallbackPeersProblem`). Such a pair means fallback off, and the preferred provider runs alone.
- **The default list** keeps the stricter validation and its refusals.
- **Who asks.** Callers that choose a routed path ask `AIConfig.FallbackOn` first, as do `ai routing-status` and the background-AI consent text. So Ollama is never handed to the router and a broken pair never uses a chat's sticky reserve. A request that still reaches the router is downgraded with a diagnostic (`TestRouterCustomPeersInvalidPairRunsPreferredAlone`, `TestAISessionRoutingBrokenCustomPairIgnoresSticky`, `TestToolRoutingOffForBrokenCustomPair`).
- **`WATCHTOWER_AI_FALLBACK_PEERS`** is read the same way by load and diagnostics. `PeerList` trims entries and drops blank ones.
- **`config set`** refuses an unknown entry. It also refuses any key of the pair (`ai.provider`, `ai.fallback.provider`, `ai.fallback.enabled`, `ai.fallback.peers`) when the staged file would leave an enabled fallback without a pair under a custom list. The check is under the config write lock, environment overrides do not hide the problem, and other keys still save (`TestConfigSetFallbackPairJudgedOnStagedFile`).
- **The shown reserve** (`reserve_peer`) is the configured one when it pairs and can run in this build, else the first runnable paired entry in list order.

A known harness with no transport in this build is refused with `transport.ErrUnwired` everywhere. It never runs on Claude instead (`TestHARNESS02_TransportRefusesUnwiredModule`, `TestHARNESS02_UnwiredProviderRefusedByEveryDispatch`). An unknown `--provider` is refused in `applyProviderOverride`.

## The router

`internal/providerrouting` holds `Router`. Policy is checked before each attempt, and a forbidden preferred provider ends the call.

- **What may retry.** Only isolated calls without tools (`batch_text`, `image`), once, after a confirmed subscription quota block or a known shared one. Auth errors, a short 429, malformed output, cancellation, transport, capability and model errors never switch the provider.
- **`WrapGenerator`** is shared by the CLI, bounded and pooled factories and the coach. Each leaf uses its own provider's model bucket, and native session ids never cross providers.
- **Worker pool.** Both attempts use the one pool. The total timeout includes time in the queue and does not start again for the reserve. A known cooldown is checked before a worker is taken. Enabled routes get the default total timeout, so that a caller without a deadline can still recover a due circuit; an earlier deadline of the caller wins.
- **Legacy path.** With routing off or an explicit provider or model pin, the original generator runs with its original deadline. The Stop and ask guards call `legacyCLIGenerator`, and the spec reviewer is excluded too. `automation.*` calls are legacy unless the SDK supplies `WithAttemptHook`.
- **Calls with tools** use `Router.Select`, which reads metadata only: it starts no child and replays nothing.
- **Scheduled callers** use `providerrouting.Preflight` or `Router.Check` before they claim work. These take no recovery lease; the lease is decided when `Run` starts.
- **`ErrDeferred`** is the result when no provider can run. `Deferred.Attempts` is 0 for a known wait and above 0 when the quota was found during calls. The error also keeps the `digest.ErrAICall` marker that older retry code reads.

### Health

`internal/providerhealth` is one store for the whole installation, shared by all processes under a file lock. Routing uses only quota errors that real calls met, not usage percentages.

- **Scopes** are the exact account and the selected model. Without a reliable account identity the scope is the installation and provider. Claude's weekly Opus and Sonnet windows count only for a model of that family; Codex's named-model limits only on an exact model match.
- **Recovery.** One caller wins the recovery lease and makes a real call. A passed reset time alone never means "available".
- **A broken store** gives a diagnostic and permits the same limited attempts for that request. It cannot replace a valid result or permit more attempts.
- No credential reader, sign-in manager or poller belongs to routing.

### Usage rows

A leaf's `llmusage.Record` carries `operation_id`, `attempt` and `config_revision` with the provider and model that really ran. A wrapper never writes a second row, and a cooldown writes none.

### Codex without tools

The batch and image profiles turn off both `shell_snapshot` and `shell_snapshot_v2`. Codex configures the older snapshot independently of its shell tool, so with only the tool off it can still start the owner's login shell. Every other Codex run that Watchtower starts itself (chats, `ai query`, the spec reviewer, `agent()`) has both off too (`disabledFeatures`). Only workbench terminal sessions, which are the owner's own Codex, keep them.

## Deferred background work

A wait for a provider spends no attempt, and the source stays due. `digest.ProviderDeferred` recognises it; for joined errors every part must be a wait, so a real failure keeps its own error policy. With routing on, or when a worker met a provider wait, a channel digest batch that succeeds does not hide the failure of another: the saved digests stay and the run returns the error. Otherwise a partial success counts as success.

Only opt-in routed steps keep durable records of a wait. Off and pinned routes, and ordinary CLI commands, write none.

| Work | What keeps the input | Rule |
|---|---|---|
| Slack digest batch | `digest_pending_window.json` | pins the original window across partial commits, restarts and a new day |
| Daily rollup | `digest_pending_daily.json`, `digests.daily_attempt_id` | pins one UTC day. The random token is written with the output, so completion is exact even when newer rows arrive. `rollup_attempts.txt` does not move on quota |
| People batch | `people_pending_window.json` | stays until `last_people.txt` is saved. The success time is the start of the original window, so later data is not claimed as covered |
| Gmail, IMAP and Jira idea extraction | receipts in `ideas_extraction_windows` | digest, receipt and source floor commit in one transaction. An empty result saves a receipt without an empty digest |
| History chunks | considered receipts per chunk and account | see [history-backfill.md](history-backfill.md) |

- The JSON files hold ids and times only, never prompts or source text. An invalid one is an error and keeps its bytes; a `StartedAt` in the future is accepted because of clock skew.
- Committed output and considered marks are skipped on a retry. Current filters, account eligibility and fast-forward guards still apply.
- A source reset, an account deletion, a history reset or removal of the saved output invalidates the matching receipts.
- `daily_attempt_id` is kept by ordinary upserts and is not part of the public digest shape.
- While the provider is unavailable, a failed people batch does not start the per-person fallback. With routing off, other batch failures still do.
- **Without a durable record**: tracks, memory extraction, idea consolidation and reaction commands stop, count no retry, leave their mark where it was and start again next cycle. The briefing and custom tracks do so only while they wait for the local model (`localonly.AsWait`); a provider without quota spends one of their three attempts of the day.
- `digest.period`, the weekly trends and Linear extraction have no such guarantee. Nothing here is a general job queue.

## Automation attempt accounting

The attempt meter (`internal/automations/attempt_meter.go`) surrounds `llm()` and the built-in primitives.

- **Admission.** Each physical attempt checks the run's remaining tokens, its active time and cancellation. The input estimate is reserved across concurrent workers and released when the real usage is debited.
- **One budget.** The preferred attempt, the reserve attempt and the single JSON-schema retry share the run's budget and one step. A refused admission makes no step of its own.
- **What is debited.** A leaf's fresh `Input` plus `Output`. Cache reads and writes stay in the usage ledger only, as on the unrouted path ([automation budgets](automations-runs.md#budgets)). A routed call does not also debit the aggregate.
- **Unknown usage is never free.** A reported zero stays zero. Missing usage is estimated from the input and the partial output and marked as estimated. When no estimate is possible, the remainder is unknown and no further model call is admitted; a waiting run keeps that gate when it resumes.
- `reported_cost_usd` sums only the cost that the provider reported.
- **`agent()`** chooses the provider before the child starts and is never retried. A quota error during it ends the step and keeps its proposals; a later call may choose the reserve.
- No whole recipe or primitive is replayed because of quota.

## Writers and failures

| Data | Writers and winner | Failure and restart |
|---|---|---|
| Saved YAML | Desktop `ConfigService.save` and the CLI, each atomically under the config write lock. The current file wins | a later save makes an earlier acknowledgement void, also for A→B→A (`TestRoutingSavedVersionAtomicReplacementEqualTimestamp`, `testNewSaveWinsAgainstDelayedOldResponse`) |
| Routing generation and its acknowledgement | the daemon only: it publishes one immutable generation, then writes the acknowledgement | a failure before publishing keeps the old generation; a failed acknowledgement leaves it unconfirmed; a restart rejects the old identity (`TestRoutingReloadPublishAndAckFailuresAndLatestSaved`, `TestRoutingAckIdentityLossReplacementAndCorruption`) |
| Health and lease JSON | every routed process under one file lock; one lease claimant wins | process death releases the lock and the lease expires (`TestProcessesCompeteForOneLease`, `TestProcessDeathReleasesStableLock`) |
| Receipts and watermarks | the daemon's pipelines and the full-history CLI paths, with exact-claim transactions. A manual backfill with a narrower scope writes none | committed input survives a failure in the middle; the rest stays due (`TestBackfillDeferredDeclinedPrefixSurvivesRestart`, `TestBackfillDailyDeferredDoesNotReplaySavedDayOnNewData`) |
| A chat's pin and actual provider | `ai session` and the chat engine | see [provider-fallback-chat.md](provider-fallback-chat.md) |

Fallback itself never writes the configuration.

## Turning it off, downgrade, limits

- Turning the reserve off affects later jobs. A started one finishes with the generation it captured. Chats, pending windows, receipts, usage and both model buckets stay.
- An older binary does not understand all the fields and does not reverse migrations. Use a backup and a compatible binary; do not downgrade a live schema by hand.
- Organization policy, media capability checks, the code-question boundary, Stop with pending actions, and workbench terminals are not changed by routing.
- A Slack home-team mismatch is a revoked account, not a provider quota.

## Tests

`internal/providerrouting`, `internal/providerhealth`, and in `cmd`: `TestRoutingIntegrationStrictLeavesDeferredRestartAndRealRecovery` (real leaves with fake CLIs, both out of quota, restart, recovery) and `TestRoutingFactoriesPhysicalLeafLedgerBothDirections`. They use fake processes and servers; none proves a live provider.
