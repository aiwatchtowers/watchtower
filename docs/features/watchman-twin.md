# Watchman — wait points and the twin worker

In a session handed to Watchman, every place where the agent waits for the owner becomes one row of `watchman_items`. The twin worker (`watchmanact.Twin`, run by the daemon) leases the row, decides it with the model and acts. Part of [watchman.md](watchman.md). Diff and document reviews: [watchman-reviews.md](watchman-reviews.md). Commands and prompts: [watchman-limits.md](watchman-limits.md), [watchman-passes.md](watchman-passes.md). Contracts WATCHMAN-01, 02, 04 in [docs/inventory/watchman.md](../inventory/watchman.md).

Spec: `docs/superpowers/specs/2026-11-16-watchman-design.md` §§3, 4, 7.

## Items

`watchman_items` holds one row per wait point, UNIQUE `(ref_kind, ref_id, kind)`. `internal/db/schema.sql` lists every column and CHECK.

- `kind`: `ask`, `review_doc`, `check`, `handover`, `permission`, `review_code`, `guard`, `stall`, `merge`, `relevance`, `drive`. The last rows are written by other parts: [watchman-stall.md](watchman-stall.md), [watchman-merge.md](watchman-merge.md), [watchman-finish.md](watchman-finish.md).
- `state`: `queued`, `deciding`, `waiting_fix`, `done`. Lease fields: `lease_until`, `attempts`, `not_before`.
- The decision: `choice`, `rationale`, `precedent_ids`, `confidence`, `importance`, `category`, `cost_usd`. `unsure` is 1 on every row (the default); the app shows it as a badge on a decision.
- The question is redacted and clipped to 2048 runes.
- The feedback columns belong to the owner's side: see "Morning feedback" in [watchman-journal.md](watchman-journal.md).

## Who queues

- `ask_owner` in an armed session queues the ask: kind `ask`, a `check` ask as `check`, a `review` ask as `review_doc`. It wakes the daemon.
- `permission-wait` queues a permission prompt. The guard queues its `guard` denials. A prompt that is a dialog in the terminal (`terminal_call_id` is set) is never decided: its item is deleted, because only the terminal answers it.
- `finish_session` first promotes the handover ask to a **held** handover (`PromoteWatchmanHandover`, error `db.WatchmanHandoverHeld`), then queues the `review_code` item through the finish gate (PROJ-14). In an armed session a review ask is refused as a handover ask.
- Each pass `ScanWatchmanWaitPoints` queues open asks and pending prompts of armed sessions that have no item, so a writer whose insert failed is repaired. An automation's asks are left out.
- A folder suggestion (`owner_asks.kind = 'folder'`) is never a wait point: `queueWatchmanAsk` and the scan skip it, and the ask source never learns it.
- A failed insert never fails the tool. The wait point stays the owner's.

## Held handovers

The twin must not continue a session that has not finished, nor decide its handover as a plain question. So the lease skips a held handover.

- Only the finish's own write releases it (`FinishTerminalSessionSettling`, one transaction). A refused or failed finish leaves it held. The same write closes the session's other held handovers `superseded`.
- A held handover whose ask was withdrawn or deleted closes `superseded`; one the owner answered closes `owner_first`. Both without a model call.
- Daemon upkeep closes `superseded` the held handovers of a session that ended without a passing finish, went away or was taken back. A row in `deciding` is closed only when its lease expired (the worker died).
- A handover closed `superseded` whose ask still waits is held again when the armed session's finish names that ask again. It is the same row: `created_at`, cost and `moves` stay, and the earlier close leaves no journal entry.
- An ask the twin already answered as a question gets a handover row beside it. It is decided without answering the ask again, and the earlier answer stays in the journal.
- How a restart moves a held handover to the new session: [watchman-stall.md](watchman-stall.md).

## A pass

`startWatchmanTwin` runs a pass at start, on every Watchman wake and on each cycle's nudge. `Twin.RunOnce` settles owed handover starts, releases helper merges, then leases items.

- At most 2 items are decided at once (`MaxDeciding`); a lease is 10 min (`LeaseFor`). An attempt that runs past its lease writes nothing.
- The lease reads the arming again (`LeaseArmedWatchmanItem`, WATCHMAN-04). A merge needs the session's own arming or its target's: cover through a parent is not enough.
- Each pass binds the current model routing. The twin's calls run outside the cycle's AI worker pool (`watchmanTwinGenerator`), so a busy cycle cannot time out a label check, which would park the item.
- **While background AI is paused** the twin still scans wait points and retries held lines, but leases nothing. It decides under an admitted `phase:watchman-twin` context.
- **While the workbench learns** (`db.WatchmanLearningSQL`: not learned yet, or a relabel pass is pending) `ask`, `check`, `handover`, `review_doc` and `review_code` items wait `queued`, with no attempt and no model call. They are leased in creation order after it; the learner nudges the twin. A read error counts as learning.
- Three things are leased during learning, none with a model call:
  - an item whose ask the owner closed: it ends (not a handover whose ask the twin answered itself);
  - a document review that the project leaves to the owner: it is parked;
  - permission prompts and guard checks, because the agent blocks on them. A prompt is parked for the owner unless Go alone sends it back as a rewrite; a guard check is refused ([watchman-passes.md](watchman-passes.md)).
