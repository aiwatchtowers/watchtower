# Feature notes

How each feature works now: its parts, contracts, writers, failures and limits. Read the note before you change the feature, and update it in the same change.

- A feature with several notes has an overview first; its parts are listed under it. Read the overview, then only the part you need.
- A line here says what a note covers, not what it states. `grep` the folder for a name you cannot place.
- A note stays under 25 KB. When it grows past that, move a part to its own file and add a line here.
- Which modules the product has, and how critical each is: [module map](../modules.md). Rules for all documents: [docs/README.md](../README.md).

## Start, settings and the app itself

- [Onboarding](onboarding-v2.md): the first-run wizard: its steps, what each writes, resuming, skipping, and the agent and AI provider setup.
- [Modules](quiet-start.md): the parts of the app the owner sets up, removes and brings back, where that shows, and a map of the notes on the first screens.
- [First run](first-run.md): what state each feature is in, empty states, and the early first briefing, day plan and people cards.
  - [Home](first-run-home.md): blocks of the Home tab, where each gets its data, its refresh and its failure states.
  - [Daemon banner and start queue](first-run-daemon-banner.md): the one banner for a stopped background sync, and the queue behind every start and restart.
- [Welcome tour](welcome-tour.md): the one-screen tour in the Mac app and its three views: when it shows, turns with other prompts, the page contract, lockdown and claims data.
- [Learn Watchtower](learn.md): Home's feature cards: how they live in the guide, which ones show, signals of use, seen state and the version policy.
- [In-app help](in-app-help.md): the guide inside the app, the help chat and the checks that keep them in step with the release.
  - [The "?" on every tab](in-app-help-question.md): its questions, the help chat of its own, and what it does without an AI tool.
- [Connections tab](connections-tab.md): one tab for every account: the overview, the detail and pages of each service, the status rule.
- [Feature manager](feature-manager.md): the on/off registry of features, what each switch stops, and the hooks that fast-forward on turning one on.
- [Developer surface](developer-surface.md): the MCP tools `get_task_context` and `find_experts`, the skill pack and its installer.
- [Owner identity](owner-identity.md): who "the owner" is on any install: the ladder Slack, Google, Jira, Linear, mailbox; profile and briefing rows when the owner id changes; what runs with no owner.
- [Menu-bar tray, daemon lifecycle and CLI store](tray-daemon-lifecycle.md): app launch and quit, how the daemon starts, pauses and stops, its signals, and which CLI file runs.
  - [Daemon: sleep, Power Nap and Sync Now](tray-daemon-lifecycle-wake.md): what the daemon's loop does with a running cycle when the Mac sleeps, half wakes, or the owner presses Sync Now.
  - [App updates](tray-daemon-lifecycle-updates.md): finding, installing and relaunching a new version, release notes, and required minimum versions.
- [Daemon cycle](daemon-cycle.md): the order of the daemon's phases, their gates, schedules and timeouts.
- [Mac load](mac-load.md): CPU, memory and disk of the Mac: the sampler, its file, and the views on the Mac, the iPhone and the Stream Deck.
- [Report a Problem](report-a-problem.md): the prefilled GitHub bug report and `watchtower diagnostics`: what it prints, why it writes nothing, its time budgets and the form's ids.
- [Quick Connections](quick-connections.md): external MCP servers the owner adds: how Claude, Codex and Ollama mount them, which tools are allowed, OAuth, secrets, import from Codex and Claude Code.
- [Voice dictation](voice-dictation.md): one mic button that starts macOS dictation in the focused field: start, stop, closing panels, web editors, limits.

## Sources and accounts

- [Company setup](company-setup.md): the company bundle: one link or code that gives colleagues the company's own Slack, Google, Atlassian, Linear and Microsoft apps.
- [Connect with an agent](agent-connect.md): the connect assistant: playbooks, connect tools, socket, run rules, drivers, panel, lifecycle.
- [Slack accounts](slack-multi-account.md): several Slack workspaces side by side: account-scoped ids, sync, inbox and identity, links, scopes and rate limits.
  - [Slack accounts: backfill](slack-multi-account-backfill.md): `slack backfill`: fetch up to 31 days of one account again and digest only what no digest covered.
- [Slack Full](slack-full.md): a colleague's sign-in to the company's own Slack app with PKCE, token refresh, failures, and the Desktop side.
  - [Slack Full: app setup](slack-full-setup.md): how an admin creates or adopts the company's Slack app from Watchtower, and what is kept of the configuration token.
