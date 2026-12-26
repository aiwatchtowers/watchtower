# macOS dictation in every text field

Mockup: `docs/design/mockups/mac-dictation/index.html` (published: https://claude.ai/artifact/HJigChatmTjMhVj8kR5xS8)

## What the user sees

- Click into any text field and a small mic appears in its lower right corner. Click it: macOS dictation starts and types at the caret.
- One control for the whole app, attached to whichever field has the keyboard, so today's and future fields get it without per-screen work. Password and token fields never get it.
- macOS draws its own listening indicator. A second click does not stop dictation: macOS does not tell the app whether it runs.
- The chat's current mic button goes away; the chat field gets the same control.

## Added after the first approval

- **Dictation is off:** a click on the mic opens a small popover with a button to System Settings → Keyboard. It also opens on a second click when the first one brought no text.
- **Text reaches the corner:** the mic steps outside the field and never covers text.
- **Code and recipe editors:** the mic stands in its own strip under the text, if a check on a Mac shows that dictation types there.
- **Empty meeting notes:** the tab opens as a text field, because the old dictation button was the only way to start notes by hand. When notes have text, Generate asks before it replaces them.

## Quick Capture (⌃⌥D, New Voice Idea)

The window and shortcut stay. It becomes a plain text field that opens with macOS dictation on. Save keeps the text as spoken; the first line becomes the title.

## What is removed

- The app's own dictation: engine, microphone capture, recording capsule, "Cleaned / Raw", and the Dictation model setting.
- The AI cleanup of dictated ideas and notes (`dictate clean`, the `dictation.clean` prompt).
- Meeting recording and transcription are not touched.

## What changes for the worse

- No AI cleanup: ideas and notes stay as spoken, and an idea's title is no longer written by AI.
- Language and accuracy come from the Mac's Dictation settings. For some languages macOS may send audio to Apple, so the guide can no longer promise that dictation "runs on your Mac".

## Approaches

1. **One control that follows the focused field** (recommended): covers every field at once.
2. A permanent mic next to each field: visible before the click, but about 180 places to edit, and a new field is easily missed.
3. Only a menu item or shortcut: macOS already has one, and people do not find it.

## Not covered

The workbench terminal is not a text field of this kind; it needs its own check.
