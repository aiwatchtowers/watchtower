# Who approves the design, the spec and the plan

Target #2732, umbrella #2729 "Watchman v2" (branch `feature/watchman-v2`).
Adds to [Watchman mode](2026-12-09-watchman-mode-design.md) (the hand-over sheet, the phone) and to
[Watchman settings](2026-12-08-watchman-settings-design.md) (#2730: the settings store, the setup card, Project setup).
Mockups (approved, ask #2342): [docs/design/mockups/watchman-checkpoints/](../../design/mockups/watchman-checkpoints/README.md),
live copy https://claude.ai/artifact/VsbMttUMJBEXgZ12KzzTLe. Section 6 (other states of the sheet) came later and is approved with this spec.

## Problem

In a session handed to Watchman, Watchman answers every document review. An owner who wants to approve
specs but not plans can only write that into an instruction, which a model reads and may weigh wrongly. The
owner wants a setting per project: for the design, the spec and the plan, "me" or "Watchman".

## Decisions

| # | Decision | Source |
|---|---|---|
| C1 | Three project settings: who approves the design, the spec, the plan. Each is Me or Watchman. | ask #2303 |
| C2 | Merges stay the `auto_merge` setting. A release is always the owner's and is no setting. | ask #2303 |
| C3 | A new project is pre-filled from the last one. | ask #2303 |
| C4 | The choice is in Project setup (and its first-run card), in the first hand-over sheet and in the project chat. The sheet asks once; later it shows one read-only line with a link. The chat part is built by #2731 (§5, "What #2731 builds"). | ask #2303, mockups ask #2342 |
| C5 | A design review is a review ask with the new `doc_type: design`. A review without a label the app knows is `other`, and Watchman decides it. | ask #2303 |
| C6 | On the very first project all three are pre-set to Me, and the person is made to set them up. | ask #2342 |
| C7 | Work already handed over on a project without these settings goes on as now (Watchman approves) until the owner chooses. | ask #2342 |
| C8 | How C6 is enforced: no new hand-over goes through on a project until all three are stored. The three rows are open in the sheet, and pressing Hand over (or Save on the setup card) with them on screen stores them. Skipping the setup card moves the question to the first hand-over. There is no extra "confirm" button, so an owner can press Hand over without reading the rows; they then get the pre-set values, which on the first project are all Me. | author's reading of C6, **for the owner to confirm in this review** |
| C9 | The setting is enforced in code before any model call. No goal, instruction or learned rule can give Watchman a review the owner kept. | author; follows from C1 |
| C10 | On a project with work already handed over and no choice yet, the rows are pre-set to Watchman, the value in force (C7), not to the last project's choice: pressing Hand over must not silently change how the running sessions are treated. The hint says so. | author, **for the owner to confirm in this review**; narrows C3 |
| C11 | Switching to Watchman does not hand over a review that already waits for the owner; the next one is Watchman's. The caption in Project setup says so. | author, **for the owner to confirm in this review** |
| C12 | The order is design, spec, plan: a session cannot file the next document while its earlier one waits for an answer or was sent back. An approval lets the next one through, and so does the owner's Dismiss, which already tells the agent not to wait and to go on with its own default. An earlier document cannot be filed beside an open later one. This holds in every workbench session, also one not handed to Watchman; today only an open spec holds a plan. | author, **for the owner to confirm in this review**; from the mockup's promise that the session waits (ask #2342) |

## Out of scope

- The project chat, the Project setup page on the phone and the publisher of its record are built in #2731, not here; the three rows on that page and on its setup card are ours (Task 14). §5 lists what #2731's parts must do and which tests prove it; the umbrella does not go into main without them.
- Detecting an approval hidden in another kind of ask (a `question` "is this spec fine?"). Only review asks are checkpoints.
- Guessing `design` from a path. A file named `…-design.md` stays a spec, as today.
- Reviews of code and merges.

## 1. The settings

Three keys join `db.WatchmanProjectSettingKeys`: `review_design`, `review_spec`, `review_plan`, values
`me`, `watchman` (strictest first). `watchmanProjectSettingDefault` is `watchman` for each: a missing row means what
happens today (C7). An unlisted stored value reads as `me`. No migration: the table is key/value.

`db.WatchmanEffectiveSettings` returns them in `Values` with no change. It also gains, computed in Go once for the
Mac and the phone and never stored:

- `ReviewPreFill map[string]string`, per key, the first rule that fits:
  1. the project has its own value: that value;
  2. the project already has work handed over (`Armed`): `watchman`, the value in force;
  3. another project has a saved value: the most recently saved one for this key;
  4. otherwise `me` (C6).
- `ReviewPreFillHint`, one line by the rule used for the keys that are not set yet (rule 2, 3 or 4, the first in this order that was used):
  - 2: "Now: Watchman approves all three, as before."
  - 3: "Pre-filled from your last project."
  - 4: "All three are yours until you change them."

**Saving several at once.** `watchman.settings_set` gains an optional `settings` map (`{key: value}`); `SaveProjectSetup`
takes the same map. All keys and the goal land in one transaction or none does. `key`/`value` keep working; a key given
both ways, an unlisted key or an unlisted value refuses the whole save. The CLI gets `watchman settings set --set key=value`
(repeatable, together with `--if-unset`: each key is stored only while the project has none of its own). `settings get --json`
lists the three keys in `sources` and `last_saved` and adds `reviews {design, spec, plan}` and `review_pre_fill {design, spec, plan, hint}`.

## 2. The hand-over

`HandOverRequest` gains `Reviews map[string]string` (hand-over file and phone action: `reviews {design, spec, plan}`).
Inside the hand-over's one transaction, before the arming row is written, `db.StoreWatchmanReviews(tx, workbench, given, now)`:

- a key the project has not stored and the request gives is stored;
- a key the project has not stored and the request lacks refuses the hand-over: `ErrReviewsUnset`, "Choose who approves the design, the spec and the plan first";
- a key the project stored with another value than the request gives refuses it: `ErrReviewsChanged`, "Who approves was set elsewhere. Check it, then hand over again".

A refusal writes nothing. The check runs for every **new** arming, whoever asks:

| Path | What happens on a project without the three |
|---|---|
| Session sheet (Mac), hand-over file (CLI) | asks; sends `reviews` |
| Target panel's sheet (Mac): `goal set`, `settings set --if-unset`, `arm --target` | asks; the choices go into the same `settings set` as the merge choice; `arm --target` itself checks that all three are stored |
| Tray, `arm --all-running` | those sessions are left out and counted, as sessions without a goal are; the tray line says why |
| iPhone hand-over | asks; a phone that sends none gets `conflict`, `result.code` = `reviews_unset` or `reviews_changed` |
| Orchestrator (#2731) | refused with the same error; it tells the owner to choose and never chooses for them |

Not a new arming, so no check: Undo of a Take back, and saving a goal on a session that is already armed (C7).

## 3. Watchman leaves the owner's reviews alone

In `decideReviewDoc` (`internal/watchmanact/twin_review.go`), after the wait for a running reviewer or author loop and
before the findings and the model call, the twin reads the setting for the ask's type: the stored `doc_type`, or
`specreview.ClassifyDoc` for an old row without one. `design`, `spec` and `plan` map to the three keys; `other` has none.

- **Me:** the item is parked with the reason "the owner approves specs on this project" (designs, plans). There is no model
  call. The ask stays in the owner's asks, and the session gets today's line "Watchman: the review of ask #N waits for the owner (…)".
- **Watchman:** as today.

**While Watchman still learns on the project** the twin leaves every review queued. A review that is the owner's needs no
learning, so it must not wait there: the lease filter in `Twin.RunOnce` also takes a `review_doc` item whose setting says Me, and it is
parked as above, without a model call. If the setting or the ask cannot be read, the item stays queued as today. If the owner switches
to Watchman between the lease and the decision, `decideReviewDoc` puts the item back to the queue (`DeferWatchmanItem`, the attempt is
returned) while the project is learning: Watchman never decides during learning.

The setting is read again inside the transaction that stores the answer. If the owner switched to Me during the model call, the
answer is rolled back and the item is parked as above. So after the switch is saved, no later answer from Watchman lands.

A change counts for reviews not answered yet. An answer already given stays. An item already parked is not taken back by Watchman
when the owner switches to Watchman: that review is the owner's, the next one is Watchman's (C11).

## 4. `doc_type: design`

- `asks.Validate` accepts `design` for a review; the error becomes "must be design, spec, plan or other". `specreview.DocType` gains `Design`.
- A design review is a Markdown file that links the mockup (`doc_path` takes text files only).
- The independent reviewer and its author loop stay for specs and plans only; a design goes straight to the owner or to Watchman.
- **The gate (C12).** Today `planAfterSpec` refuses a plan only while the same session has an open spec review, so any answer lets the plan through, also "changes". It becomes `docAfterEarlier`, for every workbench session:
  - *What holds.* A design holds the spec and the plan, a spec holds the plan. A document holds while its newest review that is not withdrawn is open, or was answered with the verdict `changes` (by the owner or by Watchman). Reviews are of one document when they have the same `doc_path` or are linked by `previous_ask_id`. An approval, with comments or without, lets the next one through.
  - *Dismiss.* The owner's Dismiss has no verdict and lets the next document through, also when the round before it was sent back. Today's answer to a dismissed ask tells the agent not to ask again, not to wait, and to go on with the default it would recommend; a gate that held here would leave the session with no way on. So after dismissing a design the owner may see its spec approved by Watchman, if the spec is Watchman's. Whoever wants the design redone presses Request changes, which holds.
  - *Messages.* Open spec: today's text, word for word. Open design: "doc_type: the design in ask #N is not answered yet — file the spec for review after it is approved". Sent back: "doc_type: the design in ask #N was sent back — file its next round, and the spec after that is approved". "design", "spec" and "plan" change with the types.
  - *An earlier document filed later.* A design is refused while the session has an open spec or plan review, a spec while it has an open plan review: "doc_type: the spec in ask #N is still in review — withdraw it, file the design, and file the spec again after the design is approved". So no later document can be approved while an earlier one waits. After the later one is answered, the earlier one can be filed, and holds whatever comes next.
  - *What holds nothing.* A withdrawn review (a sent-back round before it still holds), another session's reviews, and a document filed as `other`, which also passes the gate. A document that was sent back and then dropped is closed by one more round that says so.
  - *Where.* The check runs before the ask is recorded, as today, and again in the transaction that inserts it, so two filings at once cannot both pass.
- The tool schema and both agent skills name the type and say when to use it: a mockup or a layout to approve before the spec. They also state the order of the gate. This is a new version of each skill, with the old texts kept in `testdata` as before.
- An agent that still files a mockup as `other` gets today's behaviour (C5).

`owner_asks.doc_type` has no CHECK, so there is no table rebuild; the comment in `schema.sql` is updated.

## 5. Screens

Copy and layout follow the mockups.

- **First hand-over sheet (Mac, iPhone):** the block "Who approves on this project" with the rows Design (mockups and layouts), Spec (what gets built) and Plan (how it is split into tasks), each Me | Watchman, above the merging row, with the hint from §1. Shown while any of the three is not stored, and only with the rows that are not; the merging row keeps its own rule.
- **Later hand-overs:** one line, e.g. "Approvals on this project: design and spec are yours; Watchman approves plans." and "Project settings ›".
- **Settings could not be read:** the block shows "Could not read who approves on this project: …" with Retry, and Hand over stays disabled. It never shows guessed values. Set elsewhere meanwhile: the sheet's error line with Reload, which reads the settings again and keeps the typed goal.
- **Setup card (Mac, iPhone):** "Who approves before work goes on?", caption "Yours wait in your asks. Watchman answers the rest." Save stores the three, the merge choice and the goal in one call. The card appears by today's rule (no merge choice yet), so a project that has one is not nagged; its next hand-over asks.
- **Project setup → Watchman:** the row "Who approves", caption "Yours wait in your asks. A change counts from the next review; one already waiting for you stays yours." Each control saves its own key at once.
- **Design review ask:** its card and its document view are today's, as for an `other` document (the card shows no document type). Nothing new is drawn.
- **Target panel's sheet:** the same sheet and the same block (mockup §6).
- **Tray:** the sheet that Hand all running sessions to Watchman opens gets the line "1 running session is on a project where you have not chosen who approves, so it is left out. Hand it over from the session itself." (plural: "N running sessions are on projects …, so they are left out. Hand each over from the session itself."), under today's line for sessions without a goal. If nothing is left to hand over, the lines stand alone and there is no Hand over button. A session that lacks both is counted once, as without a goal.

The phone's `watchman_session` record gets `reviews {design, spec, plan}`, each `{value, source, pre_fill}`, and `reviews_hint`, beside `merging`.
Writes from the phone need the `permissions` grant, as hand-over and `settings_set` do today.

**What #2731 builds** (its spec gets these lines and tests; #2732 gives it the keys in Task 12):

| Part | Rule | Test in #2731 |
|---|---|---|
| Chat tool `set_watchman_setting` | takes the three keys from `watchman.ProjectSettingKeys`; toward Me applies at once with undo; toward Watchman, or the first Watchman on a project without a choice, waits for Confirm | `TestOrchestratorTools_ReviewKeys` |
| Chat `hand_over`, `start_project_session` | refused while one of the three is not stored, before anything starts; the chat tells the owner to choose: on the setup card while who merges is not chosen either, else in Project setup. The check in §2 stays behind it for a race | `TestOrchestratorHandOver_AsksWhoApprovesFirst` |
| Project setup page on the phone | holds #2730's `WatchmanSettingsView`, where who merges can be changed. The three rows in that view and on the setup card, their writes and their tests are Task 14 here, not #2731 | Kit test of the page |
| The phone's project setup record | `orchestrator_setup-<workbench id>`, block `watchman`: `settings.review_design`, `settings.review_spec`, `settings.review_plan`, each `{value, source}` beside `auto_merge`, and `review_pre_fill {design, spec, plan, hint}`, as in `settings get --json` | `TestProjectSetupSlice_Reviews` |

## 6. Writers, races and failures

| Writer of the three keys | Rule |
|---|---|
| Project setup, setup card, CLI `settings set` | the last save wins, per key; a screen sends only the rows it shows as its own |
| Hand-over (Mac, CLI, iPhone) | never overwrites a stored value; a difference refuses the hand-over (§2) |
| `settings set --if-unset` (target panel) | never overwrites; the reply names the keys it did not write, and the sheet then stops with "Who approves was set elsewhere. Check it, then hand over again." |
| Project chat (#2731) | a save like Project setup; its undo writes only if the value is still the one it set (`SetWatchmanProjectSettingIf`) |
| Workbench merge | both projects stored the key: the stricter value stays (`stricterWatchmanSettings`, by rank). Only the merged-in one stored it: `me` moves over, `watchman` does not, so the owner is asked at the next hand-over instead of getting a choice made for another project. `auto_merge` keeps its rule |

No workbench session's tool may write them (#2730 §6).

| Failure | Result |
|---|---|
| The app or the phone closes with the sheet open | nothing is stored |
| The hand-over fails or the process dies mid-write | one transaction: neither the choices nor the arming are stored |
| Target panel: choices stored, then `arm --target` fails | the choices stay, nothing is armed; Retry does only what is missing |
| A design is filed and the session dies before its answer | the open ask still holds only that session; another session can file its own spec |
| The design is answered just after the gate refused the spec | the agent files the spec again after the answer line |
| One session files a design and a spec at the same moment | the gate's second check, in the insert's transaction: the first one in wins, the other is refused |
| The session dies after its design was sent back | the new session is not held, as with an open design |
| Twin cannot read the settings | the item is retried; after the last attempt it is parked for the owner. The model is never asked |
| Daemon stops during the model call | nothing is stored; the item is leased again after the restart and reads the setting anew |
| Daemon stops after the park is stored, before the session is told | the ask waits for the owner; the line may be missing, as for any park today |

## 7. Guard tests and existing tests touched

| Test | Falls? | Fix |
|---|---|---|
| `cmd/watchman_settings_test.go` (:50-67, exact JSON of `settings get`) | yes | add the new keys; the old ones stay as they are |
| `cmd/watchman_goal_test.go`, `cmd/watchman_arming_test.go`, `internal/watchmangoal/handover_test.go`, hub hand-over tests: every new arming | yes, refused without the choices | the fixtures store the three or send `reviews`; the refusal has its own tests |
| `TestMCP_NoWatchmanSettingsWrite` (cmd/mcp_test.go:676) | its file list yes, if the new writer gets its own file; it stays in `watchman_project_settings.go`, so no | strengthened: `StoreWatchmanReviews` joins the writers' pattern, `review_(design\|spec\|plan)` the tools' pattern |
| `TestWATCHMAN04_*` | no: the setting only takes reviews away from Watchman | — |
| `internal/devpack/workbench_flow_skill_test.go:113` (literal `doc_type: spec \| plan \| other`) and the version markers in `workbench_test.go` | yes | the new literal and the new versions |
| `internal/tools/workbench_asks*_test.go`, `internal/asks`: the doc_type error text | yes where pinned | the new text |
| Tower goldens, `make gen-interface-check` | yes | regenerated |
| `internal/workbenchfolders/merge_test.go`, `internal/watchman/projectsettings_test.go` | no: they cover `auto_merge`, whose rule stays | cases for the new keys added |
| `internal/tools/workbench_spec_review_loop_test.go:369` (a plan waits for its spec) | no: the message for an open spec stays word for word, and its answer `{}` has no verdict, so it holds nothing | unchanged; the new cases go into `TestAskOwner_DocAfterEarlier` |
| The twin's learning tests in `internal/watchmanact` (items wait queued while learning) | no: their projects store no Me | the new test beside them |
| `SpecReviewViewTests` :350 | no: the reviewer view stays for spec and plan | a `design` case added |
| `WatchmanProjectSetupModelTests`, Kit `WatchmanSettingsModelTests` | yes where they pin the save call | the new `settings` map |

New inventory entry (approved with this spec): **WATCHMAN-09** — Watchman never answers a design, spec or plan review the project
leaves to the owner, whatever the goal, an instruction or a learned rule says; and no new hand-over goes through before the owner
chose. No existing contract is changed.

## 8. Tests (each promise → a test and a task)

| Promise | Test | Task |
|---|---|---|
| Missing row = Watchman, unlisted value = Me | `TestWatchmanReviews_DefaultAndUnlisted` | 12 |
| Pre-fill: own, armed, last saved per key, Me on the first project; its hint | `TestWatchmanReviews_PreFill` | 12 |
| Several keys and the goal: all or nothing | `TestSaveProjectSetup_SeveralKeysAtomic`, `TestSettingsSet_RefusesKeyTwice` | 12 |
| `--if-unset` per key, names what it did not write | `TestWatchmanSettingsSet_IfUnsetPerKey` | 12 |
| No new arming without the three, on every path | `TestWATCHMAN09_NoHandOverBeforeTheOwnerChose` (session, target, all-running, phone, orchestrator origin) | 12 |
| Set elsewhere meanwhile: refused, nothing written | `TestHandOver_ReviewsChanged` | 12 |
| A failure after the choices are written rolls them back | `TestHandOver_ReviewsAtomicOnFailure` | 12 |
| Undo and a goal for an armed session need no choice | `TestUndoTakeBack_WithoutReviews`, `TestHandOver_ArmedSessionWithoutReviews` | 12 |
| Me: parked, no model call, the ask stays open, the session is told; also against an instruction that says "approve specs" | `TestWATCHMAN09_OwnersReviewIsParked` (design, spec, plan) | 12 |
| `other` and an unset legacy project: Watchman decides | `TestReviewDoc_OtherAndUnsetAreWatchmans` | 12 |
| Switched to Me during the model call | `TestWATCHMAN09_SwitchDuringTheDecision` | 12 |
| Waits for the author loop before parking | `TestReviewDoc_OwnersReviewWaitsForTheLoop` | 12 |
| Failed settings read: retried, then parked, no model call | `TestReviewDoc_SettingsUnread` | 12 |
| A restart during the decision reads the setting anew | `TestReviewDoc_LeasedAgainReadsTheSetting` | 12 |
| Still learning: the owner's review is parked and the session told; Watchman's stays queued; unreadable stays queued; switched after the lease goes back to the queue | `TestReviewDoc_OwnersReviewWhileLearning` (four cases) | 12 |
| Merge of workbenches: the stricter stays; a lone `watchman` is not carried over, a lone `me` is | `TestMerge_StricterReviews`, `TestMerge_LoneWatchmanReviewIsDropped` | 12 |
| `design` accepted, gets no reviewer | `TestAsk_DesignReview`, `TestAskOwner_DesignHasNoReviewer` | 12 |
| The gate: spec after design, plan after design and spec; open and sent back hold, approved (also with comments), dismissed (also after a sent-back round), withdrawn and another session do not; a withdrawn round after a sent-back one still holds; same path without `previous_ask_id` is the same document; a session not handed to Watchman is held too | `TestAskOwner_DocAfterEarlier` | 12 |
| An earlier document is refused beside an open later one, and passes once that is withdrawn or answered | `TestAskOwner_EarlierDocBesideLater` | 12 |
| Two filings at once: one passes | `TestFileAsk_GateInTransaction` | 12 |
| Switching to Watchman leaves a parked review with the owner | `TestReviewDoc_ParkedStaysTheOwners` | 12 |
| Phone record and refusal codes | `TestWatchmanSessionSlice_Reviews`, `TestHubWatchmanHandOver_Reviews` | 12 |
| Mac sheet: asks only the unset rows, one line later, unreadable settings block Hand over, set elsewhere | `WatchmanArmSheetTests.testReviewRows…` (one test each) | 13 |
| Target panel retry does only what is missing; tray leaves out and says why | `WatchmanArmSheetTests.testTargetRetryAfterReviews`, `testTrayLeavesOutUnchosenProjects` | 13 |
| Setup card saves all in one call; Project setup saves one key | `WatchmanProjectSetupModelTests.testCardSavesReviews`, `testRowSavesOneKey` | 13 |
| The read-only sentence for all eight combinations | `WatchmanSetupCopyTests.testApprovalsLine` | 13 |
| Phone: the setup record with the three settings decodes; one without them (a hub that does not send them yet) decodes too, and then the rows are not shown and nothing is saved for them | Kit `WatchmanSetupTests` | 14 |
| Phone: the same rows, line and refusals | Kit `WatchmanSettingsModelTests`, `WatchmanSessionViewModelTests` | 14 |
| The look | `make desktop-shots` and the phone's shots against the mockups | 13, 14 |

## Tasks (outline)

12. Go: the settings, the save, the hand-over check, the twin, `doc_type: design` with the skills, the phone record and codes, WATCHMAN-09. Depends on Tasks 3, 5, 7 and 9 of the Watchman mode plan (all touch the same files).
13. Mac: the sheet, the setup card, Project setup, the target panel, the tray; the guide page. Depends on 7 and 12.
14. iPhone: the hand-over sheet, the setup card and the rows in Project setup. Depends on 10 and 12; the card and the rows also on #2731's Project setup page and its record, without which they have nothing to show. `WatchmanSetup.decode` gets the new fields as optional ones.

The feature note (`docs/features/watchman.md`) is updated in Task 11, which stays last. Task 12 updates the plan-order
paragraph of `docs/features/spec-review.md` with the gate. The umbrella goes into main only with
Tasks 12, 13 and 14 and with #2731's four parts (§5) in it: after Task 12 alone the Mac and the phone could not hand over a new project,
and without #2731 there is no project chat to change the choice in (C4).
