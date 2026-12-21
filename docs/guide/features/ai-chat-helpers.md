# Helpers and waiting chats in Chats

On the Mac, the main chat shows the short helpers an answer sends out, and its left panel lists the chats that wait for your approval. This page covers both, and what "Asked by" on an approval means.

## Why use it

You ask for a long comparison and walk away. The panel has a **WAITING FOR YOU** card for that chat: a helper wants to send something. You open the chat, approve, and the answer goes on.

## How it works

**Helpers.** On Claude, in the main chat, the assistant may send short helpers to work on part of an answer. Other providers, other chats and the iPhone show none. A helper has no **Stop** of its own: **Stop** on the answer stops its helpers too. Its view is read-only: you write in the chat itself.

**Approvals.** A helper may ask for approval, and its proposal is a card in the chat, not in the helper's view. When a helper makes a claude.ai connector call or a built-in tool call, its reason ends with an **Asked by** line naming the helper's task. A helper's request to use the agent browser has the line too, unless Watchtower cannot tell which helper asked. The chat's own calls and Watchtower's own write tools have none. In the iPhone Inbox list the row is titled by the first line of the reason (the tool's name when there is none), never by the **Asked by** line; the opened card is headed by the tool. A connector call's card shows the whole reason in italics under its body; a built-in tool's card adds only the **Asked by** line. The Mac Inbox row shows the tool and what it does.

**The left panel.** It is open until you hide it, 300 pt wide; drag its edge to resize it between 200 and 480 pt. In a narrow window it is drawn narrower and your width is kept. Under 240 pt a row drops its project name. **WAITING FOR YOU** comes first, only while something waits, the oldest wait first. A chat that waits is a card there and nowhere else, with no dot.

## Using it
<!-- learn
id: helpers-waiting-card
title: Answer a waiting chat from the panel
text: A chat that needs approval is a card in the left panel; **Open** opens it, and the approval card is near the end.
area: assistant
level: next
kind: tip
since: 0.35.0
action: nav:chat
-->
<!-- learn
id: helpers-read-work
title: See what a chat's helper does
text: While the chat answers on Claude, open the helpers list over the message box and click a helper to read its work.
area: assistant
level: next
kind: feature
since: 0.35.0
action: nav:chat
-->

**Read a helper**
1. A line over the message box says what the answer does now, with its working helpers and its time. The chevron opens the steps, and the helpers button lists working helpers first, then the finished ones, folded while any still works.
2. Click a helper, or its **Agent** step in the answer. A failed helper shows its reason; when you quit the app it says "the chat stopped before it finished".
3. A very long helper keeps its first steps and says "N events not shown" for the later ones. **‹** before the chat's title, or **Esc**, returns to the chat. **⌘/** closes an open helper too and puts the cursor in the message box.

**Approve a helper's request.** The helper's view says **Waiting for your approval in the chat**. Press **Show**: it takes you to the end of the chat, where the approval card normally is. With many proposals under the answer you may have to scroll up a little.

**Use the waiting card.** It shows the title, what waits, how long, and **Open**, which opens the chat; you may have to scroll to the approval card. It never approves or rejects: you decide on the proposal's own card in the chat. The header reads **WAITING FOR YOU · 2**: the number of cards, that is chats.

**Counts.** An ordinary row can show small numbers after its title: an icon and the number of helpers working, then of artifacts. Hover one to read "2 helpers working" or "3 artifacts". Zero is not drawn, and a waiting card has none.

While the pointer is over the panel, rows hold still. A card you answered elsewhere says **Answered** until the pointer leaves, and a new chat appears then. Titles, counts and a deleted chat update at once.

## When it's empty or wrong

- **No helper line.** Helpers exist only in the main chat on Claude. Codex and Ollama chats, a target's or other embedded chat, and the iPhone do not show them.
- **Show does not land on the card.** Scroll up a little: several proposals under one answer push it above the window.
- **No counts in the panel.** An older background service sends none, and a waiting card then names the tool and has no age.

## Related

- [Chats](ai-chat.md)
- [Writing, Slack send, Confluence and automations from the chat](ai-chat-actions.md)
- [Artifacts in Chats](ai-chat-artifacts.md)

For developers: [docs/features/unified-chat.md](../../features/unified-chat.md)
