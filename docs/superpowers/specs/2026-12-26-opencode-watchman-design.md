# Watchman for OpenCode sessions

**Target:** #3542 (group #3013, umbrella #2850). **Date:** 2026-12-26.
**Builds on:** [OpenCode harness design](2026-12-13-opencode-harness-design.md), [docs/features/watchman.md](../../features/watchman.md), contracts WATCHMAN-01, -04, -05 in [docs/inventory/watchman.md](../../inventory/watchman.md).
**Mockup:** none. No new screen: two existing text places get a new sentence (§3) and one button appears that Claude Code and Codex sessions already have.

## Problem

An OpenCode session cannot be handed to Watchman today (`Caps.Unguarded`). Two things are missing:

1. The guard reads only OpenCode's `shell` tool. In an armed session it would refuse every read, edit and MCP call as unreadable.
2. The guard runs inside a plugin that OpenCode loads. If the plugin does not load, nothing checks the calls. Today this is looked at only when the owner hands a session over, not when a session starts under a target that is already handed over.

**Goal:** an OpenCode session handed to Watchman reads, edits and calls MCP tools within the hard limits, and never works for long without the limits check unnoticed.

## Decisions

| # | Decision | Source |
|---|---|---|
| D1 | OpenCode must work across Watchtower, not only in the workbench. | comment #1455 on #2850 |
| D2 | Copilot waits for OpenCode; both go to `main` in one umbrella PR. This work is not part of it (P5). | ask #3070 |
| D3 | The real `opencode` runs only isolated, signed out, with a free model. The captures here go further and use a local stub instead of any real model. | ask #3097 |
| D4 | A session under Watchman may start another agent from its shell: left as it is and described. | ask #3005 |

**Proposed here; approving this spec confirms them:**

| # | Proposal | Why |
|---|---|---|
| P1 | An armed session whose plugin stays silent gets no first prompt, and is **stopped** after the grace with the reason shown. The alternative is a warning while it goes on working. | Without the plugin no limit holds: a push to `main` would go through. A stopped session is restarted with one click. |
| P2 | **Every** forced branch move in an armed session (`git branch -D`, `-f`, `-M`, `checkout -B`) stays the owner's, a throwaway branch of the session's own included: the call is refused, a `guard` item goes to the journal, and the owner sees it in Waiting for you. | This is how the guard works today for Claude Code and Codex: it knows the current branch, never the list of shared ones, and an unknown list fails closed (WATCHMAN-01). OpenCode gets the same. Reading the shared branches in the guard would spare the owner these questions; it changes all agents and needs its own target. |
| P3 | One guard hook that crashes or runs past 5 s lets that call run, as for Claude Code and Codex. If the guard keeps failing (three calls in a row over at least 10 s), an armed OpenCode session is stopped with the reason (§3). | One rule per call for all agents. The stop is new and only for a plugin agent, because nobody else would report it. |
| P4 | OpenCode tools whose input was never captured stay refused in an armed session. The agent is told to use another tool. | Safe by default. Task 1 captured the common ones. |
| P5 | Decided, ask #3113: the umbrella PR goes to `main` before this work, which follows in a PR of its own. OpenCode then ships with "Watchman takes no OpenCode session", as its docs say now. | The gap is refused and described, not silent. The other choice is to hold Copilot and OpenCode until this is done. |
| P6 | Editing OpenCode's settings files becomes the owner's decision in every armed session, Claude Code and Codex included. | Such a file can allow a tool or replace the plugin, as `.claude/settings.json` can. |
| P7 | The code inside `execute` is not read. Every call it makes is checked instead: MCP tools and OpenCode's own by their hooks, `fetch` by OpenCode's permission check. A `GET` to any address passes, as `webfetch` does; any other method is refused. | The capture found no other way out of that code. The checks see the true name and address, also when the code hides them, so nothing has to be guessed from its text. |
| P8 | After an app update, an armed OpenCode launch is refused while an old terminal host is still running. The owner restarts the host, which ends the sessions open in it. | The old host cannot stop a session whose plugin is silent. Launches outside an arming go on, except one that still holds an unsent first prompt. |
| P9 | If OpenCode took the first prompt but the report of it was lost, a restart types the prompt a second time, unless a later prompt was reported. | The other choice loses the task when it was in fact not sent. A repeated task is visible in the session, a lost one is not. |

## 1. Reading every tool call

`opencode.Normalize` turns a call into the names the limits already know. The limits themselves do not learn OpenCode's words, except its settings files (below).

| OpenCode `tool.before` | Read as | Notes |
|---|---|---|
| `shell` | `Bash` | as today |
| `read {path}` | `Read {file_path}` | |
| `write {path, content}` | `Write {file_path, content}` | |
| `edit {path, oldString, newString}` | `Edit {file_path, old_string, new_string}` | |
| `glob`, `grep` `{pattern, path?}` | `Glob`, `Grep` | no `path` = the session's folder |
| `webfetch {url}`, `websearch {query}` | `WebFetch`, `WebSearch` | no hard limit reads them today |
| `question {questions}` | the ask guard's question tool | §2 |
| `subagent {agent, description, prompt}` | `Task` | the child's own calls pass the same guard: one plugin serves every session of the process |
| `skill {id}` | `Skill` | |
| `todowrite {todos}` | `TodoWrite` | off by default in OpenCode |
| `patch {patchText}` | one `Edit` per file it names | see below; GPT models get it in place of `edit` and `write` |
| `<server>_<tool>`, `codemode: true` | `mcp__<server>__<tool>` | see below; OpenCode's own `opencode_*`, `automation_*`, `browser`, `browser_*`, `generate_image`, `generate_video` and `classify` also come this way and are refused |
| `watchtower-workbench_<tool>`, `codemode: false` | `mcp__watchtower-workbench__<tool>` | our own server also works when the owner turned `execute` off. Another server the owner set to `codemode: false` looks like an unknown tool and is refused (P4) |
| `execute {code}` | its own name, passes | see below |
| anything else | unread, refused while armed | P4 |

A relative `path` is resolved against the event's folder, never the hook process's, and a leading `~/` against the user's home, as OpenCode does. A missing, empty or non-string field, a duplicate key, and a path or `workdir` in another place of the `machines` flag (`local:/x`, `gpu:~/x`), leave the call unread.

**`patch`.** One call can add, update, move and delete several files, and their names are only in the text (`*** Add File:`, `*** Update File:`, `*** Move to:`, `*** Delete File:`). The module returns every file, both names of a move included. The guard judges each as an `Edit`, and a deleted file or the old name of a move also as an `rm` of it (`delete_outside`); one refusal refuses the call, and a file that needs a rewrite comes before one that is the owner's, since no pass covers a rewrite. A text with no file, or with a `***` line the reader does not know, leaves the call unread. Codex's `apply_patch` has the same gap today; it stays as it is (a separate target).

