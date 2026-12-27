# Stream Deck

With the Watchtower plugin, an Elgato Stream Deck XL shows what waits for you and how your recent agent sessions are doing. A key press answers short asks, approves finished reviews and allows or denies an agent's request. It is for people who run Workbench sessions and have the deck on their desk.

## Why use it
<!-- learn: none -->

An agent asks which of two names to use while you are in another app. The question is on your deck: press it, read the options, press one, and the agent carries on.

## How it works
<!-- learn: none -->

The first row holds what waits for you. The rows below hold up to 16 sessions, running or active in the last 12 hours (no plain shell terminals), in Watchtower's state colours. Pressing anything that waits, or a session, also opens it on your Mac.

A press on an option, **Approve**, **Allow** or **Deny** counts as your click in Watchtower. It works only while the switch in Settings is on, Watchtower is running and your Mac is unlocked; a locked Mac blanks the deck.

The deck answers **Quick** asks: one question with two or three short options (see [Asks](workbench/asks.md)). It also approves [some reviews](#which-reviews-the-deck-approves) and answers [permission requests](#allow-or-deny-an-agents-request). Everything else shows **Open on Mac**.

A key in your Mac's Keychain signs each press, so a program without it can't answer for you. It does not protect you from a harmful program that already runs under your own account.

### Which reviews the deck approves

The agent asked no questions, and nothing is left for you to decide:

- a spec or plan whose [reviewer and agent](workbench/spec-review.md) finished with every finding resolved, or with none;
- a design or another document that has no reviewer.

Other reviews show **Open on Mac** and why, for example **The review has open points.** The deck only approves; to comment or ask for changes, use your Mac.

## Using it

### Install the plugin

The plugin doesn't come with the app or its updates. It needs the Stream Deck software 7.1 or newer and a Stream Deck XL.

1. Run `make deck-plugin` in Watchtower's source code. It writes **Watchtower.streamDeckPlugin** to the `build` folder.
2. Open the file. The Stream Deck software installs it.
3. Choose the **Watchtower** profile if the deck doesn't show it.

The deck acts on your Mac only while Watchtower runs from the **Applications** folder.

### Turn answering on
<!-- learn
id: stream-deck-answer-asks
title: Answer and approve from Stream Deck
text: Install the plugin, turn it on in **Settings → General**; answer asks, approve reviews and answer agents' requests.
area: development
level: power
kind: feature
since: next
-->

1. Install the plugin, then return to Watchtower.
2. Open **Settings → General**. The **Stream Deck** section appears once the plugin is installed.
3. Turn on **Answer asks, approve reviews and allow agents' requests from the Stream Deck**.

### Answer an ask from the deck

1. Press the ask on the first row. Each option has its own row, the recommended one first, marked **Best pick.**
2. Press an option. The first time after the Stream Deck software starts, the key reads **Allow on Mac** and nothing is sent.
3. In the macOS dialog, from `security` and naming `com.watchtower.deck`, press **Allow**, not **Always Allow**.
4. Press the option again.

**Back** returns to the main screen, and **On Mac** opens the ask in Watchtower, where text cut with **…** shows whole.

### Approve a review from the deck

1. Press the review on the first row. It opens on your Mac.
2. Read the document there. The deck can't check that you did.
3. Press **Approve** on the deck. Your comments and note on the Mac go with it.

### Allow or deny an agent's request

1. Press the blinking agent on the first row. The top row shows the tool's name and the session's title, the two middle rows the request.
2. Read all of it. A blue mark on the left starts a new line of the request; a line without one continues the line above. An amber mark on the right means the word is cut and goes on.
3. Press **Allow** or **Deny**. It decides this one request, as on the Mac's Workchat card, and never makes a rule. An agent you deny is told you denied it at the Mac.

The deck shows the command itself for Bash, but only the file's path for Edit, Write and NotebookEdit, not the change. A Bash command that changes a settings file still gets **Allow**, and letters that look alike in Latin and Cyrillic aren't told apart, so read before you press.

**Allow** is missing, and **Open on Mac** takes its place, when the deck says:

- **Too long to read here.** The request or the tool's name doesn't fit, or Watchtower stored only part of it.
- **It changes agent or shell settings.** An Edit, Write or NotebookEdit of such a file.
- **Read it on your Mac.** The deck can't show something exactly: a tab, an emoji, accented Latin letters, curly quotes, arrows and most other characters beyond ASCII and Cyrillic, a space at the end of a line, or an empty request.

**Deny** still works. A waiting agent with only **Open on Mac**, and no request, has none the deck can answer, such as a Codex session's.

### Why Allow and not Always Allow

In the macOS dialog, **Allow** lets the deck read the key this once. **Always Allow** lets any program read it, so Watchtower makes a new key: the next press shows **Not sent**, the one after it asks again.

### What the keys tell you after a press

| Key | What it means |
|---|---|
| **Allow on Mac** | Nothing was sent. Answer the macOS dialog, then press again. |
| **Sending** | On its way, up to 8 seconds. |
| **Sent**, **Approved**, **Allowed** or **Denied** | It is saved. **Allowed** and **Denied** show what was stored, also if you or someone else decided elsewhere. |
| **Already closed** | It was closed or replaced elsewhere. |
| **Not sent** | Watchtower did not confirm it; it may still be saved. If it still waits, you can press again. |

## When it's empty or wrong

- **No Stream Deck section in Settings.** Install the plugin and reopen **Settings → General**. If it is installed, update Watchtower.
- **Turn on in Settings** on the deck. The switch is off, or your Watchtower is too old to have it.
- **Open on Mac** with no reason beside a review. Open it on the Mac. If it always happens, the plugin may be too old: build and install it again.
- **No Allow or Deny** for a waiting session. If Workchat shows a permission card, the plugin may be too old: install it again. No card there either: answer in the session's terminal. A Codex session always shows **Open on Mac**.
- **Not sent** after any press. Look on the Mac before you press again. Check that Watchtower runs from **Applications**, your Mac is unlocked, and **Settings → General** shows no error under the switch. An older Watchtower can't take **Approve**, **Allow** or **Deny**, and a stopped session can't be answered. If **Allow** keeps failing, answer on the Mac. For a settings file reached through a symlink, answer in the session's terminal: the Mac card has no **Allow** for it either.
- **Not sent** after **Approve**, with **The Stream Deck did not approve this:** above the review's buttons. It says why:
  - **a comment is not finished** or **a comment on the document is not finished.** Save or clear your text, or wait for a Fix comment still being drafted. No comment box? Select the passage again (chapter **Section text**, or **Read the spec**) and press **Comment**: your text comes back.
  - **you have an unsent message in the discussion of “…”.** Send or clear it.
  - **a Fix comment could not be saved** or **open the review here.** Check the review and press **Approve** on the Mac.
- **Allow on Mac** again. The dialog was denied, closed or is still open, or the Stream Deck software restarted. If no dialog appears, turn the switch off and on.
- **Could not read the key from the Keychain. Turn this off and on again.** Do what it says.
- **Could not save the key in the Keychain.** The switch stays off; try again.
- **No data** on the deck. Check that Watchtower is installed and has been opened.
- **Sent, but the agent did not get it.** See [A Workbench session or ask is stuck](../troubleshooting/workbench-session-or-ask-stuck.md).

## Related

- [Asks](workbench/asks.md), [Sessions](workbench/sessions.md), [Settings](../reference/settings.md#general)

For developers: [docs/features/stream-deck.md](../../features/stream-deck.md)
