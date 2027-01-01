# Watchman — the owner's twin

Watchman learns how the owner decides in a workbench, and decides for the agent sessions and targets he hands to it: it answers their asks, reviews their work, rules on their permission prompts, drives a goal to its end and merges. This page is the map; each part has its own note.

Contracts: WATCHMAN-01 to 10 in [docs/inventory/watchman.md](../inventory/watchman.md). Guide: [watchman.md](../guide/features/watchman.md). First spec: `docs/superpowers/specs/2026-11-16-watchman-design.md`; each part names its own.

## The parts

| Note | Open it for |
|---|---|
| [watchman-learning.md](watchman-learning.md) | sources, precedents, labels, profiles, the decision call, the backtest |
| [watchman-arming.md](watchman-arming.md) | handing over, Take back, Undo, instructions, the sidecar, upkeep, agents that cannot be handed over |
| [watchman-sub-sessions.md](watchman-sub-sessions.md) | what a helper of a handed session gets, released chains, its approved branch |
| [watchman-owner-lines.md](watchman-owner-lines.md) | what the owner wrote in a session: reading, saving, and what it stops |
| [watchman-twin.md](watchman-twin.md) | items, the worker, how an ask is decided and delivered |
| [watchman-reviews.md](watchman-reviews.md) | document and diff reviews, park reasons |
| [watchman-limits.md](watchman-limits.md) | the hard limits, the guard hook, git hooks, known limits and residual risks |
| [watchman-passes.md](watchman-passes.md) | the answers to a stopped call, one-time passes, the agent's own merge |
| [watchman-blocks.md](watchman-blocks.md) | what holds a task and how a hold ends |
| [watchman-stall.md](watchman-stall.md) | quiet sessions, pings, restarts, the Stop guard |
| [watchman-merge.md](watchman-merge.md) | who merges, the merge gate, fix requests, the owner's card |
| [watchman-finish.md](watchman-finish.md) | the drive, the one start path, relevance |
| [watchman-goal.md](watchman-goal.md) | goal, criteria, the hand-over's writes, the judge, who approves |
| [watchman-board.md](watchman-board.md) | the goal's tasks on the board, decisions, plan tasks |
| [watchman-checkin.md](watchman-checkin.md) | timed reports, the start turn, the minute pass |
| [watchman-chat.md](watchman-chat.md) | the goal's chat: turn, tools, files, model, branches |
| [watchman-chat-sessions.md](watchman-chat-sessions.md) | starting, stopping and closing sessions from that chat |
| [watchman-journal.md](watchman-journal.md) | the Inbox journal, OK and Correct… |
| [watchman-settings.md](watchman-settings.md) | the settings of a project |
| [watchman-view.md](watchman-view.md) | the session's Watchman view on the Mac |
| [watchman-iphone-session.md](watchman-iphone-session.md) | the session screen, hand-over and progress on the iPhone |
| [watchman-iphone.md](watchman-iphone.md) | the goal's chat on the iPhone, messages that wait |

## Rules that hold everywhere

- **Learning never acts** (WATCHMAN-06). Acting code is in `internal/watchmanact` and runs only for work the owner handed over (WATCHMAN-04). There is one mode: armed or not.
- **What the owner writes in a session is read before a decision for it**, and a line after the review leaves the merge to the owner ([watchman-owner-lines.md](watchman-owner-lines.md)).
- **The owner wins every race.** Each twin write is a compare-and-set on a state the owner has not changed (WATCHMAN-02).
- **No instruction, goal, profile or precedent lifts a hard limit**: Go checks them before and after the model (WATCHMAN-01).
- **A parked or failed decision is always told**: to the owner in the journal, and to the agent by a line where it waits.
- **Every line Watchman types** starts `Watchman: ` and passes the owner's typing gates (PROJ-12).
- **Background AI consent** ([background-ai-consent.md](background-ai-consent.md), BGAI-01) pauses every model call listed here.

## Where the code is

