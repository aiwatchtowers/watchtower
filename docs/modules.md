# Watchtower module map

Business parts, code modules and related repositories: what each one is, how critical it is, which user data it touches, what it can do, and what protects it. Checked against the code at commit `bcf787c450`. No test keeps the text true. To see which folders are missing here, run this from the root of a clean checkout and read its `not in the map` lines:

```sh
python3 .claude/skills/module-review/run.py plan --map docs/modules.md --repo . --run "$(mktemp -d)/run" --wave c1
```

1. [How to read it](#how-to-read-it)
2. [Where user data lives](#where-user-data-lives)
3. [Business parts](#business-parts)
4. [Code modules](#code-modules)
5. [Repositories](#repositories)
6. [Critical modules with no contract](#critical-modules-with-no-contract)
7. [Proposed change rules](#proposed-change-rules)

## How to read it

**Level** is the worst result of a mistake in the module, not how often it changes or how much code it has. Levels were set by hand from the code; treat them as a proposal.

| Level | Meaning |
|---|---|
| C1 Critical | A mistake can leak, lose or damage user data for good, break encryption or sign-in, or act outside as the owner |
| C2 High | Handles raw private content, changes user data or runs agent code; the damage can be repaired |
| C3 Medium | Derived data or visible behaviour; can be computed again |
| C4 Low | No user data: pure helpers, presentation, test support |

A module that handles secrets (S) is C1 unless it only carries a short-lived code. A small helper has the level of the decision it makes: a command classifier of 200 lines can be C1.

| Data | Meaning |
|---|---|
| S | Secrets: tokens, passwords, keys |
| M | Raw content: messages, mail, pages, issues, events, recordings |
| P | People: profiles, attendees, voice prints |
| D | Content AI derived: digests, briefings, memory |
| O | The owner's own work: targets, chats, decisions, settings |
| C | Code and files on disk, agent session logs |
| T | Technical data: usage, cost, state |

| Effect | Meaning |
|---|---|
| E | Acts outside as the owner: sends, publishes, changes an external service |
| A | Sends data to an AI model |
| N | Uses the network or a local socket |
| R | Runs other programs |
| W | Changes rows in the database |
| F | Writes files |
| X | Deletes user data or state for good (its own temporary files do not count) |

Effects are direct ones. Most AI calls go through `ai` and `harness`, most sign-ins through `secretstore`, most SQL through `db`. **Protected by** lists [behaviour contracts](inventory/README.md) and [security surfaces](security/surfaces.md) whose code paths include the module; for a large module they can cover only some of its files.

Contracts are guarded by tests and by the rule that the owner approves a change to them. CI fails when a Go guard test that a contract names as `path::TestName` disappears, but nothing technical requires the owner's approval: there is no CODEOWNERS file, and the only Git hook is the leak check.

## Where user data lives

| Data | Where | At rest | Modules that own the write |
|---|---|---|---|
| S: account sign-ins, Quick Connection secrets | `account_secrets` in `watchtower.db`; a key file beside it on Linux and unsigned builds | Sealed on their own, also in an unencrypted database | `secretstore`, `db`, `externalmcp`, the source packages |
| S: AI provider keys | Files in the workspace and config folders | Plain files, owner-only | `providers`, `config` |
| S: database key | `dbkey.json` and the Keychain; on Linux and unsigned builds the file `dbkey.dev` beside the database | Bound to the Mac; `dbkey.dev` is a plain owner-only file, so a copy of the folder includes the key | `dbkey` |
| S: phone link and host keys | Hub folder; iPhone keychain | Files readable only by the owner; the iPhone keychain | `hub/identity`, `hub/state`, `aoh/peer` |
| M: Slack | `messages`, `reactions`, `files` | Encrypted database | `sync`, `db` |
| M: mail | `gmail_messages`, `imap_messages` | Encrypted database | `gmail`, `imap` |
| M: trackers and pages | `jira_*`, `linear_*`, `ext_documents`, `ext_comments` | Encrypted database | `jira`, `linear`, `extsync` |
| M: calendar and meetings | `calendar_events`, `meeting_transcripts` | Encrypted database | `calendar`, `caldav`, `meeting`, Mac recorder |
| M: recordings | `~/Library/Application Support/Watchtower/recordings` | Plain files, owner-only; audio deleted after 30 days by default | Mac recorder, `daemon` (cleanup) |
| M: copies for search | `kb_*`, `*_fts`, `media_items` | Encrypted database | `kb`, `media` |
| P: people | `users`, `people_cards`, `user_profile`, `voice_prints`, `voice_samples` | Encrypted database | `sync`, `guide`, Mac voice registry |
| D: AI results | Digests, briefings, tracks, ideas, recaps, `automation_outputs` | Encrypted database | The pipeline packages |
| D: memory | `<workspace>/memory`, a Git repository of Markdown | Plain files, owner-only | `memory`, `aoh/memory` |
| O: work and decisions | `targets`, `owner_asks`, `project_comments`, `ideas`, `day_plan*`, `watchman_*` | Encrypted database | `tools`, `askanswer`, `tower`, `watchman*` |
| O: automation recipes | `<workspace>/automations` (Personal), `.watchtower/automations` in a workbench folder; the queue of pushes in `automation_pushes` | Plain files; encrypted database | `automations`, `automations/authoring`, `automations/gitpush` |
| O: chats | `chat_*`; attachments and artifacts as files | Encrypted database; plain files | `chatengine`, `chatstore` |
| O: settings | `~/.config/watchtower` | Plain file; the folder is in Time Machine backups | `config` |
| C: code | The owner's own folders and worktrees | Not managed by Watchtower | `sessioncleanup`, `workbenchgit`, `reviewdiff`, agent sessions |
| T: agent analytics | `agentlog.db` | Encrypted with the database key | `agentlog`, `agentlogdb` |
| S, T: hub state | `hubstate.db`, with sealed keys and, after an upgrade from the old hub, file keys | Opened without the database key | `hub/state` |
| O: target images | `<workspace>/project_files` | Plain files, owner-only | `workbenchfiles` |
| M, C: agent runs | `<workspace>/sessions`, `<workspace>/harness/copilot-home`, `~/.local/share/watchtower/.agy-home`; OpenCode keeps its own `opencode.db` | Plain files; Copilot and Antigravity files can stay after a crash until the next call, OpenCode keeps prompts and answers | `sessionhost`, `harness/*` |
| T: load of this Mac | `<workspace>/macload` | Plain files, owner-only; minute files deleted after 7 days | `macload` |
| T: logs | `watchtower.log` and others in the workspace | Plain files; ids only, no content (FILES-01) | All, through `logredact` |

"Encrypted database" holds for new macOS workspaces and for older ones after their one-time encryption. Linux and unsigned builds encrypt too, but with the key file above, so only file permissions protect them; see [db-encryption](features/db-encryption.md) and [files-outside-db](features/files-outside-db.md).

Known ways data leaves the Mac: AI calls to a cloud provider; coding agents that talk to their own provider; writes to connected services, after an approval or under a standing grant; requests of the agent browser and of MCP servers the owner added; iCloud or the relay for the phone; the always-on host; Git pushes (approved automation recipes included) and pull requests; and the weekly Atlassian report of stored account ids, which asks for no approval.

## Business parts

A part has the level of its most critical submodule.

| Part | Level | Why it exists | Where |
|---|---|---|---|
| [Staying informed](#part-info) | C1 | See what happened and what needs you, without reading every channel. | Mac; Inbox also on iPhone; CLI |
| [Planning and commitments](#part-plan) | C1 | Keep promises, plans and decisions in one place. | Mac; CLI |
| [Meetings and voice](#part-meet) | C2 | Prepare for a meeting, record it and keep what was said. | Mac; recording and calendar on iPhone; CLI |
| [People](#part-people) | C2 | Know who you are talking to. | Mac; CLI |
| [AI chat and agent actions](#part-chat) | C1 | Ask about anything in the workspace and let the assistant act, with approval. | Mac, iPhone; CLI |
| [Knowledge and memory](#part-know) | C1 | Find anything seen before, and let the assistant remember it. | Mac; CLI; through chat on iPhone |
| [Workbench: work with coding agents](#part-bench) | C1 | Run coding-agent sessions on a folder with a board, questions and review. | Mac; follow-up and answers on iPhone and Stream Deck; CLI |
| [Automations and notifications](#part-auto) | C1 | Let routine work run by itself and tell the owner only when needed. | Mac; results and alerts on iPhone; CLI |
| [Sources and connections](#part-src) | C1 | Bring work data in, account by account. | Mac; CLI |
| [AI providers and cost](#part-ai) | C1 | Choose which AI does the work and see what it costs. | Mac; plan usage on iPhone; CLI |
| [iPhone and the relay](#part-mobile) | C1 | Follow and steer the work away from the Mac. | iPhone; Mac (hub and pairing) |
| [Always-on host](#part-host) | C1 | Keep the daemon working while the Mac sleeps. | Linux or Mac host; CLI |
| [Integrations for developers](#part-dev) | C1 | Use Watchtower from other tools. | CLI, MCP clients, Stream Deck |
| [Privacy, security and control](#part-trust) | C1 | Data stays on the Mac and under the rules of the owner and the company. | Mac; CLI; MDM |
| [App shell, onboarding and support](#part-app) | C1 | Install, start, set up and get help. | Mac; CLI |
| [Commercial and distribution](#part-biz) | C1 | How the product reaches people and what is paid. | GitHub, App Store, Homebrew, web |
| [Shared foundation](#part-core) | C1 | Technical base without its own screen. | Everywhere |

<a id="part-info"></a>

### Staying informed

| Submodule | Level | Data | What it does | Read more |
|---|---|---|---|---|
| Home | C1 | D | Start screen: what needs attention now, switches and Learn cards. | [home](guide/features/home.md), [learn](features/learn.md) |
| Inbox | C1 | MDO | One feed of cards from automations, reminders and work that waits for the owner; folders, Needs approval, Tune chat. | [inbox](guide/features/inbox.md), [inbox-core](features/inbox-core.md), [inbox-folders](features/inbox-folders.md), [inbox-rules](features/inbox-rules.md), [inbox-setup](features/inbox-setup.md) |
| Attention detection | C2 | MP | Finds mentions, DMs, replies and mail addressed to the owner and closes them when answered. No AI. | [attention-detection](features/attention-detection.md) |
| Catch Up | C3 | MD | Recap of a period the owner was away for. | [catch-up](guide/features/catch-up.md), [catchup](features/catchup.md) |
| Briefing | C3 | D | One morning read of the day. | [briefings](guide/features/briefings.md) |
| Digests | C2 | MD | Per-channel Slack summaries, and stream digests of mail and Jira. | [digests](guide/features/digests.md) |
| Tracks | C3 | MD | The story of a topic across channels, automatic or defined by the owner. | [tracks](guide/features/tracks.md) |
| Statistics | C3 | MP | Activity by channel and by person. | [statistics](guide/features/statistics.md) |
| Reaction commands | C2 | MO | A Slack reaction becomes a Watchtower action. | [reaction-commands](features/reaction-commands.md) |

- **Go:** `briefing`, `catchup`, `customtracks`, `digest`, `freshstart`, `inbox`, `inboxfeed`, `inboxfolders`, `inboxrules`, `inboxsetup`, `inboxtune`, `reactioncmd`, `tracks`
- **Swift and others:** Views/Home, Inbox, CatchUp, Briefings, Digests, Tracks, Statistics

<a id="part-plan"></a>

### Planning and commitments

| Submodule | Level | Data | What it does | Read more |
|---|---|---|---|---|
| Targets | C1 | OM | Goals and commitments with levels, links and statuses. | [targets](guide/features/targets.md), [target-brief-chat](features/target-brief-chat.md) |
| Day Plan | C3 | O | Time blocks and a backlog for the day. | [day-plan](guide/features/day-plan.md) |
| Ideas & Decisions | C3 | MD | Registry of ideas and decisions found in the sources. | [ideas-and-decisions](guide/features/ideas-and-decisions.md), [ideas-decisions-registry](features/ideas-decisions-registry.md) |
| Issue trackers | C1 | SM | Jira and Linear issues next to targets, tracks and workbenches. | [jira-and-linear](guide/features/jira-and-linear.md) |

- **Go:** `dayplan`, `ideas`, `issuekey`, `jirakey`, `targets`
- **Swift and others:** Views/Targets, DayPlan, Ideas, Jira, QuickCapture

<a id="part-meet"></a>

### Meetings and voice

| Submodule | Level | Data | What it does | Read more |
|---|---|---|---|---|
| Calendar | C2 | MP | Events of all connected calendars. | [calendar-and-meeting-prep](guide/features/calendar-and-meeting-prep.md) |
| Meeting prep | C3 | DP | AI notes about attendees and context before a call. | [calendar-and-meeting-prep](guide/features/calendar-and-meeting-prep.md) |
| Recording and transcripts | C2 | MP | On-device recording, transcription, speakers, chapters, notes; private meetings and export. | [meeting-recording](guide/features/meeting-recording.md), [meeting-transcriber](features/meeting-transcriber.md), [private-meetings](features/private-meetings.md) |
| Voices | C2 | P | Registry of known voices that names speakers. | [meeting-transcriber](features/meeting-transcriber.md) |
| Dictation | C3 | M | Speech to text in any field. | [voice-dictation](guide/features/voice-dictation.md), [voice-dictation](features/voice-dictation.md) |

- **Go:** `meeting`
- **Swift and others:** Views/Calendar, Voices; Services/Transcription, MacDictation

<a id="part-people"></a>

### People

| Submodule | Level | Data | What it does | Read more |
|---|---|---|---|---|
| People cards | C2 | PD | Analysis and coaching advice per colleague, built from digests. | [people](guide/features/people.md) |

- **Go:** `guide`
- **Swift and others:** Views/People

<a id="part-chat"></a>

### AI chat and agent actions

| Submodule | Level | Data | What it does | Read more |
|---|---|---|---|---|
| Chats | C1 | MO | Main assistant chat, projects and history; one Go engine for Mac and iPhone. | [ai-chat](guide/features/ai-chat.md), [unified-chat](features/unified-chat.md) |
| Embedded chats | C2 | MO | Small chats beside a target, a track, a meeting, an idea or a question. | [embedded-chat](features/embedded-chat.md), [ask-explain-chat](features/ask-explain-chat.md) |
| Artifacts | C2 | OD | Documents, pages and previews the chat makes and edits. | [ai-chat-artifacts](guide/features/ai-chat-artifacts.md), [html-artifacts](features/html-artifacts.md) |
| Agent actions | C1 | MO | Proposed writes (Slack, Jira, Confluence, targets) that the owner approves. | [ai-chat-actions](guide/features/ai-chat-actions.md), [agent-actions](features/agent-actions.md), [slack-send](features/slack-send.md) |
| Permissions and sandbox | C1 | SC | What a chat may run, read or open. | [ai-chat-permissions](guide/features/ai-chat-permissions.md), [chat-workbench-parity](features/chat-workbench-parity.md) |
| In-app help | C4 | - | Answers from the built-in user guide. | [in-app-help](features/in-app-help.md) |

- **Go:** `ai`, `chat`, `chatartifact`, `chatdir`, `chatengine`, `chatsandbox`, `chatstore`, `foldertools`, `ownerconfirm`, `repl`, `shellread`, `skills`, `slackconnector`, `tools`
- **Swift and others:** Views/Chat, Actions; Services/ChatSurfaces; WatchtowerChat

<a id="part-know"></a>

### Knowledge and memory

| Submodule | Level | Data | What it does | Read more |
|---|---|---|---|---|
| Knowledge search | C2 | M | Local index over messages, mail, issues, meetings, pages and images. | [search-and-knowledge](guide/features/search-and-knowledge.md), [knowledge-search](features/knowledge-search.md) |
| Confluence | C1 | M | Synced spaces in search, and page editing from the chat. | [confluence-knowledge-connector](features/confluence-knowledge-connector.md), [confluence-page-editing](features/confluence-page-editing.md) |
| Images as knowledge | C2 | M | AI descriptions of images found in synced content. | [media-knowledge](features/media-knowledge.md) |
| Memory | C2 | DPO | A readable vault of what the assistant learned. | [memory](guide/features/memory.md), [memory](features/memory.md) |

- **Go:** `confluenceedit`, `doclinks`, `extract`, `kb`, `media`, `memory`
- **Swift and others:** Views/Memory

<a id="part-bench"></a>

### Workbench: work with coding agents

| Submodule | Level | Data | What it does | Read more |
|---|---|---|---|---|
| Board and targets | C2 | O | Task tree the owner and the agents share. | [board-and-targets](guide/features/workbench/board-and-targets.md), [workbench-board](features/workbench-board.md) |
| Sessions and terminal | C1 | CO | Agent sessions in terminals that survive an app restart; workchat feed, worktrees, cleanup. | [sessions](guide/features/workbench/sessions.md), [workbench-session-host](features/workbench-session-host.md), [session-chat-feed](features/session-chat-feed.md) |
| Asks and comments | C1 | O | Questions, checks and reviews that wait for the owner. | [asks](guide/features/workbench/asks.md) |
| Spec and plan review | C3 | O | An independent reviewer reads a document before the owner. | [spec-review](guide/features/workbench/spec-review.md), [spec-review](features/spec-review.md) |
| Diff and branch review | C2 | C | Review of the code an agent changed. | [diff-review](guide/features/workbench/diff-review.md), [diff-reviewer](features/diff-reviewer.md) |
| Code viewer | C2 | C | Code browsing, symbol index and search. | [code-viewer](guide/features/workbench/code-viewer.md), [code-navigation](features/code-navigation.md) |
| Folders and Git | C1 | C | Several folders on one bench, branches, merge. | [folders](guide/features/workbench/folders.md) |
| Agent bus | C2 | O | Messages, channels and claims between sessions. | [agents-together](guide/features/workbench/agents-together.md), [agent-bus](features/agent-bus.md) |
| Agent browser | C1 | SM | A browser agents use after the owner grants a site. | [agent-browser](guide/features/workbench/agent-browser.md), [agent-browser](features/agent-browser.md) |
| Watchman | C1 | OC | Learns how the owner decides, runs sessions handed to it, and works on a goal: starts, checks, restarts and closes its sessions. | [watchman](guide/features/watchman.md), [watchman](features/watchman.md) |
| Agent analytics and coach | C1 | CT | History, cost and quality of agent sessions; proposals to improve the setup. | [agent-analytics](guide/features/agent-analytics.md), [agent-coach](guide/features/agent-coach.md), [agent-coach](features/agent-coach.md) |
| Instructions and tuning | C2 | O | Owner rules for agents, methodology, tuning chat, skill pack. | [tuning-session](guide/features/tuning-session.md), [tuning-session (note)](features/tuning-session.md), [agent-instructions](features/agent-instructions.md) |

- **Go:** `agentbrowser`, `agentbus`, `agentfiles`, `agentkind`, `agentlog`, `agentlogdb`, `agentreport`, `askanswer`, `asks`, `browserwire`, `coach`, `codeindex`, `codesearch`, `codewalk`, `devpack`, `gitbin`, `gitdir`, `instructions`, `orchestrator`, `peerorigin`, `plantask`, `reviewai`, `reviewdiff`, `reviewmap`, `rollout`, `sessionagent`, `sessioncleanup`, `sessionfeed`, `sessionhost`, `sessionline`, `sessionmsg`, `sessionreport`, `sessionstart`, `sessionstate`, `specreview`, `terminal`, `tuning`, `watchman`, `watchmanact`, `watchmanblock`, `watchmangoal`, `workbenchcheck`, `workbenchdocs`, `workbenchfiles`, `workbenchfolders`, `workbenchgit`, `workbenchmethod`
- **Swift and others:** Views/Workbench, Watchman, AgentBrowser, Comments; Services/SessionHost, AgentBrowser

<a id="part-auto"></a>

### Automations and notifications

| Submodule | Level | Data | What it does | Read more |
|---|---|---|---|---|
| Recipes | C1 | MO | Owner-written automations on a schedule, on an event or by hand; recipes in Git folders are pushed to the repository's main after an approval. | [automations](guide/features/automations.md), [automations-in-git](guide/features/automations-in-git.md), [automations](features/automations.md) |
| Built-in automations | C2 | MD | Morning brief and other ready recipes. | [automations-built-in](guide/features/automations-built-in.md), [built-in-automations](features/built-in-automations.md) |
| Card layouts | C3 | D | How a result looks in the Inbox. | [automations-card-look](guide/features/automations-card-look.md), [inbox-card-blocks](features/inbox-card-blocks.md) |
| Notifications | C3 | O | Which events reach which device. | [notifications](guide/features/notifications.md), [notifications](features/notifications.md) |

- **Go:** `automations`, `notify`
- **Swift and others:** Views/Automations, Notifications

<a id="part-src"></a>

### Sources and connections

| Submodule | Level | Data | What it does | Read more |
|---|---|---|---|---|
| Slack | C1 | SMP | Several workspaces; Live (through the owner's AI connector) and Full modes; adaptive sync. | [slack](guide/connect/slack.md), [slack-multi-account](features/slack-multi-account.md), [slack-live](features/slack-live.md), [slack-full](features/slack-full.md) |
| Google | C1 | SMP | Gmail and Calendar, several accounts. | [google](guide/connect/google.md), [google-multi-account](features/google-multi-account.md) |
| Mail and calendar over open protocols | C1 | SMP | IMAP, Outlook, CalDAV and ICS. | [mail](guide/connect/mail.md), [calendar](guide/connect/calendar.md) |
| Atlassian | C1 | SMP | Jira Cloud and Confluence. | [jira](guide/connect/jira.md), [confluence](guide/connect/confluence.md), [jira-multi-account](features/jira-multi-account.md) |
| Linear | C1 | SMP | Issues of Linear workspaces. | [linear](guide/connect/linear.md), [linear](features/linear.md) |
| Quick Connections | C1 | SM | MCP servers the owner adds. | [quick-connections](guide/connect/quick-connections.md), [quick-connections](features/quick-connections.md) |
| Company setup | C1 | S | One link that connects all company services. | [company-setup](guide/start/company-setup.md), [company-setup](features/company-setup.md) |
| Connect with an agent | C1 | S | An assistant walks the owner through a sign-in. | [connect-with-an-agent](guide/features/connect-with-an-agent.md), [agent-connect](features/agent-connect.md) |
| Sync and history | C1 | M | Background sync, backfill, deletions and edits at the source. | [history-backfill](guide/concepts/history-backfill.md), [history-backfill](features/history-backfill.md), [source-deletions](features/source-deletions.md) |

- **Go:** `atlassianpdr`, `auth`, `caldav`, `calendar`, `company`, `companybundle`, `confluence`, `connectmcp`, `connectplay`, `connectwire`, `dpop`, `externalmcp`, `extsync`, `gmail`, `historybackfill`, `imap`, `jira`, `linear`, `mcpoauth`, `oauthclient`, `oauthpage`, `slack`, `slackapp`, `slackauth`, `slackbackfill`, `slackconnect`, `slacklive`, `slackmanifest`, `slackmode`, `sourcediff`, `sync`
- **Swift and others:** Views/Connections, Company; Services/Connect

<a id="part-ai"></a>

### AI providers and cost

| Submodule | Level | Data | What it does | Read more |
|---|---|---|---|---|
| Providers and harnesses | C1 | SM | Claude, Codex, Copilot, OpenCode, Antigravity and local Ollama. | [ai-providers-and-cost](guide/concepts/ai-providers-and-cost.md), [model-provider-registry](features/model-provider-registry.md), [adding-a-harness](features/adding-a-harness.md), [agy-harness](features/agy-harness.md) |
| Quota routing | C2 | M | Move work to the other provider when a quota ends. | [provider-fallback](features/provider-fallback.md) |
| Usage and plan limits | C3 | T | Ledger of AI calls and the state of subscription plans. | [plans](guide/features/plans.md), [llm-usage-ledger](features/llm-usage-ledger.md), [claude-plan-limits](features/claude-plan-limits.md) |
| Prompts | C2 | O | Stored prompts and their tuning. | [ai-pipelines](features/ai-pipelines.md) |

- **Go:** `agentloop`, `harness`, `llmusage`, `planusage`, `pricing`, `prompts`, `providerhealth`, `providerrouting`, `providers`, `replyschema`, `sessions`, `streamline`
- **Swift and others:** Views/Usage, Settings

<a id="part-mobile"></a>

### iPhone and the relay

| Submodule | Level | Data | What it does | Read more |
|---|---|---|---|---|
| iPhone app | C1 | SMO | Now, Inbox, chats, workbench, calendar, recording, usage. | [iphone](guide/features/iphone.md), [mobile-companion](features/mobile-companion.md) |
| Hub | C1 | SMO | Mac side that publishes data and runs the phone's actions. | [go-hub](features/go-hub.md), [live-link](features/live-link.md) |
| Transports | C1 | S | CloudKit, or the paid end-to-end-encrypted relay. | [iphone-relay](guide/features/iphone-relay.md), [relay-client](features/relay-client.md) |
| Alerts | C2 | O | Push alerts for asks and work. | [iphone-alerts](guide/features/iphone-alerts.md) |

- **Go:** `hub`, `termqr`, `wiretime`
- **Swift and others:** WatchtowerMobile, WatchtowerKit, WatchtowerCloudBridge

<a id="part-host"></a>

### Always-on host

| Submodule | Level | Data | What it does | Read more |
|---|---|---|---|---|
| Always-on hub | C1 | SMO | A second host with one writer at a time and a hand-back journal. | [always-on-host](guide/start/always-on-host.md), [always-on-hub](features/always-on-hub.md) |
| Headless service | C2 | T | The daemon under systemd or launchd. | [headless-host](guide/features/headless-host.md) |

- **Go:** `aoh`, `service`

<a id="part-dev"></a>

### Integrations for developers

| Submodule | Level | Data | What it does | Read more |
|---|---|---|---|---|
| MCP server | C1 | MO | Read-only Watchtower data for any MCP client. | [mcp-server](features/mcp-server.md), [developer-surface](features/developer-surface.md) |
| Claude Code and Codex integration | C2 | CO | Skill pack, hooks and tools for coding agents. | [claude-code-integration](guide/features/claude-code-integration.md) |
| Stream Deck | C1 | OT | Answer asks, approvals and reviews and start automations from hardware keys; plan limits and the Mac's load on a key. | [stream-deck](guide/features/stream-deck.md), [stream-deck](features/stream-deck.md) |

- **Go:** `mcp`
- **Swift and others:** Views/Tools; streamdeck

<a id="part-trust"></a>

### Privacy, security and control

| Submodule | Level | Data | What it does | Read more |
|---|---|---|---|---|
| Local storage and encryption | C1 | SM | Encrypted database, key bound to the Mac, recovery phrase. | [privacy](guide/concepts/privacy.md), [db-encryption](features/db-encryption.md), [files-outside-db](features/files-outside-db.md) |
| Consent and local-only AI | C1 | M | Background AI needs a yes; chosen raw data goes only to a local model, unless the owner lets it go to the cloud when that model is unavailable. | [background-ai-consent](features/background-ai-consent.md), [local-only-raw-data](features/local-only-raw-data.md) |
| Organization policy | C1 | T | Settings a company forces through MDM. | [managed-by-your-organization](guide/concepts/managed-by-your-organization.md), [mdm-policy](features/mdm-policy.md) |
| Revoked access | C1 | MS | Data of a revoked account is wiped. | [revoked-access](guide/concepts/revoked-access.md), [revoke-purge](features/revoke-purge.md) |
| Audit and read limits | C2 | T | Limits and a log for bulk reads of company data. | [bulk-read-limits](features/bulk-read-limits.md) |

- **Go:** `aiconsent`, `auditlog`, `backupexclude`, `dbencrypt`, `dbkey`, `localonly`, `localsetup`, `logredact`, `netsec`, `policy`, `purge`, `secretstore`
- **Swift and others:** Views/Settings; WatchtowerCore/Database/Key

<a id="part-app"></a>

### App shell, onboarding and support

| Submodule | Level | Data | What it does | Read more |
|---|---|---|---|---|
| Onboarding and first run | C3 | O | Goals, connections, welcome tour, Learn cards. | [welcome-tour](guide/features/welcome-tour.md), [onboarding-v2](features/onboarding-v2.md), [first-run](features/first-run.md), [modules](features/quiet-start.md) |
| Feature Manager | C2 | O | Turn product parts on and off. | [features-on-and-off](guide/concepts/features-on-and-off.md), [feature-manager](features/feature-manager.md) |
| Menu bar, daemon and updates | C1 | T | Tray, background process, self-update. | [menu-bar-and-updates](guide/features/menu-bar-and-updates.md), [tray-daemon-lifecycle](features/tray-daemon-lifecycle.md) |
| Mac load | C3 | T | CPU, memory and disk of this Mac; off by default. | [mac-load](guide/features/mac-load.md), [mac-load](features/mac-load.md) |
| Report a Problem | C2 | T | Privacy-safe diagnostics. | [report-a-problem](features/report-a-problem.md) |

- **Go:** `diagnostics`, `features`, `learn`, `macload`
- **Swift and others:** App; Views/Onboarding, WelcomeTour, Settings, Sidebar, ReportProblem

<a id="part-biz"></a>

### Commercial and distribution

| Submodule | Level | Data | What it does | Read more |
|---|---|---|---|---|
| Relay subscription | C2 | T | In-app purchase on the iPhone that pays for the hosted relay. | [iphone-relay](guide/features/iphone-relay.md) |
| Mac distribution | C1 | - | Signed GitHub releases, install script, Homebrew cask, in-app update. | [setup](guide/start/setup.md) |
| App Store | C3 | - | Listing, screenshots and export compliance of the iPhone app. | [iphone-listing](appstore/iphone-listing.md), [export-compliance](appstore/export-compliance.md) |
| Website | C3 | - | Landing page and published guide (the `lending` repository). | - |
| Legal | C3 | - | Privacy policy and Google verification. | [privacy-policy](legal/privacy-policy.md), [google-verification](legal/google-verification.md) |
| Company offer | C4 | - | Company setup and MDM material for organizations. | [company-setup](guide/start/company-setup.md), [organization-policy](guide/reference/organization-policy.md) |

- **Go:** none of its own.
- **Other:** `packaging/homebrew-tap`, `scripts/install.sh`, `scripts/build-app.sh`, `.github/workflows/release.yml`, `docs/appstore`, `docs/legal`, `docs/mdm`
- **Swift and others:** WatchtowerMobile/Sources/App/Relay; WatchtowerMobile/Sources/Features/Settings (subscription)

<a id="part-core"></a>

### Shared foundation

| Submodule | Level | Data | What it does | Read more |
|---|---|---|---|---|
| Database | C1 | SMPDO | SQLite schema, migrations, lock metrics. | [db-lock-metrics](features/db-lock-metrics.md), [db-compact](features/db-compact.md) |
| Daemon | C2 | MO | The cycle that syncs sources and runs pipelines. | [daemon-cycle](features/daemon-cycle.md) |
| Tower interface | C1 | O | Typed commands every client uses to reach the data. | [tower-interface](features/tower-interface.md) |
| Design system | C4 | - | Components and tokens for Mac and iPhone. | [desktop-style-guide](design/desktop-style-guide.md) |

- **Go:** `config`, `daemon`, `db`, `dbfile`, `dbshell`, `dbtest`, `docscheck`, `fsutil`, `gittest`, `inventory`, `lockstats`, `logcanary`, `pathglob`, `platform`, `powerstate`, `proctest`, `sqlcipher`, `textutil`, `tower`, `transporttest`, `ui`
- **Swift and others:** WatchtowerCore, DesignKit, WatchtowerInterface

## Code modules

### Top level

| Folder | Level | What it is |
|---|---|---|
| `main.go`, `cmd/` | C1 | The `watchtower` binary: CLI, daemon and helper processes |
| `internal/` | C1 | Go backend, all packages below |
| `WatchtowerDesktop/` | C1 | Mac app (SwiftUI) |
| `WatchtowerMobile/` | C1 | iPhone app (SwiftUI) |
| `WatchtowerKit/` | C1 | Shared Swift: sync, encryption, relay client, phone models, design tokens |
| `WatchtowerChat/` | C1 | Shared chat UI and wire types |
| `WatchtowerChatText/` | C3 | Shared chat text helpers: artifact parser, Markdown runs, quote reply |
| `WatchtowerInterface/` | C2 | Swift side of the tower interface, mostly generated from Go |
| `streamdeck/` | C1 | Stream Deck plugin (JavaScript); answers asks and approvals and starts automations as the owner |
| `scripts/` | C1 | Build, signing, release, lint and check scripts; the installer users run |
| `.github/`, `.golangci.yml` | C1 | CI and release workflows, rules of the Go lint |
| `packaging/` | C1 | Source of the Homebrew cask |
| `docs/` | C3 | Guide (built into the app), feature notes, contracts, specs, legal, App Store |
| `.claude/`, `.agents/`, `.watchtower/` | C3 | Skills, agents and workbench rules for coding agents |
| `assets/` | C4 | Images for the README and the app |
| `spikes/` | C4 | Throwaway experiments (`webkit-browser`) |

### CLI commands (`cmd`)

Root commands of `watchtower`; most have subcommands. The level is that of the most dangerous subcommand.

| Command | Level | What it does |
|---|---|---|
| `accounts` | C1 | Commands over the accounts of every source |
| `actions` | C1 | Proposed assistant actions: list, approve, reject, retry, tool trust |
| `agents` | C3 | Analytics of the coding-agent sessions run in a workbench |
| `ai` | C1 | AI provider interface (used by desktop app) |
| `aoh` | C1 | Set up this host as the workspace's always-on hub |
| `ask` | C2 | Ask a question about your Slack workspace |
| `auth` | C1 | Authenticate with Slack via OAuth |
| `automations` | C1 | Manage automations: recipes the daemon runs on a schedule or on demand; `push` sends approved ones to Git |
| `backfill` | C3 | History backfill of newly connected sources |
| `briefing` | C3 | Show today's daily briefing |
| `browser` | C1 | The agent browser: open, read and act on the pages the owner granted |
| `caldav` | C1 | CalDAV / ICS calendar integration |
| `calendar` | C1 | Show upcoming calendar events |
| `catchup` | C3 | Recap a window you were away for |
| `channels` | C2 | List channels; exclude a channel from sync or include it again |
| `chat` | C1 | Chat helpers (used by the desktop app) |
| `chat-rules` | C1 | The commands, folders and sites a chat may use without asking |
| `coach` | C1 | Coach proposals: accept (may change agent permissions or open a pull request) and roll back |
| `code` | C3 | Code navigation for a workbench folder (symbol index, text search) |
| `company` | C1 | Company bundles: the apps a company set Watchtower up with |
| `config` | C1 | Manage watchtower configuration |
| `confluence` | C1 | Confluence spaces synced into knowledge search |
| `connections` | C1 | Manage external MCP connections (Quick Connections) |
| `day-plan` | C3 | Manage personalized daily plans |
| `db` | C1 | Database management commands |
| `decisions` | C3 | Show decisions extracted from Slack conversations |
| `diagnostics` | C2 | Print a privacy-safe summary for a bug report |
| `digest` | C2 | Show AI-generated digests of channel activity |
| `features` | C2 | Manage Watchtower's product-pillar feature toggles |
| `feedback` | C3 | Rate AI-generated content (digests, tracks, decisions) |
| `gmail` | C1 | Gmail integration |
| `google` | C1 | Google account integration |
| `guide` | C4 | The embedded user guide |
| `hub` | C1 | The phone hub |
| `ideas` | C3 | Inspect and mine the ideas & decisions registry |
| `imap` | C1 | IMAP email integration |
| `inbox` | C2 | Show messages awaiting your response |
| `instructions` | C2 | Show and edit the owner's agent instructions (session and target procedure) |
| `integrate` | C2 | Wire Watchtower into your coding agent |
| `jira` | C1 | Jira Cloud integration (multiple Atlassian sites supported) |
| `kb` | C2 | Local knowledge search index |
| `linear` | C1 | Linear integration (multiple workspaces supported) |
| `logs` | C3 | View sync log output |
| `mcp` | C1 | MCP server: read-only by default; `--workbench` can write, `--chat` and `--targets` create proposals |
| `meeting-prep` | C1 | Meeting preparation; also transcripts: show, export, mark private |
| `memory` | C2 | Inspect and manage the assistant memory vault |
| `outlook` | C1 | Outlook/Office365 email integration |
| `people` | C2 | Show people cards (unified analysis + coaching) |
| `policy` | C3 | Show the settings your organization forces through its MDM |
| `profile` | C2 | Show current user profile |
| `prompts` | C2 | Manage AI prompt templates |
| `reaction-commands` | C2 | Drive Watchtower by reacting to Slack messages (owner reaction → agent-action) |
| `remind` | C3 | Schedule a reminder that surfaces in the inbox once due |
| `service` | C2 | Run the daemon under this host's service manager (headless hosts) |
| `slack` | C1 | Slack workspace integration (multiple workspaces supported) |
| `status` | C3 | Show workspace sync status and statistics |
| `sync` | C2 | Sync Slack; with `--daemon` runs the background daemon, `sync stop` ends it and running chat turns |
| `targets` | C2 | Manage hierarchical goals (targets) with levels and relationships |
| `tasks` | C2 | (deprecated) renamed to 'targets' |
| `terminal` | C2 | Embedded terminal session helpers (used by the desktop app) |
| `tools` | C2 | Call the read-only data tools from the console |
| `tracks` | C3 | Show auto-generated informational tracks |
| `trends` | C3 | Show weekly trending topics and team pulse |
| `tune` | C2 | Auto-suggest prompt improvements based on feedback |
| `usage` | C3 | Usage of your AI plans |
| `users` | C3 | List synced users |
| `version` | C4 | Print version information |
| `watch` | C3 | Manage the watch list for channels and users |
| `watchman` | C1 | Watchman: learns how the owner decides in a workbench |
| `workbench` | C1 | Manage workbenches: folder-bound boards (board, comments) |
| `workspace` | C1 | Manage the local workspace (data directory and database) |

### Go packages (`internal`)

176 modules, 272 packages with the nested ones: 89 at C1, 67 at C2, 64 at C3, 52 at C4. Grouped by business part; nested packages follow their parent. The number after a name is how many other `internal` packages import it, tests left out.

#### Staying informed: Go

| Module | Level | Data | Effects | What it does | Worst mistake | Protected by |
|---|---|---|---|---|---|---|
| `briefing` (3) | C3 | DM | AW | Provides the daily briefing generation pipeline. | A wrong or missing morning brief; it can be generated again | [automations](inventory/automations.md) |
| `catchup` | C3 | DM | AW | Builds an on-demand absence recap: one persisted document per time window composed from the summaries Watchtower already keeps plus the items that arrived for the owner in that window (inbox, tracks, targets). | A recap leaves out something important | [catchup](inventory/catchup.md) |
| `customtracks` (2) | C3 | MD | AW | Scans user-authored custom tracks (tracks with origin='custom') over recent cross-source activity and produces an event timeline (track_events) of relevant updates. | False or missed track events | [tracks](inventory/tracks.md) |
| `digest` (37) | C2 | MD | ARWF | Provides digest generation and pipeline for summarizing workspace conversations. | Raw messages go to the wrong model; every feature built on digests gets bad input | [history-backfill](inventory/history-backfill.md), [local-only](inventory/local-only.md) |
| `freshstart` (3) | C2 | MDO | WX | Clears the old Inbox once and remembers what was there, so that the detectors do not bring it back. | More than the Inbox is deleted, or something that still needs the owner never comes back | [inbox-pulse](inventory/inbox-pulse.md), [account-purge](inventory/account-purge.md) |
| `inbox` (2) | C2 | MP | AW | Detects messages awaiting the owner's response and resolves them by rule. | A message that needs the owner is never shown, or is closed too early | [inbox-pulse](inventory/inbox-pulse.md), [owner-identity](inventory/owner-identity.md); surface: llm-injection |
| `inboxfeed` (6) | C2 | DO | WX | The one Inbox implementation: it builds the feed both clients draw (inbox.feed) from one read-only snapshot. | Cards or approvals disappear from both the Mac and the phone | [inbox-folders](inventory/inbox-folders.md), [reaction-commands](inventory/reaction-commands.md) |
| `inboxfeed/feedtest` | C4 | - | - | Seeds an Inbox of the size the speed gates are measured on, for BenchmarkInboxFeedBuild and the socket round-trip benchmark. | Test support | [inbox-folders](inventory/inbox-folders.md), [reaction-commands](inventory/reaction-commands.md) |
| `inboxfolders` (3) | C3 | O | WX | The Inbox menu's folder tree: its rules (the fixed root and Needs approval, depth, count, titles, icons, slugs) and its five writes. | The folder tree or its order is lost | [inbox-folders](inventory/inbox-folders.md) |
| `inboxrules` (4) | C2 | - | - | Decides which of the owner's Inbox rules an item follows: first, folded or neither. | A message that needs the owner is folded | [inbox-pulse](inventory/inbox-pulse.md) |
| `inboxsetup` (1) | C2 | MPO | AW | Serves the Inbox setup: the rules and guesses, the save, and the AI draft from the owner's words. | A rule names a person the owner did not mean, and their messages are folded | [inbox-pulse](inventory/inbox-pulse.md); surface: llm-injection |
| `inboxtune` (1) | C3 | O | W | Holds the tools of the Inbox's Tune chat, served on the tools.SurfaceInboxTuning surface. | The chat changes the wrong Inbox rule | [inbox-folders](inventory/inbox-folders.md) |
| `reactioncmd` (2) | C2 | MO | AW | Turns the owner's Slack reactions into Watchtower agent-actions: a reaction whose emoji is in the dictionary (reaction_command_map) becomes a command that gathers the reacted message's context and dispatches a. | A reaction starts the wrong action, or the same action twice | [reaction-commands](inventory/reaction-commands.md); surface: llm-injection |
| `tracks` (2) | C3 | MD | AW | Provides per-channel extraction of action-item tracks with cross-channel merging. | Tracks merge wrongly or repeat | [tracks](inventory/tracks.md) |

#### Planning and commitments: Go

| Module | Level | Data | Effects | What it does | Worst mistake | Protected by |
|---|---|---|---|---|---|---|
| `dayplan` (2) | C3 | OD | AWX | Builds personalized daily plans aggregating tasks, calendar, briefing, Jira, and people signals into time-blocks plus a backlog. | A wrong plan, or the owner's edits are overwritten | - |
| `ideas` (4) | C3 | MD | AWF | Mines ideas and decisions from Slack digests, meeting transcripts, Gmail, and Jira into a durable registry (internal/db/ideas.go). | Ideas or decisions are lost or invented | [history-backfill](inventory/history-backfill.md), [ideas](inventory/ideas.md) |
| `issuekey` (1) | C3 | M | W | The tracker-neutral issue-key detector: it finds "ABC-123" keys in Slack messages, tracks and digest decisions and links each to the tracker that owns its prefix. | Issues link to the wrong tracker | [tracks](inventory/tracks.md) |
| `jirakey` (4) | C4 | - | - | Finds and normalises issue keys in text. | Issue keys are not recognised in text | - |
| `targets` (1) | C2 | OM | AW | Provides AI-powered extraction and linking of hierarchical goals. | The owner's commitments are changed, duplicated or lost | - |

#### Meetings and voice: Go

| Module | Level | Data | Effects | What it does | Worst mistake | Protected by |
|---|---|---|---|---|---|---|
| `meeting` (1) | C2 | MPD | AW | Provides meeting preparation using AI analysis of attendee context from tracks, inbox, tasks, and people cards. | Private meeting text leaks, or a recap is lost | [meetings](inventory/meetings.md); surface: data-lifecycle |

#### People: Go

| Module | Level | Data | Effects | What it does | Worst mistake | Protected by |
|---|---|---|---|---|---|---|
| `guide` (1) | C2 | PD | AWF | People cards: analysis and advice per colleague (not the user guide). | A wrong or hurtful judgement about a colleague is stored and shown | - |

#### AI chat and agent actions: Go

| Module | Level | Data | Effects | What it does | Worst mistake | Protected by |
|---|---|---|---|---|---|---|
| `ai` (13) | C2 | MO | AR | Provides AI/Claude integration for querying and analyzing workspace data. | All AI calls through this client break or carry the wrong data | [quick-connections](inventory/quick-connections.md) |
| `chat` (9) | C1 | MO | ARNF | The main AI Chat's engine: the protocol-v2 events a `watchtower ai session` process streams to the Desktop app, the translator from Claude's stream-json into those events, the system prompt. | A tool runs without the owner's approval, or outside the sandbox | [agent-browser](inventory/agent-browser.md), [chat](inventory/chat.md), [local-only](inventory/local-only.md); surface: llm-injection |
| `chat/blocks` (2) | C3 | - | - | Holds the system-prompt text shared by the main AI Chat (internal/chat) and the CLI ask/repl prompt (internal/ai): the read-tool list, the data-access rules, the workflow and the Slack linking rules — one copy. | Chat rules in the prompt change for every chat | [chat](inventory/chat.md); surface: llm-injection |
| `chat/connectorpolicy` (2) | C1 | MO | - | The pure decision table behind the claude.ai session gate: every can_use_tool request the warm main-chat session sends is classified here as Allow, Ask (an approval card) or Deny. | A connector write is allowed without an approval card | [agent-browser](inventory/agent-browser.md), [chat](inventory/chat.md); surface: llm-injection |
| `chat/helperline` (2) | C4 | O | - | What a chat learns from its agent about a helper (a sub-agent of the running turn), in no harness's own words. | A helper line in the chat reads wrong | [chat](inventory/chat.md); surface: llm-injection |
| `chat/listenstub` | C4 | - | - | A test stand-in for `watchtower ai session --listen`: a test binary whose TestMain sees Env set runs Main instead of its tests, so the chat engine's tests (and the daemon's) spawn. | Test support | [chat](inventory/chat.md); surface: llm-injection |
| `chatartifact` (1) | C3 | O | - | Changes a chat artifact by passages: the pure half of the artifact_edit tool. | An edit lands on the wrong passage of a document | - |
| `chatdir` (3) | C2 | O | - | Names the folder a chat works in and the database file it belongs to: the path rules only, nothing here creates or locks a folder (internal/chat does). | A chat works in the wrong folder or on the wrong database | - |
| `chatengine` (3) | C1 | MO | ARNWFX | The main chat's engine: the only writer of the main chat's turns. | Chat history is lost or duplicated, or an approval is applied wrongly | [chat](inventory/chat.md); surface: llm-injection, local-endpoints |
| `chatsandbox` (6) | C1 | SC | - | Holds what a chat child may never touch: the secret paths the chat permission gate refuses and the sandbox profile denies, and the macOS-protected folders the gate must not even stat. | A chat process can read secrets or protected folders | - |
| `chatstore` (6) | C2 | OM | WFX | Holds the chat's stored-data helpers that the hub shares with the Desktop's Swift code. | Chat messages, drafts or attachments are lost | [chat](inventory/chat.md) |
| `foldertools` (3) | C2 | C | A | Serves one folder to a model through three read-only MCP tools: folder_list, folder_search and folder_read. | A model reads files outside the folder it was given | [llm-transport](inventory/llm-transport.md) |
| `ownerconfirm` (6) | C1 | O | NR | Asks the running Watchtower Desktop to confirm an owner-only CLI gesture: the CLI sends one request over the Unix socket the Desktop serves in the workspace directory. | An owner-only command runs without the owner | surface: llm-injection, local-endpoints |
| `repl` | C3 | MD | AW | Provides an interactive REPL for Claude interaction with workspace data. | The terminal chat gives wrong answers | - |
| `shellread` (3) | C1 | C | - | Reads a shell command line the way Watchman's hard limits and the chat permission gate need: split into commands, words unquoted, shapes it cannot see into marked hidden. | A dangerous command is read as safe | - |
| `skills` (4) | C3 | O | F | The assistant-skill catalog: one markdown file per skill in `<workspace>/skills`, loadable on demand by the assistant during a Discuss chat. | The assistant follows wrong or missing skill text | - |
| `slackconnector` (3) | C1 | M | - | The one list of the owner's Slack connector tools (the claude.ai Slack connector and the Codex Slack app share the tool names) and the names they carry on each path. | A new Slack write tool is not recognised as a write | - |
| `tools` (17) | C1 | MOP | EAWX | The assistant's tool registry — the single catalog of what the assistant can do, with per-tool access class and trust. | A write runs without approval, or the wrong target, issue or message is changed | 11 contract files; surface: llm-injection |

#### Knowledge and memory: Go

| Module | Level | Data | Effects | What it does | Worst mistake | Protected by |
|---|---|---|---|---|---|---|
| `confluenceedit` (1) | C1 | M | - | Converts Confluence storage-format XHTML into an editable-text view the assistant can read and edit, and back. | Content of a company page is damaged on save | surface: llm-injection |
| `doclinks` (2) | C3 | M | W | Maintains doc_links, the mechanical cross-source mention graph of spec §10: Jira keys mentioned in Confluence text, and Confluence page URLs mentioned in Slack, mail and Jira. | Links between documents are missing | - |
| `doclinks/linkscan` (2) | C3 | M | W | Detects Confluence page links in the other synced sources (Slack, Gmail, IMAP, Jira, and the text read off their images) and records them in doc_links. | Page links are missed | - |
| `extract` (1) | C2 | M | RF | Text extraction from files (documents, PDFs, tables). | A crafted file attacks the parser; text is lost | - |
| `kb` (4) | C2 | MD | WFX | The knowledge-search index: a mechanical, derived, rebuildable full-text index over raw and derived Watchtower data. | Private or purged text stays searchable | 5 contract files; surface: data-lifecycle, llm-injection |
| `media` (1) | C2 | M | ANRWF | Turns images found in synced content into knowledge: a stored description the search index renders. | An image is sent where it must not go, or a link is opened | [knowledge-search](inventory/knowledge-search.md); surface: llm-injection, network-ssrf |
| `media/linkrule` | C2 | M | - | Rule that decides whether an image link belongs to its own source. | A host name is compared wrongly by the link rule | [knowledge-search](inventory/knowledge-search.md); surface: llm-injection, network-ssrf |
| `memory` (6) | C2 | DPO | AWFX | Implements the secretary memory vault: markdown nodes with YAML frontmatter stored in a git repository, indexed into SQLite for search. | The vault keeps false facts, or notes are lost | [meetings](inventory/meetings.md), [memory](inventory/memory.md); surface: llm-injection |

#### Workbench: work with coding agents: Go

| Module | Level | Data | Effects | What it does | Worst mistake | Protected by |
|---|---|---|---|---|---|---|
| `agentbrowser` (3) | C1 | SM | NRWFX | The Go side of the agent browser: the owner's grants, the cookies one starts with, the audit rows and the verbs of `watchtower browser`, which the Desktop's WKWebView runs over a socket (internal/browserwire). | An agent acts on a site the owner did not grant, or cookies leak | [agent-browser](inventory/agent-browser.md) |
| `agentbus` (5) | C3 | O | WX | The agent bus of one workbench: the channels its sessions broadcast on, and the hint that tells a session what it has not read. | Sessions miss each other's notes or claims | [workbench](inventory/workbench.md) |
| `agentfiles` (7) | C2 | C | R | Lists the coding agents' transcript files on disk and reads them line by line: the file layer under both the analytics importer (internal/agentlog) and the session feed (internal/sessionfeed). | Session transcripts are not found, or the wrong ones are read | - |
| `agentkind` (30) | C3 | T | - | Names the coding agents a Workbench terminal session can run (terminal_sessions.kind). | A session starts as the wrong agent | - |
| `agentlog` (8) | C3 | CT | - | Turns coding-agent session transcripts into the normalized analytics rows of agent_log_*. | Wrong analytics of agent sessions | [agent-analytics](inventory/agent-analytics.md) |
| `agentlogdb` (10) | C3 | CT | WF | Owns agentlog.db, the agent analytics database beside watchtower.db: its opener, its migrations and every agent_log_* query. | The analytics history is lost | - |
| `agentreport` (3) | C3 | CT | - | Turns the stored agent-log events of a workbench into the #298 history report: where a session's wall time went, how its subagents overlapped. | Wrong report numbers | [agent-analytics](inventory/agent-analytics.md) |
| `askanswer` (7) | C1 | O | W | The one answer path of owner asks and permission requests, shared by the Go hub (the phone's answers) and Watchman (the owner's twin): the guarded compare-and-set write. | An answer the owner did not give is recorded as given | [watchman](inventory/watchman.md) |
| `asks` (13) | C2 | O | - | Owns the shape of a workbench owner ask: the ask_owner input validation, the stored payload and answer types. | Asks are refused or shown with wrong options | [workbench](inventory/workbench.md) |
| `browserwire` (3) | C1 | SM | N | Socket protocol between the CLI and the agent browser of the Mac app. | Commands of the browser reach the wrong peer | [agent-browser](inventory/agent-browser.md) |
| `browserwire/wiretest` | C4 | - | - | A fake Watchtower Desktop for tests of the browser CLI: it serves the browserwire protocol on a real Unix socket and answers each command from a table the test fills. | Test support | [agent-browser](inventory/agent-browser.md) |
| `coach` (4) | C1 | OTC | AWFX | Measures how well the owner's coding agents work and judges the prompt additions the coach proposes against those measurements. | An agent gets a permission the owner did not give, or its settings file is lost | [coach](inventory/coach.md) |
| `codeindex` | C4 | C | - | Builds a workbench folder's symbol index for `watchtower code index`: tree-sitter grammars with our own tags queries, signatures and doc comments cut out of the tree in Go. | Code navigation points to the wrong place | - |
| `codeindex/ts` (1) | C4 | C | - | The only user of the official tree-sitter runtime (github.com/tree-sitter/go-tree-sitter). | Code navigation stops for a language | - |
| `codesearch` (1) | C4 | C | - | The text search of a workbench folder (`watchtower code search`): a literal or regexp query over the files internal/codewalk lists, no external tool. | Search misses results | - |
| `codewalk` (3) | C3 | C | R | Lists a workbench folder's files: the one walk that the symbol index (`watchtower code index`) and the text search (`watchtower code search`) share, so both agree on what "the workbench's files" are. | Ignored or private files become visible to search and folder tools | [llm-transport](inventory/llm-transport.md) |
| `devpack` (13) | C2 | CO | RFX | Ships the Watchtower skill pack: markdown skills that teach a developer's coding agent how to use Watchtower's MCP tools. | The owner's agent configuration or hooks are damaged | [agent-browser](inventory/agent-browser.md), [dev-surface](inventory/dev-surface.md), [workbench](inventory/workbench.md) |
| `gitbin` (14) | C2 | C | RF | Finds a real git binary without ever touching the macOS /usr/bin/git shim: on a Mac without the developer tools that shim (an xcrun stub) pops the "install Command Line Tools" dialog in the owner's face. | The wrong git runs, or runs with an unsafe environment | [review](inventory/review.md), [workbench](inventory/workbench.md); surface: exec-sandbox |
| `gitdir` (5) | C3 | C | F | Finds the git work tree holding a directory by reading files only — a walk up for a ".git" entry, a linked work tree's "gitdir:" pointer, the HEAD file and a linked work tree's "commondir" — and never runs git. | A folder is taken for the wrong repository | - |
| `instructions` (8) | C2 | O | W | Holds the owner-written agent instructions: the limits, the session-brief slot and the target procedure text. | Agents work under rules the owner did not write | [workbench](inventory/workbench.md) |
| `orchestrator` (5) | C1 | O | RWFX | Holds the Watchman goal chat's session tools (start, restart, stop, message, close) and their grants, the untrusted-data fence its tool results go through, the settling of its interrupted turns, and the feed and Project setup read models. | A session or its folder is deleted by mistake, or untrusted text becomes an instruction | [agent-browser](inventory/agent-browser.md) |
| `ownerlines` (4) | C1 | OC | W | Reads and saves what the owner wrote in the sessions Watchman covers, for its decisions, reviews and merges. | The owner's word to wait is missed and Watchman merges | [watchman](inventory/watchman.md) |
| `peerorigin` (4) | C2 | O | - | Reads the origin Claude Code writes on a transcript record for a message that came from another session. | Another agent's words are taken as the owner's | - |
| `plantask` (3) | C3 | C | - | Reads the tasks out of an implementation plan, a file inside one given folder. | A plan task is missed or read wrongly | - |
| `reviewai` (2) | C3 | CD | AWF | Holds the diff reviewer's model calls: the pre-read overview and the "find repeats" lessons. | The review overview hides a risky change | [review](inventory/review.md) |
| `reviewdiff` (5) | C2 | C | RFX | Snapshots a workbench folder's work tree into a git tree object and diffs trees for the Desktop's diff reviewer. | The owner reviews a diff that is not the real change | [review](inventory/review.md) |
| `reviewmap` (2) | C3 | C | - | Builds the instant, AI-free map of a review: which files are noise ("Can skip"), how dangerous each change is, the repository's own patterns from .watchtower/review-map.md. | A dangerous change is marked "can skip" | [review](inventory/review.md) |
| `rollout` (3) | C4 | C | - | Opens Codex rollout files, plain or zstd-compressed. | Codex transcripts cannot be read | - |
| `sessionagent` (19) | C2 | CO | R | The Workbench session adapter, the session-side twin of the provider registry: one Adapter per agent kind (Claude Code and Codex here, the others through their harness modules) owns that agent's hook install rows, payload quirks, transcript files. | Hooks or payloads of an agent session are wrong | - |
| `sessioncleanup` (1) | C1 | C | RWFX | Plans and applies the removal of what a workbench session left behind: the linked worktrees and local branches it created once their work is merged or pushed. | Unmerged work of the owner is deleted for good | [workbench](inventory/workbench.md); surface: exec-sandbox |
| `sessionfeed` (17) | C3 | CO | F | Turns a Claude Code transcript into the chat of a workbench session: owner messages, agent text, ask answers, subagents. | The session chat shows wrong or missing text | [session-feed](inventory/session-feed.md) |
| `sessionhost` (11) | C2 | CO | RNW | Holds the building blocks of the workbench session host: the wire frame codec, the output ring buffer and the DEC private mode tracker used to replay terminal state to a re-attaching client. | Running agent sessions die or input goes to the wrong one | [workbench](inventory/workbench.md); surface: exec-sandbox, local-endpoints |
| `sessionhost/sessionhosttest` | C4 | - | - | Runs a session host inside a test process and reaps what a host runs. | Test support | [workbench](inventory/workbench.md); surface: exec-sandbox, local-endpoints |
| `sessionline` (4) | C2 | O | - | The one rule set for typing a line into a running agent session: when a line may go (Gate), when a line just submitted still holds the next (JustSubmitted), and when its Return may follow (Vouch). | Text is typed into a session at the wrong moment and answers a prompt | [workbench](inventory/workbench.md) |
| `sessionmsg` (7) | C2 | O | W | The sending side of agent messages: a message from one live agent session to another of the same workbench, the finish line a sub-session sends its parent, and the failure lines a sender gets back. | A message goes to the wrong session, or reads as the owner's | [workbench](inventory/workbench.md) |
| `sessionmsg/delivery` | C2 | O | W | Delivers a message into a running session and records the result. | A message is typed twice or into the wrong session | [workbench](inventory/workbench.md) |
| `sessionmsg/msgtext` (3) | C2 | O | - | How an agent's text is cleaned before it is queued or posted: the rules sessionmsg (direct messages, finish lines) and agentbus (channel posts) share. | Control characters of one agent reach another terminal | [workbench](inventory/workbench.md) |
| `sessionreport` (1) | C3 | CO | W | Builds a workbench terminal session's report: what the session's agent worked on, how far it got, which PRs carry the work and what waits on the owner. | The report claims work that is not done | - |
| `sessionstart` (3) | C2 | CO | RWF | Builds how a workbench terminal session starts — the login-shell argv and environment (Launch) and where it runs, the folder or its own git worktree (Place, Prepare) — for the Go hub. | A session starts in the wrong folder, worktree or with wrong rights | [workbench](inventory/workbench.md); surface: exec-sandbox |
| `sessionstate` (7) | C3 | O | - | The Go twin of the Desktop's SessionAgentStatus (WatchtowerCore/Models/SessionAgentStatus.swift): what a Claude Code or Codex session's workbench hooks last reported, resolved with the open asks into one state. | A session is shown as idle or busy wrongly | - |
| `specreview` (7) | C3 | OD | W | Holds the pure part of the spec reviewer: the result types (a cross-language contract the Desktop decodes), the document chapters, and the validation that keeps an invented quote out of storage. | A review finding quotes text that is not in the document | [spec-review](inventory/spec-review.md) |
| `terminal` (6) | C3 | C | - | Reads the coding agents' session transcripts (Claude Code transcripts, Codex rollouts) for the embedded terminal sessions (pure: no DB, no network). | Transcripts of terminal sessions read wrong | surface: exec-sandbox |
| `tuning` | C3 | OD | W | Holds the tuning tools: reads of the owner's LLM setup and the one proposal tool, served on the workbench surface. | A proposal changes the wrong instruction | - |
| `watchman` (7) | C1 | ODC | ARWF | Learns the owner's workbench decisions (what they approved, declined or answered, and in which situation) so a later phase can predict them. | A forbidden command (push to main, key file, delete outside) is read as allowed | [watchman](inventory/watchman.md); surface: llm-injection |
| `watchmanact` (5) | C1 | OC | EARWF | Watchman in action: decides asks, approves, pushes and merges in sessions handed to it, inside hard limits. | The twin approves, pushes or merges what the owner would refuse | [agent-browser](inventory/agent-browser.md), [watchman](inventory/watchman.md); surface: llm-injection |
| `watchmanblock` (2) | C3 | O | W | Says what holds a blocked board task: one question or step in plain words, whether it needs the owner, and which buttons settle it. | A blocked task shows the wrong next step | [watchman](inventory/watchman.md) |
| `watchmangoal` (6) | C2 | O | WX | The goal a target is handed to Watchman with, and its acceptance criteria: reading and writing them, the hand-over and the take back of a session, the goal board, check-ins, the tasks that cover a criterion, and the messages and digest for the goal chat. | A session works under the wrong goal or criteria | [watchman](inventory/watchman.md) |
| `workbenchcheck` (4) | C3 | CO | RF | Finds board drift on a project board: targets whose status disagrees with the git work they are linked to (branch, pull request), and in-progress work that has not moved for days. | Board drift is reported wrongly | - |
| `workbenchdocs` (1) | C3 | C | - | Lists the text documents of a workbench folder — the files the knowledge index holds for the workbench's sessions. | A document is missing from the workbench's index | - |
| `workbenchfiles` (2) | C3 | O | FX | Stores the images attached to project board targets under `<workspace>/project_files/<project_id>/` — outside the project folder, so nothing of it can ever be committed to the owner's repository. | Images attached to targets are lost | - |
| `workbenchfolders` (8) | C2 | CO | WFX | Puts folders on a workbench and takes them off: the only writer of workbench_folders besides db.CreateWorkbench, run through the CLI (`workbench folder add/remove/locate`). | A folder and its links are lost from the board | [workbench](inventory/workbench.md); surface: exec-sandbox |
| `workbenchgit` (11) | C1 | C | ERFX | Reads a workbench folder's git state — the current branch, its changes, the local branches and origin's remote-only ones, the files git does not ignore — fetches origin, switches branches, and commits and pushes approved automation recipes to the repository's main. | A Git operation on the owner's repository loses or publishes work | [automations](inventory/automations.md), [workbench](inventory/workbench.md); surface: exec-sandbox |
| `workbenchmethod` (2) | C2 | O | WF | Resolves a workbench's methodology: the preset skill, the ask guard mode and the finish check, from the owner's personal overrides, the folder's .watchtower/workflow.md and the built-in defaults, in that order. | The ask guard or finish check is weaker than the owner set | - |

#### Automations and notifications: Go

| Module | Level | Data | Effects | What it does | Worst mistake | Protected by |
|---|---|---|---|---|---|---|
| `automations` (12) | C1 | MO | EARWF | Parses, indexes, schedules and runs owner-written automation recipes. | A recipe acts without permission, or runs again and again | 6 contract files; surface: exec-sandbox, llm-injection |
| `automations/authoring` (1) | C2 | O | WFX | Holds the chat tools that write automation recipes with the owner: draft_automation validates and dry-runs a draft in memory, save_automation proposes saving it for the owner's Approve. | A recipe is saved that the owner did not see | [automations](inventory/automations.md) |
| `automations/automationstest` | C4 | - | - | Holds the fakes automation tests share across packages: a settable clock, a recording generator, a tool-registry fake and the seed helper. | Test support | [automations](inventory/automations.md) |
| `automations/blocks` (4) | C3 | D | - | The Inbox card's block document (Inbox builder A): the v1 block set, its validation from a script's value, the canonical JSON Go stores and the Desktop and phone decode. | Inbox cards do not draw on the Mac or the phone | [automations](inventory/automations.md) |
| `automations/builtin` (3) | C2 | MDO | AW | The engine of the built-in automations: the recipes Watchtower ships (embedded), the indexer that keeps one automations row per built-in (the shipped text or the owner's copy). | Built-in recipes stop, or the owner's edits are lost | 5 contract files |
| `automations/gitpush` | C1 | OC | EWFX | Sends the approved recipes of Git folders to main of their repository, through `workbenchgit`. Only `watchtower automations push` calls it; the daemon never does. | An unapproved recipe reaches main, or a colleague's change is overwritten | [automations](inventory/automations.md) |
| `automations/watch` (1) | C3 | O | W | The "Watch for something" recipe: the Personal recipe a custom track runs as (trigger {sync: custom_tracks}, track:scan). | A custom watch stops working | [automations](inventory/automations.md), [tracks](inventory/tracks.md) |
| `notify` (3) | C3 | O | W | Owns the catalog of notification kinds and the rule that decides whether a kind is delivered to a device. | Alerts are missing, or private text shows where it must not | [notifications](inventory/notifications.md) |

#### Sources and connections: Go

| Module | Level | Data | Effects | What it does | Worst mistake | Protected by |
|---|---|---|---|---|---|---|
| `atlassianpdr` (1) | C1 | P | EWX | Runs Atlassian Personal Data Reporting for one Jira account: every 7 days it reports the Atlassian account ids Watchtower stores, in chunks of 90. | A closed account is not erased, or a live one is erased | [account-purge](inventory/account-purge.md), [linear](inventory/linear.md), [policy](inventory/policy.md), [slack-accounts](inventory/slack-accounts.md); surface: auth-secrets |
| `auth` (10) | C1 | S | NRF | Provides OAuth and authentication handling for Slack integration. | Slack sign-in breaks or a token leaks | surface: auth-secrets, local-endpoints |
| `caldav` (1) | C1 | SMP | NWX | Provides multi-account open-protocol calendar sources for Watchtower — CalDAV servers. | A password goes to the wrong server; events are lost | surface: auth-secrets, network-ssrf |
| `calendar` (4) | C1 | SMP | NWX | Provides Google Calendar integration for Watchtower. | The Google token leaks or sign-in breaks; meetings are missing or wrong | surface: auth-secrets |
| `company` (1) | C1 | SO | NFX | Keeps the confirmed company bundles of this install (`<workspace>/company/<slug>.json`) and compares an incoming bundle with a stored one. | A company's app settings are replaced by false ones | [account-purge](inventory/account-purge.md), [linear](inventory/linear.md), [policy](inventory/policy.md), [slack-accounts](inventory/slack-accounts.md); surface: auth-secrets |
| `companybundle` (3) | C1 | S | - | The company bundle format: one versioned JSON object naming a company's own OAuth apps, carried by a connect link, an MDM key or a pasted code as base64url without padding. | A forged bundle is accepted and sign-ins go through a stranger's app | [account-purge](inventory/account-purge.md), [linear](inventory/linear.md), [policy](inventory/policy.md), [slack-accounts](inventory/slack-accounts.md); surface: auth-secrets |
| `confluence` (2) | C2 | M | N | Converts Confluence storage-format XHTML (pages, blog posts, comments) into the sectioned plain text internal/extsync stores. | Pages are missing, or restricted pages are stored | [external-sources](inventory/external-sources.md); surface: network-ssrf |
| `connectmcp` | C2 | O | - | `watchtower mcp --connect <svc>`: an MCP server that mounts only the connect tools of that service's playbooks and forwards each call to the Desktop's run socket. | The connect assistant loses its tools | - |
| `connectplay` (1) | C3 | - | - | Reads the connect playbooks: the guide pages under docs/guide/connect/ that are at once the connect assistant's script, a guide page and what the help chat answers from. | The connect assistant gives wrong steps | - |
| `connectwire` (1) | C1 | SO | N | The wire between `watchtower mcp --connect <svc>` and the per-run socket the Desktop serves for one connect assistant run: JSON lines over a Unix socket, a hello line first. | A sign-in step reaches the wrong process | - |
| `dpop` (2) | C1 | S | NF | Binds OAuth tokens to a key the host holds (RFC 9449, "Demonstrating Proof of Possession"). | Tokens lose their key binding, or every sign-in breaks | - |
| `dpop/dpoptest` | C4 | - | - | Checks DPoP proofs (RFC 9449) in tests: it decodes a proof, verifies its ES256 signature against the JWK embedded in its own header, and returns the header and claims for assertions. | Test support | - |
| `externalmcp` (3) | C1 | SM | NR | Stores the per-connection secret (env vars for stdio servers, headers for http servers) backing an owner-added Quick Connection in the sealed sign-in store, never in a readable column or on argv. | A connection secret leaks, or an external tool runs unasked | [quick-connections](inventory/quick-connections.md); surface: llm-injection, network-ssrf |
| `extsync` (5) | C2 | MP | WX | The source-agnostic sync engine for external knowledge sources. | Documents are deleted by mistake, or removed ones stay | [external-sources](inventory/external-sources.md) |
| `gmail` (2) | C1 | SMP | NWX | Provides Gmail integration for Watchtower. | The Google token leaks or sign-in breaks; mail is lost, or deleted mail stays | [history-backfill](inventory/history-backfill.md), [source-deletions](inventory/source-deletions.md); surface: auth-secrets, data-lifecycle |
| `historybackfill` (2) | C3 | M | NW | Walks each new source's history back to its floor, one chunk per source per daemon cycle, newest first. | Old history never loads, or limits of a source are exceeded | [history-backfill](inventory/history-backfill.md) |
| `imap` (3) | C1 | SMP | NWX | Provides a multi-account IMAP integration for Watchtower — shared by plain username/password mailboxes and OAuth2 (XOAUTH2) providers such as Outlook/Office365. | A password leaks; mail is lost | [history-backfill](inventory/history-backfill.md), [source-deletions](inventory/source-deletions.md); surface: auth-secrets, network-ssrf |
| `jira` (10) | C1 | SMP | ENWX | Provides Jira Cloud integration for Watchtower. | A wrong change in the company's Jira, or a token leaks | 5 contract files; surface: auth-secrets, data-lifecycle |
| `linear` (4) | C1 | SMP | ENW | Linear client: sign-in, sync and issue writes. | A wrong change in the company's Linear, or a token leaks | [linear](inventory/linear.md); surface: auth-secrets |
| `mcpoauth` | C1 | S | N | Implements the OAuth discovery and (in later slices) authorization-code flow that lets Quick Connections sign in to an owner-added remote MCP server, per the MCP authorization spec. | A sign-in token goes to the wrong server | [quick-connections](inventory/quick-connections.md); surface: auth-secrets, local-endpoints, network-ssrf |
| `oauthclient` (8) | C1 | S | W | Keeps one account's own OAuth client: the client an account added from a company bundle signed in with, so its refresh still finds that client when the bundle is gone. | Refresh uses the wrong client and the account is signed out | [account-purge](inventory/account-purge.md), [linear](inventory/linear.md), [policy](inventory/policy.md), [slack-accounts](inventory/slack-accounts.md); surface: auth-secrets |
| `oauthpage` (3) | C3 | - | NR | Renders the page every loopback OAuth callback serves (Slack, Jira, Google, Gmail, Outlook, MCP connections) and brings the desktop app back to the front once a Desktop-started sign-in is done. | The browser page after sign-in is wrong | surface: auth-secrets |
| `oauthpage/oauthpagetest` | C4 | - | - | Holds test helpers for the loopback OAuth logins. | Test support | surface: auth-secrets |
| `slack` (22) | C1 | SMP | EN | Provides Slack API client and utilities with rate limiting support. | A message is sent wrongly, or Slack limits are broken | surface: network-ssrf |
| `slackapp` (1) | C1 | S | ENWFX | Sets up a company's own Watchtower app in its Slack workspace from a configuration token: it builds our manifest (or merges it into an app the company already has). | A company's Slack app is changed wrongly, or its token leaks | [slack-accounts](inventory/slack-accounts.md); surface: auth-secrets |
| `slackauth` (2) | C1 | S | NW | Keeps Slack user tokens fresh: every token reader goes through LoadFresh. | A Slack token is lost during refresh | [slack-accounts](inventory/slack-accounts.md); surface: auth-secrets |
| `slackbackfill` | C3 | M | NF | `watchtower slack backfill`: an owner-run refetch of a past date range of one Slack account through the history backfill's search (sync.Orchestrator.BackfillSearch). | A refetch misses messages or overloads the API | - |
| `slackconnect` (3) | C1 | S | N | Local callback server of the Slack sign-in. | Someone else's code or workspace is accepted at sign-in | [slack-accounts](inventory/slack-accounts.md); surface: auth-secrets, local-endpoints |
| `slacklive` | C3 | T | RW | Probes whether the owner's Claude or Codex account can read Slack through its own connector (Slack Live), and classifies the outcome into the slack_live_status vocabulary. | Slack Live is shown as ready when it is not | surface: llm-injection |
| `slackmanifest` (4) | C2 | - | - | The single source of the Watchtower Slack app's manifest: the user scopes the OAuth login requests (auth.UserScopes) and the app's descriptions. | The app asks for more rights than it needs | - |
| `slackmode` (3) | C2 | T | W | Derives the Slack mode of the app: Full (synced Slack), Live (assistant tools only) or Off. | Slack data is stored in a mode that must not store it | [slack-accounts](inventory/slack-accounts.md) |
| `sourcediff` (4) | C1 | M | - | Holds the guard shared by every diff that deletes local rows because a source listing no longer returns them. | A short or failed listing deletes good local data | [source-deletions](inventory/source-deletions.md); surface: data-lifecycle |
| `sync` (4) | C2 | MP | NWFX | Provides Slack workspace synchronization orchestration and message syncing. | Messages are lost or stored for an excluded channel | [channel-sync-exclusion](inventory/channel-sync-exclusion.md), [history-backfill](inventory/history-backfill.md), [knowledge-search](inventory/knowledge-search.md), [source-deletions](inventory/source-deletions.md); surface: data-lifecycle |

#### AI providers and cost: Go

| Module | Level | Data | Effects | What it does | Worst mistake | Protected by |
|---|---|---|---|---|---|---|
| `agentloop` | C2 | MO | AN | Runtime B: a Go-owned tool-calling loop for OpenAI-compatible HTTP providers (Ollama and any /v1/chat/completions server). | A local model runs tools in a wrong way | surface: llm-injection |
| `harness` (34) | C2 | MC | AR | The one interface every coding agent Watchtower drives implements: Claude Code, Codex, Copilot, OpenCode, Antigravity, Ollama and every later harness is a module under `internal/harness/<id>` that registers itself (Register, from its init). | Every provider or agent loses a capability at once | [harness](inventory/harness.md), [llm-transport](inventory/llm-transport.md), [local-only](inventory/local-only.md), [plan-usage](inventory/plan-usage.md); surface: exec-sandbox |
| `harness/acpkit` (3) | C1 | MC | ARF | Runs a coding agent that speaks the Agent Client Protocol (JSON-RPC over the child's stdio): one agent process per Conn, in its own process group. | A permission request of an agent is answered yes without the owner | [harness](inventory/harness.md), [llm-transport](inventory/llm-transport.md) |
| `harness/acpkit/acpkittest` | C4 | - | - | A scripted stand-in for an ACP agent: the test binary itself, started again. | Test support | [harness](inventory/harness.md) |
| `harness/agentsjson` (1) | C3 | T | F | Builds the harness registry's JSON for the Swift side: the document `watchtower agents --json` prints, and the files `make gen-agents` writes: the bundled agent_capabilities.json. | Swift and Go disagree about agents | [harness](inventory/harness.md) |
| `harness/agentsjson/gen` | C4 | - | F | Generator of the bundled agent registry for Go, Swift and the chat. | A generated file is stale | [harness](inventory/harness.md) |
| `harness/agy` (1) | C1 | MC | ANRF | Antigravity (Google's `agy` CLI) harness: AI calls in a private root for each process, workbench sessions, folder trust and plan usage. | Antigravity calls or sessions run with more rights than the owner gave | [harness](inventory/harness.md) |
| `harness/all` (2) | C3 | T | - | Registers every harness module this build ships: the one file that imports the modules. main, cmd, the client factory. | A provider disappears from the build | [harness](inventory/harness.md) |
| `harness/claude` (10) | C1 | SMC | ARN | Claude Code harness: AI calls through the CLI, sessions, sign-in state and plan usage. | Sign-in state is misread, or a call runs with tools it must not have | [harness](inventory/harness.md), [plan-usage](inventory/plan-usage.md); surface: exec-sandbox |
| `harness/codex` (2) | C1 | SMC | ANRF | Codex harness: AI calls through the CLI, sessions and approvals. | Codex calls or sessions break, or run with extra tools | [harness](inventory/harness.md); surface: exec-sandbox |
| `harness/codex/codexrun` (1) | C2 | C | NRF | Starts Codex for a terminal session as two processes: an app-server and the normal Codex screen connected to it. | A Codex session leaves processes behind or opens its socket | [harness](inventory/harness.md); surface: exec-sandbox |
| `harness/codex/codextest` | C4 | - | - | Serves the codex app-server protocol in-process, over io.Pipe, for tests of codex.StartAppServer's and codex.ReadUsage's conversations. | Test support | [harness](inventory/harness.md); surface: exec-sandbox |
| `harness/conformance` | C4 | - | - | The harness conformance suite: the same cells run against every registered module, for every facet it declares. | Test support | [harness](inventory/harness.md) |
| `harness/copilot` (1) | C1 | MC | ANRF | GitHub Copilot harness: AI calls and workbench sessions. | Copilot calls or sessions run with more rights than the owner gave | [harness](inventory/harness.md) |
| `harness/copilot/copilottest` | C4 | - | - | Builds a fake `copilot` executable for the Copilot module's tests: a shell script that records its argv, prints a fixed stderr line and exits with a fixed code, or hangs with a child in its process group. | Test support | [harness](inventory/harness.md) |
| `harness/harnesstest` | C4 | - | - | Holds fake harness modules for tests in other packages. | Test support | [harness](inventory/harness.md) |
| `harness/llmclient` (4) | C3 | T | - | What the client factory (internal/providers/transport and cmd/transport_wiring.go) and a harness module share: the options of a client, and the interface through which a module builds its own. | Client options are lost between factory and harness | [harness](inventory/harness.md) |
| `harness/localserver` (4) | C1 | M | - | The neutral side of the harness whose models can run on this Mac: what On This Mac Only (internal/localonly) and the tool loop ask of it, and the options of a call that must stay here. | A remote server is taken for a local one | [harness](inventory/harness.md) |
| `harness/nomodule` | C4 | - | - | Holds the tests of a binary built without the Codex harness module: every host that reaches Codex through the registry fails closed there, never guessing the dialect. | Test support | [harness](inventory/harness.md) |
| `harness/ollama` (3) | C1 | M | AN | Implements ai.Provider and digest.Generator using the Ollama OpenAI-compatible API (http://localhost:11434/v1/chat/completions). | Text meant for a local model leaves the computer | [harness](inventory/harness.md), [local-only](inventory/local-only.md) |
| `harness/opencode` (1) | C1 | SMC | ANRF | The OpenCode harness module: the OpenCode CLI (v2) as an AI provider and a workbench session agent. | Provider keys leak from the copied config, or calls break | [harness](inventory/harness.md) |
| `harness/opencode/opencodetest` | C4 | - | - | A scripted stand-in for the `opencode` binary, so no test of the OpenCode harness ever runs the owner's own CLI. | Test support | [harness](inventory/harness.md) |
| `llmusage` (17) | C3 | T | WF | Records one ledger row per LLM call made by a Watchtower process. | AI cost is counted wrongly | [plan-usage](inventory/plan-usage.md) |
| `planusage` (3) | C3 | T | WF | Reads the owner's Claude plan limits (5-hour, weekly, per-model weekly) from the installed Claude Code's get_usage answer, and the limits of other harnesses that report them (Codex, Antigravity); stores samples and projects when each limit is hit. | Plan limits are shown wrongly | [plan-usage](inventory/plan-usage.md) |
| `pricing` (4) | C4 | T | - | Holds the Anthropic price table shared by agent analytics (agentlog) and the LLM usage ledger (llmusage), and the OpenAI table agent analytics prices Codex sessions with (CodexCost). | Costs are shown wrongly | - |
| `prompts` (28) | C2 | DO | W | Provides prompt management, storage, and tuning for AI-powered features. | Quality of every AI feature changes; the owner's prompt edits are lost | [coach](inventory/coach.md), [targets](inventory/targets.md); surface: llm-injection |
| `providerhealth` (1) | C3 | T | F | Stores installation-wide quota circuits. | Calls stop, or go on after the quota ends | - |
| `providerrouting` (4) | C1 | M | - | Bounds quota-only routing. | Data goes to a provider the owner did not allow | - |
| `providers` (33) | C1 | ST | NRF | The single source of truth for the AI provider registry: which backends exist, their default per-tier models, and how a config resolves to concrete light/strong models. | An AI provider key leaks, or work goes to the wrong provider | [policy](inventory/policy.md) |
| `providers/caps` (15) | C2 | T | - | The transport capability table: what each AI provider's transport offers. | A feature trusts a guard its provider does not have | - |
| `providers/transport` (1) | C2 | M | A | The one client factory: a row per registry provider whose constructors take an Options struct, so a caller states what it needs up front instead of probing a client for optional setters. | All AI calls are built with wrong options | - |
| `replyschema` (12) | C3 | T | - | Builds the JSON schema a local model's reply is constrained to, from the Go type the reply's parser reads. | Replies of local models cannot be read | - |
| `replyschema/schematest` | C4 | - | - | Checks a reply schema against a full sample reply and the value the pipeline's own parser made of it. | Test support | - |
| `sessions` (2) | C4 | T | F | Manages concurrency limiting for Claude CLI calls. | Too many AI calls run at once | - |
| `streamline` (3) | C3 | M | - | Reads the JSONL output of an LLM CLI child (claude, codex) one line at a time, the same way on every transport: a line up to MaxLine bytes is returned. | Long AI replies are cut | - |

#### iPhone and the relay: Go

| Module | Level | Data | Effects | What it does | Worst mistake | Protected by |
|---|---|---|---|---|---|---|
| `hub` | C1 | SMO | NRWFX | The Go hub's runtime: it joins the sidecar (state), the hub identity and keyring, a transport, linking (link). | All phones lose the Mac, or get data they must not have | 5 contract files; surface: crypto-sync, local-endpoints |
| `hub/actions` (4) | C1 | O | W | The Go hub's action lane: it reads every linked phone's mailbox, applies each phone's actions strictly in action_seq order and exactly once. | A phone action runs twice, out of order, or from an unlinked phone | 5 contract files; surface: crypto-sync |
| `hub/actions/handlers` (4) | C1 | O | EWFX | Holds the Go hub's action handlers: the Swift MobileHubCommandDispatcher table moved to Go with the same request and outcome payloads. | The phone changes or approves the wrong thing on the Mac | 5 contract files; surface: crypto-sync |
| `hub/adopt` (1) | C1 | S | WFX | Moves the Swift hub's state (MobileHub/) into the Go hub's dir once, so no phone re-pairs: the sidecar with its devices, ledger, epochs and slice hashes, the slice assets and the CloudKit transport state. | Phones must be paired again | [policy](inventory/policy.md); surface: crypto-sync |
| `hub/alerts` (2) | C2 | O | N | Pushes the hub's work alerts to the paying phones over the hosted relay's send_alert. | Alerts do not arrive, or their text leaks | [policy](inventory/policy.md); surface: crypto-sync |
| `hub/hostkind` (1) | C2 | T | - | Which kind of machine runs the hub. | Two hubs run at once and fight over the phone | [policy](inventory/policy.md); surface: crypto-sync |
| `hub/hubtest` | C4 | - | - | The Go phone emulator the hub's tests drive (the relay sim's Phone, on real envelopes): it holds a linked phone's keys, derives the pairwise relay keys. | Test support | [policy](inventory/policy.md); surface: crypto-sync |
| `hub/identity` (8) | C1 | S | FX | Holds the Go hub's long-lived keys: hub_sig (Ed25519, signs envelopes and keyboxes), hub_kx (X25519, hello and relay key agreement). | The hub's private keys leak or are lost | [policy](inventory/policy.md); surface: crypto-sync |
| `hub/identity/identitytest` | C4 | - | - | Holds test doubles for the hub identity stores. | Test support | [policy](inventory/policy.md); surface: crypto-sync |
| `hub/link` (4) | C1 | S | NWX | The hub side of linking a phone: the QR link code and its single-use nonce, the phone's hello sealed to hub_kx, the SAS v2 four-digit code, the owner's confirmation, the device_grant keyboxes. | A stranger's phone is linked | [policy](inventory/policy.md); surface: crypto-sync |
| `hub/logreason` (5) | C3 | T | - | Names a hub error for a log line without its text, and keeps a failure that repeats every few seconds from flooding the log. | Private error text gets into a log | [policy](inventory/policy.md); surface: crypto-sync |
| `hub/measure` (1) | C4 | T | - | Keeps the hub's content-free latency samples: a phone action read → applied → handled, per active transport and action kind, and a mailbox event's arrival → the read it starts. | Latency numbers are wrong | [policy](inventory/policy.md); surface: crypto-sync |
| `hub/platform` (4) | C3 | T | - | Holds the hub's platform specifics: the Mac-only inputs — whether the owner is away from the Mac and the keep-awake power assertion (the Swift MacAwakeAssertion). | The Mac sleeps while a phone needs it | [policy](inventory/policy.md); surface: crypto-sync |
| `hub/relaytest` | C4 | - | - | An in-process fake of the hosted relay over the copied proto (internal/hub/transport/relay/relayv1): POST /v1/op, the WebSocket at /v1/ws (hello, subscribe, pushed events) and opaque blob URLs for attachments. | Test support | [policy](inventory/policy.md); surface: crypto-sync |
| `hub/secure` (19) | C1 | S | F | The hub's E2E primitives, byte for byte with the Kit's WatchtowerSync/Secure. | Encryption between the Mac and phones breaks | [policy](inventory/policy.md); surface: crypto-sync |
| `hub/slices` (4) | C1 | MOD | N | The Go hub's slice publisher: it diffs each DataZone slice against the payload hashes last pushed (state.slice_state), seals what changed through secure.Sealer. | A removed phone still gets new data | 5 contract files; surface: crypto-sync |
| `hub/slices/sources` (1) | C1 | MOD | WF | Holds the hub's database-backed slice sources: each a capped projection of watchtower.db equal to the Swift hub's slice of the same kind, or of the plan limits and the load of this Mac, encoded with wire.Marshal so the phone's Kit decodes the same bytes. | A slice carries data the phone must not have | 5 contract files; surface: crypto-sync |
| `hub/slices/sources/inboxlegacy` (1) | C3 | D | - | Turns the Inbox's legacy root entries into block documents the phone draws with its artifact renderer: Morning brief, Track my threads and Idea finder as mockup §5, Thread briefs as a list of rows. | Old Inbox cards look wrong on the phone | [policy](inventory/policy.md); surface: crypto-sync |
| `hub/state` (13) | C1 | ST | WFX | Owns hubstate.db, the Go hub's sidecar database: linked phones, epochs, the exactly-once relay ledger, the control queue, held actions and transport tokens. | Linked phones or the exactly-once record are lost | [policy](inventory/policy.md); surface: crypto-sync |
| `hub/state/swiftfixture` | C4 | - | - | Test-only data: the Swift hub's hubstate.db shape, so the state and adopt tests build Swift-shaped files from one text. | Test support | [policy](inventory/policy.md); surface: crypto-sync |
| `hub/switcher` (1) | C2 | T | N | The hub's dual transport and the transport switch. | A switch of transport loses actions or data | [policy](inventory/policy.md); surface: crypto-sync |
| `hub/transport` (23) | C2 | M | - | The hub's neutral transport seam: the record store under the sealer. | All transports break together | [policy](inventory/policy.md); surface: crypto-sync |
| `hub/transport/cloudkit` (2) | C2 | M | NF | The hub's CloudKit transport on a desktop host: a client of WatchtowerCloudBridge.app, the signed Swift helper that alone may reach the owner's iCloud. | Sync through iCloud stops | [policy](inventory/policy.md); surface: crypto-sync |
| `hub/transport/cloudkit/bridgefake` | C4 | - | - | A CloudKit bridge for the hub's tests: it serves the bridge protocol on `<dir>/bridge.sock` over a CloudKit-kind memfake (opaque change tags, its own change cursors). | Test support | [policy](inventory/policy.md); surface: crypto-sync |
| `hub/transport/cloudkit/bridgepb` (2) | C3 | T | - | Generated protobuf types of the CloudKit bridge. | Go and the Swift bridge disagree | [policy](inventory/policy.md); surface: crypto-sync |
| `hub/transport/memfake` (3) | C4 | - | - | In-memory transport for tests. | Test support | [policy](inventory/policy.md); surface: crypto-sync |
| `hub/transport/relay` (5) | C2 | M | NF | The hub's transport over the hosted relay: records, change feeds and attachments over the pinned copy of the relay's Go client (client/, relayv1/, see VERSION and `make relay-go`). | Sync through the relay stops | [policy](inventory/policy.md); surface: crypto-sync |
| `hub/transport/relay/client` (6) | C1 | S | N | A Go client of the relay protocol: device registration, challenge-response login, operations over HTTPS (POST /v1/op) and a WebSocket connection with live events that reconnects by itself. | Relay sign-in breaks or its tokens leak | [policy](inventory/policy.md); surface: crypto-sync |
| `hub/transport/relay/relayv1` (7) | C3 | T | - | Generated protobuf types of the relay protocol. | The client and the relay disagree | [policy](inventory/policy.md); surface: crypto-sync |
| `hub/wire` (11) | C2 | O | - | Holds the phone `<->` hub payload types that both sides pin in one shared fixture: the JSON the hub writes into sealed records and the QR link code. | Old phones cannot read new data | [policy](inventory/policy.md); surface: crypto-sync |
| `termqr` | C3 | S | - | Prints a QR code in terminal block characters, for `watchtower hub pair` on a headless host. | A pairing code cannot be scanned, or is shown where it must not be | - |
| `wiretime` (2) | C3 | T | - | The date of the phone `<->` Mac payloads: a JSON number of seconds since 1970, as Swift's `.secondsSince1970` writes it. | Dates are wrong on the phone | - |

#### Always-on host: Go

| Module | Level | Data | Effects | What it does | Worst mistake | Protected by |
|---|---|---|---|---|---|---|
| `aoh/accounts` (4) | C2 | PT | WX | Maps the workspace account key to this host's account rows: the key both hosts give one provider account (AccountKey), the verified map from key to local id that Apply reads. | Data of one account is written to another | [always-on-hub](inventory/always-on-hub.md) |
| `aoh/actions` | C1 | O | ENW | Carries the always-on hub's owner actions between its two hosts. | An action runs on both hosts | [always-on-hub](inventory/always-on-hub.md) |
| `aoh/config` | C1 | O | NWFX | Carries the primary's settings to the always-on host in the peer zone's `config` record. | The host loses the On This Mac Only protection, or an account is removed | [always-on-hub](inventory/always-on-hub.md) |
| `aoh/host` (4) | C1 | MO | NWF | The always-on hub's host runner: one goroutine per linked host that keeps the writer lease, pulls and applies the peer's journal, packs and ships this host's own, publishes what it applied. | Two hosts write at once and the data diverges | [always-on-hub](inventory/always-on-hub.md) |
| `aoh/journal` (9) | C1 | MOD | NWX | Holds the always-on hub's hand-back journal: which tables travel between the hosts, which of their columns, and by which key. | Rows are lost or overwritten on hand-back | [always-on-hub](inventory/always-on-hub.md) |
| `aoh/lease` (2) | C1 | T | NF | The always-on hub's writer lease: one small E2E record "lease" in the workspace's peer zone says which host of the workspace may write derived data now. | Both hosts believe they may write | [always-on-hub](inventory/always-on-hub.md) |
| `aoh/link` (3) | C1 | S | NFX | The workspace link: the handshake that makes an always-on hub (AOH) a second host of the primary's workspace. | A stranger's host joins the workspace | [always-on-hub](inventory/always-on-hub.md) |
| `aoh/memory` (1) | C2 | DP | NFX | Copies the memory vault from the primary to the always-on host over the peer zone: the vault's files only, never its git history. | Memory notes are lost on the second host | [always-on-hub](inventory/always-on-hub.md) |
| `aoh/oauth` (2) | C1 | S | NFX | The per-host OAuth sign-in of the always-on host over the peer zone. | Sign-ins leak or stop between hosts | [always-on-hub](inventory/always-on-hub.md) |
| `aoh/peer` (14) | C1 | SM | NF | The always-on hub's record layer in a workspace's peer zone: the workspace key and its epochs, the per-account tags, the record names, the record codec and the on-disk key ring. | Data between hosts can be read or cannot be opened | [always-on-hub](inventory/always-on-hub.md) |
| `aoh/purge` | C1 | M | NWX | Carries an account purge across the linked hosts of an always-on hub workspace: a purge on one host also removes the account's journal records from the relay, both hosts' copies. | Revoked data stays on the other host | [always-on-hub](inventory/always-on-hub.md) |
| `aoh/seed` | C1 | MO | NW | First copy of the workspace to a new always-on host. | The second host starts with incomplete data | [always-on-hub](inventory/always-on-hub.md) |
| `aoh/simtest` | C4 | - | - | Runs host runners against one in-memory relay for tests: each host has its own journal database and hub dir, all share the relay's clock, and a host's view of the relay can be taken down, turned off. | Test support | [always-on-hub](inventory/always-on-hub.md) |
| `service` | C2 | T | RF | Installs the Watchtower daemon under the host's own service manager on a headless host: a systemd user unit on Linux, a LaunchAgent on a CLI-only Mac. | The daemon does not start on a headless host | - |

#### Integrations for developers: Go

| Module | Level | Data | Effects | What it does | Worst mistake | Protected by |
|---|---|---|---|---|---|---|
| `mcp` | C1 | MOP | W | MCP server: read-only by default, with a writable workbench mode and proposal modes for chats and targets. | An outside client gets a write tool or data past its limits | [agent-actions](inventory/agent-actions.md), [dev-surface](inventory/dev-surface.md), [llm-transport](inventory/llm-transport.md), [memory](inventory/memory.md); surface: llm-injection, local-endpoints |

#### Privacy, security and control: Go

| Module | Level | Data | Effects | What it does | Worst mistake | Protected by |
|---|---|---|---|---|---|---|
| `aiconsent` (20) | C1 | M | - | The owner's consent to background AI. | Background AI runs without the owner's yes | [background-ai](inventory/background-ai.md); surface: data-lifecycle |
| `aiconsent/aiconsenttest` | C4 | - | - | Lets a test package run with background AI allowed. | Test support | [background-ai](inventory/background-ai.md); surface: data-lifecycle |
| `auditlog` (1) | C2 | T | - | Writes one content-free line per company-data read to the macOS unified log (subsystem com.watchtower.audit, category read), so a company's EDR or MDM collects it on its own. | Bulk reads are not logged, or the log holds content | [agent-actions](inventory/agent-actions.md); surface: data-lifecycle |
| `backupexclude` | C2 | M | - | Keeps Watchtower's data folders out of Time Machine. | Work data gets into Time Machine backups | [backup](inventory/backup.md); surface: data-lifecycle |
| `dbencrypt` | C1 | MS | WFX | Encrypts a workspace's plaintext databases in place. | The database is destroyed during encryption | - |
| `dbkey` (4) | C1 | S | FX | Owns the workspace database key: the dbkey.json sidecar, the two key kinds. | The key is lost and all data with it | - |
| `dbkey/dbkeytest` (1) | C4 | - | - | Holds in-memory dbkey.Keychain fakes for tests: no test ever reaches the real Keychain. | Test support | - |
| `localonly` (14) | C1 | M | WF | Keeps raw text of the sources the owner ticked (ai.local_only) on this Mac: it stands before the cloud generator and sends each call that may hold such text to a local model. While that model is missing the call waits, unless the owner chose that such calls go to the cloud then. | Raw text marked "on this Mac only" goes to the cloud without that choice | [local-only](inventory/local-only.md) |
| `localsetup` | C3 | T | NF | Sets up a tested local model for On This Mac Only: which models there are and which of them suit this computer. | A local model does not install | [local-only](inventory/local-only.md) |
| `logredact` (26) | C1 | MS | - | Turns text that may carry company content (CLI stderr, HTTP bodies, model output) into something a log line can hold: a scrubbed excerpt or a content-free fingerprint. | Private text or tokens get into logs | [files](inventory/files.md); surface: auth-secrets |
| `netsec` (5) | C1 | S | N | Holds the transport rule for credentials: a secret (a password, a token, an auth header) never crosses the network in cleartext. | A password crosses the network in cleartext | surface: network-ssrf |
| `policy` (16) | C1 | T | - | Settings an organization forces through MDM. | A company rule is not applied | [policy](inventory/policy.md); surface: data-lifecycle, exec-sandbox |
| `policy/internal/cftest` | C4 | - | - | Writes CoreFoundation preference values for the policy reader's tests. | Test support | [policy](inventory/policy.md); surface: data-lifecycle, exec-sandbox |
| `policy/policytest` (1) | C4 | - | - | Sets a managed policy for one test. | Test support | [policy](inventory/policy.md); surface: data-lifecycle, exec-sandbox |
| `purge` (1) | C1 | MS | WX | Deletes an account's synced data after its access is revoked or its lease runs out. | Revoked data stays, or data of a live account is deleted | [account-purge](inventory/account-purge.md); surface: data-lifecycle |
| `secretstore` (11) | C1 | S | WFX | Keeps the sign-ins of the connected accounts (tokens, passwords, client secrets) in one place: the backend the process installs, which is internal/db's sealed account_secrets table. | Sign-ins of all accounts leak or are lost | - |
| `secretstore/secretstoretest` | C4 | - | - | An in-memory sign-in store for tests. | Test support | - |

#### App shell, onboarding and support: Go

| Module | Level | Data | Effects | What it does | Worst mistake | Protected by |
|---|---|---|---|---|---|---|
| `diagnostics` (2) | C2 | T | - | Builds the privacy-safe summary printed by `watchtower diagnostics` (Help → Report a Problem…). | A public bug report carries private data | [diagnostics](inventory/diagnostics.md) |
| `features` (3) | C2 | O | W | Holds the static registry of Watchtower's product pillars: what each one costs, which config key gates it, and which other features it feeds. | A part the owner turned off keeps working and using data | [features](inventory/features.md) |
| `learn` | C4 | - | - | Reads Home's Learn cards out of the embedded user guide: each `<!-- learn` … `-->` block under a guide heading is one card. | Learn cards are missing | [learn](inventory/learn.md) |
| `macload` (4) | C3 | T | F | Measures CPU, memory and disk of this Mac and keeps the history in `<workspace>/macload`; off by default. | Load numbers are wrong, or the measuring itself loads the Mac | - |

#### Shared foundation: Go

| Module | Level | Data | Effects | What it does | Worst mistake | Protected by |
|---|---|---|---|---|---|---|
| `config` (49) | C1 | SO | F | Manages watchtower configuration loading and management. | The owner's settings are lost, or a privacy setting reads as off | [backup](inventory/backup.md), [features](inventory/features.md), [local-only](inventory/local-only.md) |
| `daemon` (1) | C2 | MOD | ANRWFX | Background daemon: the cycle that syncs sources and runs pipelines. | Sync and every background job stop | 18 contract files |
| `db` (118) | C1 | SMPDO | WFX | Provides database operations and schema management for watchtower's SQLite database. | All of the owner's data is lost, damaged or unreadable | 34 contract files; surface: crypto-sync, data-lifecycle |
| `db/cmd/cachebench` | C4 | - | FX | Benchmark of the encrypted database cache sizes. | A measurement is wrong | - |
| `db/lockmetrics` (3) | C3 | T | F | Records slow SQLite write-lock waits and holds, busy errors and WAL samples as JSON lines in `<workspace>/dblock.jsonl`, next to the DB file. | Slow locks are not recorded | - |
| `dbfile` (3) | C1 | M | - | Holds the one rule that tells a plaintext SQLite file from an encrypted one: the file's header decides. | An encrypted file is treated as plaintext, or the reverse | - |
| `dbshell` | C3 | M | - | Holds the pure parts of `watchtower db shell`: the statement splitter, the dot-command parser and the result formatter. | The database shell shows wrong results | - |
| `dbtest` | C4 | - | - | Opens a database for tests and reports every statement it runs. | Test support | - |
| `docscheck` | C4 | - | - | Checks the documents of this repository: links, paths, citations, the feature index and the docs/README.md table (`make docs-check`). | A dead link or path in a document is not noticed | - |
| `fsutil` (50) | C1 | SM | RF | Holds the small file helpers that secrets and private payloads share: owner-only temp files and (see atomic.go, lock.go) atomic rewrites and cross-process locks. | Secret files are readable by others, or a write leaves half a file | [files](inventory/files.md); surface: auth-secrets |
| `gittest` | C4 | - | - | Holds test-only setup for packages whose tests create git repositories under t.TempDir. | Test support | - |
| `inventory` | C4 | - | - | Hosts the guard test for docs/inventory/.  docs/inventory/*.md catalogs behavioral contracts (INBOX-01, TRACKS-03, ...) each protected by named test guards. | A contract without a guard is not noticed | - |
| `lockstats` | C4 | T | - | Reads the SQLite lock-metrics log (dblock.jsonl and its rotated .1 generation, written by internal/db/lockmetrics and the Desktop app) and summarises it for `watchtower db lockstats`. | Lock statistics are wrong | - |
| `logcanary` | C4 | - | - | The FILES-01 test harness: tests seed synced fields with canary strings, route every log writer into a Sink, and assert that no canary reached it. | Test support | [files](inventory/files.md); surface: auth-secrets |
| `pathglob` (2) | C3 | C | - | Matches slash-separated paths against globs: each segment with path.Match, and a "**" segment matches any number of segments. | A path rule matches too much or too little | - |
| `platform` (7) | C1 | T | NF | Holds the operating-system specifics of local unix sockets every Watchtower server shares: who is at the other end of a connection. | Another user's process is accepted on a local socket | surface: local-endpoints |
| `powerstate` (1) | C4 | T | - | Battery and power state of the Mac. | The daemon works at the wrong time and uses battery | - |
| `proctest` | C4 | - | - | Holds test-only process helpers: waiting for a process to end on a kernel event, never by polling or against a clock. | Test support | - |
| `sqlcipher` (13) | C1 | SM | WF | In-repo SQLCipher build of mattn/go-sqlite3: the encrypted SQLite driver (cgo). | The database cannot be opened or is not encrypted | surface: crypto-sync, supply-chain |
| `sqlcipher/cmd/interop` | C4 | - | - | Go half of the Go and Swift encryption interop test. | Test support | surface: crypto-sync |
| `textutil` (13) | C4 | - | - | Holds small text helpers shared by the prompt builders. | Prompt text is cut wrongly | - |
| `tower` (11) | C1 | O | NWF | The one interface every client reaches Watchtower's data through: a registry of named commands (domain.verb), an envelope, and a request ledger (tower_requests) that applies each write command once. | A client write is applied twice or without rights | surface: local-endpoints |
| `tower/api` (12) | C2 | OM | - | Holds the tower interface's wire types: the envelope every transport carries and each command's request and response. | The Mac, the phone and Go disagree about a command | - |
| `tower/commands` (1) | C2 | O | - | The one place every package registers its tower commands, so the daemon socket, the hub and the generator see one table. | A command is missing for every client | - |
| `tower/gen` | C3 | - | RF | Writes the Swift side of the tower interface from the Go types registered in internal/tower/commands: the types, the command list. | Generated Swift is wrong | - |
| `transporttest` | C4 | - | - | The transport contract suite: one scenario table run against every LLM transport adapter at the batch, stream and chat levels, and against the Workbench session agents. | Test support | [llm-transport](inventory/llm-transport.md) |
| `transporttest/fakecli` | C4 | - | - | The one fake CLI of the transport contract suite (internal/transporttest). | Test support | - |
| `ui` | C4 | - | - | Provides UI components and formatting utilities for CLI output. | Terminal output looks wrong | - |

### Swift modules

Screens show data and call the CLI, the tower socket or a query; the rules they must keep are often in Go. A screen where the owner approves something is as critical as the action itself.

#### Mac app: targets

| Module | Level | Data | Effects | What it does | Worst mistake | Protected by |
|---|---|---|---|---|---|---|
| `App` | C1 | OS | WFR | Startup, app state, windows, launch of the daemon and the database | The app does not start, or starts on the wrong database or key | [diagnostics](inventory/diagnostics.md), [workbench](inventory/workbench.md); surface: local-endpoints |
| `Database` | C1 | SMPDO | WX | Opens the shared database; queries that need the app | Data is damaged, or two writers disagree | - |
| `Models` | C3 | D | - | Few view models of data that need the app | A list shows wrong data | - |
| `ViewModels` | C1 | MDO | WRFX | State of every screen; calls the CLI and writes some rows | An owner action does something other than the button says | 7 contract files; surface: crypto-sync |
| `Utilities` | C3 | M | - | Emoji cache, Markdown to HTML, Slack text | Text from a message is shown as active HTML | - |
| `Resources` | C4 | - | - | Images, strings and bundled files | A resource is missing | - |
| `CodeEditorWeb` | C2 | C | - | JavaScript side of the code viewer and editor (Monaco) | An edit is lost or saved into the wrong file | - |
| `WelcomeTourWeb` | C4 | - | - | Pages of the welcome tour | The tour does not open | - |
| `OCRKit` | C2 | M | - | Text recognition in images | Text in an image is lost | - |
| `OCRHelper` | C2 | M | R | `watchtower-ocr`, the helper process that runs OCRKit | A crafted image stops the helper | - |
| `DesignKit` | C4 | - | - | Design components of the Mac app | Screens look wrong | - |
| `DesignKitCatalog` | C4 | - | - | Catalogue of the components | A component is not shown in the gallery | - |
| `DesignGallery` | C4 | - | - | Developer app that opens the catalogue | The gallery does not start | - |
| `CloudBridgeCore` | C2 | M | NWF | Core of the CloudKit bridge: frames, shares, push | Sync through iCloud stops | surface: crypto-sync |
| `WatchtowerCloudBridge` | C2 | M | NR | Signed helper that talks to CloudKit for the Go hub | The hub cannot reach iCloud | surface: crypto-sync |
| `WatchtowerCore` | C1 | SMPDO | WFRN | Models, queries and services without the ML stack; parts below | See its parts | 24 contract files; surface: data-lifecycle, llm-injection, local-endpoints |

#### Mac app: WatchtowerCore

| Module | Level | Data | Effects | What it does | Worst mistake | Protected by |
|---|---|---|---|---|---|---|
| `Services` (loose files) | C1 | SMOC | NRFW | Files in the folder itself: CLI runner, config writer, provider connection, launch and state rules, the key of the Stream Deck socket | A setting or key is written wrong, or a CLI call runs with wrong arguments | 9 contract files; surface: data-lifecycle |
| `Database` | C1 | SMPDO | WX | Database key, observer, lock metrics and typed queries | The key is mishandled, or a query writes wrong rows | 9 contract files |
| `Models` | C2 | MPDO | - | Swift models of rows and settings, managed policy, consent | Swift and Go read the same row differently | 8 contract files |
| `SessionAgent` | C3 | T | - | Registry of session agents | An agent is missing in the menus | [learn](inventory/learn.md), [plan-usage](inventory/plan-usage.md), [targets](inventory/targets.md), [workbench](inventory/workbench.md) |
| `Utilities` | C3 | - | - | Shared helpers | A date or a link is shown wrong | [learn](inventory/learn.md), [plan-usage](inventory/plan-usage.md), [targets](inventory/targets.md), [workbench](inventory/workbench.md) |
| `Services/Actions` | C1 | OM | RW | Approval cards of agent actions | The owner approves one thing and another one runs | 6 contract files; surface: llm-injection |
| `Services/AskExplain` | C3 | OD | - | Chat that explains one item of an ask | A wrong explanation | [learn](inventory/learn.md), [plan-usage](inventory/plan-usage.md), [targets](inventory/targets.md), [workbench](inventory/workbench.md) |
| `Services/Automations` | C2 | O | WR | Recipe list, drafts, grants | A recipe gets a permission the owner did not give | 5 contract files |
| `Services/Chat` | C1 | MO | NRW | Chat client logic, permissions and connectors | A tool request is answered wrongly | 5 contract files |
| `Services/CodeNav` | C3 | C | R | Symbol index client | Navigation points to the wrong place | [learn](inventory/learn.md), [plan-usage](inventory/plan-usage.md), [targets](inventory/targets.md), [workbench](inventory/workbench.md) |
| `Services/Company` | C1 | SO | R | Company setup links and bundles | A false bundle is accepted | 8 contract files |
| `Services/Connect` | C1 | S | RN | Sign-in drivers shared by the screens | A sign-in breaks or a secret is shown | [learn](inventory/learn.md), [plan-usage](inventory/plan-usage.md), [targets](inventory/targets.md), [workbench](inventory/workbench.md) |
| `Services/DatabaseRecovery` | C1 | SM | FR | Recovery phrase and repair of a locked database | The owner loses the database | [learn](inventory/learn.md), [plan-usage](inventory/plan-usage.md), [targets](inventory/targets.md), [workbench](inventory/workbench.md) |
| `Services/Inbox` | C2 | DO | WR | Inbox feed, folders and card actions | Cards vanish or an action hits the wrong card | 7 contract files |
| `Services/LocalPreview` | C1 | CM | N | Local server and rules for HTML previews | A page reads other files or sends data out | [learn](inventory/learn.md), [plan-usage](inventory/plan-usage.md), [targets](inventory/targets.md), [workbench](inventory/workbench.md); surface: local-endpoints |
| `Services/Memory` | C2 | DP | R | Memory vault reader | Notes are shown wrong or lost | [learn](inventory/learn.md), [plan-usage](inventory/plan-usage.md), [targets](inventory/targets.md), [workbench](inventory/workbench.md) |
| `Services/Notifications` | C3 | O | - | Which events alert on the Mac | Alerts are missing, or show private text | 5 contract files |
| `Services/OwnerConfirm` | C1 | O | N | Window that proves the owner is there | A program confirms instead of the owner | [learn](inventory/learn.md), [plan-usage](inventory/plan-usage.md), [targets](inventory/targets.md), [workbench](inventory/workbench.md) |
| `Services/ReportProblem` | C2 | T | R | Text of a bug report | A public report carries private data | 5 contract files |
| `Services/Review` | C2 | C | R | Diff review client | The owner approves a diff that is not the real one | 5 contract files |
| `Services/SessionDecisionDiscuss` | C3 | O | - | Chat about a decision of a session | A decision is explained wrongly | [learn](inventory/learn.md), [plan-usage](inventory/plan-usage.md), [targets](inventory/targets.md), [workbench](inventory/workbench.md) |
| `Services/SessionHost` | C2 | CO | N | Protocol client of terminal sessions | Input goes to the wrong session | [learn](inventory/learn.md), [plan-usage](inventory/plan-usage.md), [targets](inventory/targets.md), [workbench](inventory/workbench.md) |
| `Services/Skills` | C3 | O | F | Skill list and editing | A skill is damaged | [learn](inventory/learn.md), [plan-usage](inventory/plan-usage.md), [targets](inventory/targets.md), [workbench](inventory/workbench.md) |
| `Services/Slack` | C2 | MT | R | Slack modes and channel settings | An excluded channel is still synced | 5 contract files |
| `Services/Tower` | C1 | OM | N | Client of the tower socket | A command runs twice or without rights | [learn](inventory/learn.md), [plan-usage](inventory/plan-usage.md), [targets](inventory/targets.md), [workbench](inventory/workbench.md) |
| `Services/Tuning` | C3 | OD | R | Tuning proposals | The wrong instruction is changed | [learn](inventory/learn.md), [plan-usage](inventory/plan-usage.md), [targets](inventory/targets.md), [workbench](inventory/workbench.md) |
| `Services/VoiceRegistry` | C2 | P | W | Known voices | A voice is linked to the wrong person | [learn](inventory/learn.md), [plan-usage](inventory/plan-usage.md), [targets](inventory/targets.md), [workbench](inventory/workbench.md) |

#### Mac app: services

| Module | Level | Data | Effects | What it does | Worst mistake | Protected by |
|---|---|---|---|---|---|---|
| `Services` (loose files) | C1 | SMOC | NRFWX | Files in the folder itself: app update, CLI calls of the workbench, session cleanup, database recovery, recorder, owner presence, push of recipes to Git | A false update is installed, or a cleanup, merge or recording goes wrong | 8 contract files; surface: exec-sandbox |
| `AgentBrowser` | C1 | SM | NWFX | WebKit browser for agents: grants, sign-in, socket server | An agent acts on a site the owner did not grant | [agent-browser](inventory/agent-browser.md) |
| `ChatSurfaces` | C2 | MO | W | Chats beside a target, a track, a meeting and others | A chat gets the context of another item | [chat](inventory/chat.md) |
| `Connect` | C1 | S | RN | Sign-in drivers: Google, Slack, Jira, Linear, calendar, mail | A sign-in breaks or a secret leaks | - |
| `Inbox` | C2 | DO | W | Inbox state of the app | Cards vanish | - |
| `MacDictation` | C3 | M | - | Dictation into text fields | Speech is typed into the wrong field | - |
| `SessionHost` | C2 | CO | NR | Client of running terminal sessions | Input goes to the wrong session, or a session dies | [workbench](inventory/workbench.md); surface: local-endpoints |
| `Transcription` | C2 | MP | NF | On-device speech models: decode, speakers, streaming | A recording is lost, or audio leaves the Mac | surface: supply-chain |

#### Mac app: screens

| Module | Level | Data | Effects | What it does | Worst mistake | Protected by |
|---|---|---|---|---|---|---|
| `Views` (loose files) | C1 | OT | - | Files in the folder itself: status bar and menu of the tray, with the buttons for sync, automations, Watchman and updates | A button starts an automation or hands sessions to Watchman when the owner did not mean it | - |
| `Actions` | C1 | OM | - | Card where the owner approves an agent action | The card hides what will be sent | [agent-actions](inventory/agent-actions.md) |
| `AgentBrowser` | C1 | SM | - | Browser window and site grants | The owner grants more than the screen says | [agent-browser](inventory/agent-browser.md) |
| `Automations` | C1 | O | R | Recipes, runs, drafts and the push of recipes to Git | A recipe or its action is approved without its permissions shown | [automations](inventory/automations.md) |
| `Briefings` | C3 | D | - | Morning brief | The brief is not shown | - |
| `Calendar` | C2 | MP | WR | Events, meeting prep, recordings, transcripts | A private recording is shared or deleted | - |
| `CatchUp` | C3 | D | R | Recap of a period | The recap is not shown | [catchup](inventory/catchup.md) |
| `Chat` | C1 | MO | - | Main chat, approvals, artifacts | A permission request looks like something else | [chat](inventory/chat.md) |
| `Comments` | C3 | O | - | Comments on passages of a document | A comment lands on the wrong passage | - |
| `Common` | C2 | OM | - | Error view, shortcuts, owner-confirm window, sandboxed HTML | HTML from outside runs with rights | surface: local-endpoints |
| `Company` | C1 | SO | R | Company setup and connection | The owner connects to a stranger's app | [account-purge](inventory/account-purge.md), [linear](inventory/linear.md), [policy](inventory/policy.md), [slack-accounts](inventory/slack-accounts.md) |
| `Components` | C3 | O | W | Pickers, dictation button, badges | A picker saves the wrong value | [owner-identity](inventory/owner-identity.md) |
| `Connections` | C1 | ST | R | List and state of all accounts; the assistant that connects one, with its field for a secret | A secret goes to the wrong place, or a broken account looks healthy | [quick-connections](inventory/quick-connections.md) |
| `DayPlan` | C3 | O | WR | Day plan | The owner's edits are lost | - |
| `Digests` | C3 | D | - | Digests of channels and streams | A digest is not shown | - |
| `Home` | C1 | DO | RW | Start screen and Learn cards | The wrong action is approved from the start screen | [learn](inventory/learn.md) |
| `Ideas` | C3 | DO | R | Ideas and decisions | An idea is dismissed by mistake | [ideas](inventory/ideas.md) |
| `Inbox` | C1 | DO | WR | Feed, folders, Needs approval | An approval is hidden or goes to the wrong action | [ideas](inventory/ideas.md), [inbox-pulse](inventory/inbox-pulse.md), [reaction-commands](inventory/reaction-commands.md), [tracks](inventory/tracks.md) |
| `Jira` | C3 | M | - | Linked issues | A wrong issue is shown | - |
| `Memory` | C2 | DP | R | Memory notes | A note is deleted by mistake | - |
| `Notifications` | C3 | O | W | Notification settings | A setting does not do what it says | - |
| `Onboarding` | C2 | O | R | First setup, consent, connections | Consent is recorded that the owner did not give | - |
| `People` | C2 | PD | - | People cards | A card of the wrong person is shown | - |
| `QuickCapture` | C3 | O | W | Fast entry of a target | The entry is lost | - |
| `ReportProblem` | C2 | T | - | Bug report window | Private data is not visible before it is sent | [diagnostics](inventory/diagnostics.md) |
| `Settings` | C1 | SO | RWFX | All settings, accounts, privacy, database | All data is deleted by mistake, or a privacy setting shows a state that is not true | [features](inventory/features.md), [local-only](inventory/local-only.md), [quick-connections](inventory/quick-connections.md) |
| `Shared` | C4 | - | - | Panel rows and the host restart notice | A row looks wrong | - |
| `Sidebar` | C4 | - | - | Navigation and badges | A tab is not reachable | - |
| `Statistics` | C3 | MP | - | Activity by channel and person | Wrong numbers | - |
| `Targets` | C1 | O | WR | Target tree, details, brief chat | The wrong action is approved in a target chat, or a target is changed by mistake | [targets](inventory/targets.md) |
| `Tools` | C3 | T | - | State of the MCP server | Wrong setup text | - |
| `Tracks` | C3 | D | WR | Tracks and their events | A track is not shown | [tracks](inventory/tracks.md) |
| `Usage` | C3 | T | - | Plan limits, AI cost and this Mac's load | Wrong numbers | [plan-usage](inventory/plan-usage.md) |
| `Voices` | C2 | P | W | Registry of voices | A voice is linked to the wrong person | - |
| `Watchman` | C1 | O | RW | Hand-over of sessions, limits, decisions of the twin | The owner hands over more than the screen says | - |
| `WelcomeTour` | C4 | - | - | Welcome tour | The tour does not open | - |
| `Workbench` | C1 | CO | RWN | Board, sessions, asks, reviews, code viewer, Git | An answer, a merge or a cleanup hits the wrong session | [session-feed](inventory/session-feed.md), [workbench](inventory/workbench.md) |

#### Shared package: WatchtowerKit

| Module | Level | Data | Effects | What it does | Worst mistake | Protected by |
|---|---|---|---|---|---|---|
| `WatchtowerSync/CloudKitTransport` | C2 | M | N | Sync through iCloud | The phone stops syncing through iCloud | surface: crypto-sync |
| `WatchtowerSync/Energy` | C4 | T | - | Energy counters | Wrong counters | surface: crypto-sync |
| `WatchtowerSync/Link` | C1 | S | - | Pairing: invitation, grants, key box | A stranger's phone is linked | surface: crypto-sync |
| `WatchtowerSync/Relay` | C1 | OM | NF | Outbox of phone actions, uploads, wire types | An action is lost, repeated or out of order | surface: crypto-sync |
| `WatchtowerSync/Replica` | C2 | MOD | WX | Local copy of the Mac's data on the phone | The phone shows old or removed data | surface: crypto-sync |
| `WatchtowerSync/Secure` | C1 | S | - | End-to-end encryption, key store | Data can be read on the way, or cannot be opened | surface: crypto-sync |
| `WatchtowerSync/Sync` | C2 | M | N | Transport interface shared by CloudKit and the relay | Both transports break together | surface: crypto-sync |
| `WatchtowerKit/Copy` | C3 | - | - | Consent text shared by both apps | The owner agrees to a text that is not true | surface: crypto-sync |
| `WatchtowerKit/Models` | C2 | MO | - | Models of slices: asks, sessions, events | The phone and the Mac read a record differently | [session-feed](inventory/session-feed.md); surface: crypto-sync |
| `WatchtowerKit/Resources` | C4 | T | - | Generated list of agent capabilities | A stale list | surface: crypto-sync |
| `WatchtowerKit/Review` | C3 | O | - | Comments on Markdown passages | A comment lands on the wrong passage | surface: crypto-sync |
| `WatchtowerKit/Watchman` | C2 | O | - | Watchman forms and texts | A goal is sent with wrong limits | surface: crypto-sync |
| `WatchtowerKit/Workbench` | C3 | O | - | Texts of session close and cleanup | A cleanup reason is wrong | surface: crypto-sync |
| `WatchtowerKit/Workspace` | C1 | S | - | Keys, lease and peer records of an always-on workspace | The phone trusts the wrong host | surface: crypto-sync |
| `WatchtowerDesign` | C4 | - | - | Design tokens for both apps | Wrong colours | surface: crypto-sync |
| `WatchtowerRelayProto` | C3 | T | - | Generated relay protocol types | The client and the relay disagree | surface: crypto-sync |
| `WatchtowerHostedRelay` | C1 | S | N | Relay client: App Attest, identity, transport | Relay sign-in breaks or its key leaks | surface: crypto-sync |
| `WatchtowerHostedRelayTesting` | C4 | - | - | Test support | Test support | surface: crypto-sync |
| `WatchtowerE2ETesting` | C4 | - | - | Test support | Test support | surface: crypto-sync |

#### Shared packages: chat and interface

| Module | Level | Data | Effects | What it does | Worst mistake | Protected by |
|---|---|---|---|---|---|---|
| `WatchtowerChat/Sources/ChatWire` | C1 | MO | - | Chat wire types, action cards, routing | An approval is sent for the wrong request | [agent-actions](inventory/agent-actions.md), [chat](inventory/chat.md); surface: llm-injection |
| `WatchtowerChat/Sources/ChatUI` | C1 | MO | - | Chat screens for Mac and iPhone: feed, composer, artifacts | The approval card hides what will run | [agent-actions](inventory/agent-actions.md), [chat](inventory/chat.md); surface: local-endpoints |
| `WatchtowerChatText/Sources` | C3 | M | - | Artifact parser, Markdown runs, quote reply | Text of a reply is cut or changed | [chat](inventory/chat.md); surface: local-endpoints |
| `WatchtowerInterface/Sources` | C2 | OM | N | Typed client of the tower interface; `Generated` is written by `make gen-interface` | Swift and Go disagree about a command | - |

#### iPhone app

| Module | Level | Data | Effects | What it does | Worst mistake | Protected by |
|---|---|---|---|---|---|---|
| `App` | C1 | SMO | NWF | Startup, keychain, link store, hub sessions, notification routing | The phone loses its keys, or shows another hub's data | surface: crypto-sync |
| `App/Hubs` | C1 | SMO | NW | Sessions with each linked Mac or host | An action goes to the wrong hub | surface: crypto-sync |
| `App/Relay` | C2 | T | N | Relay account, subscription, deletion | The owner pays and gets no relay, or an account is not deleted | surface: crypto-sync |
| `DesignSystem` | C4 | - | - | Components of the phone app | Wrong look | surface: crypto-sync |
| `Features/Apps` | C3 | - | - | Screen of the other parts of the app | A part is not reachable | surface: crypto-sync |
| `Features/Asks` | C1 | O | - | Answers to asks | An answer goes to the wrong ask | surface: crypto-sync |
| `Features/Calendar` | C2 | MP | - | Calendar | A wrong event is shown | surface: crypto-sync |
| `Features/Chats` | C1 | MO | N | Chats with approvals | An approval is given for the wrong request | surface: crypto-sync |
| `Features/FirstLoad` | C4 | - | - | First load progress | Wrong progress | surface: crypto-sync |
| `Features/Hubs` | C2 | O | - | List of linked hubs | The wrong hub is removed | surface: crypto-sync |
| `Features/Inbox` | C1 | DO | - | Inbox feed | An approval goes to the wrong action | [chat](inventory/chat.md); surface: crypto-sync |
| `Features/Now` | C1 | DO | - | Start screen; one tap answers an ask of an agent | An answer goes to the wrong question, or something urgent is not shown | surface: crypto-sync |
| `Features/Onboarding` | C1 | S | N | Linking the phone to the Mac | A wrong Mac is linked | surface: crypto-sync |
| `Features/Recording` | C2 | M | FX | Audio recording | A recording is lost | surface: crypto-sync |
| `Features/Recordings` | C2 | M | X | List and upload state of recordings | A recording is deleted before the Mac has it | surface: crypto-sync |
| `Features/Settings` | C2 | OT | - | Settings, relay, diagnostics | A setting does not do what it says | surface: crypto-sync |
| `Features/StartForm` | C2 | O | - | Start of an agent session | A session starts with wrong rights | surface: crypto-sync |
| `Features/Usage` | C3 | T | - | Plan limits and the Mac's load | Wrong numbers | surface: crypto-sync |
| `Features/Workbench` | C1 | CO | - | Boards, sessions, chat with a session and answers to its permission prompts, Watchman's goal chat, decisions and merge cards | A permission, decision or merge is approved for the wrong session | [session-feed](inventory/session-feed.md); surface: crypto-sync |

#### iPhone app extensions

| Module | Level | Data | Effects | What it does | Worst mistake | Protected by |
|---|---|---|---|---|---|---|
| `NotifyService` | C1 | SMO | - | Opens an encrypted alert with the phone's keys | The text of an alert is shown for the wrong hub, or a key leaks | surface: supply-chain |
| `NotifyContent` | C3 | MO | - | Draws the alert | Wrong look of an alert | surface: supply-chain |

#### Swift packages: project files

Files in the root of a package only; the source folders are in the tables above.

| Module | Level | Data | Effects | What it does | Worst mistake | Protected by |
|---|---|---|---|---|---|---|
| `WatchtowerDesktop` (loose files) | C1 | - | - | Package manifest and pinned dependencies, lint and dead-code rules | A wrong pin links an unencrypted or changed database library | surface: supply-chain |
| `WatchtowerKit` (loose files) | C1 | - | - | Package manifest, lint rules | A wrong pin links an unencrypted or changed database library | surface: supply-chain |
| `WatchtowerMobile` (loose files) | C1 | - | - | Project definition, entitlements, signing and export options | The app ships with wrong rights, or cannot read its keys | surface: supply-chain |
| `WatchtowerChat` (loose files) | C3 | - | - | Package manifest, lint rules | The package does not build | [chat](inventory/chat.md); surface: supply-chain |
| `WatchtowerChatText` (loose files) | C3 | - | - | Package manifest, lint rules | The package does not build | [chat](inventory/chat.md); surface: supply-chain |
| `WatchtowerInterface` (loose files) | C3 | - | - | Package manifest, lint rules | The package does not build | surface: supply-chain |

External Swift packages: `GRDB.swift` (our fork), `swift-markdown`, `SwiftTerm`, `Yams`, `WhisperKit`, `FluidAudio`, `speech-swift`, and `ViewInspector` in tests.

## Repositories

| Repository | Visibility | Level | Data | What it is | Link with this one | Worst mistake |
|---|---|---|---|---|---|---|
| `watchtower` | public | C1 | all | The product: CLI, daemon, Mac and iPhone apps, guide | This repository | Any C1 mistake above |
| `homebrew-tap` | public | C1 | - | Homebrew cask for the Mac app (`aiwatchtowers/tap`) | The release workflow updates it from `packaging/homebrew-tap` | Users install a wrong or unsigned build |
| `GRDB.swift` | public | C1 | S M | Fork of GRDB.swift built with SQLCipher | Mac app, `WatchtowerKit` and the phone pin one exact version | The apps cannot open the encrypted database, or open it unencrypted |
| `relay` | private | C1 | T; sealed M | Hosted relay: Cloudflare Worker with Durable Objects (TypeScript), Go client, simulator | `internal/hub/transport/relay` and `WatchtowerHostedRelay` speak its protocol | Phones stop syncing, or traffic data leaks; content is end-to-end encrypted |
| `lending` | private | C2 | - | Public site: landing page and published guide | Publishes the guide; serves the public pages the product links to | Visitors get a false download link or privacy text |
| `nightwatch` | private | C2 | - | Watchtower always-on hub (private fork) | Fork of this repository | Private work is pushed to a public repository |
| `watchtower-archive` | private | C4 | - | Old private Watchtower repository, no longer developed | None | None for the product |

All are in the `aiwatchtowers` organization on GitHub.

## Critical modules with no contract

C1 modules of the tables with a "Protected by" column that no row of the inventory names. This shows a missing link in the documents, not missing tests: a contract kept under another module can still cover them.

- **Named by a security surface only:** `ownerconfirm` (in the text of [agent-actions](inventory/agent-actions.md), [chat](inventory/chat.md)), `confluenceedit` (in the text of [external-sources](inventory/external-sources.md)), `auth`, `caldav`, `calendar` (in the text of [account-purge](inventory/account-purge.md)), `slack` (in the text of [inbox-pulse](inventory/inbox-pulse.md), [owner-identity](inventory/owner-identity.md)), `netsec`, `platform` (in the text of [watchman](inventory/watchman.md)), `sqlcipher`, `tower` (in the text of [agent-actions](inventory/agent-actions.md)), `WatchtowerKit/Sources/WatchtowerSync/Link`, `WatchtowerKit/Sources/WatchtowerSync/Relay`, `WatchtowerKit/Sources/WatchtowerSync/Secure`, `WatchtowerKit/Sources/WatchtowerKit/Workspace`, `WatchtowerKit/Sources/WatchtowerHostedRelay`, `WatchtowerMobile/Sources/App`, `WatchtowerMobile/Sources/App/Hubs`, `WatchtowerMobile/Sources/Features/Asks`, `WatchtowerMobile/Sources/Features/Chats`, `WatchtowerMobile/Sources/Features/Now`, `WatchtowerMobile/Sources/Features/Onboarding`, `WatchtowerMobile/NotifyService`, and the project files of `WatchtowerDesktop`, `WatchtowerKit` and `WatchtowerMobile`.
- **Named by neither:** `chatsandbox` (in the text of [chat](inventory/chat.md), [llm-transport](inventory/llm-transport.md)), `shellread`, `slackconnector`, `connectwire`, `dpop`, `providerrouting`, `dbencrypt` (in the text of [search-indexes](inventory/search-indexes.md)), `dbkey`, `secretstore`, `dbfile`, `WatchtowerDesktop/Sources/Database`, `WatchtowerDesktop/Sources/Services/Connect`, the loose files of `WatchtowerDesktop/Sources/Views`, `WatchtowerDesktop/Sources/Views/Watchman`.

## Proposed change rules

A starting point for the owner to change. None of these rules is in force because of this file.

| Level | Before the change | Checks | Who may merge |
|---|---|---|---|
| C1 | Short design approved by the owner; the affected contracts named | Test for each failure path; full gate; two independent reviews, one of them for security | The owner |
| C2 | Contracts read; owner asked only if one changes | Tests of the package and its importers; full gate; one independent review | An agent after review, unless a contract changes |
| C3 | Nothing special | Tests of the package; full gate; one review | An agent after review |
| C4 | Nothing special | Tests of the package; lint | An agent |

Rules that depend on more than the level:

- Effect **E** or **X** raises the rules by one level: such a mistake cannot be taken back.
- Data **S** always follows the C1 rules.
- A module many others import (the number after its name) needs the tests of its importers too.
- A change to a contract or its guard test needs the owner at every level; this rule is already in force.
- A database migration follows the C1 rules wherever it is.
