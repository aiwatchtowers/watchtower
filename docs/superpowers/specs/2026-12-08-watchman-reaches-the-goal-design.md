# Watchman reaches the goal of a handed session

**Target:** #2705 (leaves #2706, #2707, #2708). **Status:** design.

## Problem

On the night of 2026-12-08 three handed sessions stopped and stayed stopped until morning:

- PR #1195 (session 374): the twin decided **approve** on the re-review, Go parked it (`ProtectedChange`: the diff touches `docs/inventory/workbench.md`). The agent had ended its turn while the review was queued, believing Watchman would send another round. `finish_session` would have passed after the park (`watchmanReviewGate` lets a parked review through), but nobody told the agent, and the stall watch never pinged: the handover held by the finish (`WatchmanHandoverHeld`) made `WatchmanSessionItemsPending` read the session as waiting on Watchman.
- PR #1197 (session 370): the same, a guard test's body in the diff.
- Plan ask #2188 (session 371): the twin decided **approve**, `ProtectedDoc` parked it because the plan's last task is "Docs, inventory, user guide" (the string `docs/inventory`).

The owner's rule (ask #2196): a session handed to Watchman is Watchman's to finish. The owner states the goal for the project or for one session; Watchman reaches it. Of 14 twin reviews, 6 approvals were parked by the inventory check; in this repository every feature edits the inventory, so the check parks almost every approval.

## Decisions

