# Stream Deck

With the Watchtower plugin, an Elgato Stream Deck XL shows one workbench at a time: what waits for you, its agent sessions and its automations. A key press answers short asks, approves finished reviews, allows or denies an agent's request and runs automations. It is for people who run Workbench sessions with the deck on their desk.

## Why use it
<!-- learn: none -->

An agent asks which of two names to use while you are in another app. The question is on your deck: press it, press an option, and the agent carries on.

## How it works
<!-- learn: none -->

The deck shows the workbench you last chose on it or opened in Watchtower, one row each:

- what waits for you there, automation runs that wait for an approval included;
- its sessions, running or active in the last 12 hours (no plain shell terminals), in Watchtower's state colours;
- its automations;
- the Watchtower logo (opens the app), **Benches**, **Others**, your **Claude** and **Codex** weekly limits and, with [Show this Mac's load](mac-load.md) on (it is by default) and plugin 0.5.0.0 or newer, **CPU**, **RAM** and **SSD**.

A **+N** key turns a full row, and **all** opens every session. Pressing anything that waits, or a session, also opens it on your Mac.

**Benches** shows every workbench, then the personal approvals and every automation. **Others** counts what waits outside the workbench on screen and blinks when something new arrives. Press it to go to the newest, then the rest in turn.

A press that answers or runs something counts as your click in Watchtower. It works only while the switch in Settings is on, Watchtower is running and your Mac is unlocked. A locked Mac shows an animated logo, black after 30 minutes.

The plugin signs each press with a key Watchtower keeps in memory and gives only to it, so a program without the key can't answer for you. It can't stop a harmful program that already runs under your account.

The deck answers **Quick** asks: one question with two or three short options (see [Asks](workbench/asks.md)). Other items show **Open on Mac**, some with why.

### Which reviews the deck approves

The deck approves a review where the agent asked no questions and nothing is left for you to decide:

- a spec or plan whose [reviewer and agent](workbench/spec-review.md) finished with every finding resolved, or with none;
- a design or another document that has no reviewer.

The deck only approves; to comment or ask for changes, use your Mac.

## Using it

### Install the plugin

The plugin doesn't come with the app or its updates. It needs a Stream Deck XL and its software 7.1 or newer.

1. Run `make deck-plugin` in Watchtower's source code. It writes **Watchtower.streamDeckPlugin** to the `build` folder.
2. Open the file to install it.
3. Choose the **Watchtower** profile if the deck doesn't show it.

After an update of Watchtower that changes the deck, build and install the plugin again.

The deck acts on your Mac only while Watchtower runs from the **Applications** folder.

### Turn answering on
<!-- learn
id: stream-deck-answer-asks
title: Answer and approve from Stream Deck
text: Install the plugin, turn it on in **Settings → General**; answer, approve and run automations.
area: development
level: power
kind: feature
since: 0.36.0
-->

1. Open **Settings → General**. The **Stream Deck** section appears once the plugin is installed.
2. Turn on **Answer asks, approve reviews, allow agents' requests and run automations from the Stream Deck**. Its caption reads **Works while Watchtower is running and the Mac is unlocked.**

### Answer an ask from the deck

1. Press the ask. The recommended option comes first, marked **Best pick.**
2. Press an option.

**Back** returns to the screen before, and **On Mac** opens the item in Watchtower, where text cut with **…** shows whole.

### Approve a review from the deck

1. Press the review. It opens on your Mac.
2. Read the document there. The deck can't check that you did.
3. Press **Approve** on the deck. Your comments and note on the Mac go with it.

### Allow or deny an agent's request
<!-- learn
id: stream-deck-allow-deny
title: Allow agents' requests from Stream Deck
text: Press the blinking agent on the deck, read the request, then press **Allow** or **Deny**.
area: development
level: power
kind: feature
since: 0.36.0
-->

1. Press the blinking agent. You see the tool's name, the session's title and the request.
2. Read all of it. A blue mark on the left starts a new line of the request; an amber mark on the right means the word is cut and goes on.
3. Press **Allow** or **Deny**. It decides this one request and never makes a rule. An agent you deny is told you denied it at the Mac.

The deck shows the command itself for Bash, but only the file's path, not the change, for Edit, Write and NotebookEdit. A Bash command that changes a settings file still gets **Allow**, and Latin and Cyrillic look-alikes aren't told apart, so read before you press.

**Open on Mac** takes the place of **Allow** when the request is too long, edits agent or shell settings, or holds something the deck can't show exactly (a tab, an emoji or curly quotes, for example). **Deny** still works.

### Run an automation

Keys show your own automations that are confirmed and enabled, not built-in ones and not those that run only at a sync.

Press one to run it. If it asks first, the key reads **Run? Press again** for 5 seconds. If it has a start form, the form opens on your Mac and the key reads **See Mac**.

A running light means it runs, **Waits** that it needs you, **Done** or **Failed** how it ended. A press on a running or waiting one opens the run.

### What the keys tell you after a press

| Key | What it means |
|---|---|
| **Sending** | On its way, up to 8 seconds. |
| **See Mac** | Look at your Mac. An automation's start form is open there; otherwise the plugin got no key and nothing was sent: see **Settings → General**. |
| **Sent**, **Approved**, **Allowed** or **Denied** | It is saved, also if it was decided elsewhere. |
| **Already closed** | It was closed or replaced elsewhere. |
| **Not sent** | Watchtower refused or did not confirm it. An answer may still be saved. |

## When it's empty or wrong

- **No Stream Deck section in Settings.** Install the plugin and reopen **Settings → General**. If it is installed, update Watchtower.
- **Turn on in Settings** on the deck. The switch is off, or your Watchtower is too old to have it.
- **A workbench or automation is missing.** Press **Benches**. An automation needs your confirmation on the Mac first.
- **Open on Mac** with no reason beside a review. If it stays, build and install the plugin again.
- **No Allow or Deny** for a waiting session. For a computer-use request, or with no card in Workchat, as in Codex: answer in the session's terminal. Any other card: install the plugin again.
- **Not sent** after a press. Look on the Mac before you press again. Check that Watchtower is up to date and runs from **Applications**, your Mac is unlocked and **Settings → General** shows no error under the switch. A stopped session can't be answered. A settings file reached through a symlink is answered in the session's terminal.
- **Not sent** after **Approve**. The sentence above the review's buttons on the Mac says why. **a comment is not finished** or **you have an unsent message**: save, send or clear it, or wait for a Fix comment still being drafted. No comment box? Select the passage again (**Section text** or **Read the spec**) and press **Comment**. **a Fix comment could not be saved** or **open the review here**: approve on the Mac.
- **See Mac**, and under the switch **Watchtower did not give the key to a program at …**. If the deck doesn't work, update Watchtower and the plugin. The line stays until Watchtower restarts.
- A key shows **Allow on Mac** and no window appears. The plugin is older than Watchtower (**Settings → General** shows **The Stream Deck plugin is old. Build and install it again.**): build and install the plugin again.
- **Not sent** on every key. With **Could not start. Turn this off and on.** under the switch, do that. Without it, after installing the plugin again, update Watchtower: it may be older than the plugin.
- **No data** on the deck. Check that Watchtower is installed and has been opened.
- **Sent, but the agent did not get it.** See [A Workbench session or ask is stuck](../troubleshooting/workbench-session-or-ask-stuck.md).

## Related

- [Asks](workbench/asks.md), [Sessions](workbench/sessions.md), [Automations](automations.md), [Settings](../reference/settings.md#general)

For developers: [docs/features/stream-deck.md](../../features/stream-deck.md)
