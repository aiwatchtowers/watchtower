# Helpers and waiting chats in Chats

On the Mac, the main chat shows the short helpers an answer sends out, and its left panel lists the chats that wait for your approval. This page covers both, and what "Asked by" on an approval means.

## Why use it

You ask for a long comparison and walk away. The panel has a **WAITING FOR YOU** card for that chat: a helper wants to send something. You open the chat, approve, and the answer goes on.

## How it works

**Helpers.** On Claude, in the main chat, the assistant may send short helpers to work on part of an answer. Other providers, other chats and the iPhone show none. A helper has no **Stop** of its own: **Stop** on the answer stops its helpers too. Its view is read-only: you write in the chat itself.

**Approvals.** A helper may ask for approval, and its proposal is a card in the chat, not in the helper's view. The card ends with **Asked by** and the helper's task. In the Inbox such a proposal is titled by the first line of its reason, never by that task line.

**The left panel.** It is open until you hide it, 300 pt wide; drag its edge to resize it between 200 and 480 pt. In a narrow window it is drawn narrower and your width is kept. Under 240 pt a row drops its project name. **WAITING FOR YOU** comes first, only while something waits, the oldest wait first. A chat that waits is listed there and nowhere else.

## Using it

**Read a helper**
1. A line over the message box says what the answer does now, with its working helpers and its time. The chevron opens the steps, and the helpers button lists working helpers first and finished ones folded below.
2. Click a helper, or its **Agent** step in the answer. A failed helper shows its reason.
3. **‹**, **Back** or **Esc** returns to the chat. **⌘/** closes an open helper too and puts the cursor in the message box.

**Approve a helper's request.** The helper's view says **Waiting for your approval in the chat**. Press **Show**: it takes you to the end of the chat, where the approval card normally is. With many proposals under the answer you may have to scroll up a little.

**Use the waiting card.** It shows the title, what waits, how long, and **Open**. It never approves or rejects: you decide on the proposal's own card in the chat. A chat that answers with helpers shows a count ("2 helpers working"), then its artifacts ("3 artifacts"); zero is not drawn.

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
