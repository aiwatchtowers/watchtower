# Discussing a spec review

Every finding of a spec or plan review, and every point of its short version, can be questioned in place. The assistant answers from the document, the code and the conversation, and can ask the agent that wrote the document when only it knows. It is for anyone who opens a review and thinks "why?".

## Why use it

A finding you do not understand leaves you two guesses: **Fix** or **Skip**. A thread on the card lets you ask first, so you send the agent a fix you agree with, or drop a finding that does not hold. The short version at the top lets you see what a long spec is about before you read any finding.

## How it works

### Who answers you

The assistant in a thread is neither the reviewer nor the agent that wrote the document. It sees what the reviewer saw: the document, the conversation, your answers to earlier asks and the whole review. With Claude it reads the code in the workbench folder inside a file sandbox; an edit, a command or a web fetch waits for your **Allow** on a card in the thread unless an **Allow always** rule you saved covers it, and without the sandbox it reads nothing. With Codex, OpenCode, Antigravity and GitHub Copilot it reads the code read-only and changes nothing: it has no tools that write or send, and no Quick Connections. OpenCode, Antigravity and GitHub Copilot do not see [some files](../../concepts/ai-providers-and-cost.md#what-opencode-and-github-copilot-read-in-a-folder), such as those of a submodule. Its job is to explain the finding, check it, and say plainly when it does not hold. With Ollama it cannot read files and says so.

A thread belongs to its card, not to one ask. When the agent files the document again and the same finding comes back, the card shows the earlier thread and continues it.

### When the assistant asks the agent

When only the agent can answer (what it meant, what it plans), the assistant asks it. The question reaches the agent's session the way the reviewer's findings do: never into a permission prompt, and without touching text you typed there. The thread shows **Asked the author…**, then the agent's answer, and the assistant carries on from it.

If the agent does not answer within 30 minutes, the thread says **The author did not answer** and the assistant goes on without it. A question still waiting when you quit the app is not typed again; it runs out the same way, and the thread says **The question may not have reached the author**. If the question was typed but not sent, or only copied, the thread tells you to press Return in the agent's session, or to paste it there. A thread asks one question at a time. Answers that land while the Mac app is closed are picked up when you open the thread again.

### When the conversation finds something new
<!-- learn
id: spec-review-discuss-add-finding
title: Add a finding the review missed
text: When a **Discuss** thread turns up a gap, press **Add to review** to make it a finding in its chapter.
area: development
level: power
kind: tip
since: 0.28.0
action: nav:projects
-->


The assistant can propose a finding the review missed. It shows as a card in the thread, quoting the document or your own words in the thread. Nothing is added until you press **Add to review**. A finding whose quote cannot be found is refused with **not added: quote not found**. If the assistant's question or finding is malformed, the thread says it could not be sent or shown, and why. An added finding appears in its chapter with the **From discussion** chip and works like any other finding.

## Using it

### Read the short version first
<!-- learn
id: spec-review-discuss-summary
title: Read a spec in a few lines
text: Open a spec review: **In short** sums up the document, and every point opens to its passage and **Discuss**.
area: development
level: next
kind: tip
since: 0.28.0
action: nav:projects
-->

On the **Summary** step, **In short** follows the ask's own summary: three to five lines on what the document builds, for whom and why. Below them its key points, grouped as **Goals**, **Key decisions**, **What changes for you**, **Not in scope** and **Risks**. Click a point to see the passage it comes from, with **Read the spec** and **Discuss**.

### Discuss a finding
<!-- learn
id: spec-review-discuss-thread
title: Ask why about a review finding
text: Press **Discuss** on a spec review finding to ask the assistant about it, in place.
area: development
level: next
kind: feature
since: 0.28.0
action: nav:projects
-->

1. Press **Discuss** on a finding or a point. The thread opens inside the card, ready to type.
2. Ask your question. The answer quotes the document or the code.
3. Decide with the card's buttons. **Fix** sends the finding to the agent. On a card with a thread, its comment field fills with the assistant's conclusion, which also appears in the thread; edit it or clear it. **Skip** or **Not useful** drops a finding the thread showed does not hold.
4. Press **Save**, or just send your answer: text left in an open comment field goes with it, and an empty field sends the finding as it is. Closing the drawer or opening another ask keeps the text until you quit the app. If a comment cannot be saved, nothing is sent and your text stays in the field.

### Discuss a chapter or the document
<!-- learn
id: spec-review-discuss-chapter
title: Ask about a chapter or the document
text: Press **Discuss** by a chapter heading, or **Discuss the document** on Summary, to ask about the whole text.
area: development
level: next
kind: feature
since: 0.30.4
action: nav:projects
-->

Press **Discuss** next to a chapter heading (**Ask about this chapter**), or **Discuss the document** on **Summary** (**Ask about the document**), to ask about more than one finding. The thread works like a finding's: the assistant can propose a finding and **Add to review** puts it in its chapter. The document thread works even when the reviewer produced no result, but then its findings cannot be added to the review; a chapter thread needs a result.

Press **Hide** to fold the thread. A folded card shows **thread · N**, and the thread is still there when you reopen the ask.

## When it's empty or wrong

- **No Discuss button.** The ask is still hidden in the agent's loop, so there is nothing to open yet. Use **Show Now** under **Reviewer and author** to open the review early.
- **"Couldn't draft a conclusion" under Fix.** The assistant did not answer within 30 seconds. **Fix** is already marked: type your own comment, or send the finding as it is.
- **The author's session has ended: the question was not sent.** The agent's session is gone. The assistant answers without it.
- **"From the previous run: you can read this thread, but it takes no new messages."** A re-run of the reviewer dropped that finding. The thread stays readable, and **Answer** lists it under **From the previous run** even if you never marked the finding.
- **You send while the assistant still replies.** Your message waits above the field and goes when the reply ends; see [sending while the assistant answers](../ai-chat-composer.md#a-message-sent-while-the-assistant-answers).
- **You close the review with words in the field.** They are there when you open it again, until you quit Watchtower.
- **A reply waits.** Embedded assistants run three replies at a time across the app; yours starts when one ends.
- **On the iPhone** there are no threads and no short version. Open the review on the Mac.

## Related

- [Reviewing a spec or plan](spec-review.md), [Asks](asks.md)

For developers: [docs/features/spec-review.md](../../../features/spec-review.md)
