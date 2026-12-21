# Artifacts in Chats

When the assistant writes something you will copy, send or keep, such as a document, table, email or Slack draft, event, code or an HTML page, it opens in the artifact panel instead of the chat. This page is for anyone working with those drafts in [Chats](ai-chat.md).

## Why use it

You ask for a follow-up email after a meeting. The draft lands in the panel, you comment on one sentence, the assistant revises it, and **Open in Gmail** gives you the ready compose window.

## How it works

Each change is a new version of the same artifact; the earlier ones stay. Drafts are never sent by Watchtower: you send, post or schedule them yourself. An HTML page runs with no internet access; a web link in it opens in your browser when you click it.

## Using it

### Artifacts
<!-- learn
id: artifacts-list
title: Find every artifact of a chat
text: Press **N artifacts** at the top of a chat to list its documents, tables, drafts and pages, newest first.
area: assistant
level: next
kind: feature
since: 0.34.0
action: nav:chat
-->

<!-- learn
id: artifacts-comment
title: Comment on a draft to revise it
text: Select a passage in an artifact, choose **Comment**, then **Send N comments** and the assistant writes a new version.
area: assistant
level: next
kind: tip
since: 0.24.0
action: nav:chat
-->

<!-- learn
id: artifacts-open-in-gmail
title: Turn a draft into a ready email
text: Ask for a follow-up email; the draft opens beside the chat and **Open in Gmail** gives you the compose window.
area: assistant
level: next
kind: feature
since: 0.24.0
action: chat:Draft a follow-up email for my last meeting
-->

<!-- learn
id: artifacts-present-html
title: Present a deck from the chat
text: Ask for a slide deck as an HTML page, then press **Present** to show it full screen.
area: assistant
level: power
kind: feature
since: 0.24.0
action: nav:chat
-->

<!-- learn
id: artifacts-html-links-open
title: Open links from an HTML page
text: Click a web link in an HTML page in the chat and it opens in your browser.
area: assistant
level: next
kind: tip
since: 0.30.1
action: nav:chat
-->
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

