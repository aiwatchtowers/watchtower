# Agent coach

Once a week the daemon reads what already exists (the owner's marks on spec review findings, review comments, the owner's lines to agents and chats, Analytics hints), asks the strong-tier model for concrete edits to the owner's own agent setup, checks them in Go and stores them as proposals. **Nothing is applied without the owner's Accept** (COACH-01, [docs/inventory/coach.md](../inventory/coach.md)). An accepted edit is measured for 14 days and gets a verdict.

The tuning session ([tuning-session.md](tuning-session.md)) files its own proposals into the same table. The texts an edit may change, and how Accept and Roll Back write each of them, are in [agent-coach-destinations.md](agent-coach-destinations.md).

Specs: [the loop](../superpowers/specs/2026-10-26-agent-coach-design.md), [the screen](../superpowers/specs/2026-10-28-agent-coach-screen-design.md), [signals](../superpowers/specs/2026-12-03-coach-v2-design.md). Code: `internal/coach`, `cmd/coach*.go`, `internal/daemon/coach.go`.

## Data

- **`coach_proposals`** holds one proposed edit: `kind` (`add`, `cut`, `replace`), destination, `workbench_id` (NULL = global), `prompt_id`, `skill`, the whole `before_text` and `after_text`, `evidence` (at most 12 refs), `sources` (counted again in Go), `origin` (`weekly` or `chat`), `reverts_id`, and the signal, metric, baseline and verdict columns.
  - `status` is `open`, `accepted`, `declined`, `superseded` or `rolled_back`.
  - `fingerprint` is UNIQUE and comes from the destination and the change, so a declined edit never returns. It can return after the text it edits has changed, because the fingerprint then differs.
  - `conversation_id` is set NULL when its chat is deleted; the proposal stays.
- **`prompt_additions`** and **`skill_pack_overlays`** hold the owner-approved lines added to a prompt and to a pack skill.
- **`spec_reviews.findings`** keeps the number of findings of the first round, because a new round replaces `result`. `-1` means not counted.
- **Destination names.** The table stores a neutral pair, `destination` and `harness` (NULL for the texts of Watchtower itself). Every surface uses one name (`claude_md_user`, `repo_agents_md`, `skill_user:copilot`). Each harness module lists its names (`CoachDestinations`), `coach.LegacyDestination` and `coach.LegacyName` translate, and `internal/db` maps on every write and read (`db.RegisterCoachDestinationCodec`). A name no module knows is refused before the insert; a stored pair no module knows reads as `<destination>:<harness>`. Dual path: the Desktop maps the pair in `CoachProposal.destinationName`.

## The weekly pass

`phaseCoach` is an AI phase (it waits for the background AI consent, [background-ai-consent.md](background-ai-consent.md)) and runs when 7 days have passed since `<workspace>/last_coach.txt`, with no catch-up of missed weeks. Under `<workspace>/coach.lock` it folds old suggestions in, judges, then collects and proposes.

- **Stamps:** `last_coach.txt` is written only when proposing ran to its end; a model call skipped for want of slots or sources counts. An error of collecting or of the model writes `last_coach_failed.txt`, and the next try is a day later. A cancelled cycle writes neither. An error of judging alone does not hold the week.
- Without an `agentlog.db` handle judging is skipped. Plan limits do not gate the pass. Logs carry counts only.
- The prompt is `coach.propose`. Titles come in `digest.language`. Owner text goes to the model on stdin only and never to a log (FILES-01).

### Signals it reads

28 days, newest first, at most 400, each cut to 600 runes.

| Ref | What it is |
|---|---|
| `ask:<id>#<key>` | a marked spec review finding. A comment means a real problem, **Not useful** means noise; other marks are skipped |
| `round:<id>#c<id>` | a comment of a review's first round |
| `s<id>`, `c<id>` | the owner's lines of a session or a chat |
| `hint:<id>@wb<id>[:<agent>]` | an Analytics hint with an action. The agent part is there only for a hint judged per agent (H2, H6, T2) of an agent other than Claude Code |

The time agents wait for the owner reaches the coach only through an Analytics hint (H4).

### Gates and validation

- At least 3 distinct sources per proposal. Hints of one id and workbench count as one source whatever the agent (`sourceOf`).
- At most 3 open weekly proposals, and no model call without a free slot or without three sources. Chat proposals take no slot (`weeklyOpen`).
- One open proposal per text, of either origin: Accept of one would make the other stale. `keyOf(destination, workbench, prompt, skill)` is the text; the skill counts only for skill destinations.
- `coach.Validate` checks in Go that the evidence exists, the destination is allowed, `find` matches the current text once in whole lines, and the result fits the budget. A `claude_settings_allow` edit cannot rest on hints of other agents' sessions only (`foreignRef`).
- The prompt shows earlier proposals in groups (open, declined, accepted, rolled back, no effect) and tells the model not to repeat the first four in other words. Its table of allow rules must equal the Go table (`TestCoachPrompt_AllowTableMatchesGo`).

