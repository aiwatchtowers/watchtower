# Choose what a phone may do before Link — design

**Target:** #3547 (under #2). **Mockup:** [docs/design/mockups/pairing-sheet-choose-grants/index.html](../../design/mockups/pairing-sheet-choose-grants/index.html) (approved, ask #3008). **Replaces:** decision D5 and §§1–2 of [2026-12-12-pairing-sheet-grants-design.md](2026-12-12-pairing-sheet-grants-design.md) (#2865).

## Problem

The pairing sheet's code step lists what the phone will be able to do, but the list is read-only. The owner reads "Typing: Off", clicks **Link**, and only on the next screen gets the buttons to change it. The choice belongs on the screen where the list is.

Nothing in the hub requires that order. The grants are columns of the linked phone's `devices` row, and `hub allow` needs that row to exist; the link transaction that creates the row can write them too.

## Decisions

- D1. The owner chooses the grants on the code step, before Link. This replaces D5 of #2865 (read-only before Link, ask #2415). — ask #3007
- D2. The mockup is approved as drawn: four switches, a new phone starts with only Chat on, a re-linked phone starts from its saved access, a typing request is marked but its switch stays off, no "Allow…?" dialog per switch, a locked "Linking…" state, and a linked step that only reports the result. — ask #3008

### Author's choices (the owner confirms in this review)

- A1. The switches' starting values come from the hub, on the `sas` line, not from the phone list Settings last read. That list may not be loaded yet, and a re-linked phone would then show a new phone's defaults; now that Link writes what the switches show, that would silently take its saved access away.
- A2. A hub that does not send those values is older than the app and would ignore the owner's choice, so it could link a phone with more access than chosen. The sheet does not link through it: it fails with the existing text "The hub is out of date: restart Watchtower, then link again."
- A3. Link writes all four grants exactly as shown. For a re-linked phone whose saved "Starting sessions" was on while typing was off (allowed today, with no effect), the switch shows off and Link saves off.
- A4. No "Allow X to type?" notification after a Link that carried the owner's choice: the owner has just seen that request and left it off. The Settings row still marks it.
- A5. `watchtower hub pair` in a terminal has no switches and keeps today's behaviour: a new phone gets the defaults, a re-linked one keeps its grants.
- A6. **Two inventory changes, need the owner's approval here.** Only the place of the grant changes; it is still only the owner, only on the Mac, and the phone still only asks. No guard test is weakened.
  - **PROJ-16** says typing is granted "with Allow in Settings → Mobile on the Mac", and its 2026-10-17 amendment names the same place for the start grant. Both gain "or with its switch on the pairing sheet, saved by Link".
  - **PROJ-21** says the owner gives the permission grant "with the phone row's own **Allow…** in Settings → Mobile after the confirmation "Allow "<name>" to approve commands in Claude Code sessions?"". It gains "or with its own switch on the pairing sheet, saved by Link, with no separate confirmation: the switch says what it gives ("Approves commands, one at a time"), starts off for a new phone, and Link is the confirmation". Typing still never implies it, and it never implies typing.
- A7. While the sheet waits for the hub's answer, **Refuse** is replaced by **Done** (also Esc), as on today's waiting step. The mockup shows a disabled Refuse there, which would leave no way to close a sheet whose hub is silent for up to a minute. Done only closes the sheet: an answer the hub already has still takes effect.
- A8. On a re-link, a grant changed elsewhere (`watchtower hub allow` in a terminal) while the code step is open is overwritten by Link without a warning. Settings itself is behind the sheet and cannot be clicked. The owner's last explicit action wins; detecting the change would need a version of the grants in the answer for a case that needs two places used at once.

### Added after the spec's approval (ask #3011); the owner confirms with the plan

- A9. Link with the owner's choice clears the phone's stored permission request. Without that, the first record of a reset phone would take back the grant just given.
- A10. The result box adds a line, not in the approved mockup, that typing and permission prompts also need their own switch on the iPhone. It names only what was allowed.

