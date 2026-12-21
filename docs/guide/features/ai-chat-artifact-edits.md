# Artifact edits by passages in Chats

In the main chat, the assistant can change a part of an artifact by replacing exact pieces of its text instead of writing the whole artifact again. This page covers the card it leaves, its approvals, and what happens when you edit at the same time.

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

## When it's empty or wrong

- **The edit says "changed since".** Someone made a newer version. Ask the chat again.
- **A comment is missing.** A comment on a version that is not on the branch you see stays hidden until you return to that answer.

## Related

- [Artifacts in Chats](ai-chat-artifacts.md)
- [Writing, Slack send, Confluence and automations from the chat](ai-chat-actions.md)

For developers: [docs/features/unified-chat.md](../../features/unified-chat.md)
