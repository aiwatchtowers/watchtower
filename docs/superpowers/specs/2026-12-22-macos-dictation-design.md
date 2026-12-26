# macOS dictation in every text field — design

**Target:** #3483 · **Date:** 2026-12-22 · **Status:** approved (ask #2968), changed after it as listed below
**Design:** [docs/design/mockups/mac-dictation/design.md](../../design/mockups/mac-dictation/design.md) (approved in
ask #2944, the added screens in ask #2955)

## Problem

The app has its own dictation: it records the microphone, transcribes with its own engine and cleans the text with AI.
The owner finds it bad and finds macOS dictation good. But macOS dictation has no visible control, and many people
never set it up. The app must drop its own dictation and offer macOS dictation with one easy click in every text field.

## Decisions

- D1 — The app's own dictation is removed; only macOS dictation remains. Source: conversation.
- D2 — The control is in every text field the app has. Source: conversation; ask #2944.
- D3 — One app-wide mic follows the focused field, in its lower right corner. No mic per field, no menu-only control.
  Source: ask #2944.
- D4 — Password and token fields never get the mic. Source: ask #2944. This spec's reading: every `SecureField`. A
  field that shows its text in clear (for example a calendar's secret feed URL) is an ordinary field.
- D5 — The chat's mic button goes; the chat field gets the same control. Source: ask #2944.
- D6 — Quick Capture stays as a plain text field that opens with macOS dictation on; the text is saved as spoken and
  its first line is the title. Source: ask #2944. With dictation off it opens for typing only. Source: ask #2965.
- D7 — AI cleanup (`dictate clean`, prompt `dictation.clean`) is removed. Source: ask #2944.
- D8 — Meeting recording and transcription do not change for the user. Source: ask #2944.

- D9 — The added screens: the "Turn on Dictation" popover, the mic outside a full field, the strip under the two web
  editors (if dictation types there), empty meeting notes as a text field, the question before Generate replaces notes,
  and a second click that does not stop dictation. Source: ask #2955. It settles P1, P2 and P7 and the look of P6; they
  stay below for their reasons.

Proposals of this spec, open for the owner in this review (P3, P4, P5, P8 and the HTML artifacts part of P6):

- P1 — A click only starts dictation; a second click does not stop it. **This differs from the approved mockup**, where
  the second click stopped it and a "macOS is listening" bubble showed. Reason: the app has no public way to know
  whether dictation runs, so a toggle would be wrong as soon as macOS stops by itself. macOS draws its own indicator;
  dictation ends when the field loses focus, or by the system's own means.
- P2 — When dictation is off, macOS itself offers to turn it on (probe T0), so the first click just calls macOS. The
  approved "Turn on Dictation" popover (D9) stays as the way out when macOS shows nothing: see S2. The right click
  "Open Dictation Settings…" is only an extra.
- P3 — The Settings → Features toggle "Keep ML engines in memory" is removed. It writes two settings: the engine
  lifetime of the app's own dictation, which goes, and "preload before meetings", which stays and has its own toggle in
  Settings → Meetings. A value the user already chose for meetings is kept.
- P4 — Learn's `dictation.used` is set when macOS accepted a start and the text of that field grew before it lost
  focus (Quick Capture: before Save). Only the length is compared. Opening Quick Capture alone does not count. Typing
  after a start does count: the app cannot tell typed text from dictated text.
- P5 — A model downloaded only for the old dictation stays on disk, because the meeting recorder may use the same
  file. The guide page says so and names the folder.
- P6 — The app's own web editors (the code editor and the automation recipe editor) get the mic too: probe T0 showed
  that macOS dictation types into them. HTML artifacts and previews do not. The app does put two scripts of its
  own into those pages, but the pages have no message channel to the app, on purpose: their content is untrusted. A mic
  there would need such a channel. The terminal was named as not covered in the approved design (ask #2944).

- P7 — Generate asks "Replace your notes?" when the notes have text. Today it writes over them without a question; that
  matters more now that notes start by hand.
- P8 — Quick Capture also opens for typing only when the app cannot read whether dictation is on. The owner decided the
  "off" case (ask #2965); this extends it to a missing preference. The cost is one click on the mic there. See S3.

## Changes after the approval

From the independent review of the plan (ask #2969). They win over the older text below, and the owner sees them with
the plan. All are this spec's proposals:

- C1 — The recovery phrase field never gets the mic (D4 in its intent: it is a secret in a plain field). The field is
  marked as excluded; the target rule refuses it.
- C2 — In a field that is partly scrolled away the mic stands in the corner of the visible part. It hides only when
  the whole field is out of view.
- C3 — When a full field has no room to the right or above, the mic stands below its right corner; with no room there
  either, it hides until the text is clear of it. The alternative is a mic on top of the text, which S2 forbids.
- C4 — In a one-line field lower than the mic, the mic shrinks (16 to 26 pt) and is centred.
- C5 — Quick Capture's button is "Discard", as in the approved mockup. Esc closes only an empty window: people press Esc
  to end macOS dictation, and it must not drop their text. The window's close button drops the text without a question, as today.
- C6 — The microphone permission text no longer mentions dictation. It promised local transcription, which is not true
  for macOS dictation, and the app no longer records for it.
- C7 — A `dictation.clean` prompt row stays in an installed database, with the owner's edits, but the prompt list does
  not show it: nothing uses it.
- C8 — Pages in the built-in browser get no mic, for the reason of P6: their content is untrusted.
- C9 — The notes editor is unlocked again when Generate is refused before a run starts.

**Dictation can be stopped (2026-12-24, targets #3570 and #3571).** P1 and the matching part of D9 no longer hold: a
click on the mic while macOS listens stops it, and so does taking the text (Send, Save, Return). A probe on macOS 27
found what P1 lacked:

- `stopDictation:` runs the same code as `startDictation:`. The private `-[NSTextInputContext _stopDictation:]` does
  stop it: twice of two, macOS stopped listening at once, the field kept the focus, and a start 0.3 s later worked.
  Sent with no dictation running it did nothing.
- AppKit posts undeclared "dictation did start" and "did end" notifications inside the app, so it can tell whether
  dictation runs.
- Nobody spoke during the probe, so what happens to a phrase spoken at the stop is not checked.

## What was checked

A throwaway AppKit/SwiftUI app on macOS 27, with dictation on, and the system log of the same seconds:

| Question | Result |
|---|---|
| Does `NSApp.sendAction("startDictation:", to: nil, from: nil)` start dictation? | Yes: the call returns true and macOS logs a started dictation, in a SwiftUI `TextField`. Sent from code, not from a real mouse click |
| What does a second call do? | It does not stop dictation; macOS logs "Skip start dictation due to ongoing request" |
| What does losing focus do? | macOS ends the dictation |
| Can focus be observed? | Yes: KVO on `NSWindow.firstResponder` reports an editable `NSTextView` for `TextField` (the field editor) and `TextEditor`, and `NSSecureTextView` for `SecureField` |
| Can the app tell that dictation runs? | No public API. CoreAudio's "device is running" stayed 0 during dictation |

Probe T0, run with the owner's consent (ask #2951), same Mac. The phrase was spoken by the Mac's own voice through its
speakers, and the probe logged only the length of the text:

| Question | Result |
|---|---|
| Does the text arrive after a click on the mic? | Yes, in a field inside a transient popover: 2 characters that match a part of the test phrase (a digit). The plain field got 4 characters in one run and nothing in three others, with the start accepted each time. Synthetic speech over speakers is a weak source, so T8 repeats this with a real voice |
| Does a click on a subview mic close a transient popover? | No, and the field keeps the keyboard. A semitransient one was not tried |
| Does dictation type into web views? | Yes, into a `<textarea>` and into Monaco (18 and 30 characters). It was not the test phrase, so this proves the text path, not the recognition quality |
| When does it fail there? | When the start came right after a focus set by script, macOS logged "Dictation did not start" although the call returned true. With a click in the editor and 2 s before the start it worked |
| How fast does text arrive? | Up to about 9 s after the speech began |
| What does the preference `Dictation Enabled` (domain `com.apple.assistant.support`) read? | 1 with dictation on, 0 with it off. The app is not sandboxed, so it can read it. It is undocumented |
| What happens on a click with dictation off? | The call returns true and macOS opens its own window (owner "Dictation"). The app stops being active. After it, the preference read 1 again |
| Does `stopDictation:` stop it? | No sign of it: the call returns true, macOS logs a skipped start, and text keeps arriving |

Not checked: macOS 14 to 26, unless such a Mac is at hand; what the preference reads on a Mac where dictation was
never turned on; whether macOS shows its window again after a refusal; whether
words not yet typed are lost when the field loses focus (macOS logs "cancelled", so the design assumes they are).

`startDictation:` is the action of the system's own Edit → Start Dictation item, but AppKit's headers do not declare
it. So the app asks `responds(to:)` first (F1).

## Design

### S1 — `DictationMicController` (new, `Sources/Services/MacDictation/`)

- One `@MainActor` object, started by `AppState`. It observes the key window (`didBecomeKey`, `didResignKey`,
  `willClose`) and, by KVO, that window's `firstResponder`. Main windows, sheets, popovers, panels and Settings are
  all covered, because each becomes key when the user types in it.
- **Target rule** (`DictationTarget.resolve(responder)`, a pure function): the responder is an `NSTextView`,
  `isEditable`, and neither it nor any superview is `NSSecureTextField` or a secure field editor. For a field editor
  the anchor is the enclosing `NSTextField`; for a text view it is its enclosing scroll view, else the view itself.
  The rule runs one main-loop turn after the change: a field editor has no superview yet at the KVO call.
- `MacDictation.start()` sends `startDictation:` and returns whether it was accepted. Its sender is injected, so no
  test turns the microphone on.

### S2 — The mic view

- A borderless, non-activating child panel of the field's window with `canBecomeKey == false`, so the click never takes
  the keyboard from the field. `OpenQuicklyPanel` is the precedent for a child panel. One panel is reused.
- Position: the anchor's lower right corner, inside. For an `NSSearchField` it stands left of the clear button. If the
  anchor is narrower than 80 pt it stands outside.
- **It never covers text.** The fields the app draws itself (`ChatComposerField`, `CommentTextEditor`) reserve room on
  the right, as in the mockup. In every other field, when text or the caret reaches the mic's rectangle, the mic moves
  just outside the field: to the right, or above the right corner when the window has no room there. It returns inside
  when the text is clear of it by one mic width, so it does not jump on each letter. Outside, it can overlap a
  neighbouring control while the field is full and focused.
- It follows the frame of the anchor and its ancestors, clip view scrolling and window resize. It hides when the anchor
  is scrolled out of its clip view, hidden, or out of its window.
- Look: DesignKit tokens, as in the mockup. Accessibility label "Dictate"; tooltip "Dictate with macOS".
- **Dictation is off.** Each click sends the start. macOS then shows its own window that offers to turn dictation on.
  The app shows its "Turn on Dictation" popover, with a button that opens the Keyboard pane of System Settings, only
  when all of this holds:
  1. the user clicks the mic again in the same field and its text has not grown since the previous click;
  2. the app stayed active between the two clicks. If macOS showed its window, the app did not, and the count starts
     again;
  3. the preference `Dictation Enabled`, read at this click and never cached, does not read 1. A missing value counts
     as unknown and lets the popover show.

  With the value 1 a second click is most likely impatience, because text can take several seconds to arrive.
- Right click: "Open Dictation Settings…" opens the same pane.
- **Popovers.** In a popover the mic is always a view above the popover's content view, inside the popover's window, not a
  panel: a click outside a transient popover closes it, and a panel would count as outside. It is not a subview of the
  content view, because SwiftUI does not support foreign views in its own.

### S2a — Web editors (P6)

- The two editor pages are the app's own. A small script reports to the app when an editable element gains or loses
  focus; a read-only code view reports nothing. The controller shows the mic while that web
  view has the keyboard and its last report is "editable". A page reload or a crashed web process clears it.
- **It never covers code.** An editable editor has a native strip, 30 pt high, under the web view, and the mic stands
  there. The strip is there as long as the editor is editable, so nothing jumps on focus. A read-only view has none.
- Learn (P4) compares the length of the editor's buffer (`CodeFileBuffer`, `RecipeBufferModel`), which already receives
  each edit from the page. The script does not report text.
- A start sent right after a scripted focus can be refused without an error (T0). The mic only starts on the user's
  click, never on focus, and another click tries again.

### S2b — Meeting notes

- Today an empty Notes tab has no text field: Edit appears only when text exists, and dictation is the only way to start
  notes by hand. With dictation gone the tab opens as an editor while the notes are empty, for private recordings too.
- It does not leave editing when the first letter is typed. When Generate fills empty notes, the tab switches to the
  rendered view, as today. The editor stays locked while notes are generated.
- **Generate and hand-written notes (P7).** `watchtower` writes the result over `notes_md` whatever it holds, and the
  tab adopts it. So with text in the draft, Generate first asks "Replace your notes?" with Replace and Cancel. Cancel
  starts nothing. Replace saves a pending edit first, then generates; if generation fails, the notes stay.

### S3 — Quick Capture

- States shrink to editing, saving, saved. The window has a `TextEditor`, Save and Discard (C5). ⌃⌥D and the tray's
  "New Voice Idea" open it as today.
- On open it takes focus. When its window is key and its editor is the first responder, `MacDictation.start()` runs
  once per opening, only if the preference `Dictation Enabled` reads 1 at that moment.
- **The preference reads 0 or is missing.** Nothing starts by itself: macOS could open its own window and take the
  focus each time, even from a user who only wants to type. The window opens as a plain text field with the mic in it,
  and a click on the mic goes by S2, so macOS offers to turn dictation on. Missing is treated as off here because a Mac
  where dictation was never set up may have no value (not checked: the probe saw 0 only after a manual switch-off).
  The cost: if a macOS version drops or renames the preference, Quick Capture needs one click on the mic to start.
- Save takes the text in the press, text still being composed included, and then resigns the first responder, which ends
  dictation. What the window shows at Save is what is saved. Words macOS has not typed yet are lost; the window does not
  wait for them, because the app cannot know that any are coming. When a save fails after its window was closed, the
  next opening shows its text and the error and does not start dictation by itself; in a window that is open again, that
  text goes above what is already there. A window that is saving or shows a saved idea makes it wait: it appears when
  that save fails, or at the next opening. The app owns the window's model for that, not the window's content.
  Title: the first non-empty line, cut to 80 characters. Body: the whole text.
- The write stays `ideas.create` with today's request key, so a repeated Save after a lost answer makes one idea.

### S4 — Chat composer

- `ChatComposerServices.dictation` and `MacDictatedField` go. `dictationTargetID` also serves as the fallback key of a
  field's chips, so it is folded into `chipsKey`: every host passes the same string it passes today as `chipsKey`.
  Where both are passed, `chipsKey` wins, as now.
- The iPhone offers no dictation hook today, so nothing changes there.

### S5 — Removal

- Desktop: `DictationCenter`, `DictationButton`, `DictationHighlight`, `DictationCleanService`, `DictationEngineChoice`,
  `DictationSession`, `AppleDictationSession`, `MicRecorder`, their tests, the environment key and every
  `.environment(\.dictationCenter, …)`, the Dictation model picker, the ML residency toggle (P3).
- Recorder seam: `captureWillStart`, `dictationEngineResident`, `dictationEngineDidRelease` and the live pass's parking
  for dictation. The live pass then depends only on the recorder's own engine jobs.
- Kept, used by meetings: `SpeechGate`, `MicLevelBars`, `AppleProvider`, the model provisioner without its dictation
  purpose. The microphone permission itself stays; for its text see C6.
- Kept for old data: "Dictation clean-up" in `LLMPurposeNames` (past ledger rows) and the `dictation-<UUID>.txt` rule
  in `StaleTempSweep`.
- Go: `cmd/dictate.go`, prompt `dictation.clean` and its instructions, its line in `internal/digest/models.go`.
- The list of AI commands is a pair, `internal/aiconsent/testdata/model_commands.json` and `ModelCommands.swift`:
  `dictate clean` leaves both in one commit.
- No migration. Old `UserDefaults` keys stay unread. For downloaded models see P5.

### S6 — Documents

- Guide: `voice-dictation.md` is rewritten (how to use the mic, how to turn dictation on, no "runs on your Mac"). Its
  Learn blocks `dictation-raw` and `dictation-engine` go; `dictation-mic` and the Quick Capture block are updated. The
  other guide pages that mention dictation are corrected, and so is the Welcome Tour text in `where.json` ("Speech
  never leaves": true for meetings only).
- Feature notes: `voice-dictation.md`, its README summary, and the mentions in the meeting, chat and Learn notes.

## Failure modes

| # | Failure | Behaviour | Test |
|---|---|---|---|
| F1 | A macOS version does not answer `startDictation:` | No mic appears; Quick Capture opens as a plain text field | T1, T3 |
| F2 | Dictation is off | As S2 "Dictation is off": macOS offers to turn it on; if it shows nothing, a repeat click shows our popover. Quick Capture does not start by itself and opens for typing. The text stays | T2, T3, T8 |
| F3 | The field or window goes away, or focus moves, while dictating | macOS ends dictation; the mic hides or moves; no reference to the old window stays | T1, T2 |
| F4 | The app quits or restarts while dictating | macOS ends dictation. Text in a saved draft survives as typed text does. An unsaved Quick Capture is lost, as today. The controller has no stored state to restore | T1 |
| F5 | Quick Capture's Save fails or the daemon is down | The error shows, the text stays, Save works again and makes one idea | T3 |
| F6 | Quick Capture is closed before its editor has focus | The pending start is dropped; nothing is dictated into another window | T3 |
| F7 | A meeting recording starts or runs during dictation | Both go on; macOS shares the microphone. Dictated words are also in the recording | T4 (the recorder no longer waits for dictation) |
| F8 | A web editor page reloads or its process dies | The mic hides until the page reports an editable focus again | T7 |
| F9 | Notes are being generated while the empty Notes tab is open | The editor is locked, so there is no mic. The run started from an empty draft, so there is nothing to lose | T4 |
| F10 | Generate is pressed when notes have text | It asks first; Cancel changes nothing. A failed run, or an app that quits during it, leaves either the old notes or the full result, never a part: the command writes once, at the end | T4 |
| F11 | macOS accepts the start but does not dictate | The app cannot see it. The field stays usable; another click tries again | T2, T8 |
| F12 | Save in Quick Capture comes before macOS typed the last words | What the window shows is saved; the rest is lost | T3 |

## Writers of the same data and races

- **Field text:** the user's typing, macOS dictation and, in the chat, the draft restore. All go through the text view.
  The app itself writes no dictated text any more, so its old "replace the live text" race is gone.
- **`learn.dictationUsed`:** the mic and Quick Capture. Both only set it to true; order does not matter.
- **`notes_md`:** the tab's autosave and Generate. The editor is locked during a run and a pending edit is saved before
  it, so Generate writes last, after the user agreed (P7).
- **New idea:** only `ideas.create`. Two Saves: the second is ignored while one is pending; the same text after a
  failure reuses the request key.
- **Mic panel:** only the controller. A resolve scheduled for an older focus is dropped if focus changed since.

## Guard tests touched

| Test | Breaks? | Fix |
|---|---|---|
| `MacComposerStyleScanTests` | No: `.macComposerStyle()` stays for the look | Its comment drops the mic |
| `ComposerFieldStateTests`, `ChatComposerFieldViewTests`, `ComposerChipHostedTests`, `ChatComposerPhoneTests` | Those that pass `dictationTargetID` do not compile | Pass `chipsKey`; chip assertions stay as they are |
| `MeetingRecorderCenterTests`, two dictation handoff tests | Yes: the seam is gone | Deleted with the seam; the other live-pass tests stay |
| `TranscriptionModelProvisionerTests` (dictation purpose), `TranscriptionSettingsTests` | Yes | Dictation cases go; meeting cases stay |
| `QuickCaptureViewModelTests`, `QuickCaptureTowerTests` | Yes | Rewritten for S3; the one-idea-per-retry assertions stay |
| `cmd/audit_cli_test.go`, `cmd/ai_background_test.go`, `internal/digest/models_test.go`, `internal/prompts/defaults_extra_test.go` | Yes: they list the command and the prompt | Their dictation entries go |
| `ModelCommandsTests` (Swift) and `cmd/ai_background_test.go`, which read `model_commands.json` | Yes, if only one side changes | Both sides change in T5 |
| Learn vocabulary tests (Go and Swift) | No: the signal name stays | — |
| `docs/guide` tests (cards, 8 KB per page) | Only if a removed card is still referenced | Run with the guide change |

`docs/inventory` has no dictation contract; two changelog lines mention it and stay as history.

## Tasks → tests

| Task | Delivers | Tests |
|---|---|---|
| T0 | **Done.** Probe with a throwaway app | Results in "What was checked" |
| T1 | S1: target rule, controller, `MacDictation` | `DictationTargetTests` in real windows: `TextField`, vertical `TextField`, `TextEditor`, `SecureField`, read-only text, search field; window close and focus change; selector missing |
| T2 | S2: the mic panel, P2, P4 | `DictationMicPanelTests`: never key, focus kept after a click, one start per click, inside and outside positions, text never under the mic, hides on scroll-out, field in a popover, no popover on a first click; popover on a repeat click without new text when the preference reads 0 or is missing; none when it reads 1, when the text grew, or when the app was inactive in between; Learn flag only when the text grew |
| T3 | S3: Quick Capture | `QuickCaptureViewModelTests`: one start per opening, a start only when the preference reads 1, none when it reads 0 or is missing (typing, Save and the mic still work), the preference read again at each opening, no start after close, composed text saved, title rule, empty text, failed Save then retry makes one idea |
| T4 | S2b, S4, S5 Desktop removal, P3 | Notes: empty tab is an editor, stays one while typing, private recording, Generate switches to the rendered view, asks when there is text, Cancel starts nothing, a failure keeps the notes; chip tests with `chipsKey`; recorder live-pass tests; a scan test that no source names `DictationCenter` |
| T5 | S5 Go removal and both copies of the command list | The four Go tests above (`cmd/ai_background_test.go` reads `model_commands.json`), `ModelCommandsTests` |
| T6 | S6 documents, P5 | `go test ./docs/guide`, Learn tests |
| T7 | S2a: web editors | Page script tests: editable, read-only, blur, reload; controller shows and hides the mic; strip only when editable; Learn flag from the buffer length |
| T8 | Check of the built app with a real voice before the merge: a chat field, a one-line field, both kinds of popover, Quick Capture, both web editors, a click with dictation off, and Quick Capture opened with dictation off | Manual, result in the PR |

T2 and T3 after T1. T7 after T2. T4 after T2 and T3. T5 after T4, because the app calls the command until then. T6
after T5. T8 last. If T8 shows that a web editor does not take dictated text, T7 is taken out before the merge and the
owner is told.

## Not covered

- The workbench terminal: named in the approved design as needing its own check.
- HTML artifacts and previews: untrusted pages, see P6. Pages in the built-in browser: see C8.
- The iPhone: its keyboard has its own dictation key.
- AI cleanup of dictated text.