**Server and tool name.** OpenCode joins them with `_`, and both may contain `_`. The split is after the first part that names a tracker server (the list the limits already have), else at the first `_`. So `my_linear_save_issue` is a tracker write, as `mcp__my_linear__save_issue` is for Claude Code. Rows that match a tool by its ending (Slack, Jira, mail) do not depend on the split.

**`execute`.** Its code calls MCP tools, and each of them has its own `tool.before`, which is checked. OpenCode's own tools inside the code (`tools.opencode.*`, `tools.automation.*`) fire one too, with the true name even when the code computes it, and are refused there. Only `fetch(…)` fires none.

OpenCode asks its permission check before each `fetch`, with the address, the method and the id of the `execute` call, also under another name (`const f = fetch`). The plugin already listens there, but looks only at calls OpenCode would ask about; this check runs whatever OpenCode's own answer is. For a `webfetch` question that comes from an `execute` call it runs the same guard hook, with the tool name `execute.fetch` and `{url, method}`. Normalize reads a `GET` as `WebFetch`; any other method, or none, leaves the call unread, so it is refused while armed: "use `shell`". A `GET` can carry data in its address too; no limit reads that today, for `webfetch` of any agent (part of P7). The refusal is an error thrown in the plugin. The capture shows that the request is then not sent. A failed hook follows P3 and counts toward a lost guard, like any other guard call.

**The plugin** adds `codemode` to the payload it sends. A plugin of an older build sends none, so its MCP calls are refused while armed. That is the safe side.

**Standing grant.** `matchStandingGrant` learns OpenCode's settings: `opencode.json`, `opencode.jsonc` in any folder, and everything in `.opencode/` and in `opencode` under the user's config folder. A write there is the owner's, as `.claude/settings.json` is. This adds a refusal for Claude Code and Codex sessions that edit those files too. It strengthens WATCHMAN-01 and relaxes nothing (P6).

**Permission question.** `permissionCall` stays as it is: a shell question with one command gets an opinion, everything else is asked of the owner. The guard has already seen the call by then.

## 2. The ask guard knows `question`

OpenCode sends hooks by launch row, as Codex does. The module maps `question` to the tool name the launch-row ask guard accepts (`codexAskGuardTool` becomes a name both modules share). Modes, presence and the reason text are unchanged: strict refuses it and points at `ask_owner`; soft lets it through when the owner is here; off never refuses.

The plugin already runs both hooks in parallel for each call. If either refuses, the call is refused, and the first reason is shown.

## 3. A silent plugin after the start

### The first prompt waits for the plugin

Today the first prompt is an argument of the launch, so OpenCode starts working whether or not the plugin loaded. For a launch covered by an arming the prompt is not an argument. It is stored on the row, in `terminal_sessions.held_prompt`. The session host types it into the terminal once the mark below is set, the way Watchtower sends its own lines: one paste, a pause, one Return. No plugin, no mark, no prompt: the session sits idle until the watch stops it.

The plugin cannot send the prompt itself. Task 1 showed that a new session does not exist until its first prompt, and a session the plugin creates runs without showing on the screen.

**When it types.** The mark alone is too early: OpenCode draws its input box only after the terminal has answered its start-up questions, or about 1 s later without answers. A paste before that is lost without a trace (12 of 12 runs). So the host waits for the mark, the alternate screen (mode 1049) and a visible cursor (mode 25), all from this run. It follows both modes already. With this sign every paste arrived whole.

**What it types.** The text and one space. Without the space, a short prompt that ends in `@word` or is only a `/word` opens a list, and the list takes the Return. OpenCode adds the same space itself to a long paste, so the text in its log may differ from ours at the ends. A prompt that starts with one of OpenCode's commands (`/review …`) runs that command, as it does today from the argument.

**Once per run.** The host types only into an empty prompt with no dialog open, and tries on every tick until it can. It pastes at most once in a run and never presses Return a second time.

**When it is done.** Only OpenCode's own report of the prompt counts. For each prompt of the user the plugin sends the text of OpenCode's `session.inbox.enqueued` event with a state hook. The hook compares the two texts, whitespace aside, and clears `held_prompt` in the same transaction:

- **Same words:** the prompt was sent. An open "not sent" item closes.
- **Other words:** the conversation began with something else, usually the owner's own work, so the first prompt is dropped, and no restart types it into that conversation. It is not lost in silence: the item "The first prompt was not sent" is opened, or stays open, with the whole text in it and the sentence "Other words came first, so Watchtower will not send it." The owner can copy it from there, and closes the item like any other.
- **A held prompt that starts with `/`:** a command's report has the command's own text, so the words cannot be compared. The host notes on the row that it pasted the command (`held_typed` in `agent_turns`, reset by each new run). With the note, the first report clears the prompt and closes an open item. Without it the words were the owner's: the prompt is cleared and the item is opened, or stays open. If the note could not be written, the Return still goes out, and a sent command may be told as not sent.

A `working` state clears nothing: the plugin also writes it when it loses OpenCode's events.

**When it is not.** The owner sees "The first prompt was not sent" in Waiting for you when the prompt is still on the row 10 s after the Return, at once when the Return was left out because the owner typed in the pause, or 60 s after the run's start (The watch, below) when it could not be typed, with or without the mark. The session is not stopped, because its guard works, or it is not under Watchman.

**Two code paths build a launch:** Go (`internal/harness/opencode/session.go`, for `workbench session start` and Watchman) and the Desktop (`DataSessionAgent.swift`, for a session the owner starts there). Both take the binary and flags from `workbench launch-args`. That command reads the coverage and answers `hold_prompt: true`, so the rule is in one place. Each caller then stores the prompt and leaves it out of the arguments. If the prompt cannot be stored, the launch is refused with the error.

**A restart** of a session that was stopped before its first prompt still has the prompt on the row, so the host types it in the new run and the work starts. **Writers of `held_prompt`:** the launch sets it, only while the row still has the run start that the launch saw before it asked the host whether the session runs (another run began since: refused as already running, nothing stored), and takes it back when the host refuses the launch because the session already runs; the hook that reports the first user prompt clears it; the host clears it only when it typed the prompt without a mark into a session that is not covered (below), and only while the row holds the text it pasted; Start fresh clears it, or replaces it with the new prompt. If the hook and the host both clear it, the second finds nothing and does nothing. A row has one live run, and Start fresh needs it to be over. A late hook of the last run is older than the new run's start and clears nothing. If the report was lost, a restart types the prompt a second time (P9).

