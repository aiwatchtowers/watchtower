# Voice Dictation

Watchtower has no dictation of its own. One mic button follows the focused text field and starts the dictation built into macOS; macOS records, recognises and types. Guide page: [voice-dictation.md](../guide/features/voice-dictation.md). Design: `docs/superpowers/specs/2026-12-22-macos-dictation-design.md` (it replaces the 2026-08-11 design).

## Starting dictation

`Services/MacDictation/MacDictation.swift` is the only door to macOS, built of injected closures (tests never send the real action, read the real preference or open System Settings).

- `start()` sends `startDictation:` through `NSApp.sendAction`, after asking `NSApp.responds(to:)`. When the action is unavailable there is no mic at all.
- A click while macOS listens stops dictation; any other click starts it. A start over a running dictation is refused by macOS and followed by an error about ten seconds later, so it is never sent once `isListening` is true. The second half of a double click is dropped.
- `preference` reads `Dictation Enabled` in the domain `com.apple.assistant.support` at each use: 1 is on, 0 or missing means "not known to be on". It is undocumented, so it only decides what the app expects macOS to do (listen, or show its own window), never whether the mic shows.
- `openSettings()` opens the Keyboard settings pane.

## Stopping dictation

`DictationSession` (`ChatUI`, one shared object, created at launch) knows whether macOS listens and stops it.

- State: AppKit's undeclared notifications `_NSTextInputContextDictationDidStartNotification` and `…DidEndNotification`. They come whoever started dictation (the mic, the person's shortcut) and also when macOS ends it by itself. Our own stop counts once its command is sent, so a missed end never blocks the next start.
- `stop()` does nothing unless macOS listens. It turns the phrase in the field so far into text, then sends the private `_stopDictation:` to the focused text's `NSTextInputContext`. The public `stopDictation:` runs the same code as `startDictation:` and stops nothing. The focus stays in the field.
- Callers: `ComposedText.commit()` and `commit(then:)` (the buttons and shortcuts that send or save dictated text; a new one calls it too), Return in the chat composer, ⌘↩ in `CommentTextEditor`, Return in any one-line field (`NSControl.textDidEndEditingNotification` with a Return movement), and the mic. A button that only copies passes `keepsDictation: true`.
- When a macOS drops the command or the notifications, dictation runs on until macOS ends it, as before; nothing crashes.
- Limits: settings and connection forms, whose Save does not empty the field, do not all call `commit`. What macOS does with words spoken in the instant of the stop is not checked. A send or a second click on the mic in the moment between a start and macOS's "did start" does not stop it. Return while a phrase is still composing belongs to the input method and sends nothing. In a web editor the phrase being spoken at the stop is left to macOS.

## The mic and the target rule

`DictationMicController` follows the key window and its first responder; `DictationMicPresenter` draws the mic (one `DictationMicPresenter` on `AppState`).

