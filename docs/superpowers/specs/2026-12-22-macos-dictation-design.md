# macOS dictation in every text field — design

**Target:** #3483 · **Date:** 2026-12-22 · **Status:** draft for review
**Design:** [docs/design/mockups/mac-dictation/design.md](../../design/mockups/mac-dictation/design.md) (approved, ask #2944)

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
  its first line is the title. Source: ask #2944.
- D7 — AI cleanup (`dictate clean`, prompt `dictation.clean`) is removed. Source: ask #2944.
- D8 — Meeting recording and transcription do not change for the user. Source: ask #2944.

Proposals of this spec, open for the owner in this review:

- P1 — A click only starts dictation; a second click does not stop it. **This differs from the approved mockup**, where
  the second click stopped it and a "macOS is listening" bubble showed. Reason: the app has no public way to know
  whether dictation runs, so a toggle would be wrong as soon as macOS stops by itself. macOS draws its own indicator;
  dictation ends when the field loses focus, or by the system's own means.
- P2 — When dictation is off, the way out must be visible without a right click. What the click does depends on probe
  T0, see S2. The right click "Open Dictation Settings…" is only an extra.
- P3 — The Settings → Features toggle "Keep ML engines in memory" is removed. It writes two settings: the engine
  lifetime of the app's own dictation, which goes, and "preload before meetings", which stays and has its own toggle in
  Settings → Meetings. A value the user already chose for meetings is kept.
- P4 — Learn's `dictation.used` is set when macOS accepted a start and the text of that field grew before it lost
  focus (Quick Capture: before Save). Only the length is compared. Opening Quick Capture alone does not count. Typing
  after a start does count: the app cannot tell typed text from dictated text.
- P5 — A model downloaded only for the old dictation stays on disk, because the meeting recorder may use the same
  file. The guide page says so and names the folder.
- P6 — The app's own web editors (the code editor and the automation recipe editor) get the mic too, if probe T0 shows
  that macOS dictation types into them. HTML artifacts do not: their pages are untrusted content and the app puts no
  script into them. The terminal was named as not covered in the approved design (ask #2944).

## What was checked

A throwaway AppKit/SwiftUI app on macOS 27, with dictation on, and the system log of the same seconds:

| Question | Result |
|---|---|
| Does `NSApp.sendAction("startDictation:", to: nil, from: nil)` start dictation? | Yes: the call returns true and macOS logs a started dictation, in a SwiftUI `TextField`. Sent from code, not from a real mouse click |
| What does a second call do? | It does not stop dictation; macOS logs "Skip start dictation due to ongoing request" |
| What does losing focus do? | macOS ends the dictation |
| Can focus be observed? | Yes: KVO on `NSWindow.firstResponder` reports an editable `NSTextView` for `TextField` (the field editor) and `TextEditor`, and `NSSecureTextView` for `SecureField` |
| Can the app tell that dictation runs? | No public API. CoreAudio's "device is running" stayed 0 during dictation |

**Not checked yet, all in T0 before the build:** what macOS shows when dictation is off; recognised text arriving in a
field; dictation in the web editors; whether a click on the mic closes a popover. macOS 14 to 26 stays unchecked unless
such a Mac is at hand.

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
- **Dictation is off.** If T0 shows that macOS itself offers to turn it on, a click just calls it. If macOS stays
  silent, the click opens a small popover, "Turn on Dictation in System Settings", with a button that opens the Keyboard
  pane. The signal for "off" then comes from T0 too; without a reliable one, that popover is shown on the very first
  click of an install, next to the start. T0's result is written here before T2 starts.
- Right click: "Open Dictation Settings…" opens the same pane.
- **Popovers.** If T0 shows that a click on the panel closes a transient popover, the mic is a subview of the popover's
  content view there, not a panel.

### S2a — Web editors (P6)

- The two editor pages are the app's own. A small script reports to the app when an editable element gains or loses
  focus; a read-only code view reports nothing. The controller shows the mic in the web view's lower right corner while
  that web view has the keyboard and its last report is "editable". A page reload or a crashed web process clears it.
- If T0 shows that dictation does not type into these editors, they get no mic and the owner is told.

### S2b — Meeting notes

- Today an empty Notes tab has no text field: Edit appears only when text exists, and dictation is the only way to start
  notes by hand. With dictation gone the tab opens as an editor while the notes are empty, for private recordings too.
- It does not leave editing when the first letter is typed. When Generate fills empty notes, the tab switches to the
  rendered view, as today. The editor stays locked while notes are generated.

### S3 — Quick Capture

- States shrink to editing, saving, saved. The window has a `TextEditor`, Save and Cancel. ⌃⌥D and the tray's
  "New Voice Idea" open it as today.
- On open it takes focus. When its window is key and its editor is the first responder, `MacDictation.start()` runs
  once per opening.
- Save first resigns the first responder, which ends dictation and commits its last words, and reads the text on the
  next main-loop turn. Title: the first non-empty line, cut to 80 characters. Body: the whole text.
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
  purpose. The microphone permission text stays.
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
| F2 | Dictation is off | As S2 "Dictation is off". The field keeps focus and text | T0, T2 |
| F3 | The field or window goes away, or focus moves, while dictating | macOS ends dictation; the mic hides or moves; no reference to the old window stays | T1, T2 |
| F4 | The app quits or restarts while dictating | macOS ends dictation. Text in a saved draft survives as typed text does. An unsaved Quick Capture is lost, as today. The controller has no stored state to restore | T1 |
| F5 | Quick Capture's Save fails or the daemon is down | The error shows, the text stays, Save works again and makes one idea | T3 |
| F6 | Quick Capture is closed before its editor has focus | The pending start is dropped; nothing is dictated into another window | T3 |
| F7 | A meeting recording starts or runs during dictation | Both go on; macOS shares the microphone. Dictated words are also in the recording | T4 (the recorder no longer waits for dictation) |
| F8 | A web editor page reloads or its process dies | The mic hides until the page reports an editable focus again | T7 |
| F9 | Notes are being generated while the empty Notes tab is open | The editor is locked, so there is no mic; the result replaces only an empty draft, as today | T4 |

## Writers of the same data and races

- **Field text:** the user's typing, macOS dictation and, in the chat, the draft restore. All go through the text view.
  The app itself writes no dictated text any more, so its old "replace the live text" race is gone.
- **`learn.dictationUsed`:** the mic and Quick Capture. Both only set it to true; order does not matter.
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
| T0 | Probe with a throwaway app, results written into this spec: dictation off, spoken text in a field, a click in a transient and a semitransient popover, both web editors. Needs the owner's consent: it takes focus and switches a system setting off and on again | Manual, results in "What was checked" |
| T1 | S1: target rule, controller, `MacDictation` | `DictationTargetTests` in real windows: `TextField`, vertical `TextField`, `TextEditor`, `SecureField`, read-only text, search field; window close and focus change; selector missing |
| T2 | S2: the mic panel, P2, P4 | `DictationMicPanelTests`: never key, focus kept after a click, one start per click, inside and outside positions, text never under the mic, hides on scroll-out, field in a popover, dictation-off path, Learn flag only when the text grew |
| T3 | S3: Quick Capture | `QuickCaptureViewModelTests`: one start per opening, no start after close, last words saved, title rule, empty text, failed Save then retry makes one idea |
| T4 | S2b, S4, S5 Desktop removal, P3 | Notes: empty tab is an editor, stays one while typing, private recording, Generate switches to the rendered view; chip tests with `chipsKey`; recorder live-pass tests; a scan test that no source names `DictationCenter` |
| T5 | S5 Go removal and both copies of the command list | The four Go tests above (`cmd/ai_background_test.go` reads `model_commands.json`), `ModelCommandsTests` |
| T6 | S6 documents, P5 | `go test ./docs/guide`, Learn tests |
| T7 | S2a: web editors | Page script tests: editable, read-only, blur, reload; controller shows and hides the mic |
| T8 | Check of the built app with a voice before the release: a chat field, a one-line field, a popover, Quick Capture, a web editor | Manual, result in the PR |

T0 first. T1 after T0. T2 and T3 after T1. T7 after T2. T4 after T2 and T3. T5 after T4, because the app calls the
command until then. T6 after T5. T8 last.

## Not covered

- The workbench terminal: named in the approved design as needing its own check.
- HTML artifacts and previews: untrusted pages, see P6.
- The iPhone: its keyboard has its own dictation key.
- AI cleanup of dictated text.