### Added after the final review (not an owner decision)

- A11. A yes that carries `grants` must name its `request`; without one the hub answers `bad_request` and changes nothing. The hub's fallback, the stream's newest request, could save a choice made for one request on the request that replaced it. A no, and a yes without `grants`, keep the fallback. — final review, session ledger

## What changes

### 1. The `sas` line carries the starting values

`link.PairEvent`, `hub.ControlAnswer` and the CLI's `sas` JSON line gain:

- `grants`: `{"chat":bool,"typing":bool,"start_sessions":bool,"permissions":bool}`;
- `linked_before`: bool.

`Center.decideHello` reads them in the transaction that saves the request:

| | `linked_before` | `grants` |
|---|---|---|
| No `devices` row | false | chat true, the rest false |
| Row exists | true | the stored columns; `start_sessions` = `start_sessions_granted AND typing_allowed` (A3) |

They are fixed at the `sas`, like `moves_to_relay`. An absent `grants` means an older hub. The CLI prints both keys when the hub sent them; `pairStream` compares lines by value, so a pointer field must not make two equal lines differ.

### 2. The answer carries the owner's choice

The stdin line of `hub pair --json --stream` and `ControlRequest` for `confirm` gain an optional `grants` with the same four keys.

- **Absent:** today's behaviour (terminal pairing, `aoh link`, scripts).
- **Present in a yes:** all four keys are required. A line with a missing key is not understood and is a no, as any malformed line is today (`readPairConfirm`).
- **Present in a yes, the hub's side:** `request` is required too. Without it the hub answers `bad_request`, nothing is linked or written, and the request still waits (A11). The CLI fills it from the `sas` line it printed; after a replacement it sends nothing for an answer without one.
- **Present in a no:** ignored.
- **A yes with `grants` to a hub whose `sas` had none:** the CLI ends with `errPairHubTooOld` and sends nothing.
- **`start_sessions` without `typing`:** the hub answers `bad_request` and changes nothing. The sheet cannot send it.

### 3. The hub saves the link and the grants together

`Center.ConfirmRequest` gains the optional grants. Its other callers (`Confirm`, `ConfirmLinked`) pass none. When it links and grants are given, the same transaction, after `linkPending`, sets `chat_allowed`, `typing_allowed`, `start_sessions_granted`, `permissions_allowed` and `decided_at = now`. It also clears `permissions_requested`: the hello carries no permission request, so the stored one belongs to the old link, and a reset phone's first record ("not asked") would otherwise count as a withdrawal and take the grant just given (plan review, ask #3013). The phone therefore never has a published grant record with other values: the `device_grant` slice is published after the commit.

After the commit:

- typing was on and is now off: the device goes to the revoke seam (`c.revoked`), as `Allow` does;
- no typing ask is raised (A4);
- the runtime republishes `grantKinds` past the retry backoff (`publishPastRetry`), as `OpAllow` does for Chat, so a Chat that went off drops its records at once.

Nothing is written on a refusal, on `code_changed`, on an expired or used code, or on a repeat of a confirm that already linked the phone: the first Link's grants stand.

### 4. The sheet

`MobilePairingModel`:

- `.sas` carries the starting grants and `linkedBefore`. The model holds the four chosen values; a `sas` line that asks a new question resets them to that line's values. A reprint of the question on screen keeps them, and a change of the phone's name alone keeps them.
- Typing off turns Starting sessions off, and its switch is disabled ("Needs typing").
- `confirm` sends the chosen values in the answer line and keeps the step on screen, locked: the switches and **Link** are disabled, **Link** reads "Linking…", and **Done** (Esc) stands in place of Refuse and closes the sheet (A7). A second click on Link sends nothing. The step ends on `linked`, `refused`, the end of the stream, or a `sas` with a new question, which unlocks it with that line's values.
- Refuse sends no `grants` and locks the step the same way, Done included, without the "Linking…" label.
- A `sas` without `grants` stops the stream and shows the failure of A2.
- `previewLookup` and `PairingGrantsPreview.make(stored:)` go away, with `MobileSettingsModel.pairingPhoneRow` if nothing else uses it.

