# The menu on the left

The menu on the left of the Mac app opens every tab and shows, with its badges, where something waits. It is for everyone who uses the app; you shape it by folding, hiding and removing.

## Why use it

You want the three tabs you use every day in reach and the rest out of the way. Fold the sections you rarely open, hide a tab you never use, and let the badges tell you when to look.

## How it works
<!-- learn: none -->

The menu lists Home, Inbox, Targets, Workbench, Automations and Meetings, then two collapsible sections:

- **FOCUS**: Catch Up (briefings, plans, tracks and ideas live in the Inbox's root).
- **INSIGHTS**: Digests, People, Memory, Statistics.

Chats and the TOOLS (Connections, with a badge for services that need you, Usage, MCP Server, Notifications) sit at the bottom. FOCUS starts open, INSIGHTS folded; your folds are remembered.

The tab of a [module you haven't set up](#modules-you-havent-set-up) is there too, even while it is off, and says what the module does. Once you have used a module, turning its feature off takes its tab out of the menu.

### What the badges count
<!-- learn: none -->

The Inbox badge counts what has waited on you less than 7 days, as Watchtower's background service reports it; older rows fold under **Older than 7 days** in the [Inbox](inbox.md). Until the service first answers after launch there is no badge, and after a failed read it keeps the last count. Catch Up's badge marks a finished recap; Digests has its own.

### Modules you haven't set up
<!-- learn
id: menu-remove-module
title: Put away what you don't need
text: Press **Remove** on a module you never used; **Bring Back** in **Settings → Features** returns it.
area: setup
level: next
kind: tip
since: next
-->

A module is a part of Watchtower you start separately: Workbench, Watchman, Meetings, Catch Up, Digests, People, Memory, Statistics, Tracks, Morning brief, Idea finder and Track my threads. Until it has made something for you it can be "not set up": its switch is off, or it lacks a source, a folder or background AI. [Home](home.md#not-set-up) and the module's own tab then say what it does, with two buttons. In the Workbench tab, **Choose Folder…** stands in place of **Try**. Once nothing is missing, the tab shows its usual status line until the first result.

- **Try** takes the first missing step: it turns the switch on, or opens the source in **Connections**, the Jira boards, the background AI screen, or an explanation. If more is missing, **Try** stays for the next step.
- **Remove** turns the module's switch off, if it has one, and takes it off Home and out of the menu. If other features read from it, it asks first: **Remove only …** or **Remove … and turn off N dependents**. Removing Digests also warns you when mentions in Jira comments would stop reaching your Inbox. Nothing it holds is deleted.

A removed module waits in **Settings → Features** under **Removed modules**; one with a tab is also under **HIDDEN · N**. **Bring Back** returns it as you left it: a switch that **Remove** turned off stays off until you press **Try**. Turning its switch on yourself, or its first result, brings it back too.

- **Used once, set up for good.** After its first result a module has no **Remove**; turn it off with its switch.
- **Tracks and Track my threads share one switch.** It goes off when you have removed both, and turning it on brings them back only if both were removed.
- **Digests stays in the menu while it holds a decision**, because decisions are listed nowhere else.
- **Workbench can't be removed while its tab holds a terminal.** Delete the terminal first.
- **"Turned off by your organization"** in place of **Try** means your company's profile forbids what the module needs.

## Using it

- **⌘B** folds the menu into an icon rail and back; there each section is one icon with its tabs.
- Right-click a tab under FOCUS or INSIGHTS for **Hide**. It moves to **HIDDEN · N**, one closed list under the sections, where a click still opens it and right-click → **Show** puts it back.
- A module you removed is in the same list. A click brings it back and opens its tab; right-click → **Bring Back** only brings it back. The list isn't shown while the menu is folded to icons.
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

- **A tab is missing from the menu.** Look under **HIDDEN · N** at the end of the sections. If it isn't there, turn its feature on in Settings → Features and connect its source.
- **The Inbox badge is lower than the Inbox's count.** The badge leaves out what waited 7 days or more; the list's **Waiting for you** counts everything.
- **No Inbox badge.** Nothing new waits, or the background service hasn't answered since launch.
- **"AI isn't set up. Questions open the guide."** The command-line tool of the AI provider you chose isn't on this Mac. The questions open their page of the guide in your browser; **Set Up AI** opens **Settings** → **System** → **AI**.
- **The Help panel shows an error instead of an answer.** The provider isn't signed in or didn't start: do what the line says, then ask again. **Read in the guide** under a ready question's error opens the page that answers it.

## Related

[Home](home.md), [Inbox](inbox.md), [Catch Up](catch-up.md), [Welcome tour](welcome-tour.md) for how the tabs fit together.

For developers: [docs/features/first-run.md](../../features/first-run.md)
