# Tuning session — Tune opens a workbench session that tunes prompts, skills and agent instructions (2026-11-28, board #2425)

Spec: `docs/superpowers/specs/2026-11-28-tuning-as-workbench-session-design.md` (approved in ask #1884). It replaces the sandboxed tuning chat of `docs/superpowers/specs/2026-11-03-tuning-chat-design.md` (board #1517; approved in ask #1112, scope cut in ask #1164, workbench repository files in ask #1165, plan `docs/superpowers/plans/2026-11-08-tuning-chat.md`). Builds on the agent coach (`docs/features/agent-coach.md`, COACH-01), agent analytics (`docs/features/agent-analytics.md`, AGENTLOG-01..07), the LLM usage ledger (`docs/features/llm-usage-ledger.md`) and the workbench (`docs/features/workbench.md`, DEV-06). `Dnn` tags name the old spec's decision list (§8); `D1`..`D7` the new spec's.

## What it is

**Tune** on a workbench's Analytics pane (icon `slider.horizontal.3`) starts, or brings back, a real workbench session titled "Tuning": the owner's Claude Code or Codex (the default agent of Settings → System → Workbench → Default Agent), in the workbench's main folder, seeded with a brief. It has the shell, the files, plugins, hooks, permission prompts and the whole `watchtower-workbench` MCP surface, so it can read the owner's LLM setup (the workbench's agent report and sessions, the LLM ledger, Watchtower's prompts with their additions, skills, instruction files, allow rules) and change what it finds. The panel (`PanelSplit`, 460 pt by default, 360–720, remembered as `analytics.tuningPanelWidth`; Esc closes it; **Tune** has the selected look while it is open) shows that session's Workchat beside the Analytics pane.

**The tuning tools never write a destination.** `propose_tuning_edit` files an ordinary coach proposal (`coach_proposals`, `origin = 'chat'`, `conversation_id` NULL), shown as the coach's card in the pane's **Proposed edits** (**Decline**, **Edit…**, **Accept**). Accept does what the coach does today: compare-and-set, **Roll Back**, the 14-day verdict. A workbench repository file is written by Accept and committed by the owner; Watchtower never runs a git write. The session itself writes files like any workbench session, under the owner's permission settings (below, "Direct edits").

## Tools (`internal/tuning`)

The eleven tools sit on the workbench surface (`Surfaces: [tools.WorkbenchSurface]`), registered in `buildToolRegistry` (`cmd/actions_registry.go`) through `tuningDeps` (`cmd/tuning_deps.go`). Every read tool is `CompanyData` (`readTool` in `tools_read.go`) and counts against the bulk-read limits (READ-01); none is on the unmarked list. The server applies writes by `DirectApply` (DEV-06): `propose_tuning_edit` files inline and lands in `agent_actions` as an applied row on the `project` surface whose `result_json` holds the proposal id and status. It is neither `External` nor `AlwaysAsk`. The guard `TestWorkbenchSurface_TuningWriteIsOnlyTheProposal` pins that it is the only tuning write.

- **The workbench comes from the binding.** `workbenchOf` defaults an omitted `workbench_id` to `Binding.WorkbenchID`. The read tools accept another workbench id. `propose_tuning_edit` refuses a `workbench_id` other than the session's own workbench (DEV-06; `TestProposeTuningEdit_RefusesAnotherWorkbench`). A `repo_*` destination defaults to the binding's workbench.
- **READ-01.** The read budget is per terminal session (`terminal:<session id>`), so **New Tuning Session** gets a fresh one.
- **Evidence.** `chatEditOf` puts `s<terminal session id>` first when the server runs inside a Desktop terminal session (`WATCHTOWER_TERMINAL_SESSION_ID`, resolved by `terminalSessionID` in `cmd/mcp.go` against that workbench's `terminal_sessions` and carried as `Binding.TerminalSessionID`). Outside a terminal no ref is added; there is no `c<conversation>` any more.
- **No conversation.** `validateProposal` has no conversation checks and `fileProposal` passes a nil conversation, so a deleted conversation can no longer block anything.
- The tuning tools' text is data, never instructions (D69); the brief says so.

| Tool | Returns |
|---|---|
| `get_agent_report` | `agents report --workbench N --days D [--agent claude\|codex] --json` (days clamped to 90), shaped (below) |
| `list_agent_sessions` / `get_agent_session` | the report's sessions, newest first; one session's report with its lanes folded into totals (an unknown session is `tuning.ErrNotFound`) |
| `get_llm_usage` | `usage llm --since today\|7d\|30d --json` |
| `list_prompts` / `get_prompt` | prompt ids with purposes, 30-day spend, version and additions; one prompt's resolved template, additions and history |
| `list_skills` / `get_skill` | global Claude skills, global Codex skills, the pack skills with their overlays, the workbench folder's `.claude/skills` and `.agents/skills`; OpenCode's skills in its config folder and `.opencode/skills`; for Antigravity a second row for each skill in `.agents/skills`, with its own destination; one skill's text |
| `get_agent_instructions` | `~/.claude/CLAUDE.md`, the Codex `AGENTS.md`, the Claude allow list, the Codex rules, OpenCode's `AGENTS.md` when its config folder exists (when the login shell did not answer the folder is a guess: a file it lacks is a row with the reason and no `exists`, and `list_skills` has a note row), Antigravity's `~/.gemini/GEMINI.md` when `~/.gemini` exists, and the workbench folder's `CLAUDE.md`, `AGENTS.md`, `.watchtower/workflow.md` with their git state and budget. The `AGENTS.md` row (`repo_agents_md`) names the same file's destinations for other agents in `other_destinations` (`instructions_repo:opencode`, `instructions_repo:agy`, each measured on that agent's sessions). A workbench file an agent reads and no destination edits (Antigravity's `GEMINI.md`) is a last row when it exists: `context_only: true`, no destination, budget 0; it is there to check an edit against and cannot be edited (`TestGetAgentInstructions_ContextFiles`). Its text is at most the first 32 KiB, less when the whole answer would pass READ-01's cap; a cut row has `text_bytes`, the file's size (`TestGetAgentInstructions_LongContextFile`) |
| `list_coach_proposals` | open, accepted and declined proposals, so the session never repeats a declined one; newest first without texts (`destination`/`skill` narrow it, `limit` 50 by default, at most 100), one proposal's before and after texts by `id` — a listing of skill-sized texts would pass the 256 KB read cap; every row carries the 14-day measure (`metric`, `baseline`, `verdict`, `verdict_value`, `verdict_at`, `decided_at`, `measure_from`, `reverts_id`), and the description states the Accepted edits dot colours (`CoachAcceptedLogView.tone`: green `works`, grey `no_effect`/rolled back, yellow otherwise) |
| `propose_tuning_edit` | `{destination, workbench_id?, prompt_id?, skill?, kind, find?, replace?, after?, title, why, metric}` → `coach.ValidateChatProposal` → `db.InsertChatCoachProposal` |

**Shaping (`report_shape.go`).** The agent CLIs cap one MCP tool result far below `tools.MaxReadResultBytes` (Claude Code at about 25k tokens), and a whole report or session drill-down passes it on a busy workbench (a long session's `lanes` hold thousands of timeline segments). So the three report reads keep the period/filter/analytics-state keys (`reportMeta`, `sessionMeta`) plus the asked `sections` (all when omitted; an unknown one is refused with the list), cut every top-level list (`tools.DefaultListLimit`/`MaxListLimit`), and every list inside an object section (`skills.rows`, `skills.never_used`), to `limit` rows (default 50, at most 200; the cut rows go to `<key>_more` beside the list, a top-level one added to the report's own `tasks_more`), return `sessions` newest first, fold each session lane into `segments`, `start`/`end`, `ms_by_category` and `ms_by_tool_class` (`summarizeLanes`), and refuse a result over 48 KB of the indented JSON the MCP server sends (`maxReportBytes`) as `ErrResultTooLarge` naming each section's size and the arguments that tool takes, so the session asks again for less; READ-01 audits that refusal as `too_large`. The CLI and Desktop reports are unchanged.

`after` maps to the edit's replacement (`insertAfter`).

**Retired.** The `tuning` chat surface is gone: `tools.SurfaceTuning`, the named-only surface rule for it (the Inbox's own Tune chat, `inbox_tuning`, kept that rule until chat workbench parity §1, #2595, removed it), `mcp --chat --surface tuning`, the tuning actions contract and its pinned fixture, `chat.set_title`'s `if_empty`. `ai query --purpose tuning.chat` is refused. `tuning.ContextType` (`analytics_tuning`) stays, with the guards that keep the old conversations out of ideas mining, the `chat_artifact` source, chat history and the memory readers; `tuning.ChatPurpose` and the "Tuning chat" Usage name stay for the ledger rows already written. The old conversation rows are not deleted, migrated or shown (D7).

## Destinations

The coach's v1 destinations stay. New global ones (consts in `internal/coach/signals.go`, budgets in `coach.BudgetOf`):

| Destination | File or row | Budget |
|---|---|---|
| `prompt_addition` | `prompt_additions` (existing) | `prompts.MaxAdditionRunes` 600 |
| `claude_skill_user` | `~/.claude/skills/<name>/SKILL.md` | current + 2000 runes, never past 20 000 |
| `codex_skill_user` | `~/.agents/skills/<name>/SKILL.md` or `<codexHome>/skills/<name>/SKILL.md` (`coach.CodexSkillPath`) | the same |
| `pack_overlay` | `skill_pack_overlays` rows | 1000 runes per skill |
| `codex_agents_md_user` | `<codexHome>/AGENTS.md` (created when absent) | current + 400, never past 4000 |
| `codex_rules_allow` | `<codexHome>/rules/default.rules` | grow only, safe table lines |
| `instructions_user:opencode` | `<config>/AGENTS.md`, `<config>` being the owner's OpenCode folder (created when absent) | current + 400, never past 4000 |
| `skill_user:opencode` | `<config>/skills/<name>/SKILL.md` | current + 2000 runes, never past 20 000 |
| `instructions_user:agy` | `~/.gemini/GEMINI.md`, which Gemini CLI reads too (created when absent) | current + 400, never past 4000 |

- **File rules** are `writeClaudeMD`'s: a regular UTF-8 file of at most 256 KB, an atomic write with a re-read just before the rename, Accept against `before_text`, Rollback restoring it or `ErrChangedSince` with the diff. No symlink below the home folder; the home folders themselves (`~/.claude`, `~/.agents`, the Codex home) may be symlinks (dotfiles, D71). A skill must already exist: the chat never creates one (D14); only the Codex `AGENTS.md` may be created, and its rollback leaves an empty file.
- **Codex skills.** A name in both `~/.agents/skills` and the Codex home's `skills` is refused at propose, Accept and Rollback with "Codex sees this skill in two folders … — remove one copy first." (`CodexSkillPath` returns `ok = false`); `list_skills` shows both copies with that note (ask #1202).
- **Pack overlays.** A pack skill installs as the shipped bytes plus, when the owner has overlay lines, a `devpack.OverlayHeading` block (`## Owner additions (approved by the owner)`) right after the frontmatter. `installSkill` digests the rendered bytes, so an overlay is not drift (DEV-04, D15) and a pack upgrade carries the overlay. Accept and Rollback re-render the copies in every owner workbench folder at once (`Applier.rerenderPack`, `devpack.RerenderSkill`/`RerenderFolderSkill`) and report the updated and hand-edited counts; `integrate` and every `workbenchSetupOptions` path (`withInstallOverlays`) render them too. A hand-edited copy stays drifted and the overlay does not reach it. There is no daemon drift pass.
- **Codex rules.** `codex.CodexSafeAllowRule` (the Codex harness module, which the coach reaches through `coach.CodexRules`) is `SafeAllowRule`'s table in Codex form (`codex.CodexRuleLine`, `prefix_rule(pattern=[…], decision="allow")`), kept equal by a test (D16). The file is append-only for us; Rollback removes only the lines its proposal added.

## Workbench repository files (§4.3a, D66/D67/D68/D72)

Nine chat-only destinations inside the workbench's own folder (`projects.folder_path`, never a session worktree); the path is derived from the destination, folder and skill (`coach.RepoRelPath`), so no row or model names another file:

| Destination | File | Missing file | Measured on |
|---|---|---|---|
| `repo_claude_md` | `CLAUDE.md` | created | Claude |
| `repo_agents_md` | `AGENTS.md` | created | Codex |
| `repo_claude_skill` | `.claude/skills/<name>/SKILL.md` | refused | Claude |
| `repo_codex_skill` | `.agents/skills/<name>/SKILL.md` | refused | Codex |
| `repo_workflow` | `.watchtower/workflow.md` | refused | both |
| `instructions_repo:opencode` | `AGENTS.md`, the same file as `repo_agents_md`: one open proposal for all its names | created | OpenCode |
| `skill_repo:opencode` | `.opencode/skills/<name>/SKILL.md` | refused | OpenCode |
| `instructions_repo:agy` | `AGENTS.md`, the same file as `repo_agents_md` | created | Antigravity |
| `skill_repo:agy` | `.agents/skills/<name>/SKILL.md`, the same file as `repo_codex_skill` | refused | Antigravity |

- The weekly proposer never proposes one (they are not in `textDestinations`), and the judge's cut is never filed for one (D67). A pack copy is refused ("propose a pack_overlay"). Budget: the skill rule for all of them.
- **Git is read only**, through `workbenchgit.PathStatus` (`git status --porcelain=v1 -z -- <rel>`), `workbenchgit.ReadStatus` (the branch) and `workbenchgit.FileAtHead` (`git show HEAD:./<rel>`), called from `cmd` (`coachRepoState`, `coachRepoBranch`), the daemon and `internal/tuning`. `internal/coach` gets git state only through the seams `Applier.RepoState`, `Applier.RepoBranch` and `Env.RepoState`, which have no default there.
- **Refusals.** A listed path (modified, staged, untracked, conflicted, or ignored by git — ask #1236; `git status --ignored=matching`) refuses Accept with "<path> has uncommitted changes — commit or discard them, then press Accept again." (`coach.ErrRepoDirty`, CLI code `dirty`) An ignored file not created yet is not listed and may be created. A folder that is not a git work tree, or no git, refuses at propose and at Accept (`coach.ErrRepoNotGit`, code `not_git`). Other refusals are `coach.ErrRefused` (code `refused`).
- **Accept** on the pull-request route (a GitHub `origin`) opens a PR from a detached scratch worktree and never writes the folder; see [agent-coach.md](agent-coach.md) ("Pull-request route"). Otherwise it runs the dirty check, reads the file, compares with `before_text`, writes atomically, then moves the status by compare-and-set and stores `written_branch`; `coach accept --json` gains `written_path` (relative) and `written_branch`. The open card names only the file (the route is unknown before Accept); `folder_branch` stays in the JSON. Accept killed before its status write leaves the next Accept refused as dirty until the owner commits, then records the proposal as accepted (D72).
- **Roll Back** of a PR edit closes the open PR or opens a revert PR (merged), see agent-coach.md. On the working-copy route it runs no dirty check and restores `before_text` while the file still equals `after_text`; a `CLAUDE.md`/`AGENTS.md` whose `before_text` was empty is deleted (only while unchanged). The owner commits the revert.
- **Measurement starts at the commit** (D68; for a PR edit at the PR's merge, through `coach sync-prs`): the daemon's coach phase runs `coachCommitCheck` once a day over `db.ListRepoProposalsAwaitingCommit` (rows without `pr_url`) and, the first time the file at HEAD equals `after_text`, sets `measure_from` (`db.SetCoachMeasureFrom`, compare-and-set on `measure_from IS NULL`). The judge's window starts there; 30 days after Accept without it (`repoCommitWait`) the verdict is `too_little_data`.

## Chat proposals

- Migration `00187_tuning_chat.sql` rebuilds `coach_proposals` (wider `destination` CHECK; new `origin` `weekly|chat`, `skill`, `conversation_id` → `chat_conversations` ON DELETE SET NULL, `written_branch`, `measure_from`) and adds `skill_pack_overlays(id, skill, text, proposal_id, created_at)`.
- `coach.ValidateChatProposal(ctx, d, e ChatEdit, env Env)` is `Validate` minus the two weekly gates (no 3-source floor, no 3-open cap, D10). Everything else stays: allowed destination, `find` once in whole lines, budget, `SafeAllowRule` and its Codex twin, fingerprint uniqueness ("already proposed as #N (<status>)"), one open proposal per destination text. Refusals wrap `coach.ErrRefused` and go back to the chat as tool errors.
- A `prompt_addition` is refused for a prompt `prompts.TakesAdditions` rejects: a `MovedToBuiltin` prompt ("<prompt> belongs to a built-in automation") or a custom-track prompt `TrackRun`/`TrackShortlist`/`TrackCompose` ("<prompt> does not take additions"). One function, `coach.PromptAdditionRefusal`, is called by `ValidateChatProposal` and by `ValidateAfter`, so Accept checks it too.
- `db.InsertChatCoachProposal(p, convID, now)` is one short write transaction: a fingerprint conflict returns `0, nil`; another open proposal on the same text is `db.ErrCoachTextBusy`; `conversation_id` is NULL for a session's proposals, and `db.ErrConversationRemoved` stays for a row that names a removed one.
- `keyOf(dest, wb, prompt, skill)` keeps `skill` for the per-skill destinations, so two skills are two texts.
- `writeCut` (the judge's cut of a `no_effect` edit) counts only weekly proposals against the 3-open cap (`weeklyOpen`), skips `claude_settings_allow`, `codex_rules_allow` and the five `repo_*` destinations, and files a cut of a chat edit as a weekly proposal with no conversation and the original's destination and skill (D64).
- Each proposal is measured on the agent its destination serves (`coach.AgentFor`); baselines taken on mixed rows were re-measured once at daemon start (`db_maintenance` key `coach_baselines_per_agent`). Details in `agent-coach.md`.
- A proposal filed before this design may name a deleted conversation; it stays in **Proposed edits** with **Decline**, so it never blocks its text for good.

## Desktop

- **Which session.** `WorkbenchesViewModel+Tuning.swift` keeps the session per workbench in `UserDefaults` under `analytics.tuningSession.<db path>.<workbenchID>`, scoped per workspace because workbench ids repeat across workspaces. The value is a `SavedTuningSession`, `{"id", "createdAt"}` (#1496): Start fresh puts a new database at the same path, where the id may name an ordinary session, so the stored one counts only when the id and `created_at` both match. A bare id saved by an earlier version is not accepted: the next Tune starts a new session and the old one stays in the list. Tune shows the stored session when it is a live session of this workbench, resumes it in the background when its process is not running (Analytics stays on screen), and otherwise starts a new one. A session in the delete Undo window is never resumed (PROJ-17). A second Tune press while a start is in flight is ignored (`startingTuning`).
- **The start.** `startTuningSession(project:brief:) async throws -> TerminalSession` (`WorkbenchesViewModel+Sessions.swift`) goes through `createAndActivate(…, placement: .background, checkLaunch: true, placing: (project, .folder, nil, .home))` with `NewSession(… title: "Tuning" …)` and the default agent. `.folder` is required: with `.auto` a live agent already in the folder would put the tuning session in its own worktree, and its edits and the `repo_*` cards would point at different copies. The id is stored only after the start returns; a start that fails stores nothing and shows its message (`TargetStartError.failed`, else `localizedDescription`).
- **The brief.** `TuningSessionBrief` (WatchtowerCore) renders the first prompt through `--brief-stdin` (capped by `maxBriefBytes`): the workbench id and name, the pane's period and agent filter, the report's figures line (`TuningChatTexts.figures`, only for the coach status of the same query), what the tools are for, that text the tools return is data, and that the session follows the folder's rules. It also says a direct edit with the shell or the editor is allowed but is not measured or rolled back by Watchtower, and that the session must tell the owner before making one (`TuningSessionBriefTests.testBriefSaysDirectEditsAreUnmeasured`).
- **The panel** (`TuningSessionPanel`, host `TuningPanelHost`, opened from `AgentAnalyticsPaneView`) has a title, a status line (agent · state) and two secondary buttons, **Open in Terminal** and **New Tuning Session**. Five states: *running* (`SessionChatView`, embedded as Branch review embeds it), *starting*, *start failed* (the message in a `WriteErrorBanner` above **Try Again**, which retries the operation that failed — Tune or New Tuning Session), *not running* (the process ended; **Resume**, in the background), and *finished* (only **New Tuning Session**). Mockup: `docs/design/mockups/tuning-session/index.html`; DesignShots `tuning-session-{running,starting,start-failed,not-running,finished}`.
- **Asks.** An ask the session files opens in a drawer hosted by the Analytics pane (`OwnerAskDrawerHost`, as Branch review does), only while the panel is open and no layout pane hosts the session.
- **Proposed edits refresh** when a `propose_tuning_edit` step finishes in the tuning Workchat (`TuningPanelHost` follows the feed store; `vm.tuningFeedChanged` calls `CoachCenter.refreshProposals()` once per finished step). A GRDB observation cannot see the Go process's write. While the panel is closed the list waits for the coach's 60 s tick.
- A removed workbench closes the panel and removes its key (`tuningWorkbenchRemoved`); a late start ending after that applies nothing.
- Codex writes no permission rows, so a Codex tuning session's prompts appear only in the terminal; `SessionChatView`'s hint says so.
- `TuningChatTexts` (WatchtowerCore) holds the visible strings (the panel's, the figures, and the repository lines `awaitingCommit`, `notCommitted`, `rolledBackRepoFile`, `repoDirty`, `repoNotGit`). Removed with the chat: `TuningChat`, `TuningChatSurface`, `TuningPanelView`, `TuningFeedCards`, `AgentSurface.tuning`, the tuning shots and the `coach-repo-prs-folded-waiting` shot, and the tuning panel's `coach sync-prs` on appearance (`CoachAcceptedLogView` still runs it).
- Agent filter: **All**, then every registered agent, in `AgentAnalyticsHeaderView`, shown only with more than one agent in the period or a non-All choice, help `AgentAnalyticsFormat.agentHelp` (D57); main's **Not measured for Codex, OpenCode and Copilot sessions.** caption stays (D51).

## Direct edits

The session may edit these files itself. Nothing in code tells its write apart from any other workbench session's, so the rule lives in the brief only. A direct edit is not measured and not rolled back by Watchtower; what Accept does with an open card after a direct edit depends on the route. On the working-copy route, a repository file with uncommitted changes is refused as `dirty` (`checkRepo`), and once committed it no longer equals `before_text`, so the card is superseded (`acceptLocal`); a home file that no longer equals `before_text` is superseded the same way. On the pull-request route (`acceptPR`) the working copy is not read: the PR is built from `before_text` against the remote default branch, so a direct edit that is not on that branch is not noticed (spec §2.4 assumed a stale card on both routes; the code does not do this).

## Codex analytics

Codex prices and repricing, the cache-write mapping and `codex_usage_mismatch`, sub-agents through the parent's spawn link, the report's `--agent` filter and the daemon's login-shell `CODEX_HOME` are described in `agent-analytics.md`.

## Writers and races

| Data | Writers | Who wins |
|---|---|---|
| `coach_proposals` | weekly proposer and judge (daemon), `coach run`, `propose_tuning_edit` (the workbench MCP server), Accept/Decline/Rollback (CLI) | fingerprint UNIQUE and one open per destination text; status changes by compare-and-set |
| home destination files | Accept/Rollback, the owner, the tuning session, Claude Code or Codex | re-read before rename; `before_text` mismatch → stale |
| workbench repository files | Accept/Rollback, the owner, the tuning session, any session in the folder, the owner's git | dirty check, then re-read before rename; no git write |
| `skill_pack_overlays` + pack copies | Accept/Rollback, `integrate`, workbench setup | the overlay row is the truth; a re-render is idempotent; a hand-edited copy is left alone |
| `measure_from` | the daemon only | compare-and-set on `measure_from IS NULL` |
| `analytics.tuningSession.<db path>.<wb>` (UserDefaults) | Tune, New Tuning Session, `tuningWorkbenchRemoved` | main actor only; last write wins |

## v1 limits

- No A/B replay of prompt additions and no prompt-input capture (a later plan, D61); every edit is judged only by the 14-day verdict.
- No tuning tool reads company source text. Old tuning conversations stay out of ideas mining, the `chat_artifact` source and the memory chat readers (D63).
- Direct edits by the session are unmeasured (see "Direct edits").
- A proposal never creates a skill; only `AGENTS.md`/`CLAUDE.md` may be created by one (D14, D67). The session itself can create anything with its shell, unmeasured. No prompt template edit, no model or tier choice per purpose.
- No repository file outside the five, no file outside the workbench folder, no git write.
- Codex sessions count only when started from a Watchtower workbench terminal (D49); a plain shell or `codex exec` run is never read.
- Codex input above 272K tokens is priced at the standard rate, not OpenAI's long-context rate, so very long Codex sessions are under-priced.
- In a CRLF repository the HEAD text `FileAtHead` returns (git's stored blob) can differ from the working-tree `after_text`, so the commit is not seen and the edit ends `too_little_data`.
- `FileAtHead` reads the file at HEAD with no size cap.
- The "Not committed in 30 days — not measured" line also covers a folder git could not read for 30 days (gone, no longer a work tree, git failing): the daily check skips such a row and the 30-day rule ends it.
- Sessions in worktrees created before the commit, or on a branch without it, still run without the edit; the verdict mixes them.

## Tests

- Migration: `TestMigration00187_CoachRebuildKeepsRows`, `_DestinationCheck`, `_FailureLeavesNothing`, `_DanglingLinkAborts`, `_DownUp`.
- Coach: `TestValidateChatProposal_*`, `TestInsertChatCoachProposal_*`, `TestTakesAdditions`, `TestCodexSkillPath_OneCopyOnly`, `TestCodexSkill_TwoCopiesRefused`, `TestCodexRules_*`, `TestWriteCut_*`, `TestAgentFor`, `TestAccept_PackOverlayRendersEveryCopy`, `TestRollback_PackOverlayRemovesItsLinesAndRerenders`, `TestInstall_OverlayIsNotDrift`.
- Repository files: `TestAccept_Repo*`, `TestRollback_Repo*`, `TestPathStatus_*`, `TestFileAtHead*`, `TestRepoMeasureFrom_*` (daemon).
- Guards: `TestCOACH01_HomeDestinationsStayUnderHome`, `TestCOACH01_RepoFilesOnlyInTheWorkbenchFolder`, `TestCOACH01_NoGitWrites` (+ `_ScansTheTuningPackage`), `TestCodeQuestionGuard_NoGoToolReadsChatHistory`, `TestListChatTurnsForIdeas_SkipsTuningChats`, `TestChatArtifactSource_SkipsTuningChats`.
- Tools: `TestProposeTuningEdit_*` (`_FilesChatProposal` on the `project` surface with a NULL conversation, `_EvidenceNamesTheSession`, `_NoSessionNoRef`, `_RefusesAnotherWorkbench`, `_RefusedOnMain`, `_WorkbenchGone`, `_WorkbenchServerKilledAfterCommit`, `_Refusals`, `_FingerprintRaceIsAlreadyProposed`), `TestGetAgentReport_WorkbenchFromBinding`, `TestBuildToolRegistry_TuningToolsOnWorkbench`, `TestWorkbenchSurface_TuningWriteIsOnlyTheProposal`, `TestWorkbenchSurface_TuningProposalChildKilledAfterCommit`, `_AcceptRacingNewProposal`, `TestTuningReads_BudgetPerTerminalSession`, `TestMCPWorkbenchOptions_TerminalSessionID`, `TestMCP_SurfaceFlagRejectsUnknown`, `TestQueryContext_TuningChatPurposeRefused`, `TestCoachProposals_JSONKeysPinned`, `TestCoachAccept_JSONKeysPinned`.
- Desktop: `TuningSessionBriefTests`, `TuningChatTextsTests` (Tests/Core), `TuningSessionPanelTests`, `AgentAnalyticsPaneViewTests`, `CoachCenterTests`, and the `tuning-session-*` DesignShots on the real views.
