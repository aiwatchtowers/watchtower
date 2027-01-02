# Tune the Inbox

Two things shape your Inbox: **What matters to you**, where you say in your own words what comes on top and what is folded away, and the **Tune** chat, which proposes when automation cards come and where they go. No rule, folder move or recipe edit takes effect until you accept it.

## Why use it
<!-- learn
id: inbox-tune
title: Tune the Inbox in a chat
text: Press the Tune icon in the Inbox card's header and say what to change; accept the folder move or recipe it proposes.
area: communication
level: next
kind: feature
since: 0.29.12
action: nav:inbox
-->

Your Inbox fills with a status report you never open. Ask Tune "why do I never read these?". It sees how often you open, finish or dismiss each automation's cards, and proposes to run the report on Mondays only, or to move its cards to a folder you hide.

## How it works
<!-- learn: none -->

Tune reads the cards your Inbox holds, the last 14 days of what you pressed on them, your automations, their runs and your folders. Two changes are its own, and both always wait for you:

- **A folder move**: an automation's new cards, and its open past cards, go to a folder; cards its recipe placed in a folder of their own stay. Moving them to a hidden folder keeps them out of sight.
- **A recipe edit**: an automation's schedule, filter or look. It never turns an automation off; that is your own switch.

Tune also has every tool of the [AI chat](ai-chat-actions.md): it can propose a task, a Jira issue or a Slack message. Those follow your [Assistant tools](ai-chat-actions.md) settings, as in the AI chat: a tool you let run without approval in **Inbox Tune** runs at once, and anything that writes outside your Mac always waits for **Approve**.

