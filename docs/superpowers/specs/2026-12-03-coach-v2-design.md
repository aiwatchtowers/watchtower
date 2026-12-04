# Coach v2 — measure an edit by its own signal (Phase A), then levers and setup health (Phase B)

**Board:** #2594 (under #296). **Feature notes:** `docs/features/agent-coach.md`, `agent-analytics.md`.
**Inventory:** `docs/inventory/coach.md` (COACH-01), `docs/inventory/agent-analytics.md` (AGENTLOG-01..07).

## Why

The owner's verdict on the coach: it does not work; Analytics is fine but maybe not measuring the right things.
How the v1 coach judges an edit shows why:

1. **The verdict measures noise.** Every accepted edit is judged by one of four workbench-wide numbers
   (`task_cost`, `review_findings`, `owner_loop`, `corrections`) over 14 days against the 14 days before Accept.
   Those numbers move with whatever features were built that fortnight. For example, a hypothetical rule about
   trimming shell output would be judged `no_effect` whenever task cost rises over a fortnight of heavier work — the
   mix, not the rule.
2. **Noise drives churn.** A `no_effect` verdict makes the judge file a "Remove:" cut (`writeCut`), so a rule can go
   add → no_effect → cut without anyone re-checking the signal that created it.
3. **The only lever is prose.** A proposal can only add or remove a sentence. Structured levers (settings, hooks,
   disabling an unused skill/MCP server/command, a skill description) exist only as allow rules.
