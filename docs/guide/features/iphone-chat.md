# iPhone: AI chat

The Watchtower iPhone app has a **Chats** tab: the same conversations as AI Chat on your Mac, with the same answers, steps, approvals and artifacts. You can ask from the phone, and a question from the phone is answered by your tower. It is for anyone who already linked a phone (see [iPhone](iphone.md)).

## Why use it
<!-- learn: none -->

A question comes up away from your desk: "what did the vendor say about renewal?" The phone asks your Mac, which has your Slack, mail and Jira, and the answer comes back to a chat that is on the Mac too.

## Availability
<!-- learn: none -->

Chat on the phone needs [Relay](iphone-relay.md).

Without it the **Chats** tab says what is missing, for example **Chat works over Relay** with **Switch to Relay…**. With iCloud as the transport, chat stays on the Mac. Chat also needs the Mac's chat permission for this phone, which is on by default, and an up-to-date Watchtower on the Mac (**Update Watchtower on your Mac** otherwise). If your organization limits what phones may read, the tab says **Chat is turned off by your organization**.

## How it works
<!-- learn: none -->

Your phone never talks to an AI provider. Your tower runs your message with your provider (up to three chats at once, shared with the Mac) and writes the answer into the chats the Mac shows. The phone shows the answer as it grows and keeps a copy of the chats you opened, so you can read them when the Mac is asleep.

One answer runs per chat at a time, and it streams live on both devices whichever one started it; **Stop** works from either. Pressing Send while an answer is running, on either device, queues your message above the field; it goes when the answer finishes. An answer keeps running when the Mac's background service restarts, and ends when you quit Watchtower on the Mac. Your message shows **Sending…** at once, then **Received**; if stalled, **Waiting for your Mac…** (or tower).

When an answer is ready, a chat you are not looking at sends a notification (**Answer ready**, **The answer stopped**, or **Waiting for your approval**), per your [iPhone rules](notifications.md). It never shows the answer. Tap it to open the chat.

## Using it

### Read and find chats
<!-- learn: none -->

The list is Pinned, then Recent (7 days), then **N older**. A dot shows the state: orange waits for your approval, blue is answering, filled means a new answer. Typing in the search field filters by title at once and, a moment later, shows matches inside messages from your Mac under **In messages**; offline it shows titles only. Swipe or touch and hold a row for **Pin**, **Rename** or **Delete** (with **Undo** for 5 seconds).

Opening a chat loads its newest 60 messages; **Load earlier messages** brings older ones. The twenty most recent chats are fetched in the background while the app is open and reachable, and stay readable offline.

### Ask something
<!-- learn
id: iphone-chat-message-menu
title: Touch and hold a message for its menu
text: Press and hold a message in **Chats** to copy it, ask about a passage, edit it or get a new answer.
area: iphone
level: next
kind: tip
since: 0.36.0
-->

