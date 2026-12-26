# How an artifact changes in Chats

An artifact changes as the assistant writes a new version, or, in the main chat, replaces exact pieces of its text instead of writing the whole artifact again. This page covers watching a version being written, comparing versions, the card an edit by passages leaves, its approvals, and what happens when you edit at the same time.

## Why use it

You ask for the third paragraph of a 20-page plan to be shorter. The assistant changes that paragraph only, so the answer is quick and the rest of the plan is untouched.

## How it works

Under the answer a card reads "Updated · v4 · 2 passages changed" with **Open**; an answer that stopped says "Updated · v4 · answer stopped". All the changes one answer makes to an artifact while it runs are one new version, unless you edit it, comment on it or add it to Knowledge meanwhile. An edit you approve after the answer ended is always a new version. For a new artifact or a near-total rewrite the assistant still writes the whole text.

Edits apply at once by default. To approve each one, untick **Run without approval in:** for the artifact edit in **Settings → Profile → Assistant tools**; its card then shows the exact passages, and you approve them word for word. **Approve all** skips it. On the iPhone, in its Inbox and in the chat there, a long edit (about 4000 characters with its wrapping) is shown clipped and has no **Approve**: approve it on the Mac.

If the artifact changed first (you saved a version, or a later answer made one), the edit is refused, and a refused edit never waits on you. While the answer still runs, the assistant normally reads the new version and tries again. If you approve later, the edit fails with "changed since v3, read v5" and nothing restarts the assistant. The opened row then says "Ask the chat to edit the artifact again."

## Using it
<!-- learn
id: artifact-edits-passages
title: Ask for a change to one passage
text: Ask the chat to change one part of an artifact; **Open** on the "Updated" card shows the new version.
area: assistant
level: next
kind: tip
since: 0.35.0
action: nav:chat
-->

1. Ask for the change in the chat that holds the artifact. Open the artifact from its card.
2. If you edit it yourself while a new version lands, a line reads "v5 appeared while you were editing" (or "v5 was changed while you were editing"). **Save mine** saves your text as the next version, **See v5** shows the new one and keeps your draft, and **Back to my edit** returns to it.
3. An unsaved draft is kept while you move around the app, but it does not survive quitting it.

The panel opens by itself only for an artifact you watch being written, and never replaces a panel where you have an edit open. A finished artifact, and an edit by passages, update a panel that is already open; to see them, click their card.

### While the assistant writes an artifact
<!-- learn
id: artifacts-writing-progress
title: Watch an artifact being written
text: Click an artifact's card while the assistant writes it to see its size grow, or **Show source** for the text.
area: assistant
level: next
kind: feature
since: 0.34.0
action: nav:chat
-->

Its card in the chat shows a spinner and the size written so far; in the main chat on the Mac, click it to open the panel. A first version shows a placeholder, with **Show source** for the text so far.

A new version is written behind the one you see: a banner reads **Writing v4… · 34 KB**, and **Updated to v4** shows for a moment when it lands. If you look at an older version when a newer one lands, the version you chose stays and a line reads **v5 is ready** with **Show**.

If the answer stops before it ends, the panel says the new version holds what was written so far; if the answer fails, it says the version you see is unchanged.

**✕** closes the panel, and so does **Esc** while you are in it; it stays closed for the rest of that answer. If you open another artifact meanwhile, that one stays on screen and the new one waits in the list; the next answer opens what it writes again.

### Compare versions with Show changes
<!-- learn
id: artifact-edits-show-changes
title: See what changed in an artifact
text: Press **Show changes** under an artifact to compare it with the version before, line by line.
area: assistant
level: next
kind: feature
since: 0.35.1
action: nav:chat
-->

**Show changes** under an artifact compares the version you see with the one before it in the answers you see. Removed lines have a **−**, added lines a **+**, and the changed words in them stand out; a table is compared row by row, and a message with its address too (To, Cc and Subject, or the Slack channel and the link or thread it opens). Press it again to get the text back. A first version, an HTML page and an event have no such button, and it goes away while you edit.

## When it's empty or wrong

- **The edit says "changed since".** Someone made a newer version. Ask the chat again.
- **The size stops growing and shows a + while the assistant is still writing.** The live preview stops at a size limit; the full version appears when the answer ends.
- **A comment is missing.** A comment on a version that is not on the branch you see stays hidden until you return to that answer.

## Related

- [Artifacts in Chats](ai-chat-artifacts.md)
- [Writing, Slack send, Confluence and automations from the chat](ai-chat-actions.md)

For developers: [docs/features/unified-chat.md](../../features/unified-chat.md)
