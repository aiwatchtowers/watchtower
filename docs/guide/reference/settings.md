# Settings

Seven tabs, in this order: **General**, **Connections**, **Features**, **Meetings**, **System**, **Mobile**, **Profile**. Settings opens on **General**. Tabs that edit configuration share one **Save** bar (⌘S); the **Mobile** switch and the **Skills** card apply at once. This page lists only what the screen does not explain.

## General
<!-- learn
id: settings-assistant-language
title: Pick the assistant's language
text: **Assistant language** in **Settings → General** sets the language of briefings, digests, tracks and Catch Up.
area: setup
level: basics
kind: tip
since: 0.24.0
-->

- **Assistant language** — the language of Catch Up, briefings, tracks and digests. A new install starts from your Mac's first preferred language, else English. In chat the assistant answers in the language you write; the connect assistant starts in this one. See [AI providers and cost](../concepts/ai-providers-and-cost.md).
- **Automation leader key** (in **Automations**) — opens the automation launcher from any app, **⌥Space** by default; **Record** sets another, **Turn off** disables it. See [Automations: start form and key launcher](../features/automations-start-form.md#the-leader-key-and-key-sequences).
- **Stream Deck** — shows once the [Stream Deck](../features/stream-deck.md) plugin is installed, or while the switch is on. **Answer asks, approve reviews, allow agents' requests and run automations from the Stream Deck** (off by default) lets a press on the deck answer a Quick ask, approve a finished review, allow or deny one request of an agent, or run a confirmed automation; turning it off and on makes a new key.
- **Show this Mac's load** (in **This Mac**, off by default) — measures CPU, memory and disk once a minute and shows them in Usage, the menu bar popup, on the iPhone and on the Stream Deck. See [This Mac's load](../features/mac-load.md).

## Connections

This tab only has **Open Connections**: your accounts live in the **Connections** tab of the main window (TOOLS in the sidebar). There, a card per service (Slack, Google, Email, Calendar, Jira, Linear, Quick Connections) has a status dot: green connected, red when an account has an error or needs re-login, gray not set up. Click a card for the service's accounts and settings; Jira and Slack split theirs into pages you pick at the top. You never type an account name: Watchtower names each after what it connected to; **Rename…** changes it (Linear has no **Rename…**). See [Sources and accounts](../concepts/sources-and-accounts.md).

- **Remove** stops syncing and deletes the sign-in. Slack, Jira and Linear keep their synced data (with [revoked-access deletion](../concepts/revoked-access.md) on, a removed Slack workspace's data is deleted after a notice (72 hours unless your organization sets another) counted from Watchtower's next pass; Jira and Linear after 30 days without access); Google deletes its synced mail and events; Email and Calendar do too, although their dialogs say they are kept (see [Known issues](../troubleshooting/known-issues.md)). A disabled account (**Enabled** off, Slack, Jira and Linear only) stops syncing and keeps its data.
- After you connect a source, a **Turn on related features?** sheet may offer features that source can feed. Nothing turns on unless you press **Turn on**. See [Features on and off](../concepts/features-on-and-off.md).
- **Slack** — **Reconnect** also grants a newly needed permission, such as sending messages from chat. The emoji-to-action list used by the [Inbox](../features/inbox.md) action strip is edited on the **Reactions** card in **Automations** → **Built in** ([Reactions and tracks in Automations](../features/automations-rules.md)); **Open** on the **Reaction commands** page takes you there. Everything else is on **Workspaces**.
- **Google** — accounts grouped by company; **Connect Google Calendar** adds Calendar through Watchtower's app, Gmail needs your company's or your own Google project. **Sync days ahead** for Calendar: 2, 3, 5, 7 or 14. See [Calendar](../features/calendar-and-meeting-prep.md) and [Mail](../features/mail.md).
- **Jira** — **Accounts** holds the sites and their Confluence spaces; once a site is connected, **Boards** selects boards and opens a board's profile, **People** holds **User Mapping**, and **Sync** shows sync status and **Jira Features**. See [Jira and Linear](../features/jira-and-linear.md).
- **Linear** — workspaces (browser sign-in or API key), **Enabled**, **Re-login**, **Remove**, and the **Teams** to sync per workspace. See [Linear](../features/linear.md).
- **Confluence** (under each Jira site on **Accounts**) — pick spaces to sync into search. **Grant Confluence access** and **Allow editing** are extra sign-ins; switching a space off removes its synced content. See [Search and knowledge](../features/search-and-knowledge.md).
- **Quick Connections** — outside tool servers the assistant may read from; write tools never reach the chat. See [Quick Connections](../features/quick-connections.md).

