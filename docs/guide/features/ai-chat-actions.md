# Writing and changing things from Chats

The assistant in [Chats](ai-chat.md) can do more than answer: it can create a task, comment on a Jira issue, send a Slack message, edit a Confluence page or draft an automation. Most wait for your approval first.

## Why use it

"Tell #ops the deploy is done" or "move PROJ-123 to In Review" takes one sentence instead of a trip through three apps. You see what will happen first, and can change the text.

## How it works
<!-- learn
id: actions-approve-proposals
title: Let the chat do it, you approve
text: Ask the chat to make a task or comment on an issue; it shows a card and acts only when you press **Approve**.
area: assistant
level: basics
kind: feature
since: 0.24.0
action: chat:Make a target to follow up on the release notes by Friday
-->

<!-- learn
id: actions-every-chat
title: Act from any assistant chat
text: Inbox Tune and idea, track, meeting and review chats can propose a task, a Jira issue or a Slack message.
area: assistant
level: next
kind: feature
since: 0.30.0
-->

<!-- learn
id: actions-run-without-approval
title: Skip approval for safe tools
text: In **Settings → Profile → Assistant tools**, tick **Run without approval in:** for tools you trust.
area: assistant
level: power
kind: tip
since: 0.24.0
-->

**A proposal, not an action.** A write tool never acts by itself: it records a proposal and shows a card saying what it wants to do and why. **Approve** runs it once; **Reject** discards it.

A failed card offers **Retry** or **Reject**; a done one links its result. An ended reply folds answered cards into **Worked**. A card closed by a workbench merge has no **Retry**: ask the chat again. Proposals of an interrupted reply gather at the bottom; those from reactions, automations or a terminal wait in the Inbox.

**What needs a click.** Anything that writes outside your Mac always waits for Approve: every Jira and Linear tool, Slack send, Confluence edits. Three tools, `create_idea`, `remind_me` and (main chat only) `artifact_edit`, run at once by default and show what they did. **Settings → Profile → Assistant tools** lists every write tool with **Run without approval in:** checkboxes per place it is offered. External tools stay locked.

**Where each tool works.** The main chat, a target's chat, the automation editor and Inbox Tune offer the same tools; Inbox Tune adds recipe edits and folder moves. A target's chat still edits its own target through task cards. Slack send also works from a workbench terminal and automations. Meeting, track, idea, **Not clear?**, spec review and reviewer chats propose too, on a card or in **Needs approval**. In a chat that reads a folder only Claude has the tools: other providers answer without them, and the composer says commands and file edits need Claude.

## Using it

### Send a Slack message
<!-- learn
id: actions-slack-send
title: Send a Slack message from chat
text: Say "tell #ops the deploy is done": the chat drafts it in your style and sends only after **Approve & send**.
area: assistant
level: next
kind: feature
since: 0.24.0
action: nav:chat
requires: source:slack
-->

1. Ask: "tell #ops the deploy is done", "reply in this thread: <link>", "DM Alice that I'll be late".
2. The assistant reads your writing style first (the one **Settings → Profile** builds from your own messages), then shows a card with the recipient ("To: #ops in Acme") and the text in an editable box.
3. Edit if you like ("Edited — Approve sends your version"), then **Approve & send**. The message goes out as you, from your Slack account.
4. If the channel exists in several workspaces, pick one in **Send from**; Approve stays off until you do.

**Approve all** under a reply skips Slack messages (send each with its own **Approve & send**, so your edits go with it), artifact edits, Watchman's proposals, and connector and built-in tool calls. Only synced channels and people can be addressed. **Retry** after a failure first checks whether the message reached Slack and posts only if it did not.

### Edit a Confluence page
<!-- learn
id: actions-confluence-edit
title: Edit a Confluence page
text: Ask the chat to rewrite a section of a page; you see a word-by-word diff and **Approve** saves a new version.
area: assistant
level: power
kind: feature
since: 0.24.0
action: nav:chat
requires: source:confluence
-->

1. Ask the assistant to read a page (by link, id or exact title) and change a passage or rewrite a section.
2. The card shows a word-by-word diff: removed words struck through, added words in green.
3. **Approve** saves it as a new version, "Edited via Watchtower". The page is written only if nobody changed it since the preview; otherwise the card fails with "the page was edited after the preview" and nothing is written. Ask for a fresh edit.

Everything else stays byte for byte as it was. A block whose formatting a chat edit cannot carry (an aligned paragraph, a table with column widths, a titled code block) is refused rather than flattened.