- `DictationTarget.resolve` takes an editable `NSTextView` (the field editor stands for its `NSTextField`). Secure fields and views marked `DictationExcluded` (the recovery phrase field) get no mic.
- The mic is a child panel that never becomes key, so it never takes the keyboard; inside a popover it is a view above the content.
- `DictationMicPlacement` puts it in the lower right corner, outside the field (right, above, below) once the text reaches it or the field is narrower than 80 pt, and hides it when there is no room.
- Composer and comment fields reserve a strip for it, so it never covers text (`PastingTextView.dictationMicRoom`, `ChatUI`'s `DictationMicStrip`, `SubmittingTextView` in `CommentTextEditor`).
- `DictationRepeatRule`: a second click in the same field with no new text since the first, while the preference is not 1, shows **Turn on Dictation**. The right-click menu has **Open Dictation Settings…**.
- `learn.dictationUsed` is only ever set to true, when the field's text grew after a start while it kept the focus.

## Panels that close when they lose the keyboard

The automation start form and Open Quickly close when another window or app takes the keyboard. `KeyLossRule` is their exception for the mic:

- The mic's own popover (**Turn on Dictation**) keeps the panel open while it has the keyboard.
- One armed state, "the mic is about to send the app inactive", is set by **Open Settings** and, before `startDictation:` is sent, by a start while the preference is not 1 (macOS answers with a window of its own). A loss with no key window then keeps the panel. The state ends with that loss, a refused start, text from the dictation, the app becoming active, or a panel opening or closing.
- When the person is back, one decision (`askForKey`) says who has the keyboard. The panel takes it from an ordinary window. A modal window or a sheet keeps it, and the panel asks again when that ends. Another floating panel keeps it and the waiting panel closes. If the app is inactive again, the panel waits for the next return.
- A panel of ours that floats and can be key sets `isFloatingPanel`, not only `level = .floating`: the rule reads that flag.

## Text still being composed

Dictation and input methods leave the last phrase as marked text, which is in the field and not yet in its binding.

- `ComposedText.commit()` before a submit turns it into text, and our `NSTextView` wrappers write their binding at once.
- `commit()` also ends dictation (see above).
- `commit()` does not reach a SwiftUI `TextEditor` from inside a button's or shortcut's action: SwiftUI writes nothing to the binding and puts the old text back, and a `didChangeText()` or a posted `NSText.didChangeNotification` does not help. `ComposedText.commit(then:)` runs the commit on the next main-loop turn, which works. Every submit that reads a plain `TextEditor` goes through it, button and shortcut alike, and so do **Done** and the tab picker over the **Notes** tab; a new one must too, with its checks and its read of the text inside the closure. A second press before that turn is dropped.
- A SwiftUI `TextEditor` also puts its binding's text back when its styling is updated, with no button pressed: the system switching between light and dark is one case. `commit(then:)` cannot help, the phrase is gone before it runs. `CommentTextEditor` keeps the phrase (`BoundTextSync`), so a field people dictate long text into should be one. A target's **Intent** is; the fields that are still a `TextEditor`, the meeting **Notes** among them, lose it.
- Still lost in a `TextEditor`: a phrase composing when the view closes some other way (another recording or project is selected, the window closes). The autosave on leaving runs too late for it. A `CommentTextEditor` with an `onEndEditing` (a target's **Intent**) hands the phrase to its binding as it is taken away, before the owner's `onDisappear`; without one the phrase is lost, so that a cancelled draft does not come back.
- A new editable `NSTextView` whose code reads `layoutManager` is made with TextKit 1 (`usingTextLayoutManager: false`). A TextKit 2 view switched by that read drops the mark of a phrase begun in the same turn, when its first layout manager is freed, and reports no change.
- An editor that serves more than one draft passes the draft's key (`BoundTextSync.replaces(_:with:draft:)`), so a phrase never moves to another draft with the same text.

## Web editors

The code editor (workbench **Files** pane) and the automation recipe editor are Monaco in a `WKWebView`. `CodeEditorWeb/dictation.js` posts `{type: "editable", on: Bool}` on each change of whether an editable text input has the focus; the message carries no text. `DictationWebView` keeps the flag (cleared on reload, a dead web process and dismantle), and the mic stands in a native 30 pt `DictationStrip` under the editor, so it never covers the page. A read-only editor has no strip. Each open file counts as another field. Pages of the built-in browser and HTML previews get neither script nor strip.

## Quick Capture

`Views/QuickCapture/QuickCaptureView.swift` (`QuickCaptureViewModel`, owned by the app) is the **New Voice Idea** window, opened from the menu bar item or ⌃⌥D.

- The hotkey is one binding of `GlobalHotKeyCenter` (Carbon `RegisterEventHotKey`), which needs no Accessibility permission. A taken combination is logged and left unregistered.
- Its editor is an `NSTextView` wrapper (`QuickCaptureEditor`): a SwiftUI `TextEditor` drops a phrase still being composed (see below).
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