## Features
<!-- learn: none -->

- The list turns each feature on or off, asking first if others depend on the one turned off. **Save** restarts the background sync once. See [Features on and off](../concepts/features-on-and-off.md).
- **Briefing, Day Plan, Tracks, Ideas and Reaction commands** have no switch here: "These now live in Automations → Built in", and **Open Automations** leads there. See [Built-in automations](../features/automations-built-in.md).
- **Removed modules** — shown only while there are any: each module you removed, with **Bring Back**. A switch that **Remove** turned off stays off until you press **Try**. See [Modules you haven't set up](../features/menu.md#modules-you-havent-set-up).
- Tuning sections appear only while their feature is on:
  - **Digest**: **Min Messages**.
- **Notifications** — one row, "Notifications moved to the sidebar", with **Open**: every notification setting is now in **Notifications** in the sidebar (TOOLS). See [Notifications](../features/notifications.md).

## Meetings

- Four groups: **Engine** (engine, model, language set), **Recording** (**Auto-record on join**, **Live transcription**, **Preload model before meetings**, **Mic auto-gain (experimental)**), **Speakers** (**Speaker roles**, **Voice recognition**) and **Advanced**. See [Meeting recording](../features/meeting-recording.md).

## System

- **Database** — how the database is stored: **Encrypted · the key stays on this Mac**, **Encrypted with a development key (not bound to this Mac). Migration Assistant carries it as it is.** or **Not encrypted yet. Migration Assistant carries it as it is.** With a key bound to this Mac a second line gives the recovery phrase's state: **Recovery phrase: not set up**, **Recovery phrase: set up on <date>**, **Recovery phrase: damaged — make a new one**, **Recovery phrase: belongs to another database — make a new one** or **Recovery phrase: couldn't read the recovery file**; after an unlock a third reads **Restored on this Mac on <date>**. When the key does not load, one more line says why, in the words of the screen Watchtower shows at launch (for example **Watchtower couldn't read its database key.**). **Prepare to move to a new Mac…** makes a recovery phrase, or replaces the current one, and shows it once; **Save Recovery File…** (only while the recovery file matches this database) saves the file the new Mac needs together with the phrase; **Forget Recovery Phrase…** (only while a recovery file exists) deletes the file, and copies of the folder made earlier still open with the old phrase. These buttons show only for a key bound to this Mac; if Watchtower can't run the command behind them, the sheet or the error says **Watchtower couldn't run its watchtower command: <reason>.** See [Move Watchtower to a new Mac](../concepts/privacy.md#move-watchtower-to-a-new-mac).
- **AI** — **Preferred provider** (Claude, Codex, Ollama / Local, OpenCode, Antigravity, GitHub Copilot), independent **Light model**, **Strong model** and CLI paths for preferred and reserve (empty = provider defaults or auto-detection; a path config.yaml holds in a form Watchtower cannot read shows the reason under the field), **Use reserve when limits are reached** (off initially; a saved reserve that no longer pairs with the preferred provider shows a warning, and **Clear** removes it), **Workers** (parallel AI calls, default 5), **Check connection**, explicit paid **Test connection**, and **Saved provider limits**. See [AI providers and cost](../concepts/ai-providers-and-cost.md).
- **On This Mac Only** (in **AI**, under the provider) — **Process selected data on this Mac only** with checkboxes for **Slack**, **Email** and **Meetings**, **Local model**, **Local server** (also the address of the **Ollama / Local** provider), **Run on battery power**, **Test**, and **Set Up Local Model…** (**Set Up…** once you have a model), which installs one step by step. **When the local model is unavailable** offers **Wait** (the default) or **Send to Claude or Codex**; the second needs a ticked source and Claude or Codex as your provider, and asks you first. A line shows the state, such as **Ready** or **Waiting for power**, and how long work has been waiting. After something was sent, **N items sent to Claude or Codex this week** shows for a week, and **Show** beside it lists the last 30 days. Changes apply at once, without **Save**. If your organization forbids local AI, you can only turn it off; it can also lock the menu on **Wait**. See [Keep Slack, mail or meetings on this Mac](../concepts/ai-providers-and-cost.md#keep-slack-mail-or-meetings-on-this-mac).
- **Background AI** (in **AI**, under **On This Mac Only**) — **Run AI in the background**: whether digests, briefings, tracks, people cards, memory and your AI automations may run on their own, on a timer, after a sync or on an event. Turning it on opens the consent screen, which shows what runs and on whose plan; turning it off pauses at once, and a model call already running finishes. Paused, sources keep syncing and everything you start yourself still runs. Your organization can turn it on for you (**Allowed by your organization.**) or off with the switch locked (**Your organization turned background AI off.**). If Watchtower updated from a version without this switch, it asks once in a sheet that only **Allow background AI** or **Not now** closes; until you answer, background AI is paused. See [Turning features on and off](../concepts/features-on-and-off.md#paused-is-not-off-background-ai).
- **Workbench** — **Default Agent** (Claude Code, Codex, OpenCode, Antigravity or Copilot) for new sessions and the **Work on It** button (the menu offers **Work on It with …** another agent). Your standing directions moved to **Profile → Instructions**; this tab keeps a pointer. See [Your instructions](../features/workbench/instructions.md).
- **Sync** — **Poll Interval** (default `15m`), **Workers** (parallel sync work, default 1; not the AI one), **Initial History Days** (bounds the first Slack sync to a few days; the month of history comes from [history backfill](../concepts/history-backfill.md)), **Sync Threads**.
- **Daemon** — read-only status; the app starts and stops it. **Open Logs** opens the live log window; **Report a Problem…** beside it opens the bug report sheet (see [Troubleshooting](../troubleshooting/README.md#report-a-problem)).
- **Data** — storage, **Reset AI-Generated Data** (deletes what the AI made, then rebuilds it), and **Reset All Data** under Danger Zone.
- **Privacy** — **Delete an account's data when its access ends** (off by default), and **Organization policy** when your company manages the Mac. See [Revoked access](../concepts/revoked-access.md) and [Managed by your organization](../concepts/managed-by-your-organization.md).
- **Update** — checks on launch and every 6 hours; nothing downloads until you press **Download** here or **Update Now** in the Software Update window. See [Menu bar and updates](../features/menu-bar-and-updates.md).

## Mobile

- **Mobile sync** (off by default) makes this Mac the hub for the iPhone app. Turning it off unlinks every phone. While it is off, the row says why (for example **Mobile is turned off by your organization**, with no switch). A build without iCloud signing says **Needs a signed build**; the iCloud account's problems and "iCloud is slowing sync down" show under it. **Link a phone…** shows a QR code valid for 10 minutes. See [iPhone](../features/iphone.md).
- **Mac name** is the name phones show. **Transcribe phone recordings on this Mac** turns phone recordings on or off; a Mac with no transcriber says **This host has no transcriber.** **Transport** says whether phones sync over iCloud or Relay, and who switched it last.
- **Keep this Mac awake for the iPhone** (on by default; shown while Mobile sync is on) stops the Mac from sleeping on its own while a session runs and a linked phone has been in touch in the last 24 hours. A closed lid on battery still sleeps the Mac.
- Each linked phone shows its link date and transport (**iCloud**, **Relay** or **Waiting for Relay**) and one line per permission, each with **Allow…** or **Revoke**: typing into your sessions, starting sessions (allowed only once typing is: **Starting sessions needs typing**) and answering permission prompts. **Remove…** (on hover) unlinks it.
- **The pairing sheet** is where you choose what a phone may do. While you compare the code, **What this phone may do** has four switches: **Chat**, **Typing into sessions**, **Starting sessions** and **Permission prompts**. Starting sessions needs typing: turning typing off turns it off too. A new phone starts with only **Chat** on; a phone you link again starts from its saved access. A phone that asks to type is marked, but the switch stays off.
- On the pairing sheet, **Link** saves what the switches show, with no extra confirmation. The sheet then locks on **Linking…**; **Done** closes it, and an answer already sent still takes effect. The result shows **Allowed** and the list (or **Only viewing the board and sessions**), then alerts, work alerts and last contact (**Loading…** until Settings has read the phone). Change access later on the phone's row. Typing and permission prompts also need their own switch on the iPhone. If the sheet says **The hub is out of date: restart Watchtower, then link again.**, do that.
- Each phone row also has a **Work alerts** line and an **In touch …** line: when the phone was last in touch, its model and app version, left out until any is known.
- A phone's **Chat** switch (on by default) lets that phone read and ask your AI chats once it works over Relay; turned off, its Chats tab says **Chat is off for this phone**. Approving an action from the phone still needs the permission-prompt permission. See [iPhone: AI chat](../features/iphone-chat.md).
- **Recordings** lists phone recordings the Mac could not transcribe, with **Retry** and **Discard…**, and those the update left untranscribed, with **Show in Finder**.
- **Always-on host** links a Raspberry Pi that keeps the briefing, the Inbox and the automations going while this Mac sleeps. **Link a Host I Set Up…** links one; it works only over Relay, so linking moves a Mac on iCloud to Relay. A linked host shows its state, **Accounts on the host** and **Quick Connections on the host** with **Sign In on the Host…**, and **AI on the host**. **Remove Always-on Host…** takes the work back first; for a removed host that is lost, **It Is Gone for Good** deletes its copy on the relay at once. See [Set up an always-on host on a Raspberry Pi](../start/always-on-host.md).

## Profile
<!-- learn
id: settings-tools-without-approval
title: Let a tool run without asking
text: In **Settings → Profile → Assistant tools**, tick where a write tool may run without your approval.
area: assistant
level: power
kind: tip
since: 0.24.0
-->

- **Instructions** — **For chats and agents**, **Only in chats** and **Target procedure**, each with its own **Save**, and **Preview what the agent gets…**. See [Your instructions](../features/workbench/instructions.md).
- Your role, team, manager, reports, peers and starred channels and people. **Run Setup Again** repeats [setup](../start/setup.md).
- **Skills** — turn skills on or off, edit them, or add **New Skill**. Built-in skills can be disabled but not deleted.
- **Assistant tools** — per write tool, **Run without approval in:** checkboxes for **Chat**, **Target chat**, **Automation editor**, **Inbox Tune**, **Watchman**, **Slack reactions** and **Automations**, where the tool is offered. Tools that write outside this Mac (tagged *external*) always need approval, everywhere. See [AI chat](../features/ai-chat.md).
- **Allowed without asking** — the commands, folders and sites a chat may use without asking, added by **Allow always** on a chat card. **Remove** on a row makes the chat ask again from its next call; if Remove fails, the row shows why and the button becomes **Retry**. Nothing listed: **Nothing yet.**
- **Agent browser in chats** (on by default) — whether the main chat may open sites you allow in its **Browser** panel. Off closes the chats' open browsers at once. A workbench's sessions follow that workbench's own switch in **Project Setup…**. See [Agent browser](../features/workbench/agent-browser.md).
- **claude.ai tools** — the connectors of your claude.ai account the main chat can use on the Claude provider (all on by default). **Connectors** switches them all off or on; each connector has its own switch and shows its status and tools, marked *read-only* or *destructive* when the connector says so. A connector shown **Not connected** has a **Connect on claude.ai** link. Switches apply to new chat turns: idle chats restart, a reply already running keeps its tools. Embedded chats never get these tools. See [Writing and changing things from Chats](../features/ai-chat-actions.md#claudeai-connectors).