- [Slack Live](slack-live.md): reading Slack through the owner's own Claude or ChatGPT connector: tools, marks, where it is allowed and what is never stored.
- [Slack adaptive sync and Stop syncing](slack-adaptive-sync.md): rate limits (429, Retry-After), retries, the resumable search, cadence per account, `synced_at` and excluding a channel.
- [Slack send](slack-send.md): `send_slack_message` from chats and workbench sessions: draft in the owner's style, approval card, and the send itself.
- [Google accounts](google-multi-account.md): several Google accounts: data, token lock, sync, removal, shared, company and own Google project; also the one rule for account labels of every source.
- [Jira Multi-Account](jira-multi-account.md): several Atlassian sites: accounts, OAuth and API-token sign-in, status writers, sync, CLI, site choice and safe writes.
- [Jira status history](jira-changelog.md): how sync reads status changes, what it stores and how time in status is computed.
- [Jira custom fields](jira-custom-fields.md): finding an instance's custom fields, mapping them to roles and how sync reads the mapped values.
- [Linear connector](linear.md): sign-in, company client, sync, tables and views, write tools, CLI and limits.
  - [Linear: what reads the issues](linear-consumers.md): how briefing, inbox, targets, reactions, ideas, memory, search and the Desktop use Linear beside Jira.
