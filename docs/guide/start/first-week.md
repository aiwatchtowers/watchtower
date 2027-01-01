# Your first week

A tour of what to try, in the order it pays off. Each stop is one thing to do, what you will see, what it needs, and a link to the full page. Skip any stop; none depends on the one before except where it says so.

## Day 1: finish setup and let the first sync run
<!-- learn
id: firstweek-tour
title: Take the first-week tour
text: Your first week suggests one thing to try each day, in the order it pays off.
area: setup
level: basics
kind: tip
since: 0.24.0
-->

- **Try:** pick your goals, connect Slack or Google, and press **Continue**.
- **See:** Home opens, and the first sync starts in the background.
- **Needs:** the Claude Code, Codex, OpenCode, Antigravity or GitHub Copilot command-line tool, installed and signed in; **Continue** stays off until it is found.

Most tabs are empty for the first few minutes, and each one says what will land there and when. Details: [Set up Watchtower](setup.md), and [How Watchtower works](../concepts/how-watchtower-works.md) for what the sync does every 15 minutes.

## Day 1: read Home

- **Try:** open **Home** and look at **Getting ready**, then at **Not set up**.
- **See:** how many features are ready, a line per feature still preparing, with a status such as "Preparing now" or "Within ~15 min", and the finished ones on a **Ready** line. Below it, **Waiting for you** shows what is waiting on you, and **Not set up** offers what you haven't started: **Try** starts it, **Remove** puts it away.
- **Needs:** nothing.

Details: [Home](../features/home.md). A tab that stays empty is explained on [A tab is empty](../troubleshooting/tab-is-empty.md).

## Day 2: read your first briefing

By now the sync has had time to write something for you.

- **Try:** open **Inbox**. The first time it asks "What matters to you at work?": answer, or press **Just show what waits for me**. The first briefing on a new install skips the 08:00 hour, so it may already be there from Day 1.
- **See:** the **Morning brief** row under **Today**, and its card: at most three things that are yours, each with one button. **What else happened** opens today's plan and the full read with **Needs you**, **Your day** and **What happened**.
- **Needs:** **Morning brief** on (Automations → **Built in**), and Slack, Google, Jira, Linear or an email account connected so Watchtower knows who you are.

No briefing yet? Press **Make today's brief and plan** on today's **Morning brief** card to build both now. Details: [Briefings](../features/briefings.md) and [Inbox](../features/inbox.md).

## Day 2: catch up after being away

A briefing covers today; for a longer gap, ask for a recap.

- **Try:** open **Catch Up**, leave the window on **Auto** and click **Build recap**. Press **I'm caught up** when done.
- **See:** a TL;DR, topics with sources, decisions and a **For you** list. The next recap starts where this one ended.
- **Needs:** one connected source, and one of Attention detection, Slack Digests or Stream Digests on. A recap is built only when you ask.

Details: [Catch Up](../features/catch-up.md).

Stuck at any point? Press **?** at the top of the menu for questions about the tab you are on, or **⌘/** on any tab to ask the assistant, or use **Help** → **Watchtower User Guide**.

## Day 3: make one target and one reaction

Now start your own list.

- **Try:** in **Targets**, press **⌘N**, write a promise you made and press **Enter**. Then react with :white_check_mark: to a Slack message you owe a reply on.
- **See:** your target with a suggested **NEXT STEP**. The reaction arrives as a proposal in the Inbox's **Needs approval**, and the target appears in Targets after you click **Approve**.
- **Needs:** the daemon running for next steps; Slack and **Reaction Commands** (on by default) for the reaction.

Details: [Targets](../features/targets.md) and [Inbox](../features/inbox.md).

## Day 4: prepare for a meeting

Your calendar is synced by now, so use it.

- **Try:** open **Meetings**, click an event with other people and click **Prepare**. Later, click **Record** on a call.
- **See:** talking points, open items and a **Missing Context** note for attendees it could not match. A recording gets a transcript, a recap and action items.
- **Needs:** a connected calendar for your meetings. Recording works without one, and needs macOS 14.4 or later and two macOS permissions on first use.

Details: [Calendar and meeting prep](../features/calendar-and-meeting-prep.md) and [Meeting recording](../features/meeting-recording.md).

## Day 4: ask the assistant

Once a few days of data have landed, ask a question across all of it.

- **Try:** open **Chats** and ask "what did my team decide this week?".
- **See:** an answer with a **Sources** panel, drawn from Slack, mail, Jira, meetings and digests.
- **Needs:** a signed-in AI tool and the Knowledge search switch on; digests help only if **Slack Digests** is on.

Details: [Chats](../features/ai-chat.md), [Digests](../features/digests.md) and [Tracks](../features/tracks.md).

## Day 5: hand a coding task to an agent

- **Try:** open **Workbench**, pick a repository folder, and let the agent propose a first board. Click **Work on It** on a target and come back later to answer its asks.
- **See:** a terminal with the agent running, and the proposal as an ask in **Waiting for you**. Nothing is created until you agree.
- **Needs:** Claude Code, Codex, OpenCode, Antigravity or GitHub Copilot in the embedded terminal; no switch to turn on.

Details: [Workbench](../features/workbench/README.md).

## Day 6: automate one chore

Once you do something weekly, let the daemon do it.

- **Try:** open **Automations**, click **+**, pick **Personal**, choose **Describe it in words** and ask for a weekly summary of something you check by hand.
- **See:** a draft you can **Dry Run**, which writes nothing, then a column listing everything saving would confirm. Every run has a token and time budget.
- **Needs:** the daemon running and your confirmation; a recipe never runs before it.

Details: [Automations](../features/automations.md).

## Day 7: see what it used

Close the week by checking what the AI used.

- **Try:** open **Usage → Watchtower** and pick **7 days**.
- **See:** calls, tokens and cost per job, with your automations and chats listed apart. Cost is at API rates, so it is not your bill. The **Plans** tab shows your Claude, Codex and Antigravity subscription limits when **Subscription plan limits** is on in **Settings → Features**.
- **Needs:** nothing for the numbers. If it is more than you expected, switch off the features you do not read.

Details: [AI providers, models and cost](../concepts/ai-providers-and-cost.md) and [Turning features on and off](../concepts/features-on-and-off.md).

## Related

[Troubleshooting](../troubleshooting/README.md) lists what you may see on screen and the page that fixes it. The full list of pages is the [guide catalogue](../README.md).