Every proposal also waits in [Needs approval](inbox.md#needs-approval), so it is never hidden in the chat. Turns run on your Mac with your provider. A line that starts with `remember:` adds it to your instructions, as in [AI chat](ai-chat.md).

Tune chats are not listed in **Chats**. The newest one opens each time, whichever folder it started in; your iPhone opens the same chat. A new chat starts in the folder you are looking at.

## Using it
<!-- learn: none -->

### Say what matters to you
<!-- learn
id: inbox-tune-setup
title: Tell the Inbox what matters to you
text: Open **Inbox**, say what matters at work and press **Set Up Inbox**; check the rules, then **Looks Right**.
area: communication
level: basics
kind: feature
since: next
action: nav:inbox
-->

Until the Inbox is set up, opening it from the sidebar asks **What matters to you at work?** Opened another way, it shows the usual list with a **Set Up** line on top. Or ask in **Chats** or a target's chat: the answer can end with **Set Up Inbox**, which adds your words to the setup and saves nothing (iPhone: "Set up the Inbox on your Mac").

1. Type or dictate, in any language: "Mail from Anna first. Hide reactions in #random." Under the field may stand up to three guesses from your last 14 days (a person, a channel, a project): **Important** or **Not really**.
2. Press **Set Up Inbox**. Your AI provider gets your words and a list of the people (with mail addresses), channels and projects you deal with. It takes up to 90 seconds; you can leave the tab meanwhile.
3. **This is how I understood you** lists the rules. **On top** comes first; **Folded** goes under one closed line, without notifications. A line below names what didn't become a rule, and why. **Remove** drops a rule, **Edit My Words** goes back.
4. **Looks Right** saves, up to 20 rules. Nothing is saved before it.

**Just show what waits for me** skips the setup and makes no rules. Your words are kept while you type, also through a restart.

To change it later, press the Tune icon, then **Edit** (**Set Up** if you skipped) beside **What matters to you**. To drop one rule, use its trash button in **Inbox ⌄** → **Learned Rules** → **Inbox**. The setup is only on the Mac; your iPhone shows its result.

A direct message is folded only by a rule that names its sender, and a row with several people's messages only when one rule fits them all. A channel row whose older messages Watchtower no longer has isn't folded by a rule that names people or kinds, such as reactions.

### On the Mac
<!-- learn: none -->

1. In the Inbox, press the Tune icon in the card's header (**Tune the Inbox**). The **Tune Inbox** panel takes the card's place; **Esc** or picking a row closes it.
2. An empty chat shows your last 7 days, such as "Last 7 days: 42 cards, 30 opened, 12 never opened; noisiest: Morning brief", with up to four starters. Press one, or type in **Tell me what to change in the Inbox…**. For fewer cards, name the automation and the change: "Run Release notes on Mondays only", "In Release notes, keep only what mentions my team" or "Move Release notes to my Later folder".
3. A proposal shows as a card under the reply that made it:
   - A folder move reads like "Move “Release notes” here, with its 6 past cards". **Accept** moves it; **Decline** closes it.
   - A recipe edit shows the lines that change. **Open Draft** opens the recipe in the automation editor, where you can change it; your save marks the proposal done. **Decline** closes it.
   - Any other pending proposal (a task, a Slack message, a Confluence edit) shows the same card as in the AI chat, with **Approve** and **Reject**; one that ran without approval shows what it did.
4. **New** starts another Tune chat; the picker in the title row reopens an earlier one.

### On the iPhone
<!-- learn
id: inbox-tune-iphone
title: Tune the Inbox from your iPhone
text: Tap **Tune** in the phone's Inbox and say what to change; your Mac answers and proposes the change.
area: iphone
level: next
kind: feature
since: 0.29.12
-->

In the Inbox, **Tune** (top left) opens the **Tune Inbox** sheet on your newest Tune chat (a new one starts in the folder you are looking at). Type in **Tell me what to change…**; your Mac answers. A folder move shows its Needs approval card under the chat, with **Approve** and **Decline** (Approve needs **Answer permission prompts from this phone**; without it the card says **Approve on the Mac**). A recipe edit opens on the Mac with **Open Draft**.

**Stop** shows only for a reply you started from this phone. A `remember:` line shows whether it was remembered or why not; there is no **Undo** on the phone.

## When it's empty or wrong
<!-- learn: none -->

- **"No answer from the AI in 90 seconds. Your words are kept, and nothing is saved yet."** Press **Try Again**, or **Save My Guesses** to use only the guesses you marked **Important**.
- **"The rules changed meanwhile. Look again."** They were changed elsewhere, and the list now shows those, not yours. To make yours again: **Edit My Words**, then **Set Up Inbox**.
- **"Not saved yet: …"** Your words couldn't be written to disk. Keep the app open; it tries again.
- **"Your unsaved words are damaged and can't be shown."** **Start Over** empties them; saved rules stay.
- **No Tune on the iPhone.** Tune needs what the phone's chat needs: Relay, an up-to-date Watchtower on your Mac, and **Chat** allowed for this phone (Settings → Mobile on the Mac). See [iPhone: AI chat](iphone-chat.md#availability).
- **"Tuning tools need Claude, Codex, OpenCode, Antigravity or GitHub Copilot — pick one in Settings → System → AI".** With another provider the chat can talk but can't read the Inbox or propose. **Open Settings**.
- **"A reply is already running in this chat. Wait for it or stop it."** The Mac or a phone is answering in this chat. Your text stays; send again when it ends.
- **"Answering from your iPhone…"** A reply runs from your phone. The Mac has no **Stop** or **Retry** for it, and shows the answer when it ends. What you send meanwhile waits, and goes next while Tune is open.
- **"Waiting for your Mac…"** on the iPhone. **Send** is off and your text stays. Not sent yet: press **Send** once the chat opens. Already on its way: wait, the line clears when your Mac takes or refuses it. A reply that ends after you closed the sheet sends no notification; read it in Tune.
- **"This reply runs on the Mac — stop it there".** Each device stops only the replies it started.
- **"The recipe changed since this proposal. Decline it and ask the assistant for a new one."** The automation was edited after the proposal; nothing was saved.
- **"This proposal is gone. It was removed before you decided."** It was deleted, for example with its automation.
- **A proposal shows Declined or Moved.** It was decided elsewhere, in Needs approval or on your phone; the first decision wins.
- **A folder move failed.** The folder changed meanwhile. Press **Dismiss** and ask again.
- **"Couldn't open the Tune chat: …".** Press **Retry**, or **Close**.

## Related
<!-- learn: none -->

[Inbox](inbox.md), [Automations](automations.md), [Safety for automations](automations-safety.md), [iPhone](iphone.md).

For developers: [docs/features/tuning-chat.md](../../features/tuning-chat.md)
