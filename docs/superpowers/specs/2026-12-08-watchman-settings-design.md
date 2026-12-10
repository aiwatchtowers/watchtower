# Watchman v2 — the project's Watchman setup

**Target:** #2730 (umbrella #2729 "Watchman v2"). **Umbrella branch:** `feature/watchman-v2`.
**Status:** round 4, rewritten to the design the owner approved in ask #2299 (the round-3 text was approved in ask #2240; this round narrows it). **Siblings:** #2731 (the Watchman tab: feed, orchestrator chat, Project setup page), #2732 (Watchman mode inside a session).

## 1. Problem

Every Watchman setting lives in Settings → Profile → Watchman (`WatchmanSettingsSection`): per-project learning, backtest, learned rules and goal (#2707) next to the owner's global hard limits and a sleep window nothing acts on. What Watchman may merge is hard-coded: it lands approved work in the umbrella and in main. The owner wants a project's Watchman set up where the project is driven, in the workbench's Watchman tab (#2731), and wants to choose who merges, per project ("some want to merge into main themselves, others don't", ask #2228).

## 2. Decisions

| # | Decision | Source |
|---|---|---|
| D1 | There is no Settings → Watchman page and no product level. A project's setup lives in its Watchman tab: a one-time **setup card** above the feed, the orchestrator chat for later changes, and a **Watchman section** on the Project setup page (gear). | ask #2299 (design approved) |
| D2 | One project setting: **Who merges** (`auto_merge`): `off` "I merge everything", `umbrella` "Watchman merges tasks, I merge into main", `all` "Watchman merges everything". | asks #2228, #2299 |
| D3 | No per-project on/off. Watchman acts only in sessions and targets the owner hands it (#2732); nothing else needs a switch. | ask #2299 (owner: "how can it be off for a project?") |
| D4 | No switches for starting the next task or closing tasks already done, and the numeric caps stay constants: a handed target is driven to its end. | ask #2299 |
| D5 | With no stored row, `auto_merge` is `all`: today's behaviour, so an upgrade changes nothing for sessions already handed over. | no new behaviour without an owner action |
| D6 | The card's merge choice is pre-filled with the value of the project the owner saved most recently (else `umbrella`). The default is derived, never stored. There is no per-key inheritance from a product level (D1): this pre-fill is the only carry-over between projects. **Exception:** when the project already has armed work (sessions handed over before the upgrade, so `all` is in force by D5), the card pre-fills `all` with the hint "Now: Watchman merges everything, as before", so the card never shows a value other than the one in force. | ask #2299 card copy "Pre-filled from your last project"; prefer simple designs |
| D7 | Hard limits stay product-wide in `watchman_extra_limits` with `watchman.CheckLimits(extra)` unchanged. They are added by words in the chat (#2731's tool) and removed in the Watchman section. Built-in limits are never removable. | ask #2299; agreed with #385 |
| D8 | A change from the chat that **tightens** (merge moves toward "I merge", a limit added) applies at once with undo. A change that **loosens** (merge moves toward "Watchman merges") applies only after a Confirm button on a feed card. An **undo** link in the feed applies at once in either direction: it is the owner's own tap on a line the chat cannot click, so it already is the confirmation (as the phone's tap is, D14). An undo applies only if the value has not changed since its line: it carries the value its line set and writes through `db.SetWatchmanProjectSettingIf(q, wb, key, expect, value)`, which refuses when the current value is not `expect`; the feed then says "Changed since · undo not applied". Removing a limit is never a chat action, except undoing a limit the same chat just **created**: a limit that already existed gets "Already a limit · nothing changed" and no undo. Which direction a change goes is one pure function, `watchman.IsLoosening(key, from, to)` (Task 1, this target); the chat tool and its Confirm card are #2731's, and its spec pins them with its own test. | this spec: the chat reads session content, so an injected line must not raise autonomy |
| D9 | The sleep window leaves the screens. Its data and learner stay as they are (nothing acts on it). | ask #2299 |
| D10 | Learning still starts as today (**Start learning** in the Watchman section, or the first hand-over). It is not turned on for every project: learning spends model calls and turns Agent analytics on. The card does not claim the Watchman "learns here" unless it does. | the code; owner's cost rules |
| D11 | The project goal is the existing one (#2707, `watchman instruct --workbench`); its editor moves to the card and the section. | the code |
| D12 | #2732's hand-over sheet writes `auto_merge` only at the first hand-over on a project (`Source` is `default`); later it shows it read-only with a link to the section. Its checkpoint keys (`review_*`, ask #2303) are added by #2732 to the same key list, if approved. | agreed with #386 |
| D13 | Migration **00222** is this target's; #2731 has 00223, #2732 has 00224. | confirmed by #385 and #386 |
| D14 | The phone gets the same card and a Watchman section (who merges, goal, limits read-only, one learning line). A change on the phone is the owner's own tap behind the phone's **permissions** grant; that tap is the confirmation D8 asks of the chat. | ask #2299 |
| D15 | When two workbenches are merged and both have `auto_merge`, the survivor keeps the **stricter** value: a merge never loosens a setting silently. The cost: after a merge Watchman may stop merging where the survivor's bench let it. That is not silent: the first merge it stops on raises the owner-merge card ("merging into <base> is yours on this project"), and the Project setup section shows the value. No extra feed line is written. | this spec; listed for the owner's confirmation in the review ask |

## 3. What `auto_merge` does

Read per item, from the workbench of the target or session it acts on (a target tree lies on one board, `checkParentBoard`). A change stops the next merge, never one already sent.

- **`off`:** Watchman merges nothing: no `gh pr merge`, and for a task under an umbrella no request to the agent to merge it.
- **`umbrella`:** task branches land in the umbrella as today; the umbrella's PR into main, and a PR with no umbrella, wait for the owner.
- **`all`:** today.

Everything before the merge still runs: the CI wait, fix requests for red CI and conflicts, the relevance wait. A merge that is the owner's reaches him green, conflict-free and approved, and stays a queued merge item, deferred, never parked.

**Where it is checked.** In the merge job, after `mergeOwed` (armed first, superseded never parked, WATCHMAN-04 order kept), after both call-mark reconcile paths (`reconcileCalled`, `reconcileOtherCall`), after the landing checks (`inUmbrella`, `ownerLanded`), after `waitFix`, the open-leaves defer (`unfinishedBesidesMine` → `DeferredToEnd`, so an umbrella with open leaves never shows a card), the stuck-mark check (`isMergeMark` → `reasonMergeStuck`), the umbrella's `mergeGrace` defer, the CI wait, its fix requests and the relevance wait, and right **before** the merge: the umbrella merge request (`requestFix` with `notInUmbrellaLine`) or the call mark. In a repo with no CI the gate runs **before** the no-CI park (`reasonNoCI`), so a merge that is the owner's defers instead of parking.

The call mark is written by a new `db.NoteWatchmanMergeCall(item, lease, mark, allowed []string) (MergeCallResult, error)`: one `UPDATE … WHERE` the lease holds **and** the workbench's stored `auto_merge` is in `allowed` (a missing row counts as `all`; any other value, an unknown one included, fails the check). `allowed` comes from `p.mergeCase()`: a task into its umbrella needs `{umbrella, all}`; the umbrella's own PR and a PR with no umbrella need `{all}`. The result is `Marked`, `LeaseLost` (today's `errLeaseLost` path) or `Refused`; `Refused` defers the item like the gate does. A change before the mark stops the `gh` call; once the mark is written the call goes, and only the next merge is stopped.

**A read error** in the gate defers the item (`deferFor`, no attempt spent, logged once) instead of `j.fail`, so a lasting error never burns `MaxAttempts` into a park.

**Failures around the owner's wait.** While the card is up and the setting leaves the merge to the owner, a failed GitHub or git read is retried without spending an attempt; what a pass established (the branch is gone, there is no PR and nothing to open one from) spends attempts and parks with its reason, and so does any failure under `all`. Before the card, a pass that succeeds and waits (CI pending, a draft) gives the attempts back, so only failures in a row park. While GitHub answers `UNKNOWN` for a PR's mergeability the card waits for it in one-minute steps, at most 10 minutes.

**What the owner sees.** When the gate stops a merge it stamps the item with a new column `watchman_items.owner_merge_since` (set by `db.NoteWatchmanOwnerMerge(item, lease)`) and defers it for `ownerMergeDefer` (10 min, against the 5-min `ciDefer`: one `gh`/`git` round per waiting item per 10 min, and the drive picks up within 10 min of a merge done on GitHub). The feed reads that column. Two cards:

- **A PR** (the umbrella's PR into main, or a PR with no umbrella): "PR #N is approved and green. Merging into <base> is yours on this project." · Open PR · I merged it. In a repo with no CI it says "approved (this repo has no CI)", never "green". **The card's facts are stored with the marker**: `NoteWatchmanOwnerMerge(item, lease, card)` writes `owner_merge_card` (JSON: `pr` number or 0, `base`, `branch`, `title`, `has_ci`), read by the pass from the merge place it already holds; the feed renders only from that column, so it needs no GitHub read.
- **A task under an umbrella** (merged locally, no PR): "Task <title> is approved. Merging it into <umbrella> is yours:" followed by the whole command, as the agent is asked today: `git switch <umbrella> && git pull --ff-only && git merge <branch> && git push` · Copy · I merged it. Watchman reads `origin/<umbrella>`, so a merge that is not pushed does not land.

**The card is never stale.** The marker is only true while the item sits at the gate: every pass re-runs everything before the gate, and a pass that leaves the item anywhere else (CI red, a conflict, the head moved, a fix requested, the setting switched back so it merges) clears `owner_merge_since` in the same write that records the new state. A cleared marker removes the card.

**How the item settles.** The next pass's landing check: a PR merged on GitHub in any form (merge, squash, rebase) reads as merged by its PR state. A task is landed when its approved head is an ancestor of `origin/<umbrella>` **or its content already is in it**: `git merge-tree --write-tree origin/<umbrella> <head>` gives back `origin/<umbrella>`'s own tree, which is true after a squash or a rebase too. So a squash settles by itself, on the next pass. This content check runs in every mode, so a branch whose content is already in the umbrella settles without the agent being asked to merge it, even with no setting row. **I merged it** only saves the wait, and it never settles anything itself. The gesture (CLI `watchman merged --item N`, tower `watchman.merged`, the signed Desktop on the socket) is one conditional write, `db.RequestWatchmanOwnerMergeCheck(item, ask)`: it sets the new column `owner_merge_ask` (`check`) and `not_before = now` only where `owner_merge_since IS NOT NULL` and the item's `state` is `queued` or `deciding` (a running pass holds it in `deciding`); else it is refused. The daemon's pass, which holds the item's lease and the merge mutex as today, picks the item up, runs the landing check and clears `owner_merge_ask` in the same write that records the result. So there is one settler, the leased pass; the gesture only asks. A gesture made while a pass holds the item stays in the column and is served by the next pass. If the check finds nothing (PR still open, task not in `origin/<umbrella>`, e.g. not pushed) nothing else changes and `owner_merge_card` gets `not_landed_at`, which the card shows as "Not in <base> yet". A found merge settles the item through the same path as a Watchman merge, so the board moves the target exactly as it does today; the outcome text is "merged by the owner", which the Watchman-merge filter treats like today's "merged by someone else" (WATCHMAN-03: an owner merge stays the owner's precedent). A later pass rewrites the card's facts but keeps `not_landed_at` until the marker clears or the card's PR, base or branch changes, so Settle anyway stays open.

**When the check can never find it.** A squash or rebase where the owner resolved conflicts, or where the umbrella later changed the same lines, gives a different tree, so the content check fails forever. After a "Not in <base> yet" the card offers **Settle anyway** (with "Watchman could not see this merge. Settle it on your word?"): the same gesture with `ask = settle`, which the pass applies without a check. It exists **only for a task under an umbrella** (`owner_merge_card.pr = 0`): a PR's state is always readable on GitHub, so a PR never settles on the owner's word. `RequestWatchmanOwnerMergeCheck` refuses `settle` unless the card has `pr = 0` and `not_landed_at` set (a check already failed), and the pass checks both again before applying it, outcome "settled by the owner without a check". It is a second, explicit owner tap on a card only the owner sees; the chat cannot make it (D8), and it is the only way an item settles on the owner's word.

Switching the setting back merges on the next pass.

**The twin's prompt follows it.** `sessionInstructions` takes the session's merge mode and appends today's `watchmanMergesFact` only when Watchman will land this session's branch on its base (umbrella base with `umbrella`/`all`, main base with `all`); otherwise `The owner merges this session's work; the agent does not merge it.` The mode is read in `LiveDecide` (`twin.go`, where it calls `sessionInstructions`) from `it.WorkbenchID`; the base is the umbrella when the session's target has an umbrella parent, else main, through one helper shared with `mergePlaceOf`. A failed read gives the owner's line (fail closed), unlike the goal read beside it, which only logs. The `watchman.decide` prompt does not change: it already treats a merge as allowed only when the fact line is present, so its version stays.

**The agent's own umbrella merge.** The house flow has the agent merge a task into the umbrella locally, which is not a hard limit (only main is). With `off`, the merge step tells the session once, at the point where it would have asked for the merge: `Merging into <umbrella> is the owner's on this project: do not merge it; the owner will.` It goes through the session's plain message path, **not** `requestFix` (that sets `fix_head` and its fix wait would park the item after `fixWaitMax`); It is sent when the marker is first set; a pass that finds the marker already set does not send it again, so it goes once each time the item reaches the gate. An instruction, not a block (§11). The section's caption says so.

**Validation.** The writer accepts only listed keys and, per key, listed values (`auto_merge`: `off`/`umbrella`/`all`). The resolver reads an unknown stored value as the strictest (`off`).

## 4. Data

Migration `00222_watchman_project_settings.sql`, one plain table, no rebuild:

```sql
-- A project's Watchman settings; a missing row is the default (auto_merge: all).
-- Keys and values are validated in Go (watchman.ProjectSettingKeys), so a sibling
-- can add a key without a table rebuild.
CREATE TABLE watchman_project_settings (
    workbench_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    key          TEXT NOT NULL,
    value        TEXT NOT NULL,
    updated_at   TEXT NOT NULL,   -- UTC, fixed-width nanoseconds (2006-01-02T15:04:05.000000000Z; sorts as text)
    PRIMARY KEY (workbench_id, key)
);
```

The same migration adds `ALTER TABLE watchman_items ADD COLUMN owner_merge_since TEXT` (NULL = not waiting on the owner), `ADD COLUMN owner_merge_card TEXT` (the card's facts, §3; cleared with the marker), `ADD COLUMN owner_merge_ask TEXT` (`check` | `settle` | NULL, the owner's gesture), `ADD COLUMN owner_merge_ask_at TEXT` (the gesture's token, unique per write) and `ALTER TABLE watchman_extra_limits ADD COLUMN added_via TEXT` (`chat` | `cli` | NULL for rows from before, shown as "added <date>"), which the section's "added from the chat 9 Dec" reads. Mirrored in `schema.sql`, added to `TestAllTablesExist`, snapshot and Swift test schema regenerated. `internal/workbenchfolders/merge.go` gains the table: first one `UPDATE` sets the survivor's `auto_merge` to the stricter of the two (D15), then `opDedupe`.

**One resolver, in `internal/db`:** `db.WatchmanEffectiveSettings(q, workbenchID)` returns per key `Value` and `Source` (`project` | `default`), `LastSaved` (the newest project row's `auto_merge`, for D6) and `Armed` (the workbench has an armed session or target, for D6's exception). The card's pre-fill is computed once, in Go (`PreFill`), so the Mac and the phone show the same value. `db.SetWatchmanProjectSetting(q, workbenchID, key, value) (prev string, err error)` writes one key; `prev` is what the chat's undo writes back (`""` = no row, so undo deletes it). `internal/watchman` has no copy, so `TestWATCHMAN06_NoActingImports` is untouched. Nothing is cached.

**Limits.** The existing `db.AddWatchmanExtraLimit(kind, pattern)` / `DeleteWatchmanExtraLimit(id)` plus the sidecar rewrite move out of `cmd/watchman_limits.go` into `watchmanact.AddOwnerLimit(ctx, workspace, d, kind, pattern, via)` (`via` is `chat` or `cli`, stored in `added_via`) / `RemoveOwnerLimit(ctx, workspace, d, id)` (no import cycle: `watchmanact` already imports `db` and holds `RefreshSidecar`). `AddOwnerLimit` returns `(id int64, created bool, err error)`. Callers: the CLI (the Mac section's Remove goes through it) and #2731's chat tool, which runs in the daemon and has the workspace. No tower command adds or removes a limit. The sidecar rewrite runs after the database write, never inside a transaction.

## 5. Writers and races

| Data | Writers | Who wins |
|---|---|---|
| `watchman_project_settings` | The owner: the card and the section (Mac via CLI `watchman settings set`, phone via tower `watchman.settings_set`), #2732's first hand-over sheet, #2731's chat tool (D8) | Last write per key. A write names one key. |
| Project goal | The owner: CLI `watchman instruct --workbench` (the Mac card and section), tower `watchman.settings_set` with a goal (the phone), #2732's hand-over sheet | Last write; one row per workbench, as today. |
| `watchman_extra_limits` | The owner: the section (remove), the chat (add; undo of its own add), CLI `watchman limits` | Last write. The UNIQUE (kind, pattern) makes a repeated add return the same id, so `AddOwnerLimit` also returns `created bool`; the chat offers undo only when `created`, so an undo never removes a limit the owner already had. |
| `watchman_items` owner-merge columns | The leased merge pass writes `owner_merge_since`, `owner_merge_card` and clears `owner_merge_ask`/`owner_merge_ask_at`; the owner's gesture writes only those two and `not_before` | The pass settles; a gesture is a conditional write on the marker, refused once the pass cleared it. A gesture racing a running pass is not lost: the pass clears only the token (`ask` + `ask_at`) it read (compare-and-clear), so a later one is served next pass. |
| `auto_merge` vs the merge job | The owner vs the merge step | Checked before the merge and again in `NoteWatchmanMergeCall`. A merge already sent to GitHub completes. |

**Only the owner writes.** Three gates, one per path:
- CLI: `watchman settings set` is an owner verb, refused under an AI agent's markers (`refuseUnderAgent`), like `arm` and `limits`. The Desktop runs it from its own environment, never a session terminal's.
- Tower, Mac socket: an owner gesture is accepted only from the signed Desktop (AGENT-07).
- Tower, phone: `watchman.settings_set` is registered with `tower.Register` and `Grant: permissions` (not through `inboxfeed`'s `screen()`, which refuses every transport but the socket).

#2731's chat tool lives on the orchestrator surface only, never in a session's MCP. A new `TestMCP_NoWatchmanSettingsWrite` (Task 3, `cmd/mcp_test.go`) pins that no tool registered for workbench sessions writes `watchman_project_settings` or `watchman_extra_limits`. Loosening from the chat needs the owner's Confirm (D8).

## 6. Failure paths

| Situation | Behaviour | Test |
|---|---|---|
| The daemon restarts mid-merge | Nothing is cached. A merge item with a call mark settles through `reconcileCalled`/`reconcileOtherCall` whatever the setting says now: the gate sits after both. | `TestWatchmanMerge_OffAfterCallMarkReconciles`, `TestWatchmanMerge_OffAfterOtherCallReconciles` |
| Merging turned off between the gate and the call mark | `NoteWatchmanMergeCall` returns `Refused`; no `gh` call; the item defers with its card. Turned off after the mark: that one call goes. | `TestWatchmanMerge_OffAtCallMarkMakesNoCall` |
| The lease is lost at the call mark | `LeaseLost`, today's path, kept apart from `Refused`. | `TestNoteWatchmanMergeCall_LeaseLostVsRefused` |
| Turned on again while the item waits mid-pass | The next pass merges without a second "do not merge" line. | `TestWatchmanMerge_OnAgainMidWaitNoSecondLine` |
| A repo with no CI, `off` | Defers with the card; never the no-CI park. | `TestWatchmanMerge_OffNoCIDefersNotParks` |
| Off, the owner merges by hand | The next landing check settles it with "merged by the owner"; WATCHMAN-03 keeps it as the owner's precedent (no call mark); the drive goes on. | `TestWatchmanMerge_OffOwnerMergedSettles` (PR and umbrella rows) |
| Off, then on again | The deferred item merges on the next pass. | `TestWatchmanMerge_OnAgainMerges` |
| Off, a task under an umbrella | The "do not merge it" line goes once (idempotent on the item); no merge request. | `TestWatchmanMerge_OffTellsAgentNotToMergeOnce` |
| Off, CI red or conflicting | Fix requests run as before; the card shows only once green and approved. | `TestWatchmanMerge_OffStillFixesCI` |
| `umbrella`, a task under an umbrella | Lands in the umbrella; the umbrella's PR waits with its card. | `TestWatchmanMerge_UmbrellaModeStopsAtMain` |
| Settings cannot be read | The item defers without spending an attempt, logged once; the twin gets the owner's line. | `TestWatchmanMerge_SettingsReadErrorMergesNothing`, `TestSessionInstructions_SettingsReadErrorOwnerMerges` |
| An unknown stored value | Read as `off`. | `TestWatchmanEffectiveSettings_UnknownValueIsOff` |
| Undo of a first write | `prev` is `""`; undo deletes the row and the default returns. | `TestSetWatchmanProjectSetting_PrevAndUndo` |
| The phone lacks the permissions grant | `not_permitted`; the phone shows why and keeps the old value. | `TestWatchmanSettingsSet_NeedsPermissionsGrant` |
| The phone is offline / the Mac unreachable | The save waits in the phone's outbox for 10 minutes, the window of `watchman_act`. With no answer by then the phone shows the old value again, unlocks the controls, says the tower did not answer, keeps the owner's pick and text, and takes the save back from the outbox if it can. One delivered later is answered `expired` and writes nothing. The hub dates a save by the phone's clock and allows it to run up to 300 s ahead, so a save that could not be withdrawn (already sent, or sent without ordered actions) can still be applied up to that skew after the phone gave up, over a newer choice made on the Mac; the next record then shows it. A refusal that comes late replaces the no-answer line. A Retry is a new action with its own 10 minutes; a set is idempotent. | Go `TestWatchmanAct_LateSaveExpires`; Kit `WatchmanSettingsOutcomeTests.testUnansweredSaveFailsAfterTenMinutes`, `testRelaunchPastTheWindowDoesNotWait`, `testLateAppliedEchoTakesTheFailureBack`, `testLateRefusalReplacesTheNoAnswerLine`, `testRetryGetsAFreshWindow`, `WatchmanSettingsModelTests.testFailedSetRestoresValue`; iPhone `WatchmanSettingsCenterTests.testAnUnansweredSaveIsWithdrawn` |
| Mac and phone edit the same key | Last write wins; each screen reloads on appear and after its own write. | `TestWatchmanSettings_LastWriteWinsPerKey` |
| A workbench is deleted or merged | `ON DELETE CASCADE`; a merge keeps the survivor's rows, `auto_merge` the stricter of the two (D15). | `TestWatchmanSettings_CascadeOnWorkbenchDelete`, `TestMergeWorkbench_WatchmanSettingsStricterWins` |
| The chat adds a limit the owner already has | `created` is false; no undo offered; the limit stays. | `TestAddOwnerLimit_ExistingIsNotCreated` |
| A chat change's direction | `IsLoosening` decides it for every key and value pair, an unknown value counted as loosening. | `TestIsLoosening_AllPairs` |
| The card on a project with armed work | Pre-fills `all` with "as before". | `WatchmanSetupCopyTests.testArmedProjectPrefillsAll` |
| The owner squashes or rebases a task into the umbrella | The content check finds it; the next pass (or **I merged it**) settles it. | `TestWatchmanMerge_OwnerSquashLandsByContent` |
| **I merged it** before the merge is pushed, or on an open PR | The check finds nothing; nothing changes; "Not in <base> yet". | `TestWatchmanMerged_NotLandedChangesNothing` |
| An old undo after a newer change | Refused; "Changed since · undo not applied". | `TestSetWatchmanProjectSettingIf_StaleRefused` |
| The pass stamps the marker | `owner_merge_card` carries pr, base, branch, title, has_ci; cleared together with the marker. | `TestNoteWatchmanOwnerMerge_StoresCardFacts` |
| **I merged it** on an item not at the gate | Refused; nothing changes. | `TestWatchmanMerged_RefusedWithoutMarker` |
| **I merged it** while a pass holds the item | The ask stays; the next pass serves it; the running pass does not clear it. | `TestRequestWatchmanOwnerMergeCheck_RaceWithPass` |
| A squash with resolved conflicts | Content check fails; "Not in <base> yet"; **Settle anyway** settles it on the owner's word (Mac and phone). | `TestWatchmanMerge_SettleAnywayWithoutCheck` |
| **Settle anyway** on a PR, or before a check failed | Refused at the write and again by the pass; nothing changes. | `TestRequestWatchmanOwnerMergeCheck_SettleOnlyFailedTask` |
| The PR goes red or conflicting after the card shows | The next pass clears the marker; the card goes; fix requests run. | `TestWatchmanMerge_MarkerClearedWhenCIRed`, `..._WhenConflict` |
| The setting is switched back while the card shows | The next pass merges and clears the marker. | `TestWatchmanMerge_MarkerClearedOnSwitchBack` |
| A repo with no CI | The card says "approved (this repo has no CI)". | `WatchmanFeedCardCopyTests` (#2731), `TestNoteWatchmanOwnerMerge_StoresCardFacts` (has_ci false) |
| The card's Save fails part-way | One transaction: neither the merge choice nor the goal is stored; the card stays with the error. | `TestWatchmanSettingsSet_MergeAndGoalOneTx` |
| The phone opens the card on a project with armed work | `PreFill` is `all` with "as before", as on the Mac. | `TestWatchmanEffectiveSettings_PreFillArmed`, Kit `WatchmanSettingsModelTests.testArmedPreFill` |
| The sidecar rewrite fails after a limit change | The change stands; a warning; the daemon's upkeep rewrites it next cycle (today's behaviour, now on every path). | `TestAddOwnerLimit_SidecarFailureKeepsLimit` |
| The process dies between the limit write and the sidecar rewrite | Same as above: the guard reads the database first; the upkeep repairs the sidecar. | covered by the row above |

## 7. CLI and tower interface

- `watchman settings get --workbench N --json`: `{"workbench_id", "auto_merge", "sources": {key: source}, "last_saved": {"auto_merge"}, "armed", "pre_fill": {"auto_merge", "hint"}}`, keys pinned by `TestWatchmanSettings_JSONKeysPinned`.
- `watchman settings set --workbench N [--key K (--value V | --inherit)] [--goal TEXT]`: owner verb; prints the previous values. The card's **Save** is one call that writes `auto_merge` and the goal in **one transaction**, so it saves both or neither.
- `watchman merged --item N [--anyway]`: owner verb, the card's **I merged it** / **Settle anyway**; it only writes the ask (§3).
- `watchman limits add|remove|list` unchanged on the outside, now through `AddOwnerLimit`/`RemoveOwnerLimit`.
- Hub route for the phone: one action kind `watchman_act` (`{command, params}`, modelled on `inbox_act`) with a closed table of commands, each with its grant. The grant is read from the device row at call time and passed on in `tower.Origin.Grants`; a missing grant, an unreadable device row or a command outside the table is refused and writes nothing. The applied echo of `watchman.settings_set` and `watchman.merged` carries no result: the hub repeats a stored echo without a new grant check, so it must hold no project data. #2731 adds its own commands to the table.
- Tower commands in `internal/watchmanact` (registered from `internal/tower/commands`): `watchman.settings_set` (one key, or the goal; `Grant: permissions`, `Idempotent`, `ChangeTables: watchman_project_settings, watchman_instructions`); `watchman.merged` (`{item, anyway}` — `anyway: true` is Settle anyway, refused as in §3; `Grant: permissions`, `Idempotent`, `ChangeTables: watchman_items`, plus the target tables the settle path already names). The phone **reads** through #2731's `orchestrator.setup` (settings with sources, `PreFill` with its hint, `Armed`, goal, limits, learning line), so there is no separate read command. The Mac reads the stored rows through GRDB, but the card's pre-fill and `Armed` come from Go, through `watchman settings get --workbench N --json` run once when the card opens, so the rule has one copy. The phone writes only through `watchman.settings_set` and reads limits only. Then `make gen-interface` with golden round-trip testdata.

## 8. Screens

Mockup (approved, ask #2299): `docs/design/mockups/watchman-settings/index.html`, `mockups.png` beside it. Built with the design kit, registered as `watchman-setup-*` shots in `DesignShotCatalog` on fixture data (`acme-web`).

**Mac, the setup card** — `WatchmanProjectSetupCard(workbenchID:)`, mounted by #2731 above its feed while `auto_merge`'s `Source` is `default`. "Two things for acme-web": **Who merges finished work?** (segmented, three values, a caption that explains tasks → feature branch → main), an optional **Goal**, **Save**. Hint: "Pre-filled from your last project. Skip it and the first hand-over asks. Anything else — tell it in the chat below." On the first project (nothing saved yet) the hint drops its first sentence. The field shows the current goal; Save sends the goal only when it was edited, so an untouched field never erases a goal set before. Saving writes `auto_merge` and the goal; the card disappears.

**Mac, the Watchman section** — `WatchmanProjectSettingsSection(workbenchID:)`, mounted by #2731 on Project setup:
1. *Who merges*: the picker; caption "Off: Watchman does not merge and asks the agent not to."
2. *Goal*: the existing editor (#2707), moved from Settings.
3. *Limits, all projects*: the owner's limits with **Remove** and where each came from; the built-ins as one line.
4. *Learning*: the progress line, backtest, learned rules with Edit/Unpin (`WatchmanProfileSection`, moved for this workbench, without the sleep window), **Start learning** when not started.

Settings → Profile → Watchman is removed. The Home tile's **Turn On** opens the most recently used workbench's Watchman tab (#2731's route) instead of Profile.

**Feed cards** (screen 2 of the mockup; #2731 renders them, this target supplies the data): "Already a limit · nothing changed"; the Confirm card for a loosening change ("Watchman merges everything on acme-web, main included. This gives it more freedom, so it waits for your tap." Confirm / Cancel); the merge that is the owner's, from `owner_merge_since`, in its two forms (§3): a PR (Open PR · I merged it) and a task under an umbrella (`git merge <branch>` · Copy · I merged it). The card variant for a project with armed work and the Learning row before learning starts (Start learning) and with rules (Edit · Unpin) are in screens 1 and 3.

**iPhone** (`WatchmanSettingsModel` in the Kit over the live link; screen 4): the same card in the workbench's Watchman segment, and the Watchman section behind its gear (third phone): who merges, goal, limits read-only ("Remove on the Mac"), one learning line.

## 9. Guard and pinned tests touched

| Test | Fails? | Fix |
|---|---|---|
| `TestWATCHMAN04_NothingActsOnUnarmedSession` | No: the setting only removes merges. | Add rows: armed but `off` → no merge call. |
| `TestWATCHMAN01_MergeOnlyThroughGate` | No: the gate sits inside the merge step. | None. |
| `TestWATCHMAN01_HardLimitsDeniedWhileArmed` and the other WATCHMAN-01 limit tests | No: limits unchanged; only the add/remove path moves. | None. |
| `TestWATCHMAN02_*`, `03_*`, `05_*`, `TestWATCHMAN06_NoActingImports` | No: the resolver is in `internal/db`. | None. |
| `twin_instructions_test.go` | Yes: `sessionInstructions` gains the mode. | Callers pass it; existing rows under `all`; new rows for `off`/`umbrella`. |
| `cmd` limits tests | No on the outside; the internals move. | None, plus `TestAddOwnerLimit_*`. |
| `WatchmanSettingsCopyTests`, `WatchmanCenterTests` | Yes: the Profile section goes. | Rewritten for the card and the section; `WatchmanSetupCopyTests` pins the mockup strings. |
| `HomeCenterTests` (Turn On) | Yes, where it asserts `SettingsTab.profile`. | Asserts the Watchman-tab route. |
| `TestSchemaGolden`, `TestDesktopTestSchema`, `TestAllTablesExist` | Yes: a new table. | Regenerate with `-update`; add the table. |
| `workbenchfolders` merge | No test lists the tables by name today. | New `TestMergeWorkbench_WatchmanSettingsStricterWins`. |
| `gen-interface-check`, `GoldenRoundTripTests` | Yes: new commands. | `make gen-interface` plus testdata. |
| `internal/inboxfeed/screens_test.go` (`notFeedTables` coverage) | Only if the feed's change-table check walks every registered command. | The new tables go into `feedReads` (the card reads `owner_merge_since` on `watchman_items`, already a feed table) or `notFeedTables`. |
| `cmd` limits tests | No: the verbs keep their output. | None. |

**Inventory.** Additive only, no relaxation:
- WATCHMAN-04 gains: "A project's `auto_merge` can only stop a merge of an armed scope, never start one." (approved with the spec in ask #2240)
- WATCHMAN-01's limit text: "Settings **Add a Limit…**" becomes "the orchestrator chat or `watchman limits add`"; removal stays the owner's own limits only; the chat removes only the limit it just added (undo).
- The merge exception notes that without the fact line the twin gets the owner's line; the `watchman.decide` prompt is unchanged.

Changelog: "2026-12-xx — Watchman project setup (#2730, this spec): WATCHMAN-04 gains the setting sentence; WATCHMAN-01's add path is the chat or the CLI; additive; `TestWATCHMAN04_NothingActsOnUnarmedSession` gains the `off` rows."

## 10. Tasks

| Task | What | Depends on | Tests |
|---|---|---|---|
| 1 | Migration 00222 (table + `owner_merge_since`); `watchman.ProjectSettingKeys`, validation and `IsLoosening`; `WatchmanEffectiveSettings`, `SetWatchmanProjectSetting` (prev), `NoteWatchmanMergeCall` (tri-state), `NoteWatchmanOwnerMerge` (with `owner_merge_card`), `RequestWatchmanOwnerMergeCheck`, `SetWatchmanProjectSettingIf`, `PreFill`/`Armed`, `added_via`; schema mirror, goldens, `workbenchfolders` stricter-wins step | none | `TestWatchmanSettings_*`, `TestWatchmanEffectiveSettings_*`, `TestSetWatchmanProjectSetting_PrevAndUndo`, `TestNoteWatchmanMergeCall_LeaseLostVsRefused`, `TestIsLoosening_AllPairs`, `TestWatchmanEffectiveSettings_PreFillArmed`, `TestSetWatchmanProjectSettingIf_StaleRefused`, `TestNoteWatchmanOwnerMerge_StoresCardFacts`, `TestRequestWatchmanOwnerMergeCheck_RaceWithPass`, `TestRequestWatchmanOwnerMergeCheck_SettleOnlyFailedTask`, `TestMergeWorkbench_WatchmanSettingsStricterWins`, `TestAllTablesExist`, goldens |
| 2 | The merge gate, the call mark, `sessionInstructions` merge mode, the "do not merge" line | 1 | every `TestWatchmanMerge_*` and `TestSessionInstructions_*` in §6, WATCHMAN-04 rows, the marker clear rules, the content landing check, `TestWatchmanMerge_OwnerSquashLandsByContent`, `TestWatchmanMerge_MarkerCleared*`, serving `owner_merge_ask` (check and settle), `TestWatchmanMerge_SettleAnywayWithoutCheck`, `TestWatchmanMerged_NotLandedChangesNothing` |
| 3 | CLI `watchman settings get|set` (one-tx Save), `watchman merged`; `AddOwnerLimit`/`RemoveOwnerLimit`; tower commands with the phone grant (`watchman merged` only calls Task 1's `RequestWatchmanOwnerMergeCheck`; serving the ask is Task 2's, so the two still run in parallel); gen-interface | 1 | `TestWatchmanSettings_JSONKeysPinned`, agent-marker refusal, `TestAddOwnerLimit_*` (incl. `ExistingIsNotCreated`), `TestWatchmanSettingsSet_NeedsPermissionsGrant`, `TestWatchmanSettingsSet_MergeAndGoalOneTx`, `TestWatchmanMerged_RefusedWithoutMarker`, `TestAddOwnerLimit_RecordsVia`, `TestMCP_NoWatchmanSettingsWrite`, interface goldens |
| 4 | Mac: `WatchmanProjectSetupCard` (pre-fill read from `settings get --json`), `WatchmanProjectSettingsSection`, Profile section removed, Home Turn On route | 3 | `WatchmanSetupCopyTests`, `WatchmanCenterTests`, `HomeCenterTests`, shots |
| 5 | iPhone: `WatchmanSettingsModel` (Kit), the card and the section | 3 | Kit `WatchmanSettingsModelTests` (incl. `testArmedPreFill`), `make mobile-test` |
| 6 | Docs: `docs/features/watchman.md`, README summary, guide page, the inventory edits of §9 and changelog | 2–5 | `go test ./docs/guide` |

Tasks 2 and 3 run in parallel lanes after Task 1; Tasks 4 and 5 in parallel after Task 3. Task 1 merges into `feature/watchman-v2` first: #2731 and #2732 build on it.

## 11. Out of scope

- A per-project on/off, a product level, the sleep window on screens, drive and relevance switches (D1, D3, D4, D9).
- Checkpoints "me / Watchman" for design, spec and plan reviews: #2732 (ask #2303), on this key list.
- A hard limit on an agent's own local merge into an umbrella (§3: an instruction, not a block).
- The Watchman tab itself, the chat and the Project setup page (#2731).
