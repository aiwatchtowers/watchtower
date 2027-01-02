# Lists, links and long pastes in the message box

The message box of every chat helps as you type: it continues lists and shows a long link or a long paste as a small chip. This page covers the Mac and the iPhone. The assistant always receives the plain text, never a chip.

## Why use it

You paste a 200-line log under your question. Instead of a wall of text pushing your question off screen, the box shows **Pasted text #1 +200 lines**, and you keep typing.

## How it works

A pasted link longer than 40 characters becomes a chip such as **Link #1: example.com › pull/1169**. A pasted text of 15 lines or 2,000 characters or more becomes **Pasted text #2 +42 lines**. This is the same on every chat, the [Workchat](workbench/workchat.md) included. Text you type, and text from dictation or Services, stays plain.

A chip is only a label in the box. What you send, and what counts against the length limit, is the full text. Chips stay when you switch chats or tabs and are gone after you quit the app.

### A message sent while the assistant answers
<!-- learn
id: chat-composer-queue
title: Send while any assistant answers
text: In a target, Tune or code-question chat, press Send mid-answer: your message waits and goes next.
area: assistant
level: next
kind: tip
since: next
-->

On the Mac you can send in any assistant chat while it answers: a target's **Assistant** tab, Inbox **Tune**, a Watchman goal chat, code questions, **Not clear?**, a spec review thread, the connect assistant and the rest. Your message waits above the field under **Queued · sends when the answer ends**, and waiting messages go one at a time, each after a complete answer. [Chats](ai-chat.md) queue too, but give the message back when you leave the chat; these keep it when you switch screens.

- **Edit** puts a waiting message back in the field. **Remove** (the **x**) drops it together with its files.
- **Stop** (Esc) stops the answer and puts every waiting message back in the field, in order, ahead of what you typed. A failed answer does the same, and nothing is sent.
- With text in the field the round button is Send, so clear it to get **Stop**. In a spec review thread, and in a panel that Esc closes, a small **Stop** stands above the field.
- While messages wait, you can't retry, regenerate, edit an older message or switch versions.

After a restart, the waiting messages of a chat come back as one unsent draft. Their files are gone and quoted passages come back as plain text. Text already back in the field is not kept, and the connect and setup assistants keep nothing.

## Using it
<!-- learn
id: chat-composer-chips
title: Long pastes become chips
text: Paste a long text or link into any chat and it shows as a chip; click it to read or expand it.
area: assistant
level: next
kind: tip
since: 0.32.0
action: nav:chat
-->

**Lists.** In a line that starts with `-`, `*` or `1.`, press Shift+Enter on the Mac (Enter still sends) or Return on the iPhone to start the next item. On an empty item the same key ends the list. On the Mac, Tab and Shift+Tab change the level, and numbers after it count again.

**Chips.** On the Mac, click a paste chip for a popover with the text and **Expand to text**, **Copy** and **Remove**. Hover a link chip for its full address with **Open**. On the iPhone, tap a chip for a sheet with the same buttons. One Backspace removes a chip whole. In Chats, ⌘Z brings it back. In a Workchat, ⌘Z after Backspace on a long-text pill brings back the label only, not the text; use the popover's **Remove** or **Expand to text** instead, whose ⌘Z does restore it. Copy or cut a selection that holds a chip and you get its full text.

**A long message.** The box grows with your text (five lines in a session's chat on the iPhone, six in Chats), then scrolls and keeps the line you are writing in view. On the Mac, in Chats and the Workchat, it grows to about 40 % of the pane.

**Over the limit.** In Chats, on the Mac and the iPhone, Send turns off when the message passes 32,000 characters; the Mac Workchat does not block it. The iPhone's Workchat sends a line of up to 4,000 characters (line breaks count as spaces) and does not send a longer one. If the message is over, quoted replies included, and a paste chip holds long text and the chat takes files, a line above the box offers **Attach Pasted text #N as a file**. Text you typed yourself has no such line: shorten it.

## When it's empty or wrong

- **A paste stayed plain text:** it is under 15 lines and 2,000 characters, or it came from dictation or Services.
- **No Expand to text in a Workchat popover:** the pasted text holds another chip's label, and expanding it would break that chip.
- **A chip came back as plain text:** after you quit and reopen the app, a kept draft returns as the full text.

## Related

- [Voice dictation](voice-dictation.md): the mic in the box's corner starts macOS dictation.
- [Chats](ai-chat.md)
- [Workchat](workbench/workchat.md)
- [Chats on the iPhone](iphone-chat.md)

For developers: docs/features/unified-chat.md
