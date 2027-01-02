# Watchtower user guide

Watchtower is a macOS app that mirrors your Slack, Google, Jira and meetings into a database on your Mac. It puts AI on top: briefings, a day plan, an inbox of what needs you, and a chat that knows your work. Its Workbench lets Claude Code, Codex, OpenCode, Antigravity or GitHub Copilot work from a board of targets you control.

Every page of the guide is listed below, once, grouped by what it helps with.

## Start here

- [Your first week](start/first-week.md) — a short tour of what to try, in the order it pays off, from setup to your first automation
- [Welcome tour](features/welcome-tour.md) — one screen that shows what is inside, where it runs and how the parts work together, and how to open it again
- [Set up Watchtower](start/setup.md) — pick your goals, connect sources and get through the two setup screens, and run setup again later
- [Set up Watchtower for your company](start/company-setup.md) — set your company's apps up once, connect colleagues with one link or code, and what to do when a company changes an app
- [Join your company's Watchtower and invite colleagues](start/join-a-company.md) — where a colleague finds the company code, and how to send the invitation
- [Set up an always-on host on a Raspberry Pi](start/always-on-host.md) — keep the briefing, the Inbox and your automations going on a Pi while the Mac is away, and update it
- [Give the always-on host an AI key](start/always-on-host-ai.md) — an API key or a plan sign-in for the host's own AI runs, and why automations' agent() calls need the sign-in
- [Sign an account in on the always-on host](start/always-on-host-sign-in.md) — give the host its own Google, Quick Connection and calendar feed sign-ins from your Mac

## How Watchtower works

- [How Watchtower works](concepts/how-watchtower-works.md) — the local database, the sync cycle and a table of what runs when, so you know why a tab is empty
- [Sources and accounts](concepts/sources-and-accounts.md) — what each connected source gives, several accounts of one kind, what removing one does, and why Watchtower needs to know who you are
- [History backfill](concepts/history-backfill.md) — how the first month of a new source loads in the background, and what it skips
- [Turning features on and off](concepts/features-on-and-off.md) — the switches, what feeds what, and how to read an empty tab's status line
- [AI providers, models and cost](concepts/ai-providers-and-cost.md) — Claude, Codex, OpenCode, Antigravity, GitHub Copilot or Ollama, light and strong models, what costs tokens, and where usage is recorded
- [Privacy](concepts/privacy.md) — what stays on your Mac, what goes to your AI provider, and what goes to iCloud
- [Revoked access deletes an account's data](concepts/revoked-access.md) — when a revoked or long-unreached account's synced data is deleted, what is kept, and how to stop it
- [Managed by your organization](concepts/managed-by-your-organization.md) — what a locked control means, what your company can decide, and that your data stays

## Troubleshooting

- [Troubleshooting](troubleshooting/README.md) — find what you see on the screen and open the page that fixes it
- [A tab is empty](troubleshooting/tab-is-empty.md) — which switch and source each tab waits for, and what its status line wants
- [Sync is stuck or slow](troubleshooting/sync-stuck-or-slow.md) — "Sync daemon not running", a sync that never ends, data that stops arriving
- [No briefing or day plan today](troubleshooting/no-briefing-or-day-plan.md) — the gates a daily job waits behind, and how to generate one now
- [The Claude or Codex tool is not found or not signed in](troubleshooting/ai-tool-not-found-or-not-signed-in.md) — Not installed, "isn't signed in", and Check connection
- [An account needs attention](troubleshooting/account-needs-attention.md) — red dots, Re-login, and which accounts you must remove and add again
- [Calendar events are missing](troubleshooting/calendar-events-missing.md) — no meetings on the Meetings tab, sync banners and unselected calendars
- [Recording or transcript problems](troubleshooting/recording-or-transcript-problems.md) — macOS permissions, no call audio, failed transcription and missing recaps
- [A Workbench session or ask is stuck](troubleshooting/workbench-session-or-ask-stuck.md) — an answer that did not reach the agent, a session with no state
- [The iPhone is not syncing](troubleshooting/iphone-not-syncing.md) — "<tower> · offline", pairing across builds, codes and iCloud
- [Plan limits and high cost](troubleshooting/plan-limits-or-high-cost.md) — subscription warnings, rate limits and how to spend fewer tokens
- [An automation run stopped at a limit](troubleshooting/automation-run-limits.md) — what the per-run call, output and session limits mean and what to do when a run cannot finish
- [Watchtower can't unlock its database](troubleshooting/database-cannot-be-unlocked.md) — after a move to a new Mac, a lost key or an encryption that stopped half-way: the recovery phrase, Check Again, Restore Unencrypted Copy…, and what Start fresh keeps
- [Known issues](troubleshooting/known-issues.md) — where the app does something other than its screen says, with workarounds

## Focus

- [Home](features/home.md) — what waits on you, new and older, beside your day and week, your agents, cards to learn from, and setup progress
- [The menu on the left](features/menu.md) — every tab, what its badges count, how to fold or hide what you don't use, and the **?** that answers questions about the tab you are on
- [Catch Up](features/catch-up.md) — a recap of a stretch of time you were away: what happened and what needs you
- [Briefings](features/briefings.md) — one morning read of your attention items, day, channels and people, on the Inbox's Morning brief card: three things that are yours first
- [Day Plan](features/day-plan.md) — today as time blocks plus a backlog on the Inbox's Morning brief card, under What else happened, with calendar conflicts flagged
- [Inbox](features/inbox.md) — what waits on you first, a card for each row, folders you arrange, Needs approval, Waiting for me with Reply, your day, tracks and ideas, plus Slack reaction commands
- [Tune the Inbox](features/inbox-tune.md) — say what matters to you at work; and a chat, on the Mac and the iPhone, that proposes folder moves and recipe edits
- [Ideas & Decisions](features/ideas-and-decisions.md) — proposals mined from chats, mail, Jira and meetings, for you to triage in the Inbox
- [Mail](features/mail.md) — what Gmail, Outlook and IMAP mail feeds into Catch Up, briefings, meeting prep and Ideas

## Execution

- [Targets](features/targets.md) — your own to-do list, with a next step per target and an assistant that breaks work down on your instruction
- [Tracks](features/tracks.md) — the requests and decisions waiting on you, pulled out of Slack digests, plus custom watches on topics you describe, as Inbox cards
- [Jira and Linear](features/jira-and-linear.md) — your Jira boards and Linear teams in the briefing, the weekly digest, tracks and the assistant's answers
- [Linear](features/linear.md) — connect Linear workspaces, pick teams, and let the assistant read and change Linear issues

## Insights

- [Plans and subscription limits](features/plans.md) — separate Claude, Codex and Antigravity limits, history, forecasts and menu bar actions
- [This Mac's load](features/mac-load.md) — CPU, memory and disk of your Mac, now and over the last hour to year, also in the menu bar popup, on the iPhone and on a Stream Deck
- [Digests](features/digests.md) — per-channel, daily, mail, Jira and meeting summaries in one feed, with a journal of decisions
- [People](features/people.md) — a card per colleague with style, role and tips, plus a team summary
- [Statistics](features/statistics.md) — channel and user activity, and the mute switch that decides what the AI reads
- [Search and knowledge](features/search-and-knowledge.md) — let the assistant search everything you have synced

## Workbench

- [Workbench](features/workbench/README.md) — a folder, a board, agent sessions and asks: what a workbench is and how to start one
- [Board and targets](features/workbench/board-and-targets.md) — the plan the agent and you share: Kanban, grouping, archive and the git drift check
- [Sessions](features/workbench/sessions.md) — what each session's state means, and how to start, find, resume and clear them
- [Terminals in a workbench](features/workbench/terminal.md) — open a plain shell where a session works, kept in the sessions list
- [Folders and sub-sessions](features/workbench/folders.md) — put several repositories on one bench, let an agent start a sub-session in another folder, and merge two benches
- [Agents working together](features/workbench/agents-together.md) — let a bench's agents find each other, post to channels, claim work and wake a stopped session, and switch waking off
- [Workchat](features/workbench/workchat.md) — read a session's dialog as a chat, write to the agent, stop it and answer its permission prompts
- [Session report and analytics](features/workbench/session-report.md) — a session's progress line, its Session view and what its agents cost
- [Updates and quitting](features/workbench/updates-and-quitting.md) — what keeps running when you update, quit or restart with sessions at work
- [Asks](features/workbench/asks.md) — reviews, checks and decisions the agent files for you, how your answer gets back, and Not clear? to have a question explained
- [The ask guard](features/workbench/ask-guard.md) — how a question the agent writes in the terminal still reaches you as an ask
- [Code viewer](features/workbench/code-viewer.md) — read and edit the folder's files, jump to definitions with Open Quickly, and ask about code
- [Switching branches](features/workbench/branches.md) — switch, create, fetch and check out branches from a workbench page without losing work
- [Worktrees and cleanup](features/workbench/worktrees-and-cleanup.md) — an own git worktree per parallel session, and safe removal of what a session leaves behind
- [Stop what holds a worktree](features/workbench/stop-and-clean-up.md) — stop the programs that keep a deleted session's worktree, after you check the list
- [Choose how a workbench cleans up](features/workbench/worktree-cleanup-settings.md) — per workbench: what cleanup removes, which folders are caches, and the disk line
- [Reviewing a spec or plan](features/workbench/spec-review.md) — an independent reviewer checks the document against your idea, the agent fixes what it finds, and you decide the disputes
- [Discussing a spec review](features/workbench/spec-review-discuss.md) — read a spec's short version first and ask about any finding in place, with the agent that wrote it a question away
- [Branch review](features/workbench/diff-review.md) — review what a session changed, comment on lines and send the round to the agent
- [Reviewing a big branch](features/workbench/big-branch-review.md) — chapters at once, danger first, the AI describing each chapter as it goes
- [Branch reviewer](features/workbench/branch-reviewer.md) — ask an independent, read-only reviewer what breaks on a branch
- [Methodology](features/workbench/methodology.md) — the workflow file, **Project Setup…** and the ask guard that shape how agents work
- [Your instructions](features/workbench/instructions.md) — standing directions for every agent and AI chat (`remember:` adds one from a chat), a target procedure, and suggestions from what you repeat
- [Codex](features/workbench/codex.md) — run Codex instead of Claude Code in a workbench
- [OpenCode](features/workbench/opencode.md) — run OpenCode in a workbench: install, what differs, and what its notices mean
- [GitHub Copilot](features/workbench/copilot.md) — run GitHub Copilot CLI in a workbench: install, what differs, and what its notices mean
- [Antigravity](features/workbench/antigravity.md) — run Antigravity CLI in a workbench: install, set up the folder, what differs, and what to check when a row only waits
- [Agent browser](features/workbench/agent-browser.md) — let a session's agent or the main chat work on the websites you allow, in a browser panel inside Watchtower, and step in at any time
- [Agent analytics](features/agent-analytics.md) — tokens, cost and tool use of the agent sessions in a workbench, on the Analytics view or from the command line
- [Agent coach](features/agent-coach.md) — weekly suggestions to improve your instructions, prompts and agent settings, each applied only when you accept it
- [Tuning session](features/tuning-session.md) — press Tune to start an agent session that finds why your agents or Watchtower's prompts cost or fail, and accept the edits it proposes to a prompt, skill or instruction file
- [Watchman](features/watchman.md) — learns how you decide in a workbench and tests, on your own past decisions, how often a stand-in would choose as you did, then answers for the sessions you hand it
- [Watchman finishes the target](features/watchman-finish.md) — in a session or target you handed over, Watchman merges approved work (or leaves merging to you), closes tasks that main already covers, starts the next task and tells you when the target is finished
- [The session's Watchman view](features/watchman-view.md) — in place of the terminal of a goal's main session: a chat with Watchman, the goal's side panel with criteria, decisions and tasks, Progress, and the report when the goal is reached
- [A goal's other sessions](features/watchman-sub-sessions.md) — open a session that works under Watchman's goal, write to its agent, and hold back a merge with one line
- [Stopped commands and blocked tasks](features/watchman-blocked.md) — what Watchman decides alone in a session you handed to it, which commands wait for your **Allow**, what each blocked task waits for and which button moves it on

## Automations & AI

- [Chats](features/ai-chat.md) — ask the assistant about your work or about Watchtower, from its tab or with ⌘/ over any tab; attach files, organize chats into projects
- [Where a chat opens](features/where-a-chat-opens.md) — a chat opens at the lines you were reading, on the Mac and the iPhone; what counts as seen, and the limits
- [Lists, links and long pastes in the message box](features/ai-chat-composer.md) — list continuation, link and paste chips in every chat's message box
- [How an artifact changes in Chats](features/ai-chat-artifact-edits.md) — watching a version being written, Show changes, the "Updated" card, approvals, the conflict line while you edit
- [Helpers and waiting chats in Chats](features/ai-chat-helpers.md) — the helpers of an answer, "Asked by" on approvals, the **WAITING FOR YOU** section of the left panel
- [Chat projects](features/ai-chat-projects.md) — shared instructions, files and pinned sources for a set of chats
- [Artifacts in Chats](features/ai-chat-artifacts.md) — documents, drafts, tables and HTML pages the assistant writes: edit, comment, export, present
- [Writing and changing things from Chats](features/ai-chat-actions.md) — proposals you approve: tasks, Jira, Slack messages, Confluence edits, automation drafts
- [Commands and files in Chats](features/ai-chat-permissions.md) — the card that asks before the assistant runs a command, edits a file or fetches a page, and the rules you save
- [Quick Connections](features/quick-connections.md) — plug other tools' MCP servers into the chat as read-only sources
- [Memory](features/memory.md) — the assistant's long-term notebook of people, projects and beliefs, in plain files you can edit
- [Automations](features/automations.md) — recipes the daemon runs on a schedule, on sync events or on demand, with confirmation, budgets and auto grants
- [Built-in automations](features/automations-built-in.md) — Morning brief, Track my threads, Idea finder and Reactions: when they run, on and off, editing and reset
- [Automations in git](features/automations-in-git.md) — how a workbench recipe reaches main by itself, what the card says and how to settle a refused push
- [Automations: recipes and templates](features/automations-recipes.md) — the parts of a recipe, event triggers and the five ready-made templates
- [How an automation's card looks](features/automations-card-look.md) — the editor's Look step, laid-out Inbox cards drawn from a dry run, and cards that stay current
- [Buttons on automation cards](features/automations-inbox-buttons.md) — Open, Chat, Agent, Task and Reply buttons on an automation's Inbox card, and what a press does
- [Reactions and tracks in Automations](features/automations-rules.md) — the Reactions card and its dictionary, reaction-triggered recipes, and custom tracks as watches
- [Automations: start form and key launcher](features/automations-start-form.md) — ask the chat for a form, fill it on the Mac or iPhone, rerun with the same values, and start automations with the leader key
- [Automations: confirmation, budgets and writes](features/automations-safety.md) — what you confirm, the per-run budget, how writes wait for you and auto grants

## Meetings & calendar

- [Calendar and meeting prep](features/calendar-and-meeting-prep.md) — one timeline of meetings and recordings, a search over recordings, plus an AI brief on the people before you join
- [Meeting recording](features/meeting-recording.md) — record a call locally and get a transcript, recap, action items and named speakers
- [Private recordings and transcript export](features/meeting-recording-private-and-export.md) — keep a recording away from AI, and copy or save any transcript as a file
- [Voice dictation](features/voice-dictation.md) — start macOS dictation from a mic in any text field, or capture an idea from anywhere

## Apps & integration

- [Slack Full through your workspace's app](features/slack-full.md) — set up Watchtower's Slack app for your company once, connect from its About page, and move off the retiring shared app
- [iPhone](features/iphone.md) — answer asks, edit the Workbench board, start sessions and record meetings from your phone, through your own iCloud
- [iPhone: first sync](features/iphone-first-sync.md) — the loading screen after linking: the percent, Open now, and what to do when it is slow or stops
- [iPhone: permission prompts and interrupts](features/iphone-agent-prompts.md) — allow or deny a Claude Code permission prompt and interrupt a working agent from your phone
- [iPhone: AI chat](features/iphone-chat.md) — ask and read your AI chats from the phone; a turn started there is answered by your Mac. Needs Relay
- [iPhone: Watchman](features/iphone-watchman.md) — tell which sessions Watchman has, start one with Watchman from a board target, and what to press when a start did not finish
- [iPhone: the workchat](features/iphone-workbench.md) — follow a session's chat, answer what waits on you and write to the agent from your phone, even while it works
- [iPhone: images](features/iphone-images.md) — paste or attach pictures to a session line, a new session or a new target from your phone
- [iPhone: close a session](features/iphone-close-session.md) — stop a session and remove its worktree and branch from your phone, when nothing unsaved is left
- [iPhone: a foldable iPhone](features/iphone-foldable.md) — two columns on the unfolded screen in landscape, the list over the item in portrait, and nothing lost when you fold
- [iPhone: changes that are not delivered](features/iphone-not-delivered.md) — what Waiting to send and Not delivered mean on the phone, Retry and Dismiss All
- [iPhone: work alerts](features/iphone-alerts.md) — alerts on your iPhone when work stops or a notice you chose comes; tap one to open its ask, session or screen
- [iPhone: Relay](features/iphone-relay.md) — a paid link between your phone and your Macs that carries changes in under a second instead of waiting on iCloud
- [iPhone: delete your Relay account](features/iphone-relay-delete.md) — erasing the account from the phone, and cancelling the subscription in Apple's subscriptions
- [Headless host](features/headless-host.md) — run your workbenches on a Linux box or a Mac without the app, as a service; a host links a phone only over Relay
- [Menu bar and updates](features/menu-bar-and-updates.md) — what the menu shows, what closing and quitting do, and how updates arrive
- [Stream Deck](features/stream-deck.md) — see what waits for you on an Elgato Stream Deck XL, answer short asks, approve finished reviews, allow or deny an agent's request and run automations with a key press
- [Notifications](features/notifications.md) — choose where each kind of notification goes, Mac, iPhone or both, with pause, quiet hours and when the iPhone gets them
- [Claude Code integration](features/claude-code-integration.md) — let your coding agent query Watchtower through a read-only MCP server and three skills, and propose changes to your targets for your Approve

## Connect with an agent

- [Connect with an agent](features/connect-with-an-agent.md) — let your own Claude or Codex set up a source with you: what it does, what it never sees, browser or words, and Set up by hand
- [Connect Slack with the assistant](connect/slack.md) — the assistant connects your workspace in Full, creates or updates its Watchtower app, and checks Live
- [Connect Google with the assistant](connect/google.md) — Calendar through Watchtower's Google app, and Gmail where that app may ask for it
- [Connect mail with the assistant](connect/mail.md) — an Outlook account by your sign-in, or any IMAP mailbox with its password in a secure card
- [Connect a calendar with the assistant](connect/calendar.md) — a CalDAV calendar or a private ICS link, the password or link in a secure card
- [Connect Jira with the assistant](connect/jira.md) — a Jira site through your company's Atlassian app, then the boards to sync
- [Connect Confluence with the assistant](connect/confluence.md) — a site with Confluence on the same sign-in, then the spaces to sync
- [Connect Linear with the assistant](connect/linear.md) — a Linear workspace by sign-in or a personal API key, then the teams to sync
- [Connect a Quick Connection with the assistant](connect/quick-connections.md) — another tool's MCP server, its key in a secure card, turned on by your confirm
- [Connect your own Google project with the assistant](connect/own-google-project.md) — the assistant builds your own Google Cloud project for Gmail and Calendar; you copy its secret into a secure card
- [Set up your company's Slack app with the assistant](connect/company-slack.md) — the company setup in the wizard's order, the company's Slack app created or updated, and Publish
- [Set up your company's Google app with the assistant](connect/company-google.md) — the company's Google Cloud project, checked by your sign-in
- [Set up your company's Atlassian app with the assistant](connect/company-atlassian.md) — the company's Jira and Confluence app in the developer console, checked by your sign-in
- [Set up your company's Linear app with the assistant](connect/company-linear.md) — the company's Linear OAuth application, checked without a sign-in
- [Set up your company's Microsoft 365 app with the assistant](connect/company-microsoft.md) — the company's Outlook app in Microsoft Entra, and the admin consent it needs

## Reference

- [Settings](reference/settings.md) — what each Settings tab does that the screen doesn't say
- [Keyboard shortcuts](reference/keyboard-shortcuts.md) — every key equivalent, by area
- [Command line](reference/cli.md) — the `watchtower` commands, grouped
- [Glossary](reference/glossary.md) — the terms the guide uses, one line each
- [Organization policy for admins](reference/organization-policy.md) — the configuration profile keys an MDM can force, what each does, and how to check a Mac