A document, table, email or Slack draft, event, code or HTML page opens in the artifact panel instead of the chat. Each change is a new version; you can edit it, copy it, or export it to a file (the extension follows the kind, for example .md, .csv or a language's extension for code).

The button at the top right of the Chats tab tells how many artifacts the chat has, such as **4 artifacts**. Press it for the list, newest first: each row names the artifact, its kind and version, and says when you edited it or the last answer changed it. Click a row to open it, and **‹ All 4** to go back. Press the button again while the list shows to close the panel.

The panel has the tabs **Artifacts**, **Sources** (what an answer used) and, once the chat has an [agent's browser](workbench/agent-browser.md), **Browser**. It stays open or closed as you left it, also after a restart; each chat comes back to the artifact you had open there. An edit you did not save waits when you leave it for the list, another tab or another chat. If the browser opens while you edit, it opens behind its tab and leaves the editor in front.

The list and the panel show the answers you see. Switch to another answer with **‹ ›**, and the list changes with it. If that answer does not have the artifact you were editing, the edit is kept with the other answer: a line in the list says so, until you go back to it.

While the assistant writes an artifact, its card in the chat shows a spinner and the size written so far; in the main chat on the Mac, click it to open the panel. A new version is written behind the one you see: a banner reads **Writing v4… · 34 KB**, and **Updated to v4** shows for a moment when it lands. If the answer stops before it ends, the panel says the new version holds what was written so far; if the answer fails, it says the version you see is unchanged. A first version shows a placeholder, with **Show source** for the text so far. **✕** closes the panel, and so does **Esc** while you are in it; it stays closed for the rest of that answer. If you open another artifact meanwhile, that one stays on screen and the new one waits in the list; the next answer opens what it writes again. If you look at an older version when a newer one lands, the version you chose stays and a line reads **v5 is ready** with **Show**.

**Show changes** under an artifact compares the version you see with the one before it in the answers you see. Removed lines have a **−**, added lines a **+**, and the changed words in them stand out; a table is compared row by row, and a message with its address too (To, Cc and Subject, or the Slack channel and the link or thread it opens). Press it again to get the text back. A first version, an HTML page and an event have no such button, and it goes away while you edit.

In the main chat the assistant also changes an artifact by passages, and a card under the answer says so. [Edits by passages, their approvals and the conflict line](ai-chat-artifact-edits.md) have their own page.

Select a passage and choose **Comment** to leave a note. Notes stay drafts until you click **Send N comments**, which sends them together; the assistant answers with a new version.

An HTML page, such as a slide deck, shows rendered in the panel once it is fully written. Click the page, then use the arrow keys to page through a deck. **Present** opens it full screen (Esc leaves), **Open in Window** opens a big window, and **Reload** starts it over. The page runs with no internet access at all, so ask for one self-contained file. Clicking a web link in it (such as a Jira or Confluence link) opens that link in your browser; the page itself cannot open anything on its own, and pressing Enter on a link does not open it. A page can still place a link anywhere, even under the whole page, so a click can open a link the page chose. It stays in Watchtower: there is no browser button, because a page written from your synced messages must not be able to send them anywhere. To keep or share it, use **Export…** to save the `.html` file. HTML pages take no passage comments.

Drafts are never sent by Watchtower. An email opens in Gmail compose (**Open in Gmail**) or **Open in Mail**, a Slack draft is copied with its channel opened, and an event opens Google Calendar's new-event page.

### Printing, PDF and Word
<!-- learn
id: artifacts-print-pdf-word
title: Print a document or save it as PDF
text: Press **Print…** on a document or HTML artifact; the print panel's **PDF** menu saves a PDF.
area: assistant
level: next
kind: tip
since: 0.27.0
action: nav:chat
-->

A document or HTML page has **Print…** in the panel's toolbar, and **⌘P** does the same while it is shown. It opens the standard macOS print panel; choose **Save as PDF** from its **PDF** menu to keep a PDF. A document prints as formatted text, an HTML page as it renders, still with no internet access. Both appear once the first version is written; while a newer one is being written, they print the version you see.

A slide deck prints one slide per page. A deck made before this version may print only the slide on screen; ask the chat for the deck again to get one that prints whole.

For a document, **Export** has two formats. **Word…** saves it as a `.docx` file with its headings and text. Tables come out as rows of plain paragraphs and lists as bullet lines; to keep a table as a table, export the table artifact as CSV. **Markdown…** saves the text as it is written.

In a narrow panel the buttons under the artifact show icons; hover over one to read its name.

### Publishing to claude.ai
<!-- learn
id: artifacts-publish-claude-ai-on-ask
title: Publish a page to claude.ai
text: On the Claude provider, ask to publish a page or doc to claude.ai; **Copy Link** shares it.
area: assistant
level: power
kind: feature
since: 0.27.0
action: nav:chat
replaces: [artifacts-publish-claude-ai]
changed: Pages and docs now stay in the app unless you ask for claude.ai.
-->

On the Claude provider, signed in with a claude.ai account, the main chat can publish a page, a slide deck or a document privately to your claude.ai account. Pages, decks and documents open in the artifact panel by default; ask for it on claude.ai ("publish it to claude.ai", "make it a Claude Doc") to get a link instead. Drafts to send, tables and code always stay in the panel.

The reply ends with a **Published on claude.ai** card naming the page. **Open in Browser** opens it on claude.ai; **Copy Link** copies the link. Only you can see the page until you share it on claude.ai yourself. Asking for a change in the same chat publishes the new version to the same link; once that chat has restarted (after a quiet spell or a settings change), updating the old page waits for your Approve first.

With an API key, Bedrock, Vertex, Foundry, Codex or Ollama the chat cannot publish. It says so and gives you the in-app artifact.

### Keeping an artifact in Knowledge
<!-- learn
id: artifacts-add-to-knowledge
title: Keep an artifact in Knowledge
text: Press **Add to Knowledge** on a document, table or code artifact and the assistant finds it in later chats.
area: assistant
level: next
kind: feature
since: 0.25.0
action: nav:chat
-->

A document, table, code or HTML page has **Add to Knowledge** in its header. It adds the version you see to [knowledge search](search-and-knowledge.md), so the assistant finds it later (HTML is indexed as its text). The version is pinned: when the assistant writes a newer one the button reads **Update in Knowledge**, which is a menu with **Remove from Knowledge**. Until you press it, the index keeps the older version. The button also reads **Update in Knowledge** when the pinned version comes from another answer of the chat (a branch you do not see). **Remove from Knowledge** takes it out, and deleting the chat does too. Drafts to send (email, Slack, event) have no button, and neither does a code question chat.

## When it's empty or wrong

- **No artifacts in this chat.** Ask for a document, a table or a page, or switch to the answer that has one with **‹ ›**.
- **An HTML page shows nothing yet.** It renders once it is fully written.
- **The size stops growing and shows a + while the assistant is still writing.** The live preview stops at a size limit; the full version appears when the answer ends.
- **A page loads no images or styles.** It runs with every network load blocked; ask for one self-contained file.
- **Print… is greyed out or missing.** Greyed out, the artifact is empty. Missing, its first version is still being written.
- **No Add to Knowledge button.** Only documents, tables, code and HTML pages have it, and not in a code question chat.
- **No passage comments on an HTML page.** HTML pages take none; ask for the change in the chat.

## Related

- [Chats](ai-chat.md)
- [Writing and changing things from Chats](ai-chat-actions.md)

For developers: [docs/features/chat-redesign.md](../../features/chat-redesign.md)