### Chat proposals

`propose_tuning_edit` sends a `coach.ChatEdit` to `coach.ValidateChatProposal`, which reads the current text (`ReadText`), applies the edit and returns a proposal or a refusal (`coach.ErrRefused`) that the chat shows as it is.

- There is no floor of sources and no cap on open ones. The destination must be in `chatDestinations`, `repoDestinations` or a harness module's list.
- A known fingerprint is refused ("already proposed as #N"), and so is a text with an open proposal.
- `db.InsertChatCoachProposal` checks the one-open-per-text rule again inside its transaction, for every name of the same file (`SameText`), so two chats at the same moment store one. A conversation deleted meanwhile files nothing (`ErrConversationRemoved`).

### Old instruction suggestions

`coach.ImportSuggestions` is a one-shot fold of `instruction_suggestions` rows, run right before judging (not in `--dry-run`). Nothing writes new ones.

- In one short transaction the newest open rows fill the free slots as `add` proposals. Every open row gets `moved_to`: its proposal id, or `-1` when it was retired because its text already has an open proposal, it does not validate or its fingerprint is known.
- A moved row is decided only through the coach: `instructions suggestion add|dismiss` refuse it (`db.ErrSuggestionMoved`).
- Suggestions the owner added or dismissed still block their texts: a proposal that adds such a line is dropped.

## Accept, Decline, Rollback

`coach.Applier` does all three, the same way for both origins.

- **Accept:** the destination must still hold `before_text`, else the proposal becomes `superseded` (`ErrStale`). The write is a compare-and-set. The baseline over the last 14 days is stored. If the status write fails, the destination is put back. An edited Accept takes the owner's whole text through the same checks.
- **Decline** is for good.
- **Rollback** restores the earlier text while the destination still holds the accepted edit. Otherwise it returns a diff and `ErrChangedSince` until `--force`. A prompt loses only this proposal's lines, and an allow list only this proposal's rules, because the agent writes that file too.

## Measuring and the verdict

### On which sessions

`AgentFor(destination)` picks the agent:

- Codex texts and `repo_agents_md` / `repo_codex_skill` on Codex sessions;
- a harness module's destination (`:opencode`, `:agy`, `:copilot`) on that agent's sessions;
- `session`, `procedure`, `pack_overlay` and `repo_workflow` on every session, because every agent reads them;
- everything else on Claude sessions, `chat` included.

### Signals of an edit

- Every proposal names one signal of the catalogue in `internal/agentreport/signals.go` (labels in `testdata/signal_labels.json`, shared with Swift): `repeat_runs`, `fail_streaks`, `serial_subagents`, `owner_wait`, `compactions`, `repeat_reads`, `denied` (with the command or tool as argument), `interrupts`, `spec_findings`, or `none` for an edit that no counter can measure.
- `HintSignal` maps each Analytics hint to its signal. `none` is refused when a cited hint carries a signal, or when a `hint:` reference names no hint. A hint that names an agent counts only when that agent's import stores the event. The weekly pass reads the signals that this period's hints carry; the chat cannot see the period and goes by `HintSignal` alone.
- Events are cut by their time. A signal is a rate over `SignalCounts.Per(id)` sessions. For `denied` and `compactions` those are only the sessions of agents whose import stores the event, so a window with none is "not known", not zero.

### The verdict

`coach.Judge` runs 14 days after Accept and tries again until day 42.

| Verdict | When |
|---|---|
| `works` | the signal dropped by 10 % or more |
| `no_effect` | anything else that could be measured |
| `too_little_data` | fewer than 5 sessions in the window or behind the baseline, fewer than 5 observations of the signal, no baseline, or a baseline of 0 (nothing to lower) |
| `not_measured` | the signal is `none`; never tried again |

- The metric is measured beside it and stored as context (`context_baseline`, `context_value`).
- A row with no signal (`''`) was accepted before signals existed. It is judged on its metric, labelled as such on the Desktop and never cut.
- The wording is "since this edit", never "because": other changes land in the same weeks.
- **A repository edit is measured from its commit or its merge**, not from the Accept (`measure_from`), and ends `too_little_data` when that does not come within 30 days (`repoCommitWait`).
- **The judge's cut** (`writeCut`): `no_effect` files one mechanical cut without a model call, when a weekly slot is free. There is no cut for allow rules, Codex rules or repository files: use Rollback. A destination that cannot be read files nothing. A cut of a chat edit is a weekly proposal with signal `none`.

### Writers of the verdict and the baseline