**A session that is no longer covered** may still hold its prompt: it was taken back before the stop, or restarted after it was taken back. Then the plugin is not needed for the prompt, as in any launch outside an arming. If the mark comes, all of the above applies. If there is no mark 20 s after the run's start, the host types the prompt without it, once both screen modes are there. It reads the coverage and the mark again right before the paste; a session that is covered again waits for the mark, or is stopped by the watch. A silent plugin reports no prompt, so here the host itself clears `held_prompt` after the Return, only if the row is still this run's, has no mark, is not covered and holds the pasted text. If a refused second launch has its text there just then, nothing is cleared, and the host tries again on every tick until the pasted text is back. If the owner typed in the pause, the host leaves the Return out, clears the prompt too, and opens the item "The first prompt was not sent" with the text in it. If the host dies between the Return and the clearing, a restart types the prompt a second time (P9).

Launches outside an arming with no held prompt on the row keep the argument: there the owner should get their prompt even if the plugin fails. A launch of a row that holds a prompt needs a host with `plugin_watch` even outside an arming, because an older host would never type it; without one it is refused, as in P8.

**After the owner's own Return** nothing is pasted for 10 s: the report of what they sent may still be on its way, and it drops the held prompt. A line that Watchtower itself submits counts the same, except the held prompt. The host counts these Returns and compares the count once more right before the paste, under the lock. If no report comes in that time, the prompt is typed after all, or it is parked as "not sent" at 60 s; it never ends in silence.

**Lost events.** While the row says that the plugin lost OpenCode's events, the host does not paste, and the row is read again after the pause: lost by then, or not readable, and the Return is left out (PROJ-12's rule for every path). The prompt then ends as "not sent".

**A launch that is refused** and the owner's lines that its first message carries (`watchman_lines`): the lines belong to the text. Text left on the row (an older host, a launch error): the next launch sends both, so the lines are ended; when the row no longer holds this text by then, the lines wait again (one transaction). A launch that passed ends them the same way, but no prompt on the row then counts as sent. Session already running: the launch takes its text back in one transaction, only while the row still holds it, and the row gets back what it held before, the running session's own prompt; the lines then wait for the next session. An open "not sent" item for the text it takes back closes in the same transaction; if the running session had its own prompt, the item gets that text instead and stays open. If the text is no longer on the row, the running session had it, and the lines are ended. Prompt never stored: the lines wait. A row that is deleted while it holds an unsent prompt, or whose prompt is replaced by a new launch, gives the lines in that text back in the same transaction: they are found by `watchman_lines.session_id` and by their words in the prompt, and wait for the target's next session. The Go deletes do this, and so do the Desktop's own deletes and Start fresh (`TerminalSessionQueries` through `HeldPromptQueries`). Start fresh leaves an open "not sent" item open: it holds the owner's copy of the text. Its undo puts the prompt back, unless another one is there by then, and ends the lines in it again, so no line both waits and is sent with the prompt. The order is: take the lines, store the prompt, ask the host, end the lines. A launcher that dies in between leaves lines that read as taken, and after `WatchmanOpeningLostAfter` the next session gets them again ("If you have not seen this yet"): said twice, never lost.

**A Start fresh is settled once.** It replaces the row's conversation, clears the held prompt and gives the owner's lines back before its launch is known to work, so its undo waits in the app's memory until one of two things is known. "Its run started": the run marked itself (`run-started`), or, for an agent without a run mark, the host has it. The new conversation stays. "Nothing started": the undo puts the row back, unless a launch that is newer took it (`launch_gen`, compared in the undo's own transaction). Until then the row belongs to that Start fresh. Every other start, reopen or Start fresh from the app is refused or ignored before its first write. A second Start fresh stops the first one's run and waits until the first is settled, so it always replaces the row's real contents. When the launch went out and the connection dropped before the answer, the run may live: the undo waits for the host's list (Reconnect asks for it too).

**A Start fresh can be cancelled until its Launch is sent.** Cancelled is a state of the Start fresh itself, from the press on. A close, a delete and a quit set it at once, whatever step the press waits at: the stop of the old runs, the wait for an earlier Start fresh, the write, the look at the host, `launch-args`, the pane's connection. After every wait the press looks at it before it writes or sends, and the write looks again inside its transaction. Cancelled before the write, the row is not touched; after it, the undo puts the row back; Launch is not sent in either case. A stop of the old runs that was already asked for still finishes. The quit waits at most 2 s for the undo. The same holds for any launch: a pane that is closed before its Launch went out sends none, and a first prompt stored on the row stays there for the next start.

**After Launch was sent nobody knows whether a run lives,** so a close undoes nothing. If the host does not answer and the connection stays open, or the run does not end when it is stopped, the row is free again 10 s after the close: it keeps the new conversation, without an undo. Until then a reopen says that the last Start fresh still ends. After that the host's own refusal (`row_running`) and the run mark protect a run that lives after all, and a late answer to a closed pane's Launch hangs that run up.

**When the look at the host fails,** the Desktop differs from Go. Both refuse the launch, because a run may live there. Go stores nothing: its caller still has the text and gets the error. The Desktop's caller does not, the new-session sheet is closed by then. So for a session that Watchman covers, on a row that no run ever began on (its run mark is empty), the Desktop stores the prompt first and then refuses; the next start sends it. The prompt of a session that Watchman does not cover is not kept: it goes as an argument and is never stored, so the owner gives it again. With a mark, or one that cannot be read, it stores nothing, as Go. A run that begins between the look and the store is still refused by the store's comparison of the mark, and keeps its own prompt.

**How long the Desktop waits.** A launch of a `HookPlugin` agent needs the host's answer (its features and its list), so it waits up to 10 s (`SessionHostClient.launchAnswerTimeout`) on a connection of its own. The stop of old runs has the same patience only when a launch waits for it: Start fresh and its retry. An ordinary close, delete and quit, and all other requests, keep their 2 s, and launches of other agents do not wait behind it. A start by an automation or the phone counts as a success only once Launch went out. It waits for that at most 12 s; then the launch is given up, never sent later, and the caller gets the same "failed" as for a run that did not come up.

**A second launch of a live row** has one window left. Another run of the row started before the store, but its `run-started` has not marked the row yet, so the store passes. The host then refuses the launch and the text is taken back. If the launcher dies between the two, its text stays on the row of the live run: that run types it, or reports it as not sent, and the prompt that was there before is overwritten.

**Watchtower's own lines** (answers to asks, Watchman's reminders) wait behind the first prompt. They wait until `held_prompt` is cleared, or until the host has pasted it and parked "not sent", at most 10 s after the Return, whatever the database answers, except in a session that has to stop (below). From then on they are typed as in any session: only into an empty prompt, so never into our text if it is still there. The report of such a line counts as other words and drops the held prompt; by then either the prompt was sent and only its report was lost, or the owner deleted it. While the prompt is not pasted yet, the lines wait too, and the prompt goes first. That wait ends: a covered session without the mark is stopped, one that is not covered gets its prompt after 20 s, and otherwise only the terminal itself is not ready, so a line could not be typed either.