- [Confluence knowledge connector](confluence-knowledge-connector.md): sign-in, page sync into the knowledge index, chunks, limits, deletions and failures.
- [Confluence page editing](confluence-page-editing.md): how the chat edits and creates Confluence pages behind an approval card: proposal, preview, apply, version checks, limits.
- [History backfill](history-backfill.md): the daemon's last phase walks a new source back to `sync.backfill_days`, newest chunk first, with the AI steps; holds, strikes, memory gate.
- [Source deletions and edits](source-deletions.md): how deleted or edited Slack, mail and Jira data leaves the tables and search, and the guard against false deletions.
- [Bulk-read limits and the audit log](bulk-read-limits.md): how much an outside agent may read at once, what is refused and what the audit log records.
- [Revoked access wipes the account's data](revoke-purge.md): leases, the notice, the purge plan and its steps, verification, kept tables and the Desktop's notices.
  - [Logins while an account's data is being deleted](revoke-purge-logins.md): the locks between each login path and a running purge.
  - [Inbox rules and memory of a wiped account](revoke-purge-inbox.md): how a wipe edits the owner's Inbox rules and what the clearing remembered.

## Inbox, automations and daily work

- [Inbox core](inbox-core.md): the Go feed behind the Inbox on every client: items, groups, order, states, counters and the files that pin them.
  - [Inbox core: cards](inbox-core-cards.md): how the feed builds the cards that are not plain automation artifacts, such as approvals and asks.
  - [Inbox core: writes](inbox-core-writes.md): `inbox.act` and the other tower commands for an Inbox row, their checks, replays, races and failures.
  - [Inbox core: clients](inbox-core-clients.md): how the Mac, the iPhone and Home draw the feed and share `InboxListModel`.
  - [Inbox rules](inbox-rules.md): the owner's top and fold rules: data, matching, every writer of the result, and how readers and clients use it.
  - [Inbox setup](inbox-setup.md): from the owner's words to rules: the tower commands, guesses, the AI draft, and the screens on the Mac.
  - [Short brief](inbox-short-brief.md): the lines at the top of the Morning brief card, how Go picks them, and both apps' views.
  - [The one-time clearing](inbox-clearing.md): how the old Inbox is cleared once, what stays out after it, older tracks and ideas, and its limits.
- [Inbox folders](inbox-folders.md): folders of the Inbox, the rules that file an entry, smart views, who writes them and how the tune chat changes them.
- [Inbox cards with a layout](inbox-card-blocks.md): block documents in automation cards, living cards, button presses, the Task button, and the editor's Look step.
- [Attention detection](attention-detection.md): which messages need the owner: detectors, watermarks, and who marks an item read or done.
- [Reaction commands](reaction-commands.md): an emoji on a Slack message becomes an agent action; the dictionary, the poll and the Inbox action strip.
- [Notifications](notifications.md): the one catalog of notices, the rule that decides where a notice goes, its tables, tower commands and dual paths.
  - [Notifications: delivery](notifications-delivery.md): how a notice reaches the iPhone through the hub, how the Mac shows and emits notices, and the settings screens.
- [Automations](automations.md): recipe files, hashes and confirmation, the permission manifest, tables and writers, the `automations` CLI, and links to every part below.
  - [Automations: sandbox and script API](automations-sandbox.md): the goja runtime and its memory, size and regex limits, `llm`, `state`, `output`, `log`, caps and dry run.
  - [Automations: scheduler, runs and budgets](automations-runs.md): daemon wiring, due times, how a run ends or waits, dark wake, two hosts, resume after a restart, token and time budgets.
  - [Automations: tools and agent()](automations-tools.md): `tool()` reads and writes, trust and auto grants, `mcp()`, `agent()` and its server, On This Mac Only inside a run.
  - [Automations: event triggers](automations-events.md): the event types, their `where` filters, the sync-cycle bus, reaction events and what is lost on a failure.
  - [Automations: workbench recipes](automations-workbench.md): recipes in a workbench folder, `shell()`, `ask()`, `session()`, recipes in Git and their push to main.
  - [Automations: writing and saving](automations-authoring.md): the assistant's procedure, `draft_automation`, `save_automation`, the editor chat's tools, the draft cache.
  - [Automations: the Mac app](automations-desktop.md): the Automations tab, the editor panel and its save, quick run, the leader key and the start form.
  - [Automations: Inbox cards](automations-inbox.md): output cards of a run in the Inbox, their buttons and Reply, card state and failure notices.
  - [Automations: templates](automations-templates.md): the shipped templates, their placeholders and how one is installed.
- [Built-in automations](built-in-automations.md): the engine: registry, slots in the sync cycle, the row, confirmation, runs, primitives, the one-time upgrade, adding one.
  - [Built-in automations: recipes](built-in-automations-recipes.md): what each shipped built-in does, when it is due and what it writes: morning brief, tracks, ideas, reactions, waiting, approvals.
  - [Built-in automations: watched tracks](built-in-automations-watches.md): watched tracks, Personal recipes that collect events for one instruction: binding, writers, runs, privacy.
- [Inbox Tune chat](tuning-chat.md): the `inbox_tuning` chat on the Mac and the phone: tools, proposal cards, prompts composed in Go, and the turn lock.
- [Catch-Up](catchup.md): the recap of a period away: window, sources, the AI call and who acknowledges it.
- [Ideas and decisions registry](ideas-decisions-registry.md): how ideas, notes and decisions are mined from each source, merged and shown; floors, backfill, tables, writers, config.
- [Meeting Transcriber](meeting-transcriber.md): data, writers, recap, notes, private meetings and model input of recorded meetings, and a map of the parts.
  - [Meeting Transcriber: recording](meeting-transcriber-recording.md): audio capture, crash safety, the transcription queue, recovery of files, and recordings from the phone.
  - [Meeting Transcriber: engines](meeting-transcriber-engines.md): speech-to-text providers, windows, live and batch paths, text over silence, warm engine and model downloads.
  - [Meeting Transcriber: speakers](meeting-transcriber-speakers.md): who said what: diarization, the owner's voice, and the registry of known voices with its invariants.
  - [Meeting Transcriber: Meetings tab](meeting-transcriber-tab.md): the Desktop screen with events and recordings, its search, and the reasons shown while a recap is missing.
- [Private meetings and export](private-meetings.md): recordings that never reach an AI provider, the rule for every reader of recordings and recaps, and transcript export (CLI formats, Desktop file writes).
- [Brief chat of a target](target-brief-chat.md): the New target composer, the first brief to the assistant, and actions in a target's chat that apply by themselves or wait for approval.
  - [Brainstorm](target-brief-chat-brainstorm.md): the chat that only proposes: which chat it uses, its mark, how it starts and ends.

## Knowledge and memory

- [Knowledge search](knowledge-search.md): the full-text index: sources, cursors, `kb_dirty`, ranking, tools, the feature switch, hidden sources.
- [Images become knowledge](media-knowledge.md): how images from sources are fetched, described by a model and indexed, with limits, retries and deletion.
- [Memory](memory.md): the vault of markdown pages and its index: when it runs, sources, provenance, beliefs, where memory is read, settings.

## AI models, cost and consent

- [AI pipelines](ai-pipelines.md): how the background pipelines call the models: generators, timeouts, workers, batching, model choice, prompts, language and untrusted text.
- [Model and provider registry](model-provider-registry.md): one list of AI providers and models: tiers, capabilities, config keys, how to add a model or provider, and the tests that hold it together.
  - [Registry: OpenCode](model-provider-registry-opencode.md): OpenCode as an AI provider: model lists, private configuration, clients for pipelines and chat, errors and limits.
  - [Registry: Antigravity](model-provider-registry-agy.md): Antigravity (`agy`) as an AI provider: models, how a call is isolated, errors and limits.
- [Claude ↔ Codex quota routing](provider-fallback.md): how a background model call moves to the other provider when one is out of quota, and when it must not.
  - [Quota routing in chats](provider-fallback-chat.md): how chats and calls with tools choose between the preferred provider and the reserve, the sticky reserve, and how Mac and iPhone show it.
  - [AI provider settings](provider-fallback-settings.md): how Go and Swift share the AI keys of `config.yaml`, what the connection and limits checks prove, how the daemon takes a change without a restart.
- [Subscription plan limits](claude-plan-limits.md): Claude, Codex and Antigravity plan usage, history and forecast on the Mac and the iPhone: how it is read and stored.
- [LLM usage ledger](llm-usage-ledger.md): the `llm_calls` row of every model call: who records it, labels and cost, daily history, `usage llm`, and the guard for a new call.
- [Attempt budgets and cadence gates](strong-tier-cost-fixes.md): daily failure budgets and "only on new material" gates of day plan, briefing, rollup, people cards, next steps and Jira boards.
- [Background AI consent](background-ai-consent.md): the one yes before Watchtower runs AI on its own: state, writers, call origin, where the pause holds, adding a model call.
- [On This Mac Only](local-only-raw-data.md): keeping Slack, mail or meetings from cloud models: the setting, model setup, how a call is decided, chats, automations, what is not protected.
  - [On This Mac Only: local calls, waiting and sending](local-only-calls.md): how a local call runs, what waits or spends an attempt, when a call goes to the cloud.
- [Adding a harness](adding-a-harness.md): the checklists for a new LLM transport or session agent module, step by step, with the completeness tests that check them.
  - [Adding a harness: folder tools](adding-a-harness-folder-tools.md): how a harness gets `folder_list`, `folder_search` and `folder_read` of Watchtower instead of its CLI's own file tools.
  - [Adding a harness: hook plugin](adding-a-harness-hook-plugin.md): rules for a session agent that needs files before it starts (OpenCode, Antigravity) or runs its hooks in our plugin (OpenCode).
  - [Adding a harness: lessons](adding-a-harness-lessons.md): what Copilot, OpenCode and Antigravity taught; check each point against a live CLI before a new module.
  - [Adding a harness: registry](adding-a-harness-registry.md): how a module reaches the Desktop, the phone, the plan-usage page and the conformance suite without code that names it.
- [GitHub Copilot](copilot-harness.md): Copilot as an LLM provider and a session agent: runs, homes, hooks, resumes, permissions, held lines and limits.
- [Antigravity CLI (`agy`)](agy-harness.md): `agy` as an LLM provider and a workbench session agent: flags, hooks, MCP, sandbox, models and limits.
- [OpenCode](opencode-harness.md): OpenCode as an LLM provider: the calls, private config folder, sign-in, models, failures, usage, limits and guards.
  - [OpenCode sessions](opencode-harness-session.md): OpenCode as a workbench session agent: launch, session folder, plugin, permissions, ask guard, forms and failures.

## Chat

- [Unified chat](unified-chat.md): overview of the main AI chat with one Go engine in the daemon, its clients on the Mac and the iPhone, its lifecycle and limits.
  - [Unified chat: the socket](unified-chat-socket.md): `chat.sock` events, operations, repeated sends, message parts with their fallbacks, and the approval payload.
  - [Unified chat: helpers](unified-chat-helpers.md): sub-agents of an answer, their rows and writers, who asks for approval, the Mac's live line and left panel.
  - [Unified chat: the composer](unified-chat-composer.md): input field, chips, sending while the assistant answers, the routing pill, message menus and the thinking line.
  - [Unified chat: the feed](unified-chat-feed.md): how lazy chat feeds keep the reader's place, follow new messages, and repair a blank view.
  - [Unified chat: reading place](unified-chat-reading-place.md): where a chat opens, how each device stores the place, and when a chat counts as read.
- [AI chat: session, prompt and data](chat-redesign.md): the main chat's engine, the warm Claude child, prompt sections, tables, turns and recovery.
  - [AI chat: providers that run one call per turn](chat-redesign-backends.md): the turn backend for Codex, Ollama and others, Codex run flags, the Ollama loop.
  - [AI chat: files, artifacts and the right panel](chat-redesign-artifacts.md): attachments, the artifact grammar, versions, edits and the panel.
  - [AI chat: select to ask](chat-redesign-selection.md): the "Ask about this" chip, quotes and the native text views that draw an answer.
  - [AI chat: a local model's turns](chat-redesign-local-turns.md): why and where answers made on this Mac stay out of cloud prompts.
- [Embedded chats](embedded-chat.md): the assistant chats inside other screens: contexts, their tools, drafts, history, sending while a turn runs and the shared chat engine.
- [Chat: claude.ai tools](chat-claude-ai-tools.md): publishing to claude.ai and using its connectors from the main chat: when it is on, the sandbox, the gate, approval rows, the connector list.
- [Chats with workbench parity](chat-workbench-parity.md): the shared tool set of in-app chats, their workbench binding, working folder and file sandbox.
  - [Chats with workbench parity: the permission gate](chat-workbench-parity-gate.md): which built-in calls run, ask or are refused: secrets, the card, Allow always, Bash rules and leases.
- [Agent actions](agent-actions.md): how a model proposes a write and the owner approves it: the tool registry, `agent_actions`, surfaces, MCP modes, trust, cards, retry and expiry.
- [HTML artifacts](html-artifacts.md): HTML made by the chat: grammar, the sandboxed web view, links, export and the iPhone view.
  - [Previews of workbench HTML files](html-artifacts-file-previews.md): Source/Preview in the code viewer, Open in Browser, the loopback server and its policy.
- [Comments on a chat artifact](artifact-comments.md): selecting passages of an artifact in the chat panel and sending the comments as one message.
- [MCP server](mcp-server.md): the `watchtower mcp` server: its surfaces, flags, tools, database access and lifetime.

## Workbench and its agents

- [Workbench](workbench.md): overview of folder-bound boards with agent sessions: data, MCP server, brief, agent rules, and a map of all the parts below.
  - [Workbench: owner asks](workbench-asks.md): `ask_owner` and `owner_asks`, ask kinds, how an answer reaches the agent, the Stop guard, and raising a question the agent left in the chat.
  - [Workbench: the board](workbench-board.md): statuses, columns, archive, grouping, target fields and images, who writes the board, and its Desktop view.
  - [Workbench: board drift](workbench-drift.md): the mechanical check of targets against git and GitHub, its finding kinds, cache and limits.
  - [Workbench: starting a session and its worktree](workbench-worktrees.md): session start, when a session gets its own worktree, which checkout it works in, and the `git worktree` guards.
  - [Workbench: the spare worktree](workbench-spare-worktree.md): the one prepared worktree per git workbench that makes a new session start in about a second.
  - [Workbench: session cleanup](workbench-cleanup.md): the one command that removes a session's worktrees and branches, and what it always keeps.
  - [Workbench: automatic cleanup and its settings](workbench-cleanup-auto.md): the daemon's hourly cleanup, idle worktrees, build output, and the per-workbench setting.
  - [Workbench: session host](workbench-session-host.md): the process that owns the terminals, so sessions survive an app update or crash; versions, sockets, reattach.
  - [Workbench: native session delivery](workbench-native-delivery.md): how Watchtower's lines reach a running Claude Code or Codex session without typing into its prompt.
  - [Workbench: what a session is doing](workbench-session-state.md): the hooks that record working, waiting and permission states, which write wins, and the known gaps.
  - [Workbench: session report and starting from a target](workbench-session-report.md): what one session did, the `finish_session` gates, and a start from a target.
  - [Workbench: sessions panel and panes](workbench-sessions-panel.md): the sessions list, panes, switching, deletes, plain terminals and the ask drawer.
  - [Workbench: the Desktop page, menus and terminal view](workbench-desktop.md): page layout, Go to…, menu shortcuts, the terminal view and opening a folder.
  - [Workbench: several folders, sub-sessions and agent messages](workbench-folders.md): equal folders, sub-sessions, messages between sessions, and the merge command.
  - [Workbench: branches, fetch and safe git reads](workbench-git.md): the branch switcher, fetch, and why reading a folder's git state runs no program from it.
  - [Workbench: code viewer and editor](workbench-code-viewer.md): the FILES tree and the Files pane: reading, editing, and save rules that never overwrite a newer file.
  - [Workbench: methodology, skills and hook commands](workbench-methodology.md): methodology presets, installed skills and their sections, and the hook commands.
  - [Workbench: Codex as the session agent](workbench-codex.md): what differs when a session runs Codex CLI: hooks, trust, rollouts and resume.
  - [Workbench: session input and permission answers from the phone](workbench-phone.md): how the linked iPhone sends a line to a session and answers a permission prompt.
- [Session chat feed](session-chat-feed.md): how an agent's transcript becomes one feed for the Mac and the iPhone: parsers, entries, paging, owner quotes, permission card.
  - [Workchat on the Mac](session-chat-feed-workchat.md): the chat mode of a session's pane: composer, outgoing line states and holds, permission card, asks, links.
  - [Live line, agents and steps of a session](session-chat-feed-live.md): what an agent does now, its running agents and the steps of its turn.
  - [Dialogs that only the terminal can answer](session-chat-feed-terminal-dialogs.md): Claude's computer-use permission dialogs: how they are seen, the card, and why lines wait.
  - [The session chat on the iPhone](session-chat-feed-phone.md): requests, payload, kept copies, and lines sent from the phone to a session.
  - [How fast a session chat opens on the iPhone](session-chat-feed-speed.md): the hub's feed cache, tail before the full chat, the answer chase and the timing log lines.
  - [OpenCode and Antigravity feeds](session-chat-feed-pulled.md): modules that read their own chats (`PulledFeed`), their formats and limits.
- [Session decisions journal](session-decisions.md): `record_decision` and the Watchman chat as writers, owner quotes, and the Desktop's list and Discuss chat.
- [Agent bus](agent-bus.md): session directory, channels, claims, messages and wakes between the agent sessions of a workbench.
- [Agent browser](agent-browser.md): the WebKit browser for sessions and the chat: shape, grants, the wheel, sign-in, panel, who writes what.
  - [Agent browser: the request for sites](agent-browser-request.md): `browser_request`, its cards, who asked, waiting and races.
  - [Agent browser: pages, popup and scripts](agent-browser-page.md): what a page may load and where it may go, what the agent sees, the sign-in popup, the script question.
  - [Agent browser: failure paths and limits](agent-browser-failures.md): each failure with the test that holds it, and what the browser cannot do.
- [Agent instructions](agent-instructions.md): the owner's standing text for workbench agents and AI chats: where it is kept, who gets it, and how the model proposes a change.
- [Agent coach](agent-coach.md): weekly proposals to edit the owner's agent setup: evidence, gates, Accept and Roll Back, the 14-day verdict, CLI and Desktop.
  - [Agent coach: destinations](agent-coach-destinations.md): which texts a proposal may edit, and how Accept and Roll Back write each: app texts, allow rules, home files, repositories.
- [Agent analytics](agent-analytics.md): the import core: `agentlog.db`, its tables and writers, dedupe, scans, prices, commands, contracts.
  - [Agent analytics: Claude Code transcripts](agent-analytics-claude.md): finding the files, parser rules, baseline parts, inserts, carry, and how to change the parser.
  - [Agent analytics: other agents](agent-analytics-agents.md): how Codex, Copilot, OpenCode and Antigravity sessions are found, read and priced, and their limits.
  - [Agent analytics: hints](agent-analytics-hints.md): the hint rules with thresholds, ranking, language and advice per agent.
  - [Agent analytics: report and pane](agent-analytics-report.md): time model, tasks, Context, Skills and Trouble, `agents report`, and the Desktop pane.
  - [Agent analytics: spend and history](agent-analytics-spend.md): the spend walk, Watchtower's own cost, the daily tables, `agents history` and its markers.
- [Tuning session](tuning-session.md): a workbench agent session that reads what the owner's AI setup costs and proposes edits to prompts, skills and instructions for the owner to accept.
- [Spec review](spec-review.md): the review of a spec or plan by a second model: rounds, findings, answers, the loop, data and failures.
  - [Spec review in the Mac app](spec-review-desktop.md): the review screen, marks on findings, the loop's progress and the Swift side of the shared answer format.
- ["Not clear?" on an ask](ask-explain-chat.md): a chat that explains one question or check step: its key, folder, prompt, failures, and what leaves it out of knowledge.
- [Diff reviewer / Branch review](diff-reviewer.md): review rounds over a session's changes: snapshots, data, commands, the reviewed place, carry-over, the pane and limits.
  - [Diff reviewer: map and overview](diff-reviewer-overview.md): mechanical chapters, the AI overview run with its budgets and cache, wrap-up, and the finish check.
  - [Diff reviewer: the agent's side](diff-reviewer-agent.md): undo of one hunk, the agent's review tools, lenses, lessons from repeats, and the Reviewer chat.
- [Code navigation](code-navigation.md): the code index, go to definition and references in the workbench viewer, questions about code, code walks and Hand to Session.
- [Stream Deck](stream-deck.md): the deck's screens, which workbench, asks, reviews and automations it offers and when, the preferences, and the locked Mac.
  - [Stream Deck: from a press to the app](stream-deck-messages.md): signed messages, the key and the socket, every kind of press and what the app checks.

## Watchman

- [Watchman: overview](watchman.md): the map of the owner's twin: main parts, code packages, tables and the list of its notes. Start here.
  - [Watchman: hand-over (arming)](watchman-arming.md): what a hand-over and a Take back write, how long it lasts, who may write it and what ends it.
  - [Watchman: what holds a task](watchman-blocks.md): how the one reason of a held task is chosen and shown, how blocks end, plan holds, and how an answer reaches the agent.
  - [Watchman: board writes from the goal chat](watchman-board.md): creating and changing targets under the goal, tasks worked on elsewhere, and recording the owner's decisions.
  - [Watchman: session control from the chat](watchman-chat-sessions.md): the chat's tools to list, read, start, stop, restart, close and message the goal's sessions.
  - [Watchman: the goal's chat](watchman-chat.md): how a turn is built, its tools, lines to the agent, files, the model choice and branches.
  - [Watchman: check-ins](watchman-checkin.md): the daemon's turns in the goal's chat, the start turn and the minute pass: when they run, what they may do, how they report.
  - [Watchman: carrying a target to the end](watchman-finish.md): starting the next task's session, closing tasks done elsewhere, and the umbrella's way to the default branch.
  - [Watchman: the goal and the judge](watchman-goal.md): goal tables and criteria, the hand-over's goal, how the judge decides, goal reached, and who approves documents.
  - [Watchman: a handed session on the iPhone](watchman-iphone-session.md): the phone's session screen, hand-over, start with Watchman, progress and judging decisions.
  - [Watchman: the goal's chat on the iPhone](watchman-iphone.md): the phone's chat screen and its waiting messages: the queue on the Mac, writers, failures and returned texts.
  - [Watchman: journal and feedback](watchman-journal.md): the record of decisions, its Inbox entry and Home tile, and how the owner's judgement is stored.
  - [Watchman: learning and backtest](watchman-learning.md): the precedent index, rule profiles, sleep window and backtest of `internal/watchman`.
  - [Watchman: hard limits and the guard](watchman-limits.md): the actions only the owner may take, the tables and layers that stop them, and each agent's guard. Read before any change to a limit.
  - [Watchman: merging](watchman-merge.md): who merges, task and pull request merges, merge cards, fix requests and what happens after a failure.
  - [Watchman: one-time passes](watchman-passes.md): how a stopped call runs once with a pass, and the pinned pass for the agent's own merge.
  - [Watchman: reviews](watchman-reviews.md): the twin's review of a spec or plan and of a session's diff: input, verdicts, parks and rounds.
  - [Watchman: what the owner wrote in a session](watchman-owner-lines.md): how the owner's lines are read and saved (`internal/ownerlines`), what they hold back, and the merge set an approval covers.
  - [Watchman: project settings](watchman-settings.md): the settings of each workbench, where they are stored, their defaults and who writes them.
  - [Watchman: stalled sessions](watchman-stall.md): how a stall is found, the ping, the restart and the park, long tool calls and restart chains.
  - [Watchman: sub-sessions](watchman-sub-sessions.md): how a parent's hand-over covers its helpers, and what one Take back releases.
  - [Watchman: wait points and the twin worker](watchman-twin.md): the `watchman_items` rows, their leases, how the twin decides and acts, and failures.
  - [Watchman: the session view on the Mac](watchman-view.md): the view that replaces the terminal of a goal's one session: which session that is, the line in the others, side panel and goal chat.

## iPhone, hub and relay

- [Mobile companion](mobile-companion.md): start here for the iPhone app: architecture, which part covers what, organization policy, keeping the Mac awake, known limits.
  - [Mobile: encryption](mobile-companion-encryption.md): the end-to-end encryption of hub and phone: threat model, keys, envelope, replay guards, the locked phone, frozen test vectors. Contracts E2E1–E2E18.
  - [Mobile: linking](mobile-companion-linking.md): the QR code, the owner's answer, what a phone may do, unlink, removal by the tower, key rotation.
  - [Mobile: several towers](mobile-companion-multi-hub.md): one phone linked to several towers: ids, isolation, switching, one chosen tower at a time, what each screen shows.
  - [Mobile: the Mac side](mobile-companion-hub.md): the session records a hub publishes, Settings → Mobile and its status lines, phone recordings processed on the Mac.
  - [Mobile: the Kit](mobile-companion-kit.md): `WatchtowerKit`: wire rules, the CloudKit transport, conditional writes, the replica, the outbox and action order.
  - [Mobile: fetching and background](mobile-companion-sync.md): when the phone asks for data, how screens read the replica, and the rules that keep iOS from killing the app in the background.
  - [Mobile: the app shell](mobile-companion-phone.md): boot, tabs, Settings, first load after linking, the data's age, usage, diagnostics and the demo tour.
  - [Mobile: Inbox and Now](mobile-companion-inbox.md): the phone's Now cards and Inbox: how it reads and acts on the tower's Inbox, swipes, approvals, History.
  - [Mobile: Workbench](mobile-companion-workbench.md): sessions, the board and asks on the phone; starting, closing and typing into a session, images, permission answers, Watchman.
  - [Mobile: calendar and recordings](mobile-companion-recordings.md): the calendar tab and audio recording on the phone: capture, locked phone, upload to the tower, retries and receipts.
  - [Mobile: work alerts](mobile-companion-alerts.md): how an alert about a session, ask or permission request reaches the lock screen over iCloud and over the relay.
  - [Mobile: build and ship](mobile-companion-build.md): build, test and sign the phone app, TestFlight and App Store, provisioning profiles for iCloud sync, CloudKit environments and schema.
- [AI chat on the iPhone](iphone-chat.md): the phone's Chats tab over the relay: writers, actions, slices, the app's views, limits, Go and Swift fixtures.
  - [The Inbox's Tune sheet and the Watchman chat on the iPhone](iphone-chat-tune.md): the two phone sheets that run on `TuneChatClient` and the `tune_feed` record.
- [iPhone Duo](iphone-duo.md): two columns on a foldable iPhone's inner display: layout modes, the shared path, rules on folding, and guard tests.
- [Go hub](go-hub.md): the daemon's phone hub: its parts and packages, action order, CLI, sidecar database, `session-host` protocol and test workspace; start here for any go-hub part.
  - [Go hub: the phone's actions](go-hub-actions.md): applying a phone action: deadlines, replays, failure sentences, session start and stop, automation form, phone recordings, Mac load.
  - [Go hub: pushes, notification settings and measurements](go-hub-alerts.md): how an alert becomes a push, which rules stop it, settings from the phone, relay health on the Mac, latency samples.
  - [Go hub: where it runs](go-hub-hosts.md): desktop and headless hosts, start and mode, where the hub's keys live, adopting the Swift hub's state, Linux differences.
  - [Go hub: the phone's Inbox](go-hub-inbox.md): Inbox slices the hub publishes, legacy cards, the `inbox_act` action and its capability.
  - [Go hub: linking a phone](go-hub-linking.md): pairing codes and streams, grants, which row owns a relay id, how a Relay link moves an iCloud Mac, unlinking.
  - [Go hub: reading and writing the phones' mailboxes](go-hub-mailbox.md): mailbox reads, echoes, the event lane, processor locks and how the hub stays inside the relay's op limits.
  - [Go hub: publishing to the phone](go-hub-publishing.md): slices, what triggers a publish, save failures, pauses, the heartbeat, first load of a new phone, runners on request.
  - [Go hub: transports, admission and the transport switch](go-hub-transports.md): relay and iCloud transports, vouched admission, who pays, switching between them, key rotation.
  - [Go hub: Inbox Tune from the phone](go-hub-tune.md): the Tune action kinds, the runner child, the `tune_feed` record, capability and old versions.
  - [Go hub: Watchman from the phone](go-hub-watchman.md): the `watchman_session` record, hand-over, goal and chat actions, their refusals, races and settings.
- [Relay client](relay-client.md): the paid transport between the iPhone and a tower, seen from the phone: map of the parts, where the code is, and shared rules.
  - [Relay client: transport](relay-client-transport.md): HTTPS client, WebSocket, sealed records, acknowledgements, errors, close codes and reconnects in `WatchtowerHostedRelay`.
  - [Relay client: linking](relay-client-linking.md): relay identity, App Attest, scanning a code, moving an iCloud link to Relay, and replacing or keeping the phone's slots.
  - [Relay client: subscription](relay-client-subscription.md): who pays, what the phone and the hub do when that changes, the Relay screens, relay pushes and measurements.
  - [Relay client: follower](relay-client-follower.md): what the phone does when its Mac changes transport, how each route keeps its data, long loads, and key rotation.
  - [Relay client: account deletion](relay-client-deletion.md): how the phone deletes its Relay account, the steps, crashes in the middle, and what is left behind.
  - [Relay client: testing](relay-client-testing.md): the in-memory relay for normal suites and the scripts that run the same tests against a real local relay.
- [Live link](live-link.md): records inside relay events, requests over the socket, overlays for unconfirmed taps, wake, the chat answer chase, latency measurements.
- [Tower interface](tower-interface.md): typed commands the daemon runs for the Mac and the phone: envelope, refusals, callers, request ledger, socket, generator.
  - [Tower interface: clients](tower-interface-client.md): the Swift client: reconnects, presses, the Mac's socket, and the Inbox screen models both apps share.
- [Always-on hub](always-on-hub.md): overview of a second host that works while the Mac is away: the parts of this note, who writes what, release and updates of the host, running on Linux.
  - [Always-on hub: tables](always-on-hub-tables.md): which tables and columns travel between the two hosts and by which key, the hub's own goose migrations, sync watermarks.
  - [Always-on hub: journal](always-on-hub-journal.md): triggers, pack, ship, pull and apply, what ships without the lease, which writer wins, rewinding after a lost lease.
  - [Always-on hub: accounts](always-on-hub-accounts.md): the account map between hosts, an account purge on both hosts, the access stamp, OAuth sign-in on the always-on host.
  - [Always-on hub: host runner](always-on-hub-host.md): the lease gate, take-over and hand-back, key rotation, the status block, mixed versions, removing an always-on host.
  - [Always-on hub: seed and settings](always-on-hub-seed.md): seed and reseed of a host, the settings record, On This Mac Only on the host, the memory vault copy, recordings turned private.
  - [Always-on hub: owner actions](always-on-hub-owner-actions.md): the not_holder refusal, rows that stay local, ideas queued for the other host, press_id so that one tap runs once.
  - [Always-on hub: effects](always-on-hub-effects.md): which host runs a recipe, runs when the lease moves, external sends that are never repeated and how a stranded one is settled.
  - [Always-on hub: phone](always-on-hub-phone.md): how the iPhone joins two hubs into one workspace, reads the lease, shows the holder's Inbox and resends a refused press.

## Data, encryption and policy

- [Database encryption](db-encryption.md): overview of SQLCipher under one key per workspace: the rules that hold everywhere, the files, sealed sign-ins, and limits.
  - [Database encryption: the engine](db-encryption-engine.md): the in-repo Go driver and its patches, the GRDB fork, the Go-Swift interop test, and how to upgrade SQLCipher.
  - [Database encryption: keys](db-encryption-keys.md): how a key is made, stored and read, named failures, who sees which one, cache sizes, and the CLI helper bundle.
  - [Database encryption: recovery](db-encryption-recovery.md): `db shell`, `db key`, `db start-fresh`, the recovery phrase, the Desktop's key screens, and moving to a new Mac.
  - [Database encryption: existing installs](db-encryption-existing-installs.md): the one-time encryption of a plaintext database, its crash states, restore, and leftover copies.
- [Database compaction](db-compact.md): compacting the database at launch: when it runs, locks, free space, the copy and swap, failures, and the rowid rule for tables.
- [SQLite write-lock metrics](db-lock-metrics.md): `dblock.jsonl`, its thresholds and call sites in Go and Swift, `db lockstats`, and rules for short write transactions.
  - [Desktop writes off the main thread](db-lock-metrics-desktop-writes.md): how each Mac screen writes the database without blocking the main thread, and the guards for it.
- [Files outside the database](files-outside-db.md): which files Watchtower keeps outside SQLite, what they hold, who writes them, how they are sealed and when they are deleted.
  - [Files of the agent CLIs](files-outside-db-agents.md): the session and history files that claude, codex and the other CLIs write for Watchtower's calls, and how they are kept away or removed.
- [Time Machine exclusion](time-machine-exclusion.md): how everything Watchtower writes is kept out of backups, when the mark is set, and what is not covered.
- [Organization policy (MDM)](mdm-policy.md): which forced settings a company can set, where Go and Swift enforce each key, and how the policy is read, shown and tested.
