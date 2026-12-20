# Chats

The **Chats** tab is the assistant you talk to about your work: it searches what Watchtower has synced, keeps long conversations organized, takes files, and returns documents. It can propose changes, but only [you approve them](ai-chat-actions.md).

## Why use it

You ask "what did we decide about the payments rollout?" and get an answer drawn from Slack, mail, Jira, meetings and digests, with the sources one click away. Nothing is pre-loaded; the assistant looks it up.

## How it works
<!-- learn
id: chat-ask-your-work
title: Ask about your work
text: Ask **Chats** a question and it searches Slack, mail, Jira and meetings, with **Sources** one click away.
area: assistant
level: basics
kind: feature
since: 0.24.0
action: chat:What did we decide this week, and where was it said?
done_when: chat.used
-->

<!-- learn
id: chat-provider-choice
title: Pick the provider for a chat
text: New chats use **Preferred + reserve · Auto**; pick **Only Claude** or **Only Codex** in the composer's pill to pin one.
replaces: [chat-pick-provider]
changed: New chats follow your preferred provider and move to the reserve at its limit.
area: assistant
level: next
kind: tip
since: 0.27.0
action: nav:chat
-->

<!-- learn
id: chat-web-search
title: Search the web from the chat
text: On Claude or Codex, ask about public docs, products or news; the pages show under **Web** in **Sources**.
area: assistant
level: next
kind: feature
since: 0.27.0
action: chat:What changed in the latest macOS release?
-->

<!-- learn
id: chat-earlier-in-long-chat
title: Pick up where a long chat began
text: In a long chat, ask about something said or made early on; the assistant reopens it from the same chat.
area: assistant
level: next
kind: tip
since: 0.28.4
action: nav:chat
-->

<!-- learn
id: chat-ask-about-watchtower
title: Ask how Watchtower works
text: Ask the chat about any Watchtower feature: it answers from this guide and links the section and the screen.
area: assistant
level: basics
kind: tip
since: 0.24.0
action: chat:How do I make an automation that runs every Monday?
-->

**Where answers come from.** The assistant searches what Watchtower synced and indexed (Slack, mail, Jira with comments, calendar, transcripts and recaps, digests, decisions, ideas). That search follows the Knowledge search feature switch. Each answer folds its steps into "Worked for 12s · 4 steps"; a line below it opens the **Sources** panel.

**The web.** On Claude and Codex the assistant can search the public web and lists each page under **Web** in **Sources**. Your private data never goes into a search, and a link you give is never fetched; Codex's search index can miss a recent page. Ollama has no web search. Web addresses in answers are links.

