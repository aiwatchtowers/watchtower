# Agent analytics

Agent analytics reads the history of the Claude Code, Codex and Copilot sessions that ran in a workbench folder and totals their tokens, cost, tools and errors. It shows what your agents cost and did. The workbench page's **Analytics** view shows it (see [Session report and analytics](workbench/session-report.md#read-the-analytics-view)), and the `watchtower agents` commands print it.

## Why use it

Analytics turns the transcripts Claude Code already writes into numbers: what a week of sessions cost, what loads into every session before you type, which tools failed, and which skills ran. It also names the one change to make first.

## How it works
<!-- learn
id: agent-analytics-turn-on
title: See what your agents cost
text: Open **Analytics** in a workbench's title row and press **Turn On** to total its sessions' tokens, cost and errors.
area: development
level: next
kind: feature
since: 0.24.0
action: nav:projects
-->

<!-- learn
id: agent-analytics-codex
title: Count Codex sessions in Analytics
text: With **Analytics** on, the Codex sessions a workbench starts count too: times, tokens, tool calls and failures.
area: development
level: next
kind: feature
since: 0.27.0
action: nav:projects
-->

You turn analytics on per workbench. Watchtower then reads the transcript files Claude Code keeps under `~/.claude/projects/`, picks the ones that belong to the workbench folder (or one of its git worktrees, including worktrees that cleanup has removed) and stores one row per API call, tool call, skill and error in the local database. It copies no prompt or reply text, only counts and a pointer back to the file.

Each API call counts once, even when a resumed or forked session replays it.

Cost is computed when a call is stored, from a built-in price table. An unknown model costs 0; the totals count calls with **no price**.

When the table changes, older rows are re-priced from their stored tokens.

Once on, the background daemon keeps the numbers current: each cycle it reads only new lines, for up to 30 seconds, in small portions.

Turning it on returns at once. The daemon then loads the history already on disk in the background, and the **Analytics** view shows **Loading history — N files so far** until it is done. Turning it off or deleting the workbench keeps what was stored; a new workbench on the folder picks it up.

Codex sessions count too, but only those started from a Watchtower terminal; a plain shell or a `codex exec` run is never read. Watchtower reads their rollout files under `$CODEX_HOME` (`~/.codex` by default), only when the session ran in the workbench folder or one of its worktrees.

A Codex session has times, tokens, cost, tool calls, failed commands and interrupts, and its sub-agent threads count under it. Very long Codex sessions (inputs above 272K tokens) show less than OpenAI bills. Copilot sessions count too, if started from a workbench terminal; their usage is in **AI credits**, not money. Context and Skills say **Not measured for Codex and Copilot sessions**: their logs do not record what loads before your first message.

Besides counts, Watchtower stores sizes (of tool results and start-up parts), what a compaction dropped, and each failure's class. Bytes become tokens with the first call's ratio, so token figures are estimates.

## Using it

```
watchtower agents enable --workbench 3
watchtower agents stats --workbench 3 --json
watchtower agents disable --workbench 3
```

- `enable` turns it on and nudges the daemon to start loading the folder's history. With no daemon running it says so; the history loads once the daemon starts.
- `scan` reads new lines on demand.
- `stats` prints totals and a per-session breakdown: tokens, `cost_usd`, `tools` and `outcomes` (separate keys), skills and owner turns.
- `report` prints what the **Analytics** view shows (`--json`; `--session <uuid>`; `--agent claude`, `codex` or `copilot`). **Where the money goes** is only in the `--json` overview, not with `--session`.
- `disable` stops reading.

`watchtower agents history --by week` prints the spend history (see below). Find a workbench's number with `watchtower workbench list`.

## When it's empty or wrong

