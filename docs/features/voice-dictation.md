# Voice Dictation

Watchtower has no dictation of its own. One mic button follows the focused text field and starts the dictation built into macOS; macOS records, recognises and types. Guide page: [voice-dictation.md](../guide/features/voice-dictation.md). Design: `docs/superpowers/specs/2026-12-22-macos-dictation-design.md` (it replaces the 2026-08-11 design).

## Starting dictation

`Services/MacDictation/MacDictation.swift` is the only door to macOS, built of injected closures (tests never send the real action, read the real preference or open System Settings).

- `start()` sends `startDictation:` through `NSApp.sendAction`, after asking `NSApp.responds(to:)`. When the action is unavailable there is no mic at all.
- A click only starts. Nothing in Watchtower stops dictation.
- `preference` reads `Dictation Enabled` in the domain `com.apple.assistant.support` at each use: 1 is on, 0 or missing means "not known to be on". It is undocumented, so it only decides two hints, never whether the mic shows.
- `openSettings()` opens the Keyboard settings pane.

## The mic and the target rule

`DictationMicController` follows the key window and its first responder; `DictationMicPresenter` draws the mic (one `DictationMicPresenter` on `AppState`).

- `DictationTarget.resolve` takes an editable `NSTextView` (the field editor stands for its `NSTextField`). Secure fields and views marked `DictationExcluded` (the recovery phrase field) get no mic.
- The mic is a child panel that never becomes key, so it never takes the keyboard; inside a popover it is a view above the content.
- `DictationMicPlacement` puts it in the lower right corner, outside the field (right, above, below) once the text reaches it or the field is narrower than 80 pt, and hides it when there is no room.
- Composer and comment fields reserve a strip for it, so it never covers text (`PastingTextView.dictationMicRoom`, `ChatUI`'s `DictationMicStrip`, `SubmittingTextView` in `CommentTextEditor`).
- `DictationRepeatRule`: a second click in the same field with no new text since the first, while the preference is not 1, shows **Turn on Dictation**. The right-click menu has **Open Dictation Settings…**.
- `learn.dictationUsed` is only ever set to true, when the field's text grew after a start while it kept the focus.

## Web editors

The code editor (workbench **Files** pane) and the automation recipe editor are Monaco in a `WKWebView`. `CodeEditorWeb/dictation.js` posts `{type: "editable", on: Bool}` on each change of whether an editable text input has the focus; the message carries no text. `DictationWebView` keeps the flag (cleared on reload, a dead web process and dismantle), and the mic stands in a native 30 pt `DictationStrip` under the editor, so it never covers the page. A read-only editor has no strip. Each open file counts as another field. Pages of the built-in browser and HTML previews get neither script nor strip.

## Quick Capture

`Views/QuickCapture/QuickCaptureView.swift` (`QuickCaptureViewModel`, owned by the app) is the **New Voice Idea** window, opened from the menu bar item or ⌃⌥D.

- The hotkey is one binding of `GlobalHotKeyCenter` (Carbon `RegisterEventHotKey`), which needs no Accessibility permission. A taken combination is logged and left unregistered.
- Its editor is an `NSTextView` wrapper (`QuickCaptureEditor`): a SwiftUI `TextEditor` drops text still being composed.
- Dictation starts by itself once per opening, only when the preference is 1.
- **Save** takes the text as it is at the press; words macOS has not typed yet are lost. The first non-empty line, cut to 80 characters, is the title and the whole text the body (`status='active'`, `source='owner'`, no AI pass). It goes through the tower interface, so it may be queued for the always-on hub.
- Esc closes only a window with no text; **Discard** always drops it.
- The text of a save that failed after its window closed is shown in the next open window that can be edited, above what is typed there.

## Meeting notes

With no notes the recording's **Notes** tab is an editor, so notes can be typed or dictated. **Generate** over existing text asks **Replace your notes?** first; the editor is locked while notes are being generated.

## Known limits

- Not checked on macOS 14 to 26.
- A text field that is neither `NSTextView`-based nor one of the two web editors above has no mic. The terminal has none.

## Left for old data

The old engine's UserDefaults keys and downloaded speech models stay (the guide page names the folder). The LLM usage ledger keeps the name of the `dictation.clean` purpose (`LLMPurposeNames`), `StaleTempSweep` still removes leftover `dictation-<UUID>.txt` files, and the retired prompt's row is hidden. `learn.dictationUsed` keeps its key.