- `WatchmanWaitingForLearning` counts what waits. Go and the Desktop's journal query share the cases in `internal/db/testdata/watchman_waiting_learning_cases.json`.

## How an ask is decided

Asks, document reviews, handovers and checks first read what the owner wrote in the session, and read it again before the answer is written. A new line or a failed read puts the item back: [watchman-owner-lines.md](watchman-owner-lines.md).

1. An ask that asks for a browser grant is parked and left open, with no model call (BROWSER-04). A check that cannot be read never counts as "not a grant": the attempt fails, and the last one parks with the ask open.
2. A `check` ask is answered with a fixed text.
3. `watchman.AskParkedBy` reads the title, the summary and the questions. Options and the changes text are not read here.
4. The light-tier label check reads the same text. It can only add a park. An error, or no answer in 2 min (`labelTimeout`), parks.
5. The strong tier decides (`watchman.decide`, see [watchman-learning.md](watchman-learning.md)). It gets the profile, the precedents and the owner's instructions. For an ask that touches a behavior contract it also gets the fact line and the extra choice `owner` ([watchman-reviews.md](watchman-reviews.md)).
6. Both checks run again with the choice added. This second label call reads the whole situation, options included.
7. `handoff = owner_only` (the step needs the owner's own hands: a token, a sign-in, his device, a payment) hands the ask over instead of answering it.

"Run it yourself" as an extra choice: [watchman-blocks.md](watchman-blocks.md).

Outcomes: `answered`, `handed`, `parked` (the ask is answered `Parked for the owner: <reason>`, `db.WatchmanParkedPrefix`), `owner_first` (the owner answered first), `superseded` (the ask was withdrawn after the decision; before one the item is deleted). `superseded` takes no feedback.

## Handovers: starting the next session

The options are continue in a new session, park for the morning, and accept as done. A handover of a session covered through its parent alone is parked with no model call, as a parent gives no right to start one.

- "Continue" writes `next session not started yet` (`WatchmanStartPending`) in the answer's own transaction, so a crash before the start is repaired by the next pass (`retryStarts`).
- A start claims it (`next session starting`). A failed start makes it owed again, up to 3 tries, then it ends as `starting the next session: <err>` and waits for the owner until **Mark done**.
- A claim found after a daemon restart becomes `next session may have started — check the workbench` and is never retried.
- The start needs the source session's own arming row, or an armed target that covers the **destination** target. The claim's statement checks it again; otherwise the start ends `Next session not started: Watchman was taken back`. Upkeep keeps the arming row of a finished session while its handover is queued, deciding or owes a start. A deleted session's row is pruned in any case.
- At the limit or the cap the start stays owed. It also stays owed, with one card for the owner, while nothing guards the default agent (`keepOwed`). Such a refused start ends when nobody needs it: its handover or target is gone, the target is closed, the card was marked done, or a session was started on the target (`db.EndWatchmanStartIfOver`).
- The owner may start a session on the target himself. His row before the claim wins; after the claim both run.
- A helper's next session (`helperStart`) waits while any other session works on its target, with no time limit. See [watchman-sub-sessions.md](watchman-sub-sessions.md).

## Failures

- The third failed attempt parks (`MaxAttempts`). A failed read of the owner's lines has its own waits and reason ([watchman-owner-lines.md](watchman-owner-lines.md)). A `guard` item never parks for used-up attempts: it is refused with a line, and the owner hears of it after 5 failures in a row in one session.
- A provider refusal (limit, outage, no fallback) is retried once after 15 min (`ProviderRetry`), then parked with the provider's reason. A bad or timed-out reply is a plain failed attempt.
- A shutdown neither parks nor spends an attempt.
- No timeout parks a waiting item.
- The Mac asleep: nothing runs, and the journal shows the gap. The daemon stopped: the strip, the panel and the journal say `Watchman is not running — the daemon is stopped`.
- A session that is gone: the answer stays stored for the next session (`get_ask`), and the journal says `session ended`.

## Delivery

The twin has its own `askanswer.Answerer` (the hub keeps another) over its own session port. Its held lines survive a restart in `<workspace>/watchman_held_asks.json` (`watchmanact.FileHeldStore`). When a held line ends, `NoteWatchmanHeldDelivery` writes the result to the item; at start `SettleWatchmanDeliveries` repairs the items no held line stands behind.

## Code and tests

`internal/watchmanact/twin.go`, `twin_ask.go`, `internal/db/watchman_items.go`, `internal/daemon/watchman_twin.go`, `cmd/sync.go` (`wireWatchmanTwin`). Tests beside them; the guard tests are listed in the inventory.