- `SetCoachVerdict` is a compare-and-set: the row must have no verdict or `too_little_data`. Its writers are the judge and `SyncPRs`. A miss means the row is already decided and is no error.
- Two one-time repairs rewrite baselines, at daemon start and before each `Judge`, and no verdict is written until both are done (`errBaselinesPending`). Each ends with a `db_maintenance` key. Both wait for the move of the agent log out of `watchtower.db`.
  - `RemeasureMixedBaselines` (`coach_baselines_per_agent`) takes a baseline again on the destination's agent, one compare-and-set per row (`db.CASCoachBaseline`).
  - `RemeasureMeasuredRates` (`coach_baselines_measured_agents`) does it for `compactions` and `denied` rates that were divided by every agent's sessions. It measures first, then writes all rows and the key in one transaction (`db.ApplyCoachBaselinesMeasured`), so a crash leaves nothing behind.
  - When the window holds fewer sessions than the baseline was taken over, the second one clears the baseline: the verdict is then `too_little_data`, not a wrong one. Known limit: turning analytics off on one workbench and on for another in between can hide the loss.

### Metrics

`coach.Measure` runs over `[since, until)`, for one workbench or for all with analytics on (id 0). Sums are divided once. A zero denominator gives `known: false`. Lower is better for all of them.

| Key | Definition | Per |
|---|---|---|
| `corrections` | interrupts and rejected calls | task (a leaf target) |
| `task_hours`, `task_cost_usd` | agent hours, agent cost | task |
| `owner_loop` | the owner's time / active time | sessions |
| `spec_findings` | findings of a spec's first review round | first round |
| `review_comments` | new comments of a diff review's first round | first round |

Sessions that start at or after `until` are left out. With workbench 0 the agent metrics cover the workbenches with analytics on, the two review counts all of them.

## CLI

`watchtower coach status | proposals | accept | decline | rollback | run | sync-prs`, each with `--json`. JSON keys are only ever added.

- `status [--days 1..90] [--agent all|<kind>]` gives the metrics of the period and of the one before it. `proposals --status open|accepted|declined|all` gives the rows with their `budget` (`coach.BudgetOf`); open repository rows also carry `folder_branch`.
- **A failure** prints `{"ok":false,"error":…,"code":…}` and exits non-zero. The same object goes to stderr as one line, followed by prose, so a reader takes the last line that decodes. Codes: `stale`, `changed_since`, `state_changed`, `busy`, `refused`, `dirty`, `not_git`, `in_progress`, `no_gh`, `github_unreachable`, `base_differs`, `push_failed`, `pr_failed`, `timeout`, `pr_unreadable`, `origin_moved`, `failed`.
- `accept --stdin` reads the owner's edited text and refuses an empty one.
- **Owner only:** `accept`, `decline`, `rollback` and `run` are refused under an agent's markers (AGENT-07) and then need a confirmation in the running Desktop. `run --dry-run` writes nothing and needs only the marker check.
- `run` and the daemon take the same `coach.lock` (`busy`, or the daemon skips). `judge_error` in its answer means that judging failed and proposing went on.
- `coach run` is not in the usage ledger.

## Desktop

`CoachCenter` on `AppState` shares the life of `AgentAnalyticsCenter` (a 60-second tick while the Workbench tab shows). Views are in `Views/Workbench/Analytics/Coach*.swift`, above the Statistics blocks, only with analytics on for the workbench. Texts are in `CoachPresentation.swift`.

- **How it's going** (`CoachMetricTilesView`): a change under 5 % is "about the same"; `known: false` or fewer than 3 behind a value greys it.
- **Proposed edits** (`CoachProposalCardView`): this workbench's and the global ones. The press of **Accept** is the confirmation, because the Desktop started the command. **Edit…** edits the destination's whole text; allow rules have none.
- **Accepted edits** (`CoachAcceptedLogView`): verdicts and **Roll Back**. It is also the only place where an accepted prompt addition is seen and undone.
- **Home** shows the newest open proposal a pane can show (`HomeCoachProposal`). A change over 4 lines has no **Accept** there, only **Open in Analytics** and **Decline**.
- **Instructions settings** carry a `CoachPointer` line under the instruction fields.
- Spec review's **Not useful** mark (`SpecReviewMarkState.notUseful`) is the coach's noise signal and is never sent to the author. The phone writes no marks.
- A chat proposal shows when the session's `propose_tuning_edit` step finishes (`CoachCenter.refreshProposals()`), or at the next tick.

## Limits

- A verdict is a correlation. A baseline needs analytics on for the workbench.
- The ask level, personal methodology overrides and disabling a skill cannot be proposed.
- Review rounds and chats as evidence are plain text on a card, without a link.
- A CLI-only install, whose agent log the daemon has not moved yet, measures an empty log.