4. **Blind spots.** Hook time is dropped on import (`claude.go:468-491` keeps only the rendered size), so the
   cost of a blocking hook that runs on every turn (such as Watchtower's own Stop hook) is invisible. The "per code
   review's first round" caption reads only Desktop diff-review comments (`db.FirstRoundReviewComments`), so
   skill-driven reviews (`local-review`, `debate-review`) always show 0.0. The delta
   "↑5% · was 0.0" prints a previous value like 0.03 rounded to one decimal.

The owner chose (ask #2061): phase B (levers + setup health, Claude and Codex) built in phases, **A first**.
This spec designs Phase A in full and fixes Phase B's scope; Phase B gets its own spec.

## Goals (Phase A)

- G1. Every new proposal names the **signal** it is meant to move; the verdict compares that signal, per session of
  the destination's agent, before vs after.
- G2. No cut on noise: the judge files a cut only for an edit whose own signal did not move.
- G3. Analytics tiles say what they measure: no false deltas, the review caption names its real source.
- G4. Past verdicts stay as they are; nothing already accepted is re-judged or cut by the new rules.

## Non-goals (Phase A)

- New destinations or levers (Phase B). Importing hook timing (Phase B). Importing skill-driven review findings.
- Changing what the weekly pass may write (COACH-01 sets stay pinned).
- Statistics beyond a before/after rate (no regression models, no significance tests).

## Anti-goals

- A verdict that looks precise and is still noise. If a signal has too few sessions, say so; never guess.
- More proposals per week. The 3-slot cap stays.

## Approaches considered

- **A1 — per-proposal signal, computed from agentlog events (chosen).** Each signal is a Go counter over the raw
  events already stored (`agent_log_events`: tool name, shell verb target, outcome, duration; owner turns;
  compactions), normalised per session. Cheap, deterministic, reuses the hint code.
- A2 — keep the global metric, add controls (e.g. cost per tool call, per-feature normalisation). Still confounded
  by the work mix; harder to explain; rejected.
- A3 — drop verdicts, let the owner judge. Loses the edits that did work; rejected.

## Design (Phase A)

### Signal catalogue

A signal is `id` plus an optional `arg`. Its value for a window is the **rate per session** of the destination's
agent (`AgentFor`), sessions taken from `agent_log_sessions` of the workbench in that window. All are computed in a
new `internal/agentreport/signals.go` from the same `HintInput` the hints use, with the window cut by event time.

| id | arg | value per session | from |
|---|---|---|---|
| `repeat_runs` | — | build/test runs beyond the first per (task, verb) — the H1 counter | `repeatedHeavy` |
| `fail_streaks` | — | runs in a same-verb failure streak of 3+ — H5 | H5 code |
| `serial_subagents` | — | foreground subagents run back to back — H3 | H3 code |
| `owner_wait` | — | owner-wait share of active time — H4 | time model |
| `compactions` | — | compactions per session — H6 part | events `compaction` |
| `repeat_reads` | — | reads of a file read before with no edit between — C3 | C3 code |
| `denied` | shell verb or tool name (optional) | denied tool calls (`outcome = denied`), narrowed to `arg` if set — T2 | events `tool` |
| `interrupts` | — | owner interrupts + rejections — T3 / today's `corrections` numerator | events |
| `spec_findings` | — | first-round spec-review findings per spec (today's `review_findings`) | `spec_reviews` |
| `none` | — | not measurable by a counter (e.g. "merge the umbrella yourself") | — |

`arg` is validated: at most 64 characters of `[A-Za-z0-9_.:/-]`, or empty. It is a name, never text, so AGENTLOG-01
holds (no transcript text is stored or compared).

The hint refactor exposes a numeric `Value` per hint alongside the existing prose; hints keep citing evidence
(AGENTLOG-07 unchanged).

### Proposal and verdict

- `coach_proposals` gains `signal TEXT NOT NULL DEFAULT ''`, `signal_arg TEXT NOT NULL DEFAULT ''`,
  `context_baseline REAL` and `context_value REAL`. Empty `signal` = a pre-v2 row.
  - On a v2 row the existing `baseline`, `baseline_n` and `verdict_value` hold the **signal** (they decide the
    verdict, so every existing reader of "the measured number" keeps reading the deciding one); `context_baseline` /
    `context_value` hold the global `metric` before and after, shown only.
  - On a pre-v2 row nothing moves: `baseline`/`verdict_value` stay the global metric, `context_*` stay NULL.
  - `metric` stays and stays required.
- The prompt `coach.propose` goes to v3: the model picks `signal` (+`arg`) from the catalogue **and** keeps picking
  `metric`. Go validates both (unknown signal → proposal rejected, as an unknown metric is today).
  `propose_tuning_edit` takes the same two fields and requires `signal` too — a tuning edit is measured like a
  weekly one. `none` is a value the caller must pass on purpose, never a default. The prompt tells the model to pick
  `none` only when no catalogue counter can move with the edit, and Go rejects `none` when the evidence cites a hint
  that maps to a signal (a hint-backed edit is always measurable).
- Baseline at Accept = the signal's rate over the 14 days before Accept (as today, but the signal).
- Verdict after 14 days (thresholds unchanged: ≥5 sessions each side, ≥10% better = `works`):
  - signal `none` → new verdict `not_measured` (never cut; the card says the coach cannot count this one);
  - otherwise `works` / `no_effect` / `too_little_data` on the signal;
  - the global `metric` is still measured into `context_baseline`/`context_value` and shown beside it, labelled
    "context", and never decides;
  - a pre-v2 row's card keeps its old verdict with a label "judged by the workbench-wide metric (before v2)", so the
    owner reads an old `no_effect` for what it is; the owner can still Roll Back by hand.
- The `verdict` CHECK grows by `not_measured` → this is the one table rebuild (pattern 00187/00150, one
  transaction, see CLAUDE.md "Database & Migrations"), done in the same migration as the four new columns.

### The judge's cut

`writeCut` runs only when the verdict is `no_effect` **on a signal other than `none`** and the row has a `signal`.
Pre-v2 rows (empty `signal`) are never cut again by the judge (G4); the owner can still Roll Back by hand.
The cut's `why` names the signal and both rates ("repeat test runs per session: before X, after Y").

### Tiles

- Delta label: when the previous value rounds to the displayed zero, show it with enough precision
  ("was 0.03") instead of "was 0.0"; no change to the 5% "same" band.
- Caption: "per code review's first round" → "Desktop review comments per first round" (the true source).
  Skill-driven review findings are not imported in Phase A: `local-review`/`debate-review` keep their findings in
  agent transcripts and PRs, with no structured record to count (a separate feature — D5, for the owner to confirm).

### Failure paths

| What fails | Effect | Test |
|---|---|---|
| agentlog has no sessions for the window (analytics off, new workbench, deleted transcripts) | `too_little_data`, no cut | judge test with empty agentlog |
| The destination's agent changed between baseline and verdict (Claude edit, Codex-only fortnight) | counts only the destination's agent; 0 sessions → `too_little_data` | extends `TestJudge_ClaudeDestinationIgnoresCodexRows` pattern |
| Parser version bump re-reads transcripts mid-window | signal recomputed from the re-read events at verdict time; baseline stays as stored | judge test: baseline stored, events replaced |
| The model returns an unknown signal or a malformed `arg` | proposal rejected in `validate`, weekly pass continues | propose test |
| Daemon stopped during the 14 days | verdict computed late from stored events; `too_little_data` final after 42 days | `TestJudge_TooLittleDataIsFinalAfterGiveUp` (existing) |
| Two judges (daemon + CLI) decide one row at once | first CAS wins; the loser writes no verdict and no cut | new judge race test |
| Migration fails part-way | single `BEGIN IMMEDIATE … COMMIT`, tables unchanged | migration test |

### Writers of the same data

- `coach_proposals.signal*`: the weekly proposer (`coach run`/daemon) and `propose_tuning_edit` insert; nobody
  updates them afterwards. Verdict columns: the judge (daemon `coach` phase, or the `coach` CLI) and the one-time
  re-measure (`coach_remeasure.go`, already conditional on `verdict IN ('', 'too_little_data')`). A third
  writer is the PR sync (`internal/coach/repopr.go:403`, `SyncPRs`): a repo_* row whose PR stayed open past the
  commit wait, or merged too early to measure, gets `too_little_data`; it only picks rows with `verdict = ''`.
  Today `SetCoachVerdict` (`internal/db/coach.go:430`) updates on `status = 'accepted'` only, so two judges racing could
  both write a verdict and both reach `writeCut`. Phase A makes it conditional on
  `verdict IN ('', 'too_little_data')`: the first judge wins, the second gets the CAS miss and skips the cut
  (test: two judges on one row, one verdict and at most one cut). The PR sync is unaffected: its rows have
  `verdict = ''`, inside the condition; if a judge decided the row between the sync's read and its write, the sync's
  CAS miss is treated as "already decided", not as an error (test: judge decides, then `SyncPRs` on the same row
  returns no error and leaves the verdict).
- The Desktop reads only.

## Phase B scope (own spec later)

1. Import hook runs (`hook_*` attachments: event, hook name hash or command basename, duration, timeout flag) as a
   new agentlog event kind; signal `hook_time`; a hint for slow blocking hooks.
2. Non-text levers, each a structured destination with Accept/Roll Back: disable a skill/command (`skillOverrides`),
   disable an MCP server (Claude `disabledMcpServers` per project / Codex `config.toml`), make a hook async or narrow
   its matcher (Watchtower's own hooks first), a skill's description line.
3. Deterministic setup-health block in Analytics (no LLM), Claude and Codex: install/version, config parse,
   agent/skill frontmatter, unused skills/MCP/commands, name collisions, derivable content in CLAUDE.md/AGENTS.md
   (size + pointer duplicates), default permission mode. This is what the owner's dismissed `/doctor` cleanup
   (ask #2056, "уже в коуче почистим") lands in.
4. Allow rules: re-check the coach's safe table against `/doctor`'s bar (exact rules, no `-c`, env prefixes, pipes,
   redirects) and consider project-local scope instead of `~/.claude/settings.json`.

## Guard tests touched

| Guard | Phase A effect |
|---|---|
| `TestCOACH01_*` (destination sets, no writes without Accept, no git writes) | unchanged — no destination added |
| `TestCoachPrompt_AllowTableMatchesGo`, `TestCoachProposePromptRegistered` | pass; prompt registered as v3 in the same four registries |
| `TestJudge_ClaudeDestinationIgnoresCodexRows`, `TestRemeasureMixedBaselines` | keep passing; fixtures gain a `signal` where they assert a verdict |
| `TestJudge_NoCutForCodexRulesAllow`, `TestJudge_NoCutForRepoFile` | pass unchanged (still no cut) |
| `TestJudge_CutWrittenWhileThreeChatProposalsOpen` | would fail: its fixture has no `signal`, so no cut. Fix: the fixture gets `signal: repeat_runs`; the assertion stays. Not a weakening — needs the owner's OK under COACH-01 rules (asked in the review) |
| `TestHints_CiteEvidence`, `TestHintsC_CiteEvidence`, `TestHintsT_CiteEvidence`, `TestHintsS_CiteEvidence` (AGENTLOG-07) | pass; `Value` added to H*, C3 and T* hints, evidence unchanged |
| `internal/coach/repopr*_test.go` (PR sync) | pass; new test for the CAS-miss path above |
| `TestParseClaude_StoresNoText` (AGENTLOG-01) | untouched in A (no parser change) |
| `TestSchemaGolden`, `TestDesktopTestSchema`, `TestAllTablesExist` | regenerate with `-update` |

## Tasks (plan to follow)

1. Signals in `agentreport` (catalogue, per-session rates, `Value` on hints) — tests per signal on fixed events.
2. Migration: `signal`, `signal_arg`, `context_baseline`, `context_value`, `verdict` + `not_measured` (one rebuild) —
   schema.sql, golden, Swift test schema; `db.CoachProposal` and its scans carry the four fields.
3. Proposer: prompt v3, validation, `propose_tuning_edit` fields — propose tests.
4. Accept: `MarkCoachAccepted` takes the signal baseline (into `baseline`/`baseline_n`) and the context baseline
   (into `context_baseline`); the judge writes `verdict_value` (signal) and `context_value` (metric) in the same
   conditional update. Tests: a v2 Accept stores both baselines; a verdict stores both values; a pre-v2 row leaves
   `context_*` NULL. Baseline + judge on the signal, `not_measured`, cut rule, conditional `SetCoachVerdict` — judge tests incl. the
   failure table and the race.
5. Desktop: every place that branches on a verdict learns `not_measured` — `CoachPresentation.swift` (`verdictLine`
   and the dot: its own "not measured" grey with a tooltip), the card's signal + context line, the pre-v2 label,
   tile delta precision, caption — Core tests. Go texts that list verdicts: `cmd/coach.go` status/JSON,
   `internal/tuning/tools_skills.go` and the `list_coach_proposals` MCP tool description.
6. Docs: `agent-coach.md`, README summary, inventory COACH-01 amendment, guide page.

## Decisions

- D1. Improve the coach in phases, Phase A (measurement) first, then levers + setup health — ask #2061.
- D2. The `/doctor` cleanup is done through the coach, not by hand — ask #2056 (note "уже в коуче почистим").
- D3. Signal decides the verdict; the global metric is shown as context only — my call, in review.
- D4. Pre-v2 accepted rows keep their verdicts (labelled as workbench-wide) and are never auto-cut again; they are
  not re-measured, because their motivating signal was never recorded — my call, in review.
- D5. Review caption relabelled, skill-driven review findings not imported — my call, in review.
- D6. Signals are counters over existing agentlog events; no new parser work in Phase A. Hook timing needs a parser
  change, a new agentlog event kind and its own AGENTLOG-01 check — it ships first in Phase B — my call, following
  D1's order.
- D7. A tuning edit (`propose_tuning_edit`) must name its signal; `none` only on purpose — my call.
