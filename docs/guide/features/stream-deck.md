# Stream Deck

With the Watchtower plugin, an Elgato Stream Deck XL shows what waits for you and how your recent agent sessions are doing, answers short asks and approves finished reviews with a key press. It is for people who run Workbench sessions and have the deck on their desk.

## Why use it
<!-- learn: none -->

An agent asks which of two names to use while you are in another app. The question is on your deck: press it, read the options, press one, and the agent carries on. Your first press on the ask also opens it on your Mac and brings Watchtower to the front, but you can answer on the deck.

## How it works
<!-- learn: none -->

The first row of the deck holds what waits for you, and the rows below hold your sessions in Watchtower's state colours: up to 16 that are running or were active in the last 12 hours, without plain shell terminals. Pressing an ask or a session also opens it in Watchtower on your Mac.

An option or **Approve** you press counts as your click in Watchtower: the answer is saved and reaches the agent the same way. It works only while the switch in Settings is on, Watchtower is running and your Mac is unlocked. While the Mac is locked the deck is blank.

The deck answers **Quick** asks: one question with two or three short options (see [Asks](workbench/asks.md)). It also approves the reviews described [below](#which-reviews-the-deck-approves). Everything else shows **Open on Mac**: asks with four options, approval cards, checks, longer asks, questions where you have to type, and other reviews.

A key in your Mac's Keychain signs each press, so a program without that key can't answer or approve for you. It does not protect you from a harmful program that already runs under your own account.

### Which reviews the deck approves

The agent asked no questions, and nothing is left for you to decide:

- a spec or plan whose [reviewer and agent](workbench/spec-review.md) finished their rounds with every finding resolved, or with no findings;
- a design or another document that has no reviewer.

Other reviews show **Open on Mac** and why: **It has questions to answer.**, **The review has open points.** (the reviewer's rounds finished, but not everything was settled), or **Look at this review on your Mac.** (for example, the review did not finish). The deck only approves; to ask for changes or comment, use your Mac.

## Using it

### Install the plugin

The plugin doesn't come with the app or its updates. It needs the Stream Deck software 7.1 or newer and a Stream Deck XL.

1. Build the plugin file from Watchtower's source code with `make deck-plugin`. It lands in the `build` folder of the source code as **Watchtower.streamDeckPlugin**.
2. Open the file. The Stream Deck software installs it.
3. In the Stream Deck software, choose the **Watchtower** profile if the deck doesn't show it.

The deck sends answers and approvals, and opens things on your Mac, only while Watchtower runs from the **Applications** folder.

### Turn answering on
<!-- learn
id: stream-deck-answer-asks
title: Answer and approve from Stream Deck
text: Install the deck plugin, turn it on in **Settings → General**, then answer asks and approve reviews there.
area: development
level: power
kind: feature
since: next
-->

1. Install the plugin, then return to Watchtower.
2. Open **Settings → General**. The **Stream Deck** section appears once the plugin is installed.
3. Turn on **Answer asks and approve reviews from the Stream Deck**.

### Answer an ask from the deck

1. Press the ask on the first row. The deck shows the question and one option per row, the recommended one first, marked **Best pick.**
2. Press an option. The first time after the Stream Deck software starts, the key reads **Allow on Mac** and nothing is sent.
3. On your Mac, press **Allow**, not **Always Allow**, in the macOS dialog. It comes from `security` and names `com.watchtower.deck`; any other dialog is not this one.
4. Press the option again.

**Back** returns to the main screen, and **On Mac** opens the ask in Watchtower, where a question cut short with **…** shows whole.

### Approve a review from the deck

Approving needs a Watchtower version with this feature.

1. Press the review on the first row. It opens on your Mac.
2. Read the document there. The deck can't check that you did.
3. Press **Approve** on the deck. Your comments and note on the Mac go with it. **Allow on Mac** works as for an option.

### Why Allow and not Always Allow

**Allow** lets the deck read the key this once, so macOS asks again after each start of the Stream Deck software. **Always Allow** lets any program on your Mac read the key without asking. If you pressed it, turn the switch off and on: that makes a new key, and the old one stops working.

### What the keys tell you after a press

| Key | What it means |
|---|---|
| **Allow on Mac** | Nothing was sent. Answer the macOS dialog, then press again. |
| **Sending** | The answer is on its way. This takes up to 8 seconds. |
| **Sent** or **Approved** | It is saved. The deck goes back to the main screen. |
| **Already closed** | The ask was answered differently, dismissed, withdrawn or replaced. |
| **Not sent** | Watchtower did not confirm it; it may still be saved a moment later. If the ask is still open, you can press again after a moment. |

## When it's empty or wrong

- **No Stream Deck section in Settings.** The plugin is not installed: install it, then return to Watchtower and open **Settings → General**. If it is installed, your Watchtower is too old for the deck: update it.
- **Turn on in Settings** on the deck. The switch is off, or your Watchtower is too old to have it.
- **Open on Mac** on a review, with no reason beside it. The plugin is too old to approve: build and install it again.
- **Not sent** after **Approve.** Look at the review on your Mac. A line above its buttons may say **The Stream Deck did not approve this:** and why:
  - **a comment is not finished.** Save or clear the text you typed, then press **Approve** again. If a Fix comment is still being drafted, wait for it to finish. If you see no comment box, select the passage you were commenting on in the chapter's **Section text** and press **Comment**: your text comes back.
  - **a comment on the document is not finished.** In **Read the spec** (or the open document), select a passage and press **Comment**: your text comes back. Save it or press **Cancel**.
  - **you have an unsent message in the discussion of “…”.** Send or clear it.
  - **a Fix comment could not be saved.** Check the review and press **Approve** on the Mac.
  - **open the review here.** Fix what the review shows first, such as a note that is too long, then press **Approve** on the Mac.
  - No line: check that Watchtower runs from **Applications** and your Mac is unlocked, then try again. The app may also have failed to read the key: open **Settings → General** and read the line under the switch.
- **Allow on Mac** again. The dialog was denied, closed or is still open, or the Stream Deck software restarted. If no dialog appears, turn the switch off and on.
- **Not sent** after an option. Look at the ask on the Mac before you press again: the answer may have been saved. If the ask is still open, check that Watchtower is running from the **Applications** folder and your Mac is unlocked, then press again, or answer through **On Mac**. The app may also have failed to read the key: open **Settings → General** and read the line under the switch.
- **Could not read the key from the Keychain. Turn this off and on again.** Do what it says.
- **Could not save the key in the Keychain.** The switch stays off; the rest of the line says what macOS reported. Try again.
- **No data** on the deck. The plugin could not read from Watchtower; check that Watchtower is installed and has been opened.
- **Sent, but the agent did not get it.** See [A Workbench session or ask is stuck](../troubleshooting/workbench-session-or-ask-stuck.md).

## Related

- [Asks](workbench/asks.md), [Sessions](workbench/sessions.md), [Settings](../reference/settings.md#general)

For developers: [docs/features/stream-deck.md](../../features/stream-deck.md)