**✎** starts a chat. **@** mentions a person, channel or issue and **/** picks a skill; both show as chips above the field. **+** attaches a photo, a picture from your library or a file (images to 5 MB, PDF to 32 MB, text to 256 KB, 30 MB per message; a large photo is made smaller first). To paste an image, hold the field, tap **Paste**. A message takes 4 images, 32 files; files saved with a draft outlive a restart. Return continues a list, and a long paste becomes a chip you tap to read ([details](ai-chat-composer.md)). While an answer runs, whoever runs it, the round button is a square (**Stop**) while there is no text, file or quote to send, else an arrow (**Send**): the message waits above the field (**Queued · sends when the answer ends**) with **Edit** and **✕**, and takes the files attached to it. Stopping the answer, a failed answer or leaving the chat puts queued messages back in the field; while the Mac can't be reached they wait (**Queued · sends when Watchtower is back**).

Press and hold a message for its menu:

- **Copy** takes the text.
- **Ask about this**, on an answer: choose a passage; it waits above the field with a **Comment (optional)** line and goes with your next message.
- **Edit** (yours) and **Regenerate** (an answer), while no answer runs. A reply stopped by the quota has no Regenerate.
- **Previous version** or **Next version**, while no answer runs: if there is one.

On a question, an approval card or **Worked**, press and hold the title. Tap outside the menu to close it. While the Mac is offline the field and buttons turn off and your text stays.

### Choose the model
<!-- learn
id: iphone-chat-title-menu
title: Pick a chat's model on your iPhone
text: Tap a chat's title to change its model between answers, or its project before the first message.
area: iphone
level: next
kind: tip
since: 0.36.0
-->

Tap the chat's title. It lists your Mac's models and the **Project**. The model can change between answers, the project only before the first message. **Preferred + reserve · Auto model** lets your tower move to the reserve provider when the preferred one reaches its limit; **Only Claude** keeps the chat on one provider.

A line shows over the field only when something is off: another provider answered (**Current provider:** …), it cannot do something, or its state could not be read. In a chat that moved, a card says why and, once the preferred provider can be tried, offers **Use Claude** (your preferred provider's name).

### Approve what the assistant wants to do
<!-- learn: none -->

When the assistant proposes a write (a Slack message, a Jira comment), the answer shows an orange card with what it will do, **Approve** and **Reject**. Approving needs the permission to **Answer permission prompts from this phone** on the Mac; without it the card says **Approve on the Mac**. If the action changed since the phone showed it, you see **The action changed — look again** and decide again. The card is the one the Mac shows: who a Slack message goes to, a Jira issue's fields, the changes to a Confluence page, a connector's input, and the result once it ran. A Slack message with no workspace chosen yet says **Choose a workspace on** your Mac and offers only Reject. A Confluence edit too long for the phone says so; approving it runs exactly what your Mac stored. Editing first, choosing a workspace and **Approve all** stay on the Mac. A failed action shows **Retry**, and a connector call whose outcome is unknown shows **Dismiss**. Both need the same permission, and without it the card says **Retry on the Mac** or **Dismiss on the Mac**. While your Mac is away these buttons are off, and nothing waits to send. Once the answer ends, its answered cards fold into its **Worked** list as one line each; tap a line to open the card.

When the assistant wants to run a command, edit a file, read outside its folder or fetch a page, the card says so (**Run a command**, **Edit a file**) with **Allow**, **Deny** and, where it fits, **Allow always “…”**, which also adds a rule to **Allowed without asking** on the Mac. A call too long for the phone offers no **Allow**; answer it on the Mac.

### Artifacts and sources
<!-- learn: none -->

An artifact card opens a sheet: documents, tables and code as text, **Open in Mail** for an email, **Open in Google Calendar** for an event, **Copy & open in Slack** for a Slack post, a sandboxed page for HTML, without its scripts. The sheet only opens, copies and shares. **Sources** lists what the answer used, as on the Mac.

## When it's empty or wrong
<!-- learn: none -->

- **The Mac did not answer.** The phone waited 30 seconds (or Watchtower's background service on the Mac is stopped); **Retry**, or check the Mac is awake (see [The iPhone is not syncing](../troubleshooting/iphone-not-syncing.md)).
- **No Chat switch or the tab says it is not allowed.** On the Mac, Settings → **Mobile** → the phone's **Chat** switch.
- **Older conversations are missing offline.** Only chats you opened or that were fetched in the background, and only the pages you loaded, are kept; search inside messages needs the Mac.
- **"Saved chats are off on this phone".** The phone could not open its saved copy of your chats. The tab still works while the Mac answers, but nothing is kept for offline reading and a message still on its way is lost if the app restarts. Restarting the app tries again.

## Related

- [iPhone](iphone.md) and [iPhone: Relay](iphone-relay.md)
- [AI chat](ai-chat.md), [where it opens](where-a-chat-opens.md)
- [Tune the Inbox](inbox-tune.md): the Inbox's Tune chat, not listed under **Chats**