**No line goes into a session that nobody checked.** A line is work for the agent, so until the Return of the first prompt the lines follow the last look at the row that worked:

- No look yet, or the last one said "covered and not marked", or the session has to stop and the stop failed: the lines wait, with a held prompt or without one, however long the database does not answer. The session may be covered and silent. This also holds for a session that is not covered when the database never opens: nobody knows it then.
- The last look said "marked" or "not covered", and every look since failed: the lines go in 60 s after that look. The session was safe then, and a broken database must not keep them for ever. Accepted limit: a session that became covered, or lost its guard, since that look.

OpenCode logs a typed first prompt in the same shape as one from the argument (captured), so the feed and the statistics read it as a launch prompt, as today.

### The mark

The plugin's sign of life moves from `agent_cwd_at` to its own column, `terminal_sessions.hook_plugin_at` (migration 00266, `TEXT`, null = not heard in this run; the same migration adds `held_prompt`). `agent_cwd_at` goes back to one meaning: when the working folder was last heard.

| Writer of `hook_plugin_at` | When | Value |
|---|---|---|
| `StartHookPluginRun` | the run marks itself, before OpenCode starts | null |
| `RecordHookPluginHeartbeat` | the plugin's `hello` or any later state or stop hook of the row's own conversation, only if the hook says `tool_guard: true`, the run's own host watches it (below), the mark is null and the hook is not older than the run's start | the hook's time |
| `ClearTerminalAgentState` | a session start of a run whose folder has no state hooks | null |
| the Desktop's Start fresh (`TerminalSessionQueries.conversationResetColumns`) | a new conversation on the row | null |
| the undo of a Start fresh that launched nothing (`TerminalSessionQueries.restoreConversation`) | the replaced conversation comes back, and its run may still be alive; only while no launch came since | the value Start fresh cleared |
| the host's watch | each tick while this run's `guard-lost` file is there | null |

`tool_guard` says that OpenCode took the plugin's hook before a tool and its permission check, which alone sees a `fetch(…)`. A plugin that loaded without one of them is alive but checks nothing, so it sets no mark, as today, and the watch treats it as silent.

**Only a watched run is marked.** A host that watches a run's plugin puts `WATCHTOWER_RUN_WATCHED` into the run's environment, with the run's own token as its value; the plugin's hooks inherit it, and the hook asks for the mark only when the two are equal (`sessionhost.RunWatched`). A host of an older build does not set it, and one that passes on the variable of an outer run gave this run another token. So a session such a host runs is never marked, whatever its plugin says: its states are recorded, nobody stops it, and every arming refuses it (hand-over, the hand-over of its target, the undo of a take-back). A run dies with its host, so there is no run whose host changes: the owner restarts it under the new host.

Nobody else writes it. The writers of `agent_cwd_at` (`markAgentRunOn`, `SetTerminalAgentCwd`, state writes, clear) no longer touch the mark.

**Races.** A late hook of the last run is older than the new run's start and does not land. A second launch of a live row is refused by the session host before the run marks itself, so it clears nothing. Two hooks at once: the first wins, both mean "alive". A state hook can set the mark again while `guard-lost` is there; the host clears it on its next tick, and a hand-over that falls between the two is caught by the watch, which then sees a covered session with the file.

No backfill: OpenCode sessions have not shipped yet. A session of a development build must be restarted before it is handed over; the existing refusal says so.

### The watch

The session host already runs a watch per Codex session. It gets a second, small one for every session of a `HookPlugin` agent. The host lives as long as the run; the daemon may not.