| Package | Holds |
|---|---|
| `internal/watchman` | pure rules and learning: limits, classification, sources, labels, profiles, `Decide`, `Mode`, the backtest |
| `internal/watchmanact` | everything that acts: the worker, reviews, stalls, starts, merges, relevance, the judge, hooks and the sidecar |
| `internal/watchmangoal` | goals, criteria, the hand-over, Take back, progress |
| `internal/watchmanblock` | what holds a task |
| `internal/ownerlines` | what the owner wrote in a covered session: the reader, the saving, the merge set |
| `internal/askanswer` | the one writer of an ask's answer, the owner's and the twin's |
| `internal/orchestrator` | the session tools of the goal's chat, the bounds of a check-in, the settling of interrupted actions, the read models of the phone's feed and Project setup |
| `internal/db/watchman*.go` | the tables and their transactions |
| `internal/daemon/watchman*.go` | the loops below |
| `cmd/watchman*.go` | the CLI |

Desktop: `WatchtowerDesktop/Sources/Services/WatchmanCenter.swift` and `WatchtowerDesktop/Sources/Views/Workbench/Watchman/`. iPhone: `WatchtowerMobile/Sources/Features/Workbench/Watchman/`, Kit `WatchtowerKit/Sources/WatchtowerKit/Watchman/`.

## Loops in the daemon

| Loop | Runs | Does |
|---|---|---|
| `startWatchmanLearner` | at start, on a wake, each cycle | the learning backfill |
| `phaseWatchmanAI` | each sync cycle | learns new rows; weekly profiles; launches the weekly backtest as a child process |
| `startWatchmanTwin` | a pass at start, on a wake and each sync cycle; a light tick every 60 s | the pass: items, merges, plan holds, the drive. The tick: held lines, the owner's lines, blocks, stalls, stopped merges |
| `runWatchmanOwnerLines` | at start, with each pass of the twin and every 60 s | saves what the owner wrote in covered sessions |
| `runWatchmanRelevance` | on a wake and every 60 s | whether a task is still needed |
| `startWatchmanJudge` | at start and every 60 s | whether a goal is reached |
| `startWatchmanCheckin` | at start and every 60 s | the minute pass and the timed reports |
| `phaseWatchmanUpkeep` | each sync cycle | prunes arming rows and saved owner's lines, rewrites the sidecar, keeps the Mac awake |
| `orchestratorPhases` | each sync cycle, paused too | settles interrupted actions of a goal's chat ([watchman-chat-sessions.md](watchman-chat-sessions.md)) |

Wakes reach the daemon as a SIGUSR2 or through the tower. A lost wake delays the twin's decisions, merges and starts until the next wake or sync cycle; while sync is paused no cycle comes.

## Tables

| Tables | Note |
|---|---|
| `watchman_workbenches`, `watchman_precedents`, `watchman_cursors`, `watchman_skipped_keys`, `watchman_profile`, `watchman_backtests`, `watchman_backtest_rows` | learning |
| `watchman_arming`, `watchman_takebacks`, `watchman_instructions`, `watchman_gaps` | arming, sub-sessions |
| `watchman_items` (every wait point, decision, merge and card) | twin, journal, merge |
| `watchman_lines` (what the agent is told and the goal's timeline) | blocks, goal |
| `watchman_owner_sessions`, `watchman_owner_lines`, `watchman_owner_reads` | owner-lines |
| `watchman_stalls`, `watchman_long_calls` | stall |
| `watchman_starts`, `watchman_relevance` | finish |
| `watchman_extra_limits` | limits |
| `watchman_project_settings` | settings |
| `watchman_goals`, `watchman_criteria`, `watchman_criterion_tasks`, `watchman_criterion_events`, `watchman_cleared_goals` | goal |
| `watchman_channel_cursors` | checkin |

Rolling back migration 00221 deletes every project goal (`watchman_instructions` rows of scope `workbench`), because the older CHECK cannot hold them. A down migration is a developer's tool; a release never runs one.

## CLI

`watchtower watchman …`: `status`, `learn`, `profile`, `backtest` (learning); `arm`, `disarm`, `instruct` (arming); `goal`, `progress` (goal); `settings`, `merged` (settings, merge); `limits`, `accept-unprotected`, `guard` (limits, passes); `block` (blocks). Verbs that change something are the owner's: refused under an AI agent's markers.

## Known limits

- What the guard cannot see, and the risks accepted with it, are in [watchman-limits.md](watchman-limits.md), "Known limits" and "Residual risks". Every other part lists its own limits.
- Every decision is marked unsure; no screen compares a live decision with the category's backtest.
- With the Mac closed or asleep nothing is decided; the journal shows the gap.