**Providers.** Choose **Preferred + reserve · Auto** or **Only** a provider. See [limits, pins and recovery](../concepts/ai-providers-and-cost.md#a-reserve-provider-for-quota-limits).

**Warm sessions.** Up to three conversations, Mac and [iPhone](iphone-chat.md) together, keep a live assistant for ten idle minutes, so replies start fast; a fourth waits, no running reply cut off. A reply keeps running when the background service restarts; quitting the app ends it.

**Long chats.** The assistant sees only a long chat's newest part; in the main chat, the target chat and the automation editor it rereads its earlier messages and artifacts when you ask.

**Memory.** When the Memory feature's **Chat surface** switch is on, the assistant starts each chat with a short map of what it remembers and can look things up. See [Memory](memory.md).

**Other assistant chats.** The same chat appears in a target's **Assistant** tab, a track, idea, decision, recording or automation, and the setup assistant in Settings, without attachments, @-mentions or branches. All but the setup assistant act through proposals; on Codex, one that reads a folder only reads. At most three replies across all of them run at once; a fourth shows **Queued**.

**Questions about Watchtower itself.** The assistant searches this guide and links the section it used. An answer can link a screen shown in your sidebar, such as **Inbox**; the link opens that tab.

Messages sent from the ⌘/ panel tell the assistant your tab and item; that note is never stored.

## Using it
<!-- learn
id: chat-mentions-and-skills
title: Point the chat with @ and /
text: Type `@` to name a person, channel, issue or target, or `/` at the start to load one of your skills.
area: assistant
level: next
kind: tip
since: 0.24.0
action: nav:chat
-->

<!-- learn
id: chat-attach-files
title: Attach files and screenshots
text: Drop a file on the chat or press ⌘V on a screenshot, and the assistant reads it with your question.
area: assistant
level: basics
kind: feature
since: 0.24.0
action: nav:chat
-->

<!-- learn
id: chat-search-chats
title: Find an old conversation
text: Press ⌘K in **Chats** to search the text of every message you and the assistant wrote.
area: assistant
level: next
kind: shortcut
since: 0.24.0
action: hotkey:search-chats
-->

<!-- learn
id: chat-codex-images
title: Show Codex an image
text: On Codex, attach a screenshot or photo to a message and ask about it; PDFs still need Claude.
area: assistant
level: next
kind: tip
since: 0.27.0
action: nav:chat
-->

<!-- learn
id: chat-queue-while-answering
title: Send while the assistant answers
text: Press Send while the assistant answers: your message queues above the field and goes when the answer ends.
area: assistant
level: next
kind: tip
since: 0.30.1
action: nav:chat
-->

1. Open **Chats**. A start page offers a composer, starter prompts and your recent chats beside [the Chats panel](#the-chats-panel). If you left a chat less than two hours ago, the tab reopens it instead. A chat with a reply running, or an unsent draft or file, always reopens.
2. Type and press Enter (Shift+Enter adds a line). **Stop** (Esc) keeps what was written and offers **Continue**. **Edit** your message or **Regenerate** a reply on hover; every version is kept. Sent mid-answer, a message queues above the field until the answer ends; **Stop**, a failure or leaving the chat returns it.
3. Type `@` to point at a person, Slack channel, Jira issue, target or track. Type `/` at the start to load one of your enabled skills.
4. Attach files with the paperclip, drag and drop, or ⌘V: images (PNG, JPEG, GIF, WebP) up to 5 MB, PDFs up to 32 MB, text-like files up to 256 KB, 30 MB per message. Files are deleted with their chat.
5. ⌘V attaches copied files, screenshots, images or PDFs; other images become PNGs, shrunk if over 5 MB. A long text paste becomes a chip ([lists, link and paste chips](ai-chat-composer.md)).
6. **New chat** is ⌘N; ⌘K searches the text of every message. Right-click a chat to rename, pin, move to a project, archive or delete. A title comes after the first reply; one you set is kept.

### The Chats panel
<!-- learn
id: chat-panel-read-state
title: See which chats have new answers
text: In **Chats**, a bold title and filled dot mark an unread answer; hover a chat and ✕ deletes it, with Undo.
area: assistant
level: next
kind: tip
since: 0.26.0
action: nav:chat
-->

Each chat has a dot and two lines: its title and the start of the last answer with its age (in **All chats**, a project chat starts with its project). The dot is a pulsing accent while the answer is written, a filled accent with a bold title for an unread answer, and a grey ring once read. A chat that waits for you is a card, no dot.

Chats are grouped as **WAITING FOR YOU** (while one waits), **PINNED**, **RECENT** (7 days) and **▸ N older** (folded). See [helpers](ai-chat-helpers.md).

The header reads **All chats ⌄**, or **‹ 📁 Project ⌄** inside a project, with **+** for a new chat; its menu switches projects (see [Chat projects](ai-chat-projects.md)). **⌘[** goes back to All chats.

Hover a chat and press **✕** to delete it at once; **Undo** (⌘Z) stays for 5 seconds. An answering or waiting chat has no ✕; **Delete…** in the right-click menu asks first. In the panel, **↑/↓** move, **Return** opens, **⌘⌫** deletes and **⌘1–⌘9** open the first nine chats.

### Asking from any tab
<!-- learn
id: chat-ask-from-any-tab
title: Ask from any tab
text: Press ⌘/ on any tab to open the chat as a panel over it; it knows which tab you are on.
area: assistant
level: basics
kind: shortcut
since: 0.24.0
action: hotkey:help
-->

Press **⌘/** (**Help** → **Ask Watchtower…**) on any tab to open the same chat as a panel over it. It continues the conversation selected in the **Chats** tab; messages show in both places. **New** starts a fresh conversation, and **Open in Chats** switches to the tab on this conversation.

**Esc** stops a running answer; a second **Esc** closes the panel. In the **Chats** tab, **⌘/** puts the cursor in the message box; in a Workbench **Files** editor it still toggles a comment.

### Artifacts

Documents, tables, drafts, events, code and HTML pages open in the artifact panel beside the chat, where you edit, comment, export or present them. On the Claude provider you can ask for a page, deck or doc on claude.ai instead. See [Artifacts in Chats](ai-chat-artifacts.md).

### Ask about a passage
<!-- learn
id: chat-quote-passage
title: Ask about one passage
text: Select part of an answer and click **Ask about this**: it joins your next message as a quote.
area: assistant
level: next
kind: tip
since: 0.24.0
action: nav:chat
-->

<!-- learn
id: chat-copy-table
title: Copy a table from an answer
text: Select across paragraphs or a whole table in an answer and ⌘C copies it as plain text, tabs between cells.
area: assistant
level: power
kind: tip
since: 0.25.0
action: nav:chat
-->

Select a passage of a finished answer and click **Ask about this**: it joins the quotes above the message box. Quotes go out with your next message, each with an optional comment.

A selection can span an answer's paragraphs, headings and lists, up to the next code block or table. A table is selected whole, with tabs between cells, and ⌘C copies it as plain text.

### Question cards

When your request can be read two ways, the assistant asks with a card of one to four questions. Pick an option, or write your own in the **Other…** field, then **Send answers**. A card can be answered on the latest reply only.

## When it's empty or wrong

- **Chat is not ready.** **Chat is starting…** shows while the background service starts on its own. After 10 seconds without it: **Chat is unavailable — Watchtower's background service is not running**; press **Retry**. If you stopped it yourself: **Chat needs Watchtower's background service, which is stopped**; press **Start** (nothing restarts it silently). Your draft stays and Send is off meanwhile.
- **A reply fails.** Your message stays. After a started-turn limit, **Review actions** opens saved actions; send a new message after checking. Other errors may offer **Retry**.
- **Answers miss recent items.** The assistant sees only synced data. Check **Connections**, or see [Search and knowledge](search-and-knowledge.md).
- **An attachment is refused.** It is over the size cap, or the provider can't read that type (Codex: no PDFs; Ollama: no images or PDFs); the reason shows under the field.
- **A project edit seems ignored.** A reply being written finishes first; the change applies from the next message.

Provider not signed in? See [The Claude or Codex tool is not found or not signed in](../troubleshooting/ai-tool-not-found-or-not-signed-in.md).

## Related

- [Writing, Slack send, Confluence and automations from the chat](ai-chat-actions.md)
- [Artifacts in Chats](ai-chat-artifacts.md)
- [Chat projects](ai-chat-projects.md)
- [Memory](memory.md)
- [Quick Connections](quick-connections.md)
- [Agent browser](workbench/agent-browser.md): browse sites you allow

For developers: [docs/features/chat-redesign.md](../../features/chat-redesign.md), [docs/features/embedded-chat.md](../../features/embedded-chat.md)
