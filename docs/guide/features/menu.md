# The menu on the left

The menu on the left of the Mac app opens every tab and shows, with its badges, where something waits. It is for everyone who uses the app; you shape it by folding and hiding.

## Why use it

You want the three tabs you use every day in reach and the rest out of the way. Fold the sections you rarely open, hide a tab you never use, and let the badges tell you when to look.

## How it works
<!-- learn: none -->

The menu lists Home, Inbox, Targets, Workbench, Automations and Meetings, then two collapsible sections:

- **FOCUS**: Catch Up (briefings, plans, tracks and ideas live in the Inbox's root).
- **INSIGHTS**: Digests, People, Memory, Statistics.

Chats and the TOOLS (Connections, with a badge for services that need you, Usage, MCP Server, Notifications) sit at the bottom. FOCUS starts open, INSIGHTS folded; your folds are remembered.

### What the badges count
<!-- learn: none -->

The Inbox badge counts what has waited on you less than 7 days, as Watchtower's background service reports it; older rows fold under **Older than 7 days** in the [Inbox](inbox.md). Until the service first answers after launch there is no badge, and after a failed read it keeps the last count. Catch Up's badge marks a finished recap; Digests has its own.

## Using it

- **⌘B** folds the menu into an icon rail and back; there each section is one icon with its tabs.
- Right-click a tab for **Hide**; it moves to the section's **HIDDEN** list, where **Show** brings it back.
- Until Slack, mail and Jira are connected, a quiet **+ Connect …** line at the bottom names what is missing, unless your company forbids it, and opens **Connections**. **×** hides it for good.

### Ask about the screen you are on
<!-- learn
id: menu-ask-about-screen
title: Ask about the screen you are on
text: Press **?** at the top of the menu for ready questions about this tab; the answer opens in a chat of its own.
area: assistant
level: basics
kind: feature
since: next
-->

**?** at the top of the menu answers questions about the tab you are on. It is there on every tab; with the menu folded it stands under the fold button.

1. Press **?**. A card opens with one to three ready questions, a field for your own and **Read the guide**. **Esc** or a click outside closes it.
2. Press a question, or type yours in **Ask about this screen** and press **Return**. The answer comes in the **Help** panel over the tab.
3. Go on asking in the panel. **New** starts another help chat; **Open in Chats** opens this one in the tab, with whatever you haven't sent.

Help has its own chat, so the chat you work in keeps its answer, its queued messages and its draft. Questions less than 2 hours apart go to the same help chat, which you also find in **Chats**.

On the Inbox, **Which reactions are commands?** opens the cheat sheet right there, with or without AI.

## When it's empty or wrong

- **A tab is missing from the menu.** Turn its feature on in Settings → Features and connect its source, or look under **HIDDEN**.
- **The Inbox badge is lower than the Inbox's count.** The badge leaves out what waited 7 days or more; the list's **Waiting for you** counts everything.
- **No Inbox badge.** Nothing new waits, or the background service hasn't answered since launch.

- **"AI isn't set up. Questions open the guide."** The command-line tool of the AI provider you chose isn't on this Mac. The questions open their page of the guide in your browser; **Set Up AI** opens **Settings** → **System** → **AI**.
- **The Help panel shows an error instead of an answer.** The provider isn't signed in or didn't start: do what the line says, then ask again. **Read in the guide** under a ready question's error opens the page that answers it.

## Related

[Home](home.md), [Inbox](inbox.md), [Catch Up](catch-up.md), [Welcome tour](welcome-tour.md) for how the tabs fit together.

For developers: [docs/features/first-run.md](../../features/first-run.md)
