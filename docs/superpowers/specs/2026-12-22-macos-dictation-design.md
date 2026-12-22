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

- P1 — A click only starts dictation. The mic shows no "listening" state and does not stop dictation: macOS draws its
  own indicator, and the app has no public way to know whether dictation runs. A guessed state would be wrong as soon
  as macOS stops by itself.
- P2 — A right click on the mic offers "Open Dictation Settings…". It is the way out when dictation is off.
- P3 — The Settings → Features toggle that keeps ML engines in memory is removed: only the app's own dictation reads
  it, so it would do nothing.
- P4 — Learn's `dictation.used` is set when macOS accepts a start from the mic or Quick Capture. The app cannot see
  which text was dictated.

## What was checked

A throwaway AppKit/SwiftUI app on macOS 27, with dictation on, and the system log of the same seconds:

| Question | Result |
|---|---|
| Does `NSApp.sendAction("startDictation:", to: nil, from: nil)` start dictation? | Yes: the call returns true and macOS logs a started dictation, in a SwiftUI `TextField`. Sent from code, not from a real mouse click |
| What does a second call do? | It does not stop dictation; macOS logs "Skip start dictation due to ongoing request" |
| What does losing focus do? | macOS ends the dictation |
| Can focus be observed? | Yes: KVO on `NSWindow.firstResponder` reports an editable `NSTextView` for `TextField` (the field editor) and `TextEditor`, and `NSSecureTextView` for `SecureField` |
| Can the app tell that dictation runs? | No public API. CoreAudio's "device is running" stayed 0 during dictation |

**Not checked:** what macOS shows when dictation is off (that needs a change of the owner's system setting); macOS 14
to 26; recognised text arriving in the field (nobody spoke). `startDictation:` is the action of the system's own
Edit → Start Dictation item, but AppKit's headers do not declare it. So the app asks `responds(to:)` first (F1).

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
  anchor is narrower than 80 pt it stands just outside the right edge.
- It follows the frame of the anchor and its ancestors, clip view scrolling and window resize. It hides when the anchor
  is scrolled out of its clip view, hidden, or out of its window.
- Look: DesignKit tokens, as in the mockup. Accessibility label "Dictate"; tooltip "Dictate with macOS".
- Right click: "Open Dictation Settings…" opens the Keyboard pane of System Settings (P2).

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
- No migration. Old `UserDefaults` keys stay unread. A model downloaded only for dictation stays on disk: the meeting
  recorder may use the same file, so the app does not delete it.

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
| F2 | Dictation is off | macOS decides what to show (not checked). The field keeps focus and text; the right click opens Settings | T2 |
| F3 | The field or window goes away, or focus moves, while dictating | macOS ends dictation; the mic hides or moves; no reference to the old window stays | T1, T2 |
| F4 | The app quits or restarts while dictating | macOS ends dictation. Text in a saved draft survives as typed text does. An unsaved Quick Capture is lost, as today. The controller has no stored state to restore | T1 |
| F5 | Quick Capture's Save fails or the daemon is down | The error shows, the text stays, Save works again and makes one idea | T3 |
| F6 | Quick Capture is closed before its editor has focus | The pending start is dropped; nothing is dictated into another window | T3 |
| F7 | A meeting recording starts or runs during dictation | Both go on; macOS shares the microphone. Dictated words are also in the recording | T4 (the recorder no longer waits for dictation) |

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
| Learn vocabulary tests (Go and Swift) | No: the signal name stays | — |
| `docs/guide` tests (cards, 8 KB per page) | Only if a removed card is still referenced | Run with the guide change |

`docs/inventory` has no dictation contract; two changelog lines mention it and stay as history.

## Tasks → tests

| Task | Delivers | Tests |
|---|---|---|
| T1 | S1: target rule, controller, `MacDictation` | `DictationTargetTests` in real windows: `TextField`, vertical `TextField`, `TextEditor`, `SecureField`, read-only text, search field; window close and focus change; selector missing |
| T2 | S2: the mic panel, P2, P4 | `DictationMicPanelTests`: never key, focus kept after a click, one start per click, position in the four cases, hides on scroll-out, menu item URL, Learn flag only when accepted |
| T3 | S3: Quick Capture | `QuickCaptureViewModelTests`: one start per opening, no start after close, last words saved, title rule, empty text, failed Save then retry makes one idea |
| T4 | S4, S5 Desktop removal | Chip tests with `chipsKey`; recorder live-pass tests; a scan test that no source names `DictationCenter` |
| T5 | S5 Go removal | The four Go tests above |
| T6 | S6 documents | `go test ./docs/guide`, Learn tests |

T1, T5: no dependency. T2 and T3 after T1. T4 after T2 and T3. T6 after T4 and T5.

## Not covered

- The workbench terminal and the web-based editors (the code viewer and diff, HTML artifacts): they are not AppKit
  text fields, so the app cannot tell when an editable place in them has the keyboard. The system's own dictation
  shortcut is not affected by this change.
- The iPhone: its keyboard has its own dictation key.
- AI cleanup of dictated text.
