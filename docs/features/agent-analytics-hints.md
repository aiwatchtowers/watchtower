# Agent analytics: hints

Rules that turn the report into advice. No AI is called. Start with [agent-analytics.md](agent-analytics.md); the numbers they read are in [the report](agent-analytics-report.md) and [the spend walk](agent-analytics-spend.md). Code: `internal/agentreport/hints.go` (thresholds are named constants at its top), `agents.go`, `signals.go`, `i18n.go`.

## What a hint is

- An id, a finding, an action (one sentence), evidence and an estimate in ms, USD or context tokens. A hint without an estimate is dropped. Every hint cites evidence (AGENTLOG-07).
- **Evidence** is a `session`, a `target`, a `command` or a `skill`, at most 5 (`evidenceMax`); `more_evidence` counts the rest.
- **`fix`** is the one step the pane's button takes: `copy_allow_rules` (the lines in `rules`), `open_asks`, `open_session` (`ref` = uuid), `open_file` (`ref` = a path in the workbench folder).
- **`signal` and `value`** tie a hint to a coach signal (`HintSignal`): H1 `repeat_runs`, H3 `serial_subagents`, H4 `owner_wait`, H5 `fail_streaks`, H6 `compactions`, C3 `repeat_reads`, T2 `denied`, T3 `interrupts`.

**Ranking** (`TestHints_RankMoneyFirst`): money, then time, then tokens, in a stable sort, so a money hint is never buried under time hints. Money ranks in one unit, the part inside the period (`periodUSD`): C4 and C5 show a week's cost, H6 and H7 whole sessions, so the shown amounts are not in order.

## The rules

| Id | Fires when | Estimate |
|---|---|---|
| H1 | one build and test verb ran 3+ times (`RepeatRuns`) in one leaf target's window, or in one session outside every window, over 5 min in all (`RepeatMin`) | time of the runs after the first |
| H2 | read, search and `git status`/`log`/`diff` calls have a median over 5 s (`SlowCheapMedian`): likely permission prompts | (median − 1 s) × calls |
| H3 | a session has 3+ foreground subagents (`SerialMinFG`) and average parallelism under 1.3 (`SerialMaxParallel`) | foreground subagent time minus the longest run (an upper bound) |
| H4 | waiting for the owner is over 30% (`OwnerShareMax`) of a session's or task's active time | the sessions' waiting time; the largest task wait if only tasks fire |
| H5 | one verb fails 3+ times in a row (`FailLoop`) in one lane. A success of that verb breaks the streak, other verbs do not. Classes that T1 owns are skipped | time of the failed runs |
| H6 | a session's cache read share is under 50% with over $5 spent, or it has 2+ compactions | the sessions' cost |
| H7 | subagents on the top-priced models cost over 30% of the period | the same tokens at the next lower tier |
| C1 | `instructions` are over 20% (`InstructionsShareMax`) of the main baseline. Names the subagents' share when over 50% (`SubInstructions`). `open_file` only when the folder has a CLAUDE.md | their tokens × the main lanes measured |
| C2 | a tool + target pair caused over 10% (`SourceShareMin`) of the growth and over 50,000 tokens (`SourceTokensMin`); one hint per tool | the tokens of that tool's pairs |
| C3 | files read 3+ times (`RepeatReadsMin`) with no edit in between added over 20,000 tokens (`RepeatTokensMin`) | tokens of the reads after the first |
| C4 | code read through the shell cost $5+ a week (`BashReadUSDMin`) | half of it (`BashReadSaveShare`) |
| C5 | the cache written again after a pause or a compaction cost $5+ a week (`RewriteUSDMin`) | those writes at the write price minus the cache read price |
| S1 | listed skills were never used over 5+ sessions (`UnusedMinSessions`) and 7+ days (`UnusedMinDays`) | their listing tokens over every session |
| T1 | 5+ failed calls (`ClassMin`) of an error class with a known fix (`t1Actions`); one hint per class | the failed calls' time; a class without durations is dropped |
| T2 | 3+ calls (`DenialMin`) denied by `automode-blocked` or `permission-rule` | the denied calls' time |
| T3 | the owner interrupted or rejected a session 3+ times (`InterruptMin`) | the stopped work's time |

Notes to the table:

- **H1** is one hint for all verbs and scopes: the finding names the top 3 verbs and the worst verb in its scope.
- **C4, C5** read the spend walk over every agent's sessions but old-format ones, and count only the calls in `[since, now]`; earlier calls only rebuild the context. A week is `usd × 7 / days`, at least one day. With no `since` the days are the events' own span; in a session drill-down the whole session (`HintInput.WholeSession`), so its hints do not change with the day it is opened.
- **C4**: with several agents, the finding is neutral and gives each agent's saving; the action is that of the larger share.
- **C5** names pauses, compactions or both. An agent whose vendor keeps its cache on its own rules (`PauseKeepsCache`: all but Claude Code) has no pause rewrites.
- **T1** has no hint for `exit_code` (H5 owns loops), `other`, `not_found` and `timeout`.
- **T2** gives allow rules only for what is safe (`safeToAllow`): a tool that is not Bash and does not write files, or a Bash verb of the read and search or build and test class. Never a bare `Bash`. With none safe there is no fix, and the action asks to review the blocked commands.

## Language

Finding, action and label follow `digest.language` (`LangOf`: Russian, else English), from `msgs` in `i18n.go` with the same verbs in both (`TestMessages_SameVerbs`). Ids, kinds and refs do not change. The pane's own labels stay English. `Lang.tok` shortens token counts.

## Advice per agent

A hint knows the agents of the sessions it cites (`Hint.Agents`; not in the JSON). One that cites a target or no session counts every agent of the period; S1 names the agents whose listing was measured. `Lang.forAgents` picks the wording:

1. the plain key for Claude Code alone;
2. the key with the agent's `AnalyticsReport.TextVariant` (such as `h2.action.codex`) when `msgs` has it;
3. else the neutral `.any` wording, which names no file, command or tool of one agent. It is used for an unknown agent and for a hint over several.

A key without `.any` must name nothing of one agent (`TestMessages_ClaudeOnlyWordingHasANeutralOne`). A period of Claude Code alone is pinned by `TestHints_ClaudeOnlyUnchanged`.

H2, H6 and T2 are judged per agent (`Hint.PerAgent`), one hint each, with the agent named in front when the period has several. Only Claude Code's H2 and T2 carry `copy_allow_rules`: the lines are for `.claude/settings.json`.

| Agent | H2 advice names | Compactions counted | Denials counted |
|---|---|---|---|
| Claude Code | `.claude/settings.json`, `/fewer-permission-prompts` | yes | yes |
| Codex | `prefix_rule` lines in `rules/default.rules` under `$CODEX_HOME` | no | no |
| OpenCode | the permission rules of `opencode.json` | no | no |
| Copilot | no file: only the launch options `--allow-tool` and `--deny-tool` are confirmed | no | yes |
| Antigravity | no file, neutral wording | yes | yes |
| not registered | no file | no | no |

**Rates.** `compactions` and `denied` are rates only over the sessions of agents whose import stores the event (`CountsCompactions`, `CountsDenials`), in both the count and the divisor. With no such session the hint has no `signal` and no `value`, and the coach reads "not known", never 0. A `value` is over the sessions of the hint's own agents (`setValues`; `TestHints_ValueOverItsOwnAgents`).
