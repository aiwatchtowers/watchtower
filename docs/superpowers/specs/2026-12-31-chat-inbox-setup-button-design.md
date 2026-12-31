# The Set Up Inbox button in chats (quiet start, Task 8)

Status: approved by the owner (ask #1728). It details §1.6 and promise P9 of `2026-12-27-quiet-start-design.md`; the setup itself is `2026-12-30-inbox-setup-mac-design.md`.

## Why

The owner tells a chat what matters to them. The answer should take those words to the Inbox setup, without the chat changing anything itself.

## What the owner sees

The link is `watchtower-nav://inbox-setup?words=…`.

| Where | What is drawn |
|---|---|
| A chat answer on the Mac | A button **Set Up Inbox** on a line of its own, whatever label the model wrote |
| The link inside a sentence, a list, a quote or a table of an answer | The label stays as plain text, and the button stands under that block |
| A chat answer on the iPhone | The line "Set up the Inbox on your Mac", with no press |
| Inbox cards, memory, artifacts, the owner's own messages | Plain text, as an unknown screen is today |
| A link that cannot be read | Plain text |

A press opens the setup with the words in the field: the first setup while there is none, "What matters to you" in Tune otherwise, also when the link has no words. Words already in the field stay; the new ones go on a new line after them. A press saves no rules and calls no AI.

## Decisions

Numbers start at 110.

| # | Decision | Why |
|---|---|---|
| C110 | The button has one fixed name and its own line, and an answer has one button, for its last link | The label is written by the model; the button must say what it does. A second button would be the model's mistake |
| C111 | Only an answer's text in a chat draws it, a workbench session's feed included; a chat whose links open code (a code question, an ask) does not | Cards, memory and documents carry other people's text |
| C112 | The main chat's and the target chat's rules teach it, not "every chat surface" of §1.6: no other embedded chat (an idea, a thread, a meeting, code, an automation, Tune) does | Each of those is about one thing of its own, and Tune is already beside the setup |
| C113 | Without words the link opens Tune when the Inbox is set up | §1.6. The usual Inbox would look as if the button did nothing |

## The words

The model writes them, possibly after reading somebody else's text, so `NavLink.inboxSetupWords(from:)` cleans them:

- `""` without the parameter; nil for another host, another or a repeated parameter, a path, a fragment, a user, a port or broken percent-encoding.
- A line break or a tab becomes a space. Control, direction, zero-width, tag and other invisible characters are removed; the joiners and variation selectors that emoji and some scripts need stay after a visible character, two in a row at most.
- What the model left unencoded in the link (a letter of another script, a quote, a "%", a channel's "#") is encoded before the link is read. An unencoded "&" starts another parameter, so that link is refused.
- At most 1,000 characters, counted in Unicode scalars and cut between whole characters, so stacked marks cannot get around the limit.

## Approaches

| Approach | Trade-off |
|---|---|
| **Take the link out of an answer's blocks and draw the button after them (chosen)** | One shared function for the Mac and the iPhone. The general link gate stays as it is, so no other screen changes |
| Allow the link in the general link gate and style it as a button inside text | Smaller, but every Markdown view in the main window would open it, and a native text run cannot hold a real button |
| A new kind of message part made by the Go engine | Cleanest wire, but a wire change for both apps for one link |

## Known limit

Somebody else's text can lead the model, a coding agent in a workbench session too, to offer the button. The rules still change only after the owner's press, their look at the words, Set Up Inbox and Looks Right.

## Not in this work

The user guide (T20a), a button that opens the Mac's setup from the iPhone.
