# Voice dictation

You speak and macOS types. One mic button follows the text field you are in and starts the dictation built into macOS. **Quick Capture** goes further and saves a spoken idea without opening the main window.

## Why use it

You are mid-thought and typing would slow you down. Click the mic, say your question to the assistant, and send it. Or press **⌃⌥D** in any app and say an idea before it slips.

## How it works

macOS does the speech recognition, so its dictation settings and Apple's privacy text apply to what you say. Watchtower only asks macOS to start and stop, and the words arrive in the field as typed text. Nothing rewrites or cleans them.

### Where the mic button appears
<!-- learn
id: dictation-any-field
title: Dictate instead of typing
text: Click the mic in the corner of the text field you are in and speak: macOS types it there.
area: meetings
level: basics
kind: feature
since: 0.35.2
replaces: [dictation-mic, dictation-raw, dictation-engine]
changed: Dictation is now macOS's own, from one mic in whatever text field you are in.
action: nav:chat
done_when: dictation.used
-->

The mic shows in the lower right corner of the focused text field: chat boxes, search fields, comments, sheets, popovers and **Settings** included. In chat boxes and comment fields the text leaves room for it. In other fields it moves just outside when your text reaches it or the field is narrow, and hides if there is no room there either.

In the code editor and the automation recipe editor it stands in a thin strip under the editor, never over the code. A read-only editor has no strip.

There is no mic in:

- password and token fields, and the recovery phrase field;
- text you cannot edit;
- HTML previews and pages in the built-in browser;
- the terminal.

### Turning dictation on

Dictation is a macOS setting, under **System Settings → Keyboard → Dictation**. When it is off, a click on the mic normally brings up macOS's own offer to turn it on.

If nothing shows up, click the mic again. Watchtower then shows **Turn on Dictation** with **Open Settings**. Right-clicking the mic offers **Open Dictation Settings…** at any time.

## Using it

1. Click into a text field.
2. Click the mic and speak. The words can take a few seconds to appear.
3. To finish, send or save the text, or click the mic again.

Sending ends dictation however you started it, so nothing more lands in the emptied field. The cursor stays there. Leaving the field also ends it, and so does the way you stop dictation anywhere on your Mac. Buttons that only copy the text leave dictation running.

During a [meeting recording](meeting-recording.md) your microphone is being recorded, so words you dictate are in the recording and its transcript too. To keep them out, mute the microphone in the recording controls first; dictation still works.

### Quick Capture
<!-- learn
id: dictation-quick-capture-as-is
title: Capture an idea by voice
text: Press **⌃⌥D** in any app, say the idea and press **Save**: it lands in the Inbox's **Idea finder**.
area: meetings
level: next
kind: shortcut
since: 0.35.2
replaces: [dictation-quick-capture-finder, dictation-quick-capture]
changed: It now uses macOS dictation and saves your words as they are, under the Inbox's Idea finder.
action: hotkey:quick-capture
requires: feature:ideas
-->

Press **⌃⌥D** in any app, or choose **New Voice Idea** in the menu bar icon's menu. A small window opens. With macOS dictation on it starts listening; otherwise type, or click the mic.

1. Speak or type.
2. Click **Save** (**⌘↩**). The first line that is not empty, up to 80 characters, becomes the title and the whole text the body of an active idea.
3. After **Saved ✓** the window closes by itself in 2 seconds, or click **Open Ideas**. **Queued for your always-on hub ✓** means the hub saves the idea later, so there is no **Open Ideas** yet.

**Save** takes what the window shows, so words macOS has not typed yet are lost. Wait for the last ones to appear.

**Discard** and the window's close button drop the text without asking. **Esc** closes only an empty window, so pressing it to end dictation keeps your text.

### Meeting notes

A recording's **Notes** tab with no notes is a text field, so you can type or dictate them by hand. **Generate** on notes that have text asks **Replace your notes?** first.

### A speech model left from the old dictation

Earlier versions had their own dictation, which could download Whisper models into `~/Documents/huggingface/models/argmaxinc/whisperkit-coreml`. Watchtower leaves them there.

You can delete `openai_whisper-small` and `openai_whisper-base`: meetings offer neither. Keep `openai_whisper-large-v3-v20240930`, the meetings' default, unless **Settings → Meetings** uses another model and that model has finished downloading.

## When it's empty or wrong

- **No mic in a field:** it is one of the places [without a mic](#where-the-mic-button-appears), or a full field has no free space around it.
- **The click did nothing:** check that dictation is on, then click again.
- **Quick Capture opened without listening:** macOS did not report dictation as on. Click the mic.
- **Nothing to save.** Quick Capture has no text yet.
- **Failed to save idea: …** Your text stays. Press **Save** again. If you closed the window meanwhile, the next one shows the text.
- **⌃⌥D does nothing:** choose **New Voice Idea** in the menu bar icon's menu, which opens the same window.

## Related

- [Meeting recording](meeting-recording.md) transcribes meetings with its own on-device engine.

For developers: [docs/features/voice-dictation.md](../../features/voice-dictation.md)