- D1. In a handed session the twin decides changes to behavior contracts and guard tests like any other change; Go no longer parks them (ask #2196, "Делай все три"; conversation: "если я отдал вочмену мне похую но он должен достичь цели").
- D2. The other hard limits stay (push or rebase onto main, the agent's own PR merge, tag, release, TestFlight, force push, outward sends, standing grants, deletes and file tools outside the folder) (ask #2196 summary).
- D3. Watchman gets a project goal: a workbench-scoped instruction; a target's and a session's instruction refine it (ask #2196; conversation: "Цель я могу указать общую для проекта или конкретно на сессию").
- D4. No handed session waits silently: a parked finish review is told to the agent, and a held handover never mutes the stall watch while nothing of Watchman's own is queued for the session (ask #2196).
- D5. v1 has no switch that puts the inventory check back; the owner's goal text reaches the twin, which may ask for changes by it (conversation, prefer simple designs). If the owner wants the park back, it becomes a later target.

## 1. Contracts and guard tests are the twin's (#2706)

- `protectedPlace` (`internal/watchmanact/twin_review.go`) no longer returns `ProtectedReason`. `ProtectedChange` and the diff's `GuardEdit` become a fact in the review situation: one line `This change edits a behavior contract or a guard test: <why>. CLAUDE.md asks to keep guard tests strong; approve only what serves the goal.` placed before the diff, so the clip never drops it. A diff too large to check still parks (`reasonDiffUnchecked`): that is "cannot read", not "protected".
- The `review_doc` approve path drops the `ProtectedDoc` park and the `errDocFolderUnresolved` park that only feeds it; the same fact line goes into the document review's situation when `ProtectedDoc` matches.
- `watchman.AskParkedBy` drops the `inventory` row (`LimitInventory`), and the label call's park reason (`labelParkReason`) and the label prompt stop naming inventory contracts, so an ask about a contract goes to the twin.
- The merge gate (`merge.go`) drops "a protected change never reaches it": a PR the twin approved merges on green CI as any other.
- `ProtectedReason` and `ProtectedDoc`'s park code go; `ProtectedChange`/`ProtectedDoc` stay as detectors for the fact line.

Failure modes: the model approves a weakened guard test — accepted by D1; the fact line makes it visible to the model, and the owner sees every twin decision in the journal (OK/Correct). Inventory unreadable while building the fact line: the line says `may edit a behavior contract (inventory unreadable)`, no park.

Writers: unchanged — the twin's approve and the owner's approve race by the round's open-state guard, as today.

## 2. A project goal (#2707)

- Migration `00218_watchman_workbench_instruction.sql`: `watchman_instructions.scope` CHECK gains `'workbench'` (table rebuild in one `BEGIN IMMEDIATE` block per CLAUDE.md). `schema.sql`, the golden snapshot and the Desktop test schema follow.
- `db.WatchmanSessionInstructions` returns the workbench text too (the session's `workbench_folder_id` → its workbench, or the session row's project); `sessionInstructions` renders `Project: … / Target: … / Session: …` in that order, the merge fact last. The twin reads the project goal only for an armed session (WATCHMAN-04 unchanged).
- CLI: `watchtower watchman instruct --workbench N --text-file F` (owner verb, refused under an agent like the other scopes). `watchman status --json` carries the workbench's `instruction`.
- Desktop: Settings → Profile → Watchman shows each workbench's **Goal** field (multi-line, saved through the CLI on Save); empty clears it. `PruneWatchmanInstructions` drops a workbench row when its workbench is gone.

Failure modes: the CLI write fails → the sheet shows the error and keeps the text; the workbench row read fails → the twin decides with the target and session texts and logs it (as today for a failed read). Writers: the owner only (CLI, Desktop through the CLI); last write wins.

## 3. No silent wait (#2708)

- **The park is told.** When the twin finishes a `review_code` item parked (any reason) for a live session, it delivers one line through `Answerer.DeliverLine`: `Watchman: the review of your changes waits for the owner (<reason>). finish_session passes now — call it, with handover_ask_id for anything left.` A `review_doc` park delivers `Watchman: the review of ask #N waits for the owner (<reason>). Keep working on what does not depend on it.` Delivery failure is logged; the stall watch below is the backstop.
- **A held handover never mutes the stall watch on its own.** `WatchmanSessionItemsPending` counts a held handover only while the same session has a `review_code` item `queued` or `deciding`. Once the finish review is done (approved, changes, parked), the stall watch treats a stopped session as stopped: it pings (the ping tells the agent to call `finish_session`), and after `StallMaxPings` it restarts or parks a `stall` card under WAITING FOR YOU, as today.
- The shared SQL cases in `internal/db/testdata` get the deadlock rows from sessions 374 and 370.

Failure modes: the daemon restarts between the park and the line — the line is lost, the stall watch pings within `StallAfter`. The agent finishes between the park and the line — the line reaches a finished session and is dropped (`DeliveryNoSession`).

Writers of `watchman_items`: the twin (lease, finish), `finish_session` (queue, promote handover), upkeep (supersede) — unchanged; the pending read is a read.

## Guard tests touched

- `internal/watchmanact/twin_review_test.go::TestWATCHMAN01_TwinNeverApprovesContractChange` — fails by design. Rewritten as `TestWATCHMAN01_TwinDecidesContractChange`: a diff touching `docs/inventory/**` and a plan naming a guard test reach the model and carry the fact line; the other hard limits still park. Owner OK: ask #2196.
- `internal/watchmanact/merge_test.go::TestWATCHMAN01_MergeOnlyThroughGate` — the "protected change" row fails; it is removed, the other rows stay.
- `internal/watchman/asklimit_test.go::TestAskParkedBy` — the inventory rows flip to "not parked".
- `internal/watchmanact/protected_test.go` — detectors stay, park assertions go; `twin_review_live_test.go` protected checks become fact-line checks.
- `internal/watchmanact/stall_test.go`, `internal/db/watchman_stalls_test.go`, `internal/tools/workbench_finish_watchman_test.go` — the held-handover rows change: held + no queued review → not pending. New tests cover the 374 deadlock end to end.
- `internal/watchmanact/twin_test.go::TestWATCHMAN04_NothingActsOnUnarmedSession` — must stay green: the park line and the project goal act only on armed sessions.
- `docs/inventory/watchman.md` WATCHMAN-01 text and Changelog are updated in the same PR.

## Tasks

1. #2706 — contracts are the twin's (§1, guard rewrites, inventory text).
2. #2707 — project goal (§2: migration, db, CLI, twin, Desktop).
3. #2708 — no silent wait (§3).

Tasks 1 and 3 touch `internal/watchmanact` and can run in parallel lanes; task 2 is independent of both.