### Organise your targets
<!-- learn
id: actions-personal-targets
title: Sort your targets from chat
text: Ask the chat to put related targets under one parent; each change waits for your **Approve**.
area: assistant
level: next
kind: feature
since: next
action: nav:chat
-->

1. Ask: "put my hiring targets under one parent". It can create, nest, move, rename, change, close and delete your personal [targets](targets.md).
2. Check each card and press **Approve**, or **Approve all** under the reply on your Mac.

The limits:

- A chat tied to a workbench sees only that board. Use the main chat.
- To delete a parent you emptied, approve the moves first.
- A list over 200 targets is read in parts.
- A card fails if, while it waited, you edited a field it changes, moved a target it moves, changed the sub-targets of one it deletes, or deleted its target. **Retry** will not help: ask for a new proposal.
- A very long card can be approved only on your Mac.

### Draft an automation

Describe the routine ("every weekday at 9, summarise the mail that needs a reply"). The assistant drafts a recipe, dry-runs it and shows what it would have done. Then it proposes **Save automation <name>**, with **Show the whole recipe**. Approving saves and confirms it.

A new recipe stays off until you turn it on in the Automations tab. See [Automations](automations.md).

### claude.ai connectors
<!-- learn
id: actions-claude-ai-connectors
title: Use your claude.ai connectors
text: On Claude the chat can use your claude.ai connectors; manage them in **Settings → Profile → claude.ai tools**.
area: assistant
level: power
kind: feature
since: 0.24.0
-->

On the Claude provider, the main chat can also use the connectors of your claude.ai account. Reading through one is a step in the reply. A write through one waits for your Approve like every other external tool; the one exception is a private Claude Docs doc the chat made itself.

1. Open **Settings → Profile → claude.ai tools**. The list fills in once a main chat on the Claude provider has started.
2. Turn **Connectors** off to stop them all, or switch one connector off.
3. For a connector shown **Not connected**, click **Connect on claude.ai** and connect it there.

A switch applies to the next reply: idle chats restart, and a reply already running keeps the tools it started with.

To write through a connector (send a mail, post a message), the reply shows an orange **Waiting for your approval** step and a card below it naming the connector and the tool, with the exact input it will send:

1. Read the input. You can edit it in the box; it must stay a JSON object ("Edited — Approve sends your version").
2. **Approve** sends it once, from the chat that asked. **Reject** cancels it and the chat says nothing was sent.
3. Answer within 15 minutes. After that the call is cancelled ("Cancelled — not approved in time"). **Stop** on the reply cancels it too ("Cancelled — chat stopped").

The card works only while that reply runs, and waits in the Inbox meanwhile. These cards have no **Retry** and are not part of **Approve all**.

## When it's empty or wrong

- **The send fails with "sign in again to grant send".** Your Slack workspace was connected before send existed. Click **Reconnect Slack** on the card, approve Slack's page in the browser, then **Retry**. If your workspace has its own Watchtower app, Watchtower opens **Connections → Slack**: connect there (or paste your workspace's connect link), then click **Retry**.
- **The assistant says it cannot edit Confluence.** The site needs **Allow editing** in its **Confluence** section on **Connections → Jira → Accounts**. If Confluence sync is off, that section says "Confluence sync is turned off"; click its **Enable** button first.
- **An archived page.** It can be read but not edited; restore it in Confluence first.
- **A Confluence card says the edit "may have been saved".** The page moved one version but not to this edit. Ask the assistant to read the page again first.
- **A connector card says "Chat session ended".** The chat stopped, quit or restarted before the call ran, so nothing was sent. Ask again.
- **A connector card says "Chat session ended — outcome unknown".** The chat ended while the call was running. Check the connector to see whether it ran. The card stays on the Inbox badge until you click **Dismiss**, which appears once the chat starts again.
- **The chat says a connector is switched off or not connected.** Turn it on, or click **Connect on claude.ai**, in **Settings → Profile → claude.ai tools**, then ask again.
- **A chat offers no proposals.** You are in a draft-only chat. Use the main chat or the target's chat.

## Related

- [Chats](ai-chat.md)
- [Quick Connections](quick-connections.md): other tools the chat can read from
- [Automations](automations.md)

For developers: [docs/features/agent-actions.md](../../features/agent-actions.md), [docs/features/slack-send.md](../../features/slack-send.md), [docs/features/confluence-page-editing.md](../../features/confluence-page-editing.md)