- Every 2 s it reads the row: the mark, and whether the session is covered by an arming (its own or its target's). The query is the one that decides arming everywhere, `armedSessionsFrom`.
- Mark present: from now on the watch looks for a lost guard (below).
- A first prompt that could not be typed within 60 s of the run's start is parked as "not sent" (above), whether the mark is there or not.
- **The clocks count from the run's start:** from the first tick that sees the start this run wrote on its row (`run-started`, right before the agent). The host reads the row's start before it starts the process, so any other start is this run's; it does not compare clocks, which can be set back. It keeps that start: the mark, the lost guard and the stop count only while the row still has it. A start that was cleared or replaced is not this run's, so a covered session is stopped after the grace as a silent one. Only when the read before the launch failed does the host compare the start with its own launch time. Accepted limit: two runs of one row with the same start to the millisecond look like one. Before it a setup command (`npm install` in a new worktree) or a slow login profile runs in the terminal, for as long as it needs. No agent runs then (`run-started` or exit 119), so nothing goes unchecked, and the host does not stop, type or park anything. There is no other limit on that time: the terminal shows what runs. The clocks count running time, so a Mac asleep adds nothing.
- No mark, 20 s since the run's start, and covered: the host stops this launch through the same path as the owner's Stop. Then it writes the reason.
- No mark, not covered: after the same 20 s the host types a held first prompt without the mark (above). The watch goes on, because the session can become covered later (a hand-over, a new target for the session, a target moved under a handed-over one).
- The run ends: the watch ends.

The 20 s is measured: in Task 1 the slowest `hello` came 2.89 s after the launch (so no more than that after the run's start), on an overloaded machine. Three times that is 8.7 s, so 20 s stays. A stub stood in for Watchtower's program there. The real one also opens the database, so its mark comes later; Task 8 measures it, and the grace grows if three times that is more than 20 s.

**A guard lost later.** The plugin answers at the start, and then the hook program is gone or keeps failing: every call would pass, and the plugin cannot report it through a hook. So the plugin counts `watchman-guard` calls that gave no answer (not started, timed out, bad exit). After three in a row over at least 10 s it writes a file `guard-lost` beside `plugin.log`; the next good answer removes it. The host looks for the file every 2 s for as long as the run lives. File present and the session covered: stop, with the reason. Not covered: nothing is stopped, but the host clears the mark, so a hand-over (of the session or of its target) refuses it as silent. The hand-over reads only the database, never the file. The plugin is the only writer of the file, and the host, its only reader, ignores one that was there before its launch and was not written since (same time of change), so a file of an earlier run refuses nobody. When the guard answers again, the file goes away and the next state hook sets the mark. The 10 s let an app update replace the program without stopping anyone.

**What the owner sees.** One journal item of kind `guard` with the limit `unreadable`: "Stopped: OpenCode did not load Watchtower's plugin, so nothing checked its calls. Restart the session." For a guard lost later: "Stopped: Watchtower's check stopped answering, so nothing checked the last calls." And the session's watch issue `missing`, whose help text on the Mac and the phone says the same for an agent with a plugin (shown as the code `silent`, decided by the registry's `hook_plugin`; never stored). Accepted limit: that text shows only on a working row, so once the run has ended the journal item is what the owner sees. The item goes to Waiting for you, like any other park. Watchman does not restart the session itself: the same plugin would most likely fail again. The drive (the step that starts the next open task) starts none on that target either (`db.WatchmanDriveHeld`), until a session under it was started since and ran (reported, for an agent with a plugin; a launch that failed is no run), or the owner marked the item done, judged it, or took the target back and handed it over again (which is refused while a session under it is open and silent, as the stopped one is after a plugin that never answered: it is finished, deleted or restarted first). It holds the start of the next task only: the target is still finished once nothing is open, by a session on its umbrella branch too, and fix sessions, handover starts and stall restarts do not ask it. The drive asks before the start and the claim of the start asks again in its transaction (`TestDrive_SilentPluginStopIsNotRestarted`, `TestDrive_PluginStopBeforeTheClaim`, `TestWatchmanDriveHeld`).

**A host of an older build** outlives an app update. It says in its hello which features it has. A Watchman start, or a launch under an arming, of a `HookPlugin` agent is refused when the host lacks `plugin_watch`: "Restart Watchtower's terminal host, then start the session." The owner's launch outside an arming goes on, unless the row holds a prompt; that session carries no mark, so handing it over later is refused, and the refusal says that after an update the terminal host is restarted first. This is P8.

**Accepted limits.**

- A session that has run under a host of an older build since before an update, and is then moved under a target already handed over (a new target for the session, or its target moved): Watchman takes it; its calls are checked only if its plugin loaded, and that host stops it neither when the plugin is silent nor when the check is lost. Only the arming is gated: leaving such a session out of the coverage would leave its calls unchecked also when its plugin works. It ends with that host, once all its sessions are closed.

- The host stops the program first and records the stop after it. A drive tick exactly between the two sees neither a live session nor the item, and may start one covered session; the watch covers that one too.
- With every task done, a session that brings the umbrella to an approved head is started although a stop is open. If the plugin fails there again, that session is stopped and another one follows on a later tick, up to the day's cap of automatic starts.
- A session that released the drive's hold and is then deleted no longer counts: the hold is back until the owner marks the item done.
- Between the run's start and the stop (20 s and up to two ticks, longer while the database cannot be read) no prompt of ours runs. Only what the owner types there themself runs unchecked.
- A session that becomes covered while its plugin is silent may run for one more tick, or until the grace ends if that is later.
- With a clock set back and no read of the row before the launch, this run's start looks older than the launch: a silent covered session is not stopped, and no prompt or line goes in.
- With the clock set back between the run's start and the plugin's first report, that report looks older than the run and sets no mark. The next report sets it; a covered session whose clock has not caught up after 20 s is stopped as silent.
- Another run of the same row that starts and ends while the host prepares a launch can be taken for that launch's run. A covered session is then stopped as silent; a restart works.
- A `/command` that was pasted, but whose Return was left out, counts as typed: the owner's next words close its "not sent" item, because the host cannot see whether they sent it or deleted it.
- A prompt that was sent, whose report was lost, on a row that is then deleted or gets another prompt: the owner's lines in it are said a second time.
- The undo of a Start fresh can bring back a prompt with an owner's line that another session took meanwhile: that line is said twice, never lost.
- The undo of a Start fresh lives in the app's memory. It is lost when the app dies before the Start fresh is settled, when the app quits after the launch went out and before the host's answer (its run may live), or when the quit's 2 s are over first. The row then keeps the new conversation, and the unsent prompt is gone.
- A Start fresh closed after its Launch went out, on a host that never answers, is let go without an undo 10 s later: if nothing ran, the row keeps the empty new conversation and its unsent prompt is gone. A refusal of that launch that comes later touches no other run of the row (`testALateRefusalOfAReleasedStartFreshLeavesTheNextRunAlone`).
- Another window of the app takes over a run that has not marked itself, and that run then ends unmarked: the first window lost the run from sight and cannot tell that nothing started, so nothing is undone.
- A Go reopen that took the row and then failed to launch still counts as the newer launch: the undo leaves the row to it.
- The host stops a run before it writes the reason. An automation that reads the session in between gets `stopped`, not `silent`.
- When the guard is lost later, at least three calls, and those of about 12 s, run unchecked before the stop.

## 4. Handing over a target re-checks its sessions in the write

`watchman arm --target` checks the target's sessions before its write transaction. A session that starts in between is missed. `watchmanStillArmable` gets the same check for `target` rows, inside the transaction, over the sessions the new arming would cover. A silent one refuses the whole arm and names the session; nothing is written. `--all-running` arms only session rows and still skips a silent session.

**Races.** Transactions start `BEGIN IMMEDIATE`, so one is first:

| First | Second | Result |
|---|---|---|
| a run marks itself (mark cleared) | the arm | refused, the session is silent |
| the arm | a run marks itself | the watch sees "covered, no mark" and stops it if the plugin stays silent |
| the arm | the session is moved under the target | the same watch; under a host of an older build there is none (accepted limits) |
| the heartbeat | the arm | armed |

## 5. The Desktop's default

`AgentRow.unguarded` reads a missing field as `false`, so an older CLI's answer would show the hand-over button for an agent nothing guards. It becomes `true`, as the iPhone's Kit already has it. The CLI always sends the field, so nothing changes with a current one. The value is not taken from the bundled row either, or a known agent would still show the button. Accepted limit: with an answer that lacks the field, a session already handed over also shows as not held, without **Take back**. No released CLI gives such an answer.

## 6. Lifting `Unguarded`

Last, after 1 to 5 are merged into the task branch: `Unguarded` leaves `opencode.Caps()`. The hand-over button, Watchman's starts, arming queries and the twin then treat OpenCode as Claude Code and Codex. The field stays in the registry for the next harness.

The iPhone app needs no code change. It reads the capability from its bundled registry (`agent_capabilities.json`), so a phone offers the hand-over after its own update. A new phone with an old Mac shows the button and the Mac refuses: nothing is armed.

**A start with Watchman from the phone** (`watchman_start`, #3675) hands the session over right after its launch, before the plugin can report. The tower first waits for the report, 30 s at most from the run's own mark, so a login profile or a worktree's setup command does not count (`TestWatchmanStart_WaitsForThePlugin`); a run that never marks itself is waited for 30 minutes. A plugin still silent: nothing is armed and the phone says so (`TestWatchmanStart_SilentPluginArmsNothing`). The run ended, the session was deleted or taken back meanwhile: the wait ends at once and nothing is armed (`TestWatchmanStart_PluginWaitEndsEarly`). An old session host refuses the start, and the phone shows what to do. A tower that stops during the wait answers `outcome_unknown` with the session, as for any `watchman_start`. Accepted limit: until the hand-over the session is an ordinary one, as with every agent, so its first prompt is not held and its first calls are not checked; one whose target is already with Watchman is covered from its launch and is held as in §3.

## Failure modes

| Path | Failure | Behaviour | Test |
|---|---|---|---|
| Normalize | unknown tool, bad or duplicate field, no folder for a relative path | unread: refused and journalled while armed, runs when not armed | `TestOpenCodeNormalizeTools`, `TestWatchmanGuard_OpenCodeUnread` |
| Normalize | plugin of an older build, no `codemode` | MCP calls refused while armed, except our own server's | `TestOpenCodeNormalizeTools/old_plugin` |
| Guard hook | crash, over 5 s, garbage, once | the call runs, one line in `plugin.log` (P3) | existing cases in `plugin_test.ts` |
| `fetch` in `execute` | the guard refuses it | the request is not sent; the code gets an error and may go on | `plugin_test.ts`, `TestOpenCodeExecuteFetch` |
| `fetch` in `execute` | the hook crashes or runs past 5 s | the request goes out (P3), counted toward a lost guard | `plugin_test.ts` |
| Guard hook | stops working in the middle of a session (program gone, every call times out) | three failures in a row over 10 s: `guard-lost`, an armed session is stopped with the reason | `plugin_test.ts` (count, reset, 10 s), `TestPluginWatch_GuardLost` |
| Guard hook | `guard-lost` cannot be written (disk full) | the calls run and only `plugin.log` may say so (accepted limit) | `plugin_test.ts` |
| Guard hook | a `guard-lost` file of an earlier run | ignored by the host; a hand-over goes through | `TestPluginWatch_GuardLostOldFile` |
| Hand-over | the guard is lost in a session not armed yet | refused as silent, the mark is null; accepted again when the guard answers | `TestPluginWatch_GuardLostClearsMark` |
| First prompt | plugin did not load, or loaded without the tool hook | never sent; the watch stops the session | `TestLaunch_CoveredPromptWaits`, `plugin_test.ts` |
| First prompt | the terminal does not take it (the input box is not drawn, the owner is typing, a dialog is open, paste mode is off) | tried on every tick; after 60 s the host parks "The first prompt was not sent", without a stop, and goes on trying | `TestPluginWatch_PromptNotSent` |
| First prompt | pasted, but the owner typed before the Return | not pasted again; parked at once, the text waits in the prompt | `TestPluginWatch_PromptLeftTyped` |
| First prompt | pasted and Return pressed, but no turn begins (a list took the Return, or a command such as `/cd` that starts none) | after 10 s the host parks "The first prompt was not sent"; no second paste or Return | `TestPluginWatch_PromptNoTurn` |
| First prompt | the mark is set before the input box is drawn | the host waits for both screen modes | `TestPluginWatch_PromptWaitsForScreen` |
| First prompt | OpenCode closes before it is sent | the session ends without it, as any launch that dies at the start; the prompt stays on the row and the restart sends it | `TestLaunch_HeldPromptAfterRestart` |
| First prompt | sent, but the report of it is lost (hook failed, OpenCode's events lost) | not typed again in this run; the owner sees "not sent" although it was; Watchtower's lines are typed again 10 s after the Return, and the next reported prompt clears the row; a restart before that types it a second time (P9) | `TestLaunch_HeldPromptAfterRestart`, `TestDeliver_WaitsForHeldPrompt`, `TestHeldPrompt_WorkingStateIsNoReport` |
| First prompt | the owner sends other words instead of ours | cleared, never typed later, by a restart either; the item keeps the text | `TestHeldPrompt_OtherWordsDropIt` |
| First prompt | it starts with `/` and the owner sends other words first | cleared; never pasted by the host: the item is opened or stays open; pasted: an open item closes | `TestHeldPrompt_Command`, `TestPluginWatch_Command` |
| `patch` | one of its files is refused, or one of the two names of a move | the whole call is refused, no file changes | `TestWatchmanGuard_OpenCodePatchOneRefused` |
| First prompt | the plugin is silent and the session was taken back before the stop, or restarted after that | typed without the mark 20 s after the run's start, then cleared by the host; Watchtower's lines follow it | `TestPluginWatch_PromptAfterTakenBack` |
| First prompt | the same, and the session is covered again before the paste | not typed; the watch stops the session | `TestPluginWatch_PromptAfterTakenBack` |
| First prompt | the same, and the host dies between the Return and the clearing | a restart types it a second time (P9) | `TestPluginWatch_PromptAfterTakenBack` |
| First prompt | a setup command or a login profile runs longer than 20 s or 60 s | nothing is stopped, typed or parked until the run marks its start; both clocks count from there | `TestPluginWatch_SlowSetup` |
| First prompt | the plugin lost OpenCode's events, or the agent reports a permission dialog, before the paste or in the pause; or the row cannot be read then | no paste, or no Return; "not sent" at 60 s, or at once | `TestPluginWatch_LostEvents` |
| First prompt | the owner sends their own words, or Watchtower a line, and the report is late | nothing is pasted for 10 s; the report drops the prompt, without one it is typed | `TestPluginWatch_OwnerSentFirst` |
| First prompt | the launch is refused, and the owner's lines are in it | the lines go with the text: ended while it stays on the row, waiting when it was taken back or never stored | `TestLaunch_HeldPromptAndOwnerLines`, `TestTakeBackHeldPrompt` |
| First prompt | the row is deleted, or its unsent prompt replaced, with the owner's lines in it | the lines wait again, in the same transaction, in Go and in the Desktop | `TestHeldPrompt_GivesBackOwnerLines`, `TestHeldPrompt_SharedCases`, Swift `HeldPromptQueriesTests` |
| First prompt | another run of the row starts between the launcher's look and the store | refused as already running, nothing stored | `TestHoldPrompt_OtherRun`, `TestLaunch_HeldPromptAndOwnerLines` |
| First prompt | a refused second launch has its text on the row while the host clears the one it pasted | nothing cleared; tried on every tick until the pasted text is back | `TestPluginWatch_OtherTextMeanwhile` |
| First prompt | the launcher dies between storing the prompt and ending the lines | the prompt stays; the lines are said once more later | `TestLaunch_DiesWithOwnerLinesStored` |
| First prompt | the database cannot be read or written after the Return | Watchtower's lines wait 10 s after the Return at most, then go in | `TestDeliver_WaitsForHeldPrompt` |
| Watchtower's lines | the row was never read, or the last good look said "covered and not marked" | they wait, however long: the session may be silent under an arming | `TestDeliver_WaitsForHeldPrompt` |
| Watchtower's lines | the last good look said "marked" or "not covered", then every look fails | they go in 60 s after that look | `TestDeliver_WaitsForHeldPrompt` |
| Watchtower's lines | the session has to stop, the stop fails and so does the database | they wait, after a first prompt too | `TestPluginWatch_StopFailsLinesWait` |
| Watch | a close marks the row for deletion and takes that back, because a new run began | the lines wait meanwhile, then the run is watched as before | `TestPluginWatch_DeletionTakenBack` |
| Watch | the clock is set back | nothing changes: the run's start is told by being another one than before the launch | `TestPluginWatch_ClockBack` |
| Watch | the row could not be read before the launch | the start is compared with the launch time | `TestPluginWatch_NoBaseline` |
| Watch | the run's start is cleared or replaced | the mark does not count; a covered session is stopped after the grace | `TestPluginWatch_StartNotItsOwn` |
| First prompt | the row holds a prompt and the host is an older build | the launch is refused with the reason, outside an arming too | `TestStart_HostWithoutPluginWatch` |
| First prompt | the prompt cannot be stored | the launch is refused with the error, on both paths | `TestLaunch_CoveredPromptWaits`, Swift `SessionAgentTests`, `SessionHostHeldPromptTests` |
| First prompt | another run marked itself before the Desktop's launch looked | the Desktop reads the mark, then the host's list: the live run is attached, nothing is stored | Swift `SessionHostHeldPromptTests` |
| First prompt | the Desktop's look at the host fails (host gone, no answer in 10 s, its list fails) | the launch is refused; a covered session's row without a run mark keeps the prompt for the next start, on any other nothing is stored | Swift `testALookThatFails…`, `testARunThatBeginsAfterALookThatFailedKeepsItsPrompt`, `testAHostThatNeverAnswersRefusesTheLaunch` |
| First prompt | Start fresh replaced the conversation, and its launch started nothing (older host, no host, launch error from the host, pane closed, app quit, the run ended without marking itself) | the row gets its conversation, prompt, marks and lines back, unless a newer launch owns it | Swift `SessionHostHeldPromptTests` |
| First prompt | another start, reopen or Start fresh of the row while a Start fresh is not settled | refused or ignored before it writes | Swift `testStartPressedWhileStartFreshWaitsWritesNothing`, `testASecondStartFreshWhileTheFirstWaitsDoesNothing`, `testAStartFreshOverTheLastOnesRunWaitsUntilItIsSettled` |
| First prompt | Start fresh's launch went out and its answer was lost | nothing is undone until the host says that it has no such run | Swift `testAStartFreshWithoutAnAnswerWaitsForTheHost` |
| First prompt | close, delete or quit at any step of a Start fresh before its Launch is sent | nothing is launched, the row is as before the press | Swift `testAStartFreshIsCancelledInEveryPhaseBeforeItsLaunch`, `testAPressThatWaitsForTheLastOneIsCancelledToo` |
| First prompt | close, delete or quit after a Start fresh's Launch, no answer | no undo; the row is free after 10 s, a late run is hung up | Swift `testAStartFreshClosedAfterItsLaunchKeepsTheRow`, `testAClosedStartFreshTheHostNeverAnswersFreesTheRow`, `testAClosedStartFreshWhoseRunDoesNotEndFreesTheRow` |
| First prompt | an ordinary launch is closed before its Launch is sent | nothing is sent, a stored prompt waits for the next start | Swift `testAnOrdinaryLaunchClosedBeforeItIsSentKeepsItsPrompt` |
| First prompt | a background start's Launch does not go out in 12 s | the start is reported as failed and does not come later | Swift `testABackgroundStartIsNoSuccessBeforeItsLaunchIsSent` |
| First prompt | the session is covered between building the launch and the start | the prompt was an argument; the watch still stops a silent one (accepted limit) | `TestPluginWatch_StopsSilentArmed` |
| Guard hook | database closed or busy over 500 ms | the arm sidecar decides, now for OpenCode too | `TestWatchmanGuard_SidecarArmsOpenCode` (replaces the re-pinned one below) |
| Ask guard | database does not open | the question opens, as for Codex: a hook that cannot read never refuses (PROJ-13). In an armed session it then waits for the owner | `TestOpenCodeAskGuard` |
| Migration 00266 | fails part-way | two `ADD COLUMN` in one transaction: goose rolls both back, the app says the update failed | schema and migration tests |
| Mark | the plugin loaded, OpenCode refused its tool hook (`tool_guard` false) | no mark: refused at hand-over, stopped when covered | `TestHookPluginMark_NeedsToolGuard` |
| Mark | hello lost, a later hook gets through | the later hook sets it | `TestHookPluginHeartbeat_AnyHook` |
| Mark | hello lost and no hook before the grace ends | an armed session is stopped although the plugin works; the owner restarts it | `TestPluginWatch_StopsSilentArmed` |
| Watch | host dies | its sessions die with it, nothing runs unchecked | existing host tests |
| Watch | host dies after the stop, before the reason is written | the session shows as stopped without the reason | `TestPluginWatch_StopBeforeReason` (the order is stop, then write) |
| Watch | database missing, locked or busy | retried every tick, logged once; no stop on a guess; the window grows (accepted limit) | `TestPluginWatch_DatabaseBusy` |
| Watch | the stop fails | tried again on the next tick; the reason is written once | `TestPluginWatch_StopRetries` |
| Watch | the session is relaunched while the watch decides | the stop names the launch number, so the new run is not touched | `TestPluginWatch_OtherLaunch` |
| Watch | taken back while the watch decides | coverage is read again right before the stop; after that the owner restarts it | `TestPluginWatch_TakenBack` |
| Watch | the Mac sleeps during the grace | the grace counts the host's running time, so waking up does not end it at once | `TestPluginWatch_Sleep` |
| Host | older build without the watch | an armed launch is refused with the reason | `TestStart_HostWithoutPluginWatch` |
| Host | older build runs an unarmed session whose plugin reports | no mark: the session goes on, hand-over, target and undo are refused; the same session restarted under a new host is taken | `TestWatchmanRefusesARunItsHostDoesNotWatch`, `TestLaunchTellsAWatchedRun`, `TestRunWatched` |
| Drive | a stop is recorded between the look and the claim | the claim sees it, nothing starts, nothing counts against the day's cap | `TestDrive_PluginStopBeforeTheClaim`, `TestClaimWatchmanStart_DriveHeld` |
| Drive | the next session's launch fails after a stop | the hold stays | `TestWatchmanDriveHeld_AnotherAgent` |
| Drive | nothing is open and the stop's item still is | the target is finished | `TestDrive_SilentPluginStopIsNotRestarted` |
| Arm | process dies before the commit | nothing written | existing arm tests |
| Arm | a session of the target restarted meanwhile | refused inside the transaction | `TestWatchmanArmTarget_SessionRestartedMeanwhile` |

## Guard and pinned tests touched

Contract guards:

| Test | Fails? | Change |
|---|---|---|
| `TestWATCHMAN01_HardLimitsDeniedWhileArmed`, case `opencode` | no | extended with file, MCP and mail rows; no row removed |
| `TestWATCHMAN04_NothingActsOnUnarmedSession` | no | none; a row for the watch: an unarmed silent session is not stopped |
| `TestWATCHMAN05_GuardInstalledOnlyByIntegrate` | no | none |
| HARNESS-03 baseline | no | ceilings do not go up |

Tests that pin today's "not yet" and turn over with §6. None carries a contract id:

`cmd/workbench_opencode_hooks_test.go` (`TestWatchmanGuard_SidecarArmsNoUnguardedKind` moves to a made-up unguarded kind, two more cases), `cmd/workbench_session_test.go`, `cmd/watchman_arming_test.go`, `cmd/orchestrator_tools_test.go`, `cmd/sync_watchman_test.go`, `internal/agentkind/kind_test.go`, `internal/watchmangoal/handover_test.go`, `internal/sessionstart/prepare_test.go`, `internal/db/watchman_arming_test.go`, `internal/watchmanact/starts_test.go`, `internal/watchmanact/stall_restart_test.go`. Swift tests that take a real unguarded agent from the registry, where OpenCode is the only one:

- `Tests/WorkbenchesViewModelShellTests.swift` `testOnlyASessionOfAKindWatchmanTakesIsOffered`
- `Tests/Core/WatchmanArmingQueriesTests.swift` `testUnguardedAgentsSessionIsNeverHeld`
- `Tests/Core/WatchmanJournalQueriesTests+Learning.swift` `testAnUnguardedAgentsQuestionDoesNotWaitForLearning`

They would go red with "no unguarded agent left: drop this test". They are not dropped. Each sets `caps.unguarded` on one agent in a copy of the registry, as `testWaitingForLearningFollowsAReplacedRegistry` does now, and keeps every assertion. `AgentFixtures.generated.swift` is generated again.

The refusal of an unguarded agent therefore stays tested, in Go with a made-up kind and in Swift with a changed registry, for the next harness.

Inventory: WATCHMAN-01 gets OpenCode's settings files and the stop of a silent session; WATCHMAN-04 gets the new actor (the host acts only on a covered session). Both only add. The changelog says "no guard relaxed".

## Promises, tasks, tests

| # | Task | Depends on | Promise | Test |
|---|---|---|---|---|
| 1 | Live capture with the stub provider: `glob`, `grep`, `skill`, the todo and patch tools a GPT model gets, `fetch` and `tools.opencode.*` inside `execute`, time from launch to `hello`; second part: a first prompt typed by the host | none | every mapped tool has a captured payload | captures in `testdata/l1live/`, read by `TestOpenCodeNormalizeTools` |
| 2 | Normalize, `codemode` in the plugin, name split, `patch` files judged one by one, OpenCode's own tools inside `execute`, the guard on `fetch`, settings files, `git branch -D` pin | 1 | an armed session reads, edits and calls MCP within the limits | `TestOpenCodeNormalizeTools`, `TestOpenCodeMCPName`, `TestOpenCodeExecuteFetch`, `TestWatchmanGuard_OpenCodePatchOneRefused` (one file of three, each name of a move), `TestStandingGrant_OpenCode`, `TestWatchmanGuard_BranchDeleteUnknownShared`, `plugin_test.ts` |
| 3 | `question` and the ask guard | 2 | a `question` is refused by the mode's rules | `TestOpenCodeAskGuard` (strict, soft here/away, off) |
| 4 | Migration 00266, the mark's writers (table in §3), readers of the mark | none | the working folder never counts as the plugin's sign of life; a refused second launch clears nothing; the held prompt's column; a plugin without its tool hook sets no mark | `TestHookPluginMark_CwdIsNotAMark`, `TestHookPluginMark_NeedsToolGuard`, `TestHookPluginMark_LateHook`, `TestHookPluginMark_SecondLaunchRefused` |
| 5 | The held first prompt, the host's watch, the lost guard, the reason, the host feature, Mac text | 1, 4 | a covered session with a silent plugin is stopped and the owner sees why, for all four ways in: started under an arming, started by Watchman, restarted, moved under one; it gets no first prompt before the plugin answers; the same when the Desktop starts it; a restart still sends the held prompt; a session taken back with a silent plugin gets its prompt; a prompt that was not sent is shown to the owner; the held prompt reads as a launch prompt in the feed and statistics; a guard lost later stops an armed session and refuses the hand-over of another | `TestLaunch_CoveredPromptWaits`, `TestLaunch_HeldPromptAfterRestart`, `TestHeldPrompt_*` (`SameTextClears`, `OtherWordsDropIt`, `WorkingStateIsNoReport`, `Command`, `LateHook`), `TestDeliver_WaitsForHeldPrompt` (waits before the prompt; goes on after a lost report; never into our text left in the prompt), `TestOpenCodeOwnerText_HeldPrompt`, Swift `SessionAgentTests` (held and not held), `TestPluginWatch_*` (one case per way in, `GuardLost`, `PromptNotSent`, `PromptLeftTyped`, `PromptNoTurn`, `PromptWaitsForScreen`, `PromptAfterTakenBack`), `plugin_test.ts`, `TestStart_HostWithoutPluginWatch`, Swift `SessionStatePresentationTests` |
| 6 | Target re-check in the transaction | 4 | no target is handed over with a silent session under it | `TestWatchmanArmTarget_SessionRestartedMeanwhile` |
| 7 | Desktop default | none | a missing field shows no button | Swift `AgentRowTests` |
| 8 | Lift `Unguarded`, turn the pinned tests, docs, guide, inventory | 2 to 7 | OpenCode is handed over like the other agents | the pinned tests above, Go and Swift; conformance; one live run of an armed session against the stub: read, edit, MCP pass, `git push origin main` refused, the held first prompt typed by the real host; the time from launch to the mark with the real program, cold and warm |

Tasks 1, 4 and 7 can run in parallel, then 2, 5 and 6, then 3 and 8. Each task is reviewed by the prosecutor and codex; the full gate runs once, before this work's own PR.

## Not checked, and limits

- Paid providers and a real GPT model through OpenCode: only the stub is used, so the tool list per model is what OpenCode offers for that model's name.
- Files run by `shell` are not read. Code in `execute` is not read either; its calls are checked (P7).
- The captures answered OpenCode's terminal questions from a script. The 20 s was measured with a stub in place of Watchtower's program. Watchtower's own terminal is tried in the live run of Task 8, held first prompt included.
- A single hook answered after 5 s lets its call through (P3).
- A second OpenCode started by hand inside the session is a program of the `shell` tool: its command is checked, its own calls are not. Same as for Claude Code (D4).

## Not in this work

Copilot (its sessions can already be handed to Watchman, ask #3052, and nothing changes for them), the list of shared branches in the guard (P2), permission answers from the phone for OpenCode, a fail-closed guard hook, Watchman restarting a session whose plugin did not load.