- **`stats` shows `"enabled": false`.** Run `enable` first.
- **No sessions.** Nothing in `~/.claude/projects/` matched the folder; sessions from before it moved are not found.
- **Cost is 0 for a model.** The price table does not know it yet.
- **A Codex session is missing.** Only sessions started from a workbench terminal are read, and only once Codex has reported the session (its first prompt). `scan --json` counts `codex_rollouts_missing`, `codex_outside_workbench` and `codex_usage_mismatch`.
- **History not moved yet — restart the daemon or run watchtower agents scan.** Moving analytics from an older version's database failed. Nothing loads until it succeeds; the daemon retries every cycle and logs why.
- **A block says "Not measured yet for older sessions".** The session was stored before the sizes were recorded. Wait for the daemon's next cycles, or run `watchtower agents scan`; if the transcript is gone, those sessions stay unmeasured.
- **`unknown_records` is not 0.** `scan` counts skipped records (unread types, unusable Codex records); totals may be incomplete.
- **Repeated reads look wrong.** A file read in pages counts as read many times, because the page range is not stored.
- **Context growth shows "Not measured".** No stored size explains it.

## What the Analytics view shows
<!-- learn
id: agent-analytics-main-thing
title: Make the change that saves the most
text: **The main thing** in Analytics names one fix, such as allow rules or a big CLAUDE.md, with a button that does it.
area: development
level: power
kind: tip
since: 0.24.0
action: nav:projects
-->

<!-- learn
id: agent-analytics-agent-filter
title: Compare Claude Code and Codex
text: In a workbench's **Analytics**, pick **Claude Code** or **Codex** in the header to see one agent's cost and trouble.
area: development
level: power
kind: tip
since: 0.28.1
action: nav:projects
-->

The header has **All**, **Claude Code**, **Codex** and **Copilot** (when more than one agent has sessions; the pick also applies to **How it's going**), the period (**1 day**, **7 days** or **30 days**) and **Tune**. Above the statistics sit the coach's sections (see [Agent coach](agent-coach.md)). Under **Statistics** the view starts with the totals, then **The main thing**: the hint that would save the most, in your assistant's language, with a button: **Copy Allow Rules** (for `.claude/settings.json`), **Open Session**, **Open Waiting for You** or **Open `<path>`**.

- **Context** starts with a sentence saying what matters, then shows what a session carries before your first message (instructions, skills, tools, hooks) and what grew it afterwards: which tools and files, thinking, files read three or more times without an edit, compactions, and the size of your `CLAUDE.md` and rules.
- **Skills** (with its own sentence) shows which skills ran and how, and which listed skills never did. Once five sessions over a week were measured, never-used skills are suggested for removal because each one's listing costs tokens in every session.
- **Trouble** (also with a sentence) shows failed calls by class, commands that were denied, how often you interrupted or rejected the agent, subagents that never finished and rate limits.
- **Where the money goes** splits the period's cost into **Work**, **Instructions**, **Tooling**, **Output** and **Not measured**; the split always adds up to the Cost tile. Under it, **Cache written again** totals every cache write by reason (session start, pauses, compactions, new content). The Cost tile counts the period's spend only; a session row, the session's whole cost.
- **What Watchtower itself costs** shows this workbench's share for Watchtower's tools and brief. A separate line, "All of Watchtower", gives Watchtower's own AI calls over all workbenches as a share of all AI spend; those calls are kept for 90 days.
- **What else would save** lists the remaining hints. The **Time** section, collapsed, keeps the time bar, tasks, sessions and commands.

The **Tokens / Cost** switch in **Context** shows the baseline and growth in dollars.

## History
<!-- learn
id: agent-analytics-history
title: See agent spend over time
text: In a workbench's **Analytics**, click **History…** to see spend by day, week or month, with changes marked.
area: development
level: power
kind: feature
since: 0.33.0
action: nav:projects
-->

**History…** next to the totals opens spend by day, week or month, per workbench or all of them, stacked by type, with the cost per session. Markers show changes to `CLAUDE.md`, rules or skills and accepted coach edits, and if the cost per session moved in the next 7 days ("too early to tell" under 5 sessions). **This workbench** shows every marker; **All workbenches** only coach decisions for every workbench. Each day is stored once it ends and outlives the transcripts; a day not yet stored shows $0 until a retry; late events of a stored day come a day later. Today is counted live; turning analytics off before it is stored can lose it.

## Tuning
<!-- learn: none -->

**Tune** in the header starts an agent session that reads this report and proposes edits you accept. See [Tuning session](tuning-session.md).

## Related

- [Workbench](workbench/README.md)
- [Tuning session](tuning-session.md)
- [Sessions](workbench/sessions.md)

For developers: [docs/features/agent-analytics.md](../../features/agent-analytics.md)