Views: `MobilePairingGrantsPreview` becomes the box "What this phone may do" with the mockup's copy. The warning that Link moves this Mac to Relay (`relayMoveWarning`, #2191), which the mockup does not draw, stays where it is, above the code, on a new phone and a re-link, and stays while the step is locked, because it describes what that Link does. The sheet grows with its content, as today; nothing scrolls. The linked step replaces `MobilePhoneGrantsView` with the read-only result: "Allowed" and the list, or "Only viewing the board and sessions", then the alerts, work alerts and in-touch lines, and "Change access in Settings → Mobile.". When typing or permission prompts are allowed, it adds a line that names only what was allowed: "Typing also needs its own switch on the iPhone.", "Permission prompts also need their own switch on the iPhone." or "Typing and permission prompts also need their own switch on the iPhone.". The mockup does not draw this line. It is there because both switches are off on a new phone and the Mac's grant alone does nothing (plan review, ask #3013). The result is drawn from the phone's row as Settings reads it after `linked`, never from what the sheet sent; until that read succeeds it says "Loading…". `MobilePhoneGrantsView` stays for the Settings row.

## Who writes the grants, and who wins

All writes are `BEGIN IMMEDIATE` transactions; the later commit wins.

| Writer | Against Link with grants |
|---|---|
| `Center.Allow` (`hub allow`, Settings row) | Before Link: Link overwrites it with what the sheet shows. After Link: it wins. |
| `hub.AllowOffline` (`hub allow` with no hub running) | Cannot overlap: pairing needs a running hub. |
| Device record (`Center.rewrite`: the phone withdraws its typing or permission request) | Before Link: Link wins, the owner's explicit choice. After Link: it can only revoke, as today. It never grants. A permission request stored by the old link is cleared by Link, so the first record cannot revoke on it. |
| Another request of the same phone | The answer is bound to the request id; the older answer is `code_changed` and writes nothing. |
| `Unlink` | After Link: the row and its grants go. Before Link: the waiting request goes too, for a new phone and for a linked one waiting again, so Link is always `no_request` and creates no phone (H `TestUnlinkWhileARequestWaitsLeavesNothingToLink`). |
| Terminal pairing (no grants) | Writes no grant: defaults or stored values, `decided_at` kept. |

## Failure modes and tests

Go tests are in `internal/hub/link` (L), `internal/hub` (H) and `cmd` (C). Swift tests are in `PairingSheetGrantsTests` (G) and `MobilePairingModelTests` (M). T1–T5 are the tasks below.

| Case | Behaviour | Test | Task |
|---|---|---|---|
| New phone, grants chosen | Linked with exactly those, `decided_at` set | L `TestLinkSavesTheChosenGrants` | T1 |
| Re-link, typing turned off | Typing off, the revoke seam called once | L `TestARelinkCanTakeTypingAway` | T1 |
| Re-link without grants (terminal) | Stored grants and `decided_at` kept | existing L `TestARelinkKeepsGrantsAndRefreshesFacts`, `TestChatGrant_SurvivesRelink` | T1 |
| Writing the grants fails mid-transaction | No phone, no grants, code unused, the request still waits | L `TestAFailedGrantWriteLinksNothing` | T1 |
| The hub fails to save (disk, database) | The hub answers `failed`, the stream ends, and the sheet shows its failed step: "the hub refused the request (failed)", **Try Again** (a new code) and **Done**; no result box, nothing reads as allowed | H `TestAFailedLinkAnswersFailed`, M `testAFailedLinkShowsTheErrorAndNoGrants` | T1, T3 |
| Refuse, replaced request, expired code, or repeated confirm, each with grants | No grant changes | L `TestAnAnswerThatDoesNotLinkGrantsNothing` (table) | T1 |
| `start_sessions` without `typing` | `bad_request`, nothing changes, the request waits | H `TestConfirmRefusesStartWithoutTyping` | T1 |
| A yes with `grants` and no `request`, also after the request was replaced | `bad_request`, nothing changes, the request waits; the yes that names it links with the chosen values | H `TestConfirmWithGrantsNeedsTheRequest` | final review |
| Typing asked for and left off | No typing ask; without grants the ask is still raised | L `TestNoTypingAskAfterTheOwnersChoice` | T1 |
| `Allow` before and after Link | The later commit's value stands | L `TestLinkAndAllowLastWriteWins` | T1 |
| Phone withdraws typing after Link | Revoked, as today | L `TestAPhoneCanStillWithdrawChosenTyping` | T1 |
| Re-link of a reset phone with permission prompts allowed; its first record asks for none | The grant stays | L `TestAStaleRequestDoesNotTakeChosenPermissions` | T1 |
| Starting values: new phone, stored row, start grant without typing | As the table in §1 | L `TestSASEventCarriesStartingGrants` | T1 |
| Chat turned off by a re-link | Chat kinds republished past the backoff | H `TestLinkWithGrantsRepublishesChat` | T1 |
| Hub restarts after `sas`, before Link | The stream ends, the sheet fails, nothing is saved | existing M stream-end test, extended with no box on `failed` | T3 |
| Hub or app closes after Link was sent | Linked with all chosen grants, or not linked: one transaction. Settings reads the truth on its next load | L `TestAFailedGrantWriteLinksNothing`, M `testDismissingWhileLinkingStopsQuietly` | T1, T3 |
| `linked` never arrives | Done and Esc close the sheet at any time (M `testTheLockedStepCanBeClosed`). Left open, the CLI ends after 1 min with `expired_code`, as today; if the hub did link, Settings shows the phone on close | existing C pairing timeout tests, M above | T2, T3 |
| Hub older than the CLI | A yes with grants ends with "the hub is out of date", nothing sent | C `TestHubPairGrantsNeedAHubThatTakesThem` | T2 |
| A `sas` whose `grants` lacks a key (a faulty hub, not only an old one) | The sheet fails with the old-hub text and sends nothing: it never guesses a starting value. The Go hub always writes all four keys | M `testASASWithoutGrantsSaysTheHubIsOld` | T3 |
| `grants` with a missing key | A no | C `TestHubPairPartialGrantsIsANo` | T2 |
| Grants reach the hub unchanged | All four values, each in both states | C `TestHubPairStreamPassesTheChosenGrants` | T2 |
| CLI or hub without `grants` on `sas` | The sheet fails with the A2 text and sends nothing | M `testASASWithoutGrantsSaysTheHubIsOld` | T3 |
| New question while choosing or while locked | Switches reset to the new line's values, unlocked | M `testANewQuestionResetsTheChoice` | T3 |
| Reprint of the question on screen | The choice is kept | M `testAReprintKeepsTheChoice` | T3 |
| Typing turned off with Starting sessions on | Both off; Starting sessions disabled | G `testTypingOffTurnsStartOff` | T3 |
| Double click on Link | One answer, "Linking…" shown | M `testLinkLocksTheStepAndSendsOnce` | T3 |
| Relay-move warning on the code step | Shown above the code with the switches, and while locked | M `testTheRelayWarningStaysWhileLinking`, design shots `mobilePairingSAS-relayWarning*` | T3, T4 |
| Settings has not read the phone, or its read fails | "Loading…", never the sent values | G `testLinkedStepShowsOnlyStoredGrants` | T4 |
| Result with and without grants | "Allowed" and the list, or "Only viewing the board and sessions" | G `testLinkedStepResultCopy` | T4 |

## Guard tests touched

| Test | Fails? | What is done |
|---|---|---|
| `cmd/hub_test.go` lines comparing the `sas` keys and the whole line (`hubKeysOf(sas)`, ~1025, 1077, 1237) | Yes | Add `grants` and `linked_before` to the expected keys |
| `internal/hub/control_test.go` `TestPairSASAnswerCarriesTypingRequested` | No | Extended with the two new keys |
| `cmd/hub_pair_tty*_test.go`, `cmd/aoh_link_test.go` | No | They pass no grants; they must pass unedited |
| `internal/hub/link/center_test.go`, `confirm_linked_test.go`, `twins_test.go`, `relay_test.go` | Compile only, if they call `ConfirmRequest` | Pass no grants; assertions unchanged |
| `cmd/hub_test.go` agent-marker table (`refuseUnderAgent`) | No | `hub pair` and `hub allow` already refuse under the same markers, so grants on the pairing add no way around it |
| `MobilePairingModelTests` | Yes | `sas` fixtures gain `grants`; tests that expect `.waiting` after an answer expect the locked step; the exact answer lines gain `grants` for a yes |
| `testAnEmptyRequestStillAnswersAndAnOldHubFailsWithItsText` | Yes | Its fixture gains `grants`, so it keeps testing the empty `request` |
| `PairingSheetGrantsTests` | Yes | The read-only preview tests and the linked step's Allow…/Revoke tests describe D5 and are replaced by the tests above |
| `MobileSettingsModelTests`, `MobileSettingsChatToggleTests` | One `sas` fixture | The Settings row does not change |
| Design shots (`mobilePairingSAS*`, `mobilePairingLinked*`, `mobilePairingConfirming`) | Fixtures | Fed the new lines; new shots for the locked state and the view-only result |
| `testProj16_*`, `TestProj16_*`, `TestProj21_*` | No | Must pass unedited |

## Tasks

- **T1. Go hub.** §1 (event and `ControlAnswer`), §3 and the hub side of §2. Checks: `go test ./internal/hub/link ./internal/hub/state ./internal/hub`, `make lint-diff`. Depends on: none.
- **T2. CLI.** `sas` keys, `grants` on stdin, the old-hub refusal. Checks: `go test ./cmd -run 'Hub|AOH'`, `make lint-diff`. Depends on: T1.
- **T3. Swift model.** Decoding, choice, answer line, locked state, old-hub failure. Checks: `make test-swift FILTER='MobilePairing|PairingSheetGrants|MobileSettings'`, `make lint-swift`. Depends on: none (the line's shape is fixed in §§1–2).
- **T4. Swift views.** The switches box, the result step, design shots light, dark and narrow, with the Relay warning and the locked state among them. Checks: as T3, plus `make desktop-shots DESKTOP_SHOTS=<dir>` looked at against the mockup. Depends on: T3.
- **T5. Docs.** `docs/guide/reference/settings.md` (the pairing sheet bullet), `docs/guide/features/iphone.md` ("Link a phone" step 4: choose the access, then Link; typing and permission prompts also need their own switch on the iPhone; "Let the phone do more": the grants can be given at linking or later with Allow…), `docs/features/go-hub.md` (`hub pair` row and the replaced-request entry), `docs/features/mobile-companion.md` (#2865 entry), `docs/features/README.md`, a "superseded by" line at D5 of the #2865 spec, and the dated PROJ-16 and PROJ-21 amendments (A6). Checks: `go test ./docs/guide`. Depends on: T1–T4.

The full gate runs once, before the PR into main.

## Out of scope

- Switches in the terminal pairing.
- Showing the phone's own "Start sessions" opt-out or its permission-prompt request before Link: the second comes only with the device record, after Link.
- Any change on the iPhone or to the link wire: the phone reads the same grant record.
- The Settings → Mobile row and its Allow… dialogs.
