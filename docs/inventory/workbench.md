# Workbench — Behavior Inventory

> Each item below is a **behavioral contract** that must be preserved.
> Modifying or weakening the protecting test requires explicit approval
> from @Vadym.
>
> AI assistant: when working in `internal/db/workbenches.go`,
> `workbench_comments.go`, `workbench_board.go`, the `project_id` exclusions in
> the targets readers, `internal/tools/workbench*.go`, `cmd/workbench*.go`,
> `cmd/integrate_workbench.go`, `internal/devpack/workbench*.go`,
> `internal/gitbin/`, `internal/workbenchgit/`, `internal/sessionreport/`,
> `internal/sessioncleanup/`, `internal/sessionhost/`, `WatchtowerDesktop/Sources/Services/SessionHost/`, `WatchtowerDesktop/Sources/Services/{TerminalCenter,PalettedTerminalView}.swift`, or
> `WatchtowerDesktop/Sources/**/Workbench*`,
> `WatchtowerDesktop/Sources/WatchtowerCore/Services/{PendingSessionDeletes,SessionDeletePolicy}.swift`,
> `WatchtowerDesktop/Sources/Services/SessionCleanupCenter.swift`,
> `WatchtowerDesktop/Sources/WatchtowerCore/{Models/SessionCleanup,Services/SessionCleanupPresentation}.swift`,
> `WatchtowerDesktop/Sources/Views/Workbench/{Cleanup/CleanupScreenView,SessionDeleteConfirmSheet,SessionReportCleanupSection}.swift`, read this file first. Any proposed change that would break a guard test or
> remove a contract must be raised as a question before touching code.

A workbench is a folder with a board of targets, owner↔agent target
comments and the agent's asks to the owner (`owner_asks`, PROJ-12/13),
worked on by Claude Code — or, since 2026-10-12, Codex CLI (board #399, see the
changelog) — through
`watchtower mcp --workbench N` (DEV-06 in `dev-surface.md`), a workbench skill,
a `SessionStart` hook (the brief), a `Stop` hook (the board drift check, PROJ-07),
the session state hooks (PROJ-11) and the ask guard (a `Stop` command hook
that reads whether the owner is in the session — a prompt hook until
2026-10-11 — and a `PreToolUse` block of `AskUserQuestion`, PROJ-13). Each Desktop terminal session
has a report of its own work, and the agent marks it finished with
`finish_session` (PROJ-14); before it finishes, the agent removes the
worktrees and branches its session left with `watchtower workbench cleanup`,
which never removes unsaved, unpushed, in-use or someone else's work
(PROJ-18). Design:
`docs/superpowers/specs/2026-09-29-project-board-poc-design.md`; owner asks:
`docs/superpowers/specs/2026-10-03-workbench-owner-asks-design.md`; session
report and states: `docs/superpowers/specs/2026-10-03-workbench-session-report-design.md`; board
archive: `docs/superpowers/specs/2026-10-04-workbench-board-archive-design.md`; owner
asks v2 (levels, presence, Quick asks, asks for other clients):
`docs/superpowers/specs/2026-10-10-owner-asks-v2-design.md`; Codex as a Workbench agent:
`docs/superpowers/specs/2026-10-12-codex-workbench-agent-design.md` (§15: what shipped); session
cleanup: `docs/superpowers/specs/2026-10-12-session-cleanup-design.md`.

**Naming (2026-10-02):** this feature was called *Projects* until the
Workbench rename (`docs/superpowers/specs/2026-10-02-workbench-rename-design.md`).
The contracts keep their `PROJ-NN` ids and their meaning, and the guard tests
keep their `TestProjNN_…`/`testProjNN_…` names (only their files moved).
Storage and wire keep `project`: the `projects`/`project_*` tables, the
`project_id` columns, DB values such as `custom_label='project'`, the kb
source `project_doc`, `<workspace>/project_files/`, the `projects.*`
UserDefaults keys and every CLI `--json` key. The legacy aliases
(`watchtower project …`, `--project N`, the old tool names under
`mcp --project N`) were removed on 2026-10-15: a folder set up before the
rename and never resynced no longer runs its old hooks or its
`watchtower-project` server until a resync (the Desktop's Repair) migrates
it. Since 2026-10-16 (ask #312) the old spellings reach only a tombstone,
never the aliases: the hidden `watchtower project …` command reads no config
or database and always exits 0 — `project brief` prints one stdout line asking
the agent to have the owner run Repair install (with `watchtower workbench
resync N` when the argv names N), every other `project …` (the Stop hook's
`project check --project N --stop-hook` included) prints nothing on stdout
and that line on stderr — and `mcp --project N` (a hidden flag) fails with
the same line, binding and serving nothing. What stays is the cleanup of such a folder (resync and removal take its
old hooks, skill, registration and exclude lines, PROJ-02/04) and the
read-only old→new tool name map for stored `agent_actions` rows (DEV-06); see
`docs/features/workbench.md`, 'What is still named "project"'.

**Module:** `internal/db/{workbenches,workbench_comments,workbench_board}.go` +
`internal/tools/{workbenches,workbench_targets,workbench_docs,workbench_asks,workbench_finish,workbench_images,workbench_scope,workbench_names}.go` +
`internal/db/workbench_images.go` + `internal/workbenchfiles/` +
`internal/asks/` + `internal/db/owner_asks.go` + `internal/db/migrations/00100_owner_asks.sql` + `internal/kb/{fileset,source_workbench}.go` +
`cmd/{workbench,workbench_brief,workbench_brief_session,workbench_check,workbench_askguard,workbench_askguard_stop,workbench_asks_cli,workbench_escalate,workbench_session_state,workbench_flags,integrate_workbench,project_tombstone}.go` + `internal/devpack/{workbench,workbench_settings}.go` + `internal/devpack/askguard_classifier.md` + `internal/devpack/testdata/askguard_prompt_v{1,2,3}.md` +
`internal/db/owner_presence.go` + `internal/db/migrations/00107_owner_asks_v2.sql` + `internal/workbenchdocs/` + `internal/workbenchcheck/` +
`internal/db/terminal_sessions.go` + `internal/db/migrations/00098_terminal_session_agent_state.sql` +
`internal/db/session_report.go` + `internal/db/migrations/00101_workbench_session_report.sql` +
`internal/db/workbench_archive_reads.go` + `internal/db/migrations/00103_workbench_board_archive.sql` + `internal/tools/workbench_board.go` +
`internal/sessionreport/` + `cmd/workbench_session_report.go` +
`WatchtowerDesktop/Sources/Views/Workbench/` + `WatchtowerDesktop/Sources/Services/SessionAgentStateCenter.swift` +
`WatchtowerDesktop/Sources/WatchtowerCore/{Models/SessionAgentStatus,Services/SessionAgentNoticePolicy}.swift` +
`WatchtowerDesktop/Sources/WatchtowerCore/{Models/SessionReport,Services/SessionStatePresentation,Services/SessionSwitcherPresentation,Services/SessionReportPresentation}.swift` +
`WatchtowerDesktop/Sources/WatchtowerCore/{Models/OwnerAsk,Database/Queries/OwnerAskQueries,Services/OwnerAsk*}.swift` +
`WatchtowerDesktop/Sources/ViewModels/OwnerAsksViewModel.swift` + `WatchtowerDesktop/Sources/Services/SessionLineDelivery.swift` +
`internal/hub/actions/handlers/session_input.go` + `internal/sessionstart/` + `WatchtowerDesktop/Sources/Services/SessionControl.swift` (PROJ-16) +
`WatchtowerDesktop/Sources/WatchtowerCore/{Services/OwnerPresencePolicy,Services/ChatQuestionEscalationPolicy,Models/ChatQuestionEscalationResult,Database/Queries/OwnerPresenceQueries}.swift` +
`WatchtowerDesktop/Sources/Services/{OwnerPresenceCenter,ChatQuestionEscalator}.swift` +
`internal/agentkind/` + `internal/db/migrations/00109_terminal_sessions_codex.sql` + `internal/harness/codex/appserver.go` +
`internal/harness/codex/{workbench_hooks,workbench_install}.go` + `internal/harness/codex/rollout_owner.go` +
`cmd/{workbench_hook_input,workbench_hook_row,workbench_launch_args}.go` +
`WatchtowerDesktop/Sources/WatchtowerCore/{Models/AgentKind,Services/AgentInputProfile,Services/CodexRollout,Services/AgentChoicePresentation}.swift` +
`internal/workbenchgit/folder.go` + `internal/db/migrations/00110_terminal_session_cwd.sql` +
`WatchtowerDesktop/Sources/WatchtowerCore/{Models/SessionPlace,Models/CodeRoot,Services/SessionPlacePresentation,Services/CodeRootPolicy}.swift` +
`WatchtowerDesktop/Sources/Services/SessionPlaceCenter.swift` +
`internal/sessioncleanup/` + `cmd/workbench_cleanup.go` + `internal/db/terminal_session_worktrees.go` +
`internal/db/migrations/00111_session_cleanup.sql` + `internal/devpack/workbench_cleanup_permission.go` +
`WatchtowerDesktop/Sources/Services/SessionCleanupCenter.swift` +
`WatchtowerDesktop/Sources/WatchtowerCore/{Models/SessionCleanup,Services/SessionCleanupPresentation}.swift` +
`WatchtowerDesktop/Sources/ViewModels/WorkbenchesViewModel+SessionCleanup.swift` + `WatchtowerDesktop/Sources/ViewModels/WorkbenchesViewModel+CleanupSweep.swift` + `WatchtowerDesktop/Sources/WatchtowerCore/Services/CleanupScreenModel.swift` +
`internal/workbenchfolders/` + `internal/db/migrations/00209_multi_folder_workbench.sql` + `cmd/{workbench_folder,workbench_folder_answer,workbench_merge,workbench_message,workbench_outside_touch}.go` + `internal/sessionstart/install_backstop.go` +
`internal/sessionmsg/` (incl. `delivery/`) + `internal/sessionline/` + `internal/daemon/session_messages.go` + `internal/tools/{workbench_messages,workbench_sessions,workbench_folder_suggest}.go` (PROJ-23, PROJ-24) +
`cmd/workbench_folder_automations.go` + `internal/workbenchgit/automations.go` + `internal/devpack/workbench_settings.go` (`EnsureGitExclude`/`RemoveGitExclude`/`HasOwnGitExclude`) (PROJ-25) +
`internal/agentbus/` + `internal/db/migrations/{00236_agent_bus,00237_terminal_launch_gen}.sql` + `internal/tools/{workbench_channels,workbench_claims}.go` + `cmd/{workbench_claim,workbench_channel,workbench_wakes}.go` + `cmd/workbench_brief.go` (the channel hint) + `internal/sessionstart/resume.go` + `internal/sessionmsg/delivery/wake.go` (PROJ-23, PROJ-26)
**Last full audit:** 2026-09-29

## PROJ-01 — workbench targets never reach a non-board reader

**Status:** Enforced (Go and Desktop; the Desktop half landed with Task 20)

**Observable:** A target with `project_id` set lives only on its workbench's
board. Every non-board Go reader filters `project_id IS NULL`: `GetTargets` by
default (`TargetFilter.WorkbenchID == 0`), `GetTargetsNeedingNextStep`,
`GetTargetsForBriefing`, `GetTargetCounts`, `NotifyDueTargets`,
`ListCatchupTargets`, `ListTargetsForMirror`, `internal/dayplan/gather.go`,
`internal/db/channel_stats.go`, and the extract/dedup snapshots in
`internal/targets/pipeline.go`; `nextstep.go`'s single-target path skips a
workbench target. The registry's `list_targets`/`get_target` return a workbench
target only inside that workbench's own session (`watchtower mcp --workbench N`);
any other session is told `no target with id N`.

*Note (2026-10-15, amended 2026-10-19, no contract change):* the Desktop's Home
targets now come from `HomeFeedQueries` (the feed: overdue and due today only),
which filters `project_id IS NULL` as well, guarded by
`testProj01_FeedNeverReturnsAProjectTarget`. `TargetQueries.homeSummary`
(2026-10-15's "My targets" read) is no longer Home's read but stays and stays
guarded by `testProj01_HomeSummaryNeverReturnsAProjectTarget`.

*Note (2026-10-25, images and links become knowledge, asks #576/#590/#594; contract extended):*
a workbench target image gets a machine description (`media_items` of
parent kind `target`, recorded by an insert trigger, described by the daemon's
media pass). It reaches an agent only through `get_target` (`description`
next to the image's `path`, labelled as data) and so follows the same session
scope; it is never indexed (`kb.MediaParentRef` gives target items no
document) and no other reader reads it. Guards added:
`internal/tools/targets_read_test.go::TestGetTarget_ImageDescription`,
`internal/db/workbench_images_test.go::TestListWorkbenchTargetImages_Description`,
`internal/kb/media_test.go::TestKB_OwnerUploadMediaNeverIndexed`.

*Note (2026-12-04, chat workbench parity, asks #2068/#2069/#2078; no contract change):*
the chats now get the workbench tools (`workbench_board`, `update_target`,
`create_targets` and the rest), which are board readers and writers, bound
to the chat's workbench or named by `workbench_id` — see DEV-06's "workbench
tools in chats" paragraph (`docs/inventory/dev-surface.md`). `list_targets`
and `get_target` keep the scope above in a chat: the registry clears the
chat's workbench for every tool but the workbench tools.

*Note (2026-12-04, owner decision ask #2118 — "Да, только своего
воркбенча"; contract extended, no guard relaxed):* the second half of the
previous note is superseded. A chat bound to workbench W (its context names
W, `tools.ResolveChatWorkbench`, re-read on every call) reads `list_targets`
and `get_target` as W's own session does: W's targets only; another
workbench's target and a personal one read "no target with id N", as in W's
session. An unbound chat keeps the non-board scope above. A resolver read
error fails the call (never the wider unbound scope); a chat whose workbench
was deleted falls back to none, and a target chat whose target a merge moved
follows it to the surviving bench (the resolver reads `targets.project_id`).
Mechanism: `Tool.seesChatWorkbench` keeps the binding's workbench for these
reads in `workbenchArgOf`. Readers touched: `list_targets`, `get_target`
(and PROJ-08's `search_knowledge`, `get_knowledge_document`); no writer.
Guards extended: `TestProj01_TargetReadsFollowTheSessionScope` (bound and
unbound chats on every chat surface); added
`TestChatBinding_TargetReadsSeeOnlyTheBoundWorkbench`,
`TestChatBinding_TargetReadsFollowTheResolverAndFailClosed` (replacing Task
2's `TestChatBinding_OtherToolsKeepTheUnboundScope`, which pinned the
superseded scope).

**Why locked:** Owner decision D4. An agent decomposes a plan into dozens of
sub-targets; letting them into the Targets tab, the day plan, next-step,
Catch-Up, memory mirrors or the inbox overdue notification would flood every
personal surface with the agent's own bookkeeping — and spend next-step AI
calls on it.

**Test guards:**
- `internal/db` — `TestProj01_ProjectTargetsNeverReachNonBoardReaders` (Task 3)
- `internal/tools/workbenches_test.go::TestProj01_TargetReadsFollowTheSessionScope`
- `WatchtowerDesktop/Tests/Core/WorkbenchTargetExclusionTests.swift::testProj01_HomeSummaryNeverReturnsAProjectTarget` (Home, 2026-10-15)
- `WatchtowerDesktop/Tests/Core/HomeFeedQueriesTests.swift::testProj01_FeedNeverReturnsAProjectTarget` (Home feed, 2026-10-19)
- `internal/chatengine/mac_guards_test.go::TestProj01_EntitySearchNeverOffersAProjectTarget` (the chat's `@` and project-source pickers, which search through the engine since unified chat T8, 2026-11-16; it replaces the Swift `testProj01_MentionPickerNeverOffersAProjectTarget`)

**Locked since:** 2026-09-29

## PROJ-02 — delete leaves nothing

**Status:** Enforced (amended 2026-10-11 for the owner's presence row, owner approved in ask #148, board #395; amended 2026-10-12 for the Codex part, owner approved with the Codex design spec in ask #189, board #399; amended 2026-10-14 for links leaving the folder, owner approved in ask #118, target 156; amended 2026-10-14 for the session cleanup, owner approved 2026-10-12 in ask #193, board #535; amended 2026-10-15 for agent analytics, owner approved in ask #153, board #297; amended 2026-10-15 for the methodology preset, board #266; amended 2026-10-18 for agent analytics moving to `agentlog.db`, owner approved in ask #350, board #849; amended 2026-11-06 for the `PreToolUse` and `PostToolUseFailure` state entries, owner approved in ask #525, board #988)

**Observable:** `watchtower workbench delete N` first (since 2026-12-02, ask
#2028) removes the workbench's own spare worktree, if it has one (see the
spare paragraph below), then runs the folder removal
(`workbenchRemoveInstall`, wired to `devpack.RemoveWorkbench`: the
`watchtower-workbench` skill, our hook entries — `SessionStart`, `Stop` and,
since 2026-10-03, the session state entries under `UserPromptSubmit`,
`Notification`, `PostToolUse` and `StopFailure` (PROJ-11; since 2026-11-06
also `PreToolUse`, its own `"*"` group, and `PostToolUseFailure`) and the two ask
guard entries — the `Stop` command hook (a prompt hook until 2026-10-11;
a leftover marker prompt of the workbench goes too) and the `PreToolUse`
command hook matched to `AskUserQuestion` (PROJ-13) — the local
`watchtower-workbench` MCP registration and the `.git/info/exclude` lines
Watchtower added) — a removal failure is reported and the delete still
happens — then deletes the workbench row, which removes every workbench target,
source, owner ask, comment, target-image row and terminal session row
— and with the sessions their target links (`terminal_session_targets`,
since 2026-10-03), plus the workbench's PR cache (`workbench_pr_states`) —
in the same transaction (`db.DeleteWorkbench`, `ON DELETE CASCADE` from `projects`)
together with its folder files' search index entries (`kb_documents`/`kb_chunks`
of source `project_doc` for that workbench, PROJ-08) and, since 2026-10-04,
its code questions (`chat_conversations` of context type `code_question`
whose `context_id` starts with `<id>:`, the prefix matched exactly, with
their messages and search rows by cascade); since 2026-10-11 the owner's
presence row (`owner_presence`, migration `00107`) that names one of its
sessions is left in no session (`session_id` NULL by `ON DELETE SET NULL`),
so it never points at a gone row. It then removes
the workbench's stored image copies (`<workspace>/project_files/<id>/`,
`workbenchfiles.Store.RemoveWorkbench`; a failure is reported as `files_ok:
false` and never undoes the delete). Deleting one workbench target
(`watchtower targets delete`) removes the stored copies no other target of
the workbench still names; `update_target`'s `remove_image_ids` does the same
for a detached image. A Claude Code
session still connected answers `workbench N no longer exists` on every tool
(DEV-06). The folder's files themselves are the owner's and stay in the
folder. An exclude line is removed only when its path is gone — a skill the
owner edited (kept, PROJ-04) or a settings file holding the owner's own keys
keeps its line, so removal never surfaces an owner file in `git status`.
The removal also takes away the pre-rename setup (since 2026-10-02; the CLI
no longer serves those names since 2026-10-15, but the cleanup stays): a
folder set up before the Workbench rename and never resynced loses its legacy
`project brief --project N`/`project check --project N` hook entries, its
`watchtower-project` skill (through the same DEV-04 rule, so an edited copy
stays, PROJ-04), its `watchtower-project` registration and their exclude
lines, exactly as a current folder does. Since 2026-10-12 (board #399) the
removal also takes out the Codex part when the folder exists
(`codex.RemoveCodex`): our un-edited `.agents/skills/watchtower-workbench/`
copy (`.agents/skills` and `.agents` once empty), its exclude line, and our
entries in a `.codex` hook file codex's import copied (PROJ-04). It never
touches the hook trust entries in `~/.codex/config.toml`: one trust key per
event covers every folder, so they stay (harmless once no workbench uses
them). The codex rows go with the workbench like every terminal session row.
Since 2026-10-14 (board #535, PROJ-18) the folder removal also deletes our
cleanup allow rule (`devpack.RemoveCleanupPermission`: every
`permissions.allow` string of ours, PROJ-04 — the owner's allow and deny
entries stay, and a `permissions` object left empty is dropped), and the
row delete removes each session's worktree ledger
(`terminal_session_worktrees`, migration `00111`) by `ON DELETE CASCADE`
from `terminal_sessions`, with its `cleanup_result`/`cleanup_at` on the row
itself. The worktrees and branches a cleanup removed are not brought back
by anything; a workbench delete runs no sweep of the repository (only the placed sessions' own cleanup below).
Since 2026-12-02 (instant session start, #2544; **owner approved in ask #2028**) the delete also removes **the workbench's own spare worktree**: `spare-<id>` on `wt/spare-<id>`, which Watchtower made ahead for that workbench and which is never a session's work. The order is exact: the spare first, then the folder removal above, then the row delete, all under the folder lock; the workbench's **placement lock** is taken before the placed sessions' cleanup and released only after the row is gone (no start of the workbench can place a worktree in between), so a spare prep that takes it afterwards finds the workbench missing and marks nothing ready (a lock not taken within 60 s is a note and the delete goes on). The spare goes first so that the shared exclude lines still hide its own install files (else a clean spare reads as dirty and stays). `removeWorkbenchSpare` calls `workbenchgit.DeleteSpare` (not `RepairSpare` directly): only a checkout of `wt/spare-<id>` counts as the spare (a lock reason is not ownership), `git worktree remove` without force, a missing directory drops only that spare's own registration (never `worktree prune`), a tree whose HEAD commit is found in no other ref is kept, and the branch is deleted only when its tip is reachable from another ref. It is still no sweep: no other worktree is looked at. A spare with modified, untracked or ignored work, or one a session row holds, is kept (its branch too) and listed in `kept_worktrees`; every note about it also reaches the Desktop in `cleanup_notes`. An interruption after the spare step leaves a live workbench without a spare (the next prep rebuilds it); a failed row delete leaves the installs already removed, as before.
Agent analytics rows live outside `watchtower.db`, in `agentlog.db` next to it (board #849; before that, `agent_log_sessions`/`agent_log_events` of migration `00116` in `watchtower.db`), so, once the one-time move out of `watchtower.db` has run, a workbench delete leaves no row of it in `watchtower.db` without an exception. The analytics rows themselves are untouched by the delete: they outlive the workbench (its id is never reused, so they simply stop being queried) and are adopted by a workbench later created on the same folder — guarded by `internal/agentlogdb/agent_log_test.go::TestAgentLog_SurvivesWorkbenchDeleteAndIsAdopted` (AGENTLOG-03).
*2026-10-14 (board #229, asks #122/#124):* deleting a workbench
first runs the session cleanup (PROJ-18) for every placed session's
worktree and `wt/` branch; a worktree the cleanup keeps stays on disk
and is listed in `kept_worktrees`; every placed session's local MCP entry
is unregistered — a removed worktree's and a kept one's alike (a kept
worktree's files stay).

**Exception (owner approved 2026-10-14, ask #118, target 156):** a file or
directory the removal would write or remove through that is a symlink
leaving the folder (`settings.local.json`, `.claude`, `.claude/skills`, a
`.codex` hook file, `.agents/skills`) is refused (PROJ-04), so what
Watchtower put there stays. The delete still completes, and the CLI
(stderr, and `--json`'s `removal_hints`) and the Desktop's delete warning
(`WorkbenchDeleted.cleanupWarning`) name the exact outside file and what to
remove by hand — "Watchtower's hooks stay in <file> — remove the entries
marked watchtower by hand" (or the skill's directory to remove);
`devpack.OutsideFolderHints`, only for an outside path that exists.
`removal_error` then carries only the other failures
(`devpack.WithoutHinted`), so an unrelated cleanup failure is still shown
beside the hints. `integrate remove --workbench N` and
`integrate codex --remove` print the same lines under their problems.

Since 2026-10-15 (board #266) the folder removal and the Codex removal also take out our un-edited `watchtower-flow` preset and its exclude lines; an edited copy stays with its line (PROJ-04).

**Why locked:** Owner decision D7. A half-deleted workbench — orphan targets, a
hook that briefs about a workbench that no longer exists, an MCP server
registered against a dead id — is worse than no workbench at all, and the owner
must be able to undo the whole feature for a folder in one step.

**Test guards:**
- `internal/db/workbenches_test.go::TestProj02_DeleteProjectLeavesNoRows` (owner asks included — an open one bound to a session and a target, an answered one — while another workbench's ask survives; no `terminal_session_targets` or `workbench_pr_states` row of it is left, another workbench's PR cache row survives; its code questions and their messages and search rows are gone, another workbench's question and a main-chat row with the same `context_id` survive; since 2026-10-11 a presence row on one of its sessions is left with `session_id` NULL; since 2026-10-14, board #535, no `terminal_session_worktrees` row of its sessions is left while another workbench's session's ledger row survives; from 2026-10-15, board #297, to 2026-10-18 it also asserted that an agent analytics session of it survived with `project_id` NULL; since 2026-10-18, board #849, owner approved in ask #350, analytics rows no longer live in `watchtower.db`, so that seeding and its two assertions left this test and the guarantee is guarded by `TestAgentLog_SurvivesWorkbenchDeleteAndIsAdopted` in `internal/agentlogdb` — no other assertion relaxed)
- `cmd/workbench_cleanup_test.go::TestWorkbenchDelete_CleansPlacedWorktreesKeepsDirtyOnes` (2026-10-14, board #229)
- `cmd/workbench_cleanup_test.go::TestWorkbenchDelete_KeepsAWorktreeThePlanDoesNotList` (2026-10-14, board #229: a kept worktree stays on disk, is listed in `kept_worktrees`, and its local MCP entry is unregistered)
- `cmd/workbench_cleanup_test.go::TestSPARE06_WorkbenchDeleteRemovesItsSpare` (2026-12-02, ask #2028: a delete removes the workbench's ready spare and its branch and no other workbench's spare; a dirty spare, or one a session row holds, stays and is named in `kept_worktrees`); with `internal/sessioncleanup/spare_test.go::TestSPARE05_ReadySpareSurvivesCleanup` (the repository pass and a session's cleanup keep a ready spare; the sweep lists it as origin `spare`, kept)
- `internal/db/workbenches_test.go::TestProj02_DeleteRemovesAutomationRows` (2026-10-16, automations P5: the workbench's automations, their runs, steps, state and outputs, and its owner asks go with it; another workbench's stay; the recipe files in the folder are untouched)
- `cmd/workbench_images_test.go::TestProj02_ProjectDeleteRemovesStoredTargetImages`
- `cmd/workbench_images_test.go::TestProj02_TargetDeleteDiscardsItsUnsharedImages`
- `internal/tools/registry_workbench_test.go::TestProjectBinding_DeletedProjectAnswersNoLongerExists`
- `internal/mcp/workbench_test.go::TestProjectMode_DeletedProjectEveryToolAnswersNoLongerExists`
- `internal/devpack/workbench_test.go::TestProj02_RemoveProjectLeavesNothingInstalled` (the fixture asserts every hook, the state hooks and both ask guard hooks included, is installed before the removal; since 2026-10-14, board #535, the fixture also asserts the cleanup allow rule is installed, and the status reads `CleanupPermission` false after the removal — assertions added, none relaxed)
- `internal/devpack/workbench_test.go::TestProj02_RemoveProjectLeavesGitStatusClean`
- `internal/devpack/workbench_test.go::TestProj02_RemoveProjectKeepsOwnerSettingsButDropsOurHook` (two owner `PreToolUse` groups — an `AskUserQuestion` command and a `Bash` prompt hook — come back exactly the owner's)
- `cmd/integrate_workbench_test.go::TestProj02_ProjectDeleteRunsTheFolderRemoval`
- `cmd/workbench_check_test.go::TestProj02_ProjectDeleteLeavesNoHookOfTheProject` (no hook of the deleted workbench — brief, drift check, session state or ask guard — survives in `settings.local.json`; the owner's own `Stop`, `UserPromptSubmit` and `PreToolUse` hooks and keys do)
- `internal/devpack/workbench_legacy_test.go::TestProj02_RemoveLegacyFolderLeavesNothingInstalled` (a never-resynced pre-rename folder: legacy hooks, skill, registration and exclude lines gone, `git status` clean, `integrate status` reports nothing installed)
- `cmd/workbench_delete_outside_test.go::TestProj02_DeleteWithASettingsLinkOutsideNamesTheLeftoverHooks` (since 2026-10-14, ask #118: the delete completes, `removal_ok` false, `removal_hints` and stderr name the outside file, which stays byte-identical); supporting: `internal/devpack/skill_symlink_test.go::TestOutsideFolderHints_NameTheLeftovers`, Desktop `WorkbenchCLITests.testDeleteWarningNamesTheFileLinkedOutside`
- Session cleanup (2026-10-14, board #535): the ledger half is in `TestProj02_DeleteProjectLeavesNoRows` above; supporting `internal/db/session_cleanup_migration_test.go::TestMigrationSessionCleanup_LedgerCascadesWithTheSession` (a session delete leaves no ledger row), `internal/devpack/workbench_cleanup_permission_test.go::TestCleanupPermission_RemoveLeavesNoFileOrOnlyTheOwners`
- Codex (2026-10-12, board #399): `cmd/integrate_workbench_test.go::TestProj02_WorkbenchDeleteRemovesTheCodexSkill`; supporting: `internal/harness/codex/workbench_install_test.go` (`TestRemoveCodex_RemovesSkillExcludeAndNeverTrust`, `TestRemoveCodex_KeepsAnEditedSkillAndItsExcludeLine`)
- `internal/devpack/workbench_methodology_test.go::TestProj02_RemoveTakesOurPresetAndKeepsAnEditedOne` (2026-10-15)
- Multi-folder workbench (2026-11-18, board #2003, spec `docs/superpowers/specs/2026-11-18-multi-folder-workbench-design.md` §6.7, owner approved with the spec): the removal also takes out the outside-bench `PostToolUse` entry (`workbench outside-touch --workbench N`, its own matcher group) — `internal/devpack/workbench_outside_touch_test.go::TestProj02_RemoveDropsTheOutsideTouchHook` (the owner's `PostToolUse` group comes back exactly; `HasOutsideTouchHook` false)
- Multi-folder workbench (2026-11-18, board #2003, asks #1545/#1569) — `cmd/workbench_folder_test.go::TestProj02_DeleteRemovesEveryFolderInstall` (delete uninstalls from every folder of the bench); `internal/db/workbenches_test.go::TestProj02_DeleteProjectLeavesNoRows` now also plants a second `workbench_folders` row, a `workbench_folder_declines` row and a `session_messages` row and counts them gone; the one-folder removal: `cmd/workbench_folder_test.go::TestProj24_RemoveTouchesNothingButTheInstall` (PROJ-24)
- `internal/db/wipe_llm_test.go::TestWipeLLMDataPreservesProjectTargets` ("Wipe LLM data" spares project targets and their comments; the Desktop runs `watchtower db wipe-llm` since 2026-11-17, and the Swift guard of the same name moved here with its assertions)
- Agent browser (2026-12-13, board #2816; moved to WebKit by #3215, see the changelog): `cmd/browser_test.go::TestPROJ02_UninstallKeepsTheBrowserEntryWhileAPlaceIsLive` and `TestPROJ02_WorkbenchDeleteRemovesTheBrowserEntry` (the folder removal takes that folder's own `watchtower-browser` skill and `Bash('<bin>' browser:*)` allow line and nothing in another folder; another live folder keeps its own, so the removal no longer waits on a shared place; the test names are the old guard's and stay); supporting `cmd/browser_test.go::TestBrowserMergeKeepsTheEntry`. The folder removal and the workbench delete also remove the old `watchtower-browser` MCP entry of the Chrome engine when it is ours, even if another folder shares the place (`TestWorkbenchRemoveTakesTheOldBrowserMCPEntry`)

**Locked since:** 2026-09-29

*2026-11-18 amendment (multi-folder workbench, spec `docs/superpowers/specs/2026-11-18-multi-folder-workbench-design.md` §6.3, §6.14, §8; **owner approved in ask #1545**):* "delete leaves nothing" extends to every folder of the bench — Delete uninstalls Watchtower from each folder and cleans up sessions across folders, and the rows of migration `00209` go with the workbench (`workbench_folders`, `workbench_folder_declines`, `session_messages` by `ON DELETE CASCADE`; `session_outside_touches` with its session). Removing one folder from the bench (`workbench folder remove`) leaves nothing of Watchtower in that folder (its install, the outside-touch hook entry and its documents in the index) and touches nothing else in it (PROJ-24); the folder's row stays with `removed_at` so targets and sessions can say "folder removed".

## PROJ-03 — the Desktop never writes a workbench document behind anyone's back

**Status:** Enforced (amended 2026-10-02 — the code viewer may write the owner's own edits, never over a newer version; amended 2026-10-03 — the document view is gone with attached documents; amended 2026-10-12 to the session's worktree, owner approved in ask #188, board #568; amended 2026-10-16 — Watchtower writes automation recipes in `.watchtower/automations/` only on the owner's Save or Approve, owner approved in ask #272; amended 2026-10-16 — and on the owner's template install, owner approved in ask #188 (2026-10-16, install-template))

**Observable:** The Desktop writes files of the workbench folder only through
the code viewer — the owner's own actions there: the Files pane editor's saves
under the 2026-10-02 rule below (never over a version it has not seen), and the
FILES tree's create, rename/move and Move to Trash (the sessions panel's FILES
section, `WorkbenchFilesSection`; see
`docs/features/workbench-code-viewer.md`). No workbench MCP tool writes a file in the
workbench folder: `ask_owner` only resolves and reads its `doc_path`
(`tools.ResolveWorkbenchDocumentPath`, then a read through `os.OpenRoot` on
the folder) into the ask's `doc_snapshot`, `get_ask`, `list_asks` and
`withdraw_ask` touch only `owner_asks` rows, and a target image is copied
*out* of wherever it is into Watchtower's own workspace directory
(`project_files/`), never into the folder.

**Amended 2026-10-02 (board #234, owner decision in the code-viewer review):**
the Files pane's editor writes a file of the workbench folder — an attached
document included — only with the owner's own typed edits, and never over a
version it has not seen: every save re-reads the disk and refuses when the
file changed, was deleted or no longer reads as text since the edits began
(`CodeFileBuffer.saveNow`), an edit typed before a disk reload reached the page
counts as a conflict, and the owner then picks Reload from disk or Keep mine
(Write it back for a file deleted under the edits — Cmd+S does the same, an
explicit save; Write mine over it for a version that no longer reads as
text). The autosave never takes any of these choices by itself.
The document view, its comments and every workbench tool still never write
the file.

**Amended 2026-10-03 (owner asks, spec
`docs/superpowers/specs/2026-10-03-workbench-owner-asks-design.md` §9,
approved by the owner):** the Desktop document view, its comments and their
re-anchoring are removed with attached documents; the contract is the Files
pane rule above plus "no workbench tool writes the folder".

**Amendment 2026-10-03 (owner-approved; code questions,
spec `docs/superpowers/specs/2026-10-02-code-navigation-design.md` §9.2,
ruling R47):** besides the owner's typed edits, the editor writes text the
owner explicitly applies from a code-question suggestion (**Apply** in the
popover at the selection): one undoable edit in the editor page, refused
while the buffer has a problem with its disk version or when the selected
text changed since the question, then the same base-revision, autosave and
conflict path as a typed edit. The assistant never writes a file itself.

**Amended 2026-10-12 (board #565/#568, owner approved 2026-10-12, ask #188):**
the code viewer works on the root the page's session is in — the workbench
folder, or a git worktree of its repository (PROJ-10's `--folder` rule; a
worktree root only for a place Go read in that worktree, not stale, whose
folder exists, taken from Go's `folder_root`; anything else is the workbench
folder) — and the FILES tree's operations and the Files pane's saves write
files of that root under the rules above. Each root has its own tabs and
buffers (a root is keyed by its lexically standardized path, never
symlink-resolved; the main folder's tabs key is unchanged); a buffer writes
only to the file it was opened from, so switching sessions never moves an
edit, typed or unsent, into another worktree or the main folder: the page's
unsent edits are handed to the old root's buffers before the new root's tabs
show. An unsaved buffer is never written into a removed worktree: once a
root's worktree is found removed, its buffers never write again (locked for
the app session, their unsaved edits offered to copy or discard) and its tree
operations are refused while the root stays removed — a folder reappearing at
that path does not unlock them. A worktree recreated at that path that the
session's place resolves to shows again with new, writable buffers; the old
ones stay locked.

**Amended 2026-10-16 (Automations P5, board #753; spec
`docs/superpowers/specs/2026-10-14-automations-design.md` §14.6, owner
approved in ask #272):** Watchtower writes one more kind of file in the
workbench folder: automation recipes, only at
`<folder>/.watchtower/automations/<slug>.md`, only on the owner's Save (the
Automations form/Monaco save through `automations save --confirm-hash`) or on
the owner's Approve of a `save_automation` card, each refusing to overwrite a
file whose content changed since the owner saw it (`--expect-content-hash`,
the pinned `existing_content_hash`); `automations delete` removes only such a
file; the write is atomic (`fsutil.WriteFileAtomic`); no other path of the
folder is written, no workbench MCP tool writes a recipe, and the daemon never
writes the folder.

**Amended 2026-10-16 (Automations P5/P6 templates, board #753; owner approved
in ask #188 (2026-10-16, install-template) — not the 2026-10-12 ask #188 of
board #565/#568, a colliding number):** the owner's template install is one
more explicit owner action that writes automation recipes:
`automations install-template <name> --workbench N` (and the Desktop
gallery's install, which calls it) writes recipe files only under
`<folder>/.watchtower/automations/`, refuses a slug that is already taken (a
file in the folder or an index row of the workbench, a removed one included)
before anything is written and so never overwrites a file, writes each file
atomically (`fsutil.WriteFileAtomic`), refuses a recipe folder with a symlink
in its existing path (`automations.RefuseLinkedRecipeDir`), and installs every
recipe unconfirmed and disabled. A failed install removes only the files that
call wrote. No other path of the folder is written.

**Why locked:** Owner decision D8. Two writers on one file — Claude Code in
the terminal and the Desktop — would race and lose either the agent's or
the owner's edits. The 2026-10-02 amendment keeps that promise for the
agent's side (nothing it wrote is ever overwritten unseen) while letting the
owner fix a line by hand.

**Test guards:**
- `WatchtowerDesktop/Tests/CodeFileBufferTests.swift::testProj03FilesEditorNeverWritesOverANewerDiskVersion`
- `WatchtowerDesktop/Tests/CodeFileBufferTests.swift::testProj03AnEditTypedBeforeAReloadIsAConflictNotASave`
- `WatchtowerDesktop/Tests/CodeFileBufferTests.swift::testProj03ADeletionUnderEditsIsNeverUndoneByTheAutosave`
- `WatchtowerDesktop/Tests/CodeFileBufferTests.swift::testProj03AnUnreadableDiskVersionIsNeverWrittenOver`
- `internal/tools/workbench_asks_test.go::TestProj03_AskOwnerNeverWritesTheFolder` (a tree snapshot — content hash, mode and mtime per entry — is unchanged across a review ask, a supersede, an answer, `get_ask`, `list_asks`, a question ask and a withdraw)
- Board #565, the session's worktree (2026-10-12, ask #188) — in `WatchtowerDesktop/Tests/CodeFilesCenterRootTests.swift`: `testProj03_ABufferNeverWritesIntoAnotherWorktree`, `testProj03_UnsentEditsLandInTheOldWorktreeOnASessionSwitch`, `testProj03_ARemovedWorktreeIsNeverWritten`; supporting (same file): `testARecreatedWorktreeShowsAgainAndTheOldBufferStaysLocked`, `testTreeOperationsRefuseAWorktreeWhoseFolderIsGone`, `testTreeOperationsRefuseARemovedWorktreeWhoseFolderCameBack`, `testOpenInAThenBThenBackKeepsAsTabs`; `WatchtowerDesktop/Tests/Core/CodeRootTests.swift::testExistingAndDeletedFolderShareTheKey`, `WatchtowerDesktop/Tests/Core/CodeRootPolicyTests.swift::testRootTable`; every `testProj03*` in `CodeFileBufferTests.swift` and `TestProj03_AskOwnerNeverWritesTheFolder` unchanged
- Go side, by review: `grep -nE "os\.(WriteFile|Create|OpenFile|Rename|Remove)" internal/tools/workbench_docs.go internal/tools/workbench_asks.go`
(expected: no match).
- Automation recipes (2026-10-16, ask #272): `internal/automations/authoring/save_workbench_test.go::TestSaveAutomation_WorkbenchWritesIntoItsFolder` (an approved save writes only `.watchtower/automations/<slug>.md`, nothing at propose), `cmd/automations_test.go::TestAutomationsCLI_SavePathOutsideWorkbenchAutomationsRefused` (`save --path` anywhere else in the folder is refused, nothing written); supporting: `TestSaveAutomation_WorkbenchUnknownRefused`, `TestSaveAutomation_WorkbenchSymlinkedRecipeDirRefused` (same file as the first), `cmd/automations_test.go::TestAutomationsCLI_SaveRefusesWhenFileChangedSinceLoad`, `internal/automations/authoring/save_test.go::TestSaveAutomation_RefusesWhenFileChangedSincePropose`
- Template install (2026-10-16, ask #188 (2026-10-16, install-template)) — in `cmd/automations_templates_test.go`: `TestInstallTemplate_WorkbenchScopeRules`, `TestInstallTemplate_RefusesExistingSlug`, `TestInstallTemplate_RefusesLinkedWorkbenchDir`, `TestInstallTemplate_InstalledUnconfirmedAndDisabled`, `TestInstallTemplate_FailedWriteRollsBack`, `TestInstallTemplate_FailedRescanRollsBack`

**Locked since:** 2026-09-29

## PROJ-04 — the install never overwrites the owner's content

**Status:** Enforced (install rules amended 2026-10-11 for the ask guard command entry, owner approved in ask #148, board #395; amended 2026-10-12 for `integrate codex`, owner approved with the Codex design spec in ask #189, board #399; amended 2026-10-14 for symlinks leaving the folder, owner approved in ask #109, target 156; amended 2026-10-14 for the cleanup allow rule, owner approved 2026-10-12 in ask #193, board #535; amended 2026-10-15 for the two skills, owner approved in ask #146, board #266; amended 2026-11-06 for the `PreToolUse` and `PostToolUseFailure` state entries, owner approved in ask #525, board #988; amended 2026-11-18 for the Watchman guard entry, spec `docs/superpowers/specs/2026-11-16-watchman-design.md` §5 item 3, owner approved in ask #1373)

**Observable:** `watchtower integrate claude-code --workbench N` merges into
`DIR/.claude/settings.local.json` preserving every key and every hook the
owner has, adding a fixed set of entries of ours: one under `SessionStart`
(the brief); under `Stop` the drift check (PROJ-07) and, since 2026-10-03,
the ask guard (PROJ-13) — since 2026-10-11 the command entry `workbench
ask-guard --workbench N --stop` (`timeout: 30`), before that a prompt hook —
two entries of ours on that event; one
each under `UserPromptSubmit`, `Notification`, `PostToolUse`,
`StopFailure`, since 2026-10-10 `SubagentStop`, since 2026-10-11
`SubagentStart` and, since 2026-11-06, `PostToolUseFailure` and a
`PreToolUse` entry in its own group with matcher `"*"` (the eight session
state hooks, PROJ-11; an entry of ours found in another `PreToolUse` group is
moved to its own `"*"` group, the owner's hooks there kept); and, since
2026-10-03, one `PreToolUse` command entry in its own group with matcher
`AskUserQuestion` (the ask tool block, PROJ-13). A command entry is recognised per event by its
command suffix after a `watchtower` binary (installing twice leaves one of
each; the state and ask guard entries have no legacy spelling, so nothing
else is taken for one), and our command entry written from another binary is
updated in place, the owner's keys on it kept. The old ask guard prompt
entry (v1–v3, installed until 2026-10-11) is recognised by its first line
being exactly the marker `[watchtower-workbench ask-guard N]`: an install,
`resync` or Repair replaces every such `Stop` prompt of N — an edited one
too, since it is ours — with the command entry, every key the owner had put
on the prompt other than `type`, `prompt` and `command` carried onto it (a command entry
already there keeps its own keys, as above; a fresh one takes the prompt's,
its `timeout` among them); another workbench's marker prompt and a prompt with
the marker off its first line are the owner's and stay; `integrate remove`
takes out the command entry and any leftover marker prompt of N. Our
`PreToolUse` entry found in another matcher group is taken out of that group
(the owner's hooks there kept) and re-added in its own `AskUserQuestion`
group. A malformed settings file — `hooks`, or the entry list of any event
we own (`PreToolUse` included since 2026-10-03, `SubagentStop` since
2026-10-10, `SubagentStart` since 2026-10-11, `PostToolUseFailure` since
2026-11-06), of the wrong type — is left
byte-identical and reported once by the install, the removal and the status
(a malformed owner `hooks.SubagentStop` or `hooks.SubagentStart` is refused
there like any other state event, while the
Stop hook's state write, gated on the four core state events only, still
records); `integrate remove --workbench N` deletes
only those entries. The `watchtower-workbench` skill follows DEV-04: a copy the owner
edited (differs from both what we ship and its `.watchtower-shipped` digest)
is never overwritten or deleted. The same holds for the pre-rename
`watchtower-project` skill (since 2026-10-02): a resync (`workbench resync`,
Re-run Setup, `integrate claude-code --workbench N`) deletes it only when it
is our marked, un-edited copy; an edited or foreign copy stays byte-identical,
is reported, and keeps its exclude line. The resync replaces our own legacy
hook entries in place (one `SessionStart` and one drift-check `Stop` entry of
ours afterwards, plus the state and ask guard entries added, the owner's hooks
and keys byte-exact), and allow rules naming
`mcp__watchtower-project__…` are only counted for a suggestion, never
rewritten. The migration does not wait on the registration (since
2026-10-16, owner approved in ask #312): when the `watchtower-workbench`
registration does not go in (a failed `claude mcp add`, no claude CLI), the
folder's files still migrate as above — the new skill, hooks and allow rule
in, our un-edited old skill, our old hook entries and the old skill's exclude
line out, the owner's content under the same rules — and the registration
failure is reported on its own, as for any folder; the old
`watchtower-project` registration is removed only once the new one is in.

Since 2026-10-12 (board #399, Codex): `watchtower integrate codex --workbench
N` writes into the folder only the skill copy
`.agents/skills/watchtower-workbench/` (the same bytes and the same DEV-04
rules as the `.claude` copy: an edited copy is never overwritten or deleted)
and its exclude line. Codex's MCP server and hooks are launch flags and are
never persisted in the folder. It removes only our own command entries (a
`watchtower` binary followed by one of our Claude command tails for workbench
N, current or pre-rename, or one of our Codex tails) from the
`.codex/hooks.json` or `[hooks]` of `.codex/config.toml` that codex's
external-agent import copied from Claude's settings: every other entry, key
and comment stays. `config.toml` is edited in place and the result must decode
to the original minus our entries, or nothing is written
(`ErrCodexHooksNotEditable`); a file is deleted only when our entries were all
it held; a malformed file is never written (`ErrMalformedSettings`) and reads
`imported_duplicates: true` in the status when its text names one of our
commands. In `~/.codex/config.toml` it writes only `hooks.state` entries
(`trusted_hash`) of our own launch-flag hooks (source `sessionFlags`, our exact
command strings), through codex's own app-server `config/batchWrite` (upsert):
never `projects.*`, never any other key, never with
`--dangerously-bypass-hook-trust`. The hashed and the launched hook strings
come from one function (`codex.CodexHookSet`). `--remove` never touches
`hooks.state` (one trust key covers every folder). `integrate claude-code` and
`integrate remove` are unchanged.

Symlinks (2026-10-14, target 156, owner approved in ask #109): a
`settings.local.json`, or an imported `.codex/hooks.json` /
`.codex/config.toml`, that is a symlink is written through to its target —
the link itself is kept, and a removal that leaves nothing writes `{}` to the
target instead of deleting the link — only while that target resolves inside
the folder. A link whose target lies outside it (e.g. to
`~/.claude/settings.json`, which would make our hooks global) is refused by
the install and the removal alike (`ErrSymlinkOutsideFolder`), before any
write: the error names the link and its target and says to replace the link
with a regular file or point it inside the folder, and nothing is written
anywhere — the target stays byte-identical, the link untouched. The same
refusal holds when a directory between the folder and the file (`.claude`,
`.codex`) is a symlink leaving the folder. For the
settings file the install refuses even when nothing would change and the
removal whenever the file resolves; the `.codex` cleanup refuses only when it
has an entry of ours to take out. The skill directories are held to the
folder the same way: when `.claude`, `.claude/skills`, `.agents`,
`.agents/skills` or a skill directory under them is a symlink leaving the
folder, the install and the removal (the Claude Code and the codex setup
alike) refuse the skill step before writing or removing any skill file — the
new skill is not installed, the legacy one not removed, no emptied directory
dropped — and nothing outside is touched; a link inside the folder is
followed. A dangling link is refused as before. The
git `info/exclude` file is not held to the folder: it lives in the git dir,
often outside the folder anyway, and only our marked block is written there.

Since 2026-10-14 (board #535, session cleanup, PROJ-18): the entries the
install writes gain one `permissions.allow` string,
`Bash(<bin> workbench cleanup:*)` (`devpack.InstallCleanupPermission(dir,
bin)`, run by `integrate claude-code --workbench N`, `workbench resync`,
Re-run Setup and Repair), so the session's agent may run the cleanup command
in auto mode — that command only. `<bin>` is the same absolute binary the
hooks name, quoted the same way: single-quoted only when it holds a
character other than an ASCII letter, a digit or one of `/ . _ + : @ % , = -`
(`devpack.shellQuote`), so the rule matches the brief's
`Cleanup:` command text (`devpack.CleanupCommand`). The rule is added only
when no rule of ours is there; a rule of ours naming another binary (a stale
bin) is replaced in place and a duplicate of ours dropped; an exact match is
a no-op. A rule is ours only when its bin — optionally single-quoted — is an
**absolute** path whose basename is `watchtower`; a bare or relative form
(`Bash(watchtower workbench cleanup:*)`) is never one we write, so it is the
owner's and is never rewritten or removed. The owner's allow and deny
entries and every other key are never touched or reordered, and an entry
added between our read and our write (Claude Code writes the same file) is
kept: the edit is applied to a fresh read right before the atomic write.
The install, the removal and the status take no workbench id for it (one
rule serves the folder). A `permissions` or `permissions.allow` of the wrong
type is refused by every workbench step like a malformed `hooks`
(`ErrMalformedSettings`, the file byte-identical, the status reporting it
once), and the symlink rule above holds for it. `integrate status --json`
reports `cleanup_permission`, and the Desktop's Repair offer counts a
missing rule (`claudeNeedsRepair`), so a folder set up before #535 gets the
rule from one Repair or Re-run Setup; `workbench resync --json` reports
`cleanup_permission_added`.

*2026-10-15 (board #266, spec §4.3):* the install writes two skills into `.claude/skills` and
`.agents/skills`: the core `watchtower-workbench` (pack v17 since the spec review, 2026-10-25; v16 since board #907, v15 since board #964, v14 since board #947) always, and the `watchtower-flow` preset (v11)
unless the effective preset is `none` (`WorkbenchInstallOptions.PresetNone`, resolved like the hooks).
Both follow the DEV-04 rules. Preset `none` removes the preset only when its bytes are ours (shipped,
or matching the sidecar); an edited or foreign copy is kept and reported. An owner-edited core from
before v10 (marker below `v10`) keeps the single-file layout: nothing is written beside it, and
`resync` says "Your edited skill keeps the old single-file layout; delete it to take the v10 core and
preset." A core byte-identical to the shipped v8 … v16 with no sidecar is adopted as ours. A preset change
through `watchtower workbench methodology` runs `devpack.SyncMethodology` (the skills only: each core
copy goes through the install first, so a pre-v10 core of ours becomes v17, then the preset follows; no
hook or registration is touched); a changed `preset:` in `workflow.md` takes effect on the next install
or resync, and the brief names the mismatch. An owner-edited preset copy counts as installed under
`watchtower-flow` (no mismatch line, never rewritten); under `none` it is kept, `methodology --json`
reports it (`install_flow`/`install_codex_flow` `drifted` or `foreign`) and the brief says to delete it
by hand.

Since 2026-11-18 (Watchman phase 2, spec `docs/superpowers/specs/2026-11-16-watchman-design.md` §5 item 3, **owner approved in ask #1373**): the install adds one more `PreToolUse` command entry of ours, `<bin> workbench watchman-guard --workbench N` (`timeout: 5`, synchronous), alone in its own group with matcher `"*"` — `PreToolUse` then holds four groups: the owner's, the ask tool block's `AskUserQuestion` group, the state hook's `"*"` group and the guard's. It is recognised, moved back to its own group, updated from another binary and taken out by `integrate remove` under the same rules as the other entries (WATCHMAN-05); Codex gets it as a launch-flag hook, never written in the folder. Arming never edits the settings file.

Since 2026-12-27 (board #3033, Antigravity CLI, owner approved with the spec
`docs/superpowers/specs/2026-12-13-agy-harness-design.md`): `watchtower
integrate agy --workbench N` merges one hook group and one MCP entry of ours
into the folder's `.agents/hooks.json` and `.agents/mcp_config.json`, both
files of the owner's repository. Every other byte stays, our hooks are
recognised by their command as above and our MCP entry by its name
`watchtower-workbench`, as Claude Code's registration is, and a file that is
not the expected JSON, or a link that leaves the folder, is left alone and
reported. Each file
is written whole through a temp file and a rename; one that changed since it
was read, or whose link now leads elsewhere, is read and merged once more and
then left as it is. A tracked file is never hidden from git: its diff is
shown. An exclude line is added only for an untracked file the install made
that holds nothing but ours, and is dropped at the next install or at the
removal once it holds an entry of the owner's: the owner's own entries are
always visible to git, also when another worktree still has a copy with
nothing but ours. What the installs made, each skill by its name, is kept in
`.agents/.watchtower-install.json` (`devpack.FolderRecord`, untracked and
hidden); a file there that is not such a record, or is a link, is not ours
and stays, and an install that would have written it says so. `--remove` deletes a file only when the record says so, git does not
track it, it is no link and nothing of the owner's is in it; any other one
keeps the owner's entries, or `{}`. A lost record therefore keeps the file.
Any other exclude line, those of the shared skills included, stays while
another worktree of the repository still has its file; that look and the write
are one step under the exclude file's lock, for Codex as well. The skills in
`.agents/skills` belong to every agent of the folder that reads them: a removal leaves them while another registered agent
(`devpack.FolderInstaller`) or Codex is still set up there, and the last one
takes them. Without such an agent Codex's removal is as before.

**Why locked:** The workbench folder is the owner's repository. An installer
that dropped one of the owner's settings keys or hooks, or clobbered an edited
skill, would make every later `integrate` a risk to the owner's own setup.

**Test guards:**
- `internal/devpack/workbench_settings_test.go::TestProj04_InstallKeepsOwnerSettingsKeysAndHooks`
- `internal/devpack/workbench_settings_test.go::TestProj04_MalformedSettingsLeftByteIdentical`
- `internal/devpack/workbench_settings_test.go::TestProj04_RemoveDeletesOnlyOurHook` (since 2026-10-11 also the Stop command entry and a leftover marker prompt; the owner's prompt and the marker off the first line stay)
- `internal/devpack/workbench_test.go::TestProj04_EditedProjectSkillIsNeverClobbered`
- `internal/devpack/workbench_stop_hook_test.go::TestProj04_StopHookKeepsOwnerStopHooksAndRemovesOnlyOurs`
- `internal/devpack/workbench_stop_hook_test.go::TestProj04_MalformedStopLeavesTheFileByteIdentical`
- `internal/devpack/workbench_settings_test.go::TestProj04_RemoveLeavingNothingThroughASymlinkEmptiesTheTarget` (since 2026-10-14 the link's target lies inside the folder)
- `internal/devpack/workbench_settings_test.go::TestProj04_InstallAndRemoveThroughASymlinkKeepTheLink` (since 2026-10-14 the link's target lies inside the folder)
- `internal/devpack/workbench_settings_test.go::TestProj04_SymlinkOutsideTheFolderIsRefused` (since 2026-10-14: install, the Stop and state installs and both removals refuse a link leaving the folder, with and without our hook in its target; the error names the link, its target and the fix; the target stays byte-identical, the link untouched; its `directory link` subtest: a `.claude` directory link leaving the folder is refused too, nothing created or changed outside) and its `.codex` twin `internal/harness/codex/workbench_install_test.go::TestProj04_DedupeRefusesASymlinkOutsideTheFolder` (a link inside the folder is still written through; its `directory link` subtest covers a `.codex` directory link)
- `internal/devpack/skill_symlink_test.go::TestProj04_SkillDirectoryLinkOutsideTheFolderIsRefused` (since 2026-10-14: a `.claude`, `.claude/skills` or `.agents/skills` link leaving the folder — install and removal refuse, the outside tree stays identical, the link untouched) and `TestProj04_SkillDirectoryLinkInsideTheFolderIsFollowed`
- `internal/devpack/workbench_legacy_test.go::TestProj04_ResyncKeepsAnEditedLegacySkill` (an edited legacy skill and its sidecar stay byte-identical, reported `drifted`, its exclude line kept; a later removal keeps it too)
- supporting (2026-10-16, ask #312): `internal/devpack/workbench_legacy_test.go::TestInstallWorkbench_FailedAddStillMigratesTheFiles`, `TestInstallWorkbench_LegacyFolderWithoutClaudeNamesBothCommands`, `TestInstallWorkbench_FailedAddKeepsTheLegacyRegistration`; `cmd/workbench_legacy_test.go::TestIntegrateWorkbenchStatusJSON_ReportsTheCurrentRegistration`
- `internal/devpack/workbench_state_hooks_test.go::TestProj04_StateHooksKeepOwnerHooksAndKeys` (the owner's own entries under the state events — a matcher, `async`, unknown keys and number literals — stay as they were next to exactly one entry of ours; remove takes only ours)
- `internal/devpack/workbench_state_hooks_test.go::TestProj04_MalformedStateEventLeavesTheFileByteIdentical` (each state event of the wrong type leaves the file byte-identical; since 2026-10-11 `SubagentStart` too, and `TestProj04_StateHooksKeepOwnerHooksAndKeys` keeps an owner `SubagentStart` entry)
- `internal/devpack/workbench_ask_guard_test.go::TestProj04_AskGuardReplacesOurEditedPromptAndKeepsOwnerHooks` (rewritten 2026-10-11 to the command entry: our edited marker prompt is replaced by the command entry, which carries the owner's keys from it — `x-owner` with its number literal kept; the owner's hooks — a marker of another workbench, the marker off the first line — and keys stay as they were; our command entry written from another binary is updated in place with the owner's keys on it kept; the owner's `Stop` and `PreToolUse` hooks stay)
- `internal/devpack/workbench_ask_guard_test.go::TestProj04_AskGuardCommandEntryCarriesTheKeysOfOurReplacedPrompt` (since 2026-10-11: with no command entry of ours yet, the fresh one carries every key of our replaced prompt but `type`, `prompt` and `command`, its `timeout` among them; a `command` key on the prompt never replaces ours (pinned by `TestProj04_AskGuardNeverCarriesACommandKeyOfOurPrompt`); a second resync changes nothing)
- `internal/devpack/workbench_ask_guard_test.go::TestProj04_MalformedPreToolUseLeavesTheFileByteIdentical` and its `Stop` twin `TestProj04_MalformedStopWithOurPromptLeavesTheFileByteIdentical` (since 2026-10-11: a malformed `hooks.Stop` holding our old marker prompt is neither upgraded nor removed, and is reported once by the install, the removal and the status)
- Codex (2026-10-12, board #399) — in `internal/harness/codex/workbench_install_test.go`: `TestProj04_CodexTrustNeverTouchesOtherConfigKeys`, `TestProj04_DedupeKeepsForeignHooks`, `TestProj04_DedupeDeletesAFileThatWasOursAlone`, `TestProj04_DedupeEditsConfigTOMLInPlace`, `TestProj04_DedupeRefusesATOMLShapeItCannotEdit`, `TestProj04_MalformedImportedHooksNeverWritten`, `TestProj04_MalformedForeignFileIsNoDuplicate`; supporting: `TestCodexTrust_HashedStringsAreTheLaunchStrings` (I5), `TestInstallCodex_Idempotent`, `TestRemoveCodex_KeepsAnEditedSkillAndItsExcludeLine`, `TestRemoveCodex_RemovesSkillExcludeAndNeverTrust`; `internal/devpack/codex_module_test.go::TestInstallCodex_SkillBytesEqualClaudeCopy`; `internal/harness/codex/appserver_test.go::TestAppServer_TrustSkipsForeignAndAlreadyTrusted`
- Session cleanup (2026-10-14, board #535) — in `internal/devpack/workbench_cleanup_permission_test.go`: `TestProj04_CleanupPermissionKeepsOwnerPermissions` (the owner's allow and deny entries, their order and other keys stay next to exactly one rule of ours), `TestProj04_MalformedPermissionsRefusedByEveryWorkbenchStep`, `TestProj04_CleanupPermissionRefusesASymlinkOutsideTheFolder`; supporting: `TestCleanupAllowRuleAndCommandQuoteTheBinaryTheSameWay`, `TestCleanupPermission_IdempotentAndReplacesStaleBin`, `TestCleanupPermission_MalformedSettingsIsAnErrorNotAnOverwrite`, `TestCleanupPermission_WriteKeepsAnEntryAddedMeanwhile`, `TestCleanupPermission_OwnerBareOrRelativeRuleIsNeverOurs`, `TestCleanupPermission_SymlinkInsideTheFolderIsFollowed`, `TestCleanupPermission_DirectoryLinkOutsideWithNoFile`
- supporting: `internal/devpack/workbench_ask_guard_test.go::TestAskToolBlock_InAnotherMatcherGroupIsRepaired` (our entry under `""`, `"*"`, no matcher or `Bash` counts as missing and moves back to its own group, the owner's hooks there kept), `TestRemoveAskGuardHooksKeepsTheOwnerEntries`, `TestStatusWorkbench_AskGuardFlagsEachMissingHook` (a marker prompt alone is not installed, Repair replaces it)
- `internal/devpack/workbench_methodology_test.go::TestProj04_PresetNoneRemovesOnlyOurFlow` (2026-10-15: ours removed, an edited copy and a foreign file byte-identical)
- Antigravity CLI (2026-12-27, board #3033) — `internal/harness/agy/workbench_install_test.go::TestProj04_AgyInstallKeepsOwnerHooks`, `internal/harness/agy/workbench_remove_test.go::TestProj04_AgyRemovalKeepsOwnerFiles`; supporting, in the same files: `TestInstallAgy_ForeignEntryUnhidesTheFile`, `TestRemoveAgy_ForeignEntryUnhidesTheFile`, `TestRemoveAgy_KeepsAForeignRecord`, `TestRemoveAgy_KeepsLinesOfOtherWorktrees`, `TestRemoveAgy_Skills`, `TestInstallAgy_RepointedLink`, `TestInstallAgy_Atomic`; `internal/devpack/exclude_worktrees_test.go`, `internal/devpack/folder_record_test.go::TestFolderRecord_WriteKeepsWhatIsNotARecord`; `cmd/integrate_folder_agent_test.go::TestIntegrateRemove_SharedSkillsStayForTheLastAgent`
- `internal/devpack/workbench_methodology_test.go::TestProj04_DriftedV8KeepsSingleFileNoFlow` (Claude Code and Codex copies)
- Multi-folder workbench (2026-11-18, board #2003, spec §6.7, owner approved with the spec): one more entry of ours under `PostToolUse` — the synchronous `workbench outside-touch --workbench N` (`timeout: 5`) in its own group with matcher `Read|Edit|Write|MultiEdit|NotebookEdit|Glob|Grep`, beside (never inside) the state entry's group and the owner's groups; installed and removed with the state hooks but not one of them (`state_hooks` does not count it; `integrate status` reports it as `outside_touch`) — `internal/devpack/workbench_outside_touch_test.go::TestProj04_OutsideTouchHookKeepsOwnerHooks` (the owner's `Read` group and no-matcher entry kept exactly, ours once in its own group, a stale binary's entry updated in place with the owner's key on it kept); `TestInstallWorkbenchInstallsTheStateHooks`, `TestInstallStateHooksAddsSubagentStopAndStart` and the legacy migration tests now expect that second `PostToolUse` group (assertions added, none relaxed)
- Multi-folder workbench (2026-11-18, board #2003, ask #1545) — supporting, the install runs in every folder under the same rules: `cmd/workbench_folder_test.go` (`TestFolderAddInstallsWithTheBenchID`, `TestFolderAddInstallFailureKeepsTheFolder`, `TestFolderLocateReinstallsAtTheNewPath`, `TestResyncInstallsEveryFolder`), `cmd/workbench_merge_test.go` (`TestWorkbenchMergeMovesAndReinstalls`, `TestWorkbenchSessionEnsureInstallReinstallsAMergedFolder`), `internal/workbenchfolders/merge_test.go::TestMergeReinstallsWorktreesOfMovedSessions`

- Watchman guard (2026-11-18, ask #1373): `internal/devpack/workbench_watchman_guard_test.go::TestWATCHMAN05_GuardInstalledOnlyByIntegrate` (one entry in its own `"*"` group, idempotent, removed by `integrate remove`); `TestProj04_AskGuardReplacesOurEditedPromptAndKeepsOwnerHooks` now expects four `PreToolUse` groups, every assertion kept
**Locked since:** 2026-09-29

*2026-11-18 amendment (multi-folder workbench, spec `docs/superpowers/specs/2026-11-18-multi-folder-workbench-design.md` §6.1, §6.13, §8; **owner approved in ask #1545**):* the install runs in every folder of the bench — on `workbench folder add` and `locate`, on `workbench resync`, and after a merge (the moved folders and their sessions' worktrees get the bench's id) — with the same never-overwrite rules: the owner's content is kept, a merged bench's install is replaced but the owner's edits stay. The launch backstop (`workbench session ensure-install`, `internal/sessionstart/install_backstop.go`) repairs a place whose install names any other workbench id, even beside the row's own, under the same rules; a place with only the row's install, or none, is left alone. The post-merge reinstall covers only the moved folders and the still-existing worktrees of the merged bench's sessions.

## PROJ-05 — a workbench parent's status never lags its children

**Status:** Enforced (Go and Desktop — one implementation, in SQLite)

**Observable:** When a workbench target (`project_id` set) is inserted,
deleted, or changes `status`, `parent_id` or `project_id`, its parent's
status is re-derived from the parent's direct children of the same workbench
(closed = `done`|`dismissed`): all closed with at least one `done` → `done`;
all `dismissed` → `dismissed`; every open child
`blocked` → `blocked`; any child `in_progress`, `in_review` or `done` →
`in_progress` (`in_review` since `00086`);
otherwise → `todo`; no children → untouched. The change walks up the ancestor
chain and stops at the first ancestor whose status does not change, and
below any `dismissed` ancestor — a dismissed parent is never re-derived, and
nothing above it moves because of that change. A status
set on a parent itself stands until one of its children changes — the
parent's own update is never rolled up, and an ancestor none of whose
children changed keeps its status. `updated_at` moves only with a real
status change. A non-workbench target, and a row of another workbench, is never
read as a child nor written. The rule is migration `00085`'s triggers
(`targets_project_status_rollup_{ai,au,ad}`), so every writer — the Go
MCP/CLI and the Desktop's direct GRDB writes — gets it with no dual path, and
it does not depend on `PRAGMA recursive_triggers`. The migration re-derives
every existing board once, deepest parent first, without bumping
`updated_at` and leaving a dismissed or snoozed parent as it is. The `watchtower-workbench`
skill tells the agent never to set a parent's status. A change the rollup
makes is recorded in the status history (#119) with actor `system`.

**Why locked:** Owner decision (board target #124). Before the rollup a
parent kept whatever status someone last set — boards sat in `todo` while
half their children were done — and keeping it right fell to the agent,
which forgot. A parent status the owner cannot trust makes the board useless
at a glance.

**Test guards:**
- `internal/db/proj05_status_rollup_test.go::TestProj05_ProjectParentStatusFollowsChildren`
  (and the other `TestProj05_*` in that file: multi-level chain, override,
  insert/delete/move, non-workbench and other-workbench rows, `updated_at`,
  `recursive_triggers` on, workbench delete with a multi-level board)
- `internal/db/proj05_status_rollup_edges_test.go` — moves out of a parent that keeps children,
  a shared ancestor, a child leaving/joining the workbench, multi-row updates, deletes, a
  100-level chain, and `TestProj05_SwiftTestSchemaMirrorsTheTriggers` (the Swift test
  schema's copy of the triggers equals the migration's)
- `internal/db/project_status_rollup_migration_test.go::TestMigration00085_RecomputesExistingBoards`
- `WatchtowerDesktop/Tests/Core/WorkbenchStatusRollupTests.swift::testGRDBChildStatusUpdateRollsTheChainUp`
- `WatchtowerDesktop/Tests/WorkbenchBoardViewModelTests.swift::testStatusWriteReportsTheParentsTheRollupMoved`
  (parents the rollup moved in an owner's write count as the owner's writes — no "done" notice)
- `internal/db/proj_owner_writes_test.go::TestProj05_OwnerStatusCommandReturnsTheRolledUpAncestors`
  and `TestProj05_DismissedAncestorStopsTheRollupAndIsNotReturned` (the tower's `targets.*` owner
  writers return the parents the rollup moved, sorted; a dismissed parent stops it and is not returned),
  with the `internal/inboxfeed/testdata/screen_writes.json` case `targets_set_status_rolls_up_two_ancestors`

**Locked since:** 2026-09-30

*2026-10-16 note (PROJ-19, board #267):* board columns do not change this contract — the rollup reads statuses only; a column move inside one status never moves a parent.

## PROJ-06 — every workbench target status transition is recorded with time and actor

**Status:** Enforced (Go and Desktop — one implementation, in SQLite)

**Observable:** A workbench target (`project_id` set) can be `in_review`
between `in_progress` and `done`; a personal target never can (`CHECK(status
!= 'in_review' OR project_id IS NOT NULL)`, migration `00086`). Every workbench
target's creation and every change of its status — by any writer: the
agent's `watchtower mcp --workbench N` tools, the CLI, the Desktop's direct
GRDB writes, the PROJ-05 rollup — adds exactly one `target_status_history`
row `{target_id, from_status (NULL at creation), to_status, changed_at (UTC
ISO-8601), actor}`, written by the triggers `targets_status_history_{ai,au}`,
never by application code. `actor` is what the write claimed in
`targets.status_actor` in the same statement — `agent` (the workbench MCP
tools), `owner` (the Desktop's `TargetQueries`/`DayPlanQueries` status
writers) or `system` (the rollup triggers, the daemon's unsnooze, the Jira status sync) — and `owner` when nothing was
claimed (every automated writer of a workbench target claims its actor, so an
unclaimed write comes from an owner-facing surface such as the CLI). A claim
never outlives its own write: the history trigger clears it, and
`targets_status_actor_reset_au` clears a claim that produced no row. A
personal target gets no history rows; a status write that does not change
the status adds none; the rows go with their target (`ON DELETE CASCADE`).
None of these triggers touches `updated_at`, so the next-step attempt budget
sees no extra churn. Existing workbench targets were seeded with one `system`
row dated by their `updated_at`. Readers: `get_target` in a workbench session
(`status_history`, newest 50, oldest first), `workbench_board`/`workbench
board`/`workbench brief` (the time a target has held its status, from its
latest row). A target that joins a workbench later has no history until its
next status change (the board then shows its bare status).

**Why locked:** Owner decision (board target #119): the owner wants to see
where each piece of work is — including what is under review — and how long
each stage took. A history that one writer skips (a Desktop edit, a rollup)
would silently misreport the time spent, so it lives in triggers with no
dual path.

**Test guards:**
- `internal/db/proj06_status_history_test.go::TestProj06_EveryProjectStatusTransitionIsRecorded`
  (and the other `TestProj06_*`: no-change writes, personal targets, the
  `in_review` CHECK, the cascade, `recursive_triggers` on)
- `internal/db/target_in_review_migration_test.go::TestMigration00086_RebuildKeepsRowsChildrenIndexesAndRollup`
- `internal/tools/workbenches_test.go::TestUpdateTarget_InReviewIsRecordedAsTheAgentsAndShown`
- `internal/db/proj_owner_writes_test.go::TestProj06_OwnerStatusCommandRecordsActorOwner` and
  `TestProj06_SnoozeRecordsActorOwner` (the tower's `targets.set_status`/`set_column`/`snooze` claim
  `owner`; the rolled-up parents are `system`)

**Locked since:** 2026-09-30

*2026-10-16 note (PROJ-19, board #267):* board columns do not change this contract — a move between columns of one status records no transition; a status change still records exactly one, whichever writer made it.

## PROJ-07 — board drift is surfaced, and the Stop hook never traps a turn

**Status:** Enforced (Go; the Desktop shows the same check)

**Observable:** A workbench target may carry a git `branch` and a pull request
`pr` (migration `00089`; set by `create_targets`/`update_target`; one token,
never starting with `-`; a branch is the plain local name — no `origin/` or
`refs/` prefix, no revision syntax). `watchtower workbench check --workbench N
[--json] [--stale-days D] [--no-network]` (`internal/workbenchcheck`,
mechanical, no AI) reads the board and the workbench folder's git state and
never writes — no DB row, no ref, no object; its only write is its own
verdict cache under `<workspace>/cache/drift`, and a run with it reports
exactly what a run without it reports (2026-12-04, #2553). The cache is one
file per bench folder (`<first 16 hex of sha256(git common dir, NUL, the
folder's resolved path)>.json`); the same write deletes cache files of the
directory idle for 30 days. Git use is read-only subcommands (`merge-base
--is-ancestor` among them), and no git process at all outside a repository
(`gitbin.InsideRepository`).
git is the binary `internal/gitbin` locates (PROJ-10's lookup) — never a PATH
lookup on darwin, never the `/usr/bin/git` xcrun shim — and runs with the
inherited repository variables dropped (`gitbin.Exec`). With no git found the
check runs no git, reports `git:false` with the note "git is not available
(no Command Line Tools); branch checks skipped" and gives no branch finding;
it runs no gh either (gh reads the repository through the git on its own
PATH — the shim), noting "git is not available; pull request states not
checked" — never an install dialog. Kinds:
- `merged_but_open` — an open target's branch is in `origin/<default>` or
  `<default>`: a merge commit; a fast-forward (a local branch counts only if
  its reflog shows its tip committed on the branch, so a branch just cut,
  rebased or reset — even onto merged work — is not "merged"; a merge commit
  counts for a local branch only once a commit was ever made on it); every commit already there by patch id
  (`git cherry`: a rebase merge); or its whole diff matching one commit the
  default branch gained since the fork (a squash, newest 200). With gh, a
  merged PR. A parent's fix points at its sub-targets (PROJ-05).
- `done_but_unmerged` — a target done in the last 14 days whose branch has
  commits the default branch lacks (or whose PR is open), unless an open
  target still carries the same branch or PR (a finished plan task of
  unfinished work).
- `branch_missing` — an in-progress/in-review target's branch is found
  neither locally nor on origin.
- `pr_closed_unmerged` (gh only), and `stale` — an in-progress leaf with no
  status change, edit or branch commit for D days (default 3).

A git call that fails (anything but "no such ref") gives no finding, and a
check cut short by its deadline reports `incomplete` and never a finding from
a cut-short target. The `Stop` hook (`workbench check --workbench N
--stop-hook`, installed next to the `SessionStart` hook) reads Claude Code's
input, runs offline (no gh) with an 8 s budget for its git work (the
database open is never cut off by that budget — it may be applying a
migration; only Claude Code's own 15 s hook timeout bounds it), and prints
`{"decision":"block","reason":…}` listing only the certain kinds (it checks
open targets only — every certain kind is about one, so the verdict is the
same as the whole board's) —
`merged_but_open`, `branch_missing`, `pr_closed_unmerged`; never `stale` or
the offline guess `done_but_unmerged` — and only when `stop_hook_active` is
false, so it blocks at most once per stop and a turn can never loop on it. It
always exits 0, a panic included; stdout stays empty on every failure, and a
real failure (bad id, no config, a missing folder, time ran out) is one
stderr line, while a deleted workbench's leftover hook says nothing at all.
Every check walks the open targets before the closed ones, reads only the
board's branches (`refs/heads/<b>`, `refs/remotes/origin/<b>`, one
`for-each-ref --ignore-case`; a failed narrow read falls back to the full
listing, and a narrow miss counts as absent only for an ASCII name — a
non-ASCII name is resolved with `rev-parse --verify --symbolic-full-name`, a
tag never counting as the branch) (`%(ahead-behind)` where git has
it, else one `--merged` listing per base; a failed read falls back to
per-branch reads), reads each base's first-parent line once, keeps the
default branch's patch ids across branches, and reads each branch once
(2026-10-20, owner approved in ask #434; findings unchanged).
Across runs the verdicts are cached (2026-12-04, #2553; findings unchanged): an
entry is a pure function of its key (the ref, its tip, the cache version, the
base commit it was brought up to, and for the reflog the file's size and
mtime), merged-by-containment is never cached, and a squash answer is reused only after one `diff --quiet <base> <base>` proves the
folder's filter guard still allows content reads — a refusal makes the answer
unknown, as a cold run. A run that cannot resolve the folder (or its `--git-common-dir`) or write the
cache runs uncached with the note `drift cache not saved: <reason>; every
check runs in full`; the brief and the Stop hook print nothing extra for it.
`workbench brief` shows the open targets' findings (offline, 4 s budget,
`OpenOnly` like the Stop hook — since 2026-10-24, owner approved in ask #531:
the closed walk tripled a hook that blocks the session start, so
`done_but_unmerged` is left to the board and `workbench check`), and the
Desktop board shows every finding: `WorkbenchesViewModel.refreshDrift` runs `workbench check --json
--no-network` when the Board pane appears, on the owner's Refresh, and every
30 s while the pane polls, and `WorkbenchDriftBanner` lists the findings (a
failed or partial check is shown as such, never as "in step") — the Desktop decodes, never
re-derives them (`WorkbenchDriftReport`). `integrate status --json` reports
`stop_hook`, and a workbench without it is offered Repair.

**Note (2026-10-03, PROJ-11):** when `WATCHTOWER_TERMINAL_SESSION_ID` is set
and the workbench's folder has the session state hooks, the Stop hook also
records the session's agent state (`waiting`) after its drift decision —
never when it blocks the stop, and also on the `stop_hook_active` path. A
folder without them (or with a malformed settings file) gets no write and
no stderr line: nothing there records `working`, so a `waiting` would stick.
The gate reads the settings file at each Stop, not the hook set the running
session loaded. The write runs after the drift output is encoded, under its
own 1 s busy timeout, and its failure is one stderr line; stdout
(the block JSON or nothing) and exit 0 are unchanged in every case. Without
the variable the hook does exactly what it did before (no DB open on the
`stop_hook_active` path). The three guards below run unchanged.

**Note (2026-10-16, ask #312):** a never-resynced folder's pre-rename Stop
hook (`project check --project N --stop-hook`) reaches the `project`
tombstone (see the naming note): empty stdout, one stderr line saying the
setup is outdated and to run Repair install, exit 0 — never exit 2, so it
never traps a turn either. Guard: `cmd/workbench_test.go::TestWorkbench_NoPreRenameCommandOrFlag`.

**Why locked:** Owner request (board target #131). The agent finished and
merged work but never moved its targets, so a board that looks alive lied
about what was done; the product, not the agent's memory, must catch that.
A hook that could loop a turn, fail a turn, or cry drift on a guess or a
timeout would be worse than none.

**Test guards:**
- `cmd/workbench_check_test.go::TestProj07_StopHookBlocksOnceWithTheDrift`
- `cmd/workbench_check_test.go::TestProj07_StopHookIsSilentWithoutGitDrift`
- `cmd/workbench_check_test.go::TestProj07_StopHookFailuresAreSilent`
- supporting: `cmd/workbench_test.go::TestWorkbench_NoPreRenameCommandOrFlag` (the pre-rename Stop hook argv: no error, empty stdout, the Repair line on stderr, never an `exitCodeError`)
- `WatchtowerDesktop/Tests/WorkbenchesViewModelDriftTests.swift`, `WatchtowerDesktop/Tests/Core/WorkbenchDriftReportTests.swift`, `WatchtowerDesktop/Tests/WorkbenchCLITests.swift::testMissingStopHookNeedsRepair`
- `cmd/workbench_brief_test.go::TestProj07_BriefSaysWhenTheDriftCheckWasPartial`
- `cmd/workbench_check_test.go::TestProjectBrief_DriftChecksOpenTargetsOnly` (supporting: the brief leaves a done target's unmerged branch to `workbench check`)
- `internal/workbenchcheck/check_test.go` — `TestProj07_UnresolvableDefaultBranchIsANote`, `TestProj07_GitRules`, `TestProj07_SharedBranchAndParents`, `TestProj07_GitErrorsAreNeverFindings`, `TestProj07_NoGitCallOutsideARepository`, `TestProj07_ReadsNothingButGit`, `TestProj07_DeadlineReportsIncompleteNeverFalseFindings`, `TestProj07_MidWalkDeadlineKeepsEarlierFindingsOnly`, `TestProj07_GitUnavailableIsANote`
- Multi-folder workbench (2026-11-18, board #2003, ask #1545) — `cmd/workbench_check_test.go` (`TestProj07_CheckRunsInTheTargetsFolder`, `TestProj07_MissingHomeFolderStillChecksTheOtherFolders`, `TestProj07_BriefNamesTheSkippedFolders`, `TestProj07_RemovedFolderInTheBriefAndTheStopHook`); `internal/workbenchcheck/check_test.go` (`TestProj07_ChecksRunInTheTargetsFolder`, `TestProj07_RemovedFolderReportsFolderRemoved` — also asserts `folder_removed` never blocks, `TestProj07_SkippedFoldersAreReported`); the three Stop hook guards above unchanged

**Locked since:** 2026-10-01

*2026-11-18 amendment (multi-folder workbench, spec `docs/superpowers/specs/2026-11-18-multi-folder-workbench-design.md` §6.3, §6.10, §8; **owner approved in ask #1545**):* the check runs git and `gh` per folder — each target in its own folder (`targets.workbench_folder_id`, NULL = the home folder). A target whose folder was removed from the bench gets the finding `folder_removed` ("folder removed: <path>") instead of a git verdict; `folder_removed` is advisory (`Finding.Blocking()` false), so it never makes the Stop hook block a turn. A folder that cannot be checked (missing, not a repository) is skipped with a path-prefixed note and named in the brief; a missing home folder does not stop the other folders' checks. The report's `git`, `base` and `pr_checked` describe the home folder (v1). The Desktop card shows `· folder removed` (Tone warning) instead of the folder chip.

*2026-10-16 note (PROJ-19, board #267):* board columns do not change this contract — the drift check reads statuses and never a column.

## PROJ-08 — a workbench's documents are searchable only from its own sessions

**Status:** Enforced (amended 2026-10-03 — the folder's text files instead of attached documents; amended 2026-10-15 for the installed preset directories, board #266, listing only)

**Observable:** Every `.md`/`.markdown`/`.txt` file of the workbench folder
that git does not ignore (or, outside a git repository, that the walk keeps),
at most 2000 per workbench, is indexed into the knowledge index as source
`project_doc` (`internal/kb/source_workbench.go` over the shared file-set
mechanism `internal/kb/fileset.go`; key `wbdoc:<project_id>:<rel_path>`,
anchor `project_id`, `rel_path`; sections split at `#`–`###` headings, the
heading as `chunk_anchor`). The listing is `workbenchdocs.ListTextFiles`:
inside a repository `git ls-files -z --cached --others --exclude-standard`
(through `internal/workbenchgit`'s environment rules, 5 s budget), otherwise
a walk that never follows a symlink; both skip the Files tree's hidden names
(`.git`, `.build`, `node_modules`, `.claude/worktrees`, …) and the installed
skill directories (`.claude/skills/watchtower-workbench`,
`.claude/skills/watchtower-project`, and since 2026-10-15 the installed
`watchtower-flow` preset in `.claude/skills` and `.agents/skills`, skipped
like the core), list only regular files, and keep the
2000 newest by mtime (the cut is logged). A failed git run is an error for
that pass — logged, the workbench's existing entries kept — never an empty
set. They are visible only to a search or an open made in
that workbench's own session — `watchtower mcp --workbench N`, whose
`tools.Binding.WorkbenchID` is N. `kb.Search` (`Request.WorkbenchID`),
`kb.GetDocument` (`DocOptions.WorkbenchID`) and `kb.Recent` apply one SQL
condition (`workbenchDocVisible`, `internal/kb/search.go`) on every call, so
the default — WorkbenchID 0, i.e. the main AI Chat, every Discuss chat, `kb
search`, the Confluence title lookup, `get_task_context` and any other
caller — sees no workbench file at all; `search_knowledge` asked for
`sources: ["project_doc"]` outside a workbench session is refused (not an
empty result), and another workbench's session sees only its own. An open of
a hidden document reads as "not found", the same as a missing one. Deleting
the workbench deletes its index entries in the same transaction (PROJ-02).

Indexing is mechanical (no AI, KB-02): the daemon's knowledge phase lists
each workbench folder and re-renders a file whose mtime differs from the
indexed one (any direction), hash-gated; a file that left the listing
(deleted, or now ignored) loses its entry. It never reads a folder under
`~/Documents`, `~/Desktop`, `~/Downloads`, `~/Library/CloudStorage`,
`~/Library/Mobile Documents` or `/Volumes` (case-insensitive; a background
read there could raise a macOS privacy prompt attributed to Watchtower, and
a dead network mount could block it) — it neither lists such a folder nor
drops its entries — and it never follows a symlink out of
a workbench folder (`resolveInside` refuses each step before touching it).
Those workbenches are indexed only by an explicit trigger —
`kb.IndexWorkbenchDocs`, run by `kb reindex` (owner-started; it re-indexes
every workbench so a rebuild loses nothing, one failing folder never stopping
the others) and, when `knowledge.enabled` is on, by `workbench resync`
(Re-run Setup) and the owner's `workbench create` — best-effort: a failure
there is a stderr warning (`create`) or the `index_ok`/`index_error` report
(`resync`), the workbench stands — and the agent's `ask_owner` with a
`doc_path` indexes that one file (`kb.IndexFileSet`, best-effort, a failure
is the result's `index_warning`). An explicit trigger renders every listed
file, gated only by its content hash (an edit in the same second as the last
index is never missed), and drops the entries of files that left the
listing; only the daemon pass is mtime-gated. A file that is not a regular
file (never opened blocking) or no longer resolves inside the folder
(symlinks followed inside it only) is indexed by its title only, its
anchor's `unreadable` saying why; a file over 2 MiB is indexed up to that,
its anchor's `truncated` saying so.

*Note (2026-12-04, owner decision ask #2118; contract extended, no guard
relaxed):* "that workbench's own session" now includes a chat bound to it
(DEV-06's "workbench tools in chats" paragraph): `search_knowledge` and
`get_knowledge_document` in a chat bound to W search and open W's folder
files with W's workbench scope (it wins over a chat project's), never
another workbench's; an unbound chat sees none, and a resolver read error
fails the call. Guard extended:
`TestProj08_KnowledgeToolsShowFolderFilesOnlyToTheirWorkbench` (a chat bound
to the workbench on every chat surface sees and opens its files; a chat
bound to another sees nothing).

**Why locked:** Owner decision (board target #89): workbench files are
working material of one workbench and its coding agent; they must not leak
into the owner's general assistant or another workbench — the PROJ-01 spirit
applied to search.

**Test guards:**
- `internal/kb/source_workbench_test.go::TestProj08_FolderFilesOnlyInTheirOwnWorkbenchSession`
- `internal/tools/workbench_knowledge_test.go::TestProj08_KnowledgeToolsShowFolderFilesOnlyToTheirWorkbench`
- `internal/db/workbenches_test.go::TestProj02_DeleteProjectLeavesNoRows` (the index entries go with the workbench)
- `cmd/workbench_test.go::TestProj08_ResyncAndCreateIndexTheFolderAtOnce` (renamed in place from `TestProj08_OwnerAttachPathsIndexTheDocumentsAtOnce`: create and resync index unattached files at once, visible only in the workbench's session; a daemon pass never reads the `~/Documents` fixture folder and keeps what create indexed)
- `cmd/workbench_test.go::TestProj08_IndexFailureIsAWarningNotAnError`
- supporting: `TestWorkbenchDoc_GitIgnoredFilesAreNotIndexed`, `TestWorkbenchDoc_IndexesTheNewest2000`, `TestWorkbenchDoc_FailingGitKeepsTheEntries`, `TestWorkbenchDoc_DaemonSkipsProtectedFoldersExplicitIndexDoesNot` (`internal/kb`); `TestListTextFiles_GitListsTrackedAndUntrackedButNotIgnored`, `TestListTextFiles_GitSkipsTheHiddenNamesTooEvenWhenNotIgnored`, `TestListTextFiles_FailingGitIsAnError` (`internal/workbenchdocs`)
- Multi-folder workbench (2026-11-18, board #2003, ask #1545) — `internal/kb/source_workbench_folders_test.go` (`TestProj08_EveryFolderIsIndexedUnderItsWorkbench`, `TestProj08_CapIsPerFolder`); supporting `cmd/workbench_merge_test.go::TestMergeDropsTheOldBenchsDocRows`

**Locked since:** 2026-10-01

*2026-11-18 amendment (multi-folder workbench, spec `docs/superpowers/specs/2026-11-18-multi-folder-workbench-design.md` §4 item 7, §6.11, §8; **owner approved in ask #1545**):* a workbench's documents are the union of its folders' documents, still searchable only from its own sessions. The key gains the folder id (`wbdoc:<project_id>:<folder_id>:<rel_path>`; migration `00209` re-keys the old rows) and the 2 000-document cap is per folder. A removed folder's documents leave the index; a merge drops the merged bench's rows and re-indexes its folders under the bench it merges into. A document's path is shown as `<folder>/<rel>` when the bench has more than one folder.

## PROJ-09 — a target moves only within its own workbench, never into a cycle

**Status:** Enforced (Go and Desktop — a dual path)

**Observable:** A workbench target can be moved under another target of the
same workbench, or to the top level: the agent's `update_target` with
`parent_id` (`0` = top level), and the Desktop board's drag of a list row
onto another row or its card menu's **Move to** / **Move to Top Level**. A
move is refused — and writes nothing — when the new parent is the target
itself or one of its sub-targets at any depth (`db.ErrParentCycle` / Swift
`TargetParentCycleError`), and when the target or the new parent is
on another workbench, on the personal board or missing
(`db.ErrNotInWorkbench` / `.wrongWorkbench`); `update_target` refuses both in
its Scope, before any write, and the write re-checks them in its
transaction. A move to the parent the target already has writes nothing. A
move re-derives the status of both the old and the new parent chain through
the PROJ-05 triggers (recorded as `system` in the status history, PROJ-06) and
recomputes both parents' progress. The generic reparent — `watchtower targets
update --parent` (`db.UpdateTarget`) and the Desktop's Suggest Links
(`TargetQueries.updateParent`) — refuses a cycle too, checked only when the
parent changes (in Go before the write, outside a transaction, so a
concurrent move is not serialised against it). The rule lives in Go `db.MoveWorkbenchTargetTx` and Swift
`WorkbenchQueries.moveTarget`, which are kept in step by name.

**Why locked:** Owner request (board target #186): related tickets must be
groupable on the board after they were filed. A cycle would hide a subtree
from every board reader, and a cross-workbench parent would break PROJ-01's
separation of boards.

**Test guards:**
- `internal/db/proj09_move_test.go` — `TestProj09_MoveReRollsBothParentsStatusAndProgress`,
  `TestProj09_MoveToTheTopLevel`, `TestProj09_MoveRefusesACycle`,
  `TestProj09_MoveRefusesAnotherBoard`, `TestProj09_UnchangedParentWritesNothing`,
  `TestProj09_UpdateTargetRefusesACycle`, `TestProj09_CycleCheckEndsOnAnExistingCycle`
- `internal/tools/workbench_targets_move_test.go` — `TestProj09_UpdateTargetMovesUnderAParentAndToTheTopLevel`,
  `TestProj09_UpdateTargetRefusesACycleAndOtherBoards`
- `WatchtowerDesktop/Tests/Core/WorkbenchMoveTargetTests.swift` — the `testProj09_*` Desktop twins (`testProj09_UpdateParentRefusesACycle` for Suggest Links)
- `WatchtowerDesktop/Tests/WorkbenchBoardViewModelTests.swift::testMoveReportsBothRolledUpParentsAndExpandsTheNewOne`
  (both rolled-up parents count as the owner's writes)
- `internal/workbenchfolders/merge_test.go` — `TestProj09_MergeMovesEveryTargetWithItsTree` (the merge amendment below)

**Locked since:** 2026-10-02

*2026-11-18 amendment (multi-folder workbench, spec §6.13, ask #1548):* merging
bench B into bench A (`workbench merge --from B --into A`,
`workbenchfolders.Merge`) moves every target of B, with its tree intact —
parents, children and statuses — onto A's board, each in A's first column of
its status (PROJ-19); PROJ-05's rollup is suspended for that one update (the
trees move whole) and works on the moved tree afterwards. This is the only way
a target leaves its workbench; a single target's move stays within its own.

*2026-12-29 amendment (#3907, additive, no guard relaxed):* a session handed to Watchman with a goal (armed, goal not reached) has the new top-level targets of its `create_targets` nested under the target it is bound to (the goal's target or one under it), and the result carries a `note`; a failed session or arming lookup fails the call and creates nothing (they are never created at the top level instead). `set_session_target` warns when the session leaves the goal (a target outside its subtree, or none) and never refuses for it. Guard of the nesting, the warning and the failed arming read: `internal/tools` `TestCreateTargets_ArmedSessionNestsUnderGoal`, `TestCreateTargets_NoSessionStaysTopLevel`, `TestCreateTargets_ArmingReadFailureWritesNothing`, `TestSetSessionTarget_*`.

## PROJ-10 — a branch switch from the header never loses work, never runs unconfirmed, never pops the install dialog

**Status:** Enforced (Go and Desktop; the rule lives in Go; owner approved 2026-10-03; amended 2026-10-12 to the session's worktree, owner approved in ask #188, board #569; amended 2026-10-16 for fetching origin and checking out a remote-only branch, owner approved 2026-10-12, ask #175, board #563)

**Observable:** Branch switching from the Workbench header never loses work,
never switches without the owner's confirmation, and never runs git where it
could pop the developer-tools install dialog. The branch button and popover
never run git in the Desktop: every branch read and write is `watchtower
workbench git status|branches|switch|create|fetch|checkout --workbench N --json`
(`cmd/workbench_git.go`, `internal/workbenchgit`). Known exception outside the
branch UI: the code viewer's FILES git marks (`CodeFilesCenter.refreshGit` →
`GitStatusSnapshot.read`, WatchtowerCore) run `git status` from the Desktop.
That reader never runs the `/usr/bin/git` shim either (`MemoryVaultGit.gitPath`:
the active developer directory's git, the Command Line Tools', Homebrew's), but
it spawns `xcode-select -p` to find the developer directory and has no
outside-a-repository pre-check, so the "no stray process" bullet below is Go's
rule, not the marks reader's.
- **The code viewer's edits are on disk first.** Before every `switch` (the
  first try and a confirmed resend; not `create`, which swaps no files) the
  Desktop pulls the editor page's unsent edits and saves every dirty buffer of
  the workbench or of any workbench inside the repository's work tree, so Go's
  dirty check sees them and a stash takes them. A buffer whose edits cannot be
  written (a conflict, a deleted or unreadable file, a write error) holds the
  switch in the Desktop — "Save or discard the edits in <file> first — they
  are not on disk yet." — and nothing is sent to Go. Unlike a close or a
  rename, an editor page that fails to hand over its unsent edits, or does
  not answer within 2 s, holds the switch too ("The editor did not hand over
  its latest edits — try again."; nothing sent); edits it hands over later
  still reach their buffers.
- **No shim, no stray process.** git is located by `internal/gitbin` without
  spawning anything (`$DEVELOPER_DIR`, the `xcode_select_link` target, the
  Command Line Tools, Xcode.app, Homebrew) and is never `/usr/bin/git` — the
  xcrun shim — nor a PATH lookup on darwin, nor a candidate symlinked to the
  shim. No git found → `git_available:false`, no git process, and the header
  shows no branch button (no install dialog, ever). No git process runs in a
  folder outside a repository (`gitbin.InsideRepository` first).
- **Guards before any write, in order:** status readable → an exact local
  branch name (option-like names never match) → not already on it → not
  checked out in another worktree → no merge/rebase/cherry-pick/revert/bisect
  in progress and no unmerged paths → the owner's confirmations. A refusal is
  final (no flag overrides it); a missing confirmation returns
  `needs_confirmation` (`uncommitted_changes` without `--stash`,
  `agent_running` without `--confirm-agent`) and writes nothing.
- **Confirmation comes from the owner.** The Desktop's first `switch` carries
  no confirmation flag; it resends `--stash`/`--confirm-agent` only after the
  owner chose the dialog's primary button, with exactly the flags that dialog
  named; Cancel sends nothing. `--agent-running` is the Desktop's fact (a
  live embedded Claude Code session of the workbench, or one whose folder is
  in the repository's work tree), re-read on every resend, so a session
  started after the owner confirmed a stash is asked about again; a
  confirmation the app does not understand is never sent back as confirmed.
- **Work is never lost.** Uncommitted changes (untracked included) are only
  ever moved into a stash entry with a nonce-tagged message
  (`watchtower: switching from <cur> to <B> [<nonce>]`), found afterwards by
  that exact message — never the stack's tip, which another worktree or
  session may own — and applied back by its sha (`stash apply --index`) when
  the switch fails without moving HEAD. The entry is never popped or dropped,
  and the switch is `git switch --no-guess --no-overwrite-ignore`: no force,
  discard, reset, clean or checkout ever runs, and an ignored file the target
  branch tracks is never overwritten. A switch that failed after HEAD moved
  (a failing hook) counts as switched and leaves the stash alone. The
  envelope names the entry and its sha, and the Desktop shows the
  `git stash apply <sha>` that brings it back.

Since 2026-10-16 (board #563, owner approved 2026-10-12, ask #175):
- **Fetch moves only origin's refs and never asks for anything.** `workbench
  git fetch` runs `git fetch --prune --no-recurse-submodules
  --no-auto-maintenance --upload-pack=git-upload-pack origin` — the
  remote-tracking refs of origin only (a branch deleted there is pruned, so
  a local branch tracking it reads `upstream_gone`); the work tree, the
  index, the stash and every local branch stay as they are, and no pull,
  merge or push ever runs. It is bounded at 20 s (`timed_out`) and killed
  with its whole process group (git's ssh or remote-http child included).
  No prompt or dialog can come from git, ssh or a credential helper:
  `GIT_TERMINAL_PROMPT=0`,
  `GIT_SSH_COMMAND=ssh -o BatchMode=yes -o ConnectTimeout=10`, empty
  `GIT_ASKPASS`/`SSH_ASKPASS` with `SSH_ASKPASS_REQUIRE=never` (an empty
  `GIT_ASKPASS` outranks `core.askPass`), and `-c credential.helper=`, which
  clears every credential helper — the folder's and the owner's global ones
  (osxkeychain and gh read the Keychain, which can raise a system dialog). It
  also runs nothing the folder's config names: the background read's `-c`
  set (no fsmonitor, no hooks), `-c core.alternateRefsCommand=true` (git runs
  the folder's through the shell while negotiating when the repository has
  alternates), git's own upload-pack (`--upload-pack`: `-c` cannot override
  `remote.origin.uploadpack`), no proxy command (`GIT_PROXY_COMMAND=`), and
  only the network transports (`GIT_ALLOW_PROTOCOL=git:http:https:ssh` — no
  `ext::`, no remote helper, and no path remote: a `file` origin, or one an
  `insteadOf` rewrites to a path, could read any folder on the Mac, and one
  macOS guards would raise a privacy prompt attributed to Watchtower). A
  custom `core.sshCommand` is therefore not used by this fetch
  (`~/.ssh/config` still is). The automatic fetch (`--unattended`, the
  Desktop's background one) also keeps ssh away from the owner's ssh agent
  and the Keychain (`SSH_AUTH_SOCK=` and `-o IdentityAgent=none -o
  ProxyJump=none -o ProxyCommand=none -o IgnoreUnknown=* -o UseKeychain=no`;
  command-line options outrank `~/.ssh/config`, and no jump-host ssh or
  proxy program from it runs), so an agent set up to approve each use (a
  password manager's agent, `ssh-add -c`) is never asked and never shows its
  prompt — an origin reachable only through a jump host then fetches from
  the Fetch button only; only a fetch the owner starts (the Fetch
  button) may use the agent, whose approval the owner then expects. A remote that needs a password, a locked key or
  a host-key confirmation fails with git's words in `error`; the Desktop
  shows a quiet "Couldn't fetch origin: …" in the popover and the branch list
  keeps working on the local refs. A repository without an origin remote
  answers `no_remote` and runs no fetch. The `--folder` rule below applies.
- **The Desktop fetches rarely and one at a time.** Opening the popover
  fetches in the background only when the last try for that repository (its
  common dir, shared by its worktrees) started over 5 minutes ago — a failed
  try counts, so an offline Mac does not retry on every open, and so does
  one that found no origin (checked again once due); that fetch is sent
  `--unattended`. The Fetch button fetches at once, as the owner's own. A fetch never starts while one runs for the same
  repository, and the view model, not the popover, owns it: closing the
  popover never cancels a fetch half way. The list shows at once and is read
  again after a successful fetch.
- **A remote-only branch is checked out behind every rule above.**
  `workbench git branches` lists `remote_only` — origin's branches no local
  branch is named after or tracks (origin/HEAD is not a branch) — and
  `workbench git checkout --branch B` makes the local branch B tracking
  `origin/B` and switches to it with `git switch --no-guess
  --no-overwrite-ignore --track=direct -c B refs/remotes/origin/B`. Guards,
  in order: status readable → an exact remote-only name (option-like names
  never match; a local branch of that name is refused as `exists`) → no
  operation in progress and no unmerged paths → the owner's confirmations
  (`uncommitted_changes` without `--stash`, `agent_running` without
  `--confirm-agent`); a missing confirmation writes nothing, not even the
  branch. The stash, its nonce-tagged message, its restore by sha after a
  failed switch and the no-force rule are the switch's; checkout fetches
  nothing (the remote-tracking ref is the last fetch's). The Desktop sends it
  through the switch's flow: the code viewer's edits saved first, a first
  call without a confirmation flag, the dialog's flags resent as `checkout`.

Since 2026-10-12 (board #565/#569, owner approved 2026-10-12, ask #188): the
branch button and popover work on the worktree of the session the page shows
— the workbench folder when the page holds no session or the session's place
is the main folder, unknown, stale, outside the repository or removed.
Amended 2026-10-31 (owner approved, asks #783, #788): a page holding no
session but showing the Files pane (a FILES click puts it in a lone
terminal's place) counts as showing the workbench's active live agent
session (`TerminalCenter.activeSession`), so the button follows that
session's worktree; the board or analytics alone stay on the workbench folder.
`workbench git status|branches|switch|create` take `--folder F` (the Desktop
passes it for a worktree root only, so the main folder's argv is unchanged;
since board #563 `fetch` and `checkout` take the same rule). Go first lists
the repository's worktrees with git run in the workbench folder and accepts F
only when it is the workbench folder, inside it, or inside a listed worktree
(the longest match wins; paths compare case-insensitively on macOS); anything
else is refused (`folder_not_a_worktree`, `refused_detail` `outside` or
`missing`) — or, for `status`, reported as `folder_scope` `outside`/`missing`
with the main folder's status — before any git runs in F. An F that cannot be
read (any realpath failure but "does not exist") is never `outside`: `status`
answers `folder_scope: ""` with `status_ok: false` ("reading the folder: …")
and `branches`/`switch`/`create` refuse it as `folder_unreadable`; a failed
worktree listing is likewise scope `""` (status) or `git_failed`. The Desktop
lets a worktree root's branch menu write only with a status Go read in that
very worktree (`folder_scope: worktree`, `folder_root` that root): any other
answer is not stored as that root's status, the popover says the branch menu
is unavailable, and switch and create send nothing. Every rule above applies
to that worktree: the code viewer's edits saved first are those of its root
(and of any workbench's main root inside its work tree, never another
worktree's), the guards and confirmations are checked there, and
`--agent-running` is a live embedded agent session whose place is that work
tree, whose place is unknown, stale or removed (it may be anywhere), or —
another workbench's or a standalone row — whose folder is in that work tree.
A session of this workbench known to work in another worktree no longer
counts.

**Why locked:** Owner request (board target #233). Switching branches swaps
every file in the folder: done silently it can bury the owner's edits or pull
the files out from under a working agent, and the shared stash stack makes a
naive `stash pop` take another session's work. On a Mac without the
developer tools, a single `/usr/bin/git` call raises a system install dialog
attributed to Watchtower.

**Test guards:**
- `internal/workbenchgit/switch_test.go` — `TestProj10_RefusesDirtyWithoutStash`,
  `TestProj10_RefusesAgentRunningWithoutConfirm`, `TestProj10_ListsBothConfirmations`,
  `TestProj10_StashAndSwitch`, `TestProj10_ConfirmedAgentSwitches`,
  `TestProj10_CheckedOutElsewhereIsRefusedWithAllFlags`, `TestProj10_UnknownOrOptionLikeBranchIsRefused`,
  `TestProj10_OperationInProgressIsRefused`, `TestProj10_FailedSwitchRestoresTheStash`,
  `TestProj10_AlreadyOnBranchIsANoOp`, `TestProj10_DetachedSwitchesAwayWithTheDirtyGuard`,
  `TestProj10_NoGitIsRefused`, `TestProj10_NeverForcesOrDiscards`, `TestProj10_CreateCarriesTheChanges`,
  `TestProj10_CreateRefusesAnExistingBranch`, `TestProj10_CreateRefusesAnInvalidName`,
  `TestProj10_FailedSwitchLeavesAForeignStashAlone`, `TestProj10_FailedSwitchRestoresOursPastAConcurrentStash`,
  `TestProj10_FailedStashPushReportsTheStashItMade`, `TestProj10_FailingHookAfterTheSwitchCountsAsSwitched`,
  `TestProj10_SwitchNeverOverwritesAnIgnoredFile`, `TestProj10_GitFailureIsRefusedAsGitFailed`,
  `TestProj10_CanceledSwitchStillReadsTheStatusAfter`, `TestProj10_CheckRefFormatFailureIsNotAnInvalidName`
- `internal/gitbin/gitbin_test.go` — `TestLocate_DarwinOrder`, `TestLocate_NeverTheShim`,
  `TestLocate_NoneFound`, `TestInsideRepository`
- `internal/workbenchgit/status_test.go` — `TestReadStatus_NoGitOutsideARepository`,
  `TestReadStatus_GitUnavailableRunsNothing`, `TestReadStatus_RunsTheLocatedBinary`,
  `TestReadStatus_IgnoresInheritedRepositoryEnvironment`
- `WatchtowerDesktop/Tests/WorkbenchesViewModelGitTests.swift` — `testProj10_ADirtyRefusalWaitsForTheOwnerWithNoSecondCall`,
  `testProj10_ConfirmResendsWithStash`, `testProj10_CancelClearsThePendingSwitchWithNoCall`,
  `testProj10_TheShownConfirmationGoesThroughAfterTheDialogClearedIt`, `testProj10_ALiveSessionIsReportedAndItsConfirmationResent`,
  `testProj10_ASessionStartedAfterAStashConfirmationIsAskedAbout`, `testProj10_ASessionThatExitedBeforeTheConfirmationIsNotReported`,
  `testProj10_ASessionAtTheRepositoryRootOfASubfolderWorkbenchIsReported`, `testProj10_APendingConfirmationIsDroppedWhenTheBranchMoved`,
  `testProj10_APendingConfirmationIsDroppedOnceTheFolderIsOnItsBranch`, `testProj10_NoGitHidesTheButton`,
  `testProj10_TheStashNoteStaysUntilDismissedOrReplaced`, `testProj10_ASwitchFirstSavesTheCodeViewersEdits`,
  `testProj10_AnEditThatCannotBeSavedHoldsTheSwitch`, `testProj10_NoUnsavedEditsInTheWorkTreeLeaveTheSwitchAsItWas`,
  `testProj10_AnEditorThatDoesNotAnswerHoldsTheSwitch`, `testProj10_AnEditorThatTimesOutHoldsTheSwitch`
- `WatchtowerDesktop/Tests/Core/WorkbenchGitDecodingTests.swift::testProj10_UnknownConfirmationsAreKeptApart`
- Board #565, the session's worktree (2026-10-12, ask #188): `internal/workbenchgit/folder_test.go::TestProj10_FolderOutsideTheWorktreesIsRefusedBeforeGit`; `internal/workbenchgit/switch_test.go::TestProj10_GuardsRunInTheSessionsWorktree` (two worktrees of one repo: a dirty worktree refuses without `--stash` while the main folder is clean; a branch checked out in the main folder is refused there); `cmd/workbench_git_test.go::TestProj10_FolderFlagEnvelopeAndRefusal`; `WatchtowerDesktop/Tests/WorkbenchesViewModelGitTests.swift` — `testProj10_TheBranchMenuFollowsTheSessionsWorktree`, `testProj10_ASessionInAnotherWorktreeIsNotReportedAnUnknownOneIs`, `testProj10_ASwitchInAWorktreeSavesThatWorktreesEdits`; supporting: `internal/workbenchgit/folder_test.go` (`TestResolveFolderScopes`, `TestResolveFolderUnreadableRequestedIsUnresolved`, `TestResolveFolderGitFailureIsAnError`, `TestResolveFolderIgnoresCaseOnMacOS`), `cmd/workbench_git_test.go` (`TestWorkbenchGitStatusWithoutFolderIsUnchanged`, `TestWorkbenchGit_FolderUnreadable`, `TestWorkbenchGit_FolderListingFailure`); every existing `TestProj10_*`/`testProj10_*` above unchanged
- Board #563, fetch and remote-only checkout (2026-10-16, ask #175): `internal/workbenchgit/checkout_test.go` — `TestProj10_CheckoutMakesALocalTrackingBranch`, `TestProj10_CheckoutRefusesDirtyWithoutStash`, `TestProj10_CheckoutStashesWhatTheOwnerConfirmed`, `TestProj10_CheckoutRefusesALocalOrUnknownName`, `TestProj10_CheckoutOperationInProgressIsRefused`, `TestProj10_FailedCheckoutRestoresTheStash`, `TestProj10_CheckoutNeverForcesOrFetches`; `cmd/workbench_git_test.go::TestProj10_FetchAndCheckOutARemoteOnlyBranch`; `WatchtowerDesktop/Tests/WorkbenchesViewModelGitFetchTests.swift` — `testProj10_ACheckOutWaitsForTheOwnerAndResendsWhatTheyConfirmed`, `testProj10_ARefusedCheckOutSaysWhy`; supporting: `internal/workbenchgit/fetch_test.go` (`TestFetch_UpdatesTheCountersAndNeverTheWorkTree`, `TestFetch_NoOriginRunsNoFetch`, `TestFetch_OutsideARepositoryRunsNoGit`, `TestFetch_UnreachableRemoteRunsNoFolderCommand`, `TestFetch_AuthenticationRunsNoHelperOrPrompt`, `TestFetch_SSHRunsInBatchModeWithNoAskpass`, `TestFetch_PathRemoteIsRefused`, `TestFetch_RunsNoAlternateRefsCommand`, `TestFetch_TimeoutIsReported`), `internal/gitbin/run_test.go` (`TestExecFetch_NoPromptEnvironment`, `TestExecFetch_KillsTheProcessGroup`), `WatchtowerDesktop/Tests/WorkbenchesViewModelGitFetchTests.swift` (the background fetch, its rarity, one fetch per repository outliving the popover, the quiet failure note), `WatchtowerDesktop/Tests/Core/WorkbenchFetchTests.swift`; every existing `TestProj10_*`/`testProj10_*` and `TestProj07_*` unchanged
- Multi-folder workbench (2026-11-18, board #2003, ask #1545) — `internal/workbenchgit/folder_test.go` (`TestProj10_ResolveFolderPicksTheContainingBenchFolder`, `TestProj10_WorktreeOfAnotherRepoInsideAFolderIsThatRepos`); `WatchtowerDesktop/Tests/WorkbenchesViewModelFoldersTests.swift::testProj10_HeaderCrumbFollowsTheActiveSessionsFolder`

**Locked since:** 2026-10-03 (proposed 2026-10-02)

*2026-11-18 amendment (multi-folder workbench, spec `docs/superpowers/specs/2026-11-18-multi-folder-workbench-design.md` §6.8, §8; **owner approved in ask #1545**):* the header branch switch, fetch, refs watcher and the 15 s poll follow the active session's folder (or the selected FILES root) — every rule above applies per folder. `workbench git … --folder P` resolves P against the bench folder that contains it (`workbenchgit.ResolveFolder` gets the folder list), and `--workbench-folder F` (id, name or path) picks the folder whose repository is used; without either, the home folder.

*2026-12-09 note (compact strip, spec `docs/superpowers/specs/2026-12-09-workbench-header-compact-design.md` §2, asks #2272–#2274): controls moved, no contract changed.* On a session's strip the branch popover now opens from the folder chip (`WorkbenchFolderChip`) instead of the branch crumb; the popover, `crumbsPane` and every rule above are unchanged. The title row keeps its branch button.

## PROJ-11 — session state hooks never steer the session's agent and never show a stale state (v1 limits below)

**Status:** Enforced (Go and Desktop; owner approved 2026-10-03; amended 2026-10-03 to the session report's state set, owner-approved in the states brainstorm, and 2026-10-04 to the turn order of board #368, see the changelog; amended 2026-10-10 with the owner's approval, board #411, ask #139; amended 2026-10-11 for the chat question columns, owner approved in ask #148, board #395; amended 2026-10-11 for teammates in their turn, owner approved in ask #167, board #543; amended 2026-10-12 for Codex sessions — the heading said "never steer Claude Code" —, owner approved with the Codex design spec in ask #189, board #399; amended 2026-10-12 for Ready to check, owner approved 2026-10-12, ask #195, board #534; amended 2026-10-12 for the session's working directory, owner approved in ask #188, board #566; amended 2026-10-14 for the worktree ledger of the session cleanup, owner approved 2026-10-12 in ask #193, board #535; amended 2026-11-05 for a Codex turn's failure read from its rollout and the Codex Interrupt hook, owner approved in ask #499, board #959; amended 2026-11-06 for the tool start and the failed tool as working signals and the longer lock wait, owner approved in ask #525, board #988; amended 2026-11-07 for the interrupt's turn end (board #1019) and the ledger's last sighting (board #1018), owner approved in ask #576; amended 2026-11-18 for Spec review, owner approved in asks #1492 and #1497, board #1945; amended 2026-12-27 for computer-use dialogs drawn in the terminal, board #3700, owner approved in ask #3202)

**Observable:** `workbench session-state --workbench N` (installed async,
`"timeout": 5`, under `UserPromptSubmit`, `Notification`, `PostToolUse`,
`StopFailure`, since 2026-10-10 `SubagentStop`, since 2026-10-11
`SubagentStart` and, since 2026-11-06, `PreToolUse` (matcher `"*"`) and
`PostToolUseFailure` — eight state hooks; the
first four are the core ones, and only they gate the Stop hook's state write
and the run mark, so a folder installed before `SubagentStop`,
`SubagentStart`, `PreToolUse` or `PostToolUseFailure` keeps recording until
Repair, while `integrate status` reports `state_hooks` only with all eight) and the Stop hook's state write (PROJ-07 note) never print to
stdout, never exit non-zero, never block or delay a prompt (async entries),
and do nothing without `WATCHTOWER_TERMINAL_SESSION_ID` (stdin unread). They
write only workbench N's `claude` row whose stored `agent_session_id` equals
the payload's `session_id` (a nested `claude -p` that inherited the variable
never moves the row), never replace a newer state with an older one (an
event time not later than the stored `agent_state_at` writes nothing), and
never rewrite an unchanged state. Since 2026-10-04 (board #368) a turn's
Stop and its main-thread tool results are ordered by the turn, not by when
their hook processes started: the Stop hook records the transcript's size
(`agent_turn_end`) before its drift check and again with its `waiting` (also
over a stored `waiting`), and a conversation switch drops it with the old
transcript; a main-thread `PostToolUse` whose `tool_use_id`
the transcript places before it writes nothing, and its write lands only
while the turn end it checked still holds; the Stop's `waiting` replaces a
`working` a main-thread `PostToolUse` wrote (`agent_tool_run`) even when
stamped later, keeping the later `agent_state_at`. A prompt's, a
notification's or a subagent's state keeps the time order (owner decision,
ask #20: a granted subagent shows working), and a tool call the transcript
cannot place falls back to it. The Desktop shows a stored hook state only
for the process run it was written in (the row is live and `agent_state_at`
is not earlier than that run's start, `SessionAgentStatus.effective`).

Since 2026-10-03 (the session report's state set, spec
`2026-10-03-workbench-session-report-design.md` Part 4b): the stored
`waiting` means the turn is over and shows **Stopped** (grey), never
"waiting for you". "Waiting for you" (orange) comes only from an open ask of
the session (`owner_asks.session_id`, `status = 'open'`) or a permission
dialog (`approval`, **Needs approval**); since 2026-10-12 (below) only an open
`question` ask keeps it — open asks that are all checks or reviews show
**Ready to check** instead. A StopFailure stores `waiting` with
`agent_failed_at` (= that write's `agent_state_at`) and `agent_error` (the
payload's top-level `error`, one line, ≤ 60 runes; `''` when missing) and
shows **Error** (red). `finish_session` stores `finished_at`/`finish_summary`
and shows **Finished** (blue; orange while the session has an open `question` ask; Ready to check below while
every open ask is a check or a review)
whether or not the session runs. A write that changes the state into
`working` (a UserPromptSubmit, a PostToolUse out of waiting or approval, or
since 2026-11-06 a main-thread PreToolUse or PostToolUseFailure out of
waiting: a turn the agent started itself is a new turn) clears `finished_at` and the
error in the same statement (`finish_summary` is kept); a `working` over a
stored `working` clears `finished_at` only for a UserPromptSubmit, never for
a PostToolUse (that is `finish_session`'s own turn); an
`approval` write and the SessionStart clear of a new run also clear the
error, while a plain `waiting` (the `idle_prompt` notice, the Stop hook)
over a failed one writes nothing, so the error stays until the owner acts;
a StopFailure with another error replaces the stored one and its time.
The order is: approval > error > working > agents working (since 2026-10-10, below) > ready to check (since
2026-10-12, below) > finished > open ask > spec review (since 2026-11-18, below) > stopped > running > not started,
the first match winning. The hook states (approval,
error, working, stopped) stay run-scoped; finished and the open asks are
not, so a session that is not live shows them as a ring in their colour.
`SessionAgentNoticePolicy` announces each transition of a live session into
needs approval, error, stopped or finished at most once, only while the app
is inactive; waiting on an ask, ready to check, or working with asks, gets no state notice (the ask's own notice announced
it).

Since 2026-10-10 (board #411, owner approved, ask #139): the Stop hook also
stores the count of in-flight background subagents its input reports
(`background_tasks` entries of type `subagent` or `workflow`;
`agent_background`, `agent_background_at`; NULL when none or the field is
absent). Only the Stop's write sets a count; a UserPromptSubmit, a
main-thread PostToolUse, a subagent's tool result over Needs approval
(Working, ask #20), a StopFailure, the `idle_prompt` notice, a new run and a
conversation switch clear it; a Stop repeating the same count only refreshes
`agent_background_at`; a subagent's PostToolUse over `waiting` only
refreshes `agent_background_at`, and a `SubagentStop` (async state hook)
only lowers the count, never below its own snapshot, ignoring an empty
`agent_type`. Neither touches `agent_state`, `agent_state_at`, `finished_at`
or the turn order. The Desktop shows a trusted `waiting` with a count > 0
(ended only by the probe below), or lowered to 0 in the last 120 s, as
**Agents working** (green, the count in the caption, `?` and the ask count
with open asks). The order becomes approval > error > working > agents
working > finished > open ask > stopped > running > not started. Agents
working is never announced; it counts as at the prompt (`isAtPrompt`) and
gets an ask answer's Return like Stopped.

Since 2026-10-11 (board #543, owner approved, ask #167: "only while they
work"): a named teammate counts while it is inside its own turn. The
`SubagentStart` and `SubagentStop` hooks of an agent with an `agent_id` and
a non-empty `agent_type` record that agent's turn in `agent_turns` (Go only;
the last start and stop stamps per `agent_id`, each only moving forward;
open while the start is later), whatever the row's state — a teammate works
across the main agent's turns — and nothing else: `SubagentStart` never
writes a state, its time, `finished_at`, the turn order or the count. The
count the Stop stores and a `SubagentStop` lowers to is: the `subagent` and
`workflow` entries whose id is not a closed turn (a finished subagent the
list still carries no longer counts), plus the open turns no entry lists, at
most one per `teammate` entry (an idle teammate, or one whose stop never
came once no teammate is listed, does not count). Only the Stop's write
still sets a count; a teammate starting a turn over Stopped shows from the
main agent's next Stop. A new run and a conversation switch clear
`agent_turns`' turns; a main turn does not. Since 2026-12-15 (agent bus,
ask #2649, decision #193) a conversation switch (`/clear`, a `compact` or
`fork` onto another id) keeps the run's mark (`agent_turns`' `since`):
the same process switched conversations, it did not start a new run, and
the agent bus reads the mark as "the row ran" (`agentbus.ReasonNotStarted`).
The Desktop's Start fresh drops the mark, and its undo restores it.

Since 2026-11-10 (board #1710, owner approved the fix in ask #1195; the
`SubagentStart` guard change in ask #1198): the count follows the agent tree
Claude Code records beside the transcript (`parentAgentId` in
`<session>/subagents/agent-<id>.meta.json`, read by Go only, nothing else
decoded; missing or unreadable = no parent and the rule above). A subagent
that ended its turn to wait for its own background agents counts while one
of them works (listed and not closed, or in its turn), listed itself or
not, the stopping agent included; an open turn no entry lists counts as
work when a listed subagent is above it, otherwise it stays in the teammate
cap; a finished subagent with nothing working below it still does not count.
A `SubagentStart` over a `waiting` whose count the Stop started (0
included; NULL never) raises the count to the agents in a turn plus the
agents waiting on them when that is higher, and stamps
`agent_background_at`; it still never writes a state, its time,
`finished_at` or the turn order, and over NULL or another state it records
only its turn. Only the Stop starts a count; a `SubagentStop` still only
lowers it. Codex is unchanged (its `SubagentStart` records the turn only).

Since 2026-10-12 (board #534, owner approved 2026-10-12, ask #195): a session with open asks none of which is a
`question` — every one a `check` or a `review` — shows **Ready to check · ask #N** (**Ready for review** when
every one is a review; "· M asks" with more than one), purple with a checklist glyph, instead of Finished or
Waiting for you; one open `question` keeps Waiting for you, or Finished in orange. Like the open asks it is not
run-scoped: a session that is not live shows it as a ring. Working and Agents working keep their kind with only
checks or reviews open and show the ask count beside a checklist glyph instead of `?`. Ready to check counts as
at the prompt (`isAtPrompt`) like Waiting for you, and an ask answer's Return into it follows PROJ-12 unchanged.
An ask notice of a check or review reads "Ready to check: <title>" / "Ready for review: <title>".

Since 2026-11-10 (board #1712, owner request "fix exactly this"): the Stop
also stores the background shells its input lists (`background_tasks`
entries of type `shell`, a `run_in_background` Bash that wakes the agent when
it exits) in `agent_background_shells`, beside the agent count; when either is
above zero both are stored (the agent count may be 0), else all three columns
are NULL. A `SubagentStop` lowers the shells to its snapshot like the agents;
everything that clears the agent count clears the shells, except the
`idle_prompt` notice (Claude Code holds it back only for background agents):
over counted shells it ends only the agents and keeps the shells and their
report time. A trusted `waiting`
with shells counted under 2 hours ago (`SessionBackgroundPolicy.shellCap`, Go
`sessionstate.BackgroundShellCap`; shells end on the clock, agents never do)
shows as Agents working's kind with the caption **Background task running** /
**N background tasks running** (hourglass glyph; agents win the caption when
both run). The resting state's caption **Stopped** reads **Idle** since the
same change; its kind id stays `stopped`.
Ask #1217 (owner: notify at once): shells never hold the turn-end notice
back — a shells-only background is announced as the kind it rests in without
them (none while only checks/reviews are open, then finished when
`finished_at` is set, none while a question is open, else stopped, "<title>
is idle") at its `agent_state_at`, which nothing about the shells moves, so
their end is no second notice; background agents still hold it.

A count with no report for 30 minutes is probed, never ended on the clock
alone. The probe (Go, no model turn) reads Claude Code's session registry
entry for the session (`~/.claude/sessions/<pid>.json`, matched by
`sessionId`): `busy` keeps Agents working; `waiting` leaves the row alone;
`shell` ends only the subagent count when shells were counted (since
2026-11-10, #1712: the shells still run; no write when no agent was counted)
and ends the count otherwise; `idle`, a missing or unknown status, no entry or a dead process
ends the count — a compare-and-clear on `agent_background_at` written by Go
only — and the row then reads Stopped (or its ask / finished state) with one
notice. A reading the probe could not take (a `ps` that cannot answer, a
registry with no readable entry file) is a failed probe, never "gone". Two
consecutive failed probes for the same count show it as over without a
write.

Since 2026-10-11 (owner asks v2, board #395, owner approved in ask #148):
the chat question columns (`chat_question`, `chat_question_at`, PROJ-13) are
written by the ask guard, the state hooks' clears and the escalation only,
and never change a state, its time, `finished_at`, the turn order or the
background count; a new run or conversation also clears them. The state
hooks' clears are a `UserPromptSubmit` whose event time is later than
`chat_question_at` (whatever its own state write does — a failed clear never
skips that write) and a main-thread `PostToolUse` whose `working` write ends
a stored `waiting`; a subagent's tool result, a `SubagentStart` or `SubagentStop`, a
notification and a StopFailure keep the question.

Since 2026-10-12 (board #565/#566, owner approved 2026-10-12, ask #188): the
state hooks, the Stop hook's state write and the `SessionStart` run mark also
record the main agent's working directory — the input's `cwd` from an event
without `agent_id` (a subagent's or teammate's event, a `SubagentStart` and a
`SubagentStop` never record one; a relative path, one over 4096 bytes or one
holding a NUL or a line break is ignored) — in `agent_cwd` with its event
time in `agent_cwd_at` (migration `00110`); a `codex` row's hooks record it
the same way. It rides in the state write's own UPDATE when one is made;
otherwise it is written alone only when it differs from the stored cwd, its
event is later than `agent_cwd_at` and not earlier than the run mark, so an
unchanged cwd writes nothing, an older report never replaces a newer one and
a late hook of the previous run never records one. A cwd never changes a
state, its time, `finished_at`, the error, the turn order, the background
count, the agent turns or the chat question, and never turns a repeat into a
state write. The run mark stores the new run's cwd (none when its input has
none), the no-hooks clear removes it, a conversation switch keeps it. The
hooks run no git, and the row readers that predate migration `00110`
(`GetTerminalSession`) read neither column. The Desktop trusts the cwd of a
live row only when `agent_cwd_at` is not earlier than that run's start — the
row's own run mark (`agent_turns`' `since`), never a Desktop launch time; a
live row without a readable run mark or stamp has no trusted cwd, and its
place is unknown. Since 2026-12-15 (ask #2649) the mark survives a
conversation switch, so a cwd reported before `/clear` or a compaction
stays trusted for the rest of the run. Since 2026-12-01 (board #1189), Desktop-only: a workbench `shell` row has no hook, and its cwd is its `folder_path`, trusted without a stamp; agent rows are unchanged. Output and exit code are unchanged.

Since 2026-10-14 (board #535, session cleanup, PROJ-18): the state hooks
also record, for any agent of the session, the worktree root and branch its
event's `cwd` resolves to (`terminal_session_worktrees`, migration `00111`),
only when that pair is new for the session, at most 64 pairs, resolved
without running git; a ledger failure is one stderr line and never fails or
changes the state write. Unlike the session's place above, subagents and
teammates count here (a worktree-isolated subagent's worktree is the one a
cleanup must find), and a codex row records too. The pair comes from the
symlink-resolved `cwd` (or its nearest existing ancestor), a walk up for
`.git` (`internal/gitdir`; an unreadable `.git` stops the walk) and a read
of the worktree's `HEAD` file — `""` for a detached HEAD or an unreadable
one, still recorded. A known pair already seen in the current run (its
`last_at`, else `first_at`, at or after the run mark) or a full session is
seen by one read-only read and writes nothing (no write lock); a known pair
last seen before a readable run mark gets one `UPDATE` of its `last_at` to
the event's time (board #1018, migration `00174`; `first_at` never changes),
in its own transaction after the state write. `last_at` only moves
forward; concurrent hooks of one run that both find the pair stale may both
write it (the later stamp wins), so the move costs at most a few writes per
pair per run, never a wrong value; a pair whose run mark is unreadable is
not touched (it counts in the run it was first seen in). A failed move is
one stderr line `watchtower: session worktree sighting not moved: …` after
the state write and never fails or changes it; a new pair is written by
`INSERT OR IGNORE` in its own transaction after the event's state write has
committed, never inside it. No `cwd`, an unresolvable one, one outside any
repository or a conversation that is not the row's records nothing. The
"session full" stderr line comes at most once per hook process.

Since 2026-11-06 (board #988, owner approved in ask #525: "a working agent
is always Working"; the `PostToolUseFailure`-over-`approval` rule: owner approved in
ask #527): a `PostToolUseFailure` (a tool ran and failed) is a
`PostToolUse` in every respect — on the main thread out of `waiting` or
`approval`, in a subagent only over `approval` plus the background heartbeat
— except a tool the owner interrupted (`is_interrupt: true`): no Stop
follows an interrupt, so a main-thread one records `waiting` (over
`working` or `approval`, under the turn order below; it clears no count or
question beyond a plain `waiting`) and a subagent's records nothing. A main-thread `PreToolUse` (a tool
starts) records `working` out of `waiting`, out of the run mark (a stamp
with no state) or a row with nothing stored, but never over `approval` (it
fires before the tool's permission dialog; the guard is in the read and in
the guarded `UPDATE`). Both keep a main-thread `PostToolUse`'s turn order: the
transcript placement of the call's `tool_use_id`, `agent_tool_run`, the write
landing only while the turn end it checked still holds, and the Stop's
`waiting` replacing that `working` whatever its stamp; a call the transcript
cannot place keeps the time order. Out of `waiting` such a write also clears
the background count and the chat question, as a `PostToolUse`'s does. A
subagent's `PreToolUse` writes nothing. The async
state hooks wait up to 2 s for the write lock and try once more after a busy
lock, every write of one hook process — the worktree ledger's included —
inside one 4.5 s budget from its start
(the hook's 5 s timeout less a margin; a write or retry with no time left is
not tried and is reported as one stderr line), the state write first (a
`UserPromptSubmit` clears the chat question after it); so does the
`SessionStart` id move (`SwitchTerminalAgentSessionID`, its own 4.5 s budget);
the sync Stop hook, the run mark and Codex's synchronous hooks keep their one
1 s wait. The worktree ledger's write comes last in that shared budget, so a long
lock can leave it out (reported on stderr); the session/worktree pair's next
event tries it again (`HasSessionWorktree` is read first). Codex is unchanged (no
`PostToolUseFailure` event there, and its hooks are synchronous).

Since 2026-11-07 (board #1019, **owner approved in ask #576**, which
superseded ask #572) the interrupted main-thread tool's `waiting` also ends
the turn: the same guarded `UPDATE` (`db.AgentOrder.Interrupt`/`TurnEnd`,
under the tool run's `agent_turn_end IS <seen>` guard and the time order,
`agent_tool_run = 0`) stores the interrupted turn's end as `agent_turn_end`,
read from the transcript, never its size when the hook runs: after the
interrupted call's `tool_use` (searched from the stored turn end, or the
start with none), the start of the first user message without a tool result
that Claude Code did not write inside the turn (`isMeta`, a compaction
summary and a message of only `<system-reminder>` blocks are skipped) —
the interrupt marker or the owner's next prompt —, else the end of the last
whole line. A later async tool hook of the interrupted turn is placed
before it and writes nothing over the `waiting`; the next turn's calls are
placed after it even when already in the transcript. The turn end moves
only when the transcript places the interrupted call after the stored turn
end (or, with none stored, finds it at all); a call placed before is an
ended turn's and writes nothing; an unplaced one records `waiting` by the
time order alone with one stderr line `watchtower: interrupt: turn end not
moved: <reason>` (none for an input with no transcript path). Over a stored
`waiting` an interrupt whose turn end would move is not a repeat: it stores
the turn end (a moved turn end is a change, also in the guarded `UPDATE`).
The Stop reads the row's agent turns only when its input lists background
tasks. Accepted limits: an interrupt whose hook starts after the next
prompt's repeated `working` writes `waiting` while the new turn runs, until
that turn's next tool hook records `working`; a user message of any other
kind inside the interrupted turn ends it early; an interrupt stamped before
a later transition into `working` writes nothing.

Since 2026-10-12 (board #399, Codex): a `codex` row gets the same guarantees
from codex's own hooks, passed as launch flags (`workbench <verb> --agent
codex`, no `--workbench`): they find their row only through
`WATCHTOWER_TERMINAL_SESSION_ID` and need a row of kind `codex` with a
workbench (no variable, an unparsable id, a deleted row or another kind:
nothing written, nothing printed, exit 0); they write only when
the payload's `session_id` equals the stored id, so a codex row whose id is
still NULL accepts only its SessionStart write. Codex hooks are synchronous
(no hook outlives its turn), so there is no `agent_turn_end` and no
transcript turn-order check for codex rows. The mapping:

| Codex event | Stored write |
|---|---|
| `UserPromptSubmit` | `working` (as Claude); over a stored `working` (a turn that failed with no Stop) it moves `agent_state_at` to the prompt's time (`RestampCodexPromptTurn`, board #959), so the failed turn's error never lands on the new turn |
| `PermissionRequest` | `approval` (Claude's `Notification` `permission_prompt`) |
| `PostToolUse` | `working` over `approval`/`waiting`, ordered by time only |
| `SubagentStart` / `SubagentStop` | open / close the `agent_id` turn in `agent_turns` (only `agent_id` needed); a stop lowers the count to the open turns |
| `Stop` | the drift check, then `waiting` with the count of open turns (NULL when none); no `HasCoreStateHooks` gate (the whole hook set arrives in one argv and is trusted in one batch) |
| `Interrupt` (since 2026-11-05, board #959) | the owner's Esc, which fires no Stop: the Stop's `waiting` with the count of open turns, no drift check |
| a failed turn (since 2026-11-05, board #959; pulled by the session host since G5, board #972) | no hook (Codex has no `StopFailure`, and Stop does not fire): the session host's rollout watch (`internal/sessionhost/codexwatch.go`, one per hosted codex row while it reads `working`, `stat` every 2 s) — or, for a session whose host does not watch, the app's bridge `workbench session-probe` — reads the rollout's last turn lifecycle event; a `task_complete` carrying `error` writes the StopFailure write — `waiting`, `agent_failed_at`, `agent_error` = `codex_error_info` — through `recordAgentState(…, onlyFrom: working)` stamped with that line's time, so a turn the host and the bridge both report is written once; the next prompt clears it as for Claude |
| an interrupted turn, pulled (G5, board #972) | the host's watch reads a last `turn_aborted` and writes the Interrupt's plain `waiting` the same way (only over `working`, stamped with the line); the `Interrupt` hook above stays the main path |
| any hook event of the row's session (G5) | clears `agent_watch_issue` (below), so the watch re-arms |
| `SessionStart` | a NULL id is set on any source and the run marked; `startup`/`resume` with the same id mark the run; `resume` onto another id moves it and marks; `clear`, `fork` and a `compact` onto another id move it like Claude's switch path (no new mark — the run's mark stays, since 2026-12-15, ask #2649 — and `agent_state` stays until the next prompt); a same-id `compact` writes nothing but a changed transcript path; `startup` with another stored id writes nothing |

**Never a silent `working` (G5, spec 2026-11-05 §3.5, decision C, ask #499).**
When the watch cannot read a working codex row's rollout it marks the row not
watched instead: `terminal_sessions.agent_watch_issue` (migration 00175:
`missing`/`permission`/`compressed`/`unreadable`) and `agent_watch_issue_at`,
written by `db.SetAgentWatchIssue` only over a `working` codex row that is not
finished and carries no failure (a failure wins), and only while the row still
holds the session id, transcript path and state stamp the verdict was read
off (a hook in between re-arms instead; a give-up ends the arm). Missing: after 30 s, with one
`LocateCodex` lookup by session id; permission (EACCES/EPERM) and compressed
(a zstd rollout that does not decode) at once; unreadable after three ticks
in a row with an undecodable committed last line (an unterminated last line
waits for the next tick). A rotation (a new `agent_transcript_path`, a new
inode, a shrunk file) re-reads from the start and never gives up. No path
yet, a row not working, finished or already marked: not armed. The watch
ends with the session's process or the row's deletion. One log line per row
and issue, row id and class only (FILES-01). The next hook event of the row
clears the mark. The Desktop and the phone show "Working · not watched"
(`SessionStatePresentation`, the hub's `resolveState`, the Kit's
`watchIssue`); an automation `session()` waiting on the row ends at once
with `not_watched` (AUTO-11, N6 in ask #516).

A harness that reports through its own plugin (OpenCode, #3394) has a fact of
its own, "events lost": the plugin lost its event stream for good, so nothing
can tell an idle agent from one at a permission dialog. `db.MarkHookPluginLost`
(only for the run and conversation that lost it) stores `working` with
`unreadable`, whatever the row read before. On a hook-plugin kind that pair
means only this: `SetAgentWatchIssue` and `ClearAgentWatchIssue` leave those
kinds alone. One predicate per language reads the pair — Go `db.EventsLost`
(`sessionstate.EventsLost`), Swift `SessionAgentStateRow.eventsLost` — and the
wire and the tooltip say `lost`. Until a new run starts, a read of the state
that finds the mark stops the paste, the Return and the Esc of every path:
each pre-paste and pre-Return check of PROJ-12, PROJ-16 and PROJ-23, in Go and
in the Desktop, Hand to Session's Send, and the Stop of the Workchat and of
the phone. Each of them reads the stored state itself just before it acts,
never the last 1 s poll, and a failed read stops it too. **The one gap** is
between that read and the keystroke: a mark (or an approval prompt) stored in
that moment is not seen by the action already on its way (on the Mac, nor is
one stored between two state reads that overlap and end out of order). After a paste the
state is read again, so what the paste missed still stops the Return. The
approval prompt that was on screen is no longer shown as answerable once the
next poll reads the mark. A line pasted before the mark and not submitted yet
stays typed, and its note over the Mac's terminal says to look there before
pressing Return. A held line stays held and goes to the next run only where its own contract already
sends it there. The owner's own keys are not touched. Only a new run clears
the mark (`db.StartHookPluginRun`), never a late hook of the lost run. **Before
the mark:** the plugin gives up after five subscriptions in a row, about 4 s;
in that window, and until its report is stored, the row keeps its last state
and a line can still be submitted by it. The session host's typing of a held
first prompt (#3542, `internal/sessionhost/pluginwatch.go`) is one more such
path: it reads the row before the paste and again before the Return
(`internal/sessionhost/pluginwatch_test.go::TestPluginWatch_LostEvents`).

Codex v1 limits: the Error state comes from the rollout, not a hook, so it
shows up to 2 s after the turn failed (the host's tick). The app's bridge
(`SessionBackgroundProber` running `workbench session-probe` once per 5 s for
a live codex row that reads Working) runs only for a run the host does not
watch: each run's Launched/Attached reply says `watched` only when its watch
store opened, so a host older than G5, a store that did not open (logged
path-free) or a launch with no database leaves the run to the bridge. The
bridge follows the same table without ticks: permission and compressed at
once, a rollout missing while the row has worked 30 s (`missing`, only once
the row stores a transcript path), and an undecodable tail on a file
unchanged for three watch ticks (`unreadable`). A zstd-compressed rollout is
read through `internal/rollout` like a plain one, and a rollout whose last
256 KB hold no turn event reads as not failed. A turn that fails
while the row reads Needs approval, or after a later state write on the row,
is not shown as Error. While the session host is down nothing watches (its
sessions are gone with it). Codex sessions get no idle notice and no elicitation approval
(`waiting` comes only from Stop and Interrupt; codex 0.159.2 has no `Notification` hook event and an MCP
elicitation fires no hook, plan Task G7 spike (c): `sessionagent.Caps` `IdleSignal`/`Elicitation` are
false and the Notifications sidebar screen says "Idle notices are not available for Codex sessions."
as the caption of its "Session stopped or finished" row,
guard `TestProj11_CodexNoIdleSignalIsDisclosedNotSilent`), and background agents only
through `SubagentStart`/`SubagentStop`. A stale background count is judged
from the rollout (S6): `workbench session-probe` reads the subagent lifecycle
(`sessionfeed.LiveOf`): one still running reads `busy` and keeps the count,
all finished reads `idle`, and no rollout or an unknown status reads
`unknown`, which ends the count as before; it never reads `~/.claude`. A Claude SessionStart never
writes into a codex row (a nested `claude` in a codex session's shell), and a
nested `codex exec` gets no launch flags, so it fires no hooks.

**One entry point (A5, spec 2026-11-05 §3.5).** Every state write of a
session event goes through `recordAgentEvent` (cmd), the only caller of
`recordAgentState`: a hook's payload, decoded by its agent's session adapter
(`sessionagent.Adapter.Normalize`, the moved `hookEvent`), and a pulled turn
(`sessionagent.Puller.Event`: a failed codex turn reads as a StopFailure
carrying its `codex_error_info`, an aborted one as an Interrupt) reach the row
the same way, under the same guards (time order; a payload of another session
writes nothing). The event decides the failure and whether it is the owner's
prompt. Consumers decide by the adapter's `Caps` (`internal/sessionagent`,
shared with Swift and the phone through `agent_capabilities.json`), never by
the kind. Guard: `TestSessionAgent_OneStateEntryPoint` (an AST check).

**Copilot's interrupt (amended 2026-12-25, owner approved in ask #3052, board #3035).** A
cancelled Copilot turn fires no `agentStop`. A cancelled tool's `postToolUse`
reads as an interrupt and stores `waiting`; whether Copilot sends one after
Esc is not captured, so the log is the signal. The session host's watch, and the app's
`workbench session-probe` where the host does not watch, read the `abort`
line of the session's `events.jsonl` and store `waiting` with the abort's
time, over `working` and over `approval`. The newer time wins: an abort older
than the row's state writes nothing, and a later hook replaces it. v1 limit:
the host's watch does not see an interrupt in the first turn until the next
hook, because it knows the transcript path only from the first `agentStop`;
`session-probe` finds the log by the session id.

**Antigravity CLI's interrupt (2026-12-27, board #3033, owner approved with the agy
spec).** An interrupted turn, and one whose tool call the owner declined, sends
no hook. The session host's watch reads the end of the transcript and stores
`waiting` with the file's time, over `working` only and only when newer than
the row's state, so a later hook wins. The open tool calls of that
conversation up to that time are closed first (PROJ-12); when that write fails
the state is not written either, and the next tick does both again. Guards:
`cmd/workbench_hook_agy_test.go::TestAgyToolWindowClosedByInterrupt`,
`cmd/session_host_toolgate_test.go` (`TestToolWindow_FailedCloseIsRetried`,
`TestToolWindow_AbortOnAFileWithoutTheColumn`: Codex and Copilot aborts are
unchanged, also on a file without the column).

**Why locked:** Owner decisions of board #312 (2026-10-03), and the states
brainstorm of the session report (1a, 2a, 3a, 4: all). A status hook that
injected text into the agent, blocked a prompt, or showed a state for a dead
session would be worse than none; and "waiting for you" on every turn end
cried wolf — the owner must be able to trust that orange means their move.
Board #411 (asks #138, #139, #142): a turn end that left background agents
working read Stopped while they worked, so Stopped no longer meant the
session was done. The count enters only at the Stop's own snapshot and
every later event only lowers or clears it, so a late event never starts
it again once it was cleared; only Go writes it.

**Test guards:**
- `cmd/workbench_session_state_test.go::TestProj11_HookNeverWritesStdoutAndExitsZero` (since 2026-10-10 also with a `SubagentStop` input)
- `cmd/workbench_session_state_test.go::TestProj11_NestedSessionNeverMovesTheRow`
- `internal/db/terminal_sessions_test.go::TestProj11_OlderEventNeverOverwritesANewerState`
- `WatchtowerDesktop/Tests/Core/SessionAgentStatusTests.swift::testProj11_StateFromAnEarlierRunIsIgnored` (since 2026-10-10 also an earlier run's background count)
- `WatchtowerDesktop/Tests/Core/SessionAgentNoticePolicyTests.swift::testProj11_OneNoticePerTransition` (a turn end is announced as "stopped"; since 2026-10-10: working → agents working posts nothing, agents working → stopped posts once, agents working withdraws a stopped banner; since 2026-10-12, board #534: ready to check posts nothing and withdraws a stopped banner, a check filed then `finish_session` posts no finished notice, ready to check → stopped posts once)
- `WatchtowerDesktop/Tests/Core/SessionAgentStatusTests.swift::testProj11_StateOrder` (a table over the ten kinds in the order above, since 2026-11-18 over eleven with spec review between open ask and stopped, live and not live; since 2026-10-12, board #534, the rows before Ready to check keep their expectation because the fixture's asks are questions — the `row` helper's `questions` defaults to `openAsks`, stated in the test)
- `WatchtowerDesktop/Tests/Core/SessionAgentStatusTests.swift::testProj11_TurnEndWithoutAskIsStoppedNotWaiting`
- Board #534, Ready to check (2026-10-12, ask #195) — in `WatchtowerDesktop/Tests/Core/SessionAgentStatusTests.swift`: `testProj11_ReadyToCheckNeedsOnlyCheckOrReviewAsks` (checks only, reviews only, both → ready; no open ask → not), `testProj11_OneQuestionKeepsWaitingForYou` (two checks and a question → Waiting for you, `openQuestionAsks == 1`), `testProj11_ReadyToCheckIsAtPrompt` (live over this run's turn end → at the prompt; not live → a ring, never at the prompt); supporting: `TerminalSessionQueriesTests.testAgentStatesCountQuestionAndReviewAsks`, `SessionStatePresentationTests` (`testReadyToCheckIsPurpleWithChecklist`, `testWorkingWithOnlyChecksShowsChecklistGlyph`), `OwnerAsksViewModelTests.testProj12_AnAnswerIntoAReadyToCheckSessionGetsTheReturn`; the ask notice wording in `WatchtowerDesktop/Tests/Core/WorkbenchNotificationPolicyTests.swift`: `testCheckAskNoticeSaysReadyToCheck` (check → "Ready to check: T", review → "Ready for review: T", question or no kind → "Agent asks: T"), `testCoalescedChecksSayReadyToCheck` (only checks, or checks and reviews → "Ready to check (N)", only reviews → "Ready for review (N)", with a question → "Waiting for you (N)"); every existing PROJ-11 guard above unchanged
- `internal/db/session_report_test.go::TestProj11_WorkingClearsFinishedAndError`
- `internal/db/session_report_test.go::TestProj11_WorkingOverWorkingClearsFinished` and `cmd/workbench_session_state_test.go::TestProj11_WorkingOverWorkingClearsFinished` (finish, an Esc interrupt and a new prompt: the UserPromptSubmit's `working` over `working` clears `finished_at`; a plain `working` repeat stays a no-op)
- `internal/db/session_report_test.go::TestProj11_ToolRunWorkingOverWorkingKeepsFinished` and `cmd/workbench_session_state_test.go::TestProj11_PostToolUseOverWorkingKeepsFinished` (finish, then a PostToolUse `working` over `working`: still finished)
- `internal/db/session_report_test.go::TestProj11_ToolRunOutOfWaitingClearsFinished` and `cmd/workbench_session_state_test.go::TestProj11_PostToolUseIntoWorkingClearsFinished` (finish, then Stop (`waiting`) or a permission prompt (`approval`), then a main-thread PostToolUse `working`: cleared; the hook half also pins that a subagent's PostToolUse over a `waiting` without a background count writes nothing and keeps `finished_at`, and — rewritten 2026-10-10, board #411, same strictness — over a counted `waiting` changes only `agent_background_at`, every other column of the row unchanged, while a main-thread one out of it clears the count)
- `internal/db/session_report_test.go::TestProj11_StopFailureRecordsErrorOtherWritesClearIt` (db half: a later plain `waiting` keeps the error, a StopFailure with another error replaces it at its own time, `working`/`approval` clear it)
- `cmd/workbench_session_state_test.go::TestProj11_StopFailureRecordsErrorOtherWritesClearIt` (hook half: the payload's `error` field, a repeated StopFailure keeps its time and another error replaces it, a missing or non-string one stored as `''`, clipped to 60 runes on one line)
- `cmd/workbench_session_state_test.go::TestProj11_EndedTurnsToolResultNeverOverwritesTheStop` (board #368: the ended turn's tool result whose hook starts after the Stop's leaves `waiting`; a later self-started turn's first tool result still records `working`)
- `cmd/workbench_session_state_test.go::TestProj11_StopReplacesItsTurnsLateToolResult` (board #368: the ended turn's tool result landing first with a later stamp is replaced by the Stop's `waiting`, the stored time never goes back; a subagent's `working` keeps the time order)
- Board #411, background count (2026-10-10) — the hook half in `cmd/workbench_session_state_test.go`: `TestProj11_StopRecordsBackgroundSubagents` (subagents and workflows count, shells and teammates with no open turn do not; none, absent or malformed → NULL), `TestProj11_MalformedBackgroundTasksStillRecordWaiting`, `TestProj11_StopOverWaitingWithAnotherCountWrites` (another count is a transition: it writes and advances `agent_state_at`), `TestProj11_StopWithTheSameCountRefreshesTheReportTime` (only `agent_background_at` moves), `TestProj11_OnlyTheStopStartsBackground` (a late subagent tool result, a `SubagentStop`, the idle notice and a Stop reaching `session-state` leave a NULL count NULL), `TestProj11_SubagentStopOnlyLowersTheCount` (the min rule, its own id left out — since 2026-10-11 through its recorded turn end —, an empty `agent_type`, a missing or non-array list and an older stamp ignored, state, stamp and `finished_at` untouched; since 2026-10-11 over `working` it changes only `agent_turns`), `TestProj11_MainTurnAndIdleNoticeClearTheCount` (a permission prompt keeps it), `TestProj11_StopStateWriteNeedsOnlyTheCoreHooks` (a folder without the `SubagentStop` entry keeps its `waiting` and run mark; the status reports `state_hooks` false), `TestProj11_MalformedSubagentStopKeepsTheStopWaiting` (an owner's malformed `hooks.SubagentStop`: the Stop still records `waiting`, the status refuses the file and reads `state_hooks` false — PROJ-04)
- Board #411, the db half in `internal/db/terminal_sessions_test.go`: `TestProj11_StopWriteStoresTheSnapshot`, `TestProj11_OnlyTheStopStartsBackground`, `TestProj11_LowerTerminalBackgroundOnlyLowers` (never raises, never touches another column), `TestProj11_StopOverWaitingWithAnotherCountWrites` (a failed `waiting` keeps its error through a counted Stop and an idle notice, and `agent_failed_at` moves with `agent_state_at` so the row still reads Error; Desktop twin `SessionAgentStatusTests.testProj11_ErrorOutranksACountedStopOnGosRowShape`), `TestProj11_MainTurnAndIdleNoticeClearTheCount`, `TestProj11_NewRunAndConversationSwitchClearTheCount` (`MarkTerminalAgentRun`, `ClearTerminalAgentState`, `SwitchTerminalAgentSessionID`; since 2026-10-11 also the chat question, including a row holding only a question)
- Owner asks v2 (2026-10-11, board #395): `internal/db/terminal_sessions_test.go::TestProj11_ChatQuestionWritesNeverTouchTheState` (every chat question write — set, replace, clear, take — leaves `agent_state`, `agent_state_at`, `finished_at`, `agent_turn_end`, `agent_tool_run` and `agent_background*` byte-identical); supporting: `TestChatQuestionSetReplaceClear`, `TestSetChatQuestionRefusesAStopOlderThanTheRun`, `TestClearChatQuestionBeforeKeepsANewerQuestion`, `TestTakeChatQuestionIsCompareAndTake` (same file); `cmd/workbench_session_state_test.go` (`TestChatQuestionClearedByTheOwnersPrompt`, `TestChatQuestionKeptByAnOlderPrompt`, `TestChatQuestionClearedByASelfStartedTurn`, `TestChatQuestionKeptByOtherHookEvents`, `TestChatQuestionClearedByARefusedPromptTouchesNothingElse`, `TestChatQuestionNewerThanTheSelfStartedTurnIsKept`, `TestChatQuestionFailedClearStillRecordsThePrompt`); `TestProj11_HookNeverWritesStdoutAndExitsZero` and every PROJ-11 hook guard above unchanged
- Board #411, the Desktop in `WatchtowerDesktop/Tests/Core/SessionAgentStatusTests.swift`: `testProj11_BackgroundAgentsAreNotStopped`, `testProj11_BackgroundWithAsksIsNotWaitingOnAsk`, `testProj11_BackgroundEndsOnGrace` (a count lowered to 0 ends after 120 s; a count > 0 never ends on the Desktop's clock), `testProj11_UnreadableOrFutureBackgroundStampIsNotBackground`, `testProj11_BackgroundIsAtPrompt`; `WatchtowerDesktop/Tests/Core/SessionAgentNoticePolicyTests.swift::testProj11_BackgroundIsNeverAnnouncedTheStopAfterOnce`
- Board #411, the staleness probe (2026-10-10, registry only, ask #142) — in `cmd/workbench_session_probe_test.go`: `TestProj11_ProbeNeverStartsBackground` (a `waiting` with no count: nothing written whatever the registry reads), `TestProj11_ProbeNeverEndsOnAFailedReading` (a `ps` that cannot answer for an existing pid, or a registry whose every entry file is unreadable → `ok: false`, the row byte-identical), `TestSessionProbeStageOneTable` (a count stale for 30 min: `busy` and `waiting` write nothing; `idle`, `shell`, a missing or unknown status, no entry, a dead or reused pid end the count and only it; not stale, an unparsable stamp or a row back to `working` → `not_stale`, nothing written), `TestSessionProbeStaleStampWithoutACountIsNotStale` (a NULL or 0 count next to a stale stamp → `not_stale`, nothing written), `TestSessionProbeNeverTouchesStateOrFinished` (whatever the outcome: `agent_state`, its time, `finished_at`, the turn order and the error stay), `TestSessionProbeEnvelopeShape` (one JSON object, exit 0; `ok: false` with an error on a missing row, another workbench, no ids, a broken config), `TestSessionProbeWorkbenchFlags` (`--workbench` and `--session` reach the probe), `TestSessionProbeHasNoPingFlag` (no ping is built: `--ping` is an unknown flag); in `internal/db/terminal_sessions_test.go`: `TestEndTerminalBackgroundIsCompareAndClear` (clears only the two columns, only on the stamp the probe read; a newer heartbeat or Stop, a row back to `working`, another conversation or workbench → nothing written; a second end is a no-op); supporting in `internal/harness/claude/session_registry_test.go`: `TestFindSessionPrefersTheLiveEntryOfASession`, `TestAliveRejectsAReusedPID` (a `ps` error is unknown, never dead), `TestFindSessionFirstWriteEntryHasNoStatus`, `TestFindSessionUnreadableRegistryIsAnError`, `TestFindSessionPropagatesAnUnreadableProcessTable`, `TestFindSessionTakesTheConfigDirLiterally`
- Board #411, the Desktop half of the staleness probe (2026-10-10, ask #142; the Desktop only decides when to run `workbench session-probe` and never writes) — in `WatchtowerDesktop/Tests/Core/SessionAgentStatusTests.swift`: `testNeedsProbeTable` (a count above zero whose report is at least 30 min old, never one from the future), `testProj11_DisplayOverEndsTheCountWithoutAWrite` (a count shown over reads as finished / ask / stopped); in `WatchtowerDesktop/Tests/Core/SessionProbeResultTests.swift`: `testDecodesEveryOutcomeAndTheFailureEnvelope`; in `WatchtowerDesktop/Tests/SessionBackgroundProberTests.swift`: `testNoProbeBeforeThirtyMinutes`, `testABusyCountIsProbedAgainOnlyAfterAnotherThirtyMinutes`, `testNoProbeOutsideAgentsWorking` (Needs approval, working, not live, standalone, an earlier run, a count of 0 or none), `testOneProbeInFlightPerSession`, `testOneFailedProbeNeverEndsTheCount`, `testTwoFailedProbesShowTheCountOverWithoutAWrite` (cleared by a probe that runs, a new report and a new run), `testAnEndedCountAsksForARead`, `testStopCancelsTheProbe`; in `WatchtowerDesktop/Tests/SessionAgentStateCenterTests.swift`: `testAProbeThatEndsTheCountPostsOneStoppedNotice`, `testTwoFailedProbesShowStoppedOnceWithoutAWrite`
- Codex (2026-10-12, board #399) — in `cmd/workbench_codex_hooks_test.go`: `TestProj11_CodexForeignSessionIDIgnored`, `TestProj11_CodexPermissionRequestIsApproval`, `TestProj11_CodexPostToolUseClearsApproval`, `TestProj11_CodexRowGetsFailureOnlyFromItsRollout` (renamed from `TestProj11_CodexRowNeverGetsFailure` on 2026-11-05, see the changelog), `TestProj11_CodexInterruptEndsTheTurn`, `TestProj11_CodexPromptAfterAnUnseenFailureIsNeverMarkedFailed`, `TestProj11_HostAndBridgeReportSameFailureOnce`, `TestProj11_HostPullEndsAnAbortedTurnAsWaiting`, `TestProj11_NextHookEventClearsWatchIssue` (G5), `TestProj11_CodexStopGateTrueWithoutSettingsFile`, `TestProj11_CodexStopWritesWaitingAndOpenTurnCount`, `TestProj11_CodexStopWithoutOpenTurnsHasNoCount`, `TestProj11_CodexSubagentStopLowersCount`, `TestProj11_CodexSubagentWithoutAgentIDWritesNothing`; `internal/db/terminal_sessions_codex_test.go::TestProj11_CodexNullIDIgnoresStateWrites` (every hook writer, a real and an empty id: the NULL-id row byte-identical); supporting: `cmd/workbench_codex_hooks_test.go` (`TestCodexSessionStart_PlanTable`, `TestCodexSessionStart_StartupSetsNullID`, `TestCodexSessionStart_ResumeMarksRun`, `TestCodexSessionStart_ClearMovesIDAndClearsState`, `TestCodexSessionStart_CompactKeepsTheLiveTurn`, `TestCodexSessionStart_StartupWithOtherStoredIDWritesNothing`, `TestCodexSessionStart_NestedClaudeNeverTakesTheRow`, `TestSessionProbe_CodexRowIsUnknownWithoutClaudeDir`), `cmd/workbench_hook_row_test.go` (`TestCodexHook_WithoutItsRowWritesNothing`, `TestCodexHook_OnItsRowWithoutAnIDWritesNothing`, `TestResolveCodexHookRow_CodexFromEnv`), `internal/db/terminal_sessions_codex_test.go::TestAgentGuardsAcceptCodex`; every existing PROJ-11 guard above unchanged
- supporting (board #411): `internal/devpack/workbench_state_hooks_test.go` (`TestInstallStateHooksAddsSubagentStopAndStart`, `TestHasStateHooksNeedsAllEightCoreNeedsFour`, renamed from `…AllSix…` on 2026-11-06, board #988); `WatchtowerDesktop/Tests/Core/SessionStatePresentationTests.swift::testBackgroundIsGreenWithAgentCount`; `WatchtowerDesktop/Tests/SessionAgentStateCenterTests.swift::testBackgroundEndsOnTheClockWithoutAWrite` (the 120 s grace, one notice, no write); `cmd/workbench_check_test.go::TestBackgroundAgentsCountTable` (was `TestBackgroundSubagentsCountsSubagentsAndWorkflows`; its type and malformed-input cases kept, its `except` cases moved to `TestBackgroundAgentsLeavesOutTheStoppingAgent`), `TestStopHookInputParsesTheCapturedFixtures`
- Board #1712, background shells (2026-11-10): `cmd/workbench_session_state_test.go::TestProj11_StopRecordsBackgroundSubagents` (extended: the shells column per input, a shell-only and a monitor input), `TestProj11_BackgroundShellsLifecycle` (repeat is a report, `SubagentStop` lowers and never raises the shells, a Stop without shells and a new turn clear them), `TestProj11_ShellCountNeverMakesACodexRepeatATransition`, `TestProj11_TeammateCountsOnlyInItsTurn` and `TestProj11_LostTeammateStopIsCappedByTheList` (the captured shell now counts as a shell, the agent count 0); `cmd/workbench_session_probe_test.go::TestSessionProbeKeepsBackgroundShells` (every registry reading over agents + shells and shells only); `internal/sessionstate/testdata/status_cases.json` background shell cases (Go `TestStatusFixtures` and Swift `SessionAgentStatusFixtureTests`); `WatchtowerDesktop/Tests/Core/SessionAgentStatusTests.swift::testProj11_BackgroundShellsAreNotStopped` (cap, future stamp, not live, shown over) and `testShellsRunAndNeedsProbeTable`; `SessionStatePresentationTests::testBackgroundShellsCaption`; hub `TestEveryStateKindPublishesTheMacsPresentation` and `TestTimelineTextForReadyToCheck` extended; ask #1217: `cmd/workbench_session_state_test.go::TestProj11_ShellsNeverMoveTheTurnEndStamp`, `WatchtowerDesktop/Tests/Core/SessionAgentNoticePolicyTests.swift::testProj11_ShellsOnlyBackgroundIsAnnouncedAtTheTurnEnd`, `testProj11_AgentsBesideShellsStillHoldTheNoticeBack`, `testProj11_ShellsOnlyBackgroundReadsItsRestingKind`, `SessionAgentStateCenterTests::testAShellsOnlyTurnEndIsAnnouncedAtOnce`
- Board #1710, nested agents and waiting implementers (2026-11-10, asks #1195, #1198) — in `cmd/workbench_session_state_test.go`: `TestProj11_SubagentStartRaisesACountedWaiting` (from 0 and from a lower count, never lowering, an older start writes nothing, the state, its time and `finished_at` untouched), `TestProj11_NestedAgentsAndWaitingImplementersCount` (the session #179 shape: six implementers, nested reviewers, implementers between turns, a resume whose start lands before its previous stop, a finished implementer drops out), `TestProj11_LostNestedStopIsBoundedByTheList`, and in `cmd/workbench_codex_hooks_test.go` `TestProj11_CodexSubagentStartNeverRaisesTheCount` (a Codex start over a counted `waiting` records only its turn); in `cmd/workbench_check_test.go`: `TestBackgroundAgentsFollowsTheAgentTree`, `TestAgentsInTurn`; in `internal/db/terminal_sessions_test.go`: `TestProj11_RaiseTerminalBackgroundOnlyRaises`; in `internal/agentfiles`: `TestSubagentParent`, `TestSubagentsDir`
- Board #543, teammates in their turn (2026-10-11, ask #167) — in `cmd/workbench_session_state_test.go`: `TestProj11_TeammateCountsOnlyInItsTurn` (a replay of the captured inputs: two teammates in their turn at the Stop → 2, each `SubagentStop` lowers by one, the next Stop with both idle → NULL, an internal agent's stop changes nothing, a teammate's start over Stopped raises nothing until the next Stop), `TestProj11_FinishedSubagentStillListedIsNotCounted` (the last `SubagentStop` lowers to 0 although the list still carries the subagent that stopped before it), `TestProj11_SubagentStartNeverStartsTheCount` (was `…NeverStartsOrRaisesTheCount`, changed by board #1710, ask #1198: over a `waiting` with no count and over `working`, every column but `agent_turns` byte-identical; the raise over a counted `waiting` is pinned by `TestProj11_SubagentStartRaisesACountedWaiting`), `TestProj11_LostTeammateStopIsCappedByTheList`, and in `internal/db/terminal_sessions_test.go` `TestProj11_LateHookOfThePreviousRunWritesNoTurn` (a turn stamped before the run mark writes nothing); `TestProj11_OnlyTheStopStartsBackground`, `TestProj11_HookNeverWritesStdoutAndExitsZero` and `TestProj11_NestedSessionNeverMovesTheRow` extended with `SubagentStart`; in `internal/db/terminal_sessions_test.go`: `TestProj11_AgentTurnStampsOnlyMoveForward`, `TestProj11_AgentTurnsCapDropsOldestClosed`, `TestProj11_AgentTurnWriteNeverTouchesTheState`, and `TestProj11_NewRunAndConversationSwitchClearTheCount` extended (the three resets NULL `agent_turns`; a row holding only turns is cleared)
- Board #565/#566, the session's working directory (2026-10-12, ask #188) — in `cmd/workbench_session_state_test.go`: `TestProj11_CwdNeverChangesTheState`, `TestProj11_UnchangedCwdWritesNothing`, `TestProj11_SubagentCwdIsNeverRecorded`; in `internal/db/terminal_sessions_test.go`: `TestProj11_OlderCwdNeverOverwritesANewerOne`, `TestProj11_CwdWriteNeverTouchesTheState`, `TestProj11_LateHookOfThePreviousRunWritesNoCwd`; `TestProj11_HookNeverWritesStdoutAndExitsZero` (a relative cwd and a recorded one among its inputs) and `TestProj11_NestedSessionNeverMovesTheRow` (the nested run's cwd moves nothing) extended with `cwd`; supporting: `cmd/workbench_session_state_test.go::TestHookCwdTable`, `cmd/workbench_brief_session_test.go` (`TestSessionStartRecordsTheRunsCwd`, `TestSessionStartWithoutCwdKeepsALateHooksCwdOut`), `cmd/workbench_check_test.go::TestStopHookRecordsTheCwd`, `cmd/workbench_codex_hooks_test.go::TestHookCwd_CodexHooksRecordTheMainAgentCwd`, `internal/db/terminal_sessions_test.go` (`TestSetTerminalAgentCwdWritesOnlyAChange`, `TestRunMarkStoresTheRunsCwdClearRemovesIt`, `TestConversationSwitchKeepsTheCwd`, `TestGetTerminalSessionNeedsNoCwdColumns`), `WatchtowerDesktop/Tests/Core/SessionPlaceTests.swift` (`testTrustedCwdTable`, `testResolveTable`, `testAShellsStartFolderIsTrustedWithoutStamps`), `WatchtowerDesktop/Tests/Core/TerminalSessionQueriesTests.swift::testFetchAgentCwdsReadsAShellRowsFolderAsItsCwd` (board #1189); every existing PROJ-11 guard above unchanged
- Board #535, the worktree ledger (2026-10-14, ask #193) — in `cmd/workbench_session_ledger_test.go`: `TestProj11_LedgerRecordsANewWorktreeOnce` (two events in one worktree → one row; a new branch → a second row), `TestProj11_LedgerFailureNeverCostsTheStateWrite` (the ledger table dropped: the state is written, exit 0, one stderr line), `TestProj11_SubagentCwdIsRecordedButNeverMovesTheSessionPlace` (a subagent event in a worktree: a ledger row, the session's place unchanged — `TestProj11_SubagentCwdIsNeverRecorded` keeps pinning the place half); supporting in the same file: `TestSessionStateLedger_Resolver`, `TestSessionStateLedger_ResolvesSymlinks`, `TestSessionStateLedger_ResolvesASymlinkIntoASubdirectory`, `TestSessionStateLedger_OutsideARepositoryRecordsNothing`, `TestSessionStateLedger_NoCwdRecordsNothing`, `TestSessionStateLedger_ForeignConversationRecordsNothing`, `TestSessionStateLedger_StopsAtTheCap`, `TestSessionStateLedger_AFullSessionTakesNoWriteLock`, `TestSessionStateLedger_UsesTheFixture`, `TestCodexSessionStateLedger_RecordsTheCwd`; `internal/db/terminal_session_worktrees_test.go` (`TestRecordSessionWorktree_InsertsOnceAndIgnoresRepeats`, `TestRecordSessionWorktree_StopsAt64`, `TestHasSessionWorktree_UsesAReadOnlyTx`); every existing PROJ-11 guard above unchanged

- Board #988, working from the tool start (2026-11-06, ask #525) — in `cmd/workbench_session_state_tooluse_test.go`: `TestProj11_PreToolUseOutOfWaitingIsWorking` (out of the Stop's `waiting`, the run mark and nothing stored; `agent_tool_run` set), `TestProj11_PreToolUseNeverOverwritesApproval` (a `PreToolUse` stamped after the permission prompt leaves the row byte-identical; the guarded `UPDATE` refuses too), `TestProj11_PostToolUseFailureClearsApprovalUnlessInterrupted` (main thread and subagent: a failed tool ends `approval`, an interrupted one records `waiting` on the main thread and leaves the row byte-identical in a subagent), `TestSessionState_InterruptedToolRecordsWaiting` (`working` → `waiting`; an ended turn's interrupted call writes nothing), `TestProj11_EndedTurnsPreToolUseNeverOverwritesTheStop` (both events: the ended turn's call after the Stop writes nothing, a later turn's call records `working`, one landing first is replaced by the Stop and the stored time never goes back), `TestProj11_PostToolUseFailureIsWorking` (over `working` keeps `finished_at`; out of `waiting` records `working` and clears it); `internal/db/session_report_test.go::TestProj11_ToolStartNeverOverwritesApproval`; supporting: `cmd/workbench_session_state_tooluse_test.go` (`TestSessionState_InjectedMessageTurnIsWorking` — a teammate-message turn after the Stop and an idle notice, with and without the tool start —, `TestSessionState_SubagentToolStartOrFailureNeverMovesTheState`, `TestSessionState_SubagentToolFailureIsAHeartbeat`, `TestHookLockWaitStopsAtTheBudget`, `TestSessionState_PromptStateWriteGoesFirstWithinTheBudget`, `TestHookLockWaitRetriesABusyWriteOnce`, `TestSessionState_BusyStateWriteIsRetried`, `TestApplySessionStart_BusyIDMoveIsRetried`), `cmd/workbench_session_state_test.go::TestSessionState_AgentStateFor`, `internal/devpack/workbench_state_hooks_test.go` (`TestInstallStateHooksAddsSubagentStopAndStart`, `TestHasStateHooksNeedsAllEightCoreNeedsFour` — was `TestHasStateHooksNeedsAllSixCoreNeedsFour`, its cases kept —, `TestInstallWorkbenchInstallsTheStateHooks`); every existing PROJ-11 guard above unchanged
- Board #1019, the interrupt ends the turn (2026-11-07, ask #576) — in `cmd/workbench_session_state_tooluse_test.go`: `TestProj11_InterruptedTurnsLateToolHookNeverOverwritesWaiting`, `TestProj11_InterruptStoresItsTurnEndWithTheState`, `TestProj11_LateInterruptMovesNothing`, `TestProj11_UnplacedInterruptKeepsTheTurnEnd`, `TestProj11_InterruptOverWaitingStoresTheTurnEnd`, `TestProj11_InterruptInTheFirstTurnStoresATurnEnd`, `TestProj11_ToolAfterAnInterruptWithNoStopRecords`, `TestProj11_InterruptWithNoTranscriptPathIsSilent`, `TestProj11_LateInterruptAfterARepeatedPromptKeepsTheNextTurn`, `TestProj11_InterruptTurnEndIsTheCallsPlaceNotTheSize`, `TestProj11_StopWithoutBackgroundTasksNeverReadsTheTurns`; supporting: `cmd/workbench_turn_order_test.go::TestInterruptedTurnEnd`, `cmd/workbench_session_state_tooluse_test.go::TestReportStateHookError_TurnEndNotMovedHasItsOwnLabel`, `internal/db/terminal_sessions_test.go` (`TestSetTerminalAgentState_InterruptStoresTheTurnEnd`, `TestSetTerminalAgentState_InterruptOverWaitingMovesTheTurnEnd`); every existing PROJ-11 guard above unchanged
- Board #1018, the ledger's last sighting (2026-11-07, ask #576) — `TestProj11_LedgerRecordsANewWorktreeOnce` unchanged (still holds within a run); supporting: `cmd/workbench_session_ledger_test.go` (`TestSessionStateLedger_ALaterRunTouchesAReusedWorktreeOnce`, `TestSessionStateLedger_AFullSessionTouchesAHeldPair`, `TestSessionStateLedger_TouchFailureHasItsOwnLabel`), `internal/db/terminal_session_worktrees_test.go` (`TestSessionWorktree_StaleAgainstTheRunMarkAndTouch`, `TestSessionWorktree_UpgradedRowWithNoLastAt`), `WatchtowerDesktop/Tests/Core/SessionTargetBranchTests.swift::testWorkLinksCountALaneAReusedRunSawAgain`
- Board #1945, Spec review (2026-11-18, owner approved in asks #1492 and #1497) — a session whose spec or plan ask is hidden in an author loop shows the state *spec review* (green, "Spec review · round N", no notice, a ring when not live), between *open ask* and *stopped*; the order sentence above gained it and nothing else moved. Guards: `internal/db/owner_asks_test.go::TestAskInSpecLoopSQLFixture`; `internal/sessionstate/status_test.go` (`TestStatusFixtures` with the new spec-review cases in `testdata/status_cases.json`, `TestLoadReadsSpecReviewRound`, `TestSpecReviewSessionTakesInput`); `internal/hub/slices/sources/terminal_session_test.go` (`TestEveryStateKindPublishesTheMacsPresentation` spec review case, `TestSpecReviewCountsAsWorking`; the hub timeline records a constant "Spec review" milestone); `WatchtowerDesktop/Tests/Core/SessionAgentStatusTests.swift::testProj11_StateOrder` (extended to eleven kinds), `WatchtowerDesktop/Tests/Core/OwnerAskQueriesSpecLoopFixtureTests.swift`, `WatchtowerDesktop/Tests/SessionAgentStatusFixtureTests.swift`; the row's "Spec review: round N" line is removed; every existing PROJ-11 guard above unchanged
- Board #2003, outside-bench detection (2026-11-18, multi-folder workbench spec §6.7, owner approved with the spec) — not a state hook: `workbench outside-touch --workbench N` is a separate synchronous `PostToolUse` entry (its own matcher group) that never records the session's state and is the only workbench `PostToolUse` entry that may print (the §6.7 context line, once per session and repository root); `workbench session-state` stays silent and unchanged. In `cmd/workbench_outside_touch_test.go`: `TestOutsideTouchNudgesOnTheThird`, `TestOutsideTouchSkips`, `TestOutsideTouchWalkIsCapped`, `TestOutsideTouchExitsZeroOnEveryError`, `TestOutsideTouchStaysInTheHookBudget`; `TestProj11_HookNeverWritesStdoutAndExitsZero` and every PROJ-11 guard above unchanged
- Multi-folder workbench, Sub-sessions working (2026-11-18, board #2003, asks #1545 and #1595) — `internal/sessionstate/status_test.go::TestProj11_SubSessionsWorkingWhileAChildIsLive` (resting parents only; an open question ask, an approval and a working turn keep their own state), `internal/hub/slices/sources/terminal_session_test.go::TestProj11_SubSessionsWorkingIsPublishedWhileAChildIsLive`, `cmd/workbench_escalate_test.go::TestProj11_NoEscalationWhileChildrenAreLive`; `WatchtowerDesktop/Tests/Core/SubSessionsWorkingTests.swift` (`testProj11_LastChildStopsShowsTheStoredState`, `testProj11_NoOwnerPresenceNoticeWhileChildrenWork`), `WatchtowerDesktop/Tests/SessionAgentStatusFixtureTests.swift::testProj11_SubSessionsWorkingMatchesTheGoCases`
- Copilot's interrupt (2026-12-25, ask #3052) — in `cmd/session_host_watch_copilot_test.go`: `TestCopilotStatusIdleAfterAbort`, `TestCopilotAbortClearsApproval`, `TestCopilotAbortOlderThanHookLoses`, `TestCopilotAbortAfterHookMovedToApproval`, `TestSessionProbe_CopilotAbortEndsApproval`, `TestSessionProbe_CopilotAbortedTurnIsWaiting` (no stored path); `cmd/workbench_hook_foreign_test.go::TestCopilotEscInPermissionDialogNotStuckWorking`; `internal/hub/actions/handlers/session_input_copilot_test.go::TestCopilotEscInTheFirstTurnHoldsThePhoneLine` (the phone line meanwhile)
- Computer-use dialogs (2026-12-27, ask #3202): `cmd/workbench_terminal_dialog_test.go::TestProj11_TerminalDialogShowsApprovalAfterTheDelay`, `cmd/workbench_terminal_dialog_test.go::TestProj11_TerminalDialogEndedInsideTheDelayNeverShows`, `cmd/workbench_terminal_dialog_test.go::TestProj11_TerminalDialogShowsOverANewerState`, `cmd/workbench_terminal_dialog_test.go::TestProj11_OnlyItsOwnResultClearsATerminalDialog`, `cmd/workbench_terminal_dialog_test.go::TestProj11_SubagentsTerminalDialogShowsAndEnds`, `cmd/workbench_terminal_dialog_test.go::TestProj11_StopKeepsARunningSubagentsTerminalDialog`, `cmd/workbench_terminal_dialog_test.go::TestProj11_StopFailureKeepsARunningSubagentsTerminalDialog`, `cmd/workbench_terminal_dialog_test.go::TestProj11_SubagentsInterruptedTerminalDialogClosesAParallelPrompt`; supporting: the `TestTerminalDialog_*` tests of the same file and of `internal/db/terminal_dialogs_test.go`; every existing `TestProj11_*` unchanged

**Locked since:** 2026-10-03

*2026-11-18 amendment (multi-folder workbench, spec `docs/superpowers/specs/2026-11-18-multi-folder-workbench-design.md` §6.6, §8; **owner approved in ask #1545; the parent's own state in ask #1595**):* a new presentation **Sub-sessions working** (`sub_sessions_working`, hourglass, green; `· <n> sub-sessions` on the row) for a live parent whose own turn rests — idle (Stopped), or Finished with no open ask — while at least one of its sub-sessions is live (the host has a run for it). Meanwhile no stop notice, no owner-presence notice and no chat-question escalation is raised for the parent. A parent with an open ask, a permission prompt (Needs approval), a working turn, background agents or a failed turn keeps its own state, so what the parent itself needs from the owner stays visible (ask #1595); background shells alone do not hold the wait back. Once the last child is no longer live the stored state shows again. Go (`sessionstate.Resolve`) and Swift (`SessionAgentStatus.effective`) share the cases (`testdata/status_cases.json`). The outside-bench `PostToolUse` entry (ruling F12, spec §6.7 approved in ask #1563) is a separate synchronous hook, not a state hook (entry above).

**Amended 2026-12-27 (computer-use dialogs in the terminal, board #3700, **owner approved in ask #3202**; feature note `docs/features/session-chat-feed.md`):** A **dialog** here is one of the computer-use dialogs Claude Code draws in the terminal with no permission prompt event: a call of `mcp__computer-use__request_access` or `mcp__computer-use__request_full_control`. The entry's rules hold for every other tool; for a dialog's call:

(a) its `PreToolUse`, a subagent's included, stores a `pending` row for the call (PROJ-21) and 3 s after the call's start writes `approval`, stamped with that start. The write lands even over a newer state, and only while that row is still `pending`; a call that returned within the 3 s never shows Needs approval.

(b) While a dialog is open, another tool's result does not clear `approval`; `agent_state_at` may move while the state stays `approval`. The dialog's own `PostToolUse` or `PostToolUseFailure` closes its row and records `working` as any tool's result does.

(c) When the main agent ends its turn while a background subagent's dialog is open, the turn end leaves `approval`, not `waiting`: a Stop for a subagent it lists as running (or one started under it), a StopFailure, whose input lists none, for a subagent whose turn has not ended. The StopFailure half: owner approved in ask #3213.

(d) An interrupted dialog call of a subagent closes its own row and may write `working` over `approval`. That can close an ordinary prompt open beside it as `answered_on_mac` (fails safe: that prompt stays in the terminal).

## PROJ-12 — an ask's answer is submitted only into a session whose hooks reported this run, never into a permission prompt they reported nor over the owner's half-typed text

**Status:** Enforced (Go and Desktop; owner approved 2026-10-03 as the spec's "PROJ-11", renumbered because PROJ-11 was taken by the session state hooks; amended 2026-10-04 with the owner's approval, board #379 — the owner asked for the answer to go to the agent by itself after answering an ask instead of having to press Enter, see the changelog; amended 2026-10-07 with the owner's approval, board #396 (owner directive 2026-10-05: «send it right away»); amended 2026-10-12 for Codex sessions, owner approved with the Codex design spec in ask #189, board #399; amended 2026-10-16 with the owner's approval (spec review ask #179, board #328): the diff reviewer's round line uses the same delivery; amended 2026-10-19 with the owner's approval (ask #421, board #711/#758): a Workchat line keeps its line breaks (multi-line bracketed paste, like the code-question hand-off); every other line is still pasted as one line; amended 2026-11-18 for Watchman, the owner's twin, as a writer of the answer and the armed session's brief line, owner approved in ask #1373; amended 2026-12-27 for computer-use dialogs drawn in the terminal, board #3700, owner approved in ask #3202)

**Observable:** When the owner answers an ask in the Desktop, the answer is
stored first — one guarded `UPDATE owner_asks SET status='answered', answer,
answered_at … WHERE status='open'` (`OwnerAskQueries.answer`; zero rows means
the agent withdrew or superseded it meanwhile: nothing is written or typed,
the draft is kept) — and only then is anything typed. The typed text is
exactly the fixed line `Ask #<id> answered (<kind>: <short>) — read it with
get_ask <id> using the watchtower-workbench skill.` (Swift `OwnerAskPrompt`, a
dual path with Go `asks.DeliveryLine` pinned by `internal/asks/testdata/lines`;
every control character and newline becomes a space), sent to the ask's own
running session through `TerminalCenter.deliver` — with a v2 session host typed by its `Deliver` (Go hub phase 3), with a v1-only host by the app itself (`TerminalCenter.typeLocally`) — as one bracketed paste
with no line break or control character inside it (the Workchat's lines alone keep their line breaks — one multi-line bracketed paste, `SessionLineDelivery.LineKey.keepsLineBreaks`; every other line is one line), followed after
`answerSubmitDelay` (500 ms) by one Return written on its own — so Claude
Code submits it (while the agent works, Claude Code queues it). The Return
follows only when, both before the pause and after it (the states re-read):
both reads succeeded (`SessionAgentStateCenter.poll` returns whether it
did; after a failed read the last good state vouches for nothing — a
failed read before the paste holds the line, see below), the
session's hooks wrote during its current run
(`SessionAgentStatus.hooksReported`): a state, or — since 2026-10-07
(board #396) — the run's mark, which the SessionStart hook of a launch or
a resume (source `startup`/`resume`) writes only when the workbench's
folder has the session state hooks (`MarkTerminalAgentRun`: `agent_state`
NULL with `agent_state_at` of this run; without them a new run is cleared
with no stamp): the hooks run and the agent has not started a turn, so no
permission dialog can be up. A compaction — `/compact`, or the one Claude
Code runs by itself while idle — continues the run: its SessionStart
(`compact`) keeps the run's state and stamp. No hooks, or only an earlier
run's state or mark (or a stored value this build does not know), means
the app cannot tell a permission prompt is on screen. The state is not
`needsApproval`, and the session's Claude Code prompt held no text not
submitted (a v2 host's prompt state, `internal/sessionhost/prompt.go`, fed only by the pane's keystrokes and pastes — the terminal's own replies, such as a focus change's report, and the app's input go to the host as `InputTo`, which leaves it alone; with a v1-only host `TerminalCenter.drafts`, which also still decides the PROJ-16 hold of a phone line and the chat-question escalation; the Mac's mirror takes a line the host left typed from the host's `left_typed` event, which names the delivery and says whether its line ends in `\` — the app's own line from that event or from its reply, whichever comes first, and once only; an owner's key since the app's own line began leaves the `\` unknown, and another client's line always leaves it unknown (the Mac cannot order the owner's keys against a paste it did not ask for); from a host before those fields it is unknown, and unknown reads as a `\`): nothing the owner typed since
their last submitting Return — only input ending in a plain CR not right
after ESC, whose last printable input before it (escape sequences and paste
brackets skipped) is not `\` — a line the app pasted counts as typed there (one ending in `\` makes the next Return a line break), and an escape sequence ending on `\` leaves one —, submits; Claude Code's line-break keys (`\`
then Return, Option+Return as ESC CR, Ctrl+J as LF, Shift+Return as an
escape sequence) and anything else leave a draft, but for Shift+Tab — a chunk that is exactly `ESC [ Z` (a mode switch) leaves the draft state as it was (no draft over an empty prompt, still one over a draft, none during a line's pause; Go `sessionhost.IsShiftTab`, Swift `TerminalCenter.isShiftTab`, #1748, asks #1256, #1261); Esc and Ctrl+C stay drafts, since Claude Code's cancel moves a queued follow-up message back into the prompt (and Claude Code 2.1.331's Ctrl+C interrupts a working turn with the text kept); the draft is a length model (`count`, `exact`; Go `draftModel`, Swift `DraftModel`, one key table in `internal/sessionhost/testdata/draft_cases.json`, spec `docs/superpowers/specs/2026-11-24-workchat-polish-design.md` §6.1, ask #1757): under Claude Code's profile (an identified Claude Code session only) a draft typed or pasted straight and then erased with Backspace is no draft any more (keys are read in byte order with the parser state kept across writes — a paste's brackets and text, or an escape sequence, may come as separate writes —, and an open paste or a partial escape sequence counts as a draft); every other key (cursor and word-edit keys, Ctrl+U — Claude Code 2.1.331 erases only the last screen row of a wrapped draft —, Esc, Tab, Ctrl+C, a line break, a multi-line paste, a paste whose text holds an escape) and every key in a shell, an unknown agent's or another agent's session leaves it inexact, which counts as a draft until a submit — an unknown prompt still holds — and no earlier line the app pasted there without its Return (an
answer or a hand-off left typed); and the line itself does not end in `\` —
Claude Code reads a Return after it as a line break — so such a line is only
pasted and left typed (`ends_in_backslash`), and the app never asks the host
for its Return. Keys sent while the session shows
`needsApproval` answer the dialog and change nothing. The Return goes only
into the process run the line was pasted into (a v2 host's row, run and launch; with a v1-only host `TerminalCenter.runs`, a
number per run: a relaunch reuses the process object), and an owner's
submitting Return during the pause has sent the line, so none follows and
no bar asks for one — withheld only when the state read after the pause
failed or shows a permission prompt (`inputAnswersDialog`, asked again
after that read: it may have been a second stale when the Return came, so
that Return may have gone into a dialog); then the line counts as still
typed, with its bar. The caller's other conditions (a hand-off's session
no longer idle at its prompt, a cancelled request) do not count against
it: the owner's Return itself starts a turn. Otherwise the line is
only pasted, the session's prompt counts as holding a draft until the
owner's submitting Return (or the process's start or close, which also
drop its bar), and a bar over the terminal says to press Return; the
condition that withheld the Return is logged (`TerminalCenter`/`OwnerAsks`
lines in the app's log). Nothing is typed while the session's
agent waits on a permission prompt (`needsApproval`, PROJ-11, re-read right
before the paste), or while that re-read fails (the last good state may
miss a prompt shown since): the line is held in memory and goes on the
first read of the states that succeeds and shows no prompt
(`SessionAgentStateCenter.onChange`/`onRead` →
`OwnerAsksViewModel.deliverHeldAnswers`), under the same Return rules;
it is never sent on a timer — after a minute held (`stillHeldAfter`) its
bar says it is still waiting and that Dismiss sends it through the
session's brief instead. Nor is anything typed while another answer's line
is going to that session (paste, pause, Return): that line is queued, with
its own note, and goes right after. Deliveries to one session run one at a
time and a line left without its Return keeps the next from submitting, so
two answers never share a prompt. A held or queued line whose session
stopped or started a new run meanwhile goes nowhere, and the held bar's
Dismiss cancels it — the brief lists those answers. Without bracketed paste
the line is copied, not typed, and no Return is sent. An ask with no session, or whose
session is not running, gets nothing typed: the session's next `workbench
brief` lists it under "Answered asks for you" (its own session's,
session-less and gone-session asks; the section keeps at least its first row
at the 4000-rune cap and never marks anything delivered). `delivered` is set
only by `get_ask` reading the answer (guarded `WHERE status='answered'`); a
line Claude Code never acted on (held when the app quit or dismissed,
copied and never pasted, typed and never submitted) leaves the ask
`answered`, so the next brief still lists it.

Since 2026-10-12 (board #399, Codex): the same gates hold for a `codex`
session, unchanged. The typing follows the session agent's input profile
(`AgentInputProfile`, chosen from the row's kind): Claude Code's bytes and
pauses are as above; Codex's submit is the same CR after the same bracketed
paste and the same pauses, and its Ctrl+J newline leaves a draft like Claude
Code's line-break keys. A codex run's mark is written by its SessionStart
(a NULL id set, or `startup`/`resume`), which codex fires only with the first
submitted prompt, so before that prompt the run is not reported and an
answer is only pasted. `approval` comes from codex's `PermissionRequest`
hook (PROJ-11). The Workbench launch passes `-c
check_for_update_on_startup=false`, so codex's update notice (where Return
means "Update now") cannot take a delivered Return.

Since 2026-12-27 (board #3033, Antigravity CLI, owner approved with the spec
`docs/superpowers/specs/2026-12-13-agy-harness-design.md`, P2): the same gates
hold for an `agy` session, with one more. agy reports no permission prompt, so
every tool call its hooks opened and have not closed
(`terminal_sessions.agent_open_tools`, the main conversation's and a
subagent's alike) counts as a possible one. A line is then pasted, but its
Return is held until no call of the run is open: the session host presses it
if the caller's other gates pass and nothing else reached the prompt. Text or
a Return of the owner's own meanwhile cancels it, and the line stays typed
with its bar. The state shown stays `working`. A call is over at its
`PostToolUse`, at the conversation's `Stop` or next prompt, or at an interrupt
read from the transcript; a stored value that cannot be read counts as open; a
call an earlier run left behind does not count. With a v1-only host, which
cannot hold a Return, the line stays typed for the owner. No other agent
writes the column, so nothing changes for them.

The held Return in detail (same day, after the task review):

- While the host holds it (`return_held` on its `delivered` reply), no surface
  asks the owner for a Return, which would answer agy's prompt: the bar, the
  ask, the Workchat, the review, the Watchman journal and the phone's echo
  (`result.return_held`) say it goes by itself when the tool ends. "Press
  Return" shows only when the host gives it up (`left_typed` with the line's
  id: the owner's input, a second line, a failed hold), and goes away when it
  is sent. An older host never says `return_held`, so its line asks for a
  Return as before. The phone's caption is the reply's and is not updated.
- The hold looks at the calls once more right before the write, inside the
  terminal's write lock and for 250 ms at most; a look that fails keeps
  holding. What remains: a call that opens after that read, or whose
  `PreToolUse` hook has not written yet.
- The first Return, a moment after the paste, looks the same way right before
  its write: a call that opened during the pause, or a look that fails, turns
  it into a held one. An agent that reports its permission prompts gets no
  such look; its Return goes as before.
- A given-up Return is asked for as "press Return" only while no call is open.
  While one is, or may be, the bar, the ask, the Workchat, the review toolbar
  and its approved banner, the spec review thread, the Watchman journal and
  the notice of a line left in the prompt say to look at the terminal first.
  Nothing is asked for when what gave it up was the owner's own Return: agy
  reports no permission prompt and a hold lasts only while a call is open, so
  that Return sent the line or answered the call's prompt, and nobody knows
  which. That end is unknown, as below: never shown as sent, never offered as
  unsent. An owner's Return in the pause, with no call open, still sent the
  line.
- A run that ends with the Return held sent nothing, when the pane was
  connected to its host the whole time and saw the end (the host tells of a
  Return it wrote before it tells of the exit): the line's sender hears that the
  session is gone, never "typed, press Return", and the Workchat puts the
  text, its files and its pastes back into the field. When the pane had lost
  the host during the hold, or lets go of a run it did not see end (Keep
  Sessions and Quit, an update, the owner's close), the host may press the
  Return unseen: the end is unknown, the surfaces say that the line may have
  been sent, and it is never offered as unsent nor sent again. A Return of the
  owner's own during the hold makes the end unknown in every case: when the run
  ended under the pane's eyes, when it ended before the delivery's reply, and
  when the Return was typed while the pane had no link to the host (the call
  was open when the link dropped). Only the host's word that it pressed the
  Return makes the line sent. A pane that only
  loses its connection and adopts the same live run again keeps the hold; text
  the Workchat had put back leaves the field when that line goes after all,
  unless the owner changed it. A
  give-up the pane missed while it was away is not told to it afterwards: its
  bar goes on saying that the line goes by itself.
- An agent's message (PROJ-23) whose Return is held settles as any typed one
  (`delivered`, `typed_not_submitted`, never pasted again), and its sender hears
  that it goes by itself when the call ends and is not to be sent again. The end
  is not followed: `prompt_cleared_at` is set when the prompt reads empty.
- Every sender hears that end, the spec review's round and thread question and
  the Watchman courier included. A round whose Return is held is marked for a
  relaunch as one that may have gone, until its end is known; one surely not
  sent is tried again. A Watchman correction whose Return is held, whose paste
  was cut off, or whose end nobody saw is stored as unconfirmed
  (`correction_problem` = `db.WatchmanCorrectionUnconfirmed`), never as sent:
  the Mac's journal and the phone say it may have been sent and to look at the
  terminal, after a relaunch too, with no Retry.
- A tool change a hook could not write to the database (a lock held past the
  hook's wait) is kept as a file under
  `<workspace>/sessions/<row>/tools-<agent>/`, 0600, with the operation,
  conversation and step and nothing of the payload. `<agent>` is the agent
  whose hook wrote it, not the row's: an agent started inside another agent's
  terminal inherits that row's id. Every reader and the catch-up look only at
  the folder of the row's own agent, so a change of another agent, or one with
  no agent named, never holds a Return there and is never applied. An agent
  that reports no tool calls never writes one, so nothing holds on its row.
  A session folder that does not exist holds nothing; one that is there and
  cannot be listed reads as a call open for an agent that reports its tool
  calls, and for no other.
  While one of this run is there, the host and the Desktop read the calls as
  open. The next tool or turn write of the row, or the hold itself, applies
  and deletes them; process exit and a new run clear them, and the row's
  deletion too, except where the configured database path is a link (known
  limit: the folder beside the real file stays).
  A crash between the write and the delete applies them again, which at worst
  holds until the turn or the process ends. The folder lies beside the real
  database file when the configured path is a link. Readers look for the files
  before and after they read the row. A file that cannot be read holds until a
  close of all calls newer than it is applied, from a hook or another file.
- A hook that cannot open the database, or find its row, keeps the change the
  same way, under the row id its terminal was started with, in its own agent's
  folder. Only an agent that reports its tool calls does this. When the file
  cannot be written either, the call goes unseen: the hook never denies a tool
  call and never waits for one, so nothing holds the Return then.
- A goal line is never held this way (it stays typed): its session may have
  left the goal by the time the tool ends. Its request says so (`never_hold`,
  sent only for a goal line), so the last look before the write leaves it
  typed as well when it finds a call, fails or times out. A host from before
  the field accepts the request and ignores it: that last look may still turn
  a goal line into a held one there.

The diff reviewer (board #328, 2026-10-16) uses the same delivery for its
rounds: the second fixed line `Review round #<id> sent (<n> comment[s]) — read
it with get_review <id> using the watchtower-workbench skill.` (Swift
`ReviewDeliveryLine`, a dual path with Go `reviewdiff.DeliveryLine` pinned by
`internal/reviewdiff/testdata/lines`) is typed through `SessionLineDelivery`
with `LineKey.review`, under exactly the gates above, and only after `review
send` stored the round as `sent` (REVIEW-04).

Since 2026-11-18 (Watchman phase 2, **owner approved in ask #1373**): Watchman, the owner's twin, is one more writer of `owner_asks.answer` for a session the owner handed to it (armed). It answers through `askanswer.Answerer`, the answer core moved out of the Go hub's handlers (the hub keeps its own instance): the same guarded `status = 'open'` compare-and-set, its item's outcome in the same transaction, the line typed under exactly the gates above, held while the session cannot take it — the twin's held lines persist in `<workspace>/watchman_held_asks.json`, apart from the hub's. A twin answer that loses the compare-and-set writes and types nothing (WATCHMAN-02). The brief of an armed session's own run (a row of this agent and workbench) carries the line `The owner handed this session to Watchman; asks are answered by his twin; do not wait, keep working.`; an unarmed session's brief is unchanged, and a failed arming read leaves the line out (logged).

*2026-12-29 amendment (#3907, additive):* with a goal that is not reached, that line names it (`… to Watchman with goal #G; …`) and asks to break it into tasks under #G (`watchmangoal.HandedOverText`); the message the session gets at the hand-over is `Watchman: ` and the same text. A handed session's `create_targets` nests its new top-level targets under the target it is bound to, the goal's or one under it (a failed session or arming lookup fails the call), and `set_session_target` warns when the session leaves the goal (PROJ-09 amendment of the same date).

*2026-12-30 amendment (#3950, additive):* that line also asks for an answer in the session's next turn (what done means, the tasks left, what blocks it) and for a target under #G for every task that is not on the board; Watchman's first check-in reads the answer from the session's transcript. Guard: `internal/watchmangoal/handover_test.go::TestHandOver_QueuesTheMessage`.

An option pressed on the Stream Deck (AGENT-07) calls the same `answerQuick` as the card's button: the same guarded update first, then the same delivery under the same gates. **Approve** pressed on the Stream Deck sends the answer the review drawer would build through the same `answerQuick`, under the same gates.

**Why locked:** Owner decisions (spec 2026-10-03, decision 3; board #379,
2026-10-04). An automatic Return could confirm whatever Claude Code's TUI
shows at that moment without the owner seeing it: a permission dialog's
default — hence the hold, the re-read before the paste and after the pause,
a Return only where the hooks vouch for the state this run (a run they
marked and the agent has not turned to has no dialog up: one comes only
from a turn, and its hook would write `approval`), and no
keystrokes without bracketed paste — or a half-typed prompt, which it would
submit together with the answer — hence no Return over the owner's draft.
Two lines pasted into one prompt would be submitted as one message — hence
one delivery per session at a time. A line with a line break of its own
(other than a Workchat line, which is one bracketed paste) could submit early or split; and a line typed before the answer is stored
would send the agent to read an answer that is not there — the
`WorkbenchCommentPrompt` rule carried over to asks.

**Test guards:**
- `WatchtowerDesktop/Tests/OwnerAsksViewModelTests.swift::testProj12_TheAnswerIsStoredBeforeTheLineIsTypedThenSubmitted` (a probed process reads the DB at input time; one bracketed paste with no control byte inside, then Return alone), `testProj12_ASessionAtAPermissionPromptGetsTheLineOnlyAfterTheAnswer` (nothing typed or copied while held, delivered once after), `testProj12_OverTheOwnersHalfTypedTextTheLineIsOnlyPasted` (at once and after a hold; a dialog key is no draft), `testProj12_WithoutTheStateHooksTheLineIsOnlyPasted`, `testAPermissionPromptDuringThePauseLeavesTheLineTyped` (a line left typed keeps the next answer from submitting it, through a dialog key), `testAHandOffLeftWithoutItsReturnKeepsTheAnswerFromSubmittingIt`, `testAFailedStateReadAfterThePauseLeavesTheLineTyped`, `testAFailedStateReadBeforeThePasteHoldsTheLine`, `testALongHeldAnswerSaysItStillWaitsAndIsNeverSentOnATimer`, `testProj12_AnAnswerIntoABackgroundSessionGetsTheReturn` (board #411: Agents working is a turn end, so the answer gets its Return as into a stopped session), `testProj12_ABackgroundSessionAtASubagentPermissionPromptHoldsTheLine` (board #411: a background agent's permission prompt stores `approval`, which outranks Agents working, and the line is held)
- `internal/asks/line_test.go::TestDeliveryLineFixtures`, `internal/asks/line_test.go::TestDeliveryLineIsOneLine`
- `WatchtowerDesktop/Tests/Core/OwnerAskPromptTests.swift` (`testTheLineMatchesEveryGoFixture`, `testTheLineIsOneLineWithNoControlCharacters`)
- `WatchtowerDesktop/Tests/TerminalCenterTests.swift` (`testAnAnswerLineIsPastedAsOneLineThenSubmittedWithItsOwnReturn` — the Return strictly after the pause, `testOverTheOwnersDraftSubmitPromptOnlyPastes`, `testTheOwnerTypingDuringThePauseStopsTheReturn`, `testALineLeftWithoutItsReturnKeepsTheNextFromSubmittingIt`, `testClaudeCodeLineBreakKeysLeaveTheDraft`, `testProj12_ShiftTabKeepsTheAnswersReturn` (#1748: Shift+Tab leaves the draft state as it was, during a pause too), `testProj12_EscAndCtrlCStayDrafts` (#1748: Esc and Ctrl+C leave a draft, so an answer is only pasted — a queued message they pop back into the prompt is never submitted with it), `testAFailedRefreshAfterThePauseStopsTheReturn`, `testWithoutBracketedPasteTheLineIsCopiedNotTyped`, `testAHandOffWithoutBracketedPasteIsCopiedAndNotSubmitted`)
- `WatchtowerDesktop/Tests/CodeNav/CodeHandoffCenterTests.swift` (`testAFailedStateReadAfterTheAnswersPauseLeavesTheLineTyped`, `testProj12_WithoutTheStateHooksAnAnswerIsOnlyPasted` — no state row, an earlier run's state or mark, an unknown value: only pasted, the bar asks for Return; `testProj12_AFreshOrResumedRunWithTheStateHooksGetsTheReturn` — the run's mark gets the Return and no bar, a relaunch's leftover state does not; `testProj12_ACompactWhileIdleKeepsTheReturn` — a mark, then a turn's `waiting`, each across a compaction's id move, read through the real stored-row query; all the wiring through a real `SessionAgentStateCenter`)
- `cmd/workbench_brief_session_test.go::TestProj12_ANewRunWithTheStateHooksIsMarked` (startup and resume with the state hooks mark the run; without them, or for a nested `claude -p`, nothing is stamped), `cmd/workbench_brief_session_test.go::TestProj12_CompactWhileIdleKeepsTheRunsState` (a `compact` SessionStart onto the same or a new id keeps a turn's `waiting` or the run's mark and its stamp)
- Codex (2026-10-12, board #399): `WatchtowerDesktop/Tests/TerminalCenterSubmitTests.swift` (`testProj12_CodexAnswerHeldWhileApproval`, `testProj12_CodexAnswerNotSubmittedBeforeHooksReported`, `testProj12_CodexShiftTabKeepsTheDraftState` (#1748)); supporting: `TerminalCenterSubmitTests` (`testCodexSubmitIsBracketedPasteThenCR`, `testCodexMultilineAnswerOnePrompt`, `testCodexDraftTrackingUsesCodexNewline`), `WatchtowerDesktop/Tests/Core/AgentInputProfileTests.swift` (`testClaudeProfileBytesUnchanged`, `testCodexProfileIsCRSubmitWithCtrlJNewline`); every existing PROJ-12 guard unchanged
- Antigravity before its first hook (board #3033): `internal/sessionline/agy_gate_test.go::TestAgyNothingSubmittedBeforeFirstHook`
- An open tool call (2026-12-27, board #3033): `internal/sessionhost/toolgate_test.go` (`TestProj12_AgyAnswerHeldWhileToolOpen`, `TestProj12_ToolOpenWithoutAGateLeavesTheLineTyped`, `TestProj12_HeldReturnLooksAgainBeforeTheWrite`, `TestProj12_LastLookIsBounded`, `TestProj12_FirstReturnLooksAgainBeforeTheWrite`, `TestProj12_FirstReturnAfterItsLook`, `TestProj12_FirstReturnsLookIsBounded`, `TestProj12_NoLookForAnAgentWithoutReportedTools`, `TestProj12_HeldReturnWhenTheDatabaseDoesNotOpen`, `TestProj12_HeldReturnIsToldAndGivenUp`, `TestProj12_ToolOpenWithoutAGatePromisesNoReturn`, `TestProj12_ExitNeverOvertakesTheSubmittedEvent`), `internal/askanswer/toolopen_test.go::TestProj12_AnswerCheckSaysToolOpen`, `internal/sessionmsg/delivery/midturn_test.go::TestProj23_AHeldReturnTellsTheSenderItGoesByItself`, `WatchtowerDesktop/Tests/TerminalCenterSubmitTests.swift` (`testAnswerHeldWhileToolOpen`, `testAnswerHeldWhileASubagentsToolOpen`, `testAV1HostLeavesTheLineTypedWhileAToolIsOpen`, `testProj12_HeldReturnAsksForNothingUntilGivenUp`, `testProj12_AReturnGivenUpWithACallOpenSaysToLookFirst`), `WatchtowerDesktop/Tests/SessionAgentStateCenterTests.swift` (`testProj12_KeptToolChangeReadsAsAnOpenCall`, `testProj12_ToolChangesKeptDuringTheRowReadCount`), `WatchtowerDesktop/Tests/Core/OpenToolsFixtureTests.swift::testProj12_KeptToolChangeHoldsTheReturn`, `WatchtowerMobile/Tests/SessionInputWiringTests.swift::testProj12_ATypedDeliveryWhoseReturnIsHeldAsksForNothing`, `WatchtowerMobile/Tests/AskFormTests.swift::testProj12_ATypedAnswerWhoseReturnIsHeldAsksForNothing`; supporting: `internal/sessionstate/status_test.go::TestToolOpen_LateSetAfterExitIgnored`, `cmd/workbench_hook_agy_test.go` (`TestAgyToolWindowClosedByStop`, `TestAgyToolWindowClosedByTheNextPrompt`, `TestAgyToolWindowNotInheritedByNextRun`, `TestAgyToolWindowClosedByInterrupt`, `TestAgyToolHookWithoutItsRowHolds`, `TestAgyToolHookNothingKeptNeverDenies`), `cmd/workbench_hook_agy_foreign_test.go::TestProj12_AgyInsideAnotherAgentsTerminalHoldsNothing`, `internal/db/kept_tool_changes_test.go`, `internal/sessionstate/kept_tools_test.go`, `WatchtowerDesktop/Tests/TerminalCenterReattachTests.swift::testAdoptingTheSameRunKeepsItsHeldReturn`, `WatchtowerDesktop/Tests/Core/TerminalSessionQueriesTests.swift::testOpenToolsRead`; the ends of a held Return (fix round 4): `internal/db/kept_tool_changes_test.go::TestProj12_UnreadableSessionFolderHoldsItsOwnAgent`, `internal/harness/all/tool_reporters_test.go`, `WatchtowerDesktop/Tests/Core/OpenToolsFixtureTests.swift::testKeptToolChangesUnrecorded`, `TerminalCenterSubmitTests` (`testARunEndedAfterTheOwnersReturnBeforeItsReply`, `testARunEndedAfterTheOwnersReturnInTheHold`, `testAReturnTypedWithTheHostAwayIsNotTheOwnersSend`, `testAReturnTypedWithTheHostAwayThenGivenUpIsUnsure`, `testProj12_AReturnGivenUpAfterTheOwnersReturnIsUnsure`), `WorkchatHeldReturnTests.testProj12_ALineTheOwnerReturnedHimselfIsUnconfirmed`, `SpecReviewLoopCenterTests` (`testAHeldRoundWithAnUnknownEndIsShownAndNeverSentAgain`, `testARoundHeldAtTheQuitIsNotSentAgain`, `testAHeldRoundThatNeverWentIsTriedAgain`), `SpecReviewThreadCenterTests.testAHeldQuestionsReturnEndIsToldInTheThread`, `WatchmanCorrectTests` (`testAHeldReturnIsStoredAsUnconfirmedUntilItsEnd`, `testACourierLineWhoseHeldReturnEnded`, `testACutOffCourierLineIsNotStampedSent`, `testAnUnconfirmedCorrectionAfterARelaunchHasNoRetry`), `internal/db/watchman_guard_test.go::TestWatchmanCorrectionUnconfirmed_SameOnTheDesktop`
- `WatchtowerDesktop/Tests/Core/OwnerAskQueriesTests.swift` (`testAnsweringAnAskWithdrawnMeanwhileThrowsNotOpenAndWritesNothing`)
- `cmd/workbench_brief_test.go::TestProj12_AnsweredAskSurvivesAFullBoard`
- Events lost (OpenCode, #3394): `internal/askanswer/lost_test.go` (`TestLostEventsHoldEveryLine`, `TestLostEventsAfterThePasteGetNoReturn`, `TestLostEventsReadFromTheMark`), `internal/sessionline/gate_test.go::TestGate_LostEventsHoldEveryState`, `cmd/workbench_opencode_hooks_test.go::TestOpenCodeLostStreamHoldsEveryLine`, `cmd/session_host_watch_test.go::TestLostMarkBelongsToHookPluginsAlone`, `internal/hub/actions/handlers/session_input_test.go::TestOpenCodeLostStreamHoldsThePhoneLine`, `internal/hub/actions/handlers/permission_test.go::TestInterruptWithLostEventsSendsNoEsc`, `internal/sessionmsg/delivery/deliver_test.go::TestProj23_LostEventsHoldTheLine`; Desktop: `SessionLineDeliveryTests` (`testLostEventsHoldEveryLine`, `testLostEventsAfterThePasteGetNoReturn`, `testAnApprovalThenLostStillHoldsUntilANewRun`), `OwnerAsksViewModelTests::testProj12_AnAnswerIsHeldOnceTheEventsAreLost`, `CodeHandoffCenterTests` (`testASessionWithLostEventsGetsNoPasteAndNoReturn`; the read at Send: `testEventsLostSinceTheLastPollGetNoPaste`, `testAnApprovalSinceTheLastPollGetsNoPaste`, `testAFailedStateReadBeforeThePasteGetsNoPaste`, `testARelaunchDuringTheStateReadGetsNoPaste`), `WorkchatModelTests::testLostEventsHoldTheMessageAndTheStop`, `SessionControlTests` (`testLostEventsHoldBothLineChecksAndTheEsc`; the read at Stop: `testInterruptReadsTheStateFresh`, `testInterruptSendsNothingAfterAFailedStateRead`, `testInterruptSendsNothingIntoARunStartedDuringTheRead`), `TerminalCenterSubmitTests::testATypedAnswersBarWithLostEventsSaysToLookAndEndsOnTheReturn`; the mark is no submit: `internal/sessionmsg/delivery/deliver_test.go::TestPromptFlagKeptWhenTheEventsAreLost`
- Stream Deck (2026-12-25, ask #3046): `WatchtowerDesktop/Tests/StreamDeckAnswerReceiverTests.swift::testProj12_DeckPressStoresTheCardsAnswerAndDelivery`
- **Approve** on the Stream Deck (2026-12-25, ask #3087): `WatchtowerDesktop/Tests/StreamDeckApprovalTests.swift::testProj12_DeckApproveStoresTheDrawersAnswerAndDelivery`
- Quick ask (board #501, 2026-10-11; wording unchanged — a tap or a Reply in the banner or the stack is an answer in the Desktop and goes through the drawer's own call, `OwnerAsksViewModel.answer(_:with:)`, spec 2026-10-10 Part 11.2): `WatchtowerDesktop/Tests/OwnerAsksViewModelTests.swift::testProj12_AQuickAnswerFromTheBannerIsStoredThenDeliveredLikeTheDrawers` (the same stored answer and line bytes as the drawer's, stored before anything is typed; the same paste, pause and Return rules: held at a permission prompt, only pasted over the owner's draft), `testProj12_AReplyIsSentAsOtherOnOneLine` (line breaks and control characters as spaces, trimmed, at most 500 runes; a blank Reply sends nothing); supporting: `testAQuickTapOnAWithdrawnAskTypesNothing` (withdrawn meanwhile: nothing written or typed, the card leaves the banner and the stack)
- supporting: `OwnerAsksViewModelTests` (`testCopiedShowsTheCopiedAnswerHint` — no keystroke and no Return without bracketed paste; `testAPermissionPromptDuringThePauseLeavesTheLineTyped`; `testAHeldAnswerGoesNowhereOnceItsSessionStops`, `testAHeldAnswerNeverReachesALaterRunOfItsSession`, `testTwoHeldAnswersToOneSessionGoOneAfterTheOther`, `testAnAnswerDuringAnotherAnswersPauseIsQueuedThenGoesNext`, `testDismissingAHeldAnswerCancelsItsDelivery`, `testAfterTheOwnersReturnOrADialogKeyTheLineIsSubmitted`, `testAHoldThatEndedBeforeTheWaitIsNotMarkedStillWaiting`); `TerminalCenterTests::testATypedAnswerHintStaysThroughKeysIntoAPermissionDialog`; `CodeHandoffCenterTests::testAnAnswerIntoASessionWaitingThisRunIsSubmitted`, `testAHandOffIntoABackgroundSessionIsAtThePrompt` (board #411, ruling R52); `TerminalOwnerInputTests::testOnlyTheOwnersInputIsReported` (the owner's bytes, never the app's paste); `SessionAgentStateCenterTests::testAnAnswerHeldAtAPermissionPromptGoesOnTheReadThatShowsItAnswered` (the wiring through the stored states); `SessionAgentStatusTests::testTheRunsMarkSaysTheHooksReportThisRun`; `TerminalCenterTests` (`testARelaunchDuringThePauseGetsNoReturn`, `testALineIntoARelaunchedRunDuringAnOldPauseIsSubmitted`, `testTheOwnersReturnDuringThePauseSkipsOurs` — also `\` then Return is no submit, `testTheOwnersReturnDuringThePauseOverADialogOrAFailedReadLeavesTheLineTyped`, `testTheOwnersReturnDuringThePauseCountsWhateverTheCallersOtherCondition`, `testARestartDropsTheLastRunsPasteBar`); `cmd/workbench_brief_session_test.go::TestApplySessionStart_HooksReadErrorStillMovesTheID`; `OwnerAsksViewModelTests` (`testARelaunchDuringThePauseGetsNoReturn`, `testARelaunchDuringTheReadBeforeThePasteTypesNothing`, `testTheOwnersReturnDuringThePauseSendsTheAnswer`); `internal/db/terminal_sessions_test.go` (`TestMarkTerminalAgentRun_NewRunStartsEmpty`, `TestClearTerminalAgentState_LeavesNoStamp`); `cmd/workbench_brief_test.go::TestProjectBrief_AnsweredAsksForItsSession` (own and session-less listed, another session's counted, nothing delivered by the brief); `internal/tools/workbench_asks_test.go::TestGetAsk_OpenAnsweredAndAnotherWorkbench` (only `get_ask` delivers)
- Diff reviewer round line (2026-10-16, board #328): `WatchtowerDesktop/Tests/Core/ReviewDeliveryLineTests.swift::testMatchesGoFixtures`, `WatchtowerDesktop/Tests/SessionLineDeliveryReviewTests.swift`, `internal/reviewdiff/line_test.go::TestDeliveryLine_Fixtures`
- Since Go hub phase 3 Task 7 (2026-11-01) the Desktop guards above pin the app's own typing, which a run in a **v1-only session host** still gets (a host an app update left running refuses Hello v2; `SessionHostClient.hostVersion` 1, `TerminalCenter.typeLocally`); they run on a v1 fake (`hostDelivers = false`). With a v2 host the same guards' Desktop half — the holds, the queue, the hooks, the re-check answer, the clipboard and the bars — runs on the stand-in host `WatchtowerDesktop/Tests/FakeHostDelivery.swift`, and the host's half is the Go tests listed row by row below ("Swift guard → Go test"), each end to end through `Deliver` with real bytes.
- Desktop on `session-host` v2 (Go hub phase 3 Task 7): `WatchtowerDesktop/Tests/SessionHostV2ClientTests.swift` (`testHelloV2`; v1 host: `testAV1HostIsSpokenToInV1` — the v1 host's real reply, an Error frame and a closed connection, then Hello v1 —, `testAV1HostKeepsTodaysTyping`, `testAV1HostIsStoppedByTheHangUp`, `testTheVersionIsSettledOnEachControlConnection`; `testDeliverAnswersTheRecheckWithSessionControlState` — the request names the run's row, run and launch with the pre-check, the re-check answer carries the fresh read, the hooks/permission condition and the dialog —, `testOnlyItsOwnCheckAndAnswerCount`, `testNoPasteModeCopiesToThePasteboard`, `testAPhoneLineIsHeldByTheHostOverPromptText`, `testADroppedDeliveryConnectionMayHaveTyped`, `testARefusedDeliveryTypedNothing`, `testDeliveryEventsShowPaneHints`, `testRequestedExitIsClosedByAppAndCleansNothing`, `testCloseSendsTheHostsStop` — the close returns only after the run's exit —, `testALaunchNamesItsAgent`, `testPromptHintsGoToTheRunsHost`, `testInputThatIsNotTheOwnersGoesAsInputTo` — #1743: the Interrupt's Esc and a terminal reply go as `InputTo` naming the run, the owner's key as `Input` —, `testFocusReportsGoAsInputTo`), `WatchtowerDesktop/Tests/ComposerDeliverTests.swift` (`testComposerNeverWritesThePTYDirectly`, `testAskAnswerGoesThroughDeliver`), `TerminalCenterTests` (`testWithoutBracketedPasteTheHostsLineIsCopiedNotTyped`, `testTheRecheckCarriesTheFreshReadTheConditionAndTheDialog`, `testTheOwnersReturnLetsTheNextLineSubmit`, `testAnInterruptedDeliveryMayBeTyped`, `testCloseOfAHostedRunAsksTheHostToStop`, `testCloseOfAHostedRunWaitsForItsExitThenKills`, `testCloseFallsBackToTheHangUpWhenTheHostCannotStop`, `testPromptHintsGoOncePerChange`, `testAPromptHintNotSentIsSentOnTheNextRead`), `TerminalCenterSubmitTests` (`testCodexLinesAskForTheProfilesPause`, `testCodexOwnerDraftUsesCodexNewline`)
- Go `session-host` `Deliver` (Go hub phase 1, **ask #812**; the Desktop's since Go hub phase 3 Task 7): the same delivery inside `watchtower session-host` (`internal/sessionhost/deliver.go`, prompt state in `prompt.go`), the Go hub's and — with a v2 host — the Desktop's only way to type a line. Go tests, end to end through `Deliver` with real PTY bytes (which Desktop guard each one stands beside is the next item): `internal/sessionhost/deliver_test.go::TestProj12_AnAnswerLineIsPastedAsOneLineThenSubmittedWithItsOwnReturn` (`\r\n\x1bmore` dropped, the Return strictly after the pause), `TestProj12_OverTheOwnersDraftSubmitPromptOnlyPastes` (over a draft only pasted; the owner's Return, then a key into a dialog through a real PromptHint, then the line is submitted; a relaunch empties the prompt), `TestProj12_TheOwnerTypingDuringThePauseStopsTheReturn` (typed inside the settle sleep), `TestProj12_ShiftTabKeepsTheAnswersReturn` and `internal/sessionhost/prompt_test.go::TestProj12_ShiftTabKeepsTheDraftState` (#1748: Shift+Tab keeps the draft state under both profiles, during a pause too; Esc and Ctrl+C leave the answer typed), `internal/sessionhost/prompt_test.go::TestProj12_EscAndCtrlCStayDrafts` (Esc, Ctrl+C, Option+key, cursor keys and Shift+Tab then text stay drafts, during a pause too), `TestProj12_ALineLeftWithoutItsReturnKeepsTheNextFromSubmittingIt` (a dialog's Return keeps the line, the owner's Return lets the next submit, a relaunch empties the prompt), `TestProj12_AFailedRefreshAfterThePauseStopsTheReturn`, `TestProj12_WithoutBracketedPasteTheLineIsNotTyped`, `TestProj12_ARelaunchDuringThePauseGetsNoReturn`, `TestProj12_TheOwnersReturnDuringThePauseOverADialogOrAFailedReadLeavesTheLineTyped`, `TestProj12_CodexSubmitIsBracketedPasteThenCR`, `TestProj12_CodexMultilineAnswerOnePrompt`, `TestProj12_OverTheOwnersHalfTypedTextTheLineIsOnlyPasted` (the host's half of the OwnerAsks guard: over "fix the" only pasted; a dialog key, then "next step"; the held answer only pasted), `TestALineIntoARelaunchedRunDuringAnOldPauseIsSubmitted`; `internal/sessionhost/prompt_test.go::TestClaudeCodeLineBreakKeysLeaveTheDraft`, `TestTheOwnersReturnDuringThePauseSkipsOurs` (and through `Deliver`: the owner's "text⏎" in the settle sleep, no second Return; a Return into a dialog, then ours; `\` then Return, typed), `TestCodexDraftTrackingUsesCodexNewline` (and through `Deliver` under the codex profile), `TestADialogKeyIsNoDraft`, `TestClaudeProfileBytesUnchanged`, `TestCodexProfileIsCRSubmitWithCtrlJNewline`; supporting: `deliver_test.go` (`TestHoldIfPromptTextHoldsOverAnOwnerDraft`, `TestHoldIfPromptTextHoldsOverAPendingReturn`, `TestHoldIfPromptTextHoldsOverALineLeftTyped`, `TestWithoutHoldIfPromptTextALineBesideTheDraftIsTyped`, `TestDeliverCheckTimeoutLeavesLineTyped`, `TestADroppedRequesterDuringThePauseLeavesTheLineTyped`, `TestProj12_TerminalRepliesAsInputToKeepTheAnswersReturn` — the host's half of #1743: replies sent as `InputTo` leave no draft, the same bytes as `Input` do) (the hold of a PROJ-16 phone line over the owner's draft, a pending Return or a line left typed; an ask answer is typed beside the draft as above)
- Swift guard → Go test (the v2 host's half; the Swift guard itself stays and pins the v1-host path), row by row:
  - `TerminalCenterTests::testAnAnswerLineIsPastedAsOneLineThenSubmittedWithItsOwnReturn` → `internal/sessionhost/deliver_test.go::TestProj12_AnAnswerLineIsPastedAsOneLineThenSubmittedWithItsOwnReturn`
  - `TerminalCenterTests::testOverTheOwnersDraftSubmitPromptOnlyPastes` → `internal/sessionhost/deliver_test.go::TestProj12_OverTheOwnersDraftSubmitPromptOnlyPastes`
  - `TerminalCenterTests::testTheOwnerTypingDuringThePauseStopsTheReturn` → `internal/sessionhost/deliver_test.go::TestProj12_TheOwnerTypingDuringThePauseStopsTheReturn`
  - `TerminalCenterTests::testALineLeftWithoutItsReturnKeepsTheNextFromSubmittingIt` → `internal/sessionhost/deliver_test.go::TestProj12_ALineLeftWithoutItsReturnKeepsTheNextFromSubmittingIt`
  - `TerminalCenterTests::testClaudeCodeLineBreakKeysLeaveTheDraft` → `internal/sessionhost/prompt_test.go::TestClaudeCodeLineBreakKeysLeaveTheDraft`
  - `TerminalCenterTests::testAFailedRefreshAfterThePauseStopsTheReturn` → `internal/sessionhost/deliver_test.go::TestProj12_AFailedRefreshAfterThePauseStopsTheReturn`
  - `TerminalCenterTests::testWithoutBracketedPasteTheLineIsCopiedNotTyped` → `internal/sessionhost/deliver_test.go::TestProj12_WithoutBracketedPasteTheLineIsNotTyped` (the host types nothing; the clipboard half with a v2 host is Swift `testWithoutBracketedPasteTheHostsLineIsCopiedNotTyped`)
  - `TerminalCenterTests::testAHandOffWithoutBracketedPasteIsCopiedAndNotSubmitted` → `internal/sessionhost/deliver_test.go::TestProj12_WithoutBracketedPasteTheLineIsNotTyped`
  - `TerminalCenterTests::testARunningSessionGetsOneBracketedPasteWithNoEnter` → `internal/sessionhost/deliver_test.go::TestProj12_ALineLeftWithoutItsReturnKeepsTheNextFromSubmittingIt` (`SubmitIf` false: one paste, no Return) and `TestProj12_AnAnswerLineIsPastedAsOneLineThenSubmittedWithItsOwnReturn` (the paste's bytes)
  - `TerminalCenterTests::testTheOwnersReturnDuringThePauseSkipsOurs` → `internal/sessionhost/prompt_test.go::TestTheOwnersReturnDuringThePauseSkipsOurs`
  - `TerminalCenterTests::testTheOwnersReturnDuringThePauseOverADialogOrAFailedReadLeavesTheLineTyped` → `internal/sessionhost/deliver_test.go::TestProj12_TheOwnersReturnDuringThePauseOverADialogOrAFailedReadLeavesTheLineTyped`
  - `TerminalCenterTests::testTheOwnersReturnDuringThePauseCountsWhateverTheCallersOtherCondition` → `internal/sessionhost/deliver_test.go::TestProj12_TheOwnersReturnDuringThePauseOverADialogOrAFailedReadLeavesTheLineTyped`, its `control: sent by the owner` case (`CanSubmit: false` → submitted)
  - `TerminalCenterTests::testARelaunchDuringThePauseGetsNoReturn` → `internal/sessionhost/deliver_test.go::TestProj12_ARelaunchDuringThePauseGetsNoReturn`
  - `TerminalCenterTests::testALineIntoARelaunchedRunDuringAnOldPauseIsSubmitted` → `internal/sessionhost/deliver_test.go::TestALineIntoARelaunchedRunDuringAnOldPauseIsSubmitted`
  - `TerminalCenterSubmitTests::testCodexSubmitIsBracketedPasteThenCR` → `internal/sessionhost/deliver_test.go::TestProj12_CodexSubmitIsBracketedPasteThenCR`
  - `TerminalCenterSubmitTests::testCodexMultilineAnswerOnePrompt` → `internal/sessionhost/deliver_test.go::TestProj12_CodexMultilineAnswerOnePrompt`
  - `TerminalCenterSubmitTests::testCodexDraftTrackingUsesCodexNewline` → `internal/sessionhost/prompt_test.go::TestCodexDraftTrackingUsesCodexNewline`
  - `OwnerAsksViewModelTests::testProj12_OverTheOwnersHalfTypedTextTheLineIsOnlyPasted` → `internal/sessionhost/deliver_test.go::TestProj12_OverTheOwnersHalfTypedTextTheLineIsOnlyPasted` (the host's half; the hold and the typed note stay in the Swift guard)
  - `OwnerAsksViewModelTests::testAfterTheOwnersReturnOrADialogKeyTheLineIsSubmitted` → `internal/sessionhost/deliver_test.go::TestProj12_OverTheOwnersDraftSubmitPromptOnlyPastes` (the owner's Return, then a dialog key, then a line submitted)
  - `OwnerAsksViewModelTests::testTheOwnersReturnDuringThePauseSendsTheAnswer` → `internal/sessionhost/prompt_test.go::TestTheOwnersReturnDuringThePauseSkipsOurs` (its `Deliver` half: the owner's Return in the settle sleep, no second Return)

- Watchman (2026-11-18, ask #1373): `cmd/workbench_brief_watchman_test.go::TestProj12_BriefCarriesWatchmanLineWhileArmed`, `cmd/workbench_brief_watchman_test.go::TestProj12_BriefWithoutWatchmanLineWhenUnarmed`; `internal/askanswer/answerer_test.go::TestWATCHMAN02_TwinNeverOverwritesOwnerAnswer`; supporting: `internal/askanswer/answerer_test.go` (`TestAnswerer_HeldKeyKeepsLedgersApart`, `TestAnswerer_HeldLinesReloadAcrossInstances`, `TestAnswerer_SessionGoneStoresAnswer`); every existing `TestProj12_*` unchanged
- Watchman stall ping (2026-11-21, tuning spec §4b, ask #1705; additive, nothing weakened): the twin's stall ping is a line typed into an armed session that answers no ask, under these same gates through `Answerer.SubmitLineNow` — the hooks reported this run, no permission prompt, the host holds it rather than paste beside the owner's draft (`HoldIfPromptText`), the session still stopped by the stop the tick saw (read before the paste, else nothing typed; and in the after-pause check, whose failed read also refuses: no Return, counted as typed), never queued or kept for later: `internal/askanswer/answerer_test.go::TestAnswerer_SubmitLineNowNeverQueues`, `internal/askanswer/answerer_test.go::TestAnswerer_SubmitLineNowOnlyIntoTheSameStop`, `internal/watchmanact/stall_test.go::TestStall_DraftHoldsPing`, `internal/watchmanact/stall_test.go::TestStall_NeedsApprovalNotPinged`.
- Computer-use dialogs (2026-12-27, ask #3202): `internal/sessionline/gate_test.go::TestProj12_TerminalDialogHoldsLinesWhileWorking`, `internal/askanswer/answerer_test.go::TestProj12_TerminalDialogHoldsTheAnswersLineAndTakesNoDecision`, `internal/askanswer/answerer_test.go::TestProj12_TerminalDialogDuringThePauseLeavesTheLineTyped`; `WatchtowerDesktop/Tests/SessionLineDeliveryTests.swift::testProj12_ATerminalDialogHoldsLinesWhileTheStateSaysWorking`, `WatchtowerDesktop/Tests/TerminalCenterDialogTests.swift::testProj12_TheOwnersReturnDuringThePauseOverATerminalDialogLeavesTheLineTyped`; every existing `TestProj12_*` unchanged

**Locked since:** 2026-10-03

**Amended 2026-12-22 (native session delivery, target #3436, spec `docs/superpowers/specs/2026-12-21-native-session-delivery-design.md`, Contracts; **owner approved in ask #2876**):** an ask, review or spec-review line may go through the agent's own input channel (Claude's messaging socket, Codex's app-server behind `workbench codex-run`) when the host's `Deliver` has `allow_native`, the run has a registered route and its conversation is the row's. Then nothing is typed, the owner's draft is not touched and no Return is written, so `prompt_has_text` does not apply on that path. The conditions "the hooks reported this run" (`submit_if`; a run nobody vouches for never goes native) and "no permission prompt" stay: a dialog holds a native line before any byte (outcome `held`, reason `held_dialog`, nothing written, the PTY gets no byte). A line the channel took but could not confirm is `unknown` (never pasted, never sent again, the route off for the run); a refusal before any byte falls back to today's paste with today's gates, and that paste also holds at a permission dialog it finds under the paste lock (`held_dialog`, no byte written) whatever `hold_if_prompt_text` says, as the native line would (spec C4). Every paste path above is unchanged. Guards, none weakened, renamed or split: the `TestProj12_*` and `TestHoldIfPromptText*` suites and the Swift `TerminalCenter*` tests do not set `allow_native` and pass as before. New: `internal/sessionhost/deliver_native_test.go::TestProj12_NativeHoldsAtAPermissionDialog` (the native twin of `TestDeliverHoldsAtAPermissionDialogBeforeAnyByte`), `TestProj12_NativeRefusalHoldsAtADialogRaisedDuringSend`, `TestNativeDeliverLeavesTheDraft`, `TestNativeNeedsSubmitIf`, `TestNativeRecheckRefusedOrSilentWritesNothing`, `TestNativeUnknownIsNeverPasted`, `TestRequestWithoutAllowNativePastes`; `WatchtowerDesktop/Tests/SessionLineDeliveryTests.swift::testGoesNativeForEveryLineKey`, `testReviewLineGoesNativeBesideADraft`, `testBrokenNativeLineNeverAsksForReturn`; `internal/hub/actions/handlers/native_test.go::TestAskAnswerUnknownIsKeptAndEchoed`.

**Amended 2026-12-27 (computer-use dialogs in the terminal, board #3700, **owner approved in ask #3202**):** a dialog (PROJ-11, the amendment of the same date) counts as a permission prompt from its call's row on, so lines are held up to 3 s before `approval` is written, also while the stored state still says `working`. The checks before the paste and before the Return read the row with the state. The same gate serves the phone's lines (PROJ-16) and the agents' messages (PROJ-23), so both are held the same way (`needs_approval`).

## PROJ-13 — the ask guard never traps a turn

**Status:** Enforced (Go; owner approved 2026-10-03 as the spec's "PROJ-12", renumbered; amended 2026-10-03 with the `finish_session` reminder (prompt v2); amended 2026-10-10 for the ask guard v3 (#478); rewritten 2026-10-11 for presence and the three ask levels — owner approved 2026-10-05, ask #66; 2026-10-10, asks #145/#146; the business spec that amends PROJ-13 approved 2026-10-11, ask #148; board #395, see the changelog; amended 2026-10-12 for Codex sessions, owner approved with the Codex design spec in ask #189, board #399; amended 2026-10-15 for the ask guard modes and the finish check — owner approved in ask #141 (modes) and ask #146 (spec), board #266; amended 2026-11-07 for classifier v5 (the chat question's context and yes/no options, the raised ask's summary) — owner approved in ask #562; amended 2026-11-21 for a session handed to Watchman, spec `docs/superpowers/specs/2026-11-21-watchman-tuning-design.md`, owner approved in ask #1705, board #2144; amended 2026-12-06 for the recorded full request's text — owner decision in ask #1094, board #1202)

**Observable:** The `Stop` ask guard is the command hook `workbench ask-guard
--workbench N --stop` (`timeout: 30`). It never blocks when `stop_hook_active`
is true, and it blocks at most once per Stop, so the Stop after a block always
passes. It classifies `last_assistant_message` with the v5 text
(`internal/devpack/askguard_classifier.md`, pinned by a golden) through
Watchtower's light-tier model (≤ 20 s, its child process group killed and
reaped on the budget or a signal), and decides by a fixed table: in the
request phase a named ask covers only itself: a request for a review, a manual
check or several decisions left as text that is not the named ask is sent back
(`R-full`); a single short question left as text that is not the named ask
passes only when the owner is present in this session (its pane on screen in
the key window of the active app, the screen awake and unlocked:
`owner_presence` names the session with a write at most 90 s old), the session is not
handed to Watchman (armed directly, via a target or through its parent session; read from the database, the arm
sidecar only when that read fails, and an unreadable arming keeps the presence;
in such a session the ask tool's denial uses the away reason), the folder
has the core state hooks, the finish check passes, and the question is
recorded on the session (`chat_question`, `chat_question_at`); otherwise it is
sent back (`R-away`); a closing summary after `finish_session` is never a
request. Then, as in v2/v3, a message that says all of the session's work is
complete without saying it called `finish_session` is sent back (`R-finish`;
with a short question it would have passed, `R-finish-ask`, nothing recorded).
On `stop_hook_active` a short question is still recorded (raised at once by
the Desktop when the owner is away), never sent back. The reasons are fixed Go
strings. An input or model failure — unreadable, empty or never-closed input,
a model timeout, error or malformed output, a panic — prints nothing on stdout
and exits 0, so the turn ends. A database failure — cannot open, locked,
missing columns, a read or the record failing — counts as the owner being
away, so a short question is sent back once and never passed unrecorded
outside a continued turn (on `stop_hook_active` it passes unrecorded, never
blocked). The
guard opens the database with `db.OpenExistingRW` (never creates, never
migrates), reads under a 500 ms busy timeout, writes only the chat question,
after the model call and under a 1 s busy timeout, and never touches
`agent_state`, its time, `finished_at`, the turn order or the background
count. A recorded chat question is cleared by the guard's next Stop of that
conversation that records none, the owner's next prompt, a turn the agent
starts itself, a new run or conversation, or its escalation; `workbench
escalate-question` raises it to an ask only while it is still the stored one
(compare on `chat_question_at`) and the session still waits on that turn end
(`agent_state = 'waiting'`, stamped at most 30 s after it), never twice.
`integrate`/`resync` replace every `Stop` prompt entry carrying our marker for
N (v1–v3 or an edit) with the command entry; `integrate status` reports
`ask_guard` only for the command entry. The `PreToolUse` command hook
(`workbench ask-guard --workbench N --pre-tool-use`, matcher
`AskUserQuestion`, `timeout: 5`) prints the deny decision only when workbench
N exists and its stdin (read for at most 0.5 s) names `tool_name`
`AskUserQuestion`; when one of those checks fails — another tool, unreadable,
empty or never-closed input, a bad or unknown id, a deleted workbench, a
broken config, a missing or locked database, a panic — it prints nothing on
stdout or stderr and exits 0, so the tool runs. Once both checks pass it
always denies; the reason is the present one only when the presence read
succeeds and names this session, and the away reason otherwise (a failed
presence read never lets the tool run). It opens the database with
`db.OpenExisting` (`query_only`, 500 ms busy timeout), and its reads share a
1.4 s budget counted from the database open (`askGuardReadBudget`: the
workbench read under its busy timeout, then the presence reads; with the 0.5 s
stdin wait that stays under 2 s) — presence reads still running at its end
read as away, so it denies with the away reason — so it finishes in under 2 s.

**Implementation notes (2026-10-11; what the code does where it is more
precise than the wording above):** (1) The model child is an isolated CLI
child (`SetIsolatedChild`: its own process group, killed whole and waited for
on the budget, a SIGINT, a SIGTERM — Claude Code's hook timeout — or a SIGHUP
— its terminal gone; it never inherits `WATCHTOWER_TERMINAL_SESSION_ID`), the
message travels on stdin, and the classifier reads only the message's last 32
KiB (cut on a rune boundary behind a fixed `[earlier text cut]` line). A
signal at any point before the output writes nothing more and prints nothing.
(2) The `--stop` run calls no model at all, and prints nothing, when the
workbench certainly no longer exists (a deleted workbench's leftover hook,
read `query_only`; a database that cannot be read is not "gone"), or on a
`stop_hook_active` turn outside a Desktop terminal row of the payload's
conversation (nothing to record or clear). A bad id or a broken config also
prints nothing. (3) A read failure after the session matched blocks only the
record: the older question is still cleared (4.2 step 6). (4) "Present" for
the `PreToolUse` reason is resolved as the Stop guard does: the presence names
this session's `claude` row of workbench N running the payload's conversation,
**and** the folder has the core state hooks (without them the Stop guard could
not record a plain-text question, so the agent is pointed at `ask_owner`). Any
read failure or a panic after the workbench was found reads as away; the tool
stays denied. The hook's reads share a 1.4 s budget counted from the database
open (`askGuardReadBudget`): the workbench read (under the 500 ms busy
timeout), then the presence reads (the session row, its workbench, the state
hooks, the presence), raced against the budget's end; presence reads still
running then read as away and the hook denies with the away reason (the
database is closed once they end). (5) `workbench escalate-question` opens the
database with `db.Open` (it migrates, as every writer CLI), waits up to 5 s
for the write lock (then `busy`), takes the question only from workbench N's
`claude` row, and answers a flag it cannot parse with a `bad_args` envelope,
exit 0. (6) The classifier call is registered as `workbench.ask_guard` on the
light tier in `digest.TierForSource` (both providers; on codex the message
goes to OpenAI, business D1). Its text is embedded and **not** a prompt-store
entry — a documented exception to the DB-backed prompts rule, since this
contract pins the text.

**Codex (2026-10-12, board #399):** a `codex` session runs the same guard as
`workbench ask-guard --agent codex --stop` (Stop group 1, `timeout: 30`) and
`--pre-tool-use` (a `PreToolUse` group with matcher `request_user_input`,
`timeout: 5`), both passed as launch flags and resolving the row through
`WATCHTOWER_TERMINAL_SESSION_ID` (a codex row with a workbench; otherwise
nothing printed, exit 0). `--stop` classifies the codex Stop's
`last_assistant_message` with the same v5 text and decision table (an empty
message calls no model), honours `stop_hook_active` the same way, and prints
the same block JSON, which codex reads as Claude Code does. `--pre-tool-use`
denies `request_user_input` with the same present or away reason, within the
same read budget; presence names the codex row. The "folder has the core state
hooks" condition is true for a codex row by construction (its hooks arrive and
are trusted as one set). The never-traps rules above hold unchanged.

**OpenCode (2026-12-26, board #3542):** an `opencode` session's plugin runs the
same `--pre-tool-use` path before each tool; its `question` tool is read as
`request_user_input`, so the modes, presence rules, reasons and never-traps
rules of the Codex paragraph apply to it.

*2026-10-15 (board #266, spec `docs/superpowers/specs/2026-10-15-workbench-configurable-methodology-design.md` §7):*
the guard runs under the workbench's ask guard mode and finish check, resolved at run time by
`workbenchmethod.ResolveSession` (the owner's setting in `projects.ask_guard_mode`/`finish_check`,
migration `00123`, else `strict` and `on`; *amended 2026-10-17, board #558, owner decision ask #303 q4:*
the folder's `.watchtower/workflow.md` no longer sets either check — it is repo content any clone, pulled
branch or the agent's own worktree edit can change, so its `ask_guard`/`finish_check` keys are parsed but
ignored and only the owner's personal setting weakens a check; the file still sets the preset. So that
setups made before the change keep working, migration `00133` marks the workbenches that exist at the
upgrade `methodology_carry_pending = 1` (a fresh install and every later workbench: 0), and a one-time
carry-over (`workbenchmethod.CarryOverFileChecks`, run only by owner processes — the daemon at start, and
`workbench methodology` or `workbench brief` with no agent marker set, i.e. the Desktop's Agent Settings
or a plain Terminal; under an agent's markers it is skipped, `refuseUnderAgent`) copies each pending workbench folder's weaker
`ask_guard`/`finish_check` into the owner's personal setting where none is set and clears the mark, in one
statement (`db.CarryWorkflowChecks`: a value the owner set meanwhile is never overwritten), recording
`*_carried_at`; a file of a workbench that is not pending is never copied. Changing `--ask-guard` or
`--finish-check` (or `--clear`) through `workbench methodology` is refused under an agent, as AGENT-07's
owner-only commands are).
Any
failure to read them — no database, a schema without the columns, a lock, a present but malformed
terminal-session variable — resolves to `strict` and `on`, silently. `strict` with the finish check on
is the table above, unchanged (`decideStop`). `soft`:
the classifier runs; a request is never sent back — a chat request is recorded whatever the presence,
a full request is recorded with the message's whole text, never cut (`chat_question.level` `full`)
and raised as a Full ask with no options, the text as its question (q1) only — the summary is the
reason line alone — and the title from the text's start without inline Markdown marks; a failed record passes. Recording needs a Watchtower terminal session (a
Desktop terminal row of this workbench with the state hooks): outside one, soft passes a request and
records nothing. `off`: no request is checked
and nothing is recorded or cleared; the classifier runs only for the finish check. The finish phase
runs only with the finish check on. With `off` and the finish check off the hook returns after
decoding stdin, before any classifier call. `stop_hook_active` never blocks in any mode. PreToolUse
(`AskUserQuestion`, `request_user_input`): `strict` denies as above; `soft` denies only while the owner
is away (the away reason) and lets the tool run while the owner is present in this session; `off` lets
it run. The PreToolUse mode read runs inside the shared `askGuardReadBudget`, and a panic in it
recovers to the strict away denial; the Stop mode read is bounded per read by `askGuardBusyTimeout`.
The classifier text (v4 golden at the time; v5 since 2026-11-07) and the fixed reasons are unchanged. Accepted limits: under `soft` a
recorded question is raised only while the Desktop runs, and only in Watchtower terminal sessions.

**Why locked:** Owner decision (spec 2026-10-03, decision 3), the PROJ-07
precedent, and the three ask levels (asks #66, #145, #146): a guard that could
loop a turn or fail a turn would be worse than none; one that bounced a quick
question while the owner is watching wastes the owner's time; one that let a
question through to an empty room leaves it unseen — so a question passes as
text only where the owner is, and only once it is recorded for raising. A
broken Watchtower may cost at most one send-back of a plain-text question
(what every plain-text question got before v4), never a loop and never a
blocked tool: the owner approved this narrowing of "never block because
Watchtower is broken" with v4 (business D1, ask #148).

**Test guards** (names kept where they exist; none relaxed):
- `internal/devpack/workbench_ask_guard_test.go::TestProj13_AskGuardPromptPassesAContinuedTurnAndAFiledAsk` — now over the classifier golden (v4; since 2026-11-07 `askguard_classifier_v5.golden`, which keeps every clause below word for word). Each clause it checked over v3 maps to a v4 golden clause or a named Go guard, so no assertion is dropped:

  | v3 clause checked before | v4 home |
  |---|---|
  | `Return {"ok": true} unless a failure case below clearly applies.` | golden: outline 2 (default unless a case clearly applies) |
  | `Return {"ok": true} when stop_hook_active is true.` | Go row 1: `cmd/workbench_askguard_test.go::TestProj13_ContinuedTurnNeverBlocks` |
  | `These pass, except that failure case 1 takes priority over this list:` | golden: outline 7 (the request check takes priority) |
  | `- Unfinished work is never case 2: …` (with "a question … inside a progress report is still case 1") | golden: outline 8 (unfinished work, incl. a next step the agent takes) and outline 7 (request inside a progress report) |
  | `- A named ask is never a failure: … including step-by-step help …` | golden: outline 3 (`names_ask` incl. step-by-step help, `request_outside_ask`); Go: `TestProj13_StopGuardDecisionTable` rows E7, E7a, E7b |
  | `- A closing summary that says it called finish_session … never affects case 2.` | golden: outline 4; Go: decision table row E9b |
  | `and names no "ask #<number>".` | Go: decision table row 3 (covered) and rows E7/E7b |
  | `does not say it called finish_session (for example "session finished")` | golden: outline 8 |
  | `When unsure, return {"ok": true}.` | golden: outline 2 ("and when unsure") |
- `internal/devpack/workbench_ask_guard_test.go::TestProj13_OlderPromptsAreUpgradedToTheCurrent` (#478's guard, rewritten to the same strictness: v1, v2, v3 and an edited marker prompt of N each become the one command entry; another workbench's marker prompt stays; a second resync changes nothing; the owner's `Stop` hooks and keys byte-exact)
- `cmd/workbench_askguard_test.go::TestProj13_AskGuardFailurePrintsNothingAndExitsZero` (extended to `--stop`: every input failure, a model timeout, a model error, malformed model output, a panic)
- `cmd/workbench_askguard_test.go::TestProj13_AskGuardFinishesFastOnALockedDatabase` (both modes; `--stop` with a stub model: a locked DB reads as away; no wall-clock measurement, ask #1234: the stalled presence reads run on the `testing/synctest` virtual clock — the wait ends exactly at `askGuardReadBudget` and `askGuardInputWait + askGuardReadBudget` stays under 2 s, since 2026-11-12 —, and on the locked database each SQLite busy wait the hook made, read from `dblock.jsonl`, is `askGuardBusyTimeout`, at least one, and with `askGuardInputWait` they stay within 2 s, since 2026-11-19)
- `cmd/workbench_askguard_test.go::TestProj13_AskGuardWithNoDatabaseCreatesNothing`, `TestProj13_AskGuardNeverRunsAMigration` (both modes)
- `cmd/workbench_askguard_test.go::TestProj13_StopGuardDecisionTable` (each row of the table with a stub model and seeded presence)
- `cmd/workbench_askguard_test.go::TestProj13_ChatPassesOnlyWhenPresentAndRecorded` (present → pass and recorded; stale write, another session present, no env, nested session, no core state hooks, read error, write error → `R-away`)
- `cmd/workbench_askguard_test.go::TestProj13_ContinuedTurnNeverBlocks` (every model verdict with `stop_hook_active`: nothing printed; a chat request recorded present or away)
- `cmd/workbench_askguard_test.go::TestProj13_StopGuardNeverTouchesTheStateColumns`
- `cmd/workbench_askguard_test.go::TestProj13_ACancelledModelCallLeavesNoProcess` (SIGTERM mid-call: the stub's process group is gone before the hook exits)
- `cmd/workbench_escalate_test.go::TestProj13_EscalationIsCompareAndTake` (filed once; a cleared or replaced question, a state off `waiting` or stamped later than the tolerance → `gone`, nothing written; a second run → `gone`)
- Watchman (2026-11-21, board #2144) — `cmd/workbench_askguard_test.go`: `TestProj13_ChatPassesOnlyWhenPresentAndRecorded` gains the armed cases (a session handed directly, one under an armed target, owner present: sent back, nothing recorded); supporting: `TestAskGuard_ArmedViaTarget`, `TestAskGuard_SidecarSessionLineIsArmed`, `TestAskGuard_StaleSidecarLineNotArmed`, `TestAskGuard_ArmingUnreadableKeepsPresence`, the armed case of `TestAskGuard_DeniesAskUserQuestionInALiveWorkbench` (PreToolUse: away reason), and the Codex Stop case in `TestProj13_CodexAskGuardStopUsesLastAssistantMessage`
- Codex (2026-10-12, board #399) — in `cmd/workbench_codex_hooks_test.go`: `TestProj13_CodexAskGuardStopUsesLastAssistantMessage`, `TestProj13_CodexAskGuardEmptyMessageNoModelCall`, `TestProj13_CodexPreToolUseDeniesRequestUserInput`, `TestProj13_CodexPreToolUseForeignSessionIsAway`; supporting: `cmd/workbench_hook_row_test.go::TestCodexHook_WithoutItsRowWritesNothing` (each codex hook without its row: no output, exit 0); every existing PROJ-13 guard unchanged
- OpenCode (2026-12-26, #3542) — in `cmd/workbench_opencode_hooks_test.go`: `TestOpenCodeAskGuard` (every mode, owner here and away; missing row, unreadable database and input: the tool runs), `TestOpenCodeQuestionOfAnArmedSession`
- supporting (escalation): `cmd/workbench_escalate_test.go` (`TestEscalateFilesAQuickAskWithTheSameOptions`, `TestEscalationRaceFilesOneAsk`, `TestEscalateFourOptionsIsFull`, `TestEscalateZeroOptionsIsQuick`, `TestEscalateAtTheOpenCapKeepsTheQuestion`, `TestEscalateEnvelopeShape`); `internal/db/terminal_sessions_test.go::TestTakeChatQuestionIsCompareAndTake`
- supporting: `cmd/workbench_askguard_test.go::TestAskGuard_DeniesAskUserQuestionInALiveWorkbench` (now with both reasons), `TestAskToolDenialReasonsAreTheSpecsText`, `TestAskGuardReasonsAreTheSpecsText`, `TestDecideStopTable`, `TestStopWithoutAQuestionClearsTheOlderOne`, `TestAskGuardModelOutputNormalisation`, `TestAskGuardMessageTail`, `TestAskGuardModelChildIsIsolated`, `TestStopGuardReadFailureStillClearsTheOlderQuestion`, `TestStopGuardDeletedWorkbenchPassesSilently`, `TestStopGuardCancelledDuringTheDatabasePhaseWritesNothing`, `TestStopGuardContinuedTurnWithoutASessionCallsNoModel`, `TestStopGuardUnreadableSessionVariableReadsAsAway`, `TestTierForSourceAskGuardIsLight`; `internal/devpack/workbench_ask_guard_test.go::TestAskGuardClassifier_IsTheV5Golden` (was `…IsTheV4Golden`); `internal/digest/isolated_child_test.go` (`TestIsolateChildKillsTheGroupAndDropsEnv`, `TestIsolateChildCancelAfterTheWaitKillsNothing`); `internal/db/owner_presence_test.go::TestOwnerPresentInStaleWriteIsAbsent`; `cmd/integrate_workbench_test.go::TestIntegrateWorkbenchStatusJSON_AskGuardKeys` (a prompt-only folder → `ask_guard: false`)
- `cmd/workbench_askguard_modes_test.go::TestProj13_ModeTable` (2026-10-15: every mode × finish check against the table; strict + on is `decideStop`)
- `cmd/workbench_askguard_modes_test.go::TestProj13_SoftNeverSendsBackAndAlwaysRecords` (owner away: a chat and a full request pass and are recorded, the full one with its text and level `full`)
- `cmd/workbench_askguard_modes_test.go::TestProj13_OffWithFinishOffCallsNoModel` (set personally, also over a folder file saying strict and on: no model call, the older question kept; until 2026-10-17 its second case was "set in the folder file", which board #558 inverted into the guard below)
- `cmd/workbench_askguard_modes_test.go::TestProj13_FolderFileNeverWeakensTheGuard` (2026-10-17, board #558: `ask_guard: off` + `finish_check: off` in `workflow.md` with no personal setting → strict and on: the full request is sent back, `AskUserQuestion` is denied); supporting: `internal/workbenchmethod/resolve_test.go::TestCombine_FileNeverWeakensTheChecks`
- `cmd/workbench_askguard_modes_test.go::TestProj13_UnreadableModeIsStrict` (a schema without the columns: strict despite `ask_guard: off` in the file; no database: `strictModes`)
- `cmd/workbench_askguard_modes_test.go::TestProj13_UnreadableSessionVariableIsStrict` (a malformed terminal-session variable: strict + on in the Stop and PreToolUse hooks; since board #558 the weaker modes it must not reach are the owner's personal off, as the folder file no longer sets them)
- `cmd/workbench_askguard_modes_test.go::TestProj13_PreToolUseFollowsMode` (Claude Code and Codex; an unreadable mode denies)
- supporting: `TestProj13_CodexStopFollowsTheMode`, `cmd/workbench_askguard_modes_test.go::TestProj13_AgyStopFollowsTheMode`, `internal/workbenchmethod/resolve_test.go::TestResolve_UnreadableDatabaseIsStrict`, `cmd/workbench_escalate_test.go::TestEscalateZeroOptionsFromAFullRequestIsFull`

**Locked since:** 2026-10-03

## PROJ-14 — a session report shows only that session's work, and only the session itself says it finished

**Status:** Enforced (Go; owner approved 2026-10-03, spec `docs/superpowers/specs/2026-10-03-workbench-session-report-design.md` Part 8; amended 2026-10-12 for Codex sessions, owner approved with the Codex design spec in ask #189, board #399; amended 2026-10-24 for the finish gates, owner approved spec `docs/superpowers/specs/2026-10-24-finish-whole-ticket-design.md` in ask #550, board #947; amended 2026-11-06 for the merged progress share, owner approved in ask #525, board #986; amended 2026-11-07 for the finish gate reading the review place, owner approved in ask #576, board #1013; amended 2026-11-18 for the finish gate of a session handed to Watchman, owner approved in ask #1373)

**Observable:** A `terminal_session_targets` link row comes only from that
session's own workbench tools: `update_target`, `create_targets`,
`add_comment` (a reply links its root's target), `ask_owner` and
`finish_session` (its `target_id`) link after their own write succeeded, and
only for the session `tools.terminalSessionOf` resolves from
`WATCHTOWER_TERMINAL_SESSION_ID` — a row of the same workbench; no variable,
an unknown id or another workbench's id links nothing. Read tools never
link. A failed link is one stderr line plus `session_link_warning` in the
result and never fails or undoes the tool. `finished_at` is written only by
`finish_session` (refused with `finish_session needs a Watchtower terminal
session`, before any row or audit row, when no session of the workbench
resolves) and cleared only by a `working` state write (PROJ-11). The report
(`internal/sessionreport` `Build`/`Summaries`, `workbench session-report`)
reads the DB and the PR cache; its refresh writes only `workbench_pr_states`.
It never writes a target, a status or a comment, so PROJ-07's drift check
stays the only place that flags `merged_but_open`. Since 2026-10-12 (board
#399) the report's sessions include `codex` rows (`Summaries` filters on
`kind IN ('claude','codex')`, a codex row with a NULL id included; shell rows
never), and the link and finish rules hold for them unchanged: codex passes
`WATCHTOWER_TERMINAL_SESSION_ID` to the `watchtower-workbench` MCP server
only because the launch names it in `mcp_servers.watchtower-workbench.env_vars`.
A comment's `agent_label` comes from the resolved row's kind (`codex-cli` for a
codex row), else the server's `--agent` flag, else `claude-code`.

Since 2026-10-24 (board #947) `finish_session` finishes only the whole
ticket, with the workbench's finish check on (the default; a methodology read
failure counts as on). The ticket is the session's launch target
(`terminal_sessions.target_id`), else the call's `target_id`, else none. It
is refused — a `ValidationError` in `Scope`; refused at propose time it writes
no row or audit row (`Scope` runs again at apply, where a refusal caused by a
change in between lands as a `failed` audit row, as for any tool) —
while (1) the ticket has an open leaf (`todo`/`in_progress`/`in_review`;
`blocked`, `done` and `dismissed` leaves do not count), listed in the
refusal, or (2) the session's review place differs from its base — since
board #1013 the place a review round reads (`SnapshotReviewSession` through
`ResolveReviewSource`/`ReviewSource.Read`: the folder's snapshot, or the task
branch's committed tip against its base branch) — and the AI overview
cache (`review_overviews`) holds no overview for that exact tree, base and
intent hash, or that overview lacks a `done` coverage entry for any intent
item (a missing entry counts as not done). On a branch-tip place (2) also
refuses while the folder has changes against its HEAD (untracked files
included; `ReviewSnapshot.FolderDirty`), even with an empty tip — the
reviewer reads the tip and would never see them — with the refusal `the
folder on <head> has uncommitted changes the reviewer does not read (it
reads task branch <b> at its last commit) — commit them on <b> or move the
folder onto it, then try again`; `workbench review overview --session`
answers the same text as its error and makes no overview, and a git failure
reading the folder refuses. A folder outside git, or no git, an empty diff,
and the workbench folder of a session that worked in a worktree of its own
(launch folder or a recorded `terminal_session_worktrees` root elsewhere)
and has left it skip (2) — the last only for a folder snapshot, never on a
branch-tip place; any other git failure refuses. Since board #1013
`annotate_changes` checks and stamps its notes against the same place and
names the tip in its refusals. `handover_ask_id` passes both: an ask of this workbench
filed by this session (`owner_asks.session_id`), not withdrawn, about the
ticket or a target under it (any target when there is no ticket); a refusal
names what is wrong with it. The gates never call the model or write the
database (the snapshot writes git objects only); the overview is made by the
agent through `workbench review overview --session <id>`, which caches it
under the key the Desktop round on the same tree reads and opens no round.

Since 2026-11-06 (board #986, **owner-approved, ask #525**) the progress
(report, phases and row line) counts a merged share apart from `done`: a
not-done progress leaf whose branch git finds in its base — the branch of its
nearest ancestor that carries one, when that differs from the leaf's own; a
leaf with no branch or on that ancestor's branch (plan tasks on their
feature's branch) never counts as merged — this base rule is a controller
decision on board #986, not part of ask #525.
The verdict is the drift check's merge detection against that base
(`workbenchcheck.OpenRepositoryAgainst`: a commit-less fresh branch is not
merged), cached in `workbench_pr_states` under `into:<base>:<branch>`; a
branch git no longer finds keeps its cached verdict, and so does a cached
merged branch left only on origin with a tip the base contains (session
cleanup deleted the local branch; without its reflog git cannot tell a
fast-forward merge from a branch with no work). `session-report
--summary` refreshes these verdicts with git only, within 3 s, and never
runs gh; the refresh still writes only `workbench_pr_states` and never the
board. Done keeps its meaning (the board status); with nothing merged the
numbers read as before. Part of the same amendment's failure reporting
(board #985 review): a summary row whose merged share holds a verdict the
refresh could not check — a git call failed, the base did not resolve, the
budget ran out, the cache could not be read; not a verdict git only cannot
give, such as a base too far ahead for the squash check, and only for the
verdicts the row's own `merged` count reads — carries `merged_stale: true`
(additive key; false when absent) and the Desktop row caption says so
("N merged (unchecked)", "merged not checked"); a verdict read but not saved
still counts in that run's rows.

Since 2026-11-18 (Watchman phase 2, spec `docs/superpowers/specs/2026-11-16-watchman-design.md` §3, **owner approved in ask #1373**): in a session handed to Watchman (armed), a third gate follows the two above (`checkWatchmanGate`). It passes when the session's last sent review round is approved (by the owner or the twin) at the tree the session's changes stand at, or when the twin parked the review of what followed that round; otherwise it queues the twin's `review_code` item (keyed by the session before any sent round, then by the last sent round) and refuses with `Watchman is reviewing this session's changes; keep working on what is left and call finish_session again after its review round arrives; commits made while Watchman reviews restart its review`. A review that ended without an Approve at the current tree and without a park refuses with `Watchman's review of this session's changes ended without an approval (<outcome>); the owner will look at it in the morning journal. finish_session stays blocked until a review round of these changes is approved — continue with other work` (the twin never leaves its own review in that state; it is reached when the owner's handling ends a review otherwise). A failed read of the session's last sent round or of the twin's item refuses as retryable; an arming read that fails passes as unarmed (spec §7), and so do no diff, a folder the session left, a snapshot that cannot be read, a queue that does not happen and an unarmed session — the finish stays as without Watchman. A handover ask becomes the twin's handover item before the gate runs, held (`db.PromoteWatchmanHandover`, one transaction; `db.WatchmanHandoverHeld`, which the twin's lease skips), and is released only by a passing finish's own write (`db.FinishTerminalSessionSettling`, one transaction, which also closes the session's other held handovers `superseded`): a refused or failed finish leaves the handover waiting, never decided as an ordinary question nor continued while the session is still at work; an ask the twin already answered as a question gets a handover beside it, decided without answering the ask again. In an armed session a review ask is refused as a handover ask (`handover_ask_id: ask #N is a review; file a question or check ask that says what is left and why`). After three twin rounds asking for changes since its last Approve the review is parked for the owner and the gate passes (D45). The gates still never call the model; the third one writes only the twin's item.

**Why locked:** Owner decision (spec 2026-10-03, decision 4). A report that
listed another session's work, or a session marked finished by anything but
its own agent, would make the owner trust a summary that is not this
session's; a report that wrote the board would move statuses behind the
owner's and the agent's backs.

**Test guards:**
- `internal/tools/workbench_finish_test.go::TestProj14_OnlyOwnSessionWritesLink` (no variable, an unknown id, garbage, a negative id and another workbench's session: no link from any write tool)
- `internal/tools/workbench_finish_test.go::TestProj14_FinishNeedsATerminalSession` (another workbench's session is never marked; no audit row, no link)
- `internal/sessionreport/report_test.go::TestProj14_ReportNeverWritesTheBoard`
- `internal/sessionreport/refresh_test.go::TestSessionReport_ReportsAWorktreeBranch` (a placed session's `wt/` branch, board #229)
- Codex (2026-10-12, board #399): `internal/sessionreport/summary_test.go::TestSessionReport_IncludesCodexSessions`; supporting: `internal/tools/workbench_docs_test.go::TestAgentLabel_CodexRowIsCodexCLI`, `internal/harness/codex/workbench_hooks_test.go::TestCodexMCPOverrides_IncludeApproveAndAgentFlag` (the `env_vars` entry); every existing PROJ-14 guard unchanged
- supporting: `internal/tools/workbench_finish_test.go` (`TestSessionLinks_EachWriteToolLinksItsTargets`, `TestSessionLinks_ReadToolsLinkNothing`, `TestSessionLinks_AFailedLinkKeepsTheWriteAndWarns`)
- Merged share (2026-11-06, board #986, ask #525): `internal/sessionreport/merged_test.go::TestProj14_MergedLeafCountsAsMerged`, `::TestProj14_SharedBranchNeverCountsMerged`, `::TestProj14_MergedSurvivesBranchCleanup`, `::TestProj14_MergedSurvivesCleanupOfAPushedBranch`, `::TestProj14_MergeRefreshWritesOnlyThePRCache`; supporting: `internal/workbenchcheck/base_test.go::TestOpenRepositoryAgainst_*`, `cmd/workbench_session_report_test.go::TestWorkbenchSessionReport_SummaryRefreshesTheMergedShare`, `::TestWorkbenchSessionReport_SummaryRefreshNoteGoesToStderr` (`merged_stale`), `internal/sessionreport/summary_refresh_test.go::TestRefreshedSummaries_MergedStale`, `WatchtowerDesktop/Tests/Core/SessionReportPresentationTests.swift::testMergedStaleCaption`; `TestWorkbenchSessionReport_SummaryNeverRunsGH` unchanged
- Finish gates (2026-10-24, board #947): `internal/tools/workbench_finish_gate_test.go::TestProj14_FinishRefusesOpenLeaves`, `::TestProj14_FinishTicketFromTargetIDWhenNotLaunched`, `::TestProj14_HandoverAskPassesBothGates`, `::TestProj14_HandoverAskRefusals`, `::TestProj14_FinishCheckOffSkipsGates`, `::TestProj14_FinishRefusesWithoutOverview`, `::TestProj14_ANoteAfterTheOverviewAsksForItAgain`, `::TestProj14_FinishRefusesUncoveredItems`, `::TestProj14_AllItemsDonePasses`, `::TestProj14_LeftItsWorktreeSkipsTheOverview`, `::TestProj14_GitFailureRefuses`, `::TestProj14_OpenLeavesRefusalListsAtMostTwenty`, `::TestProj14_EmptyDiffSkipsTheOverview`; supporting: `internal/reviewdiff/snapshot_test.go::TestSameTree`, `cmd/workbench_review_overview_test.go::TestReviewOverview_SessionForm*`
- Review place (2026-11-07, board #1013, ask #576): `internal/tools/workbench_finish_gate_test.go::TestProj14_BranchTipWithADirtyFolderRefuses`, `::TestProj14_BranchTipWithACleanFolder`; supporting: `internal/tools/workbench_review_agent_test.go` (`TestSnapshotReviewSession_BranchTipSession`, `TestAnnotateChanges_BranchTipSessionUsesTheTipTree`), `internal/reviewdiff/snapshot_test.go::TestUncommitted`, `cmd/workbench_review_branch_test.go` (`TestReviewOverview_SessionFormReadsTheBranchTip`, `TestReviewOverview_SessionFormOnAStackedBranch`); every existing `TestProj14_*` unchanged
- Multi-folder workbench (2026-11-18, board #2003, ask #1545) — `internal/sessionreport/report_test.go` (`TestProj14_ParentReportExcludesSubSessionWork`, `TestProj14_OtherFoldersTargetsAreNotLookedUpHere`); `internal/tools/workbench_finish_gate_test.go` (`TestProj14_SubSessionGatedOnlyOnItsOwnTarget`, `TestProj14_SubSessionWithoutTargetSkipsGate1`)

- Watchman (2026-11-18, ask #1373): `internal/tools/workbench_finish_watchman_test.go::TestProj14_FinishArmedQueuesReviewAndRefuses`, `::TestProj14_FinishArmedQueuesReviewBesideStall`, `::TestProj14_FinishArmedPassesOnApprovedRoundAtHead`, `::TestProj14_FinishArmedPassesWhenReviewParked`, `::TestProj14_FinishUnarmedUnchanged`, `::TestProj14_FinishArmedDoneNotParkedRefuses`, `::TestProj14_FinishArmedReadFailureRefuses`; supporting: `TestFinishSession_ArmedHandoverMarksItem`, `TestFinishSession_RefusedFinishHoldsTheHandover`, `TestFinishSession_ReviewAskIsNoHandover`, `internal/watchmanact/twin_test.go::TestTwin_HandoverHeldUntilTheFinishPasses`, `TestFinishSession_ArmedHandoverQueuedAfterFailedInsert`, `TestFinishSession_ArmedHandoverOfAnsweredAskQueuesNothing`; `internal/watchmanact/twin_review_test.go::TestTwin_ReviewCodeThirdRoundParks`; every existing `TestProj14_*` unchanged
**Locked since:** 2026-10-03

*2026-11-18 amendment (multi-folder workbench, spec `docs/superpowers/specs/2026-11-18-multi-folder-workbench-design.md` §6.6, §6.9, §8; **owner approved in ask #1545**):* a parent's report does not include its sub-sessions' work (their merged share and summary are their own; the board progress of the parent's ticket still counts the ticket's leaves). A sub-session with its own target is gated (gate 1) on that target's subtree only, never its parent's; one started without a target skips gate 1 — its summary goes to the parent, whose gate covers the ticket. Gate 2 (the review overview) still runs in the sub-session's own folder. The report, review and finish gate read the session's folder as the main repository.

## PROJ-15 — an archived workbench target is hidden, never lost

**Status:** Enforced (Go and Desktop; owner approved 2026-10-04, ask #33, spec `docs/superpowers/specs/2026-10-04-workbench-board-archive-design.md` §3; amended 2026-10-07 (board #415), approved by the owner in ask #106, spec `docs/superpowers/specs/2026-10-07-workbench-archive-now-design.md` §3; amended 2026-10-24 (board #942), approved by the owner in ask #540: the brief no longer shows archived drift)

**Observable:** A workbench target is archived iff it and every descendant
on the same board are `done` or `dismissed`, every close time among them
parses, and either its workbench's `projects.archive_after_days` (migration
`00103`, default 14, `CHECK` 0..365, 0 = never) is above 0 and the newest
close time among them (a target's latest `target_status_history.changed_at`,
else its `updated_at`) is more than `archive_after_days` days old, or the
workbench's `projects.archived_through` (migration `00105`, set by the
Desktop's "Archive Closed Targets Now", cleared by "Undo Archive Now") is
set and that newest close time is not after it. The rule lives only in the SQLite view
`workbench_target_archive`, read by Go (`GetWorkbenchBoard`,
`IsWorkbenchTargetArchived`, `GetTargets` in a workbench session) and the
Desktop (`WorkbenchQueries.board`) alike. Archiving writes nothing — no
target, status, `updated_at` or history row, on any read. Every archived
target is still found by id (`get_target`, which answers `archived: true`)
and by search (the Desktop board search always matches archived targets;
`include_archived` on `workbench_board` and `list_targets`, `workbench board
--archived`). Reopening restores it: any open status write (the Desktop, or
`update_target`), an open sub-target created under an archived group, or
open work re-parented under one (PROJ-09) takes it out of the archive on the
next read, with the status change recorded like any other (PROJ-06). A
target closed or reopened after `archived_through` is judged by the age rule
alone until the next Archive Now. A group
is archived only whole: a target with an open descendant, or whose subtree
closed last less than `archive_after_days` days ago, is never archived, and an
archived target's whole subtree is archived. The drift check never skips an
archived target: `workbench check` and the Desktop banner read the full
board, so a `done_but_unmerged` finding on an archived target is reported
exactly as on a visible one. The brief's drift section checks open targets
only (PROJ-07, since 2026-10-24), so it shows no finding on a closed target,
archived or not.

**Why locked:** Owner request (board target #301, ask #33). A long board
must get short without losing anything: work that vanished, could not be
looked up again, came back only through a special action, broke a group
apart or hid a branch that never merged would make the board lie in the
other direction.

**Test guards:**
- `internal/db/proj15_board_archive_test.go` — `TestProj15_ClosedLeafArchivedAfterNDays`, `TestProj15_OpenStatusesAreNeverArchived`, `TestProj15_UmbrellaArchivedOnlyWhole`, `TestProj15_GroupWaitsForItsLastClose`, `TestProj15_HandSetDoneParentWithOpenChildIsNotArchived`, `TestProj15_ReopenRestores`, `TestProj15_ReparentOpenWorkUnderArchivedGroupRestoresIt`, `TestProj15_OpenSubTargetUnderArchivedGroupRestoresIt`, `TestProj15_ArchiveWritesNothing`, `TestProj15_PerWorkbenchSettingAndNever`, `TestProj15_ArchiveDaysOutOfRangeAreRefused`, `TestProj15_CloseTimeFallsBackToUpdatedAt`, `TestProj15_UnparseableCloseTimeKeepsTheChain`, `TestProj15_ReopenAndRecloseStartsThePeriodOver`, `TestProj15_LargeBoardReadIsFast`
- `internal/db/proj15_archive_now_test.go` — `TestProj15_ArchiveNowArchivesEveryClosedSubtree`, `TestProj15_ArchiveNowGroupsGoWhole`, `TestProj15_ArchiveNowCloseAfterTheStampStays`, `TestProj15_ArchiveNowLaterCloseInAGroupKeepsTheGroup`, `TestProj15_ArchiveNowReopenRestores`, `TestProj15_ArchiveNowSameSecondIsArchived`, `TestProj15_ArchiveNowUnderNever`, `TestProj15_ArchiveNowUnparseableCloseTimeKeepsTheChain`, `TestProj15_ArchivedThroughMustParse`, `TestProj15_UndoArchiveNowRestoresOnlyWhatTheAgeRuleWouldNot`, `TestProj15_ArchiveNowWritesNothingPerTarget`, `TestProj15_ArchiveNowIsPerWorkbench`, `TestProj15_LargeBoardReadIsFastWithAStamp`
- `cmd/workbench_archive_test.go::TestProj15_DriftStillSeesArchivedUnmergedWork` (age rule and stamp-only cases; since 2026-10-24, ask #540, it asserts the brief leaves the archived finding out)
- `internal/tools/workbench_board_archive_test.go` — `TestGetTarget_FindsAnArchivedTargetAndSaysSo`, `TestUpdateTarget_ReopeningRestoresAnArchivedTarget`, `TestCreateTargets_UnderAnArchivedParentBringsItBack`, `TestListTargets_ArchivedOnlyWithIncludeArchived`, `TestListTargets_IncludeArchivedWithoutStatusListsArchivedTargets`, `TestWorkbenchBoard_ArchivedSubtreesOnlyOnRequest`
- `WatchtowerDesktop/Tests/Core/WorkbenchQueriesTests.swift::testBoardMarksArchivedTargetsFromTheViewAndKeepsThemInTheTree`, `WatchtowerDesktop/Tests/Core/WorkbenchBoardOutlineTests.swift::testSearchAlwaysMatchesArchivedTargets`, `WatchtowerDesktop/Tests/Core/WorkbenchBoardKanbanTests.swift::testSearchShowsArchivedLeaves`, `WatchtowerDesktop/Tests/WorkbenchBoardViewModelTests.swift::testArchivedTargetsShowOnlyWithTheToggleAndReopeningRestoresOne`
- supporting: `internal/db/proj15_board_archive_test.go` (`TestWithoutArchived_CountsArchivedChildren`, `TestWithoutArchived_EmptyAndAllArchived`, `TestGetTargets_WorkbenchLeavesArchivedOut`, `TestMigration00103_DefaultsToFourteen`), `internal/db/proj15_archive_now_test.go` (`TestMigration00105_ArchivedThroughStartsNull`, `TestArchiveNowWriters_UnknownWorkbench`), `internal/tools/workbench_board_archive_test.go` (`TestBuildBoardView_*`, `TestWorkbenchInfo_CountsTheWholeBoardAndTheArchived`, `TestWorkbenchBoard_LongMostlyClosedBoardStaysSmall`, `TestWorkbenchBoard_ArchiveNowLeavesTheBoardSmall`), `cmd/workbench_archive_test.go` (`TestRenderProjectBrief_ArchivedLeaveTheCountsAndAreCounted`, `TestWorkbenchBoardCmd_ArchivedOnlyWithTheFlag`, `TestWorkbenchBoardCmd_AllArchivedRootsAreCounted`, `TestWorkbenchShowCmd_PrintsTheArchiveSetting`, `TestWorkbenchShowCmd_PrintsArchivedThrough`), `internal/sessionreport/report_test.go::TestBuild_KeepsArchivedTargetsTheSessionClosed`, `WatchtowerDesktop/Tests/Core/WorkbenchBoardKanbanTests.swift` (`testArchivedCardCountIsTheArchivedLeavesUnderTheFilter`), `WatchtowerDesktop/Tests/WorkbenchBoardViewModelTests.swift` (`testTheArchiveCountFollowsTheMode`), Archive Now: `WatchtowerDesktop/Tests/Core/WorkbenchQueriesTests.swift` (`testArchiveClosedTargetsNowStampsTheWorkbenchAndUndoForgetsIt`, `testArchiveNowWritersThrowForAnUnknownWorkbench`), `WatchtowerDesktop/Tests/WorkbenchBoardViewModelTests.swift::testTheArchiveNowStampIsInTheFingerprint`, `WatchtowerDesktop/Tests/WorkbenchesViewModelTests.swift::testArchiveNowAndUndoWriteTheStampReloadAndReportAFailure`, `WatchtowerDesktop/Tests/WorkbenchHeaderControlsTests.swift::testArchiveNowAndUndoArchiveNow`

**Locked since:** 2026-10-04

## PROJ-16 — a line from the owner's phone reaches a session whose agent takes input from the phone (`phoneInput`; idle, or working for an agent whose row `takesLineWhileWorking`) only from a device the owner allowed on the Mac, and only through PROJ-12's delivery; any other agent is refused `not_supported`; nothing typed from the phone ever answers a permission prompt

**Status:** Enforced (Desktop; owner approved 2026-10-07 as decision OD-1 — a new contract rather than an amendment of PROJ-12 — with OD-2, the one-time Allow on the Mac; spec `docs/superpowers/specs/2026-10-07-mobile-poc-design.md` §6.6, §10, §11, plan `docs/superpowers/plans/2026-10-08-mobile-poc-b-workbench-remote.md` Task 18; amended 2026-10-17 for the phone's permission answers, PROJ-21, owner approved in ask #263 / #265; amended 2026-10-25 for send while busy, owner approved in ask #614; amended 2026-11-05 for the session capabilities, owner approved in ask #514 / #519; amended 2026-12-09 for images from the phone, owner approved in ask #2288)

**Observable:** A `session_input` or `session_finish_request` action from
the phone is typed into a workbench session only when (0) the device is
linked by a QR scan (spec §2.3: its `device_id` is in the hub's `devices`
table and, in `shared` scope, the record's creator is that phone's iCloud
user — anything else fails `device_not_linked` in the relay before any
handler runs; *2026-10-13 note (mobile E2E, owner approved, ask #96):* a
record that does not open under a linked phone's key — an unknown or a
removed key — is dropped with no answer, because the Mac cannot seal a
reply to a key it does not know (D9); a record that opens under a linked
phone's key but names another `device_id` still fails
`device_not_linked`; the guarantee is unchanged); (1) the device's `typing_allowed` is set in the hub's
`devices` table, which the owner granted with Allow in Settings → Mobile on
the Mac or with its switch on the pairing sheet, saved by Link (added
2026-12-24, approved in ask #3011) (the phone's own "Type into sessions" toggle only asks: the Mac
stores `typing_requested`, shows the request on the phone's row and posts
"Allow "<name>" to type into Claude Code sessions?" while the app is in the
background; the toggle turned off revokes the grant) — otherwise
`device_not_allowed`; (2) the session is a live board `claude` session and
its resolved state for the current run is Stopped, Finished, Waiting for
you, Ready to check (a resting form of Finished / Waiting for you since
#534, ask #195), Error, or a marked run with no turn yet, or — for a Claude
session, which queues a line typed mid-turn and reads it at its next step —
Working or Agents working (the applied echo then carries `while_busy: true`);
never Running or Needs approval, and never right after the
app submitted a line into it until a hook reported after that submit (at
most `submitSettle`, 30 s: the agent's Working lands asynchronously); (3) the prompt held no draft
before the paste (`TerminalCenter.promptHoldsText`: the owner's half-typed
text by the draft model of PROJ-12 — one erased with Backspace is none, an inexact one is —, a line left without its Return, or a line in its pause; a line held over it is tried again as soon as the draft changes, `SessionLineDelivery.draftChanged`). Conditions
(1)–(3) are checked again right before every paste, after the delivery's
fresh state read (`SessionLineDelivery`'s per-line gate). It is then
delivered by the shared `SessionLineDelivery` under every PROJ-12 rule, as
one sanitised line (`SessionInputText`, the same rule on the phone: a CRLF
and every other line break or control character one space, format
characters such as an emoji's zero-width joiner kept, trimmed, 1–4000
characters, else `invalid_params`; the finish request is the
fixed line "Please wrap up: update the board, then call finish_session with
a short summary."). Otherwise it is held — echoed `held` with its reason
(`agent_busy`, `needs_approval`, `prompt_has_text`, `state_unknown`),
retried on each successful state read (never on a timer, and never by
the reads its own tries make), echoed again
when the reason changes — and expires 24 h after the phone created it
(`expired`, nothing typed). A held line is kept in the hub's sidecar
(`held_session_lines`): a hub start queues it again, one marked as being
typed when the hub stopped is echoed `outcome_unknown` and never typed
again, and one whose session stopped, started a new run or was deleted
fails `session_not_running`. A held line's retry types only after
claiming its sidecar row (a line cancelled or finished meanwhile is
dropped, never typed) and only while its hub runs (a stopped hub's lines
wait for the next start). Revoke (or Remove) on the Mac, or the phone's
toggle going from on to off, fails the device's held lines
`device_not_allowed` at once; `session_input_cancel` from the phone that
sent the line drops it and echoes it `cancelled` (another phone's cancel is
`device_not_allowed`), and is a no-op once the line went. Outcomes: `submitted` → `applied`; typed and not submitted (PROJ-12
withheld the Return) → `applied` with `delivery: typed`, and the phone says
"Typed into the session — press Return on the Mac"; copied → `failed` /
`cannot_type`. A `session_start` brief edited on the phone is used only from
a device with `typing_allowed`; a device without it cannot start a session
at all (#565: a start needs the owner's start grant and `typing_allowed`,
else `device_not_allowed`).
No phone action writes to a session's terminal while its state is
`needsApproval`, and the phone shows "Needs approval on the Mac" with no
send.
A session's permission prompt is answered from the phone only through
PROJ-21 (an explicit Allow once or Deny that the `PermissionRequest` hook
returns as JSON, typing nothing), and an Esc reaches a session only through
spec `docs/superpowers/specs/2026-10-17-phone-permission-answers-design.md`
§6's rules (`session_interrupt`, recorded in PROJ-21) — never at Needs
approval.

**Amended 2026-10-17 (board #517, owner approved, ask #263 / #265; spec
`docs/superpowers/specs/2026-10-17-phone-permission-answers-design.md` §7):**
the heading's last clause reads "nothing *typed* from the phone ever answers
a permission prompt" (it read "nothing from the phone"), and the Observable
points to PROJ-21 for the one structured answer channel and for the
interrupt. Every condition for typed lines and every guard is unchanged;
`TestProj16_NeedsApprovalNeverGetsAPhoneLine` keeps its meaning (no typed
line at Needs approval).

**Amended 2026-10-17 (board #565, owner approved, ask #305 q3):** a
`session_start` needs the owner's start grant on the Mac
(`start_sessions_granted`, Settings → Mobile, or with its switch on the
pairing sheet, saved by Link — added 2026-12-24, approved in ask #3011) and `typing_allowed`; the
phone's own "Start sessions" toggle is only its opt-out. A device not
allowed to type therefore cannot start a session at all, so its edited
brief never reaches one: `testProj16_AnEditedBriefFromAnUnallowedDeviceIsIgnored`
now gives such a device the start grant and checks the start is refused
`device_not_allowed` with nothing launched (it was: started with the Mac's
own prompt). The brief rule itself is unchanged
(the Swift `SessionStartHandlerTests.testABriefFromADeviceThatMayNotTypeIsIgnoredForTheBasePrompt`; since go hub plan 3 Task 24 `TestProj16_AnEditedBriefFromAnUnallowedDeviceIsIgnored` in `internal/hub/actions/handlers/session_input_test.go`).

**Amended 2026-10-25 (mobile workbench remote, owner approved, ask #614; spec
`docs/superpowers/specs/2026-10-25-mobile-workbench-remote-design.md`):**
condition (2) lets a line through while a Claude agent works (Working, Agents
working), as the Desktop Workchat already allows (`SessionControl.workchatLineCheck`;
the hub's `verdict` uses it). Only Claude sessions reach the phone handler
(`isBoardSession` refuses any other kind `not_found`); Codex, a shell and a kind
not known yet keep `lineCheck`'s busy hold. The applied echo is
`{delivery: submitted, while_busy: true}` when the agent worked at the paste
(the key is absent otherwise, so older echoes keep their bytes). Everything
else is unchanged: Needs approval still holds every line (`needs_approval`),
a line just submitted still holds until a hook reports, a draft in the prompt
still holds, and the grant, expiry and cancel rules stand. The guard
`testProj16_AWorkingSessionHoldsTheLineUntilItStops` is replaced by
`testProj16_AWorkingClaudeSessionTakesTheLineButNeverAPrompt` (working takes
the line; a Needs approval state then holds the next one) and
`testProj16_AWorkingCodexSessionStillHoldsTheLine` (a Codex session gets no
line); `SessionControlTests.testPhoneLineCheckStillHoldsWhileWorking` is kept.

**Amended 2026-11-05 (LLM transport independence, plan Task G7, S4/S5; owner
approved the contract change in ask #514, the plan in ask #519):** condition
(2) reads "a live board agent session whose capability row has `phoneInput`"
(Go `sessionagent.Caps` since plan Task A5, Swift `AgentSessionCaps`, both
pinned to `internal/sessionagent/agent_capabilities.json`) instead of "a live board `claude` session", and
"working" counts only for an agent whose row `takesLineWhileWorking`
(`midturnInput` and `elicitation`: every dialog it can open mid-turn raises
a hook state). G7's spike on codex 0.159.2 showed Codex takes a line pasted
mid-turn at its next step (`cmd/testdata/codex_hooks/SPIKES.md` (a)), but an
MCP elicitation form it opens mid-turn fires no hook (spike (c)), so a line
pasted with its Return could answer that form: Codex has `phoneInput` but
not `takesLineWhileWorking`, and its phone and Workchat lines wait for idle
(`WorkchatModel.holdsUntilIdle = !takesLineWhileWorking`; the composer says
"Codex takes your message when this turn ends."). Sending to a working
Codex session is an owner decision for when codex reports elicitations. A
board session of an agent without `phoneInput` is refused `not_supported`
with "<Agent> sessions can't take messages from the phone yet. Type it on
your tower." — never "This session no longer exists on your tower", which stays the
deleted session's `not_found`. The Kit gains `ActionReason.notSupported`; an
older phone decodes the reason to nil and shows the message (the failed row
renders the hub's `errorMessage`). The phone app keeps the composer hidden
for a Codex session ("Write to Codex sessions on the Mac.") until the hub
publishes the capability on the session record (plan Task A5), because an
older Mac still refuses Codex lines. Release order (ask #232 practice): the
phone build with `notSupported` ships first or with the Mac. Guards:
`testProj16_AWorkingCodexSessionStillHoldsTheLine` (Swift and Go; it pinned
the old `not_found` refusal) is replaced by
`testProj16_AWorkingCodexSessionHoldsTheLineUntilIdle` /
`TestProj16_AWorkingCodexSessionHoldsTheLineUntilIdle` (held `agent_busy`,
nothing typed while it works; the Go twin also types it once idle, without
`while_busy`) and `testCodexRefusedAsNotSupported` /
`TestProj16_CodexSessionRefusedAsNotSupported` (an agent row without
`phoneInput`: reason and message, nothing typed);
`TestProj16_DeletedSessionStillNotFound` pins `not_found`. Every other
condition and guard is unchanged.

**Amended 2026-12-09 (ask #2288):** a `session_input` may name up to four
images the same phone uploaded (`upload_ids`). The hub types them as file
paths after the text, on the same line, and the 1–4000 limit counts that
composed line: the sanitized text plus the paths (the text alone may then be
empty). The device grant is checked before any upload is resolved, so a
device without it learns nothing about an upload. A held image line is kept
composed and delivered, expired, cancelled and revoked as any other held
line, after a hub restart too. Every grant and hold rule is unchanged. Guard:
`TestProj16_ImagesFromAnUnallowedDeviceTypeNothing`; no existing guard
changed.

**Amended 2026-12-25 (Copilot, owner approved in ask #3052, board #3035):** an agent whose row
has no `midturn_input` (not confirmed to take a line in the middle of a turn;
Copilot today) gets a phone line only once a turn of the current run has
ended. In condition (2) "a marked run with no turn yet" does not count for
it: the mark can come with the first prompt, so a turn is starting. The line
is held `agent_busy`, and the first prompt of a session started without one
is typed on the Mac. When a turn or a dialog starts while the line is being
pasted, the Return is withheld: the text stays in the prompt, is never pasted
again, and the phone says to press Return on the tower. The app's chat field
follows the same rule. Claude and Codex are unchanged.

**Why locked:** Any device signed into the owner's Apple ID can write relay
records. Without a Mac-side grant, that device could drive a Claude Code
session that holds workbench write tools. A line typed at a permission prompt
could be read as an answer to that dialog; a Claude agent that works queues a
line for its next step, so working alone no longer holds it (2026-10-25).

**Test guards:**
- Go hub twins (`internal/hub/actions/handlers/session_input_test.go`): `TestProj16_AWorkingCodexSessionHoldsTheLineUntilIdle`, `TestProj16_CodexSessionRefusedAsNotSupported`, `TestProj16_DeletedSessionStillNotFound`; the capability rows `internal/sessionagent/adapter_test.go::TestSessionAgent_DerivedGates` and `WatchtowerDesktop/Tests/Core/AgentSessionCapsTests.swift` (`testRowsMatchGo`, `testDerivedGates`); Kit `ActionReasonTests` (`testNotSupportedDecodes`, `testUnknownReasonDecodesToNilAndKeepsMessage`); phone `SessionInputSenderTests::testFailedRowShowsHubMessageForUnknownReason`
- The PROJ-12 guards run unchanged against `SessionLineDelivery` (see PROJ-12).
- The Go hub (phase 1, **asks #807 and #812**; the only hub since go hub plan 3 Task 24), same meaning as the deleted Swift guards — `internal/hub/actions/handlers/session_input_test.go::TestProj16_AnUnallowedDeviceTypesNothing`, `internal/hub/actions/handlers/session_input_test.go::TestProj16_AWorkingClaudeSessionTakesTheLineButNeverAPrompt`, `internal/hub/actions/handlers/session_input_test.go::TestProj16_AWorkingCodexSessionHoldsTheLineUntilIdle`, `internal/hub/actions/handlers/session_input_test.go::TestProj16_NeedsApprovalNeverGetsAPhoneLine`, `internal/hub/actions/handlers/session_input_test.go::TestProj16_AHeldLineExpiresAfter24h`, `internal/hub/actions/handlers/session_input_test.go::TestProj16_AnEditedBriefFromAnUnallowedDeviceIsIgnored`, `internal/hub/actions/handlers/session_input_test.go::TestProj16_RevokeFailsHeldLines`, `internal/hub/actions/handlers/session_input_test.go::TestProj16_AnUnlinkedDeviceTypesNothing`, `internal/hub/actions/handlers/session_input_test.go::TestProj16_AnIdleSessionEchoHasNoWhileBusy`, `internal/hub/actions/handlers/session_input_test.go::TestProj16_ImagesFromAnUnallowedDeviceTypeNothing`, and `internal/sessionstart/port_test.go::TestProj16_ADraftHoldsTheLineAndNothingIsPasted` (the hub's real session port over a live `session-host`: an owner draft holds the line and nothing is pasted). The live and same-run checks read the host's non-attaching `List` (PROJ-20 protocol v2) and the line goes through PROJ-12's `Deliver` with `hold_if_prompt_text`.
- supporting: Kit `SessionInputTextTests`; `internal/hub/actions/handlers/session_input_test.go`, `internal/hub/link/twins_test.go` (the Swift hub's supporting tests went with it in go hub plan 3 Task 24; their Go twins are in that PR's mapping table); phone `WatchtowerMobile/Tests/SessionInputWiringTests.swift` (`testTheToggleOffHidesTheBarAndFinish`, `testAHeldEchoShowsItsReason`, `testNeedsApprovalShowsTheNoticeAndNoSendButton`)
- Multi-folder workbench (2026-11-18, board #2003, ask #1545; ruling F16) — the shared gate's own guards `internal/sessionline/gate_test.go` (`TestGate_ClaudeTakesTheLineWhileWorking`, `TestGate_CodexOnlyWhenIdle`, `TestGate_PermissionPromptHolds`, `TestGate_JustSubmittedHoldsUntilAHook`); the host's dialog hold `internal/sessionhost/deliver_dialog_test.go::TestDeliverHoldsAtAPermissionDialogBeforeAnyByte`; every `TestProj16_*` above unchanged, no rename
- Agents without `midturn_input` (2026-12-25, ask #3052) — `internal/sessionline/gate_test.go` (`TestGate_CopilotOnlyAfterATurnEnded`, `TestMayReturn_OnlyAnIdleRowWithoutMidturnInput`); `internal/hub/actions/handlers/session_input_copilot_test.go` (`TestCopilotStartedWithoutAPromptHoldsThePhoneLine`, `TestCopilotATurnOrADialogDuringThePasteGetsNoReturn`, `TestCopilotADeliveryCutShortIsNeverTypedAgain`); the app: `WatchtowerDesktop/Tests/MidturnInputLineTests.swift` (`testACopilotLineGoesOnlyOnceATurnEnded`, `testATurnOrADialogDuringThePasteWithholdsTheReturn`: not sent, never pasted again); the phone's words: `WatchtowerMobile/Tests/SessionInputWiringTests.swift` (`testATypedDeliverySaysToPressReturnOnTheMac`)

**Locked since:** 2026-10-12

*2026-11-18 note (multi-folder workbench, spec `docs/superpowers/specs/2026-11-18-multi-folder-workbench-design.md` §6.6, §8; **owner approved in ask #1545**): unchanged in behaviour.* The line gate moved out of `internal/hub/actions/handlers` into `internal/sessionline`, which the hub and the daemon's agent-message deliverer (PROJ-23) both call; the phone's own parts (sealed action records, device, echo) stay in the hub. Strengthening: under `hold_if_prompt_text` the host's `Deliver` now holds with `held_dialog` when a permission dialog is up at paste time, writing nothing, so a line can never answer a dialog that opened after the caller's state read. v1: the gate's just-submitted memory is per process (the hub's and the daemon's are separate).

*2026-12-12 note (Watchman mode, board #2732, fix round 3): extended, nothing weakened.* A correction the owner stores on the phone for a Watchman decision is a phone line under this contract when the Mac's courier types it (`WatchmanJournalViewModel.deliverUnsent`): it goes only into a session live on this Mac, only while the sending device holds the typing grant — read again right before each line, so a grant revoked between two lines stops the second —, through PROJ-12's delivery with `holdIfPromptText` (a v1-only host now holds it over text in the prompt too, `TerminalCenter.deliver`), never onto the clipboard and never into a new session; a line held in one run is never typed into another run of the same session (it is Not sent, as a held line here fails `session_not_running`). Condition (2) applies to it as to every phone line (fix round 4): its delivery's gate is `SessionControl.phoneLineGate` — `workchatLineCheck` for an agent whose row `takesLineWhileWorking`, else `lineCheck` — so a busy agent, or one the app just submitted a line to, holds it and nothing is typed (the courier tries it again on its next sweep). Guards: `SessionControlTests` (`testTheCourierHoldsItsLineForABusyAgent`, `testTheCourierHoldsItsLineJustAfterASubmit`), `WatchmanCorrectTests` (`testAGrantRevokedBetweenTwoLinesStopsTheSecond`, `testAHeldLineIsNotTypedIntoANewRun`, `testWithoutTheTypingGrantItIsNotTyped`, `testNoLiveSessionIsNotSentAndStartsNothing`), `SessionLineDeliveryTests` (`testAV1HostHoldsALineOverTheOwnersDraft`, `testNoPasteWithoutTheClipboardOnBothHosts`). *Fix round (#2811), extended, nothing weakened:* the grant is read once more inside the delivery, after its last await (the session's state read) and right before the paste (`deliverLine`'s `freshCheck`), so a grant revoked during that read types nothing (`phone may not type`, or `grants unread` when it cannot be read); and a correction whose reason is already stored is not the courier's after a relaunch (only the owner's Retry sends it). Added guards: `SessionControlTests.testTheCourierLineIsNotTypedWhenTheGrantIsRevokedDuringTheStateRead`, `WatchmanCorrectTests` (`testAGrantRevokedDuringTheDeliveryTypesNothing`, `testUnreadGrantsDuringTheDeliveryTypeNothing`, `testAStoredProblemIsNotSentAgainAfterARelaunch`). *2026-12-27 note (board #3033), extended, nothing weakened:* a courier line whose end nobody saw (a cut-off paste, or a held Return whose run ended with its host lost), or whose Return the host still holds, is stored as unconfirmed, shown on the Mac and the phone as one that may have been sent, with no Retry, after a relaunch too; it is still never stamped sent and never sent again. The hold's end settles it (PROJ-12). Guards: `SessionControlTests` (`testTheCourierHearsHowItsHeldReturnEnded`, `testACutOffCorrectionLineIsUnknown`), `WatchmanCorrectTests` (`testAHeldReturnIsStoredAsUnconfirmedUntilItsEnd`, `testACourierLineWhoseHeldReturnEnded`, `testAnUnconfirmedCorrectionAfterARelaunchHasNoRetry`).

**Amended 2026-12-22 (native session delivery, target #3436, spec `docs/superpowers/specs/2026-12-21-native-session-delivery-design.md`, Contracts; **owner approved in ask #2876**):** a phone line never uses the native channel. The phone's typed line, its wrap-up line and a held line retried by the lane all paste and never set `allow_native`, under the same gates as above (a draft still holds them). Guard, added beside the existing ones: `internal/hub/actions/handlers/native_test.go::TestPhoneLinesNeverGoNative`. `TestProj16_ADraftHoldsTheLineAndNothingIsPasted` (`internal/sessionstart`) and the `session_input_test.go` guards are unchanged.

## PROJ-17 — a deleted session can be undone until it is gone, and then leaves nothing

**Status:** Enforced (Desktop; owner approved 2026-10-12, ask #195, board #480, spec `docs/superpowers/specs/2026-10-12-sessions-panel-design.md` §8.2 — written there as "PROJ-16", renumbered because PROJ-16 was claimed first; the session cleanup of board #535 is PROJ-18)

**Observable:** Deleting a session in the Desktop (✕, ⌘⌫ or Delete…, all
through `WorkbenchesViewModel.delete`) stops its process and hides its row
from the panel, the session switchers, Go to…, ⌘1…⌘9, the target lookup of
Work on It and the phone's start (`open_existing`), the sessions' statuses, and — not at once — the phone's session list
(`TerminalSessionSlice.hiddenIDs`: the row drops out on the hub's next 30 s
full tick, since main's #724 removed the fast nudge for this kind, and after
Undo it comes back on the next tick too); an ask's
"go to session" says "That session no longer exists." — and writes nothing.
Its row is deleted (`TerminalSessionQueries.delete`; its
`terminal_session_targets` by cascade, its asks' `session_id` set NULL) only
when the Undo window (`PendingSessionDeletes.window`, 5 s from the last
delete of the batch, re-armed before the row's process is closed) ends and
no row of the batch is still closing, or when the app quits
(`commitPendingDeletesForQuit`: the same write, waited for together with a
commit already in flight, in the quit's async phase, alongside its other steps and
awaited before the reply — never blocking the main thread —, bounded at 8 s in all, with a
"Finishing session deletes…" panel when it takes over 0.5 s; on every quit,
sessions kept or stopped; amended 2026-10-17, board #588, owner approved in
ask #310 — formerly a 2 s main-thread wait in `willTerminate`); a workbench deleted
meanwhile cascades it and the batch forgets it. Until then **Undo** (`undoPendingDeletes`) brings back every
session of the batch with its row, links and asks byte-identical, not
running (a click or Restart resumes it). A failed delete brings the row back
with an error, never keeps it hidden. A live session that is working, at a
permission prompt, running without a reported state, with agents working,
waiting on an ask or ready to check is deleted only after a confirmation
(`SessionDeletePolicy.isQuick`); a standalone terminal always asks.

*2026-11-10 amendment (board #1716, every delete cleans up; owner approved the spec in ask #1213 and the guard replacements in ask #1210, spec `docs/superpowers/specs/2026-11-10-auto-cleanup-on-session-delete-design.md` §1, §4, §5):* a delete still writes nothing inside the Undo window, and Undo is unchanged. When the window ends, a workbench row is not deleted at once: the Desktop (the column's only writer) sets `terminal_sessions.delete_requested_at` (migration 00192) in one write and hands the row to its workbench's background cleanup (`WorkbenchesViewModel+AutoCleanup.swift`, PROJ-18). The row is deleted (`TerminalSessionQueries.delete`, the cascades above) only after a clean outcome or **Delete Anyway**; a not fully cleaned row stays, marked **Not fully cleaned**, in the finished group only. At quit, the pending rows get `delete_requested_at` instead of being deleted (same write budget and bound as before), and a background cleanup still running gets SIGTERM to its process group, SIGKILL after 5 s (`QuitCoordinator`); at the next launch, after the session host's reattach, every row with `delete_requested_at` and no live terminal is queued again, once per launch. A standalone terminal has nothing to clean up and is still deleted when the window ends. A row with `delete_requested_at` is deleted as far as the owner is concerned: every list, switcher, notice, badge, keep-awake count, the activity ordering, the target lookup, automation adoption and the phone leave it out — Swift reads of `terminal_sessions` filter `delete_requested_at IS NULL` unless they are a by-id lookup or a write on the guard's allowlist, as Go's do (`TestProj17_DeletingRowsLeaveEveryList`). The one way back is **Resume** on a Not fully cleaned row, which clears `delete_requested_at` in its own write first and is refused while that row's cleanup is queued or runs.

*2026-12-12 amendment (board #2826, phone session close; **owner approved in ask #2372**, spec `docs/superpowers/specs/2026-12-12-phone-session-close-design.md` §5, §8):* the hub becomes a second writer of `terminal_sessions.delete_requested_at`: the iPhone's `session_close` action (`internal/hub/actions/handlers/session_close.go`) marks a row with `db.MarkTerminalDeleteRequested` (`WHERE delete_requested_at IS NULL`, the stamp is RFC 3339 with nanoseconds, so it is unique per close), and takes the mark back (`ClearTerminalDeleteRequested`) or deletes the row (`DeleteMarkedTerminalSession`) only `WHERE delete_requested_at = <its own stamp>`. The three helpers need no entry on the allowlist of `TestProj17_DeletingRowsLeaveEveryList`: the guard counts reads only, and it takes an `UPDATE`/`INSERT`/`DELETE` target out of the text before it looks for one (`terminalSessionsWriteRe` in `internal/db/deleting_rows_guard_test.go`, with its `update`/`delete` cases), so their pure `UPDATE`s and `DELETE` are no reads. The hub's own read of the row (`closeTarget`) filters with `db.NotDeletingSQL`; its re-read of the mark after a DELETE that wrote nothing or a failed cleanup goes through `DB.TerminalDeleteRequestedAt`, already on the allowlist ("one row by id"). A phone close has a confirmation dialog instead of the Undo window. A marked row is left out of every fresh list read on both devices, as before; a Desktop list already loaded keeps showing it until its next reload or the hub's `session_closed` event. A close that keeps work clears its mark, so the row is an ordinary finished session again; this differs from a Desktop delete, which keeps such a row marked in **Not fully cleaned** (owner decision D3). Whoever marks first wins a race with a Desktop delete. The Desktop's `markDeleteRequested` returns the number of rows it changed, and a row it did not mark is dropped from its queue ("Being closed from your iPhone"). The hub's `session_closed` event (`ControlAnswer{Event: "session_closed", WorkbenchID, SessionID}`) makes the Desktop drop a deleted row from memory (`dropClosedElsewhere`); Resume refuses a row whose mark is none of this Desktop's own cleanup's (`ownsDeletingRow`; a row still in the Desktop's Undo window has no mark of its own, so a mark on it is the hub's) (`TargetStartError.closingElsewhere`, "This session is being closed from your iPhone."; a row whose delete write is in flight gets `.cleaningUp`), and after its own checks it reads the row again (`closedElsewhere`, "This session was closed."). Start fresh re-reads the mark in its write and refuses a marked row the same way. The hub's close stops a live agent only when the phone's confirmation said so (`stop: true`), and a close whose row the Desktop's recovery deleted first answers `closed`. When the hub control connection returns after a drop, the Desktop queues its marked rows again, as it does at launch. Guards: `internal/hub/actions/handlers/session_close_test.go` (`TestSessionClose_DesktopMarkedFirst`, `TestSessionClose_SecondCloseRefused`, `TestSessionClose_MarkedRowNotFound`, `TestSessionClose_MarkReplacedIsKept`, `TestSessionClose_ClosedNotifiesTheDesktop`, `TestSessionClose_LiveWithoutStopIsRefused`, `TestSessionClose_RowDeletedElsewhereIsClosed`, `TestSessionClose_MarkClearedIsReopened`), `WatchtowerDesktop/Tests/WorkbenchesViewModelAutoCleanupTests.swift` (`testSessionClosedEventDropsTheRow`, `testResumeRefusesARowClosingFromThePhone`, `testResumeOfAGoneRowSaysClosedElsewhere`, `testCommitSkipsARowMarkedElsewhere`, `testHubReconnectRequeuesMarkedRows`, `testResumeInTheUndoWindowLeavesThePhoneMark`, `testStartFreshRefusesARowThePhoneMarked`).

*2026-12-15 amendment (agent bus #2965, final review):* a strengthening. The Desktop's commit of a delete batch (the window's end, and the quit) writes the rows' `delete_requested_at` first, then stops every host run of each marked row — a run the Desktop did not start, such as an agent-bus wake that landed inside the Undo window, included — and only then queues the row's cleanup. Once marked, the wake rule and the wake's touch (`NotDeletingSQL`) refuse any new wake, and a wake whose touch came before the mark reads the row again once its run is up and stops that run — its own launch only, within a bounded wait; a stop whose exit is not confirmed fails the wake (cool-down) instead of deferring it (`sessionstart`, after the host's launch), so after that stop nothing automatic runs beside the cleanup. The commit's stop runs in its own task: a window action meanwhile (the next delete, Undo, the quit) does not cancel it. A run counts as stopped only once it is confirmed gone; a row whose runs cannot be stopped (host unreachable, a run that outlives its kill) stays marked and hidden, and its cleanup waits — the launch's pass after the reattach, or a hub reconnect's pass that asks the host first and leaves a row it still runs. The agent-bus deliverer also holds a wake of a session it saw stop within `delivery.WakeStopGrace` (30 s); that only saves launching an agent the commit would then stop, and guarantees nothing (a later delete restarts the window, a slow close delays the commit). Accepted limit: a wake that lands inside the window of a delete that is then undone leaves the session back in its list, running (Undo writes nothing either way).

**Why locked:** Owner decision (#480, variants 5 + 1 + 2): one-gesture delete
is safe only because Undo is complete; an Undo that lost the report or the
asks would be worse than the dialog it replaces.

**Test guards:**
- `WatchtowerDesktop/Tests/WorkbenchesViewModelPendingDeleteTests.swift` — `testProj17_DeleteHidesAtOnceAndWritesNothingUntilTheWindowEnds`, `testProj17_UndoBringsBackTheRowWithItsLinksAndAsks`, `testProj17_CommitAfterTheWindowDeletesWithCascades`, `testProj17_QuitCommitsPendingDeletes` (2026-11-10: the quit marks the workbench row, deletes the standalone one)
- `WatchtowerDesktop/Tests/WorkbenchSessionDeleteTests.swift::testProj17_EveryDeleteCleansUpAfterTheWindow` (2026-11-10, replaces `testQuickDeleteNeverCleansUp`, ask #1210)
- `WatchtowerDesktop/Tests/Core/SwiftDeletingRowsGuardTests.swift::testProj17_SwiftDeletingRowsLeaveEveryList` (2026-11-10; the Swift twin of `internal/db/deleting_rows_guard_test.go::TestProj17_DeletingRowsLeaveEveryList`)
- `WatchtowerDesktop/Tests/Core/SessionDeletePolicyTests.swift::testProj17_QuickDeleteTable`
- `internal/sessionmsg/delivery/wake_gate_test.go` — `TestWakeStopGraceOutlastsTheUndoWindow`, `TestWake_StopGraceHoldsARecentStop` (2026-12-15, agent bus)
- `WatchtowerDesktop/Tests/TerminalCenterReattachTests.swift` — `testProj17_TheCommitStopsARunItDidNotStartBeforeTheCleanup`, `testProj17_TheQuitCommitStopsARunItDidNotStartAfterTheMark`, `testProj17_ACommitWhoseStopFailsQueuesNoCleanup` (2026-12-15, agent bus: mark, then stop, then clean up; round 3: `testProj17_ASecondDeleteDuringTheCommitsStopDoesNotCancelIt`, `testProj17_AnUndoDuringTheCommitsStopDoesNotCancelIt`, `testProj17_ARunThatOutlivesItsKillIsAFailedStop`, `testProj17_TheReconnectRequeueLeavesARowTheHostStillRuns`)
- `internal/sessionstart/resume_test.go::TestWake_ADeleteMarkBetweenTheTouchAndTheLaunchStopsTheRun` (2026-12-15, agent bus: a wake touched before the mark stops its own run after the launch); round 4: `TestWake_AnUnconfirmedRollbackStopIsAFailedWake`, `internal/sessionstart/start_test.go` — `TestStopWakeRunStopsOnlyTheWakesOwnRun`, `TestStopWakeRunIsBoundedOnAHostThatNeverAnswers`
- supporting: `WatchtowerDesktop/Tests/WorkbenchesViewModelPendingDeleteTests.swift` (`testBatchUndoRestoresEverySessionOfTheBatch`, `testFailedCommitBringsTheRowBackWithAnError`, `testPendingRowIsInNoListGoToOrTargetLookup`, `testUndoStateSurvivesLeavingTheWorkbench`, `testAWorkbenchGoneElsewhereDropsItsPendingSessions`, `testADeleteDuringAnotherClosesGraceWaitsForThatClose`, `testUndoWhileTheCloseIsPendingCommitsNothing`, `testAskOfAPendingSessionSaysTheSessionIsGone`, `testQuitWaitsForTheWindowsCommitInFlight`, `testQuitIsBoundedWhenTheWriteHangs`, `testQuitBoundOutlastsTheBusyBudget`, `testQuitCommitsAWriteSlowerThanTheOldWait`, `testQuitWaitsForTheTimersCommitAndItsOwnBatch`, `testTheQuitStepCommitsTheBatch`, `testQuitWriteFailureKeepsTheRow`, `testHiddenIDsChangesAreReportedOnDeleteAndUndo`), `WatchtowerDesktop/Tests/WorkbenchesViewModelAutoCleanupTests.swift` (2026-11-10: `testQuitInsideWindowMarksInsteadOfDeleting`, `testQuitStopsRunningApplyAndKeepsMark`, `testRequeueAtLaunchRunsOncePerRow`, `testRequeueSkipsRowWithLiveTerminal`, `testResumeClearsDeleteRequested`, `testResumeDisabledWhileCleaning`, `testDeleteAnywayDeletesRow`, `testDeletingRowsHiddenFromLists`, `testDeletingRowGivesNoAgentStateNotice`), `WatchtowerDesktop/Tests/AutomationSessionCenterTests.swift::testDeletingRowNotAdoptedByAutomation`, `WatchtowerDesktop/Tests/Core/AutomationWorkbenchQueriesTests.swift` (`testDisownClearsDeletingRowsToo`, `testWaitingSessionStepsSkipDeletingRow`), `internal/hub/slices/sources/terminal_session_test.go::TestHiddenSessionIsNotPublished` (Go twin of the deleted Swift `TerminalSessionSliceTests.testASessionInTheUndoBatchIsNotPublished`), `WatchtowerDesktop/Tests/WorkbenchesViewModelDeleteTests.swift::testWorkbenchDeleteDropsItsPendingSessions`, `internal/sessionstart/open_existing_test.go::TestOpenExistingNeverPicksAPendingDelete` (Go twin of the deleted Swift `SessionStartHandlerTests.testOpenExistingNeverPicksAPendingDelete`), `WatchtowerDesktop/Tests/Core/PendingSessionDeletesTests.swift`

**Note (2026-10-14, board #535, PROJ-18 — for the owner's sight; amended
2026-11-10, board #1716):** a row a session cleanup runs on is busy. While a
**Clean Up…** screen's apply in its scope or a placed session's cleanup runs
(`WorkbenchesViewModel.cleaningUpSessions`), `WorkbenchesViewModel.delete` —
and so the ✕ and ⌘⌫ — is a silent no-op on it (the panel's quick delete
reads it as busy and does nothing) and **Start fresh** is refused; such an
apply does not stop a resume (a live session's terminal stays reachable).
While a deleted row's background cleanup is queued or runs
(`closedForCleanup`), the same delete and quick-delete refusals apply, and a
resume of that row (`reopen`, through `resume`/`open`) is refused with
`TargetStartError.cleaningUp`, so its worktree is not re-entered while it is
removed. The row is out of every list, so Work on It and the phone's
`open_existing` never find it: they start or pick another session of the
target (no cleanup message reaches the phone), and ⌘N on it says "That
session no longer exists.". On a Not fully cleaned row, Resume, **Clean Up
Again** and **Delete Anyway** exclude each other: each marks the row before
its first await (`autoCleanupBusy`, or the queue), and the others refuse it
until it ends; Delete Anyway also refuses a row a Clean Up screen apply or a
background cleanup runs on. **Stop and Clean Up** (2026-12-22, #2999) is one
of these actions: the row is busy from the press to the end of the listing,
free while the sheet is open, and queued after Confirm. **Delete and Clean Up** and the dialog's cleanup
choice are gone: every delete cleans up (amendment above). Guards:
`WatchtowerDesktop/Tests/WorkbenchSessionDeleteTests.swift`
(`testBusyRowRefusesDeleteAndResume`, `testWorkOnDuringTheCleanupDoesNotResume`,
`testSheetApplyMarksTheRowBusy`),
`WatchtowerDesktop/Tests/WorkbenchesViewModelAutoCleanupTests.swift`
(`testResumeDisabledWhileCleaning`, `testResumeRefusesCleanUpAgainAndDeleteAnywayMeanwhile`,
`testDeleteAnywayRefusesResumeAndCleanUpAgainMeanwhile`, `testDeleteAnywayRefusesARowACleanupRunsOn`),
`WatchtowerDesktop/Tests/WorkbenchesViewModelStopAndCleanUpTests.swift`
(`testListingRefusesResumeCleanUpAgainAndDeleteAnyway`,
`testResumeWinsOverAnOpenSheet`);
the PROJ-17 guards above.

**Locked since:** 2026-10-12

## PROJ-18 — session cleanup never removes unsaved, unpushed, in-use or someone else's work

**Status:** Enforced (Go and Desktop; owner approved 2026-10-12, ask #193, board #535, spec `docs/superpowers/specs/2026-10-12-session-cleanup-design.md` §13; the spec's open questions were answered in ask #193: **Delete and Clean Up** is the default button, and the one-time sweep hint ships; amended 2026-10-14 (placed sessions, board #229, asks #122/#124) and 2026-10-26 (the Clean Up screen, board #1107, ask #633))

**Observable:** `watchtower workbench cleanup` (`internal/sessioncleanup`) removes only linked worktrees of the workbench
repository and local branches, and only after every catch passes, checked again immediately before the removal:
a worktree with uncommitted or untracked changes, a git-ignored file that is not a build cache or Watchtower's
integration (2026-11-18, ask #1573), a HEAD not in the default branch nor on a remote, a locked
worktree, an operation in progress, a live process in it that is not an orphan of the session, a session working
in it, or another worktree or repository nested inside it is kept and reported with its reason; a branch whose tip is in neither the default branch nor a remote ref,
the default branch, or a branch checked out anywhere is kept. Outside the owner's sweep it removes only what the
session observed and what was created after the session started. It never removes the main worktree, a workbench
folder, anything under `~/.claude`, a path that is not a linked worktree, or a remote ref; never fetches; never
uses `--force` or an unconditional ref delete; signals only orphan processes (ppid 1, the current user, inside the
session's worktrees, not Watchtower's or Claude Code's) and only with SIGTERM. A plan writes nothing; an apply acts
only on items eligible at that moment and, when items are named, only on those.

*2026-10-14 amendment (board #229, owner approved in asks #122/#124, spec `docs/superpowers/specs/2026-10-14-session-worktrees-design.md` §9):* a session row Watchtower placed in a worktree it created (`terminal_sessions.worktree_branch` set) owns, by record, the linked worktree that is the longest listed root containing its `folder_path`, and its `worktree_branch`, when each was born no later than the row (placement creates them first; `created_at` + 1 s) — although both were born before the row. A later-born item of the same name (a reused `wt/<slug>` of a later session), one whose birth is unknown, or a row whose `folder_path` is not absolute owns nothing by record. Nothing else is owned by record, and every safety catch (W1, W3–W9, B1, B2, B4) still applies. Placement code (`workbench worktree create|ensure|forget`) never removes a worktree or deletes a branch and runs no `--force`, `reset`, `clean`, `checkout` or `stash`.

*2026-10-26 amendment (board #1107, owner approved ask #633, spec `docs/superpowers/specs/2026-10-26-worktree-cleanup-screen-design.md` §8):* On the Clean Up screen a worktree row is the worktree, its branch when that branch item is `remove`, and its bundles' LaunchServices entries and, in a session's scope, its orphan processes (2026-10-26, ask #633); the apply sends exactly the ticked rows' keys so expanded, of known kinds only. Nothing is ticked by itself in either scope. The screen replaces both cleanup sheets (the session row's **Clean Up…** opens it on that session's scope, the ⋯ menu and the hint on the whole workbench); it is in-memory page state, never saved. One cleanup apply per workbench runs at a time: while one runs (the screen's, of either scope, or a placed session's), the screen's Refresh and Clean Up… wait, and a placed session's natural-exit cleanup does not run while the screen shows that session (2026-11-10: a deleted session's background cleanup holds the same slot, and the screen's apply waits for it instead of being refused).

*2026-11-10 amendment (board #1716, every delete cleans up; owner approved the spec in ask #1213 and the guard replacements in ask #1210, spec `docs/superpowers/specs/2026-11-10-auto-cleanup-on-session-delete-design.md` §1–§5):*
- **Every Desktop delete applies the session cleanup.** When the Undo window ends (PROJ-17), the deleted row is queued for a background `workbench cleanup --session N --workbench W --live-session … --apply --json --stream` with no `--item`: Go re-plans and removes what is removable at that moment, under every catch above. Its own closed terminal is never passed as live. Per workbench the background cleanups run one at a time in request order, and they share the one-apply-per-workbench slot: the Clean Up screen's apply and a placed session's cleanup wait for the slot and are not refused; different workbenches run in parallel. A run is stopped after 10 minutes (SIGTERM to its process group, SIGKILL after 5 s), and the slot is freed once it was reaped. The outcome is one WatchtowerCore function (`SessionAutoCleanupOutcome`): no "could not" item → the row is deleted and a quiet notice shows; kept for the owner's work (`uncommitted_changes`, `unpushed_commits`, `operation_in_progress`, `locked`, `contains_worktree`, and `default_branch_unknown`, ask #1240) or not the session's does not keep the row; an item with an error (a `done` one included, such as a branch deleted whose config section stayed), kept for any other reason, an unknown reason, or a run that failed as a whole (exit ≠ 0, no JSON, the time limit) keeps the row, marked **Not fully cleaned** until **Clean Up Again**, **Delete Anyway** (the files stay; a sweep still lists them) or **Resume**. A session with `delete_requested_at` whose terminal is not live is never "a session in it" (W6), the planned row or any other (ask #1389); a live terminal still keeps the worktree, and a row not being deleted keeps W6 in every plan, the planned one included (the Clean Up screen's, a headless `--session N`) (`TestProj18_SessionInTheWorktreeKeepsIt`). The Delete dialog offers no cleanup choice and plans nothing. The "Delete and Clean Up applies exactly the shown keys" rule is gone with that button; the Clean Up screen still applies exactly the ticked rows' keys.
- **What the session observed** also counts what its agents made, read from the files Claude Code and git write themselves (ask #1244: no parsing of the agents' commands; owner re-approved in ask #1317): the subagent records, the Claude scratchpad and the owned worktrees' HEAD logs. A uuid counts only when it is one of the row's agent session ids and no other row's, ever (`agent_session_tombstones`); a Codex row has no Claude session files (`claude_session_files` cap; the `wake` cap, Claude yes and Codex no, lets a direct message resume a stopped session) and reads only the HEAD logs. (a) A linked worktree of the planned repository whose root is a subagent record's `worktreePath` (`<projects dir>/<slug>/<uuid>/subagents/agent-<id>.meta.json`, `spawnedWithWorktree`), born after the row acquired the uuid, and that record's `worktreeBranch`. A record that exists but cannot be read fails the plan; an `agent-<id>` worktree born while the row lived that no record names, or a missing projects directory or an unreadable project folder, adopts nothing and gives the plan the note `subagent_records_unreadable`, which the Desktop's notice shows. (b) A linked worktree under the session's own Claude scratchpad (`<TMPDIR>/claude-<uid>/<slug>/<uuid>/`) born after the row acquired the uuid, with its branch. (c) A branch created in one of the session's own linked worktrees — owned by the cwd ledger, placement or (a)/(b), never by a target's or declared name — in the same step that switched to it (its ref log's `branch: Created from` entry has the new sha of an entry of that worktree's HEAD log within one second, and that entry switched to this very branch — a `checkout: moving from <a> to <branch>`, or the log's first entry when the worktree started on it (read from the first checkout's <a> or the current branch; after a rebase before that checkout, only when no other existing branch was born with that entry — a birth by `git update-ref` or `git fetch` (an all-zero old sha) counts, and a ref log whose first line does not parse counts as one; never after another entry naming a branch ref there, such as a rename; a branch whose ref log records a rename is not followed to its new name and is kept, and a branch whose name any branch's ref log records as renamed away since the second before its birth — a rename while HEAD was elsewhere included — is kept too, `created_unknown` when a branch's ref log cannot be read); since #2625 an entry with the same sha and second that switched elsewhere, reset or added the worktree on another branch is no evidence, so the owner's branch born in that second and checked out later stays `not_this_session`). Accepted known limit (#2625, ask #2137): a worktree added on a pre-existing owner branch born in the same second at the same sha, then an explicit `git rebase <upstream> <owner-branch>` run by the session, reads exactly like the common `worktree add -b X; git rebase main`, so that owner branch can be taken as the session's; a branch only checked out there — the cwd ledger's own rows of such a worktree included, and of one with no HEAD log or no longer listed — or named by another worktree's HEAD log after its birth is `not_this_session` (a prunable worktree's log is read from its admin dir; an apply that removes the worktree first still deletes the branch on the plan's evidence for that worktree only; its ref log, every other worktree's HEAD log and every other check are read fresh, and a fresh `not_this_session` or `created_unknown` wins), and another worktree's HEAD log that is missing, unreadable or unparsable, or an unreadable ref log, leaves them `created_unknown`. Only what the session observed and what was created after the session started is removed: the birth rules and every catch apply to these as to a `cwd` row.
- **Caps:** the ledger keeps at most 64 `cwd` rows per session, as before; it holds `cwd` sightings only.

*2026-11-18 amendment (#1878, **owner approved in ask #1573**; review rulings on PR #1003):* `git worktree remove` deletes ignored files with the worktree, and an agent's unsaved notes often live there (a plan's `.superpowers/sdd` ledger was lost with its worktree on 2026-11-16). So git-ignored files now count as unsaved work. Catch W10 (`catchIgnoredWork`, `internal/sessioncleanup/ignored.go`, after W9 so a nested worktree keeps `contains_worktree`) lists `git status --porcelain -z --ignored=matching --untracked-files=all --ignore-submodules=all` and keeps the worktree as `ignored_files` ("unsaved ignored files", the first such path in `detail`) unless a removal loses nothing of every ignored path. Nothing goes by its name alone. A path loses nothing when it is:
- inside a **real cache folder** (a directory, not a file or symlink of that name): one of W9's `regenerableCaches` (`.build`, `node_modules`, `DerivedData`, `Pods`, `.swiftpm`) at any depth, or `build/` directly at the worktree's root or the workbench folder's root (a deeper `build` folder is not a cache);
- a **regular** `.DS_Store`;
- one of the **workbench install's own files**, at the worktree's root or at the workbench folder's subfolder (where `worktree create` installs it), judged as the install judges them, whichever pack version or watchtower binary wrote them: a skill folder of an exact workbench skill name (`watchtower-workbench`, `watchtower-flow`, `watchtower-browser`, the pre-rename `watchtower-project`) under `.claude/skills` or `.agents/skills` holding only `SKILL.md` and its sidecar, the copy un-edited by DEV-04's decision (`devpack.WorkbenchSkillCopyUnedited`: unchanged, or the digest the `.watchtower-shipped` sidecar recorded); a `.claude/settings.local.json` holding only our hook entries for this workbench, judged exactly (stricter than the install's own loose "ours" test, which stays as it is for installs): `type: command`, a command that is one shell token naming a watchtower binary (any path, quoted as the install quotes it) followed by our suffix (or its pre-rename spelling) with nothing before or after, the install's `timeout` (a JSON number) and `async` (a JSON `true`), in a group whose `matcher` is the install's (none, or the spec's); no other hook field, and no prompt hook (the old ask guard prompt keeps the worktree) — and a `permissions` object of `allow`/`deny` string lists — the cleanup allow rule and Claude Code's own "don't ask again" rules (owner ruling) — (`devpack.SettingsOnlyOurs`); any other key, hook, field or permission setting, or JSON that does not parse, counts as work, as do the `.codex/` files, any other skill and an edited or extra file in a skill folder;
- a regular file that `.worktreeinclude` copies and that is byte-identical to its source: the source is the checkout worktree creation copies from — the top level of the checkout the workbench folder is in, possibly a linked one, located by the same probe (`workbenchgit.IncludeSource`, run through the cleanup's own git runner and per-call timeout, within W10's budget: a failed probe lets no file pass as a copy; the budget is checked after the probe whatever it answered, and an overrun is `check_failed`; the integration's subfolder still comes from the worktree list — the longest listed root holding the workbench folder, confirmed by `git rev-parse --show-toplevel` in the folder through the cleanup's runner, so a stale locked entry is never taken; unconfirmed, no subfolder is added and its files count as work) — and the list is read there with workbenchgit's own matcher (`IncludeListArgs`/`IncludedPaths`). A changed copy, an ignored file the list does not name, or a file equal to another checkout's but not the source's counts; when the source cannot be told, every such file counts.

Accepted (review R3): the exact hook check fails closed on drift — a hook whose timeout or async a newer install changed keeps the worktree until a resync rewrites it.

Symlinks and special files always count. An ignored folder git lists as one entry is walked without following symlinks. The judgement runs under W9's budget (`nestedScanBudget`): checked before each listing entry, before each 64 KiB compared, and every `nestedClockEvery` walked entries. It applies to a session's own plan and apply (re-checked before the removal like every catch) and to the sweep. Fail closed: git failing on either listing, a file or folder that cannot be read, or the budget running out keeps the worktree as `check_failed`. **Inherent window:** like W4, W10 is a check, not a lock — an ignored file written after the final re-check and before `git worktree remove` runs is deleted with the worktree (`git worktree remove` without `--force` refuses untracked and modified files, but not ignored ones). The Desktop sorts `ignored_files` into "kept on purpose" (`SessionAutoCleanupOutcome`), so a deleted session with such a worktree stays as Not fully cleaned.

*2026-10-24 note (board #942, ask #531):* the Desktop now inserts a new agent row in the workbench folder first, so the session is on screen at once, and moves it into its worktree once `worktree create` returned (`TerminalSessionQueries.place`). That move also sets `created_at` to its own moment, so the row is still born after its worktree and branch, and ownership by record is unchanged. A row that cannot be moved is deleted before it ever ran, and the worktree is kept, as before.

As shipped (each stricter than, never weaker than, the wording above):
- **Fail closed.** A catch git could not answer keeps the item `check_failed`
  with git's error in `detail`; an unknown default branch (no `origin/HEAD`,
  `main` or `master`, or a `symbolic-ref` failure other than "not a symbolic
  ref") keeps every branch (`default_branch_unknown`); a branch's birth comes
  only from its reflog's creation entry, so no reflog or an expired creation
  entry keeps it (`created_unknown`); an unreadable session start is an
  error (nothing is planned), never read as "no start"; a
  worktree whose directory is gone (`prunable`) still meets the folder,
  ownership and unpushed catches, and one with an unreadable admin `HEAD` is
  kept. A worktree that is, or holds, the user's `~/.claude` is kept
  (`claude_home`; an unknown home is `check_failed`). A process of the
  current user whose cwd the scan could not read keeps every worktree under
  consideration (`process_unknown`); a process with its cwd inside but its
  executable outside (a shell, tmux, `node`-run `claude`/`codex`) is a
  blocker and is never signalled.
- **The other sessions** a worktree is checked against are every terminal
  session of every workbench, standalone ones included (a second workbench
  over the same repository counts).
- **A caller inside a terminal session acts only on that session.** With
  `WATCHTOWER_TERMINAL_SESSION_ID` set (the agent's terminal, where the auto
  mode allow rule of PROJ-04 applies), `--session` must equal it,
  `--workbench` must be its workbench and `--sweep` is refused; an empty
  variable is refused too — each exit 2, nothing done. There is no flag that
  lifts this. The Desktop drops the variable from its own cleanup calls
  (`SessionCleanupCenter.cleanupEnvironment`).
- **Git runs nothing from the folder.** A planted `.git/config` (an
  fsmonitor command, a filter driver) never runs during a plan or an apply.
- **Order.** In an apply, `.app` bundles inside a worktree are unregistered
  (`lsregister -u`) before `git worktree remove` and registered again when
  the worktree stays; a git run that fails (not git's refusal) stops the
  apply and leaves the rest untouched and reported; a branch is deleted with
  `git update-ref -d refs/heads/<name> <checked sha>`, so one that moved is
  kept (`moved`).
- **Desktop.** A deleted session's background apply names no item
  (2026-11-10 amendment above); a cleanup that could not remove everything
  keeps the session row, marked Not fully cleaned. The Clean Up screen
  (either scope) applies exactly the ticked rows' keys of a known kind
  (2026-10-26 amendment above) and ticks nothing by itself. An item of a kind this build does not know is
  listed but never offered, ticked or applied. The Desktop never runs git,
  `lsof` or `lsregister` and never writes the database.
- **Result.** An apply stores its JSON in `terminal_sessions.cleanup_result`
  with `cleanup_at` (Go only, best effort: `result_saved`/`result_error`);
  the session report only reads it (PROJ-14 unchanged).

**Why locked:** Owner decision (board #535): sessions left ~38 GB of
forgotten worktrees and 22 branches, and the agent could not remove them in
auto mode. Giving it a removal command is safe only if nothing it removes
could be the owner's or another session's work: one wrong `worktree remove`
loses uncommitted work for good, so every doubt keeps the item.

**Test guards:**
- `internal/sessioncleanup/plan_test.go` — `TestProj18_UncommittedWorktreeIsKept`, `TestProj18_UntrackedFileKeepsTheWorktree`, `TestProj18_UnpushedCommitKeepsWorktreeAndBranch`, `TestProj18_LockedWorktreeIsKept`, `TestProj18_WorktreeOlderThanTheSessionIsKept`, `TestProj18_BranchOlderThanTheSessionIsKept`, `TestProj18_BranchCheckedOutElsewhereIsKept`, `TestProj18_DefaultBranchIsNeverDeleted`, `TestProj18_MainFolderAndWorkbenchFoldersAreNeverCandidates`, `TestProj18_SessionInTheWorktreeKeepsIt`, `TestProj18_LiveProcessKeepsTheWorktree`, `TestProj18_PlanWritesNothing`, `TestProj18_ClaudeHomeIsNeverRemoved`
- `internal/sessioncleanup/apply_test.go` — `TestProj18_MergedAndPushedWorkIsRemoved` (the positive path: business done-criterion 1), `TestProj18_ClaudeHistoryAndMainBuildUntouched`, `TestProj18_ApplyRechecksAndActsOnlyOnNamedItems`, `TestProj18_BranchThatMovedAfterThePlanIsKept`, `TestProj18_NoForceNoFetchAnywhere`, `TestProj18_LsregisterRunsBeforeWorktreeRemove`, `TestProj18_FailureMidwayLeavesTheRestUntouched`
- `internal/sessioncleanup/failclosed_test.go` — `TestProj18_UnknownDefaultBranchKeepsEveryBranch`, `TestProj18_OriginHeadReadFailureKeepsEveryBranch`, `TestProj18_PrunableDetachedWorktreeWithUnpushedCommitIsKept`, `TestProj18_PrunableWorktreeWithUnreadableHeadIsKept`, `TestProj18_SessionOfAnotherWorkbenchInTheWorktreeKeepsIt`, `TestProj18_BranchWhoseCreationEntryExpiredIsKept`, `TestProj18_GitFailureInACatchKeepsTheItem`
- `internal/sessioncleanup/nested_test.go::TestProj18_WorktreeHoldingANestedWorktreeIsKept` (W9)
- `internal/sessioncleanup/ignored_test.go` — `TestProj18_IgnoredPlanLedgerKeepsTheWorktree` (W10, 2026-11-18, ask #1573: an ignored `.superpowers/sdd/…/progress.md` keeps the worktree in the plan, the apply and the sweep; real caches, a root `build/`, a `.DS_Store` and the install's own files for another binary still let it go), `TestProj18_OlderInstallLetsTheWorktreeGo` (an older pack version's skill copy, Claude Code's allow/deny rules), `TestProj18_OwnersIntegrationEditsKeepTheWorktree` (an edited or extra skill file, another skill, the legacy skill without its sidecar, an extra hook, key or permission setting, unparseable settings, `.codex/`, other `.claude` files), `TestProj18_SubfolderIntegrationLetsTheWorktreeGo`, `TestProj18_CacheNamesCountOnlyAsRealFolders`, `TestProj18_WorktreeIncludeCopyGoesOnlyUnchanged` (also: an equal file the list does not name counts), `TestProj18_WorktreeIncludeComparesWithTheSourceCheckout` (a workbench in a linked checkout: equal to main's but not the source's counts), `TestProj18_StaleListedEntryGivesNoSubfolderBase`, `TestProj18_FailedIncludeProbeLetsNoCopyPass`, `TestProj18_IgnoredListingFailureKeepsTheWorktree` (either listing failing → `check_failed`, plan and apply), `TestProj18_IgnoredListingOverTheBudgetKeepsTheWorktree`; supporting `TestPlan_IgnoredSymlinkIsNotFollowed`, `TestPlan_UnreadableIgnoredFolderKeepsTheWorktree`, `TestApply_IgnoredFileRightBeforeTheRemoveKeepsTheWorktree`, `TestIgnoredJudge_OverTheBudgetFails`, `TestIgnoredJudge_CacheName`, `internal/sessioncleanup/plan_test.go::TestPlan_IgnoredFilesDoNotKeepTheWorktree`, `internal/devpack/cleanup_judge_test.go` (`TestSettingsOnlyOurs`, `TestWorkbenchSkillCopyUnedited`)
- `internal/sessioncleanup/placed_test.go` — `TestCleanupPlacedRowOwnsItsWorktreeAndBranch`, `TestCleanupPlacedSubfolderRowOwnsItsWorktree`, `TestCleanupPlacedRowStillKeepsUncommittedWork`, `TestCleanupUnplacedOldWorktreeStillKept`, `TestCleanupPlacedNameBornAfterTheRowIsNotOwned`, `TestCleanupPlacedUnknownBirthIsNotOwned`, `TestCleanupPlacedRelativeCwdIsIgnored`
- `internal/workbenchgit/worktree_ensure_test.go` — `TestProj18_PlacementNeverForcesOrDiscards`
- `internal/sessioncleanup/procs_test.go::TestProj18_OnlyOrphansAreSignalled`
- `internal/sessioncleanup/untrusted_test.go::TestProj18_PlantedGitConfigRunsNoCommand`
- `cmd/workbench_cleanup_test.go` — `TestProj18_CallerSessionCannotCleanAnotherSession`, `TestProj18_CallerSessionCannotSweep`, `TestProj18_CallerSessionCannotNameAnotherWorkbench`, `TestProj18_CallerSessionEmptyVariableIsRefused`
- `WatchtowerDesktop/Tests/WorkbenchSessionDeleteTests.swift` — `testProj18_BackgroundApplyHasNoItemFilter` (2026-11-10, replaces `testProj18_DeleteAppliesOnlyThePlannedItems`, ask #1210), `testProj18_FailedCleanupKeepsTheSessionRow` (now asserts the Not fully cleaned mark)
- `internal/sessioncleanup` — `TestProj18_ScratchpadWorktreeIsTheSessions` (2026-11-10); `TestProj18_SubagentWorktreeIsTheSessions`, `TestProj18_HeadLogBranchOnlyCheckedOutIsKept`, `TestProj18_SubagentWorktreeUnpushedIsKept`, `TestProj18_SubagentRecordFromOtherRepoNamesNothing` (2026-11-16, ownership from facts; the last rewrites `TestProj18_CommandBranchFromOtherRepoNamesNothing` like for like, owner ask #1376; `TestProj18_CommandLedgerAdoptsWorktree` and `TestProj18_CommandNamedBranchOlderThanSessionIsKept` were deleted with the command parsing, owner ask #1259, and `TestProj18_CommandRowUnpushedIsKept` rewritten like for like as `TestProj18_SubagentWorktreeUnpushedIsKept`)
- supporting: the rest of `internal/sessioncleanup/*_test.go` and `cmd/workbench_cleanup_test.go`; `internal/db/terminal_session_worktrees_test.go` (`TestSaveCleanupResult_WritesOnlyItsRow`, `TestTerminalSessionStart_UnreadableIsAnError`, `TestGetTerminalSessionNeedsNoCleanupColumns`); `cmd/workbench_brief_cleanup_test.go` (the brief's `Cleanup:` line); Desktop `WatchtowerDesktop/Tests/WorkbenchSessionDeleteTests.swift` (the other tests: failed items and runs, the Clean Up screen in a session's scope — `testSheetApplyMarksTheRowBusy`, `testSheetNeverAppliesUnknownKinds`, `testSessionScopeAppliesOnlyTheTickedRowsThenReloadsTheReport`, `testApplyFailureShowsOnTheScreenWhenOpenElseOnThePage` —, the report line), `WatchtowerDesktop/Tests/WorkbenchesViewModelAutoCleanupTests.swift` (2026-11-10: outcomes, `testKeptOnPurposeStillDeletesRow`, `testScreenApplyWaitsForQueueSlot`, `testTimeoutIsCouldNot`, `testCleanUpAgainSuccessDeletesRow`, `testCleanUpAgainFailureKeepsNewMark`, `testShowInCleanUpOpensScreenScopedToSession`, `testNotFullyCleanedReportShowsCleanupSection`), `WatchtowerDesktop/Tests/Core/SessionAutoCleanupOutcomeTests.swift`, `WatchtowerDesktop/Tests/WorkbenchesViewModelPlacedCleanupTests.swift` (`testOpenScreenOnASessionSkipsItsAutomaticCleanup`, `testPlacedCleanupWaitsForTheBackgroundSlot`, `testRowIsBusyOnlyOnceTheSlotIsHeld`, `testDeleteWhileThePlacedCleanupWaitsForTheSlot`), `WatchtowerDesktop/Tests/SessionCleanupCenterTests.swift`, `WatchtowerDesktop/Tests/Core/{SessionCleanupPlanDecodingTests,SessionCleanupPresentationTests}.swift`; the Clean Up screen and its one-time hint in `WatchtowerDesktop/Tests/SessionCleanupSweepTests.swift` (`testSweepPlanPassesAllLiveSessions`, `testSweepTicksNothingByDefault`, `testSessionScopeTicksNothing`, `testSweepAppliesOnlyTickedKeys` (rewritten 2026-10-26 for the worktree + branch + bundles row, ask #633), `testSweepNeverAppliesUnknownKinds`, `testScreenStateIsNeverSaved`, `testWideningTheScopePlansTheWorkbench`, `testRefreshAndCleanUpDisabledWhileApplying`, `testApplyIsNeverStoppedByRefreshOrScopeChange`, `testRetryAfterAFailedApplyReappliesTheTicks`, `testRetryAfterAFailedPlanPlansAgain`, `testSweepSurvivesLeavingThePage`, `testSweepHintShownOnceAboveOneGigabyte`, `testSweepHintStaysAwayAtOrBelowOneGigabyte`, `testBelowTheLineRechecksAfterSevenDays`, `testUnmeasuredWorktreeIsNotSnoozed`, `testFutureCheckStampIsDue`, `testPageLeftAfterThePlanLandedLetsTheNextVisitHint`, `testHintPlanStopsAtItsTimeLimit`, `testHintWaitsForThePageToStayOnScreen`, `testLeavingThePageStopsARunningHintPlan`, `testOneHintPlanAtATime`, `testScreenOpenedMidHintKeepsTheScreensPlan`, `testOpeningTheSweepAnswersTheHint`, `testScreenOpenedFromTheHintReusesItsPlan`, `testClosingTheScreenMidPlanKeepsThePlanForTheNextOpen`, `testStalledScreenPlanFailsAtItsTimeLimit`, `testOldReadyPlanIsPlannedAgain`, `testNoHintSweepOnceTheScreenWasOpened`, `testOpenScreenBlocksTheHint`; `testSweepFailureAfterTheSheetClosedShowsOnThePage` and the session sheet's two failure tests became `WorkbenchSessionDeleteTests::testApplyFailureShowsOnTheScreenWhenOpenElseOnThePage`)
- Automatic cleanup and build prune (2026-11-20, board #2131, asks #1685/#1695) — `internal/sessioncleanup/builds_test.go` (`TestProj18_EndedSessionDropsKeptWorktreesBuild`, `TestProj18_BuildStaysUnlessTheSessionEndedAndNothingIsNamed`, `TestProj18_BuildOfAWorktreeInUseStays`, `TestProj18_BuildPruneTouchesOnlyTheSessionsWorktrees`, `TestProj18_PruneRechecksOnFreshFacts`, `TestProj18_DerivedDataInTheWorktreeGoes`, `TestProj18_WorktreeInsideABuildFolderKeepsIt`, `TestProj18_TrackedBuildPathIsMatchedLiterally`, `TestProj18_CheckoutOfAnyRepoInABuildKeepsIt`, `TestProj18_ForeignRepositoryInABuildKeepsIt`, `TestProj18_PruneRechecksBeforeEachFolder`, `TestProj18_UnlockableRepositoryIsNeverEvaluated`; supporting `TestFinishTrash_InterruptedDeleteIsFinishedLater`, `TestHoldsGitfile_FailsClosed`, `TestApply_EvaluatesTheFolderItLocked`, supporting `TestPrune_OnlySwiftPMBuildFolders`, `TestPrune_RemovedWorktreeTakesItsBuild`, `TestPrune_PrunableWorktreeIsSkippedQuietly`, `TestRemoveBuildDir_UniqueTrashAndMarker`, `TestFindBuildDirs_MarkedTrashOnly`, `TestFindBuildDirs_OverTheBudgetFails`), `internal/sessioncleanup/auto_test.go` (`TestProj18_AutoCleanupOfAFinishedSession`, `TestProj18_AutoCleanupKeepsWhatIsInUse`, `TestProj18_AutoCleanupSignalsNoProcess`, `TestProj18_AutoCleanupOfAResumedSessionRemovesNothing`; supporting `TestAutoRun_RetryDoesNotWalkCheckedBuilds`, `TestAutoRun_ReadsTheLiveListPerSession`, supporting `TestApply_TakesTheRepositoryLockFirst`, `TestAutoRun_SkipsBusyAndFailsClosedOnLive`, `TestAutoDue`, `TestAutoRun_BatchCap`, `TestAutoRun_StopsWhenCancelled`, `TestAutoRun_RecordedFailureCountsAsFailed`, `TestResultFailure`), `internal/db/terminal_session_worktrees_test.go::TestFinishedSessionsForCleanup`, `internal/daemon/session_cleanup_test.go` (`TestSessionCleanup_RunsAtStartAndPerTickUntilStopped`, `TestSessionCleanup_NoPassNoLoop`, `TestSessionCleanup_StopWaitsForTheLoop`), `cmd/workbench_cleanup_auto_test.go` (`TestLiveRows`, `TestWaitCleanupLock_SaysItWaits`, `TestCleanupRequest_PruneBuildsOnlyForAnUnnamedApply`)
- Multi-folder workbench (2026-11-18, board #2003, ask #1545) — `internal/sessioncleanup/folders_test.go` (`TestProj18_PlansEachSessionInItsFolderRepository`, `TestProj18_SweepCoversEveryFolder`, `TestProj18_SweepKeyOfNoFolderIsNotInPlanOnce`, `TestProj18_RemovedFolderKeepsAllButItsSessionsWorktrees`, `TestProj18_RemovedFolderIsNeverACandidate`, `TestProj18_SweepApplyStaysInTheFolderItEvaluated`, `TestProj18_SweepOfABenchWhoseHomeIsNoRepository`, `TestProj18_SweepSelectionIsBoundToItsRepository`), `internal/sessioncleanup/store_test.go::TestProj18_StoreCoversEveryFolder`, `cmd/workbench_cleanup_folders_test.go` (`TestProj18_DeleteCleansSessionsAcrossFolders`, `TestProj18_SweepCommandCoversEveryFolder`)
- HEAD log rule, the switch must be to the branch (2026-12-05, #2625, ask #2137) — supporting `internal/sessioncleanup/headlog_test.go` (`TestHeadLogOwnersBranchBornWithAnUnrelatedEntryIsKept`, `TestHeadLogEveryCreateAndSwitchIsOurs`, `TestHeadLogStartBranchAfterARebaseIsNotInferred`, `TestHeadLogStartBranchRebasedOnMainIsStillOurs`, `TestHeadLogRenamedSessionBranchIsKept`, `TestHeadLogStartEffectReadsTheOperationOnly`, `TestHeadLogRenamedThenSwitchedBackInTheSameSecondIsKept`, `TestHeadLogStartBranchRenamedBeforeACheckoutIsKept`, `TestHeadLogOldNameAfterARenameIsNoEvidence`, `TestHeadLogBranchRenamedOffHEADIsKept`, `TestHeadLogUnreadableEntryBeforeTheFirstCheckoutVoidsTheStart`, `TestHeadLogStartBranchWithACompetitorBornElsewhereIsKept`, `TestHeadLogOldNameAfterARenameOffHEADIsNoEvidence`, `TestHeadLogRenameIndexBeforeBirthAndUnreadable`, `TestApplyRecheckOfHeadLogBranchRunsTheExclusionFresh`)

**Locked since:** 2026-10-14

*2026-11-18 amendment (multi-folder workbench, spec `docs/superpowers/specs/2026-11-18-multi-folder-workbench-design.md` §6.3, §6.9, §8; **owner approved in ask #1545**):* cleanup plans per folder repository — a session's worktrees live in its folder's repository, `WorkbenchFolders` covers every folder (removed ones too) and the owner's sweep runs over all folders. In a folder that left the bench it never removes anything except worktrees its own sessions created. With more than one live folder, branch keys are qualified by folder (`branch:<folder>:<name>`) so a same-named branch of another repository is never matched; a sweep applies only in the folder it evaluated.

*2026-11-20 amendment (board #2131, **owner decisions in asks #1685 and #1695**: worktrees of a session go automatically after merge and at the end of the session, under these rules; the build output of a session's worktrees goes at its end, with the worktree or alone when the worktree must stay):*
- **Automatic apply of finished sessions.** The daemon, at start and then once an hour on its own loop (not the sync cycle), applies the cleanup of each agent session of a workbench whose `finished_at` is within 14 days and that is not being deleted, with no item named, `LiveSessions` from the session host's list of this workspace's live runs, read right before each session's apply (unreadable: that session is skipped), when it had no cleanup since its finish or its last result (≥ 1 h old) kept an item for a reason that may change or holds an error. Only a host with no socket file or nothing listening means no live run; any other failure of the list skips that session (nothing applied for it). It is an ordinary session apply — every catch above, re-checked before each removal; the result is saved as any apply's — except that it **signals no process** (`NoTerminate`): a worktree with an orphan in it is kept `process_running`, as in a sweep; and it **acts only while the session's finish stands** (`RequireEnded`): checked on the facts read under the locks (a session resumed or being deleted since it was listed: the apply fails, nothing removed) and again before each removal and prune (a resume mid-apply stops it, `check_failed`, the rest `not_attempted`).
- **Build prune.** An apply that names no item, outside a terminal session, of a session that ended (`finished_at` or `delete_requested_at`) also deletes the build folders — a SwiftPM `.build` holding a regular `workspace-state.json`, an Xcode `DerivedData` holding a regular `info.plist` and a `Build` directory — that are real directories with no `.git` entry, hold no file git tracks or would commit (an untracked file the repository does not ignore), and lie in no nested repository or worktree and no cache W9 skips (found without following symlinks), of every worktree of the session it kept for `uncommitted_changes`, `unpushed_commits`, `ignored_files` or `contains_worktree` — only after that worktree passes again, on fresh facts read right before each folder is deleted, `claude_home`, W1, W2, W3, no process of any kind in it, W6 and W8, and only a folder that holds no `.git` entry of any kind (directory, gitfile, anything of that name) outside the tool's own package clones — `.build/checkouts/<name>` and `.build/repositories/<name>` for SwiftPM, `DerivedData/SourcePackages/checkouts/<name>` and `…/SourcePackages/repositories/<name>` for Xcode, which are not entered (SwiftPM resets them; an edited package lives in `Packages/`, outside the build folder); that walk follows no symlink, and over its budget or on an unreadable entry the folder is kept, that no worktree of the repository lies in (the fresh `git worktree list`: a root equal to or inside it keeps it), and whose tracked and unignored untracked files git is asked for with its path matched literally (`:(literal)`; a marked trash leftover, which passed that check before its move, by its tracked files only). Nothing else is deleted: no source, no untracked or other ignored file, no worktree or branch the catches keep, nothing of the main folder or a workbench folder. A folder is moved into a fresh, marked trash folder the prune made itself and deleted there — the moved folder first, the marker last — so an interrupted delete leaves a marked leftover; a later prune finishes a leftover trash folder only when it carries the prune's marker, never a same-named folder without it. A prune never changes the item's action, done or error (it adds `builds_removed` / `build_error` / `builds_checked`). An agent's own apply (caller session set), an apply naming items (every Clean Up screen apply) and a sweep never prune.
- **One apply per repository across processes.** Every apply reads its folder set once (a session's folder or the workbench's home, a sweep's bench folders), takes the cleanup lock of each repository of that set (keyed by its git common dir) beside the database, and evaluates exactly that set; a folder whose repository cannot be told then is never evaluated (a session's apply fails with nothing done; a sweep of several folders leaves it out with a note); the CLI says on stderr that it waits and waits at most 5 min; the daemon only tries it, per session apply, and skips a busy repository.

*2026-11-26 amendment (board #2402, **owner decisions in asks #1850 and #1853**, spec `docs/superpowers/specs/2026-11-25-cleanup-leftover-worktrees-design.md`: the automatic cleanup also reaches what it left behind; stricter for builds in use, looser only for a locked worktree that is merged and idle):* every removal still passes every catch above, re-checked right before it, with no `--force`, no fetch and no signal.
- **Ended without `finish_session`.** An agent row of a workbench with no `finished_at`, no live run in the session host and no activity (the newest of `last_active_at`, `agent_state_at`, `closed_at`) for 24 h counts as ended for the automatic pass, inside the same 14-day window, measured from that last activity; a quiet row that is live, or active again before the removal, removes nothing.
- **Repository pass.** After the session applies, the daemon evaluates, per repository and under the same cleanup lock (`TryLock`), the linked worktrees under `<main checkout>/.claude/worktrees/` that no session works in and that have been idle for 3 days, in sweep mode. Last activity is the newest of the admin dir's `HEAD`, `index` and `logs/HEAD`, the newest session ledger time for the root, and the directory mtimes of every build folder in it (nested ones included); a stat that fails or a walk over its budget counts as "now". A worktree anywhere else, a half-removed (`prunable`) one, the main checkout and any workbench folder are never touched; a hand-made worktree under `.claude/worktrees/` is evaluated like any other. At most 20 removals per repository per pass, in batches of 20, each under its own `TryLock`; a live agent session that has not reported its directory holds every tree, a live plain shell only the tree it was opened in.
- **Locked worktree.** W3 keeps a locked worktree unless its HEAD branch has commits of its own and is merged into the default branch and the worktree has been idle for 3 days; then, once every other catch passes and right before the remove, the apply writes the old lock reason to `<admin dir>/watchtower-unlocked`, runs `git worktree unlock` and then `git worktree remove` (no `--force`). A failed remove locks it again with the old reason and keeps it as `check_failed`. Every apply and pass first turns a leftover marker of an existing worktree back into a lock; if that fails the marker stays and the worktree is kept as `check_failed`. A commit-less branch, a detached HEAD and a worktree active within 3 days stay locked.
- **Build prune.** `locked` joins the reasons whose build output is pruned, and a build folder of a locked worktree, or pruned by the repository pass, is pruned only once the worktree has been idle for 3 days, with no live session and no process in it. An unlocked worktree eligible for the prune (kept only for work, not because a process runs in it or a git operation is in progress) skips the 3-day wait and loses its build at its session's end, unchanged (#2131). An Xcode DerivedData folder is recognised by its content (`info.plist`, `Build/` and one of `Logs/`, `Index.noindex/`, `ModuleCache.noindex/`) at the worktree's root or one level below, whatever its name; a quiet session's kept worktrees lose their build like a finished session's.
- **Unattended writes.** Every git write of the daemon's automatic pass — a finished or quiet session's apply (since the final review of #2402) as well as the repository pass — runs with the repository's hooks and fsmonitor off; the owner's Clean Up, its CLI and a workbench delete still run the hooks, never the fsmonitor.
- **Language servers.** A process whose executable is `gopls`, `sourcekit-lsp`, `clangd`, `rust-analyzer`, `jdtls`, `lua-language-server` or `zls` does not keep a worktree and is never signalled; any other process, including `tsserver`, `pyright` and `pylsp` under `node` or `python`, keeps it.
- **Guards.** `TestProj18_LockedWorktreeIsKept`, `TestProj18_LiveProcessKeepsTheWorktree`, `TestProj18_BuildOfAWorktreeInUseStays` and `TestProj18_AutoCleanupOfAResumedSessionRemovesNothing` keep every current case unchanged. New: `TestProj18_LockedMergedIdleWorktreeGoes`, `TestProj18_CommitlessLockedBranchStays`, `TestProj18_LockedMergedRemoveFailureRelocks`, `TestProj18_SweepUnlocksOnlyRightBeforeTheRemove`, `TestProj18_UnlockedByAnInterruptedPassIsRelocked`, `TestProj18_FailedRelockKeepsTheWorktree`, `TestProj18_LanguageServerDoesNotKeepTheWorktree`, `TestProj18_LanguageServerIsNeverAnOrphanToSignal`, `TestProj18_IdleLockedWorktreeLosesItsBuild`, `TestProj18_LockedWorktreeBuildStaysAtSessionEndUntilIdle`, `TestProj18_RecentBuildStays`, `TestProj18_BuildStartedDuringThePruneStops`, `TestProj18_RenamedDerivedDataIsABuild`, `TestProj18_TrackedAppFolderIsNoDerivedData`, `TestProj18_QuietSessionIsCleanedUp`, `TestProj18_LiveQuietSessionIsSkipped`, `TestProj18_QuietCandidateActiveAgainRemovesNothing`, `TestProj18_QuietSessionLosesKeptWorktreesBuild`, `TestProj18_QuietSessionReopenedAfterListingKeepsItsWork`, `TestProj18_QuietSessionReopenedDuringTheBranchChecksKeepsItsBranch`, `TestProj18_QuietSessionReopenedDuringTheFinalChecksKeepsItsWorktree`, `TestProj18_QuietSessionReopenedDuringLsFilesKeepsItsBuild`, `TestProj18_RepositoryPassStaysUnderClaudeWorktrees`, `TestProj18_RepositoryPassSkipsActiveWorktrees`, `TestProj18_RepositoryPassKeepsATreeASessionOfAnyWorkbenchSawLately`, `TestProj18_RepositoryPassRemovesAnUnownedMergedWorktree`, `TestProj18_RepositoryPassPrunesAKeptIdleWorktreesBuild`, `TestProj18_RepositoryPassRunsNoRepositoryHook`, `TestProj18_SessionStartedBeforeTheRemoveKeepsIt`. No existing guard is relaxed or renamed.
- **Known limits.** A locked worktree with a leftover marker reads `check_failed` in a plan made before any apply. The lock identity check (content, mtime, inode) would read a lock dropped and retaken with the same text within one tick as the same lock on a file system with coarse mtimes that reuses inodes; APFS is not affected. A FIFO in place of a lock file delays `git worktree list` by at most 30 s and the cleanup fails closed.

*2026-11-29 amendment (boards #2404 and #2414, **owner decisions in asks #1853, #1902 and #1913, plan approved in ask #1916**, spec `docs/superpowers/specs/2026-11-28-cleanup-orphans-and-followups-design.md`: Clean Up also shows what is under `.claude/worktrees/` that git does not list, and the repository pass finishes what it started):* every removal above still passes every catch, re-checked right before it, with no `--force`, no fetch and no signal.
- **Leftovers — one exception to "never removes a path that is not a linked worktree".** An entry directly under a workbench repository's `<main checkout>/.claude/worktrees/` that `git worktree list --porcelain -z` does not list (every listing is read NUL-separated and whole, or nothing is judged on it) (prunable entries included) and that is not a parent of a listed root is a leftover (kind `leftover`, key `leftover:<device>:<inode>:<absolute path>`, the `Lstat` identity the owner saw). It is listed only in the owner's workbench-wide Clean Up (the sweep), never in a session's plan, the automatic cleanup or the repository pass, and it goes only by the owner's own tick: **Select All That Can Go** never ticks one (it is off under the Leftovers filter), and nothing ticks one by itself. It is kept and never offered when it is a symlink (L1), lies under the owner's `~/.claude` (by spelling, case/NFC-folded spelling or identity) or `~/.claude` or a workbench folder (stored or resolved) is it or inside it (`claude_home`, `workbench_folder`; an unknown home directory keeps it `check_failed`), holds git data of its own — a `.git` directory, a `.git` file whose `gitdir` exists (a relative one resolved as git resolves it, symlinks before `..`; gone only when every reading is gone), or one that cannot be read or parsed (L2) —, a live process's cwd or executable or a live session's folder or agent cwd is inside, by identity or a spelling equal but for case and Unicode normalisation (L3), it or a direct child changed in the last hour (L4), or it is not a regular file or folder (L5); a `.claude/worktrees` reached through a symlink lists none. A folder whose `.git` file points at a `gitdir` that is gone is offered as a **former worktree**, and the confirmation says its uncommitted changes cannot be checked. Right before the removal, under the repository's cleanup lock, the apply re-checks it: its device and inode still equal the ticked key's, its parent resolves exactly to that repository's `.claude/worktrees`, a fresh `git worktree list` does not list it, and L1–L5 still do not hold; anything else keeps it `check_failed`. It is then renamed exclusively, in the same directory, to `<name>.removing-by-watchtower-<random>` (nothing is written into the owner's entry first), its identity is checked again under the trash name and git's worktree list read once more — a swapped entry, or a path git now lists, is moved back and kept —, Watchtower writes its own marker `.watchtower-leftover-trash` (never the build prune's; a trash it cannot mark goes back, nothing deleted), and the trash is deleted through no-follow handles: no symlink is followed, a mounted volume or a directory `rmdir` refuses for any reason but "not empty" is never entered, and the marker goes last. A failure after the re-check stops the apply. A trash entry with exactly that marker is offered at the next sweep as an **interrupted removal**, exempt only from L4; a trash name without it is an ordinary leftover, and neither recovery takes the other's trash.
- **Pending branches.** The repository pass may delete a branch whose worktree it removed in an earlier pass that stopped in between. Right before its own worktree's `git worktree remove`, and before the final live check, it writes the entry — branch, tip, originating worktree root and the device and inode of the git common dir the pass checked (a common dir replaced since refuses the write and keeps the worktree) — to `<workspace>/cleanup/pending-branches/<sha256 of the resolved git common dir>` in Watchtower's own state (temp file and rename, under the repository's cleanup lock); a worktree kept before its remove starts takes the entry back, and an entry that cannot be written keeps the worktree. A later pass replays an entry only when the common dir is still the directory it was recorded in (a repository replaced at the same path drops the entry, deleting nothing), its originating worktree is no longer registered and the branch's tip is unchanged, and deletes the branch only when the sweep branch rules pass (merged with commits of its own, not checked out, not the default branch), with `git update-ref -d` on the checked sha; a tip that moved drops the entry and keeps the branch, an answer git could not give keeps both, and an entry is dropped as gone only when git itself (`for-each-ref`) confirms the branch is absent and no loose ref file is at `<common dir>/refs/heads/<name>` (a file git cannot read or parse is no absence: the entry stays; a repository whose own config says `extensions.refStorage = reftable` at `core.repositoryformatversion = 1` has no loose refs, and a `reftable/` directory alone does not say so). The merge check reads ref names byte for byte, so a pending branch whose name holds Unicode whitespace is judged as any other.
- **Also stricter.** The pass rotates its starting repository per daemon process; it reads the live owners once per pass plus a fresh lookup per tree (index on `terminal_session_worktrees(root)`, migration `00213`); after the lock wait an apply re-resolves its folders and fails closed (or, in a multi-folder sweep, skips the folder with a note) when a folder or its repository's common dir changed; a `locked` file that is not a regular file (a FIFO) skips the repository before git runs, so `git worktree list` no longer waits out its 30 s timeout on it; W9 walks a `.build` that is not SwiftPM's; own-commit evidence (W3 and pending branches) reads the branch's reflog first (an allowlist of commit subjects still in the branch; a copy, rebase or expired history answers unknown and falls back to reachability; a commit reset away is not own work; a branch made by `git update-ref` without `-m` answers unknown too); and on the pinned path the filter listing runs with the same `--git-dir` as the read it protects.
- **Guards.** Every existing PROJ-18 guard is unchanged. New: `internal/sessioncleanup/leftovers_test.go::TestProj18_LeftoversOnlyInTheSweep`, `internal/sessioncleanup/leftovers_test.go::TestProj18_AutomaticCleanupNeverRemovesALeftover`, `internal/sessioncleanup/leftovers_test.go::TestProj18_LeftoverWithGitDataIsKept`, `internal/sessioncleanup/leftovers_test.go::TestProj18_FormerWorktreeIsOffered`, `internal/sessioncleanup/leftovers_test.go::TestProj18_LeftoverThatBecameAWorktreeStays`, `internal/sessioncleanup/leftovers_test.go::TestProj18_ReplacedLeftoverStays`, `internal/sessioncleanup/leftovers_test.go::TestProj18_LeftoverParentSwappedStays`, `internal/sessioncleanup/leftovers_test.go::TestProj18_LeftoverInUseAtApplyStays`, `internal/sessioncleanup/pending_test.go::TestProj18_RepositoryPassFinishesAPendingBranch`, `internal/sessioncleanup/pending_test.go::TestProj18_PendingBranchWithNewWorkStays`, `internal/sessioncleanup/pending_test.go::TestProj18_PendingBranchWithItsWorktreeStays`, `internal/sessioncleanup/followups_test.go::TestProj18_FIFOLockSkipsTheRepositoryBeforeGit`, `internal/sessioncleanup/nested_test.go::TestProj18_CloneInsideAPlainDotBuildKeepsTheWorktree`, `internal/sessioncleanup/unlock_test.go::TestProj18_ChildOfASquashedParentHasNoOwnCommit`, `internal/sessioncleanup/unlock_test.go::TestProj18_CommitOnTheBranchIsOwnWork`, `internal/sessioncleanup/unlock_test.go::TestProj18_NoReflogFallsBackToReachability`, `internal/sessioncleanup/unlock_test.go::TestProj18_FetchCreatedChildOfASquashedParentIsKept`; supporting `internal/sessioncleanup/leftovers_test.go::TestLeftovers_BuildTrashIsNotALeftoverTrash`, `internal/sessioncleanup/leftovers_test.go::TestLeftovers_InterruptedRemovalIsOfferedAgain`, `internal/sessioncleanup/leftovers_test.go::TestLeftovers_WorktreeAddedDuringTheRenameIsPutBack`, `internal/sessioncleanup/leftovers_test.go::TestLeftovers_DeleteNeverFollowsALink`, `internal/sessioncleanup/leftovers_test.go::TestLeftovers_MountedVolumeInsideFailsTheItem`, `internal/sessioncleanup/pending_test.go::TestProj18_PendingBranchWithUnicodeWhitespaceIsJudged`, `internal/sessioncleanup/pending_test.go::TestProj18_UnreadableLooseRefIsNoAbsence` (#2484); Desktop `WatchtowerDesktop/Tests/Core/CleanupScreenModelLeftoverTests.swift::testProj18_LeftoverNeedsItsOwnTick` (Select All, also under the Leftovers filter, the ⇧-range and the applied keys never reach a leftover). No existing guard is relaxed, renamed or split.
- **Known limits.** A leftover is judged by its top level: a plain copied folder holding someone's uncommitted work and quiet for an hour is offered, and a change deeper inside a folder is not noticed; the owner's tick and the confirmation's "their contents are deleted" line are the guard. L3 sees a process's cwd and executable, not its open files. A former worktree's uncommitted changes cannot be checked. A branch made by `git update-ref` without `-m` gets reachability as its own-commit evidence: its first reflog entry (empty subject, all-zero old id) is identical in git's reflog output to what `reflog expire --rewrite` leaves of such an update in the middle of a branch's history, so it is not read as a creation. The rotation is lost on a daemon restart.

*2026-12-04 amendment (board #2632, **owner approved in ask #2117**, spec `docs/superpowers/specs/2026-12-04-prune-builds-of-recent-owner-worktrees-design.md`: the repository pass prunes the build of an idle worktree whose owner session is still active; looser for builds only):* the worktree itself is untouched — its removal is unchanged.
- **Build prune of a recent owner's worktree.** In the repository pass only, a worktree kept as `session_recent` (the sweep's W2: a session that recorded it is live or was active within 7 days and has not finished) may lose its build output, re-checked on fresh facts right before each folder: no process in the worktree, no session working in it (W6: live in the session host, or a row not ended that reported from inside within 24 h), no git operation in progress, idle for 3 days, not under `~/.claude`, not a workbench folder. The prune's re-check no longer runs the recent-owner rule in the repository pass, and its last live check before a build folder's move no longer counts a live session's ledger record of the worktree (a live session working inside, one with no row, an agent that has not said where it works and a shell opened in it still hold the build; removal, unlock and branch deletion keep the ledger-owner hold). The owner's sweep (Clean Up) still never prunes, and a session's own pass still requires the worktree to be its own (W2) and is unchanged.
- **Residual.** The sweep's W2 comes before W3, W4, W7, W9 and W10, so a `session_recent` worktree never met the checks that would make it `check_failed` (a leftover unlock marker after a failed relock, a `git status` or walk that failed), and the prune does not re-run them. Only gitignored build output is at stake: a build folder git tracks a file in, one holding a repository or checkout of its own, or one a linked worktree lives in still stays, and the sources are never touched.
- **Guards.** New, in `internal/sessioncleanup/repopass_test.go`: `TestProj18_RepositoryPassPrunesTheBuildOfARecentOwnersIdleWorktree`, `TestProj18_RepositoryPassPrunesTheBuildWhileItsOwnerIsLiveElsewhere`, `TestProj18_RepositoryPassKeepsTheBuildOfARecentOwnerWorkingInIt` (plan stage: the pass does not take a tree its session works in), `TestProj18_RepositoryPassKeepsTheBuildWhileAProcessRunsInIt`, `TestProj18_RepositoryPassKeepsARecentOwnersFreshBuild`, `TestProj18_RecentOwnerReportingInsideDuringThePruneKeepsTheBuild`, `TestProj18_RepositoryPassKeepsTheBuildOfALiveOwnerWorkingInIt`, `TestProj18_OwnersSweepKeepsARecentOwnersBuild`. No existing guard is relaxed, renamed or split.

*2026-12-12 amendment (board #2826, phone session close; **owner approved in ask #2372**, spec `docs/superpowers/specs/2026-12-12-phone-session-close-design.md` §4, §8):* "every Desktop delete applies the session cleanup" becomes "every delete, from the Desktop or from the iPhone, applies the session cleanup". The phone's `session_close` action runs the cleanup inside the hub through `sessioncleanup.ApplyClose`: the same request as the Desktop's unnamed apply (no item filter, terminate on, build prune on), the same per-repository lock file with the CLI's 5-minute wait (`cleanupLockWait`), the same catches and reasons. It stops a live agent first, with a 15 s bound on the hub's clock. The Desktop's 10-minute watchdog around its CLI child has no counterpart in the hub, so the hub runs its apply under its own 10-minute timeout (`sessionCloseTimeout`). The hub decides with `sessioncleanup.CloseOutcome`. It shares only the reason groups with the Desktop's `SessionAutoCleanupOutcome.evaluate` (both read the fixture `internal/sessioncleanup/testdata/outcome_groups.json` (every code of `reason_codes.json` has a group; a code without one fails both tests)). The delete criteria differ on purpose: the Desktop deletes the row unless an item is in the could-not group, so an item kept on purpose (uncommitted changes, unpushed commits) still lets the Desktop delete the row, while the phone keeps the row for it (PROJ-17 amendment of the same date). Items of the not-ours group (a worktree that existed before the session, the default branch) are ignored by both, so they stay on disk while the row goes. The phone deletes the row only when no item is kept on purpose or could-not, after a fresh check that no run appeared. Nothing unsaved is removed by a phone close. Guards: `internal/sessioncleanup/close_test.go` (`TestCloseOutcomeGroupsCoverEveryReasonCode`, `TestCloseOutcome_CleanWhenOnlyNotOurs`, `TestCloseOutcome_KeptListsKeptOnPurposeAndCouldNot`), `internal/hub/actions/handlers/session_close_test.go` (`TestSessionClose_KeptClearsTheMark`, `TestSessionClose_RunAppearsDuringCleanup`, `TestSessionClose_GitRefusedIsKept`, `TestSessionClose_LockTimeoutClearsTheMark`, `TestSessionClose_AgentDoesNotStop`), `WatchtowerDesktop/Tests/Core/SessionCloseOutcomeGroupsTests.swift::testOutcomeGroupsFixtureMatchesSwift`.

*2026-12-14 amendment (target #2987, **owner decisions in the 2026-12-13 conversation, design approved in ask #2534, spec approved in ask #2538**, spec `docs/superpowers/specs/2026-12-13-worktree-cleanup-settings-design.md`):*
- **Mode.** `projects.worktree_cleanup` (NULL = `remove_merged`) governs only the daemon's automatic passes. `caches_only` keeps every worktree and branch they would remove, as `cleanup_setting`, and prunes the caches of those worktrees under the prune rules above. Pending branches are finished only when every workbench of the repository is `remove_merged`. `leave` skips the workbench's sessions in the session part and its worktrees in the repository pass. A session's own plan or apply (the session part, a Desktop delete, the phone's close, the placed-session exit cleanup) reads only that session's workbench (`settingsOf`, `plan.go`). The strictest mode belongs to the repository pass (a sweep ignores the mode), and the union of cache lists to it and the sweep: a worktree a session recorded follows that session's workbench (mode and cache folders); a worktree recorded by sessions of several workbenches takes the strictest of their modes and the union of their lists. A worktree no session recorded, or one an owner of which has lost its activity row or its workbench (`settingsIDs`), also follows more workbenches (`repoWorkbenchIDs`): in the repository pass every workbench whose folders are in its repository, with the strictest mode (`leave` > `caches_only` > `remove_merged`) and the union of the cache lists (a detected kind is off only if every one switched it off; an added path counts if any one lists it); in the owner's sweep the sweeping workbench and the workbenches of the sessions that recorded a listed worktree (`loadSweepOwners`). Merge/push rules (W3, W7), the #1878 ignored-files rule outside the cache set, and process holding are unchanged. The mode is re-read in every re-check, the cache prune's `mayPrune` included; a change stops the apply at the next step (`check_failed`), and a switch to `leave` stops the next prune (a switch to `caches_only` does not, since caches are still pruned under it). **The placed-session exit cleanup is an automatic path** (controller ruling in the Task 8 review, recorded as a session decision): when a session Watchtower put in a worktree has its agent exit, the Desktop's cleanup of that worktree follows the mode. It runs `workbench cleanup --session N --automatic` (plan, then `--apply --item …`; `Request.Automatic`, `automatic()` = `keepWorktrees || Automatic`), and each of the two runs reads the mode again, so the apply's read wins. `--automatic` is refused with `--sweep` ("--automatic is a session's cleanup: the owner's sweep ignores the cleanup mode") and with `--apply` without `--item` ("--automatic --apply applies only named items: pass --item"). Under `caches_only` and `leave` the worktree is kept as `cleanup_setting` and its branch as `checked_out` (the branch's worktree stays); an unreadable setting fails closed. Every other Desktop delete, the phone's close and the Clean Up screen stay mode-blind.
- **Cache folders.** A git-ignored path is not work only inside a real directory that is one of:
  - a built-in W10 name (`Pods`, `.swiftpm`, root `build/`, unchanged; it only stops keeping the worktree, and the prune never deletes it unless it is also an enabled kind or an added row);
  - an enabled kind of `cacheKinds` (`.build` and DerivedData as before; `node_modules`, `target` (Rust or Maven), `.next`, `.venv`, `.pytest_cache`, `.gradle`, `build` only beside their marker file in the same parent);
  - a folder in `workbench_cache_folders` at its exact relative path, reached through real directories only.

  A kind the owner switched off is work, except the built-in root `build/`, which is a cache whatever the `build` kind's switch (`ignoredJudge.cacheAt`). So is an added path whose last element is a kind the owner switched off (the off wins over the added row, in W10 and the prune; `CacheSet.isAdded`). A folder counts as added only at its exact spelling (`CacheSet.isAdded`, `slices.Contains`), while the table's `path` is `COLLATE NOCASE`, so two spellings differing in case are one row and only the stored one matches. The build prune deletes the enabled kinds and the added folders under every rule above (fresh re-check, ignored-only `ls-files`, no foreign `.git`, no worktree inside, trash and marker; the foreign `.git` and protected-name scan runs again right before each folder's delete). An added folder is also kept when it holds `.git`, `.superpowers`, `.watchtower` or `.env*` anywhere inside. An added path must be relative, inside the worktree, and free of protected elements. When it is added it must be ignored in one of the workbench's git folders and tracked in none. The owner adds through the CLI or Desktop, and an agent through `set_cache_folder`, which cannot change the mode or a detected kind and removes only rows an agent added.
- **Guards.** Every existing PROJ-18 guard is unchanged and no fixture flipped. New in `internal/sessioncleanup/cachefolders_engine_test.go`: `TestProj18_ActivityInANewKindKeepsTheWorktreeBusy`, `TestProj18_AddedFolderGitTracksIsKept`, `TestProj18_AddedFolderHoldingAPlanLedgerIsKept`, `TestProj18_AddedFolderIsACacheOnlyAtItsPath`, `TestProj18_AddedFolderOfATrashLikeNameIsNeverMoved`, `TestProj18_AddedFolderOfDerivedDataContentHoldingAnEnvKeepsTheWorktree`, `TestProj18_AddedFolderThroughASymlinkIsNotTouched`, `TestProj18_BuildInANewKindKeepsItsFolder`, `TestProj18_BuildStartedDuringThePruneOfANewKindStops`, `TestProj18_DetectedKindBesideItsMarkerIsACache`, `TestProj18_DistIsNotACacheUnlessDeclared`, `TestProj18_GitDirectlyInAManagedFolderKeepsTheFind`, `TestProj18_InterruptedPruneOfANewKindIsFinishedLater`, `TestProj18_KindWithoutItsMarkerKeepsTheWorktree`, `TestProj18_KindWithoutItsMarkerSurvivesThePrune`, `TestProj18_ListChangeIsSeenByTheNextRecheck`, `TestProj18_ProtectedNameInANewKindKeepsIt`, `TestProj18_ProtectedNameInAPackageCloneOfARenamedDerivedDataKeepsIt`, `TestProj18_PruneDropsEveryDetectedKind`, `TestProj18_RecentWriteUnderTargetArtifactsIsActivity`, `TestProj18_SettingsReadFailureFailsTheExplicitApply`, `TestProj18_SwitchedOffKindKeepsTheWorktreeAndItsFolder`, `TestProj18_SwitchedOffKindWithDerivedDataContentIsWork`, `TestProj18_TargetOfDerivedDataContentHoldingAnEnvIsKeptByThePrune`, `TestProj18_TrackedFileUnderAnotherCaseKeepsTheFolder`, `TestProj18_TrackedKindFolderIsNoCacheForItsIgnoredFile`, `TestProj18_TrashOfARemovedRowIsStillFinished`, `TestProj18_UndeclaredJunkFolderKeepsTheWorktreeUntilDeclared`, `TestProj18_UnreadableEntryInAGuardedScanIsACheckFailure`, `TestProj18_AddedPathOfASwitchedOffKindIsWork`, `TestProj18_ProtectedFileAppearingBeforeThePruneKeepsTheFolder`. New in `internal/sessioncleanup/mode_test.go`: `TestProj18_ApplyCloseIgnoresTheMode`, `TestProj18_CachesOnlyKeepsAMergedBranch`, `TestProj18_CachesOnlyKeepsAMergedWorktreeAndDropsItsCaches`, `TestProj18_ExplicitDeleteIgnoresTheMode`, `TestProj18_GoneOwnerWorkbenchFallsBackToTheRepository`, `TestProj18_IncompleteDiscoveryLeavesTheRepositoryAlone`, `TestProj18_LeaveEverythingSkipsTheRepositoryPass`, `TestProj18_LeaveEverythingSkipsTheSessionPass`, `TestProj18_LeaveOverTheWindowIsCleanedByTheRepositoryPass`, `TestProj18_ModeChangedMidApplyStopsTheNextPrune`, `TestProj18_ModeChangedMidApplyStopsTheNextStep`, `TestProj18_OtherRepositoryPlaceholderReadsNoSettings`, `TestProj18_OwnedWorktreeFollowsItsSessionsWorkbench`, `TestProj18_OwnerReadFailureUsesNoSettings`, `TestProj18_OwnersInTwoWorkbenchesTakeTheStrictest`, `TestProj18_PendingBranchesWaitOutsideRemoveMerged`, `TestProj18_RemovedWorktreesBranchFollowsItsOwnerWorkbench`, `TestProj18_SettingsReadFailureRemovesNothing`, `TestProj18_SettingsUnreadableMidPruneHalts`, `TestProj18_SweepIgnoresTheMode`, `TestProj18_SweepJudgesAWorktreeByItsOwnersWorkbench`, `TestProj18_SweepUnownedWorktreeFollowsTheOwnersWorkbenches`, `TestProj18_UnownedWorktreeTakesTheStrictestMode`, `TestProj18_UnownedWorktreeUsesTheUnionOfLists`. New for the exit cleanup, in `internal/sessioncleanup/mode_test.go`: `TestProj18_PlacedExitCleanupFollowsTheMode`, `TestProj18_PlacedCleanupWithoutAutomaticIgnoresTheMode`, `TestProj18_PlacedExitApplyRereadsTheMode`, `TestProj18_PlacedApplyFailsClosedOnUnreadableSettings`; in `cmd/workbench_cleanup_auto_test.go`: `TestProj18_CleanupAutomaticFlag`; in Swift, `SessionCleanupCenterTests.testAutomaticCleanupArgumentsCarryTheFlag` and `WorkbenchesViewModelPlacedCleanupTests.testPlacedExitCleanupIsAutomatic`. Also `TestReasonCodesFixture` and `TestCloseOutcomeGroupsCoverEveryReasonCode` now hold `cleanup_setting`; the reason reads "kept by this workbench's cleanup setting" in Go and Swift. Implementation notes: the cache-folder add runs its insert and read-back in one short write transaction (a same-path race showed the single autocommit pair loses the row to a concurrent remove), `workbench_cache_folders.path` is `COLLATE NOCASE`, and a stop during the cache prune keeps the prune's own reason and `BuildError` rather than `check_failed`.

*2026-12-22 amendment (board #2999, **owner decisions in asks #2922 and #2928**, spec `docs/superpowers/specs/2026-12-22-stop-and-clean-up-design.md`: the owner may stop what holds a deleted session's worktrees; looser for signalling, for processes the owner confirmed only):* every removal above still passes every catch, re-checked right before it.
- **Confirmed processes.** Besides orphans, the cleanup signals a process inside the session's worktrees only when the owner confirmed that process in the app, only with SIGTERM (for a shell also SIGHUP), and never one it can tell belongs to an unfinished session. Automatic, sweep and phone runs never do. The command takes the confirmation as `--stop-process` keys on the apply of one session and refuses it when `WATCHTOWER_TERMINAL_SESSION_ID` is set, for a sweep and for an automatic run; it cannot tell a key the app confirmed from one passed by any process without that variable. This amendment overrides the older orphan-only and SIGTERM-only wording for confirmed processes only. Each confirmed process gets that signal once and never SIGKILL; all of them share one 5 s wait, and one that is still there is reported and its worktree stays. Also never signalled: another workspace's, another user's, Watchtower's, one whose folder cannot be read, or whose session cannot be read or matched to one of this workbench (a leftover, below, is the exception), and any holder in a worktree that one of those, or an unfinished session, keeps. A holder that started a process of an unfinished session, or of another workspace's run, is refused too. A process whose environment macOS hides all the way up to pid 1 (it may still have a running, hidden parent) is offered as a leftover, marked as of unknown owner.
- **The stop makes no orphan to signal.** In a run with a stop, only processes that already were orphans at the stop's own evaluation may be signalled as orphans; a program the stop itself orphaned is never signalled and keeps its worktree. A process that evaluation found holding any of the session's worktrees (a **Will not stop** one, or one the owner did not confirm) is not signalled as an orphan of another of them either: both worktrees stay. A run without a stop is unchanged.
- **Live session.** A session whose process was stopped stops counting as live only when it is ended on a fresh read and no process is its own. A process whose session cannot be read keeps a stopped session live only when it descends from one of that session's processes; being new does not count.
- **Owner read again.** The key's owning session is read again right before each signal; an unfinished one is not signalled. A failed re-read there fails that key only. A failed read of the process scan, the database or a session host before the first signal, or a git failure that stops the evaluation (a failed default-branch lookup does not end the run; branches are kept, and so is a worktree whose HEAD is on no remote ref), ends the run with nothing signalled. A process whose environment read fails is only refused, and its worktree stays; an environment macOS hides is passed over and can end as a stoppable leftover.
- **Known limits.** A program whose session cannot be read, reparented away from the stopped session's processes and working outside the worktree, is not noticed. The read before a signal checks the key's own session only, not a descendant's or that of a session that guards the worktree.
- **Guards.** No existing PROJ-18 guard is weakened or renamed. New in `cmd/workbench_cleanup_processes_test.go`: `TestProj18_StopFlagsAreTheOwnersOnly`, `TestProj18_ProcessListingSignalsNothing`, `TestProj18_StoppedLegacyHostSessionIsNotLive`. New in `internal/sessioncleanup/holders_test.go`: `TestProj18_HolderSessionFromHostRun`, `TestProj18_HolderSessionFromAncestors`, `TestProj18_OtherWorkspacesSessionIsNotStoppable`, `TestProj18_UnreadableHolderIsNotStoppable`, `TestProj18_LeftoverIsOfferedAsUnknown`, `TestProj18_BrokenAncestryIsUnknown`, `TestProj18_SilentSessionHostSignalsNothing`, `TestProj18_HoldersThatAreNeverStopped`, `TestProj18_NothingStoppableInAKeptWorktree`, `TestProj18_SilentUnfinishedSessionStillGuardsItsWorktree`, `TestProj18_LeftoverBesideUnfinishedSessionIsNotStoppable`, `TestProj18_HolderOfTwoWorktrees`, `TestProj18_HostOfAnotherWorkspaceIsNotStoppable`, `TestProj18_GuardOfEveryWorktreeAHolderIsIn`. New in `internal/sessioncleanup/stop_test.go`: `TestProj18_ShellGetsHangupOthersTerm`, `TestProj18_OrphanGetsOneTerm`, `TestProj18_OnlyConfirmedHoldersAreSignalled`, `TestProj18_ReusedPidIsNotSignalled`, `TestProj18_GoneBeforeItsSignalIsExited`, `TestProj18_FailedSignalDoesNotStopTheRest`, `TestProj18_ReopenedSessionsProcessIsRefused`, `TestProj18_HostGoneAfterListingRechecksOwner`, `TestProj18_SurvivorKeepsOnlyItsWorktree`, `TestProj18_StopNeverRemovesUnsavedWork`, `TestProj18_StoppedFinishedSessionIsNotLive`, `TestProj18_FailedReadSignalsNothing`, `TestProj18_CancelledStopRemovesNothing`, `TestProj18_StopMakesNoOrphanToSignal` (also a refused holder, a holder not confirmed and a program without a key), `TestProj18_RefusedThenEndedAsOrphanIsExited`, `TestProj18_ReopenedBeforeTheSignalIsRefused`, `TestProj18_MalformedKeySignalsNothing`.

## PROJ-19 — board columns never contradict the status

**Status:** Enforced (Go and Desktop — one implementation, in SQLite; owner approved: spec review ask #209, plan ask #211, decisions ask #202; spec `docs/superpowers/specs/2026-10-16-workbench-board-columns-design.md` §8; amended 2026-12-25 for the `blocked` field, owner approved in ask #1408, spec `docs/superpowers/specs/2026-12-25-watchman-fewer-handoffs-design.md`)

**Observable:** A workbench may define board columns (migration `00126`: `workbench_board_columns`, `targets.board_column_id`, `projects.board_hidden_statuses`). A target's column is always one of its own workbench and of its current status: SQLite triggers refuse a column of another workbench or another status (`board column does not match the target`) for every writer, and a status or workbench change clears a column that no longer fits (the target then sits in the first column of its status). A move between two columns of one status writes only the column: progress is kept and no status-history row is written (PROJ-06 is not touched); a move that changes the status writes status and column in one statement. A status cannot be hidden and have columns at once. The agent may move a card with `update_target column` (and, as before, `status`), but a hidden `in_review` or `blocked` is refused on the workbench MCP surface with a text that says what to do instead; the owner's writers (CLI, Desktop) and the system writers are not refused. An agent's move to `blocked`, by status or by a column of it, needs the `blocked` field of `update_target` (who can unblock the target and by which step) in the same call, or it is refused with what is missing; where `blocked` is turned off, the field is accepted with another status instead. A status change empties it; `blocked: null` empties it alone or beside `status` or `column`, changes nothing beside other fields only, and is refused on a target that stays `blocked`. A circle of waits is refused, one through the awaited target's open sub-targets included. With no columns defined and nothing hidden, every agent-facing text (the brief, `workbench_board`, `get_target`, `workbench_info`, the skill's behaviour) and the Desktop board are as before: `column`, `columns` and `hidden_statuses` appear only when defined.

**Why locked:** Owner decision (board #267): the owner lays out the board with their own column names, and the agent and the owner both move cards. If a column could disagree with the status, the board would show a card as "Review" while PROJ-05's parent rollup, PROJ-06's history and the drift check (PROJ-07) read it as `todo`. The categories stay the contract; the column is only a name and a place inside one.

**Test guards:**
- `internal/db/proj19_board_columns_test.go` — `TestProj19_ColumnMustMatchStatusAndWorkbench`, `TestProj19_StatusChangeClearsForeignColumn`, `TestProj19_StatusAndColumnInOneStatement`, `TestProj19_ColumnMoveWritesNoHistory`, `TestProj19_SameStatusColumnMoveKeepsProgress`, `TestProj19_DeletedColumnFallsBack`, `TestProj19_SnoozeClearsColumn`
- `internal/tools/workbench_columns_test.go::TestProj19_NoDefinitionAgentOutputsUnchanged` (outputs byte-identical without a definition); the hidden-status refusal texts in the same file
- `internal/tools/workbench_blocked_test.go::TestProj19_BlockedNeedsAStep` (`blocked` without the field, by status and by column, is refused and nothing is written; the field with another status only where `blocked` is turned off)
- `cmd/workbench_brief_columns_test.go` — `TestBriefColumns_NoneLeavesBriefUnchanged`, `TestBriefColumns_MaximalRulesStayWithinTheBrief` (the section stays within its 1000-character budget)
- `WatchtowerDesktop/Tests/Core/BoardColumnLayoutTests.swift::testEmptyDefinitionIsTodaysColumns` (an empty definition lays the board out as before), with `testHiddenEmptyStatusIsSkipped`, `testHiddenStatusWithCardsStillShows`
- `internal/db/proj_owner_writes_test.go` — the same four over the Go owner writer behind `targets.set_column` (`SetTargetColumnOwnerTx`), same names and assertions: `TestProj19_MoveToColumnWritesStatusAndColumnOnce`, `TestProj19_MoveBetweenColumnsOfOneStatusWritesNoHistory`, `TestProj19_MoveWithinOneStatusKeepsProgress`, `TestProj19_MismatchedColumnIsRefusedByTheTrigger`; the refusal answers `unsupported` with the trigger's words (`screen_writes.json` `targets_set_column_mismatch`)
- `WatchtowerDesktop/Tests/Core/BoardColumnsDraftTests.swift::testDraftRejectsHideWithColumns`
- `internal/hub/slices/sources/target_test.go::TestColumnOnlyWithDefinition` (the slice carries `column` only with a definition; Go twin of the deleted Swift `WorkbenchTargetSliceTests.testColumnOnlyWithDefinition`)
- `WatchtowerKit/Tests/WatchtowerKitTests/WorkbenchTargetTests.swift::testDecodesWithAndWithoutColumn`
- `WatchtowerMobile/Tests/BoardModelTests.swift::testRowShowsColumnTitle`

**P5 note (Automations):** any future agent-facing writer of a workbench target's status (an automation tool, a new MCP tool) must call `hiddenStatusRefusal` (`internal/tools/workbench_columns.go`) for a hidden status, exactly as `update_target` does.

**Locked since:** 2026-10-16

## PROJ-20 — a hosted session survives an update and is adopted without a relaunch

**Status:** Enforced (Go and Desktop; board #496, spec `docs/superpowers/specs/2026-10-17-workbench-sessions-survive-restart-design.md`; owner decisions in asks #246 (an update must keep the agent's turn, its subagents and its background processes) and #247 (an update keeps without asking; a plain quit with live sessions asks Keep or Stop))

**Observable:** A workbench terminal session runs in a detached `watchtower session-host` process that owns its PTY (`internal/sessionhost`); the app is a client. On Linux (Go hub phase 2, ask #827) the host's socket is in a per-user private folder (`/run/user/<uid>` when it is the uid's own 0700 folder, else `<data root>/.run`, 0700), never the shared temp folder, and the daemon starts the host as its own transient systemd user unit `watchtower-session-host`, so a restart of the daemon's unit keeps every session. **On darwin (board #3134, ask #2687)** the host's socket is in the per-user temp folder `confstr(_CS_DARWIN_USER_TEMP_DIR)` names (`/var/folders/…/T/`), never TMPDIR, in Go (`sessionhost.DefaultSocket`) and the Desktop (`SessionHostPaths.hostSocketPath`) alike, so a CLI inside an agent session (which has no TMPDIR) reaches the app's own host and never starts a second one; `/tmp` only when that folder cannot be read; `WATCHTOWER_SESSION_HOST_SOCKET` still overrides it. **Earlier hosts:** a host started by an earlier build may still serve `/tmp`'s socket or the process TMPDIR's (`sessionhost.LegacySockets`, `SessionHostPaths.legacySocketPaths`: never the primary, none under the override, none off darwin). Every reader that decides whether a row has a live run also asks it — the Desktop's relaunch gate, Start fresh, the pane's and a close's stop of other runs, and placement; Go's `session start` (open and finish), its stop, the hub's session port (live, runs, stop), placement, the merge and folder-remove live counts, and `workbench cleanup`'s live sessions. Such a host is only dialled, never started: no socket file, a path that is not ours on both ends (the path itself and, through a symlink, the socket it leads to), a path that does not resolve (a dangling link, a link loop, a link through a plain file), or a file nothing listens on, is no run (a path that cannot be read otherwise is a host that does not answer) (two spellings of one folder, `/tmp` and `/private/tmp`, are one host); a live run of this workspace there is **refused, not adopted** — a relaunch starts nothing and says "This session still runs in an earlier session host (<socket>); stop it there or Start fresh." — Start fresh and the stop paths stop it there (by its pid, then forgotten there; the pane's bar goes only once that host no longer lists it live), a launch number the hub's port read there is tagged with that host so a stop of it reaches only that host's run (never a primary or other earlier host's run with the same number; never after the port is closed), cleanup counts it live, and placement counts its row in the folder; a host there that listens but does not answer (bounded: 3 s in Go, the client's connect and reply timeouts in the Desktop; a Go stop there at most twice that plus the 10 s exit wait) launches, stops and removes nothing — it is asked before any run stops, the app's own run included — with the reason naming its socket, and placement counts the folder taken. Closing the app's connection, an update's quit, **Keep Sessions and Quit** and an app crash signal nothing: the agent, its subagents and its background processes keep running. At the next launch the app lists the host's sessions and, for each running run of this workspace whose row still exists, shows the live terminal in `.running` state with the current screen replayed — without `--resume`, without a new process and without a second run for the row. An update (`UpdateService.relaunch`) and a macOS log-out, restart or shutdown never ask about sessions and detach (a running recording or unsent ask answers still prompt); a plain quit with at least one live hosted session asks **Keep Sessions and Quit** / **Stop Sessions and Quit** / **Cancel**, and Stop (and **Reset All Data**) signals every session's process group SIGHUP, then SIGKILL after 3 s. A run belongs to the workspace whose `scope` (SHA-256 of its database path) it carries: another workspace's runs are never adopted, stopped, forgotten or reported. A run whose row was deleted while the app was away is stopped, never left running; a run that exited while the app was away is attached so its last output shows, then reported once as a natural exit (PROJ-18 cleanup applies). **A lost connection is not an exit (board #1086, ask #657):** a run whose connection to the host drops after the host reported it (the host drops a reader that falls behind, e.g. under swap) stays `.running` and shows "Disconnected from the session host — reconnecting…" with **Reconnect** and no Restart; the app asks the host again (pauses 0.5 s doubling to 10 s, kept growing when a reattach drops again within 30 s) and reattaches after any number of drops; it reports an exit only when the host lists the run exited (its code) or no longer lists it, and after 5 minutes without an answer, or the same refusal of a reattach three times, it stops retrying with the last reason on the bar and waits for Reconnect — never an exit. Closing a disconnected session stops its run with the host's `Stop` naming its run and launch, then forgets it once the host lists it ended; the app signals a disconnected run's pid only while the host lists that run running with that pid. **A relaunch never starts a second agent beside a live one:** opening a stopped session (Restart, any non-fresh open) first lists the host and attaches the newest live run of the row instead of launching; a host that does not answer (a client exists but no host replies) launches nothing and the page says "Could not ask the session host whether this session still runs, so nothing was started: …"; Start fresh first stops every live run of the row in the host, or starts nothing. **A row's other live runs:** at launch the newest live run of an existing row is adopted and every other live run of that row is never signalled by the reattach; it is kept as the row's other run (it counts as live, so PROJ-18 cleanup refuses), the pane says "Another run of this session is still running in the session host." with **Stop** (stops those runs, never the shown one), and closing the session, Stop Sessions and Quit, Reset All Data, Delete and Start fresh stop them (each stays tracked until its stop is done; one the host cannot be asked about stays tracked and live, its session still known to its workbench's delete and the live-agent checks, and counted by the quit so a plain quit still offers **Keep Sessions and Quit**); an update's quit leaves them running. When the host cannot be reached or started, a new session does not open and the pane shows the reason ("[Watchtower] the session host is not running" / "[Watchtower] could not reach the session host: …"), and an existing one is not opened (the page error above); no session ever runs outside the host. A host lost while the app runs is started again by the next launch; if that fails the launch ends with that reason in the pane. Every build shares one host (the socket is derived from the literal bundle id `com.watchtower.desktop`): a second app instance (a dev build) on the same workspace contends for the same runs, and the pane that loses one says "Another Watchtower window took this session over." without reattaching or reporting an exit. The host exits 60 s after its last session is forgotten and no connection is attached to one (the app's control connection does not keep it alive), so an update's new host binary takes over then. Protocol v2 (Go hub, **ask #807**): the host also takes `List`, `InputTo`, `Deliver` (PROJ-12), `PromptHint` and `Stop` on a connection that never binds to a session, so the Go hub reads, types into and stops a run without taking it over from the app's window; every launch of a row gets the next value of a per-row launch counter the host never resets, and `InputTo`, `Deliver` and `Stop` name the run and launch they mean, so bytes or a Stop never reach a later launch of the same row; a requested Stop's exit says `requested` (no PROJ-18 cleanup), a natural exit does not; a v2 client refuses a v1 host and never replaces it, and a v2 host still answers v1 clients. **While the app is open (board #1473, ask #1549)** it also adopts, within a few seconds and without a click, a live run it did not start (a sub-session, a woken session) — only one of this workspace that no client shows (`List`'s `attached`; from a host older than that field, only a sub-session's), of a row that is not being started, started fresh, deleted or restarted here and has no other live run kept for the owner; it launches, focuses and places nothing.

**One-time exception (Go hub phase 3, owner, asks #813, #814; spec `docs/superpowers/specs/2026-10-31-go-hub-design.md` §8 p. 4b):** at the first launch of the Go-hub release, the Desktop replaces a v1 host that still runs sessions, once. It shows "Running sessions restart once with this update; their conversations continue" with **Continue**, and nothing is touched until Continue is pressed (a quit leaves the old host and its sessions; the notice comes back). After Continue, every scope's runs are written to `<app support>/Watchtower/session-host-restart.json` before any is stopped. Each run is then stopped as Stop Sessions stops it: dropped from the app first and then signalled, so its exit is never a natural one and no PROJ-18 cleanup runs. The old host gets SIGTERM only after a fresh Hello confirms its pid, and a v2 host starts. Each listed row of the open workspace then relaunches with resume; other workspaces' rows relaunch at their own launch. A row with no conversation ends in the resume-failure state and is never started fresh on its own. While the list holds a row, the launch's reattach never adopts that row's exited run and never adopts its run on the v1 host. A list that cannot be read is kept, and nothing is stopped until the owner presses Retry or Set Aside. From then on, every update keeps sessions as above.

**Why locked:** Owner decision (#246/#247): losing a running agent turn, its subagents and its dev servers or builds on every update is the pain this removes. The contract fails in two directions: a detach that signals kills the work; an adoption that relaunches (`--resume`) or stops the wrong run (another workspace's, since row ids are per database) starts a second agent on one transcript or kills someone's work.

**Test guards:**
- `internal/sessionhost/server_test.go::TestSessionHost20_SessionSurvivesClientDisconnect`
- Protocol v2 (Go hub, **ask #807**): `internal/sessionhost/v2_test.go::TestInputToNeverAttaches`, `internal/sessionhost/v2_test.go::TestListIsNonAttaching`, `internal/sessionhost/deliver_test.go::TestDeliverNeverAttaches`, `internal/sessionhost/v2_test.go::TestInputToWrongRunOrLaunchIsRefused`, `internal/sessionhost/v2_test.go::TestStopWrongLaunchIsRefused`, `internal/sessionhost/v2_test.go::TestLaunchCounterSurvivesClientReconnect`, `internal/sessionhost/v2_test.go::TestRequestedStopExitCarriesRequested`, `internal/sessionhost/v2_test.go::TestNaturalExitHasNoRequested`, `internal/sessionhost/v2_test.go::TestHelloAcceptsV1AndV2AnswersV2`, `internal/sessionhost/client_test.go::TestClientRefusesV1Host`, `internal/sessionhost/client_test.go::TestEnsureNeverReplacesAV1Host`; supporting: `internal/sessionhost/v2_test.go::TestHelloBelowMinimumVersionCloses`, `internal/sessionhost/v2_test.go::TestStopDuringDrainKeepsTheExitNatural`, `internal/sessionhost/v2_test.go::TestStopSignalFailureLeavesRequestedUnset`, `internal/sessionhost/prompt_test.go::TestInputToDoesNotCreateADraft`
- `WatchtowerDesktop/Tests/TerminalCenterReattachTests.swift::testProj20_ReattachAdoptsRunningSessionWithoutRelaunch`
- `WatchtowerDesktop/Tests/TrayAppDelegateTests.swift::testProj20_UpdateQuitDetachesHostedSessions`
- supporting, runs started outside the open app (board #1473): `WatchtowerDesktop/Tests/OutsideRunsTests.swift` (`testASubSessionGoesLiveWithoutAClick`, `testAnAdoptedChildCountsForItsParent`, `testAWokenSessionIsAdoptedByTheLoop`, `testRunsThatAreNotOursToTakeAreLeftAlone`, `testAnOlderHostGivesOnlySubSessions`), `internal/sessionhost/v2_test.go::TestListTellsWhetherAClientShowsTheRun`
- supporting: `internal/sessionhost/server_test.go` (`TestServer_HostedChildKeepsDefaultSighup`, `TestServer_ScopeRoundTrips`, `TestServer_AttachExitedSession`, `TestServer_AttachTakesOver`, `TestServer_IdleExitIgnoresUnboundConnection`, `TestServer_ExitWhileAttachedIsKeptUntilForget`); `WatchtowerDesktop/Tests/TerminalCenterReattachTests.swift` (`testReattachIgnoresAnotherWorkspacesRuns`, `testReattachStopsSessionWhoseRowIsGone`, `testReattachReportsExitOnceAndForgets`, `testReattachIgnoresListFailure`, `testStartHostReattachWaitsForTheConnection`); `WatchtowerDesktop/Tests/TrayAppDelegateTests.swift` (`testSystemLogoutNeverPrompts`, `testStoppingSessionsQuitNeverOffersKeep`); `WatchtowerDesktop/Tests/TerminalCenterTests.swift` (`testDetachAllNeverSignals`, `testProj20_NoSessionHostOpensNoSessionAndShowsTheReason`, `testStartWithoutASessionHostClientOpensNothing`); `WatchtowerDesktop/Tests/HostedTerminalSessionTests.swift` (incl. `testATakenOverRunIsNeitherReattachedNorReported`)
- supporting, the darwin host folder and earlier hosts (board #3134, ask #2687): `internal/sessionhost/paths_test.go` (`TestSocketDirDarwinIsThePerUserFolderNotTMPDIR`, `TestPathsFixture` with its `host_dir` and `legacy` cases), `internal/sessionhost/tempdir_test.go::TestDefaultSocketIgnoresTMPDIRDarwin`, `internal/sessionhost/legacy_test.go` (`TestLegacySocketsOnlyOnDarwinWithoutTheOverride`, `TestLegacyLiveListsTheScopesLiveRuns`, `TestLegacyLiveWithoutASocketFileIsNone`, `TestLegacyLiveOnAStaleSocketIsNone`, `TestLegacyLiveOnAHungHostIsAnErrorWithinTheBound`, `TestLegacyLiveOnAHostDyingMidHandshakeIsAnError`, `TestLegacyLiveAfterTheHostIsGoneIsNone`, `TestScopeLiveRowsCountsBothHosts`, `TestLegacyLiveOnAnotherUsersSocketIsNone`, `TestLegacySocketsResolveFolderSymlinks`, `TestLegacyLiveOnAnUnresolvableLinkIsNone`, `TestLegacyLiveFollowsOurOwnLink`, `TestOwnedOnBothEnds`), `internal/sessionstart/legacy_test.go` (`TestOpenExistingRefusesARunLiveInTheEarlierHost`, `TestOpenExistingWithoutALiveEarlierHostResumes`, `TestOpenExistingWithAHungEarlierHostLaunchesNothing`, `TestFinishOfARowLiveInTheEarlierHostIsAlreadyLaunched`, `TestStopStopsTheRunInTheEarlierHost`, `TestStopWithAHungEarlierHostIsAnError`, `TestStopWithAHungEarlierHostLeavesThePrimaryRun`, `TestRunsWithAFailingPrimaryIsAnErrorEvenWithEarlierRuns`, `TestDepsOnTheDefaultSocketAskItsEarlierHosts`, `TestPortSeesAndStopsTheEarlierHostsRun`, `TestStopLaunchOfAnEarlierRunNeverStopsAPrimaryRunWithItsNumber`, `TestStopLaunchOfAnEarlierRunStopsItInItsOwnHostOnly`, `TestStopLaunchAfterCloseStopsNoEarlierRun`, `TestPortStopStopsTheEarlierHostsRun`, `TestRunsWithoutThePrimaryHost`, `TestPlacementCountsTheEarlierHostsRun`, `TestPlacementWithAHungEarlierHostTakesAWorktree`, `TestPlacementWithoutAnEarlierHostUsesTheFolder`), `cmd/workbench_cleanup_test.go::TestCleanupCmd_ALegacyHostLiveRunCountsAsLive`; `WatchtowerDesktop/Tests/Core/SessionHostPathsFixtureTests.swift` (`testHostSocketIsInThePerUserTempFolder`, `testSocketListens`, `testLegacySocketsResolveFolderSymlinks`, the fixture's `host_dir` and `legacy` cases), `WatchtowerDesktop/Tests/TerminalCenterReattachTests.swift` (`testARunInAnEarlierHostRefusesTheRelaunch`, `testWithoutAnEarlierHostTheRelaunchIsUnchanged`, `testAnEarlierHostsEndedOrOtherWorkspaceRunsDoNotBlock`, `testAnEarlierHostThatDoesNotAnswerLaunchesNothing`, `testAnEarlierHostGoneWhileAskedIsNoHost`, `testStartFreshStopsTheRunInTheEarlierHost`, `testStartFreshWithAnEarlierHostThatDoesNotAnswerStartsNothing`, `testStartFreshWithAnEarlierHostThatDoesNotAnswerKeepsTheShownRun`, `testThePanesStopEndsTheEarlierRunAndItsBar`, `testAnEarlierRunStillListedAfterTheStopKeepsTheBar`), `WatchtowerDesktop/Tests/WorkbenchesViewModelPlacementTests.swift` (`testARunInAnEarlierHostOccupiesTheFolder`, `testAnEarlierHostThatDoesNotAnswerCountsTheFolderTaken`, `testWithoutAnEarlierHostTheFolderIsFree`)
- supporting, a lost connection is not an exit (board #1086, ask #657): `WatchtowerDesktop/Tests/HostedTerminalSessionTests.swift` (`testADroppedRunStillRunningIsReattached`, `testTwoDropsInOneRunBothReattach`, `testAReattachDroppedBeforeAttachedIsRetried`, `testTheRetryPauseResetsAfterAttached`, `testAQuickRedropKeepsThePause`, `testAListFailureIsDisconnectedNotAnExitAndReconnectReattaches`, `testARefusedReattachLooksTheRunUpAgain`, `testARepeatedRefusalStopsTheRetriesWithTheMessage`, `testAHostThatCannotBeStartedIsNotAnExit`, `testStoppingADisconnectedRunUsesTheHostsStopAndForgetsIt`, `testADisconnectedRunsPidIsSignalledOnlyWhenTheHostVouchesForIt`, `testDetachingADisconnectedRunStopsReconnectingAndForgetsIt`); `WatchtowerDesktop/Tests/TerminalCenterReattachTests.swift` (`testReattachAdoptsTheNewestOfSeveralRunsAndLeavesTheOlderRunning`, `testHostedRunOfARowRunningHereIsLeftRunning`, `testDetachAllLeavesTheOtherRunRunning`, `testRestartAttachesToALiveRunInsteadOfLaunching`, `testRestartWithoutALiveRunLaunches`, `testRestartWhenTheHostCannotListLaunchesNothing`, `testADisconnectedRunStaysRunningAndReconnects`, `testClosingADisconnectedRunStopsItThroughTheHostAndForgetsIt`, `testClosingAllDuringAReconnectIsNeverANaturalExitLater`, `testAnExitDuringAnOutageClearsTheDisconnectedBar`, `testStartFreshStopsALiveHostRunFirst`, `testStartFreshWhenTheHostCannotListStartsNothing`, `testAHostThatDoesNotAnswerIsUnknownButNoClientIsNone`, `testABackgroundOpenThatCannotAskTheHostFails`, `testARestartAdoptionFocusesOnlyTheLatestSwitch`, `testACloseThatCannotStopTheOtherRunKeepsIt`, `testTheOtherRunStaysTrackedUntilItsStopIsDone`, `testARelaunchFocusesOnlyTheLatestSwitch`, `testAFailedCloseKeepsTheRowForTheWorkbenchDeleteAndTheLiveChecks`, `testStartFreshTracksTheRunsItStopsUntilTheyAreDone`, `testAnOtherRunAloneCountsForTheQuit`)
- supporting, the one-time v1-host restart (asks #813, #814): `WatchtowerDesktop/Tests/HostRestartStepTests.swift` (`testNothingHappensUntilContinue`, `testListIsWrittenBeforeAnyStop`, `testDropThenSignalSoNoCleanup`, `testACrashAfterAKillBeforeTheForgetNeverCleansUp`, `testARunStartedAfterStepOneIsListedAndStopped`, `testAnUnreadableListIsKeptUntilSetAside`, `testAnUnconfirmedOldHostPidIsNotSignalled`, `testNoConversationEndsInResumeFailure`, `testOtherLaunchFailureLeavesTheRowStoppedWithReason`, `testAnotherWorkspaceResumesItsRowsAtItsLaunch`); `WatchtowerDesktop/Tests/Core/HostRestartListTests.swift`

**Limits (accepted):** no survival across a Mac restart or log-out (the existing `--resume` is the path there); while the app is closed there are no state notices and the phone sees no updates (hooks still write to the database); the screen replay is approximate until the agent redraws; a dev build on the same workspace takes runs from the installed app's windows (last attach wins), and the losing window's row keeps reading running there with no Restart (opening it again starts nothing); a row's other run stopped by the pane's **Stop** is signalled by the pid the host lists for it at that moment; a row's other run that ends on its own keeps its bar until the next reattach or close; closing a disconnected session while the host can be reached for neither its Stop nor its list (and no other run of the row is known) signals nothing and forgets the row, and the run, if it still lives, is picked up by the next launch's reattach (adopted, or stopped as a stray when its row is gone); sessions launched by an older host carry an empty scope and every workspace treats them as its own.

**Locked since:** 2026-10-17

## PROJ-21 — a permission prompt is answered from the phone only by the owner's explicit Allow once or Deny, from a device allowed for it on the Mac, through the hook; the answer types nothing, allows one call, and never answers a prompt the Mac answered first

**Status:** Enforced (Go and Desktop; board #517, owner decisions in ask #263, spec approved in ask #265; spec `docs/superpowers/specs/2026-10-17-phone-permission-answers-design.md` §4–§7; amended 2026-10-19, ask #400: the Workchat card on the Mac answers through the same guarded compare-and-set, `decided_by = "Mac"`, no device grant; amended 2026-11-05, plan Task G7, owner approved in ask #514 / #519: decided by the session capability `permissionWait`, another agent refused `not_supported`; amended 2026-11-18: Watchman, the owner's twin, is a third decider of a session handed to it, `decided_by = 'watchman'`, owner approved in ask #1373; amended 2026-12-27 for computer-use dialogs drawn in the terminal, board #3700, owner approved in ask #3202)

**Observable:** A Claude Code permission prompt of a board `claude`
session is answered from the phone only through the synchronous
`PermissionRequest` command hook `<bin> workbench permission-wait
--workbench N` (matcher `*`, `timeout: 86400`), which `integrate claude-code
--workbench N`, `workbench resync` and Repair install with the state hooks
in Claude folders only (`integrate status --json` reports
`permission_wait`; a folder without it is offered Repair). The hook:
(1) without `WATCHTOWER_TERMINAL_SESSION_ID`, for another event, for a
`session_id` that is not the row's (a nested `claude -p`), for a row that is
not workbench N's live `claude` session, or with no readable config or
database, exits 0 at once with no stdout (a failure is one stderr line) —
the prompt stays on the Mac with no delay; (2) otherwise, in two short
writes under the hooks' 1 s busy budget (`db.OpenPermissionRequest`):
`SetTerminalAgentState`'s guarded update records the session's agent state
`approval` at the prompt's time, then one transaction closes any older
`pending` row of the session `answered_on_mac` (one prompt at a time per
session) and inserts a `pending` row in `permission_requests` (migration
`00130`: `tool_name`, a `summary` of at most 2000 runes — a Bash `command`
plus `\n# ` + `description` (the description reads as a shell comment), the
`file_path` (or `notebook_path`) of Edit/Write/NotebookEdit, a WebFetch
`url`, otherwise the compact JSON of `tool_input`; nothing else of
`tool_input` is stored — and `summary_clipped` = 1 when the summary was cut
at 2000 runes); a failure of either write is one stderr line and no
decision; (3) reads the row back every 1 s with reads only, and prints a
decision only for a phone's answer:
`allowed` → `{"hookSpecificOutput":{"hookEventName":"PermissionRequest",
"decision":{"behavior":"allow"}}}`, never with `updatedInput` or
`updatedPermissions` (the phone allows this one call, never a rule);
`denied` → `"behavior":"deny"` with the message `Denied from the owner's
phone.` and no `interrupt`. **A Mac answer wins:** when the session's
`agent_state_at` is at or past the row's `created_at` with a state other
than `approval` (the allowed tool's PostToolUse `working`, a Mac deny's
`waiting`), or the session finishes or leaves the board, the hook closes the
row `answered_on_mac` and prints nothing; a row closed by anything else (a
newer prompt, the Desktop's expiry) and a deleted row print nothing.
**A stopped hook closes its row:** SIGTERM (the hook's timeout, Claude Code
quitting) and three failed reads in a row (each one stderr line; a single
failed read is retried) close the row `expired` with a compare-and-set and
print nothing, so the phone never answers a prompt no hook reads. Every
exit is code 0.

On the Desktop hub, a `permission_answer` action (entity: the session;
`{request_id, behavior: allow|deny}`) decides the row only in this order:
the device is linked (the relay's device gate, PROJ-16 condition 0) → the
device's own `permissions_allowed` grant in `hubstate.db` (else
`device_not_allowed`), which the owner gives with the phone row's own
**Allow…** in Settings → Mobile after the confirmation "Allow "<name>" to
approve commands in Claude Code sessions?", or with its own switch on the
pairing sheet, saved by Link, with no separate confirmation: the switch says
what it gives ("Approves commands, one at a time"), starts off for a new
phone, and Link is the confirmation (added 2026-12-24, approved in ask
#3011), and takes back with **Revoke**
(the phone's "Answer permission prompts from this phone" toggle only stores
`permissions_requested`; turning it from on to off revokes); the typing
grant never implies it, and it never implies typing → the row is this
board `claude` session's (else `not_found`) and `pending` (else
`not_pending`, whose message says "Answered on your tower" for
`answered_on_mac` and "Too late — answer on your tower" for `expired`) →
**Deny only** for two kinds of request (owner decision, ask #268; the one
rule `PermissionAllowBlock` in `WatchtowerSync`, shared with the phone's
card): a `behavior: allow` is refused `answer_on_mac`, the row left
`pending` for the Mac, (a) when the summary was shortened (Go's
`summary_clipped`, or longer than the wire's 2000-grapheme cap: the owner
never saw all of it; message "Shortened — answer on your tower to allow"),
and (b) for an Edit, Write or NotebookEdit whose path has a `.claude`,
`.codex` or `.agents` component, lies under `.git/hooks`, is `.git/config`
or `.watchtower/workflow.md`, or whose file name is `.zshrc`, `.zshenv`,
`.zprofile`, `.zlogin`, `.bashrc`, `.bash_profile`, `.bash_login`,
`.profile`, `.mcp.json`, `.envrc` or `.gitconfig` (compared case-insensitively;
message "Changes Watchtower or shell settings — answer on your tower to
allow"); a deny always passes, and every other path keeps Allow once → the
session is live (else `session_not_running`) → one compare-and-set `UPDATE
permission_requests SET status, decided_at, decided_by WHERE id = ? AND
terminal_session_id = ? AND status = 'pending'`, so an answer that lost to
the Mac, the expiry or a second phone is `not_pending` and a late answer to
an older prompt never decides a newer one. The relay claims it `begun`
before the handler (`RelayProcessor.nonIdempotentKinds`): never held, never
retried, a replay after a hub crash is `outcome_unknown`. **Nothing is typed
for an answer:** the handler writes only that row; no phone action writes to
the terminal at Needs approval (PROJ-16).

A `session_interrupt` action (entity: the session) writes exactly one byte,
`0x1B` (Esc), through `TerminalCenter.sendInterrupt`, only in this order:
`typing_allowed` (the typing grant, else `device_not_allowed`) → a board
`claude` session (Codex sessions are never interrupted from the phone, else
`not_found`) → live (else `session_not_running`) → its resolved state is
Working or Agents working (never Running, Needs approval or an idle state;
else `not_working`) → the action is at most 120 s old when the hub handles
it (else `expired`, so an Esc never lands on a later turn the owner never
saw) → the session has no `pending` permission request (else `not_working`
with "A permission prompt may be open — answer it on your tower or with Deny":
Claude Code draws the prompt before the hook reports it). It is also
claimed `begun` before the handler, never held and never retried. The
phone offers **Interrupt** only on a live Claude session that shows
Working, with typing requested and allowed and no pending request.

The phone's card mirrors the Deny-only rule: a shortened or settings-path
request shows its note and **Deny** with no **Allow once**.

The Mac's Workchat card (#711) answers the same row through
`SessionControl.answerPermission` — the one compare-and-set above, with
`WorkchatModel`'s `decidedBy` `"Mac"` and no device grant (the owner is at
the Mac) — and the Deny-only blocks (`PermissionAllowBlock`) apply on the
card too: such a request shows its note, **Deny** and **Show in Terminal**;
a Workchat deny makes the hook print the message `Denied by the owner at
the Mac.` instead of the phone's.

**Allow** and **Deny** pressed on the Stream Deck go through the same `SessionControl.answerPermission` with `decidedBy` `"Mac"`, after the receiver's checks (AGENT-07).

The Desktop's expiry of `pending` rows (older than 86400 s, or of a
session that is not live) treats every session as live until the launch's
reattach of the session host's runs is done (`SessionLiveness.settled`,
`TerminalCenter.hostRunsSettled`), so a prompt of a session that survived
the restart (PROJ-20) is never expired for it.

**Amended 2026-11-05 (LLM transport independence, plan Task G7, S3/S4;
owner approved the contract change in ask #514, the plan in ask #519):**
`permission_answer` goes only to a board agent session whose capability row
has `permissionWait` (Go `sessionagent.Caps`, Swift `AgentSessionCaps`),
`session_interrupt` only to one whose row `takesInterrupt` (`permissionWait`
and `elicitation`: an Esc must not cancel a form the hooks never reported — G7 spike (c): a codex 0.159.2 MCP elicitation form shows "esc to cancel" in the terminal, fires no hook and leaves the row Working, so the phone's Esc would cancel it instead of interrupting the turn; kept refused for Codex by the owner's answer relayed for G7);
any other agent is refused `not_supported` with "<Agent> sessions can't answer this permission
from the phone yet. Answer it on your tower." (interrupt: "<Agent> sessions
can't be interrupted from the phone yet. Stop it on your tower."), never "no
longer exists" (a deleted session keeps `not_found`). Codex stays refused:
G7's spike on codex 0.159.2 showed its `PermissionRequest` hook can hold and
answer (`cmd/testdata/codex_hooks/spikes/permission_request_output_*.json`, the same
JSON Claude Code takes), but while it holds codex shows only "Running hook"
and no prompt in the terminal, so a permission-wait hook would take the
Mac's own answer away for the whole hold (`SPIKES.md` (b)); enabling it is an
owner decision. The guards `testAnAnswerForACodexSessionIsNotFound` and
`testInterruptOfACodexSessionIsNotFound` (Swift and Go) are replaced by
`testCodexRefusedAsNotSupported` / `TestProj21_CodexPermissionRefusedAsNotSupported`
and `testInterruptOfACodexSessionIsNotSupported` /
`TestProj21_CodexInterruptRefusedAsNotSupported` (reason, message, the row
still pending, no Esc); `TestProj21_DeletedSessionInterruptStillNotFound`
pins `not_found`.

**Amended 2026-11-15, ask #1322:** the phone calls the hub a tower (#1783), so every refusal above
that the hub sends to the phone says "on your tower" where it said "on the Mac": "Answered on your
tower", "Too late — answer on your tower", the two Deny-only notes "… — answer on your tower to
allow" (`PermissionAllowBlock.note` and the Go hub's `allowBlockNotes`, in lockstep), "answer it on
your tower or with Deny", "Answer it on your tower." / "Stop it on your tower.". The Mac's own
Workchat card keeps its Mac wording (`WorkchatPermissionCard.note`). Reasons, codes and rules are
unchanged.

Since 2026-11-18 (Watchman phase 2, **owner approved in ask #1373**): in a session handed to Watchman (armed), the hook also queues the twin's `permission` item, and Watchman, the owner's twin, is a third decider beside the Mac and the phone. It decides through `askanswer.ClosePermission` under the same `status = 'pending'` compare-and-set, writing `decided_by = 'watchman'` and its item's outcome in one transaction; a request the Mac or the phone answered first is journalled owner-first. The hard-limit table and the owner's limits (`watchman.CheckLimits`, WATCHMAN-01) run in Go before the model and on its choice after; an owner's action, or a request whose session, folders or limits cannot be read, is denied for the owner (parked); a rewrite, a clipped summary included, is sent back to the agent. An allow prints the same allow JSON whoever decided; a twin's deny prints `{"hookSpecificOutput":{"hookEventName":"PermissionRequest","decision":{"behavior":"deny","message":"Watchman (the owner's twin) denied this — the owner decides it in the morning; continue with other work"}}}`. Since 2026-12-26 (**owner approved in ask #1481**) that text is for a deny that is not sent back to the agent: when Go sent the request back (the item's choice is `rewrite`, WATCHMAN-01), the message is `Denied. The owner was not asked, so do not wait for an answer. ` and the item's reason, which says what to do instead; an item that cannot be read, or has no reason, keeps the owner's text. The phone's and the Mac's answers, their texts and grants are unchanged; Watchman needs no device grant (it never answers from a device).

**Why locked:** Owner decision (ask #263): away from the Mac, a session at
a prompt was a dead end, but PROJ-16's reason stands — a typed line or
Return can answer a prompt that opens meanwhile. This channel answers by the
hook's JSON alone, so nothing typed can reach a prompt. A phone holding
workbench write power must not approve commands unless the owner granted
exactly that on the Mac, must not turn one approval into a standing rule,
and must not override an answer the owner already gave at the keyboard. An
Esc at a prompt rejects it, and an Esc on a later turn interrupts work the
owner never saw.

**Test guards:**
- `cmd/workbench_permission_wait_test.go` — `TestProj21_PermissionWaitPhoneAllowPrintsAllow`, `TestProj21_PermissionWaitPhoneDenyPrintsDeny` (the exact decision JSON: allow with no `updatedInput`/`updatedPermissions`, the deny message), `TestProj21_PermissionWaitMacAnswerWins`, `TestProj21_PermissionWaitNotABoardSessionExitsSilently` (no output, no wait: zero elapsed on the `testing/synctest` virtual clock, since 2026-11-12, ask #1234), `TestProj21_PermissionWaitDBFailureExitsSilently` (an unreadable config: no decision, one stderr line), `TestProj21_PermissionWaitOpenFailureExitsSilently` (the request cannot be written: no decision, one stderr line), `TestProj21_PermissionWaitCodexRowExitsSilently`, `TestProj21_PermissionWaitOtherWorkbenchExitsSilently`, `TestProj21_PermissionWaitExpiredRequestExitsSilently`, `TestProj21_PermissionWaitNewerPromptClosesTheOlder` (the older row `answered_on_mac`, the newer still `pending`), `TestProj21_PermissionWaitLongCommandIsStoredClipped` (`summary_clipped` and the cut text), `TestProj21_PermissionWaitMacWorkchatDenySaysMac` (a `decided_by = "Mac"` deny prints the Mac's message)
- `WatchtowerDesktop/Tests/WorkchatModelTests.swift` — the Workchat card: `testAllowAppliesAndClears` (`decided_by` `"Mac"`), `testAnsweredElsewhereRemovesCard`, `testAllowBlockedKeepsDenyOnly`, `testAnswerAfterSessionEndsClears`
- Stream Deck (2026-12-26, ask #3126): `WatchtowerDesktop/Tests/StreamDeckPermissionTests.swift::testProj21_DeckPressStoresTheCardsDecision`
- The Go hub (phase 1, **ask #807**; the only hub since go hub plan 3 Task 24), same meaning as the deleted Swift handler and slice guards — `internal/hub/actions/handlers/permission_test.go::TestProj21_AnUngrantedDeviceCannotAnswer`, `internal/hub/actions/handlers/permission_test.go::TestProj21_AnAllowDecidesThePendingRowOnce`, `internal/hub/actions/handlers/permission_test.go::TestProj21_RevokeBlocksAnswers`, `internal/hub/actions/handlers/permission_test.go::TestProj21_AnAnswerTypesNothing`, `internal/hub/actions/handlers/permission_test.go::TestProj21_AClippedRequestCannotBeAllowed`, `internal/hub/actions/handlers/permission_test.go::TestProj21_ASettingsPathEditCannotBeAllowed`, and `internal/hub/slices/sources/permission_request_test.go::TestProj21_GoClippedFlagReachesTheWire`
- `WatchtowerKit/Tests/WatchtowerSyncTests/PermissionAllowRuleTests.swift` — `testProj21_AClippedRequestCannotBeAllowed`, `testProj21_ASettingsPathEditCannotBeAllowed` (the shared rule, every listed path)
- `WatchtowerMobile/Tests/PermissionCardTests.swift` — `testWithoutTheGrantTheCardIsReadOnlyWithAHint` (the phone's no-grant card; the typing grant never enables it), `testProj21_AClippedRequestOffersDenyOnly`, `testProj21_ASettingsPathEditOffersDenyOnly`
- supporting: `cmd/workbench_permission_wait_test.go` (`TestPermissionWait_RecordsApprovalAtOnce`, `TestPermissionWait_SessionGoneExitsSilently`, `TestPermissionWait_ForeignSessionExitsSilently`, `TestPermissionWait_CancelExitsSilently` (SIGTERM closes the row `expired`), `TestPermissionWait_MacAnswerAtTheSameStampWins`, `TestPermissionWait_AFailedReadIsRetried`, `TestPermissionWait_ReadsThatKeepFailingExpireTheRequest`, `TestPermissionSummary`); `internal/db/permission_requests_test.go` (`TestOpenPermissionRequestSetsApprovalAndInserts`, `TestOpenPermissionRequestInsertsWhenTheStateGuardHoldsBack`, `TestInsertPermissionRequestClosesTheOlderPending`, `TestClosePermissionRequestIsCompareAndSet`, `TestPermissionRequestCheckRejectsUnknownStatus`, `TestOpenPermissionRequestStoresTheClippedFlag`, `TestGetPermissionRequestRefusesABadStamp`); `internal/devpack/workbench_state_hooks_test.go::TestInstallWorkbenchInstallsThePermissionWaitHook`; `cmd/integrate_workbench_test.go::TestIntegrateWorkbenchStatusJSON_PermissionWaitKey`; `WatchtowerDesktop/Tests/WorkbenchCLITests.swift::testMissingPermissionWaitNeedsRepair`; `TerminalCenterReattachTests::testStartHostReattachWaitsForTheConnection` (marks liveness settled); `internal/hub/actions/handlers/permission_test.go` (Go twins `TestProj21_CodexPermissionRefusedAsNotSupported`, `TestProj21_CodexInterruptRefusedAsNotSupported`, `TestProj21_DeletedSessionInterruptStillNotFound`), `internal/hub/slices/sources/permission_request_test.go` (the Swift hub's supporting tests went with it in go hub plan 3 Task 24; their Go twins are in that PR's mapping table); phone `PermissionCardTests` (`testAPendingRequestReplacesTheApprovalNotice`, `testCodexSessionKeepsTheNotice`, `testInterruptOnlyWhileWorkingAndAllowedToType`), `PermissionAnswerWiringTests` (`testANotPendingEchoShowsAnsweredOnTheMac`, `testAnAnswerOnMacEchoShowsWhyAndFreesDeny`) and `SettingsWiringTests::testTheCardsTurnOnWritesTheRequestAndTheCardFollows`
- Watchman (2026-11-18, ask #1373): `cmd/workbench_permission_wait_test.go::TestProj21_WatchmanDenySaysTwin`, `cmd/workbench_permission_wait_test.go::TestProj21_WatchmanSentBackSaysWhatToDo` (2026-12-26, ask #1481), `cmd/workbench_permission_wait_test.go::TestProj21_PhoneAndMacUnchangedWithWatchman`; `internal/watchmanact/twin_permission_test.go::TestWATCHMAN01_TwinNeverDecidesHardLimit`; supporting: `internal/watchmanact/twin_permission_test.go` (`TestTwin_PermissionAllowWritesDecidedByWatchman`, `TestTwin_PermissionDenyWritesDecidedByWatchman`, `TestTwin_PermissionOwnerFirst`, `TestTwin_PermissionHookTimedOut`), `internal/askanswer/answerer_test.go::TestAnswerer_ClosePermissionOwnerFirst`; every existing `TestProj21_*` unchanged
- PROJ-16's guards run unchanged (`TestProj16_NeedsApprovalNeverGetsAPhoneLine` among them); the working-agent guard was replaced by PROJ-16's 2026-10-25 amendment (ask #614).
- Computer-use dialogs (2026-12-27, ask #3202): `cmd/workbench_terminal_dialog_test.go::TestProj21_OrdinaryPromptBesideATerminalDialog`, `internal/db/terminal_dialogs_test.go::TestProj21_NewerPromptClosesOlderOrdinaryRowsOnly`, `internal/hub/actions/handlers/permission_test.go::TestProj21_ATerminalDialogCannotBeAnswered`, `internal/hub/slices/sources/permission_request_test.go::TestProj21_ATerminalDialogIsNotPublishedAndExpires`, `internal/watchmanact/twin_permission_test.go::TestProj21_WatchmanNeverDecidesATerminalDialog`; `WatchtowerDesktop/Tests/SessionControlTests.swift::testProj21_ATerminalDialogTakesNoAnswerAndNoInterrupt`, `WatchtowerDesktop/Tests/WorkchatModelTests.swift::testProj21_ATerminalDialogCardTakesNoAnswer`, `WatchtowerDesktop/Tests/StreamDeckPermissionTests.swift::testProj21_ATerminalDialogIsNeverDecidedFromTheDeck`; every existing `TestProj21_*` unchanged

**Limits (accepted):** a Mac answer is seen only at the allowed tool's PostToolUse (or the turn's `waiting` after a Mac deny), so during a long-running command the owner already allowed on the Mac the session still shows Needs approval on the phone with Allow once and Deny, both of which Claude Code ignores (spec §2.3), and Interrupt is refused with "A permission prompt may be open — answer it on your tower or with Deny" (that Deny is ignored too: stop the command on the Mac); the phone says "Sent to the session" after an answer, never "Allowed" or "Denied" as an outcome; a subagent's tool event during a main-agent prompt closes the row `answered_on_mac` early (fails safe: the phone's answer is refused, the Mac prompt still works); in the few milliseconds between Claude Code drawing a prompt and the hook writing its `pending` row, a session can still read Working with no pending row, so an Esc handled in that window could still reach the prompt; the expiry of `pending` rows (older than 86400 s, or of a session that is not live) runs only on the hub's slice pass, so it does not run while no phone is linked or the hub is off (such a row has no reader); the 86400 s hook timeout held 700 s on Claude Code 2.1.302 and no cap was found, but a lower cap would only expire rows early (the Mac prompt is unaffected); the hook timeout and the hub's expiry age (`internal/hub/slices/sources` `PermissionMaxAge`) agree — Go only since go hub plan 3 Task 24 (before, a Go↔Swift dual path with the Swift hub's `PermissionRequestSlice.maxAge`); a phone clock more than 2 minutes behind the Mac makes every interrupt `expired` (the age is the phone's own `created_at`: the server's save date cannot replace it, since it cannot tell a clock behind from an outbox that sent late, and a late Esc must stay refused); a phone's `permissions_requested` sent with its hello at link time is not carried in `pending_devices` (as `typing_requested` is), so a phone linked with the toggle already on reads unrequested until its next `device` rewrite (the toggle is off by default; a re-link keeps the stored grant and request); Codex sessions keep "Needs approval on the Mac" (no `permissionWait`: its hook would hide the terminal prompt while it holds, plan Task G7 spike (b)), and the phone gets `not_supported` for them.

**Locked since:** 2026-10-17

**Amended 2026-12-27 (computer-use dialogs in the terminal, board #3700, **owner approved in ask #3202**):** a dialog (PROJ-11, the amendment of the same date) has its own row in `permission_requests`, with the call's id in `terminal_call_id` (migration 00268; empty for an ordinary prompt).

(a) It lives beside an ordinary prompt: a newer ordinary prompt closes older ordinary rows only, so "one prompt at a time per session" is the rule of ordinary rows.

(b) The state hook writes the row, with no permission-wait hook behind it, so no stored answer could reach Claude Code. It is answered, Deny included, only in the terminal: a `permission_answer` from the phone is refused `answer_on_mac` with the row left `pending`, the Mac's Workchat card offers only Show in Terminal, the Stream Deck stores nothing and Watchman drops the item. The row is not published to the phone, which shows Needs approval with no card.

## PROJ-22 — the owner's instructions reach the agent in the session brief and in `update_target`'s `procedure`, are read from Watchtower's own storage, and only the owner's Add changes them

**Status:** Enforced (Go and Desktop; spec `docs/superpowers/specs/2026-10-17-agent-instructions-design.md`; owner decisions in asks #270–#272, #320–#322, #327; feature note `docs/features/agent-instructions.md`)

**Observable:** The owner keeps two texts, **session instructions** and **target procedure**, each global (`owner_instructions`) and per workbench (`projects.session_instructions`, `projects.target_procedure`); each text is at most `instructions.MaxRunes` = 1000 runes (surrounding space not counted) and a longer one is refused by `watchtower instructions set` and by Add. (1) The session brief (`renderSessionBrief` and the Codex path `runCodexBrief`) carries, after the board and folder rules, the slot `Owner's instructions (follow in every turn):` + the global session text + `For this workbench:` + the workbench text (that header only when the workbench text is non-empty), plus the line `Target procedure: update_target returns it when a target goes in_progress.` when any procedure text exists; the slot is absent when both session texts and both procedures are empty, is inline in full (never cut to a pointer) and the cap is 4000 + the rendered slot's size and its joining newline (`briefMaxCharsFor`; 4000 with no slot), so the board, comments and asks keep exactly their room. (2) `update_target` returns a `procedure` string (`Owner's target procedure — follow it for #<id>:` + global + `For this workbench:` + workbench) on every call whose `status` argument is `in_progress` — including a target already `in_progress` and a `column` move into an `in_progress` column — and no `procedure` key for any other status, for no status, for `create_targets`, or when both procedure texts are empty; it is read at call time. (3) Every write goes through `watchtower instructions set|suggestion add|dismiss` (text on stdin, never argv); the agent surface has no tool to read or change the texts, and nothing is written into the workbench folder. (4) A suggestion (`instruction_suggestions`, from the daily `phaseInstructionSuggestions`) changes no text by itself: the model's output is validated in Go (session ids must exist in the input, at least 3 distinct sessions recomputed, lines over 200 runes dropped), upserted by fingerprint, and only **Add** appends it; a `dismissed` or `added` row is never reopened by a re-mine. (5) OpenCode has no SessionStart hook, so the same brief, with the owner's instructions in full, reaches it through a file of its own session: `<workspace>/sessions/<row>/opencode/workbench-brief.md` (0600), named last in the session config's `instructions`. Every start and resume builds it anew from Watchtower's own storage; a launch that finds the row running leaves it as it is. The file is output only: nothing reads instructions back from it. It leaves out the 'Recent in workbench sources' section and says so.

**Why locked:** The owner's own words are injected as instructions on purpose, so what injects them must stay exact: a brief that silently cuts the slot, a `procedure` that appears on the wrong status or a suggestion that edits text without the owner's press would each change what every agent does with no sign. The `procedure` timing is the point of the feature; a text leaking into the repository would publish personal directions.

**Test guards:**
- `cmd/workbench_brief_instructions_test.go::TestProj22_BriefCarriesOwnerInstructions`
- `cmd/workbench_brief_instructions_test.go::TestProj22_BriefOmitsSlotWhenEmpty`
- `cmd/workbench_brief_instructions_test.go::TestProj22_FullBoardKeepsWholeSlot`
- `cmd/workbench_brief_instructions_test.go::TestProj22_NoInstructionsKeepsTodaysBudget`
- `cmd/workbench_brief_instructions_test.go::TestProj22_CodexBriefCarriesSlot`
- `internal/tools/workbench_targets_procedure_test.go::TestProj22_UpdateTargetInProgressReturnsProcedure`
- `internal/tools/workbench_targets_procedure_test.go::TestProj22_UpdateTargetAlreadyInProgressStillReturns`
- `internal/tools/workbench_targets_procedure_test.go::TestProj22_OtherStatusNoProcedure`
- `internal/tools/workbench_targets_procedure_test.go::TestProj22_ColumnIntoInProgressReturnsProcedure`
- `internal/tools/workbench_targets_procedure_test.go::TestProj22_NoTextsNoKey`
- supporting (Antigravity gets the same brief from its hooks): `cmd/workbench_hook_agy_brief_test.go::TestAgyBriefAtSessionStart`, `cmd/workbench_hook_agy_brief_test.go::TestAgyBriefOnResumeOnce`, `cmd/workbench_hook_agy_brief_test.go::TestAgyBriefNotForSubagent`
- supporting: `internal/instructions/instructions_test.go`, `internal/instructions/suggest_test.go`; the existing `TestProj12_AnsweredAskSurvivesAFullBoard` and brief budget tests stay unchanged

**Limits (accepted):** an edit reaches a running or resumed session only through `procedure` (its brief keeps the text it started with); a status change made on the Desktop or phone delivers no procedure by itself; suggestions need three sessions in 14 days; the texts are not synced to the phone. An OpenCode session gets edited instructions when it is started or resumed again, where a Claude Code or Codex session keeps the text it started with. Captured live (#3621): subagents and other conversations opened in the same OpenCode TUI see this session's brief too.

**Amended 2026-10-24 (chat owner instructions, owner approved in ask #522; spec `docs/superpowers/specs/2026-10-23-chat-owner-instructions-design.md`; no existing guard relaxed):**
(a) The global session text (`owner_instructions` scope `session`) now also reaches every AI chat, together with a new global chat-only text (scope `chat`, migration 00153): `instructions.ChatSlot` renders `Owner's instructions (follow in every turn):` + the shared text + `For the chat:` + the chat text (that header only when the chat text is non-empty), empty when both are empty. The main chat reads it in `chat.BuildSystemPrompt`; the embedded chats get it through `ai query --owner-instructions` (a bare flag that carries no content; the text is read in Go, never on argv); the setup assistants (`SetupAssistantChat`, persistence `.memory`) get no slot and no remember. Workbench additions (`projects.session_instructions`, both procedures) never reach a chat, even one bound to a workbench. (b) A second owner write path exists: an owner message that starts with `remember:`, `remember this:` or `запомни:` (case-insensitive, at the first non-space character) is appended verbatim to the chat text by `watchtower instructions remember --conversation --message --stdin` (text on stdin; ledger `instruction_chat_lines`; refused over `MaxRunes`, never redirected to another text), shown in the chat as a mark with **Undo** (`forget <id>`) and **Open in Settings**. The model never writes instruction text: only these owner words and the owner's Add/Settings write. (c) `set --field chat` and the suggestion field `chat` exist; the daily `phaseInstructionSuggestions` (prompt `instructions.suggest` v2) also reads the owner's persisted chat turns (`c<id>` labels; remember-prefixed turns dropped): evidence from chats only goes to field `chat`, mixed evidence to the global session text, workbench-only as before, and a mixed suggestion that does not fit is refused on Add, never redirected. (d) New pinned `--json` keys, additive only: `show` `global.chat`, `chat_lines`; `preview` `chat_slot`; `remember` `outcome`, `line_id`; `forget` `removed`; failure `code`. (e) Settings → Profile → Instructions holds the texts (System → Workbench keeps a pointer); Preview shows both slots.

**Added guards (2026-10-24):**
- `cmd/workbench_brief_instructions_test.go::TestProj22_RememberWritesOwnerWordsVerbatim`
- `cmd/workbench_brief_instructions_test.go::TestProj22_WorkbenchTextsNeverInChatSlot`
- supporting: `internal/instructions/remember_test.go` (shared prefix fixture `testdata/remember_cases.json`, also read by `RememberCommandFixtureTests`), `internal/instructions/suggest_test.go`, `internal/db/instructions_test.go`, `cmd/instructions_test.go`, `internal/chat/prompt_test.go`

**Amended 2026-10-26 (agent coach, board #1120, approved in ask #659; spec `docs/superpowers/specs/2026-10-26-agent-coach-design.md`; no guard relaxed):** item (3) gains one more writer of the owner's texts: `watchtower coach accept <id>` writes one coach proposal into the session, procedure or chat text (global or per workbench) — only on the owner's Accept, refused under an agent's markers and confirmed in the Desktop (AGENT-07), by compare-and-set on the text the proposal was made from, within `instructions.MaxRunes`. The weekly coach pass and `coach run` only store proposals and change no text (COACH-01 in `docs/inventory/coach.md`); the agent surface still has no tool to read or change the texts.

**Added guards (2026-10-26):**
- `internal/coach/coach01_test.go::TestCOACH01_NothingAppliedWithoutAccept`
- `cmd/coach_test.go::TestCoachOwnerVerbs_NeedTheDesktopsConfirmation`

**Amended 2026-10-28 (agent coach Plan 2, board #1120, approved in ask #722; spec `docs/superpowers/specs/2026-10-28-agent-coach-screen-design.md` §6; no guard relaxed):** item (4): Suggestions from the owner's repeated lines reach the owner as coach proposals (agent coach, ask #722); each still needs the owner's Accept; a row moved to the coach is decided only there. `remember:` unchanged. Guards unchanged. In detail: the daily `phaseInstructionSuggestions` is gone (the coach reads the same owner lines as signals); `coach.ImportSuggestions` folds the open `instruction_suggestions` rows once, under the coach lock in the weekly pass and in `coach run` (not `--dry-run`): the newest that fit the free slots and validate become open `add` proposals to the same text (evidence `sg:<id>`), every open row gets `moved_to` (migration 00166: the proposal id, or `-1` = retired); `instructions suggestion add|dismiss` and the db writers refuse a moved row (`db.ErrSuggestionMoved`), and added or dismissed suggestions keep blocking their texts in the coach's proposals.

**Added supporting tests (2026-10-28):** `internal/coach/import_test.go`, `internal/db/instructions_test.go::TestSuggestionVerbs_RefuseMovedRow`, `cmd/instructions_test.go::TestSuggestionVerbs_RefuseMovedRow`, `internal/coach/propose_test.go::TestPropose_AddedOrDismissedSuggestionTextBlocked`, `internal/daemon/coach_test.go::TestPhaseCoach_ImportsBeforeProposing` / `TestDaemon_NoInstructionSuggestionPhase`. The deleted `internal/daemon/instruction_suggestions_test.go` was a phase test, not a listed guard; its stdin-only check moved to `internal/daemon/coach_test.go::TestCoachGenerator_IsStdinOnly`.

**Amended 2026-12-25 (OpenCode harness, board #3646, owner approved in ask #3094; spec `docs/superpowers/specs/2026-12-13-opencode-harness-design.md`; no guard relaxed):** item (5) and its limits: an OpenCode session gets the brief through a file. The guards above are unchanged.

**Locked since:** 2026-10-17

## PROJ-23 — an agent message reaches only a session of its own workbench, never into a permission prompt or over the owner's draft, at most once, wakes a stopped session only when it is wakeable and within limits, says it is another agent's words, and its failure reaches the sender

**Status:** Enforced (Go; new contract, owner approved in ask #1545 with the multi-folder workbench, spec `docs/superpowers/specs/2026-11-18-multi-folder-workbench-design.md` §6.6, §7, §8; plan approved in ask #1569)

**Observable:** `send_to_session(session_id, text)` (MCP, DEV-06) and `workbench message send --to S` insert a `session_messages` row (`queued`) only when the target is another agent session of the caller's own workbench, running or stopped (since 2026-12-13); `self`, `not_same_workbench`, `not_found`, and for a stopped target whose folder is gone `folder_gone`, are refused with nothing queued (`internal/sessionmsg`). The send answers with the row's id and the path it takes read now — `delivering` (live), `waking`, or `waiting_for_next_run` with the reason — a reading, not a promise: the deliverer re-checks on its tick. Text has control characters stripped and is at most 4 000 characters (`too_long`); a line starting with one of the fixed prefixes (`[Message from`, `[Sub-session`, `[Message to`, `(Reply with`) is quoted with `> `, so no sender can forge a header. Only the daemon's `MessageDeliverer` (`internal/sessionmsg/delivery`; one daemon by its lock) moves `state`: it claims a row `queued → delivering` in one autocommit update before calling the host's `Deliver`, through the shared line gate (`internal/sessionline`, PROJ-16's rules): a permission prompt, text in the prompt (the host's draft model, PROJ-12: a draft the owner erased with Backspace no longer holds, an inexact one does) or a just-submitted line hold it, Return is sent only where the hooks vouch for the run (PROJ-12), and the host itself holds with `held_dialog` when a dialog is up at paste time. `submitted` → `delivered`; a hold → `queued` again; `typed` (pasted, Return withheld) is final (`typed_not_submitted`, never pasted again); a row found `delivering` at daemon start becomes `failed` `unknown_after_restart` — lost on a crash, never doubled. A target with no run is woken only by the deliverer, only through `sessionstart.(*Port).Resume` under the row's reopen lock, and only when `agentbus.Wakeable` allows it: the workbench's switch is on (`workbench wakes on|off`, the owner's only); the receiver's agent can be woken — Claude Code only, a Codex row waits (`a codex session is not woken by a message`) for the run its owner opens; it has a run mark (it reported a run with the state hooks; a row without one waits with `not_started` — a session in a folder without the hooks, or an old row until its next run); a finished one only for its parent; not being deleted; its target not done, dismissed or archived; no other session of its armed Watchman subtree live; at most 3 wakes of one receiver per hour and 30 per workbench per day; and no failed wake of it in the last hour. A wake never happens over a live run (the resume re-reads the host under the lock: `ErrWakeLive`, `ErrWakeRaced`, `ErrWakeReplaced` leave the row queued with no wake charged) and a woken run still meets the line gate above. Otherwise the row stays queued and its sender gets `[Message to #<id> waits for its next run: <reason>]` once; a message waiting 7 days with no run fails `expired`; a folder found gone fails `folder_gone`; a failed resume marks the wake `failed`, leaves the row queued and tells the sender `[Message to #<id> not delivered: wake failed: …]`. The first message typed into a woken run carries `[Woke this session at HH:MM]` under its header. The owner chat path is unchanged: it never wakes, and a stopped session fails `not_running`. A notice (`finished`, start failure) never wakes. The pasted text is `[Message from #<id> “<title>” · <folder> — another agent of this workbench, not the owner]`, the text, then `(Reply with send_to_session(<id>, …))`. A failure (stop, delete, 24 h held, `prompt_not_cleared`, `expired`, `folder_gone`) reaches the sender as `[Message to #<id> not delivered: <reason>]` through the same path. A sub-session's finish report (`finished`) waits for its parent's next run and is dropped if the parent is deleted. The workbench skill (pack v23; v30 adds the bus) says a message carries no owner authority.

**Why locked:** an agent's words typed into another session are an injection path: into a permission prompt they would approve a tool call, over the owner's draft they would corrupt it, into another workbench they would act on another board, and a doubled or silent message makes agents act twice or wait forever. The header and the skill rule keep it a colleague's request, never the owner's.

**Test guards:**
- `internal/sessionmsg/send_test.go::TestProj23_OnlyASessionOfTheSameWorkbench`
- `internal/sessionmsg/delivery/deliver_test.go` — `TestProj23_MarkedAsAnotherAgentsWords`, `TestProj23_NeverIntoAPermissionPromptOrADraft`, `TestProj23_AtMostOnce`, `TestProj23_InFlightAtRestartFails`, `TestProj23_WakesOnlyAWakeableSessionWithinLimits`, `TestProj23_FailureReachesTheSender`
- `internal/sessionmsg/delivery/deliver_guard_test.go::TestProj23_ReleasedPromptDeliversOnNextTry`
- supporting: `internal/sessionmsg/send_test.go` (`TestSendRefusesEveryNonPeerTarget`, `TestSendQuotesForgedHeaders`, `TestSendStripsControlsAndCaps4000`), `internal/sessionmsg/delivery/deliver_guard_test.go` (`TestNeverDeliveredToANonPeer`, `TestHeldAtADialogIsRequeued`, `TestRunLostAfterThePasteIsFinal`), `internal/sessionmsg/delivery/deliver_test.go` (`TestTypedIsFinal`, `TestQueuedRowsResumeAfterRestart`, `TestFinishMessageWaitsForTheParentsNextRun`, `TestFinishToADeletedParentIsDropped`), `internal/sessionhost/deliver_dialog_test.go::TestDeliverHoldsAtAPermissionDialogBeforeAnyByte`, `internal/sessionhost/prompt_state_test.go` (`TestPromptStateReadsWithoutWriting`, `TestPromptStateTimeoutIsUnknown`, `TestPromptStateNeverSentWithoutTheFeature`), `internal/devpack/workbench_test.go::TestWorkbenchSkill_TeachesTheMultiFolderBench`

*2026-12-30 amendment (Watchman the manager, #3950, spec `docs/superpowers/specs/2026-12-29-watchman-manager-design.md` §4.1, D13; owner answered in ask #3392):* "no other session of its armed Watchman subtree live" now reads: fewer other live sessions under its armed Watchman target than the project's `parallel_sessions` (`1`-`6`, default `3`; a sub-session takes no place and is woken at the limit too), and no other session of its chain of Watchman's restarts running or starting. The other wake limits are unchanged.

**Locked since:** 2026-11-18

**Amended 2026-12-13 / 2026-12-15 (agent bus, ask #2498, spec `docs/superpowers/specs/2026-12-13-agent-bus-design.md` §4.4, §8):** the Observable above replaces "only a live session … never launches a session": a stopped peer is queued and may be woken under `agentbus.Wakeable`. Guards renamed with the amendment, never relaxed: `TestProj23_OnlyALiveSessionOfTheSameWorkbench` → `TestProj23_OnlyASessionOfTheSameWorkbench` (non-peers are still refused, a stopped peer now queues), `TestProj23_NeverLaunchesASession` → `TestProj23_WakesOnlyAWakeableSessionWithinLimits` (a session that is not wakeable is still never launched); `TestFinishMessageWaitsForTheParentsNextRun` keeps a parent that is not wakeable. Supporting: `internal/agentbus/wake_test.go` (`TestWake_*`), `internal/sessionmsg/delivery/wake_test.go` (`TestOwnerChat_NeverWakesAStoppedSession`, `TestOwnerLine_NeverWakesAStoppedSession`, `TestWake_PingPongStopsAtTheLimit`), `internal/sessionstart/resume_test.go` (`TestResume_*`), `cmd/agent_wake_gate_test.go::TestWake_ResumedRunReachesTheLineGate`.

**Amended 2026-12-22 (native session delivery, target #3436, spec `docs/superpowers/specs/2026-12-21-native-session-delivery-design.md`, Contracts; **owner approved in ask #2876**):** a message may go through the receiver's own input channel (Claude's messaging socket; Codex's app-server behind `codex-run`) when the receiver's host announces `native_line` and the run has a registered route for the row's conversation. "Never over the owner's draft" is kept, because the prompt is not written: the draft stays as it was and no Return is sent. "At most once" now also covers `unknown`: a native line the channel took but could not confirm fails its row at once (never sent again, also not by a new daemon after a restart), the sender is told with the exact text and that the line may have arrived (never "no session" or "typed"), and a finish line whose arrival is unknown on a live parent gives the parent one notice (`TestParentIsToldOnce`). A refusal before any byte is written falls back to the paste inside the same `Deliver` while it is within 10 s of the request (`TestNativeNotSentPastes`); later the host holds `native_slow` and the next attempt pastes. A `Deliver` that never reached the host and a host hold put the row back in the queue, whatever its kind; `no_session` (the run ended during the send) puts a finish line back and fails any other kind `not_running`. A slow delivery to one session does not hold another in the same tick (one goroutine per recipient). Which lines may go native is a table (`goesNative`): a peer message, a finish line, a failure line and the deliverer's notice; goal-chat and owner-chat lines, and any unknown kind, paste. Guards, none weakened, renamed or split: `TestProj23_*` and `TestRunLostAfterThePasteIsFinal` pass as before; new in `internal/sessionmsg/delivery/native_test.go`: `TestNativeKindsTable`, `TestUnknownFailsTheRowAndTellsTheSender`, `TestParentIsToldOnce`, `TestNotSentRowGoesBack`, `TestSlowRecipientDoesNotHoldAnother`, `TestTickEndsAfterItsGroups`, `TestOrderInsideOneRecipient`.

## PROJ-24 — a folder belongs to at most one workbench, and removing it from the bench touches nothing but Watchtower's install

**Status:** Enforced (Go; new contract, owner approved in ask #1545 with the multi-folder workbench, spec `docs/superpowers/specs/2026-11-18-multi-folder-workbench-design.md` §4 item 1, §6.1, §6.3, §8)

**Observable:** `workbench_folders` (migration `00209`) has a partial unique index on the live `folder_path` (NOCASE, `WHERE removed_at IS NULL`): a folder is on at most one workbench, globally. Only the Go CLI writes it (`workbench folder add|remove|locate`, `workbench merge`; `internal/workbenchfolders`), each change in one `BEGIN IMMEDIATE`: an add of a folder already here is `already_here`, of another bench's folder `other_bench` (the Desktop then offers the merge), of a folder inside or containing a bench folder `nested`; two racing adds of one path end with one row. Every path→workbench lookup reads `workbench_folders`. Removing a folder is refused while a live session runs in it (`sessions_running`, re-counted inside the transaction) and for the last folder; otherwise it sets `removed_at`, moves `projects.folder_path` when it was the home folder, then uninstalls Watchtower from the folder and drops its documents from the index — the owner's files, git and anything not Watchtower's stay as they were. A merge moves the other bench's folders and its Watchman project goal (moved, or appended under the surviving bench's; `goal_too_long` refuses a result over 2000 runes) and deletes that bench, so the folder still has one workbench.

**Why locked:** two workbenches on one folder would let one bench's hooks and MCP server report to the other's board, and a remove that touched the owner's files or git would make "take it off the bench" destructive.

**Test guards:**
- `internal/workbenchfolders/folders_test.go` — `TestProj24_AFolderBelongsToOneWorkbench`, `TestProj24_ConcurrentAddsOneWins`
- `cmd/workbench_folder_test.go::TestProj24_RemoveTouchesNothingButTheInstall`
- supporting: `internal/workbenchfolders/folders_test.go` (`TestAddOfAMissingPathWritesNothing`, `TestAddRefusesNested`, `TestAddTreatsSpellingsAsOneFolder`, `TestRemoveRefusedWhileSessionsRun`, `TestRemoveRefusesTheLastFolder`, `TestRemoveHomeMovesFolderPath`, `TestRemoveVsStartRace`), `internal/workbenchfolders/merge_test.go` (`TestMergeRefusedWhileBHasLiveSessions`, `TestMergeRaceRecheckedInTheTransaction`, `TestMergeIsAllOrNothing`, `TestMergeCoversEveryWorkbenchKeyedTable`), `cmd/workbench_folder_test.go::TestFolderWritesRefuseAnAgentCaller`

**Locked since:** 2026-11-18

## PROJ-25 — a bench folder's `.watchtower/automations/` exclude line survives `workbench folder remove`, `integrate remove` and workbench delete

**Status:** Enforced (Go; new contract, spec `docs/superpowers/specs/2026-12-03-workbench-automations-local-design.md` §1 "Leaving the bench", decision D9; board #2596)

**Observable:** `workbench folder automations --set local` writes the folder's anchored line (`/<rel>/.watchtower/automations/`, `devpack.AutomationsExcludeLine` anchored by `locateGitExclude`) into Watchtower's managed block of the repository's `info/exclude`. Taking the folder off the bench (`workbench folder remove`), removing the integration (`integrate remove`) and deleting the workbench leave that line in place; only `--set git` (or the owner's editor) removes it. A later re-install in the folder keeps it (an install rewrites only its own lines).

**Why locked:** dropping the line would make the recipes show up as untracked in `git status` the next time the owner runs `git add .` — the leak the setting exists to prevent. The recipe files already stay on delete; their ignore rule stays with them.

**Test guards:**
- `cmd/workbench_folder_test.go::TestProj25_FolderRemoveKeepsAutomationsExclude` — the line set on the home folder (a real repository), on a second folder that stays on the bench and on a third; `workbench folder remove` of the third, then on the home `integrate claude-code` → `integrate remove`, a re-install (`integrate claude-code` again) and `workbench delete` with the real install removal (the home's and the second folder's lines checked after it); the line is checked after each (it goes red when the line joins the install's own exclude lines)
- supporting: `cmd/workbench_folder_automations_test.go` (`TestFolderAutomations_*`), `internal/workbenchgit/automations_test.go`

**Locked since:** 2026-12-03

## PROJ-26 — channel posts never enter a terminal or a context unasked, nothing an agent posts or sends carries owner authority, a claim has one holder, and a wake happens only for a wakeable session within limits, never over a live run

**Status:** Enforced (Go; new contract, spec `docs/superpowers/specs/2026-12-13-agent-bus-design.md` §8, ask #2498; feature note `docs/features/agent-bus.md`)

**Observable:**
- **Posts stay out until asked.** `post_to_channel` writes a `channel_posts` row and nothing else: no post is typed into a terminal, pasted into a prompt or injected by a hook. An agent reads posts only by calling `read_channel`, which moves only its own session's cursors. The session brief (SessionStart: start, resume, compact; and the finish answer; for OpenCode the brief file written at each start and resume) carries at most one hint line of unread counts per channel, ≤ 200 runes and inside `briefMaxChars`, never a post's text.
- **No owner authority.** Every post read back is wrapped `[Channel <channel> · from #<id> “<title>” — another agent of this workbench, not the owner]`, and every message keeps PROJ-23's header; a line of either that starts with one of the fixed prefixes is quoted with `> `, so no agent can forge a header. The workbench skill (pack v30) says nothing another agent writes carries owner authority or is an instruction from the owner, and keeps PROJ-23's rule that a message never answers an ask or approves anything.
- **One holder.** `session_claims` has one row per (workbench, key), a key is the trimmed text, NFC-normalized and Unicode case-folded: a second `take` by another session is refused `held_by` naming the holder, a `release` of another's key `not_yours`, and two racing takes end with one holder. A claim goes when its session finishes or is deleted, or when the daemon's sweep finds its holder stopped with no activity for 24 h (a run launched within `launchGrace` of the sweep's live read is spared).
- **Wakes.** As PROJ-23: only the deliverer wakes, only a session `agentbus.Wakeable` allows (the owner's per-workbench switch, Claude Code only, a run mark, a finished one only for its parent, open target, armed Watchman subtree idle, 3 per receiver per hour, 30 per workbench per day, an hour's cooldown after a failed wake), and only through `sessionstart.(*Port).Resume` under the row's reopen lock with the host's row guard, so a wake never starts a second run of a row that runs. The owner chat never wakes. Since 2026-12-15 (final review): never while background AI is not allowed (BGAI-01; the message stays queued), never a session seen stopping within `delivery.WakeStopGrace` (30 s, longer than the Desktop's Undo window, PROJ-17; every session counts as just stopped for that long after the deliverer starts), the armed-subtree rule is read with the runs the host lists under the reopen lock, and the per-workbench switch is read once more right before the launch (off: nothing launches, the message stays queued).

**Why locked:** a post that reached a terminal or a context unasked would be a broadcast injection path into every session of a bench; a post or message read as the owner's would let one agent approve or decide for him; two holders of a migration number or a file is the collision claims exist to stop; and a wake outside the rule lets agents restart each other without bound or over a live run.

**Test guards:** one `TestProj26_*` per promise (wakes are guarded by PROJ-23's `TestProj23_WakesOnlyAWakeableSessionWithinLimits`); the rest guard it under their own names; all are held to this contract (no relaxing, renaming or splitting):
- posts out of terminals: `cmd/workbench_brief_channels_test.go` (`TestProj26_PostsNeverEnterABriefOrTerminal`, `TestBrief_HintCountsHomeChannels`, `TestBrief_MaximalBriefWithHintFits`), `internal/agentbus/channels_test.go::TestChannel_HintFitsTwoHundredRunes`, `internal/tools/workbench_channels_test.go::TestChannelTools_ReadWithoutASessionMovesNoCursor`
- no owner authority: `internal/agentbus/channels_test.go::TestProj26_NoOwnerAuthorityInAPost`, `internal/tools/workbench_channels_test.go::TestChannelTools_PostThenReadWrapsAndMovesTheCursor`, `internal/devpack/workbench_test.go::TestWorkbenchSkill_TeachesChannelsAndClaims`, PROJ-23's `TestProj23_MarkedAsAnotherAgentsWords`
- one holder: `internal/agentbus/claims_test.go` (`TestProj26_OneHolderPerKey`, `TestClaim_ReleaseNotYours`, `TestClaim_DeletingHolderStillRefuses`, `TestClaim_StaleSweepSparesALaunchWithinTheGrace`), `internal/tools/workbench_claims_test.go::TestClaimTool_TakeHeldByAndRelease`
- wakes: `internal/sessionmsg/delivery/deliver_test.go::TestProj23_WakesOnlyAWakeableSessionWithinLimits`, `internal/sessionmsg/delivery/wake_test.go` (`TestOwnerChat_NeverWakesAStoppedSession`, `TestOwnerLine_NeverWakesAStoppedSession`, `TestWake_PingPongStopsAtTheLimit`), `internal/agentbus/wake_test.go` (`TestWake_LimitPerReceiverAndPerDay`, `TestWake_CodexNotWokenInV1`, `TestWake_NeverRunSessionWaits`, `TestWake_ArmedSubtreeWithLiveSessionWaits`), `internal/sessionstart/resume_test.go` (`TestResume_*`, `TestWake_AdmitSeesTheRunsListedUnderTheLock`, `TestWake_SwitchOffBeforeTheLaunchLaunchesNothing`, `TestWake_FailedLaunchKeepsFinishedAt`), `internal/sessionmsg/delivery/wake_gate_test.go` (`TestWake_StopGraceHoldsARecentStop`, `TestWakeStopGraceOutlastsTheUndoWindow`, `TestWake_AdmitSeesASubtreeSessionStartedMeanwhile`, `TestWake_SwitchOffBeforeTheLaunch`; consent: BGAI-01's `TestBGAI01_PausedHoldsAWake`), `internal/sessionmsg/delivery/wake_test.go::TestWake_MessageOfADeletedSenderStillWakes`, `cmd/agent_wake_gate_test.go::TestWake_ResumedRunReachesTheLineGate`
- supporting: `internal/workbenchfolders/merge_test.go::TestMergeCoversEveryWorkbenchKeyedTable` (a merge keeps one holder per key)

*2026-12-15 amendment (agent bus #2965, final review):* a strengthening, no guard relaxed — the wake rule gains the consent gate, the stop grace, the under-lock liveness read and the switch re-read before the launch (Wakes above); a woken run whose launch fails keeps the row's `finished_at`, so a parent's view of its finished child does not change. Guards added to the wakes line.

*2026-12-30 amendment (Watchman the manager, #3950, spec `docs/superpowers/specs/2026-12-29-watchman-manager-design.md` §4.1, D13):* in **Wakes**, "armed Watchman subtree idle" and "the armed-subtree rule" read as PROJ-23's amendment of the same day: fewer live sessions under the armed target than `parallel_sessions` (a sub-session takes no place and is woken at the limit too), and no other session of the chain of restarts.

**Locked since:** 2026-12-15

## PROJ-27 — Copilot's user-level hook file is ours alone, harmless outside Watchtower, and never fires a second harness's hooks

**Status:** Enforced

**Observable:** Watchtower writes only `hooks/watchtower.json` in a Copilot home, keeps every other hook file there, and replaces or removes only a file it wrote itself: another tool's file of that name stays, also when it appears during the install. Each hook command exits 0 whatever happens, and outside a Watchtower terminal a hook prints and records nothing. In a Copilot launch, marked with its own row, the Claude Code and Codex hooks do nothing.

**Why locked:** the file runs in every Copilot session of the owner, Watchtower's or not. A failing hook would block the owner's own work, and Copilot also fires a trusted folder's Claude Code hooks, which would record each event twice.

**Test guards:**
- `internal/harness/copilot/hooks_file_test.go::TestProj04_CopilotHookFileKeepsOtherHookFiles`
- `internal/harness/copilot/hooks_file_test.go::TestCopilotHookFileForeignFileUntouched`
- `internal/harness/copilot/hooks_file_test.go::TestCopilotHookFileForeignFileWinsTheRace`
- `internal/harness/copilot/hooks_file_test.go::TestCopilotHookFileEveryShippedShapeIsOurs`
- `internal/harness/copilot/hooks_file_test.go::TestCopilotHookCommandAlwaysExitsZero`
- `internal/harness/copilot/hooks_file_test.go::TestCopilotRemoveHookFile`
- `internal/harness/copilot/launch_test.go::TestCopilotLaunchSetsTheForeignHookRow`
- `cmd/workbench_hook_foreign_test.go::TestCopilotHookNoopOutsideWatchtower`
- `cmd/workbench_hook_foreign_test.go::TestHookUnderForeignAgent`
- `cmd/workbench_hook_foreign_test.go::TestCopilotHookNoopOnClaudeRow`

**Locked since:** 2026-12-25

## PROJ-28 — a Copilot conversation that ran is resumed, never replaced

**Status:** Enforced

**Observable:** a Copilot session whose row knows a run (the run's mark or a stored transcript path) is resumed whatever the disk says, and not knowing counts as a run. Only a row with no run, whose `events.jsonl` is in none of the homes that could be read, starts anew with its id; an empty session folder is no conversation. A session keeps the Copilot home its launch recorded until Start fresh, also after the owner changes `COPILOT_HOME`, unless the conversation itself is found in the newly chosen home (or, when it is in neither, in the login shell's home or `~/.copilot`).

**Why locked:** a home that is not mounted, unreadable or changed looks the same as an empty one; starting anew there would drop the owner's conversation without a word.

**Test guards:**
- `internal/harness/copilot/launch_home_test.go::TestCopilotNeverRan`
- `internal/harness/copilot/launch_home_test.go::TestCopilotRecordRules`
- `internal/harness/copilot/launch_home_test.go::TestCopilotRecordRulesWithTheRow`
- `internal/harness/copilot/launch_home_test.go::TestCopilotMistypedHomeStaysUntilStartFresh`
- `internal/harness/copilot/launch_home_test.go::TestCopilotPinStaysInItsSession`
- `internal/sessionstart/per_session_start_test.go::TestPerSessionAgentThatNeverRanStartsAnew`
- `internal/sessionstart/per_session_start_test.go::TestPerSessionAgentTheRowsMarkResumes`
- `internal/sessionstart/per_session_start_test.go::TestConversationRan`
- `cmd/workbench_hook_copilot_test.go::TestCopilotStopStoresTheTranscriptPath`
- `WatchtowerDesktop/Tests/TerminalCenterPerSessionLaunchTests.swift::testAStoredTranscriptPathResumesOverNeverRan`

**Locked since:** 2026-12-25

## SPARE — a start that needs a worktree claims the workbench's ready spare and runs no checkout or claude on the click path; the spare is only ever ready, repaired or claimed under the placement lock

**Status:** Enforced (Go; new contract, owner approved in asks #2021 and #2028, spec `docs/superpowers/specs/2026-12-01-instant-session-start-design.md`)

**Observable:** each git workbench keeps one spare worktree `<top>/.claude/worktrees/spare-<id>` on `wt/spare-<id>`, built by the hidden `watchtower workbench worktree spare --workbench N` (spawned detached by `sessionstart` after every agent start in the home folder whose launch passed, in a git folder, with the start's workspace; one builder per workbench by a non-blocking flock `<db>.spare-<id>.lock`, a start's request recorded first in `<db>.spare-<id>.pending` so the flock holder goes round again for it; 30 s delay; macOS background band only for work that holds no lock) with the workbench install, and marked ready only when `git status --porcelain` is clean, by `git worktree lock --reason "watchtower spare <id> ready"`. The build registers the spare with `git worktree add --no-checkout` under the repository's worktree lock (refused unless `.claude` and `.claude/worktrees` are real folders) and writes an ownership marker into its admin dir (`watchtower-spare`: `<id> building`, then `<id>`, `<id> claim <branch>` during a claim) before that lock goes; its files are written outside every lock (`read-tree -m -u HEAD`, never `reset --hard`). Only a tree whose marker names the workbench and that is on `wt/spare-<id>` (or the branch a claim recorded) is the spare: anything else at its path is never ready, claimed, repaired or removed, and is reported. A start in the home folder that needs a worktree claims it under the placement lock (`workbenchgit.ClaimSpare`: unlock, `checkout -q -b wt/<slug> <folder HEAD>`, `worktree move`, the spare branch deleted only when reachable, includes again) and installs the files alone (`Deps.InstallFiles`): no `git worktree add`, no `Integrate`, no codex process, and no claude command unless the main checkout's registration is missing or differs (then one `claude mcp add` there) before the agent's launch. No ready spare → `CreateWorktree` as before. A claim that fails before the move leaves the spare unlocked (broken) and creates as before; a failed move is a failed create with the spare's directory kept — for an owner's start that create falls back to the folder ("Started in the folder: …"), while an unattended Watchman start fails instead, with a card (ask #2132). The prep repairs a broken spare (plain `worktree remove`, never `--force`, never a dirty or held one — the one exception is a spare whose marker still says `building`, the build's own output cut short by a kill, removed with `--force` only when nothing in it differs from its `HEAD` but files not written yet or untracked files with exactly their commit's bytes and mode, every submodule path missing or an empty folder, no ignored work, and its `HEAD` is found elsewhere; a delete or folder remove leaves such a spare alone while a prep holds the builder lock, and that prep retires it at the end of its round when the home it began with is no longer home), installs under the folder lock a workbench delete holds after re-reading the workbench and its home folder, and marks its build ready under the placement lock with a few small git calls only, never waiting there for the repository's worktree lock (the full-tree check runs before it), after re-reading the workbench (deleted or re-homed → its build is removed); a failed codex install leaves it unmarked, and the next prep installs again in place only when, read under the placement lock, it is unmarked and `SpareReusable` (RepairSpare's own refusals: held, dirty, ignored work) allows it. A start re-reads its row right after taking the placement lock, so a start queued behind a workbench delete makes and claims nothing. A `workbench folder remove` or `workbench folder locate` of the home folder retires the old home's spare with the delete's rules, under the placement lock taken before the home moves, keeping a `wt/spare-<id>` branch that neither holds the workbench's spare nor carries the build's record, and returns its notes in its JSON for the Desktop. `spare-` names are never handed out as session slugs.

**Why locked:** the owner waited 12–13 s for a new session (ask #2019); a later change that puts a checkout or a `claude` call back on the click path brings that back without a visible failure, and a spare touched outside the placement lock could be claimed half-repaired or handed to two starts.

**Test guards:**
- `internal/sessionstart/spare_test.go` — `TestSPARE01_StartWithReadySpareRunsNoCheckoutAndNoClaude`, `TestSPARE03_NoReadySpareCreatesAsToday`, `TestSPARE10_TwoStartsOneClaim`, `TestSPARE13_ClaimErrorStartsInTheFolder`
- `internal/workbenchgit/spare_test.go` — `TestSPARE01_NamesAndReadyReason`, `TestSPARE02_ClaimLandsOnFolderHead`, `TestSPARE03_NoReadySpareMeansNoClaim`, `TestSPARE04_*` (broken, dirty, held, initializing, replaced clone: repaired or kept, never claimed), `TestSPARE07_SpareSlugNeverHandedOut`, `TestSPARE13_ClaimFailingAtOrAfterMove`
- `internal/devpack/mcp_linked_test.go` — `TestSPARE09_LinkedWorktreeInstallSkipsAddWhenRegistered`; `cmd/workbench_worktree_test.go::TestSPARE08_ForgetInLinkedWorktreeKeepsMainRegistration`
- `cmd/workbench_worktree_spare_test.go::TestSPARE11_NonGitFolderPreparesNothing`
- `internal/sessioncleanup/spare_test.go::TestSPARE05_ReadySpareSurvivesCleanup`; `cmd/workbench_cleanup_test.go` — `TestSPARE06_WorkbenchDeleteRemovesItsSpare`, `TestSPARE06_UnreadableHeldBranchesLeaveTheSpareNamed`, `TestSPARE06_DeleteRemovesAnInstalledSpareBeforeTheExcludesGo`, `TestSPARE06_FailedRowDeleteKeepsPROJ02Order`
- supporting: `cmd/workbench_worktree_spare_test.go` (`TestSpareCommandBuildsMarksAndIsIdempotent` — the install leaves the spare clean, `TestSpareCommandSecondBuilderExits`, `TestSpareCommandDeletedWorkbenchRemovesItsBuild`, `TestSpareCommandRepairsAnInterruptedSpare`, `TestInstallWorktreeFilesRunsNoClaudeInAClaimedSpare`, `TestInstallWorktreeFilesAddsTheRegistrationWhenItCannotBeConfirmed`, `TestSparePrepHoldsThePlacementLockOnlyForSmallGitCalls`, `TestSpareInstallWaitsForAWorkbenchDeleteUnderTheFolderLock`, `TestSpareCodexTrustFailureLeavesItUnmarkedUntilTheNextPrep`, `TestSpareFailureIsLoggedForTheOwner`, `TestSparePrepGetsTheStartsWorkspace`, `TestSpareInstallFailureIsRetriedInPlace`, `TestSpareMarkLetsThePlacementLockGoWhileTheWorktreesAreBusy`, `TestSpareBuiltForAnOldHomeIsRemoved`, `TestSpareReadyWithAFailedInstallIsLoggedAsReady`, `TestSparePrepNeverAdoptsASpareAClaimIsWorkingOn`, `TestSpareMarkedForAnOldHomeIsRemovedAfterTheMark`, `TestSparePrepRunsAgainForAStartThatAskedWhileItBuilt`, `TestSparePrepRunsOnceWithoutARequest`, `TestSparePopulateKilledHalfWayIsRemovedAndRebuilt`, `TestSparePrepLeavesAForeignTreeAtTheSparePath`, `TestSparePrepHoldsNoLockInTheBackgroundBand`, `TestSparePopulateKilledWithTheOwnersFileIsKept`), `cmd/workbench_folder_test.go` (`TestFolderRemoveOfTheHomeRetiresItsSpare`, `TestFolderRemoveOfTheHomeKeepsAnUnmadeSpareBranch`), `cmd/workbench_cleanup_test.go::TestSpareDeleteLeavesABuildInProgressToItsPrep`, `WatchtowerDesktop/Tests/WorkbenchFolderRemoveTests.swift::testRemoveShowsTheSpareNotes`, `internal/workbenchgit/spare_owner_test.go`, `internal/workbenchgit/spare_mark_test.go::TestSymlinkedWorkbenchFolderIsNeverFollowed`, `internal/sessionstart/spare_test.go::TestStartWhoseRowWentWhileItWaitedMakesNoWorktree`, `internal/workbenchgit/spare_mark_test.go`, `internal/sessionstart/spare_test.go` (`TestSpareAskedForAfterAFolderStartOfAGitWorkbenchOnly`, `TestPrepareClaimsOnlyForTheWorkbenchFolder`), the rest of `internal/workbenchgit/spare_test.go`

**Locked since:** 2026-12-02

## SDEC-01 — a decision's `decided_by` is derived by Go, never from the agent's words

**Status:** Enforced (Go; migration `00219` and the `record_decision` tool, #2640, owner approved in ask #2123; amended 2026-12-30 for `watchman_decision_record`, spec `2026-12-29-watchman-manager-design.md` §5.7, D31, owner approved in ask #3503)

**Observable:** `session_decisions.decided_by` is `owner`, `watchman` or `agent` (a CHECK), and is set by Go at write time, never taken from tool arguments (`record_decision` has no such argument). For `record_decision`, `owner` = the decision's `ask_id` names an ask filed by this session, answered (not dismissed) and whose answer the twin did not write, or an `owner_quote` verified against an owner turn of the session's transcripts (a contiguous run of whole words of one owner turn with at least 3 words, or the whole owner turn; only prose punctuation around a token holding a letter or digit is ignored, so `-1` is never `1` and U+2212 `−1` is never `1`; a token whose every rune is a Unicode dash (category Pd) or an ellipsis is dropped, and any other token without a letter or digit — an operator such as `<`, `>`, `=`, `+`, `*?` — is kept verbatim, must match and is no word toward the 3, so `retries > 3` is never `retries < 3` and `*?` is never `*`); `watchman` = this session's ask whose answer the twin wrote (`db.WatchmanWroteAskAnswer`: a question answered, a review approved or sent back, or a park/hand-back text starting the answer's note, its first free answer or one of its first question's labels, where the twin writes it — never on a review or folder-suggestion ask, which the twin's text answer never writes); `agent` = neither. A line Watchtower types into a session (a review or spec review line, the spec review thread's question, a hand-off, a Watchman line, an agent-message delivery note, an ask answer) is never an owner turn, nor is a teammate envelope the parser kept whole, a `!` command's output, or the agent-written question and choice of a Watchman correction — also when wrapped in a bracketed paste or pasted beside the owner's draft: a record containing any Watchtower or agent marker anywhere (unwrapped, substring) is never owner evidence, false refusals accepted; only a record that opens with a Watchman correction and holds no other marker keeps the owner's words after it. A record that carries any harness block (reminder, task notification, teammate message) is never owner evidence; false refusals accepted — the check reads the raw record text, before any strip, trim, unwrap or rewrite, in every dialect (the feed still shows the record as before). A launch prompt is never an owner turn — matched on the whole text, keyed on its letters and digits only (three fingerprints, any matching drops the replay: other runes removed inside words, turned into spaces, or all letters and digits run together; words case-folded), so a drifted replay is dropped too — and that holds whoever launched the tab (the owner's start sheet, a work-on prompt, a parent agent's sub-session brief, Watchman's next start): the first owner message of every conversation of the tab's ledger is dropped, and so is every other owner turn, in any conversation and in any order, whose text, normalized as the quote matcher sees it (case, spacing, prose punctuation), equals any of those first messages (a resumed conversation another tab started, a fork or a replayed history — including A→B→A, where B's launch replayed into resumed A precedes B). Accepted cost: the owner's first message after a `/clear` (or the first one they typed in a tab launched without a prompt), and any owner message equal to a launch prompt, even one written before that launch, cannot be quoted — a refusal, never a forged owner. For `record_decision`, an unverified quote, an open, withdrawn or dismissed ask, another session's or workbench's ask, or both sources at once are refused, never stored; a retry of a stored decision answers its stored `decided_by` without checking its evidence again.

**The second writer, the Watchman chat:** `watchman_decision_record` (`internal/watchmangoal`) records a decision the owner states in a goal's Watchman chat. It also writes `decided_by = 'owner'`, set by Go (the tool has no `decided_by` argument), and only in a turn that the owner's own message opened there: a check-in (also the owner's rerun of one), an unattended turn, a message with no text and a chat marked as built on Live Slack answers are refused, and nothing is written. The row has no session and no ask, and no session, ask or transcript is checked. The `decision` text is the model's wording, so `owner` on such a row says that the decision was recorded in the owner's turn, not that the owner wrote or checked that text. `owner_quote` is stored only when the model's quote equals the owner's whole message of this turn or one whole answer of a card's reply (at most 300 characters; equality and what counts as one whole answer are in `docs/features/session-decisions.md`), and what is stored is the store's text, never the model's copy; any other quote is dropped and the row is still `owner`, with an empty `owner_quote` (an empty `owner_quote` argument is refused). A message that holds a line of Watchtower's or of another agent, a marked paste or other text of the app is never a quote; a plain-text paste is not detected and counts as the owner's text.

**Why locked:** the journal is how the owner audits what was decided on their behalf; if the agent could write `owner`, a decision the agent made alone would read as approved.

**Test guards:**
- `internal/db/session_decisions_test.go::TestInsertSessionDecision_CheckRejectsUnknownDecidedBy` (the column's domain)
- `internal/tools/workbench_decisions_test.go::TestRecordDecision_DecidedByArgRejected` (a call naming `decided_by` is refused, nothing written)
- `internal/tools/workbench_decisions_test.go`: `TestRecordDecision_AgentByDefault`, `…_AnsweredOwnAskIsOwner`, `…_TwinAnsweredAskIsWatchman`, `…_OpenAskRefused`, `…_OtherSessionAskRefused`, `…_OtherWorkbenchAskRefused`, `…_AutomationAskRefused`, `…_QuoteMatchedIsOwner`, `…_QuoteMissingRefused`, `…_QuoteTooShortRefused`, `…_AskAndQuoteTogetherRefused` (the derivation)
- `internal/tools/workbench_decisions_test.go`: `TestRecordDecision_TwinApprovedReviewAskIsWatchman`, `…_HandBackThenOwnerAnsweredIsOwner`, `…_OwnerAnswerMentioningAParkIsOwner`, `…_DismissedAskRefused`, `…_DuplicateKeepsStoredDecidedBy`, `…_RetryAfterTranscriptGoneIsDuplicate`
- `internal/sessionfeed/owner_quote_test.go`: `TestMatchOwnerQuote_*` (incl. `…_SignsAreKeptProsePunctuationIsNot`, `…_DashesAreNoWords`, `…_OperatorsAreKept`, `…_SymbolTokensVerbatimAndUnicodeDashes`), `TestNormalizeQuote`, `TestMatchOwnerQuote_CaseFolding`, `TestOwnerTurns_SkipsAgentAndAskAnswerLines`, `TestOwnerTurns_InlineDeliveryBesideDraftLeftOut`, `TestOwnerTurns_ReminderInsideCorrectionLeftOut`, `TestOwnerTurns_HarnessContentNeverEvidence` (owner turns only, the quote rule on whole words)
- `internal/sessionfeed/parse_test.go::TestParse_SpecReviewAndDeliveryLinesAreWatchtower`, `cmd/record_decision_wiring_test.go`: `TestRecordDecisionWiring_WatchtowerTypedLinesAreNotOwnerWords`, `…_WatchmanCorrectionOwnerWordsQuotable` (Watchtower-typed text is not owner words)
- `cmd/record_decision_wiring_test.go`: `TestOwnerTurns_LaunchPromptIsNeverOwnerWords`, `TestOwnerTurns_LaunchPromptDroppedInEveryConversation`, `TestOwnerTurns_DriftedLaunchReplayDropped`, `TestOwnerTurns_LaterLaunchDropsEarlierEqualTurn`, `TestOwnerTurns_ResumedConversationReplayOfLaterLaunchDropped`, `TestLaunchKeys`, `TestOwnerTurns_LaunchReplayDroppedByEitherKey`, `TestOwnerTurns_LaunchReplayDriftedBothWaysDropped`, `TestRecordDecisionWiring_CorrectionLaunchReplayNotQuotable` (a launch prompt is not owner words)
- `internal/watchmanact/park_label_test.go::TestParkTextStoredAsALabelIsTheTwinsAnswer` (a park text stored as a label by the twin's real answer path is the twin's), `…::TestParkedReviewAnsweredByOwnerIsTheOwners` (a parked review the owner answered is his, whatever label he chose)
- `internal/watchmangoal/decision_record_test.go`: `TestDecisionRecord_RefusedInACheckin`, `…_LiveSlackChat`, `…_SameDecisionOnce`, `…_SameDecisionAtOnce`, `…_Validates`, `internal/orchestrator/checkin_gate_test.go::TestCheckin_DecisionRefused`, `internal/orchestrator/access_test.go::TestParseAccess_WatchmanActsInsideItsList` (the chat tool: only in the owner's turn)
- `internal/watchmangoal/owner_quote_test.go`: `TestDecisionRecord_WholeMessage`, `…_MessageLength`, `…_NoTextInTheMessage`, `…_NoPartOfAMessage`, `…_AppTextInTheMessage`, `…_CardAnswers` (the chat tool's quote: the whole message, one whole card answer, or none)

**Locked since:** 2026-12-04

## SDEC-02 — the session decisions journal is append-only

**Status:** Enforced (Go and Swift source scan; migration `00219`, #2640, owner approved in ask #2123)

**Observable:** no source — Go under `internal/` and `cmd/`, SQL outside the migrations, Swift under the Desktop, the Kit and the phone — names an `UPDATE`, `DELETE FROM`, `REPLACE INTO` or `INSERT OR REPLACE INTO` of `session_decisions`. A retried `record_decision` hits `UNIQUE (session_id, decision)` and returns the existing row (`InsertSessionDecision`, `ON CONFLICT DO NOTHING`). A row leaves the table only with its workbench (`ON DELETE CASCADE`); a deleted session, target or ask only nulls its link. The folder merge re-keys `workbench_id` through the plain `opMove` entry in `mergeTables` and never drops or dedupes.

**Why locked:** an edited or removed decision rewrites the record of what the owner and the agent agreed.

**Test guards:**
- `internal/db/session_decisions_guard_test.go::TestSDEC02_SessionDecisionsAreAppendOnly` (and `TestSDEC02_GuardPatternCatchesEveryWriteForm`, which pins the scan's pattern)
- `internal/workbenchfolders/merge_test.go::TestSDEC02_MergeRekeysSessionDecisions`
- supporting: `internal/db/session_decisions_test.go` (`TestInsertSessionDecision_DuplicateReturnsExisting`, `TestSessionDecisions_SessionDeleteKeepsRow`, `TestSessionDecisions_WorkbenchDeleteCascades`), `internal/workbenchfolders/merge_test.go::TestMergeMovesSessionDecisions`

**Locked since:** 2026-12-04

## v1 limits and notes (accepted)

- **Status rollup bounds (PROJ-05).** The ancestor walk stops after 256
  levels, and a `parent_id` cycle (no writer creates one, nothing forbids
  it) is skipped by the one-time recompute and, when a member changes, ends
  with its members sharing whatever status the walk reached. A full-row write
  of a parent loaded before a child changed (`db.UpdateTarget` with a stale
  struct) puts the old status back as if set explicitly; the next child
  change re-derives it. A `snoozed` child counts as not started, and the live
  rule re-derives a snoozed parent (leaving `snooze_until` set; nothing
  snoozes a workbench target today). A parent the rollup dismissed (all its
  children dismissed) stays dismissed even if a child is reopened later —
  dismissed is terminal for the rollup (owner decision 2026-09-30); set it
  back by hand. A parent status the rollup replaces gets no board marker;
  #119's status history records rollup changes with actor `system`.

- **TCC attribution (owner decision 2026-09-30).** A workbench folder under a
  TCC-protected location (`~/Documents`, `~/Desktop`, `~/Downloads`, cloud
  drives under `~/Library/CloudStorage`) can make macOS show a privacy prompt
  attributed to Watchtower, because the Desktop reads the folder (the FILES
  tree, the Files pane) and launches `claude` from its own process. Accepted for the POC — the Desktop
  warns at create; the real fix (read and launch outside the app process) is a
  follow-up before any non-dogfood use.
- **Full read tool set in a workbench session.** `watchtower mcp --workbench N`
  mounts every read tool plain `watchtower mcp` does, and
  `get_today_briefing` includes the WORKBENCHES block of every workbench. DEV-06's
  scoping is a guardrail on Watchtower's own tools only — the agent runs as the
  owner with a shell, so Claude Code's own permission prompt is the real
  boundary.
- **Target images (board target #117).** (a) *TCC:* the agent may name an
  image anywhere on disk; when its Claude Code session runs in the Desktop's
  embedded terminal, reading a file under `~/Desktop`, `~/Documents` or
  `~/Downloads` (where macOS saves screenshots) is attributed to Watchtower
  and may show a privacy prompt — the same class as the TCC note above, now
  reachable from an image path rather than only the workbench folder. A denied
  read is refused with the OS cause and a hint to copy the file elsewhere.
  Accepted by the owner 2026-10-01 as a known v1 limit: on a denied read
  the agent asks the owner to copy the file elsewhere. (b) *Concurrent sessions:* a failed write discards only
  the copies it created, but a detach in one session — or a failed write
  whose fresh copy another session reused for the same content in the
  meantime — can remove a copy the other session has not yet committed a row
  for (no multi-agent locking); that row then names a missing file, which the
  Desktop shows as "Missing". (c) Stored paths are absolute: after the data
  directory moves, cleanup leaves the old copies behind (it never touches a
  path outside the current store). (d) A session still connected during
  `workbench delete` can re-create an empty `project_files/<id>/`.
- **Audit rows outlive their workbench.** `agent_actions` rows with
  `context_type='project'` are kept after a workbench delete as audit history
  and are never shown on the Inbox action strip.
- **An owner reply reopens a closed thread.** New-for-agent reads only open
  threads, so an owner reply under a `resolved` or `outdated` root reopens
  that root in the same write (Go `AddWorkbenchCommentTx` ↔ Swift
  `WorkbenchQueries.reply`); otherwise the reply would silently never reach
  the agent. An agent reply never reopens a thread. (Comments are on targets
  only since 2026-10-03; the document re-anchoring that could mark a root
  `outdated` is gone with attached documents.)

- **Board language is advisory.** It is an instruction to the agent (brief, `workbench_info`, skill) — always the session's language — never enforced on a write: a target written in another language is accepted, and nothing already on the board is translated.

- **Owner asks (2026-10-03, PROJ-12/13).** (a) The `Stop` prompt hook costs
  one fast-model call per agent stop of a workbench session (about 1–2 s);
  it may miss a plain-text request (told to pass when unsure), and an agent
  that filed an ask without naming it gets one extra nudge (then
  the prompt tells it to pass on `stop_hook_active`). (b) After a stop the ask guard blocks, the
  session's PROJ-11 state reads Stopped (and may post its "stopped" notice
  while the app is inactive) until the nudged turn's first tool result — or
  Waiting for you once the nudged agent files the ask, Finished once it calls
  `finish_session`: the drift `Stop` hook runs in parallel and records
  `waiting` whenever it lets the turn end, and the next main-thread
  `PostToolUse` records `working` (board #367). (Until 2026-10-03 this read
  "waiting for you"; the session report's state set answered the owner's
  #323 question.) (c) A `claude` in an
  external terminal files session-less asks, delivered by the brief only;
  a nested `claude -p` that inherited `WATCHTOWER_TERMINAL_SESSION_ID` files
  as its session. (d) Codex-run sessions get the ask tools but no hooks (until
  2026-10-12; since board #399 a codex session in a workbench terminal runs the
  same hooks, PROJ-11/13, and only a codex outside one gets none).
  (e) Margin comments anchor on the ask's snapshot, never on the live file; a
  later round is a new ask. (f) The delivery line always names the
  `watchtower-workbench` skill, so a pre-rename folder reads a skill name it
  lacks until Re-run Setup. (g) Without git installed, a folder inside a
  repository is listed by the walk, which knows no ignore rules; the daemon's
  mtime gate is whole seconds, so an edit in the same second as its last
  render waits for the next change or an explicit trigger. (h) Since
  2026-10-04 (board #379) the answer's Return trusts the hook state of the
  current run: a session whose hooks wrote nothing this run (a folder
  without the session state hooks) only gets the paste. Since 2026-10-07
  (board #396) the SessionStart hook marks a launch or a resume with them,
  so a fresh run counts as reported — the mark is written by the CLI
  binary, no Re-run Setup needed, but a session started before the update
  has no mark until its first hook state, and an answer in the second
  between the launch and the app's first read after the mark only gets
  the paste. A turn the agent starts by itself (no `UserPromptSubmit`: a
  teammate message, a wakeup) leaves the mark until its first tool result;
  an answer meanwhile is queued by Claude Code as with `working`, and a
  permission prompt in that turn is reported by its `Notification` hook as
  in any other. The residual risk of the 2026-10-07 extension: a hook
  write that is lost, not only late (an `approval` write failing on
  `SQLITE_BUSY` past its 1 s busy timeout, a hook process killed), leaves
  the mark — like any earlier state — vouching for a prompt with no
  dialog, so the Return may confirm that dialog's default. When the
  owner's own Return during the pause really sent the line and the read
  after the pause failed or a dialog is still shown at that read, the line
  counts as still typed and a (safe)
  false "press Return" bar shows — the same as before the extension. The
  reverse is not caught: a permission prompt that opened during the pause
  and was answered by that same owner Return (the app's state still stale)
  is gone by the read, so the line counts as sent — no bar, no tracked
  draft — though its text may still sit in the input box, and the next
  delivery's Return could send both as one message. It needs a prompt to
  open and be answered within the 500 ms pause; for answers so since the
  #388 fix, for hand-offs since its review round (accepted over the false
  bar). Not seen, so
  the Return goes there: a permission prompt whose async hook write has not
  landed by the re-read after the 500 ms pause, and a TUI dialog the hooks
  do not report (not a permission prompt). A permission prompt declined or
  dismissed with Esc writes no hook, so `approval` stays until the next one
  (the owner's next prompt, or Claude Code's idle notice about a minute
  later): a held answer waits that long — never sent on a timer; after a
  minute its bar says it is still waiting and that Dismiss sends it through
  the session's brief instead. The prompt's draft is tracked from the
  owner's keystrokes and the app's own pastes only, and errs toward a draft.
  The rule: input submits only when it ends in a CR that does not directly
  follow ESC and the last printable byte the owner typed or pasted before
  that CR (escape sequences — cursor keys, paste brackets — skipped, across
  earlier inputs) is not `\`; every other input leaves a draft. So a draft
  cleared with Ctrl-C or Esc still counts and the next line is then only
  pasted. Keys typed while
  the app still shows `needsApproval` (the 1 s poll and the hook's latency
  after the dialog closes) count as the dialog's, so text typed in that
  second may be submitted with the answer. The 500 ms pause is a timing
  choice, checked by hand against Claude Code, not by a test.

- **Owner asks v2 (2026-10-11, PROJ-13 rewritten, board #395/#501/#503).**
  (a) of the owner-asks note above now reads: one light-tier call per Stop
  through Watchtower's provider registry (also on `stop_hook_active`, none
  on an empty message or a continued turn outside a Desktop terminal row),
  up to the 20 s budget inside the 30 s hook timeout; on codex the final
  message goes to OpenAI (business D1). Until Repair a folder keeps the old
  prompt hook, which bounces every Chat question as before; `integrate
  status` reports `ask_guard: false` for it. (b) Presence knows no idle
  keyboard: an owner idle in front of the session is caught only by the
  10-minute rule. (c) A chat question pending when its session's process
  ends is never raised; the next run's mark clears it. (d) Watchtower never
  withdraws a raised ask by itself; the skill tells the agent to withdraw it
  when the owner answered in the terminal (no mechanical check). (e) A
  Desktop that hangs or crashes leaves the presence row stale; Go trusts it
  for 90 s, so for up to 90 s a question may pass to an owner who is gone —
  the escalation runs on the Desktop and does not run while it is down. (f)
  The level is stored once, when the ask is filed; asks filed before
  migration `00107` stay Full. (g) `workbench asks --json` is read-only: an
  answer from another client is the planned next step (spec Part 10.3) and
  will need a PROJ-12 amendment.

- **Session agent state ordering and subagents (PROJ-11, board #367).**
  (a) Closed 2026-10-04 by board #368 (events of a turn are ordered by the
  turn, see PROJ-11). What still orders by hook-process start time: a tool
  call the transcript cannot place (no `tool_use_id`, an unreadable
  transcript, more than 16 MiB from the turn end on either side), and a
  turn that ended on a `StopFailure` (async, so it records no turn end); and
  an ended turn's tool result that lands before the Stop hook's first
  turn-end write (the Stop's database open) over `waiting` or `approval`
  clears `finished_at`, which the Stop's `waiting` does not restore.
  (b) A subagent's permission prompt (`Notification`) moves the
  row from `waiting` to `approval`, and after the grant the subagent's
  `PostToolUse` records `working` while the main turn is still stopped.
  (c) Closed 2026-11-06 by board #988 (ask #525): a turn started without
  a prompt reads Working from its first main-thread tool start
  (`PreToolUse`), and a failed tool (`PostToolUseFailure`) counts too. What
  remains: a turn with no prompt that runs no main-thread tool (a reply in
  text only) reads Stopped until its Stop, and a folder not yet repaired has
  neither hook. (d) Subagent detection relies solely on the `agent_id` field
  of the hook input; an input without it is treated as the main thread's.
  The background count (board #411, 2026-10-10): whether `SubagentStop`
  fires for a killed or crashed subagent is unverified (the count then waits
  for the next main turn, Stop or run, or the staleness probe); once two
  failed probes showed a count as over (display only, nothing written), a
  subagent that reports again revives Agents working, so a later Stop
  announces "stopped" a second time (the known double notice); idle
  teammates and background shells are not counted, so a session running only
  those reads Stopped; a Claude Code without `background_tasks` in its Stop input stores no count and
  shows Stopped as before; and a folder needs Re-run Setup (or Repair) once
  for the `SubagentStop` entry — until then nothing lowers the count before
  the main agent's next turn. Teammates (board #543, 2026-10-11): a
  teammate counts only from a Stop that sees its turn open, so one that
  starts working while the row reads Stopped (a message from another idle
  teammate, its own background shell finishing) shows from the main agent's
  next Stop; a teammate or subagent waiting on its own background shell is
  idle to the hooks and not counted; only in-process teammates fire hooks in
  the lead's session (one in its own terminal pane is another session); a
  teammate killed mid-turn keeps its open turn until no teammate is listed
  or the run ends, and meanwhile can stand in for another listed teammate;
  the async `SubagentStart` must land before the lead's Stop reads the turns
  (never close in the captures, not guaranteed); the async hooks also commit
  in any order, so when one teammate hands work to another the first one's
  `SubagentStop` can land before the second one's `SubagentStart` and lower
  the count to 0 (Stopped until the lead's next Stop), and two
  `SubagentStop`s landing out of their stamp order leave the count at 1
  until the lead wakes (a later report never lowers below an older one's
  view: the older one is refused by the time guard pinned in
  `TestProj11_SubagentStopOnlyLowersTheCount`); a lost `SubagentStop` (a
  failed async hook) keeps that teammate's turn open while any teammate is
  listed; and a folder needs Re-run
  Setup (or Repair) once more for the `SubagentStart` entry — until then no
  teammate counts, as before. The probe reads Claude Code's session registry, an
  undocumented Claude Code internal: a change in it loses the probe and the
  count ends at the first stale probe, as Stopped, never stuck (when no
  entry file decodes at all, or `ps` cannot answer for a live pid, the probe
  fails instead and only the display ends, after two failed probes). The probe
  reads `~/.claude` only, never `CLAUDE_CONFIG_DIR` (the transcript readers'
  rule): a `claude` started with a custom `CLAUDE_CONFIG_DIR` is not found,
  so its count ends at the first stale probe. The row
  follows the registry, so a hung subagent keeps it Agents working for as
  long as Claude Code reports work in flight. Not measured on Claude Code
  2.1.295: a never-ending background shell, workflows, a hung or killed
  subagent. A probe that keeps failing ends only the display (two failed
  probes); the stored count stays until the next main turn, Stop or run.
  The peer-messaging ping is recorded (spec
  `docs/superpowers/specs/2026-10-10-session-background-agents-design.md`,
  Appendix B; board #481) but not built.

- **Board archive (PROJ-15).** SQLite cannot push a `project_id` filter
  into the recursive, grouped view, so every board read, `get_target` and
  session `list_targets` computes the archive over all workbench targets in
  the database, every workbench's (about 3 µs per target — fine at today's
  sizes; a 2000-target board is pinned by `TestProj15_LargeBoardReadIsFast`). Nothing is stored, so the Desktop
  board notices a target ageing into the archive only at its next reload
  (any board change, Refresh, reopening the pane), not at the exact minute.
  Restore is reopening: there is no per-target Unarchive action (owner
  decision D), since a target taken out of the archive but still closed for
  longer than the setting would be archived again on the next read. "Undo
  Archive Now" (board #415) forgets the workbench's `archived_through`
  moment as a whole — one moment per workbench, so it undoes every earlier
  click, and what the age rule archives stays archived; a close in the
  click's own second is archived with the rest (second precision, `<=`). The setting is the
  owner's (Desktop menu); the agent cannot change it. A close time that does
  not parse as a date (every writer stores ISO-8601 UTC, so none is known)
  keeps its target and every ancestor out of the archive, so an archived
  target's whole subtree stays archived (guard
  `TestProj15_UnparseableCloseTimeKeepsTheChain`).

- **Sessions panel (board #480/#534, PROJ-11/17; owner decisions in asks
  #194/#195).** Not contracts — the panel's layout and keys, written down so
  a change is a decision, not a drift. (a) *Finished group:* a session that
  is finished with no open ask (live or not) folds into "▸ N finished" at the
  bottom of SESSIONS, most recently finished first; Ready to check, a
  finished session with an open question and every other state stay in the
  main list in the saved drag order (`SessionPanelSections`). The fold is
  remembered per workbench. The session on screen never jumps: one that
  finishes in front of the owner keeps its main-list slot until another
  session is shown, and one shown from a folded group appears as a pinned
  row under the header without opening the fold; a session resumed from the
  group returns to the main list. (b) *Numbers:* ⌘1…⌘9 follow the main list,
  then the group's rows only while it is open (a pinned row gets no
  number); the session switcher and Go to… list every group row after the
  main rows. (c) *Quick delete:* the ✕ and ⌘⌫ without a dialog only for a
  session whose agent is not working (PROJ-17's list); standalone terminals
  get no ✕ and always confirm, then get the same Undo. (d) *Keyboard (ask
  #195):* a row click keeps sending the keyboard into the session's
  terminal; the panel takes it on a click on its empty space, the SESSIONS
  label, the group header, a ✕ or the Undo button, and then owns ⌘⌫, ↑ ↓,
  Return, Esc (back to the terminal), ⌘Z and Tab — only in the key window
  with no sheet up; elsewhere those keys belong to the terminal or the
  editor. (e) *Undo bar:* "Session deleted — Undo" / "N sessions deleted —
  Undo" in its own bar under the session list (over the page while the
  panel is hidden). (f) *Limits:* a crash or `kill -9` inside the 5 s window
  keeps the row (listed again on the next launch); the phone's session list
  follows the hub's 30 s full tick, so it may still list a hidden row and
  shows an undone one again only on the next tick; a late async hook of the
  killed process may still write the row's state, which Undo then shows.
  (g) *A goal's fold (#1509, ask #1764):* while Watchman has a goal with
  several live sessions, all but the one that shows its Watchman view fold
  under that row by the rules of (a), (b) and (d): closed by default and
  remembered per goal and workbench, saved order, the session on screen
  stays visible under a closed fold, ⌘1…⌘9 number the folded rows only
  while the fold is open, the switcher and Go to… list them all, ↑ ↓ pass
  over the fold's line. The finished group keeps its rules; a finished
  session of such a goal goes there even while its parent is at work.

- **Session cleanup (board #535, PROJ-18; spec
  `docs/superpowers/specs/2026-10-12-session-cleanup-design.md` §1).**
  Deferred, recorded and not built: Xcode DerivedData of `WatchtowerMobile`
  builds made from a worktree; scratch files and binaries in `/tmp` and the
  Claude scratchpad; squash-merged branches whose remote branch is already
  deleted (kept, reported as not on the remote and not in the default
  branch — delete by hand; a later version can match the PR cache once it
  stores the head sha); LaunchServices entries of builds outside the
  workbench folder (sibling `../<repo>-<name>` worktrees removed by hand
  earlier); an automatic prompt when a session turns Finished; a fetch
  inside the command (the skill tells the agent to `git fetch` first, so a
  branch merged on the remote but not fetched is kept as unpushed); cleanup
  of a `kind = 'shell'` session (no hooks, so no ledger — the sweep covers
  it). Also: the ledger keeps at most 64 worktree/branch pairs per session
  (later ones are dropped with one stderr line; declared `--worktree`/
  `--branch` candidates and the sweep still reach them); a worktree made and
  entered by a tool that sent no hook from inside it is found only through a
  target's branch, a declared candidate or the sweep; sizes are allocated
  blocks with a 20 s walk budget per worktree ("size unknown" past it; up to 4 measured at a time) and
  APFS clones share blocks, so the space actually freed can be less than the
  "~" figure; the sweep never signals processes; the one-time sweep hint plans in the background only after the Workbench page stayed on screen 30 s, one hint plan app-wide at a time, stopped after 5 minutes or when the page is left; when the worktrees take 1 GB or less it is snoozed for 7 days (`projects.cleanupHintCheckedAt.<id>`), and only when every worktree was measured — otherwise it checks again at the next launch; a future stamp counts as due, a failed or timed-out plan waits for the next launch, and once the banner went up or the sweep sheet was opened (`projects.cleanupHintShown.<id>`) it never runs for that workbench again.

## Changelog

- 2027-01-02 (Watchman sub-sessions, #1509, spec `docs/superpowers/specs/2026-12-31-watchman-sub-sessions-view-design.md`, **owner approval: ask #1764**): the **Sessions panel** note beside PROJ-11 gains (g), the fold of a goal's other sessions under the row that shows its Watchman view. Additive; no contract text changed, no guard relaxed or renamed.
- 2027-01-02 (queue in the Mac's embedded chats): **PROJ-02 strengthened**, no guard relaxed or renamed. Deleting a workbench also deletes, in the same transaction, the queued drafts of its spec review threads and reviewer chats (`chat_queued_drafts` under `spec_review_thread.<id>:` and `review_reviewer.<id>:`, exact prefix). Guard: `internal/db/workbenches_test.go::TestDeleteWorkbenchDropsSpecReviewAndReviewerDrafts`.
- 2027-01-01 (contract text check, #4178; owner approval: ask #3551): **PROJ-11** guard name corrected (`TestResolveCodexHookRow_CodexFromEnv`); no guard relaxed.
- 2027-01-01 (contract text check, #4178; owner approval: ask #3551): **PROJ-16** and **PROJ-21** name the Go hub's `TestProj16_NeedsApprovalNeverGetsAPhoneLine` where they named its deleted Swift twin; no guard relaxed.
- 2027-01-01 (contract text check, #4178; owner approval: ask #3551): **PROJ-18** text only: an owner's own clean-up runs the repository's hooks but never its fsmonitor command (`gitbin.OwnerArgs`, `TestProj18_PlantedGitConfigRunsNoCommand`, `TestSystemGit_ReadsAndOwnerWritesArgv`); the sentence said both ran; no guard relaxed.
- 2026-12-30 (Watchman the manager, #3950, spec `docs/superpowers/specs/2026-12-29-watchman-manager-design.md` §5.7, D31, **owner approved in ask #3503**): **SDEC-01 amended** for `watchman_decision_record`, the Watchman chat's writer of `owner` rows; its derivation rule for `record_decision` is unchanged. Guards added, none relaxed.
- 2026-12-30 (Watchman the manager, #3950, spec `docs/superpowers/specs/2026-12-29-watchman-manager-design.md` §4.1, D13, ask #3392): **PROJ-23 and PROJ-26** gain a dated amendment on the wake rule: the number of live sessions under an armed target is bounded by `parallel_sessions`, not one. No guard relaxed or renamed here; docs catch up with the merged code.
- 2026-12-29 (Watchman, sub-sessions, spec `docs/superpowers/specs/2026-12-29-watchman-manager-design.md` §4.3a, **owner approved in ask #3445**): **PROJ-13 amended** — "handed to Watchman (armed directly or via a target" becomes "(armed directly, via a target or through its parent session", so a short text question of a sub-session of a handed session is sent back too. No guard relaxed or renamed; supporting `cmd/watchman_subsession_test.go::TestSubSession_MeetsFinishGateAndStopGuard`. **PROJ-14** keeps its text: its third gate now also meets such a sub-session (`internal/tools/workbench_subsession_watchman_test.go::TestSubSession_MeetsFinishGateAndStopGuard`).
- 2026-12-30 (#3950, the start turn): additive, no guard relaxed or renamed — **PROJ-12**: the hand-over line of a session with a goal also asks what done means, which tasks are left and what blocks the work.
- 2026-12-29 (#3907, the Watchman live hand-over): additive, no guard relaxed or renamed — **PROJ-09** and **PROJ-12**: a handed-over session's `create_targets` nests its new top-level targets under its bound target, the goal's or one under it (a failed session or arming lookup fails it, nothing created), and `set_session_target` warns when the session leaves the goal.
- 2026-12-28 (Antigravity CLI, board #3033, final review): **PROJ-04** — the Antigravity paragraph says what the install does: our MCP entry is known by its name, as Claude Code's registration is, and an install record is never written over a file that is not one, or through a link. New guard: `TestFolderRecord_WriteKeepsWhatIsNotARecord`.
- 2026-12-28 (Antigravity CLI, board #3033, final review): **PROJ-12** — an owner's Return pressed while a line's Return is held leaves that line's end unknown in every case, a give-up included: it is never shown as sent, never offered as unsent and never sent again. This replaces fix round 4's "the owner's own Return wins", text of the branch that no release had; no released guard relaxed or renamed.
- 2026-12-28 (Antigravity CLI, board #3033, the workbench brief): guard names only, no contract text changed — an Antigravity session now gets the same session brief, the owner's instructions (**PROJ-22**) and the channel hint line (**PROJ-26**) included, from its `SessionStart` hook, or from the first `PreInvocation` of a resumed run, which has no `SessionStart`. **PROJ-22** lists three supporting tests.
- 2026-12-28 (Antigravity CLI, board #3033): guard names only, no contract text changed — **PROJ-12** lists `TestAgyNothingSubmittedBeforeFirstHook` and `TestProj12_AgyInsideAnotherAgentsTerminalHoldsNothing`, **PROJ-13** lists `TestProj13_AgyStopFollowsTheMode`.
- 2026-12-27 (Antigravity CLI, board #3033, **owner approved with the agy spec, P2**): **PROJ-12 amended** — an open tool call of an agent that reports no permission prompt holds a pasted line's Return until the call ends, a call that opens during the pause after the paste included; while one is open no text asks for a bare Return. **PROJ-04** covers the agent's two folder files (`.agents/hooks.json`, `.agents/mcp_config.json`) under its existing rules, guards `TestProj04_AgyInstallKeepsOwnerHooks` and `TestProj04_AgyRemovalKeepsOwnerFiles`. **PROJ-11** — its interrupt is read from the transcript. **PROJ-17**: `internal/db/deleting_rows_guard_test.go` allows one more read of a deleting row, `readOpenTools` (one row's calls by id, for the check before a Return and for the write of a hook or the session host): a deleting row's terminal may still show a prompt, and an Undo keeps the row. No guard relaxed or renamed.
- 2026-12-27 (Antigravity CLI, board #3033, fix round 4): **PROJ-12** states three failure paths of that hold: a session folder that cannot be listed counts as a call open for an agent that reports its tool calls; the owner's own Return wins over the run's end; the spec review and the Watchman courier hear the hold's end, and a correction nobody confirmed is stored as such, with no Retry. **PROJ-16** notes the same for the courier. The branch's own unreleased test `TestProj12_UnreadableSessionFolderHoldsNothing` pinned the wrong result for the first and is now `TestProj12_UnreadableSessionFolderHoldsItsOwnAgent`; no released guard relaxed or renamed.
- 2026-12-27 (Antigravity CLI, board #3033, fix round 5): **PROJ-12** — only a pane that saw its run end says that a held Return was not sent; one that lets the run go (Keep Sessions and Quit, an update) leaves the end unknown, and the host tells of a Return before it tells of the exit. New guard `TestProj12_ExitNeverOvertakesTheSubmittedEvent`; no guard relaxed or renamed.
- 2026-12-28 (sub-sessions stayed Not started until clicked, board #1473, owner confirmed the bug and the fix in ask #1549): additive, no guard relaxed or renamed. **PROJ-20** — the open app adopts live runs it did not start, and the host's `List` says whether a client shows a run (`attached`).
- 2026-12-27 (computer-use dialogs drawn in the terminal, board #3700, **owner approved in ask #3202**): **PROJ-11, PROJ-12 and PROJ-21 amended** — a `request_access` or `request_full_control` call shows as Needs approval 3 s after its start and until its own end, holds lines from its start, and is answered only in the terminal, never from the phone, the Mac card, the Stream Deck or by Watchman. PROJ-16 and PROJ-23 hold their lines through the same gate; their entries are unchanged. An agent stopped by an error while its subagent's dialog is open shows Needs approval, not Error (**owner approved in ask #3213**). No guard relaxed or renamed; new guards are listed in the three entries.
- 2026-12-26 (OpenCode under Watchman, board #3542): additive, no guard relaxed or renamed. **PROJ-12**'s rule for a session whose plugin lost its events covers one more path, the session host's typing of a held first prompt (`TestPluginWatch_LostEvents`).
- 2026-12-26 (OpenCode under Watchman, board #3542): additive, no guard relaxed or renamed. **PROJ-13**: an `opencode` session's `question` tool is denied by the same ask guard, mode and reasons as Codex's `request_user_input` (`cmd/workbench_opencode_hooks_test.go::TestOpenCodeAskGuard`).
- 2026-12-26 (board #3668): **PROJ-14 text unchanged, nothing relaxed or renamed.** A session with a journalled stall was refused as being reviewed while no review was queued; a stall no longer stops the review from being queued. New guard `TestProj14_FinishArmedQueuesReviewBesideStall`.
- 2026-12-26 (allowing or denying an agent's request from the Stream Deck, spec `docs/superpowers/specs/2026-12-26-stream-deck-permissions-design.md` §9, **owner approved in ask #3126**): **PROJ-21 amended** — a press on the deck goes through `SessionControl.answerPermission` with `decidedBy` `"Mac"`, after the receiver's checks. No guard relaxed or renamed; new guard `testProj21_DeckPressStoresTheCardsDecision`.
- 2026-12-26 (OpenCode checked live, board #3621): wording only, no guard changed. The limit on who sees an OpenCode session's brief is now captured, not presumed (`internal/harness/opencode/testdata/l1live` B10).
- 2026-12-25 (OpenCode harness, board #3394): strengthening, no guard relaxed or renamed. **PROJ-12 / PROJ-16 / PROJ-23**: a session whose plugin lost its events is held by every pre-paste and pre-Return check, like an approval prompt, until a new run starts (see "events lost" in the session states above); before, only the checks that also hold on `working` did. Hand to Session and the Workchat Stop read the state themselves before the paste and the Esc, for every agent; before, they used the last poll.
- 2026-12-26 (OpenCode, board #3601): under PROJ-11's existing rules, OpenCode's failed turn (its plugin's `session.execution.failed`) is written as Claude Code's `StopFailure` is. The entry's text and its guards are unchanged.
- 2026-12-25 (Copilot, board #3035, **owner approved in ask #3052**): PROJ-11 covers Copilot's interrupt, read from its event log; PROJ-16 holds a phone line for an agent without `midturn_input` until a turn has ended. No guard relaxed or renamed.
- 2026-12-25 (Copilot documentation, #3084): PROJ-27 (Copilot's hook file) and PROJ-28 (start or resume of a Copilot session) added; their guards exist since the Copilot session work. No other entry changed.
- 2026-12-25 (OpenCode harness, board #3646, **owner approved in ask #3094**): **PROJ-22 and PROJ-26 amended, no guard relaxed or renamed** — OpenCode has no SessionStart hook, so its session gets the same brief, the owner's instructions and the channel hint line included, through `workbench-brief.md` in its own session folder.
- 2026-12-27 (Watchman for OpenCode, board #3542, **owner approved in ask #3219**): **PROJ-17 Swift allow list extended, no assertion relaxed** — `testProj17_SwiftDeletingRowsLeaveEveryList` allows two reads of one row by id: `HeldPromptQueries.held` (the row's first prompt not typed yet, also while the row is being deleted) and `TerminalSessionQueries.giveBackHeldLines` (the row's target right before its delete, so the owner's lines in that prompt wait for the next session). Neither puts a row on any list.
- 2026-12-24 (OpenCode harness, board #3394, **owner approved in ask #3029**): **PROJ-17 Swift allow list extended, no assertion relaxed** — `testProj17_SwiftDeletingRowsLeaveEveryList` allows the Swift twin of `DB.SessionRunMark`: `TerminalSessionQueries.runMark` (one row by id: the app asks whether its own run marked itself, also while the row is being deleted; it puts no row on any list).
- 2026-12-24 (OpenCode harness, board #3394, **owner approved in ask #3027**): **PROJ-17 allow list extended, no assertion relaxed** — `TestProj17_DeletingRowsLeaveEveryList` allows one more read that must see deleting rows: `DB.SessionRunMark` (one row by id: a launcher asks whether its own run marked itself, also while the row is being deleted; it puts no row on any list).
- 2026-12-26 (Watchman's deny text, board #1431, **owner approved in ask #1481**): **PROJ-21 amended** — a permission request Watchman sends back to the agent prints what to do instead, not that the owner decides in the morning; every other deny keeps its text. No guard relaxed or renamed; new guard `TestProj21_WatchmanSentBackSaysWhatToDo`.
- 2026-12-25 (approving a review from the Stream Deck, spec `docs/superpowers/specs/2026-12-25-stream-deck-reviews-design.md` §9, **owner approved in ask #3087**): **PROJ-12 amended** — **Approve** pressed on the deck sends the answer the review drawer would build through the same `answerQuick`, under the same gates. No guard relaxed or renamed; new guard `testProj12_DeckApproveStoresTheDrawersAnswerAndDelivery`.
- 2026-12-25 (answering an ask from the Stream Deck, spec `docs/superpowers/specs/2026-12-25-stream-deck-answers-design.md` §10, **owner approved in ask #3046**): **PROJ-12 amended** — a press on the deck goes through `answerQuick`, so the same guarded update and the same delivery gates hold. No guard relaxed or renamed; new guard `testProj12_DeckPressStoresTheCardsAnswerAndDelivery`.
- 2026-12-24 (choosing a phone's access before Link, board #3547, spec `docs/superpowers/specs/2026-12-24-pairing-choose-grants-design.md`, **owner approved in ask #3011**): **PROJ-16 and PROJ-21 amended** — a grant may also be given with its switch on the pairing sheet, saved by Link; no guard renamed or relaxed.
- 2026-12-23 (OpenCode harness, board #3393, **owner approved in ask #2904**): **PROJ-17 allow list extended, no assertion relaxed** — `TestProj17_DeletingRowsLeaveEveryList` allows two more reads that must see deleting rows: `DB.WorkbenchSessionIDs` (a workbench delete removes every row's session folder, and its cascade takes the deleting rows too) and `sessionDirs` in `internal/sessionstart/sweep.go` (one folder's row by id: a deleting row owns its folder until the cascade, so the sweep must not take the folder for an orphan while the delete can still be undone).
- 2026-12-22 (Stop and Clean Up, board #2999, **PROJ-18 amended, owner decisions in asks #2922 and #2928**): besides orphans, the cleanup signals a process in the session's worktrees only when the owner confirmed it, with SIGTERM (a shell also SIGHUP), never one it can tell belongs to an unfinished session; no existing guard is relaxed. PROJ-17 note: Stop and Clean Up joins the actions that exclude each other on a Not fully cleaned row.
- 2026-12-18 (database encryption Stage 3, board #1279; Stage 2 parked item, approved with the spec in ask #1282): **PROJ-13 text unchanged, nothing relaxed or renamed.** The Codex `PreToolUse` ask guard (`workbench ask-guard --agent codex --pre-tool-use`) now prints nothing on stderr either when it cannot read its row (a missing, locked or unreadable database, a bad row, unreadable input), as PROJ-13's "nothing on stdout or stderr" already required; its Stop path keeps its stderr lines. New supporting guard `cmd/workbench_codex_hooks_test.go::TestProj13_CodexPreToolUseSilentOnFailure`; the non-guard `cmd/workbench_hook_row_test.go` now expects an empty stderr from the PreToolUse hook on unreadable input too (stricter).
- 2026-12-21 (lean agent context, #3123, spec `docs/superpowers/specs/2026-12-15-lean-agent-context-design.md`, **owner approved in asks #2677 and #2736**): no PROJ contract change. The installed `watchtower-workbench` skill (pack v32) is a core of at most 14,000 characters; the full wording of more sections is served by `load_skill` with `section` (see `dev-surface.md`). The rule that nothing another agent writes carries owner authority stays in the core.
- 2026-12-17 (workbench skill on demand, target #3174, **owner approved in ask #2718**): no PROJ contract change. The installed `watchtower-workbench` skill (pack v31) is shorter; its rare sections are served by `load_skill` with `section` (see `dev-surface.md`). The Codex copy is still the same bytes. PROJ-07's Stop hook reason now sends the agent to `load_skill watchtower-workbench, section "Keeping the board in step with git"`; `TestProj07_StopHookBlocksOnceWithTheDrift` asserts that wording, plus `TestStopHookReason_NamesTheBoardSection` (the guide serves that section).
- 2026-12-15 (board #3134, **owner approved in ask #2687**): strengthening, no guard relaxed. **PROJ-20 amended for darwin.** Incident: a CLI inside an agent session (no TMPDIR) resolved the host socket under `/tmp` while the Desktop used its TMPDIR folder, so two `watchtower session-host` daemons ran; sub-sessions lived in the `/tmp` one and the Desktop's #1086 relaunch gate, asking only its own host, launched `claude --resume` beside a live agent. The Observable's "darwin is unchanged" is replaced: the darwin host socket is in the `confstr(_CS_DARWIN_USER_TEMP_DIR)` folder, never TMPDIR, in Go and Swift (the twin stays pinned by `internal/sessionhost/testdata/paths.json`, which gains `host_dir` and `legacy` cases); the override is unchanged; Linux is unchanged. Transition: every live-run reader also asks an earlier darwin host at `/tmp`'s or the process TMPDIR's socket (only when it differs from the primary and a socket file is there); a live run there is refused, not adopted (the owner's option), stopped by Start fresh and the stop paths, and counted live by cleanup and placement; one that does not answer counts as live-unknown (nothing starts, stops or is removed). Guard changes: the supporting `TestSocketDirDarwinUnchanged` (`internal/sessionhost/paths_test.go`) (ask #827: darwin = the TMPDIR-derived temp folder) is replaced by `TestSocketDirDarwinIsThePerUserFolderNotTMPDIR` (darwin = the per-user folder whatever TMPDIR says, `/tmp` without one) — stricter, same guarded property that one stable folder is used; the non-guard `TestDefaultSocket` follows. New supporting guards are listed under PROJ-20 ("the darwin host folder and earlier hosts"). Note `docs/features/workbench.md`, `docs/features/go-hub.md`, guide `docs/guide/features/workbench/updates-and-quitting.md`.
- 2026-12-15 (agent bus, #2965, spec `docs/superpowers/specs/2026-12-13-agent-bus-design.md` §8; **a direct message wakes a stopped session — owner approved in ask #2498; the run mark through `/clear` and compact — ask #2649, decision #193**): **PROJ-23 rewritten** — an agent message reaches any session of its own workbench, running or stopped; a stopped one is woken only by the deliverer, through the reopen-locked `Resume`, when `agentbus.Wakeable` allows (Claude Code only, a run mark — `not_started` otherwise —, finished → parent only, open target, armed subtree idle, 3/hour per receiver, 30/day per workbench, an hour's cooldown after a failure), else the row waits (sender told once, 7-day expiry); `folder_gone` refuses or fails a send to a removed folder; the owner chat path is unchanged. Guards renamed in Task 5 (`TestProj23_OnlyALiveSessionOfTheSameWorkbench` → `TestProj23_OnlyASessionOfTheSameWorkbench`, `TestProj23_NeverLaunchesASession` → `TestProj23_WakesOnlyAWakeableSessionWithinLimits`), each still asserting its refusal (a non-peer is refused, a session that is not wakeable never launches). **PROJ-26 added** — channel posts never enter a terminal or context unasked (the brief hint is counts only), nothing an agent posts or sends carries owner authority, a claim has one holder, a wake only within PROJ-23's rule and never over a live run; guarded by the named tests; three were renamed in place to carry the contract (`TestBrief_HintNeverCarriesPostText` → `TestProj26_PostsNeverEnterABriefOrTerminal`, `TestChannel_ForgedPrefixQuoted` → `TestProj26_NoOwnerAuthorityInAPost`, `TestClaim_SecondTakeRefusedHeldBy` → `TestProj26_OneHolderPerKey`, assertions unchanged); the wake promise is guarded by `TestProj23_WakesOnlyAWakeableSessionWithinLimits`. **PROJ-11 text amended** — a conversation switch clears `agent_turns`' turns but keeps the run's mark (`since`), so a cwd reported before `/clear` stays trusted; the Desktop's Start fresh drops the mark and its undo restores it. `TestProj11_NewRunAndConversationSwitchClearTheCount` is unchanged and passes (it allows a mark). No guard relaxed, renamed (beyond the in-place renames above) or split.
- 2026-12-13 (agent browser fix round 2, board #2816; the shared-place rule below is the old MCP entry's and was replaced on 2026-12-19, see that line): the browser registration names no workbench any more (the server reads it from the terminal session), so the PROJ-02 browser step no longer reads the Claude config or the `SessionStart` hook: it removes the entry at the folder's place once no other live folder row of any workbench maps there (a workbench delete leaves its own still-live rows out, `removeDeletedWorkbenchBrowser`). PROJ-02's contract is unchanged — Watchtower's install leaves the folder; only an entry that still serves another live folder stays. Guard `TestPROJ02_UninstallRemovesOnlyItsOwnBrowserEntry` (added the same day on the unmerged branch) is replaced by `TestPROJ02_UninstallKeepsTheBrowserEntryWhileAPlaceIsLive` and `TestPROJ02_WorkbenchDeleteRemovesTheBrowserEntry`.
- 2026-12-13 (agent browser, board #2816, spec `docs/superpowers/specs/2026-12-12-agent-browser-design.md`): **PROJ-02 strengthened**, no guard relaxed or renamed. The folder removal (`removeWorkbenchInstall`: folder remove, workbench delete, merge, stale reinstall) also removes the folder's `watchtower-browser` local MCP registration — only when it is this workbench's (read from the Claude config) and no other live folder of the workbench in the same main checkout still has the workbench's `SessionStart` hook; another workbench's entry and an unreadable one stay. New guard `TestPROJ02_UninstallRemovesOnlyItsOwnBrowserEntry` in `cmd/browser_test.go`, replaced the same day by the two guards named in the entry above (fix round 2).
- 2026-12-12 (phone session close, board #2826, spec `docs/superpowers/specs/2026-12-12-phone-session-close-design.md`, **owner approved in ask #2372**): **PROJ-17 amended** — the hub is a second writer of `terminal_sessions.delete_requested_at` (mark, clear and DELETE on its own stamp), a phone close has a confirmation instead of the Undo window, a close that keeps work clears its mark, and the Desktop drops a row on `session_closed` and refuses Resume of a row the phone is closing. **PROJ-18 amended** — every delete, from the Desktop or the iPhone, applies the session cleanup (`sessioncleanup.ApplyClose`, the same lock and catches, its own 10-minute bound), and the phone's row decision uses the shared reason groups with a stricter rule than the Desktop's. New guards are listed in the two amendments. No guard relaxed; the three new `terminal_sessions` helpers are pure writes, which `TestProj17_DeletingRowsLeaveEveryList` does not count as reads, so its allowlist is unchanged.
- 2026-12-09 (held handover, #2727, spec `docs/superpowers/specs/2026-12-08-watchman-held-handover-design.md`): additive, no guard relaxed — **PROJ-12**: `askanswer.SubmitLineNow` gains an `adjust` parameter (the caller's own view of the session: the stall watch takes the open asks of held handovers out before the state is resolved, in the pre-paste and after-pause re-reads alike); every PROJ-12 gate (hooks reported, no permission prompt, no owner draft, the same stop, hold-if-draft) is unchanged and `adjust` fails closed (an adjust that errors makes the read count as failed): before the paste nothing is typed (`held`); on the re-read after the pause no Return is sent and the ping stays typed in the prompt (`typed`, which the stall watch counts), as PROJ-12 says of any failed re-read. The folder rule above now also says a bench merge carries the merged bench's Watchman goal.
- 2026-12-09 (images from the phone in the workchat, #2764, **owner approved in ask #2288**): **PROJ-16 amended** — the 1–4000 limit of a `session_input` counts the composed line, the sanitized text plus the paths of its `upload_ids`. Every grant and hold rule is unchanged, and the grant is checked before any upload is resolved. New guard `TestProj16_ImagesFromAnUnallowedDeviceTypeNothing`; no guard relaxed or renamed.
- 2026-12-06 (board #1202, **PROJ-13 amended, owner decision in ask #1094**: the question carries the whole text): no guard relaxed; what the soft ask guard records for a full request changes. The old bound (1800 runes, the message's last 1799 after a "…") existed only because the raised Full ask repeated the text in its 2000-rune summary; it cut mid-sentence and dropped the context at the start, and the title, taken from that cut, began with "…". Now the whole message is recorded (`askGuardFullText` only trims it) and the raised ask carries it as q1 only, which asks leave unbounded; the summary is the reason line alone, as for a chat question without context (the drawer, the phone and the CLI all show q1). Every raised ask's title is the question's start without inline Markdown marks (`escalatedTitle`). Guards: `cmd/workbench_askguard_modes_test.go::TestAskGuardFullTextKeepsTheWholeMessage` (replacing `TestAskGuardFullTextKeepsTheEnd`); `cmd/workbench_escalate_test.go::TestEscalateFullRequestKeepsItsLongTextAndTitlesFromTheStart`, `TestEscalateZeroOptionsFromAFullRequestIsFull` (its summary assertion); golden `cmd/testdata/escalate/summaries.json`. Known limit: a full request whose ask payload is over the hub's 64 KiB `askMaxJSONBytes` reaches the phone without its payload ("Open the ask on the Mac", title only); before, the 1800-rune bound kept it under.
- 2026-12-05 (session cleanup HEAD log rule, #2625, **owner approved in ask #2137**; umbrella review follow-ups): **PROJ-18 (c) stricter** — a branch created in the session's worktree is the session's only when the HEAD log entry matched to its birth switched to that very branch; the start read after a rebase is no evidence when any other branch, a `git update-ref`/`git fetch` birth included, was born with the worktree's first entry or a ref log's first line does not parse; a renamed branch is kept, and so is a branch made under a name any ref log records as renamed away since the second before its birth. Accepted known limit named in (c): a worktree added on a pre-existing owner branch born in the same second at the same sha and then rebased explicitly by the session reads like `worktree add -b X; git rebase main`. No guard relaxed, renamed or split; the `TestHeadLog*` tests are listed as supporting.
- 2026-12-04 (session decisions journal, #2640, ask #2123): **PROJ-13 presence note, narrower only** — while a page screen (Clean Up, Agent Settings, the new Decisions screen) covers the workspace, `WorkbenchesViewModel.ownerPresenceScreen()` reports `.other` (`pageCovered`), so a question goes out as an ask rather than chat text; the Decisions screen joins the existing page screens. No guard relaxed or renamed.
- 2026-12-04 (session decisions journal, #2640, ask #2123): **SDEC-01 enforced** by the `record_decision` tool; its derivation guards listed. No guard relaxed.
- 2026-12-04 (session decisions journal, #2640, ask #2123): **SDEC-01 and SDEC-02 added** with migration `00219` (`session_decisions`); guards `TestSDEC02_SessionDecisionsAreAppendOnly`, `TestSDEC02_MergeRekeysSessionDecisions`. The folder merge gains a plain re-key entry. No existing contract changed.
- 2026-12-04 (Watchman autofinish tails, #2568, **owner approved in ask #2132**): text only, **SPARE Observable clarified** — the folder fallback after a failed create ("Started in the folder: …") holds for an owner's start; an unattended Watchman start whose worktree cannot be made in an occupied folder fails with a card instead. No guard test changed.
- 2026-12-04 (build prune of a recent owner's worktree, board #2632, spec `docs/superpowers/specs/2026-12-04-prune-builds-of-recent-owner-worktrees-design.md`, **owner approved in ask #2117**): **PROJ-18 amended** — in the repository pass a worktree kept as `session_recent` may lose its build output (no process, no session working in it, no git operation, idle 3 days, not under `~/.claude`, not a workbench folder); the prune's re-check drops the recent-owner rule there, and the last live check before a build folder's move drops the ledger-owner hold (removal, unlock and branch deletion keep it). Residual named in the amendment: a `session_recent` item never met W3/W4/W7/W9/W10, which the prune does not re-run. The worktree stays; the owner's sweep and a session's own pass are unchanged. Looser for builds only; no existing guard relaxed, renamed or split; eight new guards listed in the amendment.
- 2026-12-04 (board drift check speed, #2553, spec `docs/superpowers/specs/2026-12-04-drift-check-speed-and-terminal-redraw-design.md` Part A; **for the owner's sight at the PR**): **PROJ-07 amended** — the check's only write is its own verdict cache (`<workspace>/cache/drift`, one file per bench folder), a run with it reports what a run without it reports, `merge-base --is-ancestor` joins the read-only git whitelist, and the branch read narrows to the board's branches. No guard test weakened or renamed; the cache is off unless `Options.CacheDir` is set (the CLI sets it).
- 2026-12-03 (workbench automations in git or only on this Mac, board #2596, spec `docs/superpowers/specs/2026-12-03-workbench-automations-local-design.md`): **PROJ-25 added** — a bench folder's `.watchtower/automations/` exclude line survives `workbench folder remove`, `integrate remove` and workbench delete; guard `TestProj25_FolderRemoveKeepsAutomationsExclude`. No other contract changed.
- 2026-12-02 (Inbox redesign Task 21, docs for Tasks 20a and 20b, #2427, owner decision ask #1997): extension only — **PROJ-22 unchanged, no guard relaxed or renamed**. **PROJ-22(b)** gains a second ledger: `instruction_chat_outcomes` (migration 00217, one row per owner message: `added`, `already_present`, `too_long`, `empty`, `not_owner_text` or `failed`; `db.RecordRememberOutcome`, an upsert by `message_id`) records what each `remember:` line of an Inbox Tune turn did, written by the composed `ai query --compose inbox_tuning` child in-process before `started`, so no client guesses the outcome from the text. The (b) rule itself holds: the line is the owner's own words, verbatim, written once by that child (`chatstore.Store.RememberOwnerLine`, `TestQueryCompose_RememberWritesTheLineOnce`, `TestQueryCompose_RememberOwnWordsAcceptedInALiveSlackChat`), and the Mac's Tune panel shows the recorded outcome (falling back to the ledger line, read as added) with Undo and Open in Settings, making no remember call of its own (`InboxTuningPanelComposeTests`: `testRememberUndoAfterAMacSend`, `testRememberFullStoreLabel`, `testPhoneTurnRememberMarkShows`). The phone shows the outcome without Undo. PROJ-22(a) is unchanged: the composed turn's owner instructions are appended once (`TestQueryCompose_OwnerInstructionsAppearOnce`).
- 2026-12-02 (instant session start, #2544, spec `docs/superpowers/specs/2026-12-01-instant-session-start-design.md`, **owner approved in ask #2028**): **PROJ-02 amended** — a workbench delete also removes the workbench's own spare worktree (order: spare under the placement lock, held through the row delete, then the folder removal, then the row; `workbenchgit.DeleteSpare`) (and a dirty or held one is kept and listed in `kept_worktrees`); it is still no sweep of the repository. **PROJ-18 unchanged**: the spare is a locked worktree with no commit of its own, so every catch keeps it (`locked`), the sweep names it with origin `spare`, and the Clean Up screen shows it as "Spare worktree for new sessions", never tickable. No guard relaxed or renamed; `TestSPARE06` is added to PROJ-02's guards.
- 2026-12-02 (spare worktree follow-ups, #2569; **for the owner's sight at the PR**): **SPARE Observable amended** — the forced removal of an unbuilt spare also needs every submodule path empty or missing (narrower, never wider); a prep round retires the old home's `building` spare a delete or folder remove left to it; `workbench folder locate` of the home retires the old home's spare as `folder remove` does. No guard relaxed or renamed; the supporting `TestSparePopulateIsPinnedToItsOwnCheckout` now expects the populate to refuse (marker left `building`) once the spare's `.git` is gone, as the new swapped-folder check requires.
- 2026-12-02 (instant session start, final-review fix wave, board #2544; **for the owner's sight at the umbrella PR**): **SPARE Observable amended** — the spare is the workbench's only with an ownership marker in its admin dir and on its own branch (a tree without it is never claimed or removed); it is registered with `worktree add --no-checkout` under the repository's worktree lock and populated outside it; the background band covers lock-free work only; one `--force` exception: a spare whose marker says the build never finished (a killed prep), and never with a `HEAD` found nowhere else; a folder remove of the home retires the old home's spare. A failed `worktree move` still starts in the folder (spec §5, `TestSPARE13_ClaimErrorStartsInTheFolder` unchanged). No guard relaxed or renamed; the supporting `TestSPARE_RepairKeepsAHeadFoundNowhereElse` now expects `ErrSpareForeign` for its detached tree (kept with its commit, as before); `MarkSpareReady` is gone and the guards mark through `SpareCleanHead` + `LockSpareAt`, the prep's own path.
- 2026-12-02 (instant session start, board #2544, asks #2019/#2021/#2028, spec `docs/superpowers/specs/2026-12-01-instant-session-start-design.md`): **SPARE** added — a worktree start claims the workbench's ready spare (no `git worktree add`, no claude on the click path), built in the background by `workbench worktree spare`. No existing guard relaxed or renamed.
- 2026-11-29 (leftovers in Clean Up and the repository pass follow-ups, boards #2404/#2414, asks #1853/#1902/#1913/#1916, spec `docs/superpowers/specs/2026-11-28-cleanup-orphans-and-followups-design.md`): **PROJ-18 amended** — one exception to "never removes a path that is not a linked worktree": an entry directly under `<main checkout>/.claude/worktrees/` that git does not list, shown only in the owner's workbench-wide Clean Up and removed only by its own tick (never Select All, never a session's Clean Up, the automatic cleanup or the repository pass), re-checked under the cleanup lock (ticked dev/inode, not listed, L1–L5), renamed to a marked trash, re-listed and deleted by handle with no symlink followed and no mount crossed; the repository pass may delete a branch recorded in its pending file (branch, tip, originating root) once that worktree is gone, the tip unchanged and the sweep branch rules pass. Everything else stricter: rotation, fresh live owners, lock-wait re-resolution, FIFO lock skip, W9 inside a plain `.build`, reflog own-commit evidence, pinned filter listing. Every existing guard unchanged; new guards listed in the amendment.
- 2026-11-27 ("Not clear?" on each ask item, board #2412, spec `docs/superpowers/specs/2026-11-27-ask-explain-per-item-design.md`): note only — **PROJ-02 unchanged, no guard relaxed or renamed**. The per-item explain chats (`context_id` `<id>:<ask>:q<N>` / `s<N>`) and their queued drafts (`owner_ask_explain.<id>:<ask>:<item>.<conversation>`) start with the same `<id>:` prefix, so `deleteWorkbenchAskExplainChats` takes them with the workbench and a bench merge re-keys them, with no logic change. `TestDeleteWorkbenchDropsAskExplainChats` and `TestMergeReKeysTheChats` gain the item cases (workbench 1 never takes 11's item chat or draft). New guard `internal/db/ask_payload_guard_test.go::TestAskPayloadItemsAreNeverRewritten` (spec D18): no `owner_asks` write other than the filing INSERT and the merge's two folder-ask `$.other_bench` statements names `payload`; `TestMergeLeavesQuestionAndCheckPayloadsAsTheyWere` pins it for the merge.
- 2026-11-26 (automatic cleanup reaches what it left, board #2402, asks #1850/#1853, spec `docs/superpowers/specs/2026-11-25-cleanup-leftover-worktrees-design.md`): **PROJ-18 amended** — a session quiet for 24 h counts as ended; a repository pass evaluates idle (3 days) linked worktrees under `.claude/worktrees/` that no session owns; a locked worktree whose branch is merged with its own commits and idle is unlocked right before its removal and relocked if that fails; build output of a locked worktree or in the repository pass is pruned only when idle (an unlocked worktree eligible for the prune skips the wait, unchanged); native language servers no longer keep a worktree; DerivedData is recognised by content. Looser only for the locked, merged, idle worktree; every other guard unchanged, new guards listed in the amendment.
- 2026-11-25 (worktree lock, board #2394, stricter only): PROJ-18 — cleanup's `git worktree remove` now runs under the repository's worktree lock (`workbenchgit.LockWorktrees`, `<git common dir>/watchtower-worktree.lock`), and the final re-check runs under that lock right before the removal, so no lock wait sits between them; a lock that cannot be taken (or a common dir git cannot tell) keeps the worktree as `check_failed`, registers its bundles again and stops the apply. Guards unchanged; tests added `internal/sessioncleanup/apply_recheck_test.go::TestApply_WorktreeRemoveHoldsTheWorktreeLock`, `TestApply_WorktreeLockFailureKeepsTheWorktree`.
- 2026-11-24 ("Not clear?" on an ask, board #2355, spec `docs/superpowers/specs/2026-11-24-ask-explain-chat-design.md`): **PROJ-02 strengthened**, no guard relaxed or renamed. Deleting a workbench deletes, in the same transaction (`db.DeleteWorkbench` → `deleteWorkbenchAskExplainChats`), its asks' explain chats (`chat_conversations` of context type `owner_ask_explain` whose `context_id` starts with `<id>:`, the prefix matched exactly) and their queued follow-ups (`chat_queued_drafts` whose `surface_key` starts with `owner_ask_explain.<id>:`, exact prefix). Guard: `internal/db/workbenches_test.go::TestDeleteWorkbenchDropsAskExplainChats` (workbench 1 never takes 11's chats or drafts; another kind's draft stays). A bench merge re-keys both to the surviving bench in the merge transaction (`internal/workbenchfolders/merge_test.go::TestMergeReKeysTheChats`).
- 2026-11-24 (Workchat follow-ups, #2386, stricter only): PROJ-12 / PROJ-16 / PROJ-23 — the draft model (Go `internal/sessionhost/draft.go`, Swift `DraftModel`) drops an escape sequence still incomplete at 64 raw bytes (its tail consumed, never typed, up to its final byte or a new ESC; an ESC inside a pending sequence abandons it the same way and starts a new one, so a bracketed paste's start is never read as a sequence's tail), making the draft inexact with a possible `\` before the cursor (so a following Return holds), instead of buffering untrusted input without bound (key-table rows `csi-*` in `draft_cases.json`, `TestDraftEscapeSequenceBufferIsBounded`, `testAPendingEscapeSequenceIsBounded`); a run the Mac adopts from a v1-only host now also reads a `\` before the cursor as possible (`DraftModel.markUnknown`), so the owner's first Return there holds (`testReattachOnAV1HostLeavesTheDraftInexact`). Guards unchanged; `TestProj23_ReleasedPromptDeliversOnNextTry`'s doc comment reworded only.
- 2026-11-24 (Workchat polish T6, #2201, spec `docs/superpowers/specs/2026-11-24-workchat-polish-design.md` §5–§6.2, C3, C11, ask #1757): PROJ-12 / PROJ-16 / PROJ-23 — the "prompt holds text" input is now the draft length model (`count`, `exact`) in the host (`internal/sessionhost/draft.go`), its Mac mirror (`TerminalCenter.drafts`, `DraftModel`) and the test fake, from one key table (`internal/sessionhost/testdata/draft_cases.json`, Go `TestDraftFixture`, Swift `DraftModelFixtureTests`). A draft typed straight and erased with Backspace in an identified Claude Code session no longer holds a line; everything else — Ctrl+C included, per C11 after the hand check of Claude Code 2.1.331 (its Ctrl+C interrupts a working turn and keeps the text), Ctrl+U (it erases only the last screen row of a wrapped draft), and any key in a shell or unknown agent's session — leaves it inexact, which holds as before. No guard relaxed: the PROJ-12 guards only read the model's `holdsText` in place of the old flag; an unknown state still holds. New guard `TestProj23_ReleasedPromptDeliversOnNextTry`; held Mac lines are tried again on a draft change (`SessionLineDelivery.draftChanged`). Review round 4 (stricter only): a line the app pasted restarts the model's view of the cursor and sets whether a `\` precedes it (so a Return after a pasted `\`, or after a Backspace into the pasted line, is a line break and holds); an escape sequence ending on `\` leaves a possible `\`; a paste whose text holds an escape is inexact. Review round 5 (stricter only): a line ending in `\` gets no Return of the app's own (Claude Code reads it as a line break) and is left typed (`ends_in_backslash`); after a paste the owner's own `\` before it stays possible (a dialog may have taken the paste); on the Mac a `left_typed` line of another client's counts as possibly ending in `\`. Task 7 (stricter or equal, additive protocol): the host's `left_typed` event (`DeliveryEventMsg`) gains the delivery's `id` and the line's `ends_in_backslash` (omitted by older hosts: the Mac then reads the `\` as possible); the Mac names its own deliveries uniquely (`mac-<uuid>`) and applies a line's `\` at the first of its event and its reply, so neither order nor another client's line in flight leaves the mirror empty while the host holds text; an owner's key since the app's own line began leaves the `\` unknown, an interrupted delivery included, and another client's line always leaves it unknown; the app never asks for a Return after a line ending in `\` (an older v2 host would press it). Guards unchanged; new tests `TestLeftTypedEventCarriesTheDeliveryAndTheLinesBackslash`, `TerminalCenterTests` (`testALeftTypedEventAfterTheReplyIsNotAppliedAgain`, `testAnOwnerReturnBetweenTheEventAndTheReplyIsALineBreak`, `testAnotherClientsLineLeavesItsBackslashUnknown`, `testALeftTypedEventWithoutTheFlagLeavesTheBackslashPossible`, `testAnInterruptedDeliveryAfterTheOwnersKeyLeavesTheBackslashUnknown`, `testALineEndingInABackslashAsksForNoReturn`, `testCloseForgetsTheMirrorsBookkeeping`). The post-spec additions (`left_typed` `id` + `ends_in_backslash`, the typed reason `ends_in_backslash`, no app Return after a line ending in `\`) owner approved in ask #1830.
- 2026-11-21 (Watchman tuning §4b, #2134/#2145, spec `docs/superpowers/specs/2026-11-21-watchman-tuning-design.md`, ask #1705): PROJ-12 — additive, no guard relaxed: the stall ping recorded as a line typed under PROJ-12's gates (`SubmitLineNow`, hold-if-prompt-text, the same stop re-read before the Return — refused, no Return and counted as typed — never queued); guards listed under PROJ-12's test guards.
- 2026-11-21 (Watchman tuning §4a, board #2144, spec `docs/superpowers/specs/2026-11-21-watchman-tuning-design.md` D6, **owner approved with the spec in ask #1705**): **PROJ-13 amended** — a short text question passes the Stop guard only when the owner is present **and the session is not handed to Watchman** (armed directly or via a target: read from the database, the sidecar only when that read fails, an unreadable arming keeps the presence); in an armed session the Stop guard sends it back (`R-away`) and the ask tool's denial uses the away reason. Guard `TestProj13_ChatPassesOnlyWhenPresentAndRecorded` gains the armed cases; supporting `TestAskGuard_ArmedViaTarget`, `TestAskGuard_SidecarSessionLineIsArmed`, `TestAskGuard_StaleSidecarLineNotArmed`, `TestAskGuard_ArmingUnreadableKeepsPresence`. No assertion weakened: the pass condition only gained a clause.
- 2026-11-19 (Watchman phase 2 final review, fix wave 2, within ask #1373): the hold is released by the finish's own write, not by the gate; the reviewing refusal gains "; commits made while Watchman reviews restart its review" (`TestProj14_FinishArmedQueuesReviewAndRefuses` asserts the longer text — extended, not relaxed); the review-ask refusal applies to armed sessions only (unarmed finish contract unchanged, `TestFinishSession_UnarmedReviewAskStillHandsOver`).
- 2026-11-19 (Watchman phase 2 final review, B-I1; within the PROJ-14 amendment of ask #1373): the handover ask of an armed session is promoted before the Watchman review gate and held until a finish passes (was: promoted only after it passed, which let the twin answer it as a plain question when the gate refused); in an armed session a review ask is refused as a handover ask (unarmed sessions unchanged). No guard relaxed; the supporting test `TestFinishSession_RefusedFinishKeepsAskKind` became `TestFinishSession_RefusedFinishHoldsTheHandover` (it asserted the old behaviour).
- 2026-11-18 (Watchman phase 2, **contracts approved by the owner in ask #1373**): additive, no guard relaxed or renamed. **PROJ-04 amended** — one more `PreToolUse` entry of ours, `workbench watchman-guard` in its own `"*"` group (spec §5 item 3, "installed with the other workbench hooks"); `TestProj04_AskGuardReplacesOurEditedPromptAndKeepsOwnerHooks` counts four groups instead of three, every other assertion kept. **PROJ-12 amended** — the twin writes `owner_asks.answer` through `askanswer.Answerer` (same compare-and-set and delivery gates, its own held-line ledger) and an armed session's brief carries the Watchman line. **PROJ-14 amended** — the finish gate of an armed session waits for the twin's review Approve (or its park) and promotes the handover ask only after it passes; refusal texts recorded verbatim. **PROJ-21 amended** — a third decider, `decided_by = 'watchman'`, with its own deny text; the phone and Mac paths unchanged.
- 2026-11-18 (multi-folder workbench, board #2003, spec `docs/superpowers/specs/2026-11-18-multi-folder-workbench-design.md` §8; **contracts approved in asks #1545 and #1548, the plan in ask #1569, the parent's own state over Sub-sessions working in ask #1595**): **PROJ-23 (agent messages) and PROJ-24 (folder membership) added; PROJ-02, 04, 07, 08, 09, 10, 11, 14, 18 amended; PROJ-16 unchanged in behaviour (its gate moved to `internal/sessionline`; the host's `held_dialog` hold strengthens it).** PROJ-02 covers the new tables of migration `00209` (`workbench_folders`, `workbench_folder_declines`, `session_messages`; `session_outside_touches` with its session) and every folder's install; PROJ-04's install runs in every folder; PROJ-07 checks per folder and `folder_removed` never blocks a turn; PROJ-08 keys documents by folder with the cap per folder; PROJ-09 lets a merge move a bench's targets with their trees (ask #1548); PROJ-10 follows the active session's folder; PROJ-11 gains Sub-sessions working — no notice or escalation while children are live, and a parent's open ask, approval or working turn kept over it (ask #1595); PROJ-14 excludes sub-sessions' work from a parent's report and gates a sub-session only on its own target; PROJ-18 plans per folder repository. The outside-bench hook is a separate synchronous `PostToolUse` entry outside PROJ-11's state hooks (ruling F12; spec §6.7 approved in ask #1563). Every new guard is listed under its contract; no guard was relaxed, renamed or split (the `TestProj16_*` names are untouched; `TestProj02_DeleteProjectLeavesNoRows` only gained rows to count).
- 2026-11-18 (#1878, **owner approved in ask #1573**): **PROJ-18 strengthened** — git-ignored files count as unsaved work unless a removal loses nothing of them (inside a real cache folder — W9's caches at any depth, `build/` at a root —, a regular `.DS_Store`, the workbench install's own files as devpack judges them for any pack version or binary, an unchanged copy, compared with the source checkout worktree creation copies from, of a path `.worktreeinclude` names; our hook entries judged exactly): catch W10 keeps the worktree as `ignored_files`, in a session's plan and apply and in the sweep; a failed listing or read, or W9's budget running out, keeps it `check_failed`. Guards added: `TestProj18_IgnoredPlanLedgerKeepsTheWorktree`, `TestProj18_OlderInstallLetsTheWorktreeGo`, `TestProj18_OwnersIntegrationEditsKeepTheWorktree`, `TestProj18_SubfolderIntegrationLetsTheWorktreeGo`, `TestProj18_CacheNamesCountOnlyAsRealFolders`, `TestProj18_WorktreeIncludeCopyGoesOnlyUnchanged`, `TestProj18_WorktreeIncludeComparesWithTheSourceCheckout`, `TestProj18_IgnoredListingFailureKeepsTheWorktree`, `TestProj18_IgnoredListingOverTheBudgetKeepsTheWorktree`; no guard relaxed (`TestApply_GracePollScansProcessesOnly` now counts W4's and W10's runs apart, four each, none in the grace poll).
- 2026-11-18 (board #1945, session state during a spec review; spec `docs/superpowers/specs/2026-11-18-session-spec-review-state-design.md` §9; **PROJ-11 amended, owner approved in asks #1492 and #1497**): the state set and the order gain *spec review* between *open ask* and *stopped*; the order guard tests gain the new case (`testProj11_StateOrder`, `TestStatusFixtures`, `TestAskInSpecLoopSQLFixture`, see the PROJ-11 guard list). DEV-06 and PROJ-12 unchanged. No guard relaxed.
- 2026-11-17 (#1170 Task 12, the other screens write through the tower; spec `docs/superpowers/specs/2026-11-15-mobile-inbox-design.md` §5.2, owner approved in ask #1368): pointers only, no contract changed and no guard relaxed. The Desktop's target status writers are deleted (`TargetQueries.updateStatus`, both overloads, and `snooze`; `WorkbenchQueries.updateTargetStatus`/`updateTargetColumn`/`markInProgressOnWorkOn`; `WorkbenchOwnerWrites.setStatus`/`moveToColumn`): the board, the Targets tab, Home and Work on It send `targets.set_status`/`set_column`/`snooze`/`work_on`, and the board reports `[id] + rolled_up` to `onOwnerWrite` (`WorkbenchOwnerWrite(result, target:)`). **PROJ-05:** `WorkbenchBoardViewModelTests::testStatusWriteReportsTheParentsTheRollupMoved` keeps its name and assertion, its fake tower answering with the `rolled_up` of the Go fixture case `targets_set_status_rolls_up_two_ancestors`; new beside it `testColumnMoveReportsTheParentsTheRollupMoved`, `testOwnerMoveRaisesNoDoneNotice`; `WorkbenchStatusRollupTests::testGRDBChildStatusUpdateRollsTheChainUp` stays (its status update is a test-only SQL write proving the triggers on the Swift test schema). **PROJ-06:** the Swift `testDesktopStatusWritesAreRecordedAsTheOwners` is the Go `TestProj06_OwnerStatusCommandRecordsActorOwner` (the Desktop's status write is that command). **PROJ-19:** `WorkbenchBoardColumnWritesTests`' four guards are their Go twins of the same names (`TestProj19_MoveToColumnWritesStatusAndColumnOnce`, `TestProj19_MoveBetweenColumnsOfOneStatusWritesNoHistory`, `TestProj19_MoveWithinOneStatusKeepsProgress`, `TestProj19_MismatchedColumnIsRefusedByTheTrigger`); the file's column-read tests stay as `WorkbenchBoardColumnsTests`. **PROJ-02:** "Wipe LLM data" runs `watchtower db wipe-llm` (`db.WipeLLMData`); `testWipeLLMDataPreservesProjectTargets` moved to `internal/db/wipe_llm_test.go` with its name and assertions, and `WipeLLMDataFixtureTests` (the Swift half of `wipe_llm.json`) is deleted with the Swift wipe.
- 2026-11-16 (#1170 plan Task 9, the tower's screen commands; spec `docs/superpowers/specs/2026-11-15-mobile-inbox-design.md` §5.2, ask #1362): strengthening, **no contract changed, no guard relaxed**. The owner's target status writes get a Go twin behind the tower's `targets.set_status`, `targets.set_column`, `targets.snooze` and `targets.work_on` (`internal/db/target_owner_writes.go`: `SetTargetStatusOwnerTx`, `SetTargetColumnOwnerTx`, `SnoozeTargetOwnerTx`, `MarkInProgressOnWorkOnTx`, ports of `WorkbenchQueries.updateTargetStatus`/`updateTargetColumn`/`markInProgressOnWorkOn` and `TargetQueries.snooze`). **PROJ-06**: each claims `owner` in the status statement, and the triggers record it; no application code writes a history row. **PROJ-05**: the ancestors the 00085 rollup moved are read before and after in the same transaction and returned as `rolled_up` (Swift `rolledUpAncestors`), so the Desktop reports them with the target to `onOwnerWrite`. **PROJ-19**: status and column in one statement, a mismatched column refused by the trigger. INBOX-02's cascade runs as in `UpdateTargetStatus`. Go guards added beside today's Swift ones (listed under each contract); the Swift guards stay until their writers are deleted.
- 2026-11-15 (#1783 follow-up, **owner approved in ask #1322**): **PROJ-21 amended, meaning unchanged** — the hub's phone-facing messages say "on your tower" instead of "on the Mac" (the Deny-only notes in `PermissionAllowBlock` and the Go hub, `not_pending`'s "Answered on your tower" / "Too late — answer on your tower", the interrupt's open-prompt refusal, the `not_supported` messages); PROJ-16's `not_supported` line and PROJ-17's cleanup refusal follow. Guards pin the new text, no guard relaxed: `TestProj21_*` in `internal/hub/actions/handlers/permission_test.go`, `testProj21_*` in `WatchtowerKit/Tests/WatchtowerSyncTests/PermissionAllowRuleTests.swift` and `WatchtowerMobile/Tests/PermissionCardTests.swift`, `internal/transporttest/sessions_test.go`.
- 2026-11-12 (board #1086, **owner approved in ask #657** the PROJ-20 change, the rewritten guard tests and the product choice for a row's other live runs: shown and stoppable): **PROJ-20 amended — a lost session host connection is not an exit, a relaunch never starts a second agent beside a live run, and a row's other live runs are never signalled by the launch reattach.** Incident: a Desktop stalled under swap, the host dropped its connection (out queue full), the pane read the agent as exited after one failed look-up, **Restart** launched a second `claude --resume` on the same transcript, and the next launch's reattach would have stopped the original as a stray. The Observable gains the reconnect, the disconnected bar, the disconnected close, the attach-before-relaunch, Start fresh's stop and the row's other runs; "the session does not open" is narrowed to a new session (an existing one is not opened when the host does not answer, with the page error); the Limits sentence "Restart there starts a second run beside the winner's" is replaced. Guard changes: the supporting `HostedTerminalSessionTests.testADroppedRunStillRunningIsReattached` now expects the second drop to reattach (it expected the run's end: the old one-retry budget), and `testASecondDropOfOneBindingReportsNilExit` is replaced by `testAReattachDroppedBeforeAttachedIsRetried` and `testTwoDropsInOneRunBothReattach`; the supporting `TerminalCenterReattachTests.testReattachAdoptsTheNewestOfSeveralRuns` became `testReattachAdoptsTheNewestOfSeveralRunsAndLeavesTheOlderRunning` and `testHostedRunOfALocallyRunningRowIsStopped` became `testHostedRunOfARowRunningHereIsLeftRunning` (never signalled by the reattach; stopped by the pane's Stop and by Stop Sessions). The main PROJ-20 guards and `testATakenOverRunIsNeitherReattachedNorReported` are unchanged; new supporting guards listed under PROJ-20 ("a lost connection is not an exit"). No Go or protocol change (the host's out queue and close-on-overflow stay). Note `docs/features/workbench.md`, guide `docs/guide/features/workbench/updates-and-quitting.md`.
- 2026-11-12 (#1748, **owner approved in asks #1256 and #1261**): **PROJ-12 amended**, no guard relaxed — the owner's draft tracking (both twins: the session host's `promptState.ownerInput` and `TerminalCenter.ownerInput`) no longer reads a chunk that is exactly Shift+Tab (`ESC [ Z`, a mode switch in Claude Code and Codex) as a draft: it leaves the draft state as it was (neither sets nor clears it, no submit, no owner Return in a pause), so the next answer gets its own Return. Before, the key held every later answer's Return until the owner's next submitting Return. During a line's pause Shift+Tab leaves the line whole, so the line still gets its Return. Only Shift+Tab: Esc and Ctrl+C stay drafts, because Claude Code's cancel moves a queued follow-up message back into the prompt (the 2.1.x bundle's cancel handler pops the editable queue into the draft), so treating them as no text would let an answer's Return submit the owner's text with it (ask #1256 narrowed the first proposal of all three keys; ask #1261 dismissed, the recommended Shift+Tab-only default taken). Option+key, cursor keys (Up recalls history) and everything else stay drafts too. New guards: Go `internal/sessionhost/prompt_test.go::TestProj12_ShiftTabKeepsTheDraftState`, `internal/sessionhost/prompt_test.go::TestProj12_EscAndCtrlCStayDrafts`, `internal/sessionhost/deliver_test.go::TestProj12_ShiftTabKeepsTheAnswersReturn`; Swift `TerminalCenterTests::testProj12_ShiftTabKeepsTheAnswersReturn`, `TerminalCenterTests::testProj12_EscAndCtrlCStayDrafts`, `TerminalCenterSubmitTests::testProj12_CodexShiftTabKeepsTheDraftState`.
- 2026-11-11 (#1743): strengthening, no guard relaxed. **PROJ-12** with a v2 session host: since v0.28.0 the Desktop sent the terminal's own replies (focus in/out reports, device attributes, cursor and mouse reports) and its own input as the pane's `Input` frames, which the host counts as the owner's draft, so a window focus change left every later answer typed without its Return. They now go as the v2 `InputTo` frame (row, run, launch; plain `Input` before the host reported the launch and to a v1 host), as the local path counted only the owner's keystrokes. New guards: Swift `SessionHostV2ClientTests` (`testInputThatIsNotTheOwnersGoesAsInputTo`, `testFocusReportsGoAsInputTo`); supporting: `HostedTerminalSessionTests` (`testAppInputBeforeTheLaunchIsReportedGoesAsInput`, `testInputToOverTheFrameLimitIsSplit`) and the host's half the Desktop relies on, unchanged since Go hub phase 1, pinned end to end through `Deliver` by `internal/sessionhost/deliver_test.go::TestProj12_TerminalRepliesAsInputToKeepTheAnswersReturn`.
- 2026-11-11 (board #1736, the owner's no-wall-clock rule for Go tests: "tests never wait on real time or fail under load"): **PROJ-15 note only, contract unchanged** — `TestProj15_LargeBoardReadIsFast` and `TestProj15_LargeBoardReadIsFastWithAStamp` no longer bound one read's wall-clock time; they compare the CPU time of the 2000-target board read with a board eight times smaller (at most ×24: linear ≈ ×8, a quadratic walk ×64) and keep the old `3 s × raceSlowdown` number as a ceiling on that read's CPU time, so a loaded machine cannot fail them.
- 2026-11-10 (board #1710, **owner approved the fix in ask #1195; the guard change is ask #1198**): **PROJ-11 amended** — the background count follows the agent tree from the subagent meta files' `parentAgentId`: a subagent waiting for its own background agents counts, nested agents in their turn count, and a `SubagentStart` raises a count the Stop started (0 included) and stamps the report (spec `docs/superpowers/specs/2026-10-10-session-background-agents-design.md` §12, Appendix D). `TestProj11_SubagentStartNeverStartsOrRaisesTheCount` became `TestProj11_SubagentStartNeverStartsTheCount` (its over-NULL and over-`working` byte-identity kept) plus `TestProj11_SubagentStartRaisesACountedWaiting`; every other guard unchanged (`TestProj11_SubagentStopOnlyLowersTheCount`, `TestProj11_OnlyTheStopStartsBackground`, `TestBackgroundAgentsCountTable`, `TestBackgroundAgentsLeavesOutTheStoppingAgent` pass as they were). No migration, no Desktop change.

- 2026-11-07 (board #1019, **owner approved in ask #576**, superseding ask #572): **PROJ-11 amended** — an interrupted main-thread tool's `waiting` also stores the interrupted turn's end (`agent_turn_end`), read from the transcript (the first user message without a tool result after the interrupted call that Claude Code did not write inside the turn), in the same guarded `UPDATE`; a late async tool hook of that turn writes nothing over the `waiting`, the next turn's calls still record `working`; over a stored `waiting` a moved turn end is a change, not a repeat; an unplaced call keeps the time order with one stderr line `watchtower: interrupt: turn end not moved: <reason>`; the Stop reads the agent turns only with background tasks. Accepted limits in the contract text. Strengthening, no guard relaxed; new guards listed under PROJ-11 ("Board #1019").
- 2026-11-07 (board #1018, **owner approved in ask #576**): **PROJ-11 amended** — the worktree ledger gains `terminal_session_worktrees.last_at` (migration `00174`): a known pair whose last sighting (`last_at`, else `first_at`) predates a readable run mark is touched in the run (`HasSessionWorktree` returns `stale`, `TouchSessionWorktree` moves only `last_at`, forward only; concurrent hooks of one run may both write it, the later stamp wins), so the Desktop's "N lanes" counts a lane worktree a later run reuses. A pair already seen in the run still costs one read-only read and no write; a full session touches a pair it already holds; a new pair is inserted with `last_at = first_at`; `first_at` never changes and the cleanup reads only it; a failed move is the stderr line `watchtower: session worktree sighting not moved: …`. Guards unchanged (`TestProj11_LedgerRecordsANewWorktreeOnce` still holds within a run); supporting tests listed under PROJ-11 ("Board #1018"). No guard relaxed.
- 2026-11-07 (board #1013, **owner approved in ask #576**): **PROJ-14 amended** — gate 2 and `review overview --session` read the session's review place as a round does (the folder's snapshot, or the task branch's committed tip against its base branch); on a tip place a folder with uncommitted changes refuses (fails closed, a git failure reading it refuses too) and the left-its-worktree skip does not apply; `annotate_changes` checks and stamps notes against the tip and names it in its refusals. Strengthening, no guard relaxed; new guards listed under PROJ-14 ("Review place").
- 2026-11-08 (board #1025, big-branch review, spec `docs/superpowers/specs/2026-11-07-big-branch-review-technical.md` §4, owner approved in ask #591): **PROJ-14 note** — the overview gate still needs a `done` coverage entry for every one of the session's own intent items; the overview's lane items (`source: lane`, the branch's other tickets) are the owner's view and never gate, an `incomplete` overview counts as an overview, and the gate finds the overview without the lane map and never runs the model (only a missing overview packs the session's diff once, lanes left out, for the big-branch hint; a failure drops the hint). A change of only "Can skip" files (lock, generated or repository-skipped) gets an overview assembled without a model call, every item `not_found`; the gate refuses it as for any `not_found` item and the agent finishes with a handover ask (PROJ-14 not relaxed). The missing-overview refusal adds "Re-run it; only the missing chapters are redone." and, when the session's diff packs into more than one batch, a line to run the command in the background. **PROJ-04:** core skill pack v20 (the background run and `busy`); the v19 text joins the adopt-by-digest list and the DEV-04 fixtures. Every `TestProj14_*` guard unchanged; new tests `TestProj14_MissingOverviewRefusalText`, `TestProj14_MissingOverviewOnABigBranchSaysBackground`, `TestProj14_OnlySessionItemsGate`, `TestProj14_OnlySkippableOverviewNeedsAHandover`.
- 2026-11-07 (**owner approved in ask #562**: the raised chat ask's dedupe): **PROJ-13 amended, meaning unchanged** — the Stop classifier is v5 (`internal/devpack/askguard_classifier.md`, golden `askguard_classifier_v5.golden`): a chat request also returns `context` (1–3 sentences from the message the owner needs to answer — why the agent asks, what each answer changes, what it recommends; ≤ 600 runes, one line, a cut one ending with "…", a value that is no JSON string read as none without costing the verdict, dropped when it repeats the question, cleared for any other request), and a closed yes/no question returns its two answers as `options` in the message's language ("never invent options" stays for every other question). The context is stored in `terminal_sessions.chat_question` (`context`, omitted when empty; no migration). The raised ask's summary is the context, a blank line and the reason's line, or the reason's line alone — no longer the question again (the question stays the title and q1); a recorded full request keeps its text plus the reason's line. Every v4 clause `TestProj13_AskGuardPromptPassesAContinuedTurnAndAFiledAsk` checks is in v5 word for word; the golden test is renamed `TestAskGuardClassifier_IsTheV5Golden`; new `cmd` tests `TestAskGuardContextNormalisation`, `TestStopGuardRecordsTheQuestionsContext`, `TestEscalateSummaryIsTheContextThenTheReason`; `TestEscalateFilesAQuickAskWithTheSameOptions` now asserts the reason-only summary. No guard was relaxed.
- 2026-11-06 (board #988, **owner approved in ask #525**: "a working agent is always Working"): **PROJ-11 amended** — a main-thread `PreToolUse` is a working signal (only out of `waiting`, the run mark or an empty row, never over `approval`, under `PostToolUse`'s transcript turn order, so the Stop still wins); a `PostToolUseFailure` is a `PostToolUse` (it may end `approval` — this rule: owner approved in ask #527), except an interrupted tool (`is_interrupt`), which records `waiting` on the main thread (no Stop follows an interrupt) and nothing in a subagent; the async state hooks and the `SessionStart` id move wait 2 s for the write lock with one retry on a busy lock; the v1 limit (c) "`PostToolUseFailure` is not hooked" is closed. **PROJ-04 / PROJ-02 amended** — the install writes and the removal takes out two more state entries, `PreToolUse` in its own `"*"` group (beside the ask tool block's `AskUserQuestion` group) and `PostToolUseFailure`; `integrate status` reports `state_hooks` only with all eight, so an existing folder is offered Repair (its Stop state and run mark keep working: `HasCoreStateHooks` is unchanged). Guard changes, none weakened: `TestProj04_AskGuardReplacesOurEditedPromptAndKeepsOwnerHooks` expects three `PreToolUse` groups (the owner's first and unchanged, plus one each of ours) where it expected two, and `TestProj04_StateHooksKeepOwnerHooksAndKeys` also requires an emptied `PostToolUseFailure` to be dropped; `TestProj04_MalformedStateEventLeavesTheFileByteIdentical` runs over `PostToolUseFailure` and `PreToolUse` too. New guards listed under PROJ-11. Codex hooks unchanged (synchronous, no `PostToolUseFailure`).
- 2026-11-06 (board #986): **PROJ-14 amended** — **owner approved in ask #525:** the session progress gains a merged share (a not-done leaf whose branch git finds in its base, apart from done), cached in `workbench_pr_states` under `into:<base>:<branch>` refs (no migration), and `session-report --summary` runs a git-only refresh of those verdicts (≤ 3 s, never gh). **Controller decision (not part of ask #525):** the base is the branch of the leaf's nearest branch-carrying ancestor, and a leaf on that ancestor's branch or with no branch has no base. Additive JSON key `merged` on progress, phases and summary rows, and — part of this amendment's failure reporting, board #985 review — `merged_stale` on summary rows (a merged share the `--summary` refresh could not check; the row caption shows it). Strengthening, no guard relaxed: `TestWorkbenchSessionReport_SummaryNeverRunsGH` and every `TestProj14_*` unchanged; new guards listed under PROJ-14. PROJ-07 and PROJ-11 unchanged.

- 2026-11-06 (LLM transport independence, plan Task A5, board #980; **plan approved in ask #519, spec in ask #514**): **PROJ-11 amended** with the single entry point note — `internal/sessionagent` is the Workbench session adapter (`Adapter`: `HookSpecs`, `Normalize`, `Transcript`, `Conversations`, `Probe`, `Watch`, `Caps`; `For(kind)`), `hookEvent` is its `Event`, and every state write goes through `recordAgentEvent` (guard `TestSessionAgent_OneStateEntryPoint`). G7's interim `agentkind.SessionCaps` moves into `sessionagent.Caps`; Swift `AgentSessionCaps` and the Kit's `AgentSessionCapabilities` are pinned to the shared `agent_capabilities.json` (Go `TestSessionAgent_CapsFixtureMatchesAdapters`, Swift `AgentSessionCapsTests.testRowsMatchTheGoFixture`, Kit `AgentSessionCapabilitiesTests.testDecodesGoFixture`). The install rows (`devpack`), the session-probe verdicts, the rollout watch's reader and the AI title's transcript come from the adapters. No PROJ-11/12/13/16/21 assertion changed.

- 2026-11-06 (LLM transport independence, plan Task G5, S1/S2/S6; **decision C in ask #507, option A in ask #499, N6 in ask #516; plan approved in ask #519**): **PROJ-11 amended** — the Codex pull moves into the session host. `watchtower session-host` watches each hosted codex session launched with a `watch` request (`LaunchReq.Watch{agent, database}`; the run's `SessionInfo.watched` says whether its watch started) while its row reads `working`: a failed turn is the StopFailure write and a `turn_aborted` the Interrupt's `waiting`, both through `recordAgentState(…, onlyFrom: working)` stamped with the rollout line (`cmd/session_host_watch.go`, `recordCodexPull`), so the host and the app's bridge write a turn once. The "never show a stale state" rule gains the not-watched mark (migration 00175 `agent_watch_issue`/`agent_watch_issue_at`, the §3.5 table above): a rollout the watch cannot read never leaves a silent `working`; any hook event clears it. The Desktop's #959 poll is now the bridge for a run the host does not watch, with the watch's give-ups (round-1 review: a per-run `watched` flag replaced a host-wide hello flag, so an unopened store never leaves a run unwatched by both). `session-probe` judges a codex row's stale background count from the rollout (S6) instead of reading `unknown` blind. The capability `agentkind.SessionCaps.RolloutWatch` (Swift `AgentSessionCaps.rolloutWatch`) replaces the kind check. Codex v1 limits lose "Error up to 5 s plus a poll" and the blind probe. New guards: `TestProj11_HostAndBridgeReportSameFailureOnce`, `TestProj11_HostPullEndsAnAbortedTurnAsWaiting`, `TestProj11_NextHookEventClearsWatchIssue` (cmd), `TestProj11_WatchIssueOnlyOverWorkingCodexRow`, `TestProj11_FailureWinsOverWatchIssue` (`internal/db`), `TestProj11_WatchIssueLogLineCarriesNoPath` and the `TestCodexWatch_*` table (`internal/sessionhost`), `testProj11_BridgeChecksOnlyCodexRowsTheHostDoesNotWatch` (Swift). Every existing PROJ-11 guard runs unchanged; the v1 limits wording now reads "no idle notice and no elicitation approval", which `TestProj11_CodexNoIdleSignalIsDisclosedNotSilent` pins.

- 2026-11-05 (board #959, **owner approved in ask #499**, option A plus the Interrupt hook): **PROJ-11 amended for Codex sessions — a failed turn shows Error, Esc ends Working.** Codex has no `StopFailure` hook and fires no Stop on a turn that fails on a model/API error (400/429/500; verified live with codex 0.159.2), so the row stayed Working. Now `workbench session-probe` (the existing CLI the Desktop's `SessionBackgroundProber` runs, now also once per 5 s for a live codex row that reads Working) reads the session's rollout (`sessionfeed.LocateCodex`, last 256 KB, `sessionfeed.CodexLastTurn`) and, when the last turn lifecycle event is a `task_complete` carrying `error`, records Claude's StopFailure write through `recordAgentState`: `waiting` with `agent_failed_at` and `agent_error` = `codex_error_info`, stamped with that line's time, only over `working`, only for the conversation the row runs and only when later than the stored state; outcome `failed`. The next prompt clears it, as for Claude. A hook still never sets a codex row's failure. And `integrate codex` installs and trusts a tenth hook, `Interrupt` → `workbench session-state --agent codex` (the trusted launch-flag path; captured live: Esc fires `Interrupt` and no Stop), recorded as the Stop's `waiting` with the open-turn count and no drift check. A Codex prompt over a stored `working` now moves `agent_state_at` to its time (`db.RestampCodexPromptTurn`), so a failed turn no probe saw yet never marks the next prompt's turn. Guard `TestProj11_CodexRowNeverGetsFailure` is rewritten to the new contract as `TestProj11_CodexRowGetsFailureOnlyFromItsRollout`, at least as strong: the StopFailure/Notification payloads and the Stop's `error` still record nothing; no rollout, a turn that ended fine, an aborted turn, a running turn and a failure older than the stored state record nothing; a failed last turn records the error, `agent_failed_at` = `agent_state_at`; a second probe of the failed row writes nothing; a prompt clears it. New guards: `TestProj11_CodexInterruptEndsTheTurn`, `TestProj11_CodexPromptAfterAnUnseenFailureIsNeverMarkedFailed` (cmd), `testProj11_WorkingCodexSessionIsCheckedForAFailedTurn` and `testProj11_OnlyALiveWorkingCodexSessionIsChecked` (`WatchtowerDesktop/Tests/SessionBackgroundProberTests.swift`); supporting: `TestSessionProbe_CodexFailureNeedsTheRowsOwnRollout`, `TestSessionProbe_CodexFailureWithoutATimeIsLoggedNotWritten`, `internal/db/terminal_sessions_codex_test.go::TestRestampCodexPromptTurn`, `testCodexCheckThatCannotRunBacksOff`, `internal/sessionfeed/codex_turn_test.go`, `testCodexFailedTurnAsksForARead`, the `interrupt` hook fixture, the recaptured `codex_hooks_state_upsert.after.toml`. No other guard changed.

- 2026-11-05 (LLM transport independence, plan Task G7, S3/S4/S5/S10; **contract change approved in ask #514, plan in ask #519; the Codex hold while it works confirmed by the owner in ask #523, the permission answer kept refused in ask #521**): **PROJ-16 amended** — the heading and condition (2) decide by the session capability (`phoneInput`, `takesLineWhileWorking`) instead of the `claude` kind; Codex takes phone lines when idle and still waits for idle while it works (spike (a) proved mid-turn input, spike (c) found its MCP forms unreported); another agent gets `not_supported` with its message, a deleted session keeps `not_found`. **PROJ-21 amended** — the answer decides by `permissionWait`, Interrupt by `takesInterrupt`; Codex stays refused, now `not_supported` (spike (b): its hook hides the terminal prompt while it holds). **PROJ-11's Codex v1 limits** name the missing idle signal and elicitation (spike (c)) with the Settings caption. Guards replaced, not relaxed: `…AWorkingCodexSessionStillHoldsTheLine` → `…AWorkingCodexSessionHoldsTheLineUntilIdle` + `…CodexSessionRefusedAsNotSupported`, `…AnAnswerForACodexSessionIsNotFound` / `…InterruptOfACodexSessionIsNotFound` → their `not_supported` twins (reason and message asserted); new `TestProj11_CodexNoIdleSignalIsDisclosedNotSilent`, `TestProj16_DeletedSessionStillNotFound`, `TestProj21_DeletedSessionInterruptStillNotFound`.
- 2026-11-03 (go hub plan 3 Task 24, spec `docs/superpowers/specs/2026-10-31-go-hub-design.md` §13 "Ported guards", approved with the spec; asks #807, #812, #813, #814): **the Swift hub is deleted; no guard weakened, and PROJ-16's OD-2 notice is kept, not dropped.** The macOS notice "Allow "<name>" to type into Claude Code sessions?" (PROJ-16 Observable) lost its Swift caller with the Swift hub; the Go hub now emits a `typing_request` event (device id and name, once per request) on Desktop's `desktop_watch`, and `HubCenter.onTypingRequest` posts the notice while the app is in the background. Twins of the Swift `MobileLinkCenterTests.testATypingRequestAsksTheOwnerOnce` and `testAPhoneLinkingWithTypingOnAsks`: `internal/hub/link/typing_request_test.go::TestATypingRequestAsksTheOwnerOnce`, `internal/hub/link/typing_request_test.go::TestAPhoneLinkingWithTypingOnAsks`; the event: `internal/hub/control_test.go::TestDesktopWatchHearsATypingRequest`; the Desktop side: `HubCenterTests.testTypingRequestAndBringForwardReachTheApp`. PROJ-21's Limits now name the Go-only `sources.PermissionMaxAge` (the Swift `PermissionRequestSlice.maxAge` is gone). Each deleted Swift guard keeps its same-meaning Go twin, listed since phase 1 or added by the Task 24 twin lanes (PR #631): PROJ-16's nine `SessionInputHandlersTests.testProj16_*` → `internal/hub/actions/handlers/session_input_test.go::TestProj16_*` and `internal/sessionstart/port_test.go::TestProj16_ADraftHoldsTheLineAndNothingIsPasted`; PROJ-21's six `PermissionAnswerHandlersTests.testProj21_*` → `internal/hub/actions/handlers/permission_test.go::TestProj21_*`, and `PermissionRequestSliceTests.testProj21_GoClippedFlagReachesTheWire` → `internal/hub/slices/sources/permission_request_test.go::TestProj21_GoClippedFlagReachesTheWire`; PROJ-17's supporting `TerminalSessionSliceTests.testASessionInTheUndoBatchIsNotPublished` → `internal/hub/slices/sources/terminal_session_test.go::TestHiddenSessionIsNotPublished` and `SessionStartHandlerTests.testOpenExistingNeverPicksAPendingDelete` → `internal/sessionstart/open_existing_test.go::TestOpenExistingNeverPicksAPendingDelete` (the Undo batch reaches the Go hub as the `desktop_view` hidden ids, Task 5); PROJ-19's `WorkbenchTargetSliceTests.testColumnOnlyWithDefinition` → `internal/hub/slices/sources/target_test.go::TestColumnOnlyWithDefinition`. The module paths and the supporting lists name the Go files; the Workchat side of PROJ-16/21 (`SessionControl.swift`, `WorkchatModelTests`) is unchanged.
- 2026-11-03 (Go hub phase 3 Task 24, Go twins before the Swift hub is deleted; spec §13 "Ported guards"): **no contract changed, no guard deleted, weakened or split.** Two supporting Swift tests gain Go twins of the same meaning: PROJ-16's `MobileLinkCenterTests.testAnUnrelatedRewriteKeepsTheTypingGrant` → `internal/hub/link/twins_test.go::TestAnUnrelatedRewriteKeepsTheTypingGrant`; PROJ-21's `MobileLinkCenterTests+Permissions.testAnUnrequestedPermissionsGrantSurvivesARewrite` → `internal/hub/link/twins_test.go::TestAnUnrequestedPermissionsGrantSurvivesARewrite`.
- 2026-11-03 (Go hub phase 3 Task 24 twins; spec §13 "Ported guards"): strengthening, no guard relaxed. **PROJ-17 unchanged in meaning; the Go hub now keeps it.** The Go hub's `open_existing` start never reopens a session waiting in the Desktop's Undo batch (the `desktop_view` hidden ids, `sessionstart.Deps.Hidden`, wired in `internal/hub/wiring.go`) and starts a new session instead, as the Swift hub did. Go twin of the supporting `SessionStartHandlerTests.testOpenExistingNeverPicksAPendingDelete`: `internal/sessionstart/open_existing_test.go::TestOpenExistingNeverPicksAPendingDelete`.
- 2026-11-02 (Go hub phase 3 Task 19; spec §8 p. 4b; **owner, asks #813 and #814**): **PROJ-20 gains the one-time v1-host restart as an Observable note.** It is the owner-accepted one-time exception to "an update keeps sessions running": a Continue-gated restart, the list written before any stop, drop-then-signal (no PROJ-18 cleanup), a confirmed-pid SIGTERM, resume, and an unreadable list kept. No guard was changed, relaxed or removed. New supporting guards: `WatchtowerDesktop/Tests/HostRestartStepTests.swift`, `WatchtowerDesktop/Tests/Core/HostRestartListTests.swift`. Note `docs/features/workbench.md`, guide `docs/guide/features/workbench/updates-and-quitting.md`.
- 2026-11-01 (Go hub phase 3 Task 7; spec §8 p. 4b, ask #812): **PROJ-12 unchanged in meaning, strengthened; no guard deleted, weakened or split.** With a v2 session host every line the app types goes through the host's `Deliver` (Hello v2, `DeliverCheck` answered from the app's re-read, `PromptHint` recorded only once sent, `DeliveryEvent`s for the bars; a connection that ends after the host took the line is `mayBeTyped`, shown as typed, never no session); the owner's close is the host's `Stop` and returns only after the run's exit (the app kills after `hostStopWait`); its `requested` exit is `closedByApp`. A v1-only host (one an app update left running refuses Hello v2 with an Error frame) gets Hello v1 and today's path: the app types the lines itself (`TerminalCenter.typeLocally`, the pre-v2 algorithm) and hangs up on close. Every Desktop PROJ-12 guard stays: the app's-own-typing guards run on a v1 fake, the rest on the stand-in v2 host `Tests/FakeHostDelivery.swift`. The Go tests beside them were made end to end at `Deliver` level with real bytes (the Swift guard → Go test list under Test guards, row by row): `TestProj12_AnAnswerLine…` (`\r\n\x1bmore`), `TestProj12_OverTheOwnersDraft…` (owner's Return, dialog key via PromptHint, submitted; relaunch), `TestProj12_TheOwnerTypingDuringThePause…` (typed inside the settle sleep, new test seam `Options.inPause`), `TestProj12_ALineLeftWithoutItsReturn…` (dialog Return keeps it, owner's Return lets the next submit, relaunch), `TestTheOwnersReturnDuringThePauseSkipsOurs` and `TestCodexDraftTrackingUsesCodexNewline` (now also through `Deliver`), new `TestProj12_OverTheOwnersHalfTypedTextTheLineIsOnlyPasted` and `TestALineIntoARelaunchedRunDuringAnOldPauseIsSubmitted`. Added Desktop tests: `SessionHostV2ClientTests`, `ComposerDeliverTests`, and the v2 and close tests in `TerminalCenterTests`/`TerminalCenterSubmitTests`, listed under Test guards.
- 2026-10-31 (Go hub phase 2, **owner approved in ask #827**): strengthening, no guard relaxed. **PROJ-20 amended for Linux only.** The Observable's first sentence ("A workbench terminal session runs in a detached `watchtower session-host` process …") gains one Linux sentence: the host socket moves from the user's temp folder (`/tmp` on Linux, shared by every user) to a per-user private folder — `/run/user/<uid>` when it exists, is owned by the uid and has mode 0700, else `<data root>/.run` created 0700 — computed from the uid alone with no environment variable read; and "detached" becomes, on Linux, the transient systemd user unit `watchtower-session-host` (`systemd-run --user`, only `PATH` and the socket override passed, ask #881), so a stop or restart of the daemon's unit kills no session. A Linux host without a systemd user manager gets no detached host; `session start` fails with the class. darwin text and behaviour unchanged. New supporting guards: `internal/sessionhost/paths_test.go` (`TestSocketDirDarwinUnchanged`, `TestSocketDirLinuxUsesRunUserUID`, `TestSocketDirLinuxIgnoresXDGRuntimeDir`, `TestSocketDirLinuxMissingRunUserFallsBack`, `TestSocketDirLinuxRefusesAForeignOrLooseRuntimeDir`, `TestSocketDirLinuxFallbackIsPrivate`, `TestSocketDirLinuxUnusableFallbackIsAnErrorNotTmp`, `TestSocketDirLinuxTooLongSocketPathIsRefused`, `TestListenRebindsAStaleSocketInTheRunDir`, `TestListenRefusesWhileALiveHostHoldsTheLock`), `internal/sessionhost/paths_linux_test.go::TestAClientWithoutXDGRuntimeDirFindsTheRunningHost` (lane `hub-2-t1`); `internal/sessionhost/ensure_test.go` (`TestProductionLauncherOnLinuxIsSystemdRun`, `TestEnsureUnderSystemdUsesATransientUnit`, `TestEnsureOnLinuxNeverSpawnsDetached`, `TestEnsureOnDarwinSpawnsDetached`, `TestSystemdRunFailureIsASessionStartError`, `TestEnsureTreatsAnExistingUnitAsRunning`), `internal/sessionstart/start_test.go::TestHostDownReasonKeepsTheUserManagerClass` (lane `hub-2-t4`). Note `docs/features/go-hub.md`, guide `docs/guide/features/headless-host.md`.
- 2026-10-31 (Go hub phase 1, board #1284, **owner approved in asks #807 and #812**): strengthening, no guard relaxed. **PROJ-20 amended for session-host protocol v2** (ask #807): non-attaching `List`/`InputTo`/`Deliver`/`PromptHint`/`Stop`, the per-row launch counter, `requested` on a Stop's exit, v1/v2 hello rules — new guards in `internal/sessionhost/v2_test.go`, `deliver_test.go`, `client_test.go`. **PROJ-12** (ask #812): the typed-never-submitted delivery and prompt state are implemented again in `watchtower session-host` (`Deliver`), the Go hub's only typing path; Go guards ported unchanged in meaning; the Desktop keeps `SessionLineDelivery` and its Swift guards until phase 3 moves the composer onto `Deliver`. **PROJ-16** and **PROJ-21**: the Go hub's handlers get Go twins of every Swift guard, same names (PROJ-16 incl. `TestProj16_ADraftHoldsTheLineAndNothingIsPasted` over a live host). The local-PTY fallback removal is ask #811's own entry below. Note `docs/features/go-hub.md`.
- 2026-10-31 (**owner approved in ask #811**): **PROJ-20 amended — the local-PTY fallback is removed.** Every workbench session runs only in `watchtower session-host`; the Desktop's in-app SwiftTerm process (`SwiftTermSession`, `TerminalCenter.makeLocalProcess`, `TerminalCenter.unprotected`, the "This session stops when Watchtower quits." note and the quit alert's "N unprotected sessions will stop.") is gone. The Observable's fallback sentence is replaced by: when the host cannot be reached or started, the session does not open and the pane shows the reason; no session ever runs outside the host. A host that did not answer at launch is asked once more by each session start (the client's existing `ensureRunning`, no new retry loop). Guard changes approved in the same ask: `testProj20_ReattachAdoptsRunningSessionWithoutRelaunch` loses its `unprotected.isEmpty` assertion (its `HostedTerminalSession` check stays); the supporting `testQuitPromptNamesUnprotectedSessionsThatStop` is deleted; the supporting `testDetachAllNeverSignals` keeps only its hosted half (never signalled, connection closed, nothing forgotten). New supporting guards: `WatchtowerDesktop/Tests/TerminalCenterTests.swift::testProj20_NoSessionHostOpensNoSessionAndShowsTheReason` (no reachable host → nothing launched, the run ends with the reason in the pane and is not reported as a natural exit, so no PROJ-18 placed-session cleanup follows; the next start reaches a host that is back) and `testStartWithoutASessionHostClientOpensNothing`. No other guard changed.
- 2026-10-28 (agent coach Plan 2, board #1120, **approved in ask #722**): amendment, no guard weakened. **PROJ-22** item (4): the daily miner folds into the coach once; suggestions reach the owner as coach proposals, still only on the owner's Accept; a moved row is decided only in the coach. See the amendment in PROJ-22.
- 2026-10-26 (agent coach, board #1120, **approved in ask #659**): amendment, no guard weakened. **PROJ-22** item (3): `coach accept` is another writer of the owner's instructions, only on the owner's Accept. See the amendment in PROJ-22.
- 2026-10-26 (spec review author loop, board #1121, **owner approved in asks #653 and #658**): amendment, no guard weakened. **PROJ-12** — the Desktop's guarded `open → answered` update of an owner ask now also refuses an ask whose `spec_reviews.loop` is `author` (a hidden spec or plan review ask in the author loop, SPECREVIEW-04): such an ask is on no owner surface and never answered by the owner; every existing PROJ-12 delivery guard is unchanged, and the findings line the Desktop types for the loop (`Spec review of ask #N, round R: K findings to address — …`) goes through the same `SessionLineDelivery` rules as an answer line.
- 2026-10-25 (spec review, PR #473; spec `docs/superpowers/specs/2026-10-25-spec-review-design.md`): strengthening, no guard relaxed. **PROJ-03** — `TestProj03_AskOwnerNeverWritesTheFolder` now also files a `doc_type: spec` review ask with a reviewer launcher installed and checks it was called once while the folder stays byte-identical; the reviewer it launches (`workbench spec-review run`, detached, read-only file tools, no MCP server) writes only its own `spec_reviews` row (SPECREVIEW-01 in `docs/inventory/spec-review.md`). **PROJ-04** — core skill pack v17 (`doc_type` and the independent reviewer; main's v16 kept as a fixture, `v16CoreSHA256`), flow preset v11.
- 2026-10-25 (images and links become knowledge, board #907, **owner approved in asks #576, #590 and #594**): strengthening, no guard relaxed. **PROJ-01 note** — a target image's description reaches an agent only through `get_target` and is never indexed (guards listed there). **PROJ-02** — deleting a target image (or the workbench, by cascade) deletes its `media_items` row (`internal/db/media_purge_test.go::TestChatAndTargetDeleteTakeMedia`). **PROJ-04** — core skill pack v16: the Tools section lists `search_knowledge` / `get_knowledge_document` with the reader line for AI-described images and fetched pages (`TestWorkbenchSkill_MediaSectionsAreData`); the shipped v15 text joins the adopt-by-digest list (`v15CoreSHA256`) and the DEV-04 fixtures (`testdata/watchtower-workbench-v15.md`).

- 2026-10-31 (session progress scope, board #1352, spec `docs/superpowers/specs/2026-10-31-session-progress-scope-design.md`, **owner approved in ask #859**): **PROJ-14 amended** — a session's progress scope (rule 1) is the leaves of its bound target (`terminal_sessions.target_id`) when that target is on the board, not archived and not dismissed; otherwise (rule 2) it is its linked targets plus the subtrees of linked groups, minus every leaf owned by another session. Ownership is per leaf: the agent session of the workbench with the latest stamp — a link's `status_at` (status-changing or creating writes only) or a binding stamp, which every leaf under a session's effective bound target gets at `COALESCE(terminal_sessions.target_bound_at, created_at)` (a launch target is a binding at launch, ask #880) — a tie going to the higher session id across both sources; a bound target that is archived, dismissed or off the board gives no binding stamp. Old links got a one-time backfill `status_at = last_at` (migration 00167); `target_bound_at` is migration 00168. The writers of `terminal_sessions.target_id`: the Desktop's INSERT at launch (unchanged) and, after launch, only Go — the MCP tool `set_session_target` (workbench surface, applied directly, audited, refused before any row or audit row outside a Watchtower terminal session of the workbench) and its CLI twin, through `db.SetSessionTarget` (one write transaction: `target_id` and `target_bound_at` (NULL when cleared) plus one status-stamped link of the bound target itself — never a link row per leaf, since a link means "this session touched it" to the timeline, cleanup, review context and escalation; all or nothing). The `status_at` writers of `terminal_session_targets`: the status-writing tools and `SetSessionTarget` (the bound target's own link); links written by other tools carry none and own nothing. The tool's and CLI's `stamped` is the number of leaves under the bound target (0 when cleared); no row is written for them. A target that is archived, dismissed or outside the workbench is refused; `done` may be bound; `0` clears and keeps the links. The finish ticket follows the binding (ask #850): re-binding changes which subtree `finish_session` gates on. Guards: `internal/tools/workbench_session_target_test.go` (`TestProj14_SetSessionTarget*`), `internal/sessionreport/report_test.go` (`TestProj14_*` progress-scope tests). **PROJ-04:** core skill pack v19 (`set_session_target`).
- 2026-10-24 (board #947, spec `docs/superpowers/specs/2026-10-24-finish-whole-ticket-design.md`, **owner approved in ask #550**): strengthening, no guard relaxed. **PROJ-14 amended** — `finish_session` is refused while the session's ticket has open leaves or its changes have no AI overview that sees all of the work, unless `handover_ask_id` names an ask of this session about the ticket; only with the finish check on. `TestSessionLinks_EachWriteToolLinksItsTargets`' `finish_session` case marks its ticket done first with direct SQL, not a tool, so the linked target it asserts is still `finish_session`'s own (a supporting test, not a guard). **PROJ-04:** core skill pack v14 ("Finishing a session": the whole ticket, the overview before `finish_session`); the v13 text joins the adopt-by-digest list and the DEV-04 fixtures. New guards listed under PROJ-14.
- 2026-10-20 (board #713, Linear AI-14): note only — **no contract, guard test or status changed**. Desktop only: board columns are edited on the Kanban's header row instead of the **Board Columns…** sheet (the same whole-definition `workbench columns --set -` write, PROJ-19 unchanged); New Task becomes a panel whose column chip writes the column right after `workbench target add`; the drift popover's **Fix** starts an ordinary agent session with a fix prompt (PROJ-07 unchanged: the check stays read-only, the agent writes the board through its tools).
- 2026-10-20 (board #788, workbench header redesign): controls moved (header → title row / session strip, header buttons → ⚡ menu); no contract, guard test or status changed.
- 2026-10-24 (chat owner instructions, owner approved in ask #522): **PROJ-22 amended** — the shared session text and a new chat-only text reach every AI chat, `remember:` is a second owner write path, field/scope `chat`, chat turns in the daily suggestions; two guards added, none relaxed. See the amendment in PROJ-22.
- 2026-10-25 (mobile workbench remote, Task 11; **owner approved, ask #614**): **PROJ-16 amended** — a line from the phone reaches a Claude session while its agent works (Working, Agents working), as the Desktop Workchat already allowed; the applied echo gains `while_busy: true`. Needs approval, a line just submitted, a draft in the prompt, the grant and every other condition hold as before; Codex, shell and unknown kinds keep the busy hold (they never reach the handler). Guard `testProj16_AWorkingSessionHoldsTheLineUntilItStops` replaced by `testProj16_AWorkingClaudeSessionTakesTheLineButNeverAPrompt`; `testProj16_AWorkingCodexSessionStillHoldsTheLine` added; no other guard changed.
- 2026-10-19 (board #711, Workchat final review; **owner approved in ask #400**): **PROJ-21 amended — no guard changed.** The Status line and one Observable paragraph record the Mac's Workchat card as a second writer of `permission_requests`: `SessionControl.answerPermission` with `decided_by = "Mac"`, through the same guarded compare-and-set, with no device grant, and the Deny-only blocks (`PermissionAllowBlock`) on the card too. The Go hook prints a second deny constant, `Denied by the owner at the Mac.`, when `decided_by` is `"Mac"`; the phone's pinned `Denied from the owner's phone.` is unchanged (`TestProj21_PermissionWaitPhoneDenyPrintsDeny` untouched; `TestProj21_PermissionWaitMacWorkchatDenySaysMac` added; the Workchat card's tests in `WorkchatModelTests` are listed under the guards). Note only: the PROJ-16/21 file lists gained `WatchtowerDesktop/Sources/Services/SessionControl.swift` — the line, interrupt and answer gates moved out of the phone handlers into it — and no contract changed.
- 2026-10-19 (board #711/#758, **owner approved in ask #421**): **PROJ-12 amended** for Workchat lines only — a Workchat message keeps its line breaks and is pasted as one multi-line bracketed paste (as the code-question hand-off does); the ask answer, the phone's input and the review round lines are still one line. Heading, other wording and every guard unchanged; `WorkchatModelTests.testMultilineDraftKeepsLineBreaks` and `SessionLineDeliveryTests.testOtherLineKeysStillOneLine` pin it.
- 2026-10-18 (board #704, Linear AI-8; no contract change): the sweep plan measures up to 4 worktrees at a time (each keeps its 20 s budget); the hint keeps its ready plan for the sheet its **Clean Up…** opens and forgets it on ✕; the sheet reuses a ready plan or waits for a sheet plan still running, and closing it mid-plan leaves that plan running; a ready plan is reused only within 10 minutes, and a sheet's plan is stopped and fails after 5 minutes. Supporting `testSweepHintShownOnceAboveOneGigabyte` now asserts the hint's plan is kept (it asserted the opposite); new supporting tests `testSheetOpenedFromTheHintReusesItsPlan`, `testClosingTheSheetMidPlanKeepsThePlanForTheNextOpen`, `testStalledSheetPlanFailsAtItsTimeLimit`, `testOldReadyPlanIsPlannedAgain`, `TestPlan_SweepMeasuresWorktreesConcurrently`, `TestPlan_SweepMeasuresAtMostSizeWorkersAtOnce`. No guard changed.
- 2026-10-18 (board #849, **owner approved in ask #350**): agent analytics move to `agentlog.db`. PROJ-02's exception text is amended — unchanged in substance (analytics rows outlive a deleted workbench and are adopted by a workbench later created on the same folder), but they no longer live in `watchtower.db`, so "no rows left in `watchtower.db`" holds without an exception. `TestProj02_DeleteProjectLeavesNoRows` loses its analytics seeding and its two analytics assertions ("the analytics session survives with project_id NULL", "the analytics events survive"); its name and every other assertion are unchanged. The guarantee stays guarded by `TestAgentLog_SurvivesWorkbenchDeleteAndIsAdopted`, now in `internal/agentlogdb` against `agentlog.db`.
- 2026-10-18 (board #670 phase 2b-1, PR #398): note only — **no contract or assertion changed**. `WorkbenchBoardViewModel`'s owner writes are queued off the main thread; `testStatusWriteReportsTheParentsTheRollupMoved` gained `await vm.writesSettled()` after its synchronous `setStatus`, and `testMoveReportsBothRolledUpParentsAndExpandsTheNewOne` and `testArchivedTargetsShowOnlyWithTheToggleAndReopeningRestoresOne` hoist the awaited `move`/`setStatus` result into a `let`. PROJ-05's rollup reporting and PROJ-15 are unchanged.
- 2026-10-18 (board #670 phase 2a, heads-up to the owner): **no contract changed and no assertion changed.** `DatabaseManager.wipeLLMData` is `async` (it no longer writes on the main thread). The PROJ-02 guard `testWipeLLMDataPreservesProjectTargets` changes mechanically and only that way: it gains `async`, and the wipe and its setup writes and reads gain `await`. Every assertion is byte-identical.
- 2026-10-17 (board #588, review #546 fix wave; **approved by the owner in ask #310**, which sent #588 into work and accepted that a quit with a busy database may take a few seconds longer, with a progress indicator): **PROJ-17 amended — the quit commit of the Undo batch.** It moved from a 2 s main-thread wait in `willTerminate` (always lost under the 5 s busy budget, so the session came back at launch) to `QuitCoordinator`'s async phase: started at the beginning, alongside the chat, terminal and daemon steps, awaited before the reply, on every quit (sessions kept or stopped, an update's relaunch), waiting for every delete write in flight as one set, bounded at `DBLockInstrumentation.busyTimeoutMS` + 3 s (8 s), with a "Finishing session deletes…" panel after 0.5 s. Guard `testProj17_QuitCommitsPendingDeletes` unchanged except that it now awaits the call; supporting tests added (`testQuitBoundOutlastsTheBusyBudget`, `testQuitCommitsAWriteSlowerThanTheOldWait`, `testQuitWaitsForTheTimersCommitAndItsOwnBatch`, `testTheQuitStepCommitsTheBatch`, `QuitCoordinatorTests.testPendingDeletesRunAlongsideTheQuitAndBeforeTheReply`, `QuitProgressPanelTests`).
- 2026-10-17 (board #517, answer a permission prompt and interrupt from the iPhone; spec `docs/superpowers/specs/2026-10-17-phone-permission-answers-design.md` §7; **owner approved, ask #263 / #265**): **PROJ-21 added** — a permission prompt is answered from the phone only by an explicit Allow once or Deny through the `PermissionRequest` hook (`workbench permission-wait`, migration `00130` `permission_requests`), from a device with its own `permissions_allowed` grant; the answer types nothing, allows one call and loses to a Mac answer; `session_interrupt` sends one Esc under the typing grant while Working only. **PROJ-16 amended** — the heading's last clause reads "nothing typed from the phone ever answers a permission prompt", the Observable points to PROJ-21; no PROJ-16 guard changed. The Swift guards were written as `testProjNN_*` and renamed `testProj21_*`; the Go hook's key exit-path tests renamed `TestPermissionWait_*` → `TestProj21_PermissionWait*`.
- 2026-10-17 (board #517; **owner approved, ask #312**): **PROJ-21 strengthened — no guard relaxed.** The Deny-only settings paths gain `.git/config`, `.mcp.json`, `.envrc`, `.gitconfig` and `.watchtower/workflow.md`; `testProj21_ASettingsPathEditCannotBeAllowed` lists them (`.git/config` moved there from the allowed list).
- 2026-10-17 (board #517, final review fix wave; **owner approved, ask #268**): **PROJ-21 strengthened — no guard relaxed.** Two Deny-only rules, enforced by the hub (`answer_on_mac`, the row left pending) and mirrored on the phone's card through one `PermissionAllowBlock`: a shortened summary (migration `00130` gains `summary_clipped`, edited in place before release) and an Edit/Write/NotebookEdit of a `.claude`/`.codex`/`.agents`/`.git/hooks` path or a shell rc/profile file. A stopped hook (SIGTERM, three failed reads in a row) closes its row `expired`; `TestPermissionWait_CancelExitsSilently` now asserts `expired` instead of `pending` (strictly stronger). The Desktop's expiry waits for the launch's reattach before judging liveness. The Bash description joins as `\n# `; the interrupt's prompt refusal reads "A permission prompt may be open — answer it on the Mac or with Deny". New guards listed under PROJ-21; wording of steps (2) and the DB-failure guard corrected.

- 2026-10-17 (board #496, final review): **PROJ-20 text corrected — no guard changed or relaxed.** Every build shares one host (the "another bundle id lives in its own host" limit was false); a takeover tells the losing pane, which neither reattaches nor reports an exit; an exited-while-away run is attached for its last output before its one exit report; the local fallback applies only when the host is unreachable at app launch; an update and a log-out never ask about sessions (a recording or unsent ask answers still prompt); the idle exit ignores the app's control connection.

- 2026-10-17 (board #496, workbench sessions survive an app restart; spec `docs/superpowers/specs/2026-10-17-workbench-sessions-survive-restart-design.md`; owner asks #246/#247): **PROJ-20 added** — a hosted session survives an update and a Keep Sessions quit and is adopted without a relaunch. Quit path changed: an update and a system log-out/restart/shutdown detach without asking, a plain quit with live hosted sessions offers Keep Sessions and Quit / Stop Sessions and Quit / Cancel, **Reset All Data** always stops sessions. No other contract text or guard changed; the CHAT-03 quit order is unchanged. Guards: `TestSessionHost20_SessionSurvivesClientDisconnect`, `testProj20_ReattachAdoptsRunningSessionWithoutRelaunch`, `testProj20_UpdateQuitDetachesHostedSessions`.
- 2026-10-16 (board #563; **owner approved 2026-10-12, ask #175**): **PROJ-10 amended** — appended, nothing weakened. The branch popover fetches origin (`workbench git fetch`: `git fetch --prune origin`, 20 s, its process group killed at the deadline; no credential helper, askpass, ssh prompt, proxy command, folder upload-pack or alternate-refs command, path remote or non-network transport can run, so no dialog from git, ssh or a helper; the automatic fetch never reaches the ssh agent or the Keychain, only the owner's Fetch button may use the agent) in the background when the last try is over 5 minutes old and from a Fetch button, one fetch at a time per repository, held by the view model; a failure is a quiet note and the list keeps working on local refs. A "Remote only" section lists origin's branches with no local copy, and **Check out** (`workbench git checkout`) makes a local tracking branch and switches to it behind the switch's guards and confirmations (no Pull button: that would write the work tree). New guards listed under PROJ-10; every existing `TestProj10_*`/`testProj10_*` and `TestProj07_*` unchanged.
- 2026-10-16 (board #376, **PROJ-04 amended, owner approved in ask #312**): a pre-rename folder whose `watchtower-workbench` registration fails (a failed `claude mcp add`, no claude CLI) is no longer left entirely on its old skill, hooks and registration: the old setup no longer runs since the aliases were removed, so the install migrates the files as a successful migration does (new skill, hooks and allow rule in; our un-edited old skill, old hook entries and the old skill's exclude line out; an edited old skill still kept) and reports the registration failure on its own. The old registration still goes only once the new one is in, so `integrate status` keeps reporting the folder `legacy` and Repair stays offered while claude can see it; without claude nothing legacy is left that status can see, so Repair no longer loops. `devpack.keptLegacySetup`/`keptLegacySkill` are removed and `resync --json`'s `legacy_skill` no longer reads `unchanged`. Supporting tests rewritten to the new contract: `TestInstallWorkbench_FailedAddLeavesTheWholeLegacySetup` → `TestInstallWorkbench_FailedAddStillMigratesTheFiles`, `TestInstallWorkbench_LegacyFolderWithoutClaudeNamesBothCommands` (now asserts the migrated files and a non-legacy status), `cmd`'s `TestIntegrateWorkbenchStatusJSON_ReportsTheCurrentRegistration` and the `legacy folder whose registration failed` subtest of `TestWorkbenchResync_SuggestionsMatchTheRegisteredVocabulary`; Desktop `WorkbenchCLITests.testLegacyFolderWithoutClaudeRepairSettles` added. `TestProj04_ResyncKeepsAnEditedLegacySkill` and `TestProj02_RemoveLegacyFolderLeavesNothingInstalled` run unchanged.
- 2026-10-16 (board #376, owner decision in ask #312): **tombstone for the pre-rename spellings** — strengthening, no guard relaxed. The aliases stay removed; `watchtower project …` and `mcp --project N` now reach a tombstone instead of failing as unknown: `project brief` prints one stdout line ("Watchtower: this folder was set up before the Workbench rename and its setup no longer runs — ask the owner to run Repair install in Watchtower (or 'watchtower workbench resync N').", the parenthesis only when the argv names N), every other `project …` prints that line on stderr only with empty stdout, all exit 0 and read no config or database; `mcp --project N` fails with the same line and serves nothing. This replaces the 2026-10-15 entry's "fails as an unknown command with exit 1" for the old Stop hook. The naming note says so and PROJ-07 gains a note; guard `cmd/workbench_test.go::TestWorkbench_NoPreRenameCommandOrFlag` (rewritten to the tombstone, its never-`exitCodeError` assertion kept) is listed as supporting under PROJ-07.
- 2026-10-16 (diff reviewer Plan 3, board #328, **owner approved in ask #214** as a marker bump only; renumbered v11 → v12 because board #267 took v11 on main first): **PROJ-04** — the core workbench skill's pack marker moves `v11 → v12` only; the install rules are unchanged (the shipped v10 and v11 texts join the DEV-04 re-install fixtures as `watchtower-workbench-v10.md` and `watchtower-workbench-v11.md`, so an un-edited v1–v11 copy is updated by resync/Repair and an edited one is kept, with board #267's preset rule for an edited v10 unchanged). v12's "Review rounds" teaches reading `.watchtower/review.md` and calling `annotate_changes` before handing work back, answering every comment with `reply_review_comment` (`resolved: true` once fixed; the owner can reopen), and not redoing hunks `get_review` lists as undone by the owner. **PROJ-12 unchanged**: the round's delivery line is the same; reverts reach the agent through `get_review`. No guard relaxed (`TestWorkbenchSkill_TeachesFinishingASession` asserts v12; `TestWorkbenchSkill_UpgradesAnUneditedPreviousVersionAndKeepsAnEditedOne` gains the v10 and v11 fixtures).
- 2026-10-16 (board #267, workbench board columns; spec `docs/superpowers/specs/2026-10-16-workbench-board-columns-design.md` §8; **PROJ-19 added, owner approved: spec ask #209, plan ask #211, decisions ask #202**): migration `00126` (renumbered from a duplicate 00125 on 2026-10-17) (`workbench_board_columns`, `targets.board_column_id`, `projects.board_hidden_statuses`, the match triggers); `watchtower workbench columns <id> [--json] [--set -]`; `update_target` takes `column`; a hidden `in_review`/`blocked` is refused on the workbench MCP surface; `column` appears in `workbench_board`/`get_target` and `columns`/`hidden_statuses` in `workbench_info` only when defined; the brief gets a Board columns section (at most 1000 characters, else one fallback line) and a Turned off line. **PROJ-04:** the workbench skill is pack **v11** (the column and turned-off rules; an unedited earlier copy upgrades, an edited one is kept, as for every bump). **PROJ-05, PROJ-06, PROJ-07:** note only, columns do not touch them. The Desktop gets the **Board Columns…** sheet, drag between columns and a column picker in the target panel; the phone shows the column title in place of the status label. A column title made only of digits is refused (`validateBoardColumns`, mirrored in the Desktop draft), so a column can be named by id or by title without ambiguity. Guard note: the PROJ-15 supporting test `TestMigration00105_ArchivedThroughStartsNull` now checks only the archive view at its `DownTo(104)` step (the board reader needs 00126's table, a schema state `db.Open` never produces); the full `requireArchived` check after Up is unchanged; acknowledged by the owner in ask #229 (2026-10-16).
- 2026-10-16 (session chat feed, board #477): note only — **no contract, guard test or status changed**. Migration `00127` adds the `terminal_session_agent_sessions` ledger (agent session ids and times, cascade on the tab's delete, written by triggers on `terminal_sessions`); **PROJ-02** still holds (deleting a tab removes its ledger rows through the FK cascade, guard `TestTerminalAgentSessions_CascadeOnDelete`). The chat pane's contracts are FEED-01..04 in `session-feed.md`.
- 2026-10-16 (Automations P5 part 2, board #753; spec `docs/superpowers/specs/2026-10-14-automations-design.md` §13.1, §13.3): **PROJ-12/PROJ-13 strengthened — the Desktop half.** An automation's ask is never typed, held or queued into a terminal, whatever session it names: `OwnerAsksViewModel.answer` skips `SessionLineDelivery` when `automation_run_id` is set and wakes the automations loop instead (`automations wake`, best effort); `deliverHeldAnswers` has no entry for it. Guard `WatchtowerDesktop/Tests/OwnerAsksAutomationTests.swift::testAutomationAskIsNeverDeliveredToATerminal`; every existing PROJ-12/PROJ-13 guard green unmodified. The stack names such an ask "⚙ <automation> · run #N" and its closed ones leave "Outside the app" for a "⚙ Automations" line (`OwnerAskQueries.closedCounts` counts no session-less automation ask; `closedAutomationCount`; `testClosedAutomationAskNamesItsRun`, `testClosedAutomationAsksAreNotOutsideTheApp`). **PROJ-03:** the ask #272 amendment written in Task 8 is present with its guards (entry below); the Desktop's edit form and Change in words reach it only through `automations save` and `save_automation` — no new Desktop write path. **PROJ-11 note, no text changed:** a session `AutomationSessionCenter` launches is an ordinary session started in the background (R-P5-7); its agent launches, Resume included, carry `WATCHTOWER_AUTOMATION_RUN_ID`. No guard relaxed.
- 2026-10-16 (Automations P6 templates, board #753; **PROJ-03 amended, owner approved in ask #188 (2026-10-16, install-template)** — a different ask from the 2026-10-12 ask #188 of board #565/#568): `automations install-template <name> --workbench N`, and the Desktop gallery install that calls it, count as an explicit owner write of automation recipes: only under `<folder>/.watchtower/automations/`, a taken slug refused, never an overwrite, atomic writes, a symlinked path component refused, every recipe installed unconfirmed and disabled. Amendment text in PROJ-03 next to the ask #272 one (kept as it was); the existing `TestInstallTemplate_*` guards are listed under PROJ-03; no code or guard changed.
- 2026-10-16 (Automations P5 Task 8, board #753; spec `docs/superpowers/specs/2026-10-14-automations-design.md` §14.6, D17; **PROJ-03 amended, owner approved in ask #272**): P3's ruling R-P3-5 is lifted — `save_automation` takes `workbench_id`: Normalize resolves the workbench through `Deps.Workbench` (an unknown one, or a recipe folder with a symlink in its existing path, is refused with no row) and pins `path = <folder>/.watchtower/automations/<slug>.md` (canonical) and scope `workbench:<id>`; Execute, in the owner's `actions apply` process after Approve, re-checks the path, the symlink rule and the pinned content hash, writes atomically (creating `.watchtower/automations/` 0755), rescans that folder and confirms. `automations save --path` already wrote only that folder's `<slug>.md` of a known workbench (P1); the shared symlink check moved to `automations.RefuseLinkedRecipeDir`. The amendment text is in PROJ-03; new guards `TestSaveAutomation_WorkbenchWritesIntoItsFolder`, `TestAutomationsCLI_SavePathOutsideWorkbenchAutomationsRefused`; every existing PROJ-03 guard (`TestProj03_AskOwnerNeverWritesTheFolder`, the code viewer's `testProj03*`) unchanged. The Desktop form's workbench rows become editable in Task 12.
- 2026-10-16 (board #411, Desktop New Task): note only — **no contract, guard test or status changed**. The Desktop board creates targets too (header **New Task**, under the current scope; card menu **New Sub-task…**): `WorkbenchBoardViewModel.createTarget` runs `watchtower workbench target add`, the phone's owner writer, so the creation is recorded as `owner` (PROJ-06), Go does the PROJ-09 parent check and the PROJ-05 rollup, and the new target plus every parent whose status moved are reported through `onOwnerWrite` so the owner is never notified about their own change.
- 2026-10-16 (Automations P5 part 1, board #753; spec `docs/superpowers/specs/2026-10-14-automations-design.md` §13): **PROJ-02 strengthened** — deleting a workbench also removes its automation rows (`automations`, `automation_runs`, `automation_run_steps`, `automation_state`, `automation_outputs`) and the owner asks its automations filed; guard `TestProj02_DeleteRemovesAutomationRows`; the recipe files under `.watchtower/automations/` stay (owner's repo files). **PROJ-12/PROJ-13:** an automation's ask never reaches a session (see the entry above; guard `TestAutomationAsks_InvisibleToSessionReaders`); the Desktop-side guard that the terminal delivery excludes it follows in part 2. **PROJ-11 note, no text changed:** a session an automation's `session()` starts is an ordinary workbench session (same hooks, states, report and cleanup); for the run, "stopped" means the process ending, reported by the Desktop through `automations session-ended` (R-P5-3). No guard relaxed.
- 2026-10-16 (Automations P5 Task 6, board #753; spec `docs/superpowers/specs/2026-10-14-automations-design.md` §5, D6/D7): **PROJ-12 and PROJ-13 strengthened — no contract text weakened, no guard changed.** A workbench automation's `ask()` files an `owner_asks` row with `session_id` NULL and `automation_run_id` set (migration `00122`); its run waits for the answer itself and marks it `delivered`. Every session-side reader leaves such a row out (`a.automation_run_id IS NULL`): the brief's "Answered asks for you" and its other-sessions count (`AnsweredAsksForBrief`), `list_asks` (`OwnerAskFilter.ExcludeAutomation`), `get_ask`, `withdraw_ask` and ask_owner's `previous_ask_id` (all through `askInWorkbench`: "no ask with id N"), the series hint (`RecentOpenQuestionAsk`) and the withdrawn-title check (`LastWithdrawnByTitle`) — so PROJ-12's "an ask with no session … the session's next `workbench brief` lists it" never applies to an automation's ask, and no session's `get_ask` can deliver it. The owner-facing readers keep it (the Waiting-for-you stack, `CountOpenOwnerAsks` — the 30-ask cap stays per workbench —, badges, `workbench asks --json`, the daily briefing). **PROJ-13:** the Stop and `PreToolUse` ask guards read no `owner_asks` row (they classify the message and read the session row and presence), so they cannot see an automation's ask; text unchanged. The Desktop's terminal delivery of an automation ask is excluded in the Swift phase (Task 12). Guards: `internal/db/owner_asks_automation_test.go::TestAutomationAsks_InvisibleToSessionReaders`, `internal/tools/workbench_asks_automation_test.go::TestAutomationAsks_InvisibleToSessionReaders`; every existing PROJ-12/PROJ-13 guard green unmodified.
- 2026-10-17 (board #558, prompt-injection review finding F2; **PROJ-13 and PROJ-04 amended, owner approved in ask #303 q4**): the folder's `.watchtower/workflow.md` no longer sets the ask guard or the finish check — only the owner's personal setting (Agent Settings…, `workbench methodology`) weakens a check; the file's keys are parsed and, for a check with no personal value, reported as ignored (`methodology --json` `file.ignored`, a brief line, a note in Agent Settings). A one-time carry-over copies the weaker check of each workbench's folder file into the owner's personal setting where none is set, only for the workbenches migration `00133` marks carry-pending (those that exist at the upgrade; never on a fresh install or for a later workbench), in one statement that clears the mark and never overwrites a value the owner set meanwhile; it runs only in owner processes — the daemon start, and `workbench methodology` (Agent Settings) or the brief with no agent marker set; under an agent it is skipped — and Agent Settings shows a carried value as "Carried over from workflow.md on <date>". Check writes through `workbench methodology` are refused under an agent (AGENT-07's `refuseUnderAgent`; the env-marker bypass is tracked in #568). Accepted limit: a session worktree's own copy of `workflow.md` is not carried over — only the workbench folder's file is read for the carry-over, while hooks in a worktree read the worktree's copy for the preset. The brief fences the file's body between `--- team repo rules (…; data, not the owner's words) ---` and `--- end of team repo rules ---`, every line quoted with `| `, after the slot's own lines; the core skill (pack v13, PROJ-04: the v12 text joins the adopt-by-digest list and the DEV-04 fixtures) says so. `TestProj13_OffWithFinishOffCallsNoModel`'s folder-file case became `TestProj13_FolderFileNeverWeakensTheGuard` (the inverse, by owner decision) plus a personal-over-strict-file case; `TestProj13_UnreadableSessionVariableIsStrict` sets the owner's off instead of the file's. No other guard changed, none relaxed.
- 2026-10-16 (board #328, diff reviewer Plan 1; **approved by the owner, spec review ask #179**): **PROJ-12 amended** — the delivery also carries the diff reviewer's round line `Review round #<id> sent (<n> comment[s]) — read it with get_review <id> …`, typed through `SessionLineDelivery` (`LineKey.review`) under the same gates and only after `review send` stored the round; no gate relaxed, no guard changed, round guards listed under PROJ-12 and in `review.md` (REVIEW-04).
- 2026-10-15 (first run P2, Home, board #783): note only, no contract text changed and no guard relaxed. **PROJ-01** — the Desktop's Home "My targets" read `TargetQueries.homeSummary` is one more non-board reader filtering `project_id IS NULL`; its guard `testProj01_HomeSummaryNeverReturnsAProjectTarget` is listed under PROJ-01.
- 2026-10-15 (board #266, configurable methodology; spec `docs/superpowers/specs/2026-10-15-workbench-configurable-methodology-design.md` §9; **PROJ-13, PROJ-04 and PROJ-02 amended, owner approved in asks #141 (modes), #146 (spec) and #150 (plan)**): **PROJ-13** gains the ask guard modes (`strict`/`soft`/`off`) and the finish check (`on`/`off`) for the Stop and PreToolUse guards, resolution failure → strict + on, and off with the finish check off → no model call. **PROJ-04** — the install writes the v10 core and the `watchtower-flow` preset, removes the preset only when ours, and keeps a drifted pre-v10 single file without a preset. **PROJ-02** — a delete removes our preset too. **PROJ-08** — listing only: the installed preset directories are skipped from the folder's docs index like the core. **PROJ-14** unchanged, noted: with the finish check off a session the agent does not finish ends as Stopped without a summary; only `finish_session` marks a session finished. **PROJ-03** unchanged: the Desktop's "Create workflow.md" runs the CLI on the owner's click and never overwrites a file; the agent never writes `workflow.md` or its own checks (no MCP tool changes them). PROJ-07 and PROJ-11 unchanged. All existing guards kept, none relaxed.
- 2026-10-15 (board #376, spec `docs/superpowers/specs/2026-10-02-workbench-rename-design.md` §10, owner approved in ask #209): the pre-rename aliases are removed — no `watchtower project` command, no `--project N` flag, no `mcp --project N` or old tool names. The Naming note says what an un-resynced folder does now (its old hooks and server no longer run until a resync / Repair migrates it) and what stays (that migration and the removal of a pre-rename setup, PROJ-02/04, and the old→new tool name map for stored rows, DEV-06). PROJ-02's legacy sentence is reworded from "both vocabularies" to "the pre-rename setup", same meaning; PROJ-04 is unchanged. `TestProj07_StopHookFailuresAreSilent` loses its legacy-vocabulary block (a `--project` Stop hook spelling that no longer exists); every other assertion stays. A never-resynced folder's old `project check --project N --stop-hook` entry now fails as an unknown command with exit 1 and nothing on stdout — a non-blocking hook error, never exit 2 — so it still never traps a turn. Every PROJ-02/04 legacy guard (`TestProj02_RemoveLegacyFolderLeavesNothingInstalled`, `TestProj04_ResyncKeepsAnEditedLegacySkill`) runs unchanged.
- 2026-10-15 (Automations P1, board #753): note only, no contract text or guard changed. The owner's `watchtower automations` CLI can write and remove recipe files in a workbench folder's `.watchtower/automations/` (`save --path` atomically through `fsutil.WriteFileAtomic`; `delete` removes only a regular recipe file in that folder); `dry-run --file` and `rescan --workbench N` read it. No Desktop path, workbench MCP tool or daemon code writes the folder in P1, so PROJ-03 (the Desktop's writes) is unchanged; the owner-approved PROJ-03 amendment (ask #272, automations spec §14.6) is written into PROJ-03 with Automations P5, which adds the Desktop save.
- 2026-10-14 (board #535, session cleanup; spec `docs/superpowers/specs/2026-10-12-session-cleanup-design.md` §13, business page `…-business.md`; **PROJ-18 added, PROJ-11, PROJ-04 and PROJ-02 amended, owner approved 2026-10-12, ask #193**): `watchtower workbench cleanup` (`internal/sessioncleanup`, migration `00111`: `terminal_session_worktrees` + `terminal_sessions.cleanup_result`/`cleanup_at`) plans, then with `--apply` removes, the linked worktrees and local branches a session's agents created — never unsaved, unpushed, in-use or someone else's work (PROJ-18, the approved wording verbatim plus the stricter as-shipped list); the skill pack's finishing step runs it (DEV-04 changelog: pack v8); the Desktop offers it on Delete Session (**Delete and Clean Up**, the default, or **Delete Only**), per session (**Clean Up…**) and as the owner's sweep (**Clean Up Old Worktrees…**, with a one-time hint above 1 GB). **PROJ-11:** the state hooks record each new (worktree root, branch) of any agent of the session, at most 64, without git; a ledger failure never costs the state write. **PROJ-04:** the install adds one `permissions.allow` rule `Bash(<bin> workbench cleanup:*)` (the bin quoted only when unsafe, ours only with an absolute `watchtower` bin, the owner's entries never touched). **PROJ-02:** the folder removal deletes that rule; the ledger goes with the session row by cascade (`TestProj02_RemoveProjectLeavesNothingInstalled` and `TestProj02_DeleteProjectLeavesNoRows` extended, assertions added). **PROJ-17:** note only — `delete` (✕, ⌘⌫, Delete Only) is a no-op and Start fresh refused on a row a cleanup runs on, and every resume of a row whose terminal Delete and Clean Up closed is refused. **PROJ-14** unchanged (the report only reads `cleanup_result`). No guard relaxed.
- 2026-10-14 (merging main into feature/533-sessions; no new principle, no guard changed): **PROJ-16** — Ready to check (#534, ask #195) counts as idle for a phone line: it is a resting form of Finished / Waiting for you. **PROJ-17** — renumbered because PROJ-16 is the phone-typing contract (main); the session cleanup of board #535 is PROJ-18 (its inventory entry follows with #535); its phone-list wording now says the row leaves and comes back on the hub's next 30 s full tick, not at once (main's #724 removed the fast nudge).
- 2026-10-14 (target 156; **approved by the owner 2026-10-14, ask #118**): **PROJ-02 amended — an exception for links leaving the folder.** When the removal refuses a file or directory linked outside the folder (PROJ-04), the delete still completes and names the exact outside file and what to remove by hand: `devpack.OutsideFolderError` (an `ErrSymlinkOutsideFolder` refusal carrying the outside path; the error text is unchanged) and `devpack.OutsideFolderHints`, printed by `workbench delete` (stderr, `--json` `removal_hints`) and `integrate remove --workbench N`, shown by the Desktop's delete warning in place of the raw error. New guard `TestProj02_DeleteWithASettingsLinkOutsideNamesTheLeftoverHooks`; no guard changed.
- 2026-10-14 (target 156, security review group 146; **approved by the owner 2026-10-14, ask #109**, "refuse with an error"): **PROJ-04 amended** — a `settings.local.json` (or imported `.codex` hook file) symlink is followed only while its target stays inside the workbench folder; one leaving it (e.g. to `~/.claude/settings.json`, which made our hooks global) is refused by install and removal before any write, with an error naming the link, its target and the fix (`devpack.ErrSymlinkOutsideFolder`); likewise a `.claude`/`.codex` directory (any directory between the folder and the file) that is a symlink leaving the folder, and a `.claude`/`.claude/skills`/`.agents/skills` (or skill) directory linked outside it: the skill install and removal refuse before writing or removing a skill file (guard `TestProj04_SkillDirectoryLinkOutsideTheFolderIsRefused`, with `TestProj04_SkillDirectoryLinkInsideTheFolderIsFollowed` for a link inside). The two symlink guards `TestProj04_InstallAndRemoveThroughASymlinkKeepTheLink` and `TestProj04_RemoveLeavingNothingThroughASymlinkEmptiesTheTarget` had their link target moved inside the folder — the intended change, their assertions unchanged (a link is kept and written through); new guards `TestProj04_SymlinkOutsideTheFolderIsRefused` and `TestProj04_DedupeRefusesASymlinkOutsideTheFolder`. The git `info/exclude` file keeps following its link (it lives in the git dir). No other guard changed.
- 2026-10-13 (mobile E2E final review, **owner approved, ask #96**): **PROJ-16 condition (0) gains a dated note**, heading, guarantee and guards unchanged. Under E2E every relay record is sealed to a linked phone's key, so a record that opens under no linked phone's key (an unknown or a removed key) is dropped with no answer — the Mac cannot seal a reply to a key it does not know (D9) — instead of being answered `device_not_linked`; a record that opens under a linked phone's key but names another `device_id` still gets `device_not_linked`. Nothing unlinked is typed either way.
- 2026-10-12 (board #565, WT1–WT4 #566–#569; spec `docs/superpowers/specs/2026-10-12-session-worktree-design.md` §8; **PROJ-11, PROJ-10 and PROJ-03 amended, owner approved 2026-10-12, ask #188**): a session knows the folder its agent works in. **PROJ-11** — the main agent's hook events record their `cwd` in `agent_cwd`/`agent_cwd_at` (migration `00110`) without touching any state column. **PROJ-10** — `workbench git status|branches|switch|create --folder F` resolve F against the repository's worktrees before any git runs there (`folder_not_a_worktree`, `folder_unreadable`, `git_failed`; scope `""` = unresolved), and the header's branch menu works on the shown session's worktree, unavailable for a worktree Go did not place; the agent check counts an unknown, stale or removed place. **PROJ-03** — the code viewer works on that root with tabs and buffers per root (lexical key), and a removed worktree is never written again. No guard relaxed, renamed or split; new guards listed under each contract.
- 2026-10-12 (board #480, sessions panel; spec `docs/superpowers/specs/2026-10-12-sessions-panel-design.md` §4.2–§4.3 and §8.2; **PROJ-17 added, owner approved 2026-10-12, ask #195**): a session delete is deferred — the row is hidden and its process stopped at once, its DELETE runs when the 5 s Undo window of the batch ends or the app quits, and Undo restores the whole batch untouched. The spec's "PROJ-16" became PROJ-17 (PROJ-16 is the phone typing contract; the session cleanup of board #535 is PROJ-18). **PROJ-02** and **PROJ-14** unchanged: the same DELETE with the same cascades, only later; nothing writes report links. `testQuickDeleteTable` renamed to the guard `testProj17_QuickDeleteTable` (assertions unchanged). Known limits: a crash or `kill -9` inside the window leaves the row (it is listed again on the next launch); the phone's session list drops the row only on the hub's next 30 s full tick (main's #724 removed the fast nudge for this kind) and, after Undo, shows it again only on the next tick; a late async hook of the killed process may still write the row's state, which Undo then shows.
- 2026-10-12 (board #534, sessions panel; spec `docs/superpowers/specs/2026-10-12-sessions-panel-design.md` §8.1; **PROJ-11 amended, owner approved 2026-10-12, ask #195**): a session whose open asks are all `check` or `review` asks (no `question`) shows **Ready to check** (purple, checklist glyph, "Ready for review" when every one is a review) instead of Finished or Waiting for you. It sits between Agents working and Finished in the order (ten kinds), is not run-scoped (a ring when not live), counts as at the prompt (`isAtPrompt`, PROJ-12's Return unchanged) and gets no state notice — the ask's own notice now reads "Ready to check: <title>" / "Ready for review: <title>". One open question keeps Waiting for you. `fetchAgentStates` adds `open_question_asks`/`open_review_asks`; no migration. The phone hub wires the kind `ready_to_check` and the tone `purple` (Kit known values appended, wire order unchanged). Guards extended, none relaxed or renamed: `testProj11_StateOrder` (ten kinds; the `row` helper's `questions` defaults to `openAsks`, so the earlier rows keep their expectation), `testProj11_OneNoticePerTransition`; new guards listed under PROJ-11.
- 2026-10-12 (B18 review round 1, same task; within the OD-1/OD-2 approval): **PROJ-16 tightened**, heading and guards unchanged, supporting tests added. A held line is no longer retried by the state reads its own tries make (`SessionLineDelivery` counts its own reads and `statesRead()` ignores them; the app wires it through `SessionLineDelivery.follow`) — before, a line held by its gate retried itself in a tight read loop while the agent worked. A session counts as busy right after the app submitted a line into it until a hook reports after the submit (30 s cap). A retry types only after claiming its sidecar row and only while its hub runs (`SessionLineDelivery.GateAnswer.drop`), so a cancel or a hub stop during a retry's read types nothing and a quick stop and start types at most once. Only the phone that sent a line may cancel it. The phone's toggle revokes the grant only on its own on→off change. The text rule is `SessionInputText` (Kit), shared with the phone: a CRLF is one space and format characters stay (`TerminalCenter.submitPrompt`/`sendPrompt` and `WorkbenchCommentPrompt.terminalPayload` gain `keepingFormatCharacters`, default false — answers and hand-offs unchanged). **PROJ-12 wording and guards unchanged**: a delivery's own reads no longer set off a retry of the held answers either; a held answer still goes on the next successful read of the state center.
- 2026-10-12 (mobile POC plan B, Task 18, spec `docs/superpowers/specs/2026-10-07-mobile-poc-design.md` §6.6, §10, §11; **owner approved 2026-10-07, OD-1 and OD-2**): **PROJ-16 added** — a line from the owner's phone (`session_input`, `session_finish_request`) reaches a Claude Code session only from a device linked by a QR scan and allowed to type on the Mac, only while the agent is idle and the prompt holds no draft, and only through `SessionLineDelivery` under PROJ-12; held lines are echoed with their reason, retried on state reads, expire after 24 h, survive a hub restart, fail on a revoke and can be cancelled; nothing from the phone answers a permission prompt. Code: `Services/MobileHub/Handlers/SessionInputHandlers.swift` (deleted in go hub plan 3 Task 24), the sidecar's `held_session_lines` and `devices.typing_requested`, `MobileLinkCenter`'s typing request and revoke hooks. **PROJ-12 unchanged in wording and guards**: `SessionLineDelivery.deliverLine` gains an optional per-line gate asked right before the paste (an ask's answer passes none), and a held line is tried again at the end of another line's delivery only when it was queued behind that line — a line held at a permission prompt or after a failed read still goes on the next successful state read, as PROJ-12 says (the old retry after every delivery could spin while two lines stayed held).
- 2026-10-12 (board #399, Codex as a Workbench agent; spec `docs/superpowers/specs/2026-10-12-codex-workbench-agent-design.md` §13 and §15, business spec `docs/superpowers/specs/2026-10-12-codex-workbench-agent-business.md`; **owner approved the spec, which carries these amendments, in ask #189**): a workbench terminal session can run Codex CLI. No new PROJ number (no new principle): **PROJ-02** (delete also removes the Codex skill copy, never the shared trust), **PROJ-04** (`integrate codex`: only our skill copy and exclude line in the folder, only our entries removed from imported `.codex` hook files, only our `hooks.state` trust entries in `~/.codex/config.toml` through codex's API — narrower than the spec's §13 wording, since `--remove` never removes trust), **PROJ-11** (heading "never steer Claude Code" → "never steer the session's agent"; the codex mapping table and codex v1 limits), **PROJ-12** (the gates apply to codex rows; the input profile is per agent), **PROJ-13** (the ask guard for codex: `request_user_input`, `last_assistant_message`), **PROJ-14** (the report includes codex rows; the comment `agent_label` follows the row) amended. Migration `00109` rebuilds `terminal_sessions` (`kind` adds `codex`; a codex row may hold a NULL id until its first SessionStart; `agent_transcript_path`). Every existing `TestProj*`/`testProj*` guard is unchanged and green; new guards are listed under each contract. The v1 limits note (d) of "Owner asks" is updated.
- 2026-10-11 (board #543, child of #411; spec `docs/superpowers/specs/2026-10-10-session-background-agents-design.md` §11 and Appendix C): **PROJ-11 amended, approved by the owner in ask #167** ("only while they work") — a named agent-team teammate counts toward Agents working only inside its own turn. Claude Code lists a teammate in `background_tasks` as `running` from spawn to shutdown, idle or not, under an id that is not its hook `agent_id`, so the list cannot say; its `SubagentStart` (every message it handles) and `SubagentStop` (its turn's end) can. Migration `00108` adds the Go-only `terminal_sessions.agent_turns`; the new async `SubagentStart` state hook and `SubagentStop` record turns; the count adds the open unlisted turns, capped by the listed teammates, and drops subagents whose turn closed — which also fixes the #543 tail where the last `SubagentStop` left the count at 1 because the list still carried a subagent that had stopped just before it. **PROJ-04 amended** (same approval): six state hook entries; a malformed owner `hooks.SubagentStart` is refused like the others. Guards: `TestHasStateHooksNeedsAllFiveCoreNeedsFour` became `TestHasStateHooksNeedsAllSixCoreNeedsFour` and `TestInstallStateHooksAddsSubagentStop` became `…AddsSubagentStopAndStart` (supporting, each with the sixth entry, no case dropped); `TestBackgroundSubagentsCountsSubagentsAndWorkflows` became `TestBackgroundAgentsCountTable` plus `TestBackgroundAgentsLeavesOutTheStoppingAgent` (every case kept, the three `except` cases in the second); `TestProj11_SubagentStopOnlyLowersTheCount`'s last step now pins that a `SubagentStop` over `working` changes only `agent_turns` (it wrote nothing at all before) — every other column still byte-identical. No guard relaxed otherwise. Folders need Re-run Setup / Repair once more. Review fixes (same PR): `GetTerminalSession` never reads `agent_turns` (`workbench asks` and the ask guard open a 00107 database unmigrated; `TestGetTerminalSessionNeedsNoAgentTurnsColumn`); `MarkTerminalAgentRun` keeps its stamp as the turns' run mark and an earlier turn stamp writes nothing; a SubagentStop never counts its own agent; a replaced unreadable `agent_turns` is one stderr line.
- 2026-10-11 (owner asks v2, board #395/#501/#503, spec `docs/superpowers/specs/2026-10-10-owner-asks-v2-design.md`, business spec `docs/superpowers/specs/2026-10-10-owner-asks-v2-business.md`; **owner approved the business spec, which amends PROJ-13, in ask #148 on 2026-10-11**, on top of asks #66, #145 and #146): **PROJ-13 rewritten** — the `Stop` ask guard is the command hook `workbench ask-guard --workbench N --stop` (v4 classifier `internal/devpack/askguard_classifier.md`, light tier, fixed Go decision table, presence from `owner_presence`): a short question passes as terminal text only while the owner is in the session and once it is recorded (`chat_question`, `chat_question_at`, migration `00107`), otherwise it is sent back (`R-away`); a review, a check or several decisions left as text get `R-full`; the finish reminder stays (`R-finish`, `R-finish-ask`); a database failure now reads as the owner away (at most one send-back, never a loop — the narrowing of "never block because Watchtower is broken" the owner approved, business D1); the `AskUserQuestion` denial reason follows presence. The v3 golden assertions each map to a v4 golden clause or a named Go guard (table under PROJ-13); `TestProj13_OlderPromptsAreUpgradedToTheCurrent` is rewritten to the command entry at the same strictness; new guards `TestProj13_StopGuardDecisionTable`, `TestProj13_ChatPassesOnlyWhenPresentAndRecorded`, `TestProj13_ContinuedTurnNeverBlocks`, `TestProj13_StopGuardNeverTouchesTheStateColumns`, `TestProj13_ACancelledModelCallLeavesNoProcess`, `TestProj13_EscalationIsCompareAndTake`; the failure, locked-DB, no-DB and no-migration guards are extended to `--stop`. **Implementation rulings:** the PROJ-13 implementation notes (light tier as an isolated child, the message's last 32 KiB, SIGHUP too, a deleted workbench and a continued turn outside a terminal row call no model, a read failure blocks only the record, the `AskUserQuestion` present reason also needs the core state hooks, its reads share a 1.4 s budget from the database open, presence reads cut off at its end reading as away — named in the Observable's under-2 s sentence too —, and `escalate-question`'s open, lock wait and `bad_args` for unparsable flags); the classifier text is a documented exception to the DB-backed prompts rule. **PROJ-11 amended** (one paragraph, meaning unchanged) — the chat question columns are written only by the guard, the state hooks' clears and the escalation, never change a state or its time, and a new run or conversation clears them; new guard `TestProj11_ChatQuestionWritesNeverTouchTheState`, `TestProj11_NewRunAndConversationSwitchClearTheCount` extended. **PROJ-04 amended** — the install replaces every marker prompt of N (an edited one too) with the Stop command entry, carrying the owner's keys on that prompt onto it; `TestProj04_AskGuardReplacesOurEditedPromptAndKeepsOwnerHooks` rewritten to the command entry with its check kept — the owner's key on our edited prompt is now asserted on the command entry, number literal included — as are the owner's keys on our command entry written from another binary (updated in place) and the owner's own hooks and keys; new `TestProj04_AskGuardCommandEntryCarriesTheKeysOfOurReplacedPrompt`, new `Stop` twin `TestProj04_MalformedStopWithOurPromptLeavesTheFileByteIdentical`, `TestProj04_RemoveDeletesOnlyOurHook` extended. **PROJ-02 strengthened** — the delete leaves the owner's presence row in no session (`ON DELETE SET NULL`); `TestProj02_DeleteProjectLeavesNoRows` extended. **PROJ-12** wording unchanged: Quick ask answers from the banner and the stack go through the drawer's call; two supporting guards added. Also (not a contract change): `ask_owner` stores the level and refuses re-filing a withdrawn ask without a revision — the 7-day window runs from the withdrawal, not the filing (`owner_asks.withdrawn_at`, `00107`; asks withdrawn before it carry `''` and never match), and the title refusal matches the ask's kind as well (spec Part 8's text names only the title). None of the guards was relaxed.
- 2026-10-10 (board #478, **owner approved 2026-10-09 (#478)** in chat): **PROJ-13 amended** — the ask guard prompt is v3. v2 failed almost every intermediate report and step-by-step help on an ask already filed, which Claude Code prints as "Stop hook error" and which looped the agent. v3 passes by default, states that unfinished work is never case 2, that a named `ask #<number>` (including step-by-step help on it) is never a failure and that a closing summary after `finish_session` is not case 1 (it never affects case 2), gives failure case 1 priority over that pass list, and enumerates exactly two failure cases (a request left as text, a completed session without `finish_session`; "a PR opened or merged" alone no longer counts as complete). The pass rules (`stop_hook_active`, when unsure) are unchanged. The golden is updated to v3 and `TestProj13_AskGuardPromptPassesAContinuedTurnAndAFiledAsk` pins more pass clauses than before; `TestProj13_V1PromptIsUpgradedToV2` is renamed `TestProj13_OlderPromptsAreUpgradedToTheCurrent` and now also covers a v2 install and an edited v2 (fixture `internal/devpack/testdata/askguard_prompt_v2.md`), its assertions unchanged.
- 2026-10-10 (board #411, spec `docs/superpowers/specs/2026-10-10-session-background-agents-design.md`): **PROJ-11 amended 2026-10-10, approved by the owner in ask #139** (what counts, the 120 s grace and the `SubagentStop` hook in ask #138; the staleness probe in asks #138, #140 and #142: the registry decides, the ping is not built) — a session whose main turn ended while background subagents still run shows **Agents working** instead of Stopped. Migration `00106` adds `terminal_sessions.agent_background` and `agent_background_at` (Go writes, the Desktop reads); the Stop hook stores the count of `subagent`/`workflow` entries of its input's `background_tasks`; a subagent's tool result over a counted `waiting` only refreshes the report time; the new async state hook `SubagentStop` only lowers the count; every main turn, a StopFailure, the idle notice, a new run and a conversation switch clear it. No new `agent_state` value: Agents working is a presentation of the stored `waiting`, so the turn order, repeats, failures, `finished_at`, `isAtPrompt` (ruling R52) and PROJ-12's Return are untouched — PROJ-12 gains two guards pinning that an answer into an Agents working session gets its Return and one into its background agent's permission prompt is held. The state hooks split into the core four (gating the Stop's state write and the run mark) and all five (the status's `state_hooks`), so a folder set up earlier keeps recording until Re-run Setup or Repair adds the `SubagentStop` entry; **PROJ-04** names the fifth event, the malformed-file rule covering it. Guards rewritten to the new rule, none relaxed: `TestProj11_PostToolUseIntoWorkingClearsFinished`'s subagent half (a counted `waiting` changes only `agent_background_at`), `testProj11_StateOrder` (nine kinds), `testProj11_OneNoticePerTransition` (agents working posts nothing, the stop after it once); extended: `TestProj11_HookNeverWritesStdoutAndExitsZero`, `testProj11_StateFromAnEarlierRunIsIgnored`, `TestProj04_MalformedStateEventLeavesTheFileByteIdentical` and `TestProj04_StateHooksKeepOwnerHooksAndKeys` (now over `SubagentStop` too). New guards listed under PROJ-11 and PROJ-12. v1 note "Session agent state ordering and subagents" (d) extended.
- 2026-10-10 (mobile companion POC, spec `docs/superpowers/specs/2026-10-07-mobile-poc-design.md`, notes `docs/features/mobile-companion.md`): note only — **no contract, guard test or status changed**. The Desktop's mobile hub is a new owner-surface writer: a phone's ask answer goes through `OwnerAsksViewModel.answer(_:with:)` (the Desktop's own structured entry, so PROJ-12's delivery rules hold unchanged); its board status, priority, comment and reply writes go through Core's `WorkbenchOwnerWrites`, which `WorkbenchBoardViewModel` now shares (PROJ-05's rollup and PROJ-06's owner-claimed history unchanged); its new targets go through `watchtower workbench target add`. The hub's cloud copy is a board-only mirror: it publishes board targets only (`project_id IS NOT NULL`, PROJ-01) and reads the archive verdict from `workbench_target_archive` (PROJ-15, read only); a different-Apple-ID phone reaches that mirror only through the DataZone zone share, read-only.
- 2026-10-08 (mobile POC plan B, Task 17, spec `docs/superpowers/specs/2026-10-07-mobile-poc-design.md` §6.6): **PROJ-12** — deliver moved into SessionLineDelivery, guards unchanged. `OwnerAsksViewModel.deliver`, its held and queued lines and `deliverHeldAnswers` now live in `WatchtowerDesktop/Sources/Services/SessionLineDelivery.swift` (owned by `AppState`, one queue per session, so the phone's session input of Task 18 takes the same path); `SessionAgentStateCenter.onChange`/`onRead` call `SessionLineDelivery.deliverHeld`, and `OwnerAsksViewModel.deliverHeldAnswers` forwards to it. New supporting tests: `WatchtowerDesktop/Tests/SessionLineDeliveryTests.swift`.
- 2026-10-07 (board #415, spec `docs/superpowers/specs/2026-10-07-workbench-archive-now-design.md`): **PROJ-15 amended 2026-10-07, approved by the owner in ask #106** (the spec §3 wording and all four §1 decisions as recommended) — "Archive Closed Targets Now". Migration `00105` adds `projects.archived_through` (a UTC moment, NULL = never pressed, `CHECK` it parses) and recreates `workbench_target_archive` with a second branch: a closed subtree whose newest close time is not after the moment is archived whatever `archive_after_days` says, including Never (decision 1); both `done` and `dismissed` count (decision 4). The Observable's first sentence is replaced and one sentence added after "Reopening restores it"; "hidden, never lost", groups-go-whole, restore-by-reopening and the drift guarantee are unchanged, and "Why locked" is unchanged — Undo is an extra, not the only way back. Writers: the Desktop's `WorkbenchQueries.archiveClosedTargetsNow`/`clearArchivedThrough` (the header's "Archive Closed Targets Now" / "Undo Archive Now") and the Go twins `db.ArchiveWorkbenchClosedNow`/`db.ClearWorkbenchArchivedThrough`; no CLI writer, no MCP tool. Every existing PROJ-15 guard runs unchanged (`TestProj15_PerWorkbenchSettingAndNever` still asserts that 0 archives nothing with no stamp); new guards in `internal/db/proj15_archive_now_test.go`, a stamp-only case in `TestProj15_DriftStillSeesArchivedUnmergedWork`. PROJ-05/06/07/09 untouched: the button writes only `projects`. v1 note "Board archive" extended.
- 2026-10-07 (board #396, with #387/#388/#389; owner directive 2026-10-05 «send it right away», approved as an amendment of PROJ-12): **PROJ-12 amended** — an answer is also submitted into a session whose hooks have not written a state yet this run, when its SessionStart hook marked the run. Root cause: a relaunch or resume (`startup`/`resume`) cleared the row's state, so `SessionAgentStatus.at` was nil until the agent's next turn and the line was only pasted ("press Return to send") into an idle session; a compaction while idle continues the run and changed nothing. Now the SessionStart hook writes the run's mark (`MarkTerminalAgentRun`: no state, a stamp of this run) when the workbench's folder has the session state hooks (`workbenchHasStateHooks`), even with nothing to clear; without them `ClearTerminalAgentState` clears with no stamp (it used to stamp the clear), so a mark always means the state hooks run. The Desktop reads it as `SessionAgentStatus.runMarked`/`hooksReported`; the dot, `isAtPrompt` (hand-offs, ruling R52) and PROJ-11's states and notices are unchanged. The permission-dialog guard (`needsApproval` before the paste and after the pause, failed reads) and the owner-draft guard are unchanged. Also: the Return goes only into the process run the line was pasted into (`TerminalCenter.runs`; a relaunch reuses the process object, #387 — also for held answers and the read before the paste), the owner's submitting Return during the pause skips ours and leaves no bar (#388), a restart drops the last run's paste bar (#389), and the condition that withheld a Return is logged. Guards rewritten to the new rule, none relaxed: `testProj12_WithoutAHookStateThisRunTheLineIsOnlyPasted` → `testProj12_WithoutTheStateHooksTheLineIsOnlyPasted` (same assertions), `CodeHandoffCenterTests::testAnAnswerIntoASessionWithOnlyAnEarlierRunsStateIsOnlyPasted` → `testProj12_WithoutTheStateHooksAnAnswerIsOnlyPasted` (the earlier run's state kept, plus no row, an earlier run's mark and an unknown value; the bar asserted). New guards `testProj12_AFreshOrResumedRunWithTheStateHooksGetsTheReturn`, `testProj12_ACompactWhileIdleKeepsTheReturn`, `TestProj12_ANewRunWithTheStateHooksIsMarked`, `TestProj12_CompactWhileIdleKeepsTheRunsState`. Limit (h) rewritten. No hook setting changed (the SessionStart entry already ran for every source), so no Re-run Setup. PROJ-11's guards are unchanged; its "the SessionStart clear of a new run" is now the mark or the stampless clear.

- 2026-10-04 (board #380, PR #165, owner-approved in ask #41): **PROJ-12 tightened**; heading, wording and guards unchanged. An answer's Return is also withheld while another line into the same session is still in its pause before its own Return (`TerminalCenter.pendingReturns`): when a second line (an answer or a code hand-off) arrives during that pause, both lines are only pasted and neither is submitted, so one line never submits the other. While such shared text sits in the prompt (`sharedPrompts`, cleared with `promptDrafts` by the owner's submitting Return, the process's start or close) the bars say Return sends both lines together.
- 2026-10-04 (board #361, code navigation tails, owner-approved in ask #42): **PROJ-02 strengthened** — the delete also removes the workbench's code questions (they quote the folder's code and no surface listed them once the workbench was gone); `TestProj02_DeleteProjectLeavesNoRows` extended, none relaxed. Migration `00104` removes the ones earlier deletes left behind (ids are never reused, so a missing workbench id is a deleted one).
- 2026-10-04 (board #301, spec `docs/superpowers/specs/2026-10-04-workbench-board-archive-design.md`): **PROJ-15 added** — approved by the owner on 2026-10-04 (ask #33, owner decision C, the spec §3 wording): an archived workbench target is hidden, never lost. Migration `00103` adds `projects.archive_after_days` and the view `workbench_target_archive`; display readers prune archived subtrees (`db.WithoutArchived`), while the drift check, `workbench_info`'s status counts, the session report and the briefing keep the full board. Owner decision A: `workbench_board` by default lists open work and the closed targets above it, counting the rest (`closed_children`/`closed`, `archived_children`/`archived`), with `include_closed`/`include_archived` to list them. **PROJ-07** unchanged in wording and guards; its "the brief and the Desktop show every finding" now explicitly includes findings on archived targets (new guard `TestProj15_DriftStillSeesArchivedUnmergedWork`). PROJ-05, PROJ-06 (archiving writes no status and no history row; a restore is an ordinary status write), PROJ-01 and PROJ-09 unchanged; every existing guard runs unchanged. v1 note "Board archive" added.
- 2026-10-04 (PR #163 review round, controller decisions): **PROJ-12 tightened** to hold as written; heading and the "two answers never share a prompt" wording unchanged, no guard relaxed. A line the app pasted without its Return (an answer left typed, a hand-off left pasted) now counts as a draft in the session's prompt (`TerminalCenter.ownerDrafts` → `promptDrafts`), cleared by the owner's submitting Return or the process's start or close, never by keys into a permission dialog — before this, the next answer was submitted with it. A submitting Return is input ending in a plain CR not after `\` or ESC (`TerminalCenter.isSubmit`): Claude Code's line-break keys (`\` then Return, Option+Return, Ctrl+J, Shift+Return sequences) leave the draft. A Return needs both state reads to have succeeded (`SessionAgentStateCenter.poll` returns `Bool`; `refreshStates` and `submitPrompt`'s `refresh` too), and a failed read before the paste holds the answer until a read succeeds (`SessionAgentStateCenter.onRead`); a hand-off reads no state before its paste, so only its read after the pause gates its Return. The `\` rule skips escape sequences and paste brackets (`TerminalCenter.endsAfterBackslash`). A queued answer later held by a permission prompt is told by its own notice, so it gets the held bar and its minute's wait even when the earlier answer ended typed. A held answer is never sent on a timer; after `stillHeldAfter` (60 s) its bar reads "Still waiting for the permission prompt — Dismiss to send the answer through the session's brief instead". A line held only behind another answer to the same session is `queued`, with the note "Answer saved — sending after the previous answer". A key into a permission dialog no longer clears a typed answer's "press Return" bar. Limit (h) rewritten. New guards listed under PROJ-12; `testAPermissionPromptDuringThePauseLeavesTheLineTyped` strengthened (it now asserts the bar stays through a dialog key and a second answer is only pasted).
- 2026-10-04 (board #379, owner-approved): **PROJ-12 amended** — the owner asked for the answer to an ask to go to the agent by itself after answering, instead of having to press Enter. The answer's line (still stored first, still one line) is now pasted and submitted: `TerminalCenter.submitPrompt` (`keepingLineBreaks: false`) writes the bracketed paste, then one Return on its own after `answerSubmitDelay` (500 ms). The "Why locked" risk — a Return confirming a permission dialog's default — is met by the session agent state (PROJ-11): while the ask's session is `needsApproval` nothing is typed and the line is held in memory until a read of the states shows the prompt answered (a stopped or restarted session gets nothing; a quit leaves the ask `answered` for the brief); the state is re-read before the paste and after the pause, and a prompt that appears during the pause stops the Return. Without bracketed paste the line is still copied, never typed. The pane hint "press Return to send" (board #364) remains only for that pause race and the copied case; a held answer shows "Answer saved — it goes to Claude once the permission prompt is resolved", a submitted one "Answer sent to Claude". Guards renamed in place: `testProj12_TheAnswerIsStoredBeforeTheLineIsTypedAndNeverSubmitted` → `testProj12_TheAnswerIsStoredBeforeTheLineIsTypedThenSubmitted` (stored-before-typed and the one-line, no-control-byte paste kept, Return now asserted as a write of its own), `TerminalCenterTests::testARunningSessionGetsOneBracketedPasteWithNoEnter` leaves the PROJ-12 list (it now pins only `sendPrompt`, the paste step of `submitPrompt`, which has no other caller) for `testAnAnswerLineIsPastedAsOneLineThenSubmittedWithItsOwnReturn`; new `testProj12_ASessionAtAPermissionPromptGetsTheLineOnlyAfterTheAnswer`. Review round (same day, controller decisions): no Return over the owner's half-typed text (`TerminalCenter.ownerDrafts`, fed by `onOwnerInput` now carrying the bytes; the "half-typed prompt" risk is back in "Why locked"; this also covers a hand-off's Return), a Return only into a session whose hooks wrote a state this run, one delivery per session at a time, a 500 ms pause for answers (`answerSubmitDelay`; hand-offs keep 150 ms), and the held bar's Dismiss cancels the delivery (the brief lists the answer); new guards `testProj12_OverTheOwnersHalfTypedTextTheLineIsOnlyPasted`, `testProj12_WithoutAHookStateThisRunTheLineIsOnlyPasted`; limit (h) rewritten.
- 2026-10-04 (polish wave, owner-approved default): PROJ-11's heading gains "(v1 limits below)" — "never show a stale state" holds outside the time-ordered leftovers listed under "Session agent state ordering and subagents" in "v1 limits and notes". Wording only; no contract semantics or guard tests changed.
- 2026-10-04 (board #368, owner-approved target): **PROJ-11 amended** (strengthened) — a turn's Stop and its main-thread tool results are ordered by the turn, not by hook-process start time, closing v1 note (a) of "Session agent state ordering and subagents". Migration `00102` adds `terminal_sessions.agent_turn_end` (the transcript's size at the run's last Stop hook) and `agent_tool_run` (the stored state came from a main-thread `PostToolUse`), both Go-only. The Stop hook records the turn end before its drift check and with its `waiting`; a main-thread `PostToolUse` whose `tool_use_id` the transcript places before it writes nothing (`cmd/workbench_turn_order.go`, `toolCallTurn`); the Stop's `waiting` replaces a tool result's `working` stamped after it. Owner decision ask #20 unchanged: a subagent's tool result after a granted permission still records `working`, time-ordered. New guards `TestProj11_EndedTurnsToolResultNeverOverwritesTheStop` and `TestProj11_StopReplacesItsTurnsLateToolResult`; every existing guard runs unchanged (`TestProj11_OlderEventNeverOverwritesANewerState` holds for every write but the Stop's over a tool result's `working`). The note's narrower leftovers (unplaceable calls, StopFailure, `finished_at` in the Stop's first milliseconds) stay listed. PROJ-11's "never show a stale state" now holds outside those listed leftovers.
- 2026-10-03 (workbench session report, spec `docs/superpowers/specs/2026-10-03-workbench-session-report-design.md`). **Approved by the owner (the states brainstorm, asks #2 and #4):** migration `00101` adds `terminal_sessions.finished_at`/`finish_summary`/`agent_failed_at`/`agent_error`, `terminal_session_targets` and `workbench_pr_states`. **PROJ-11 amended** — the stored `waiting` now shows Stopped (grey), "waiting for you" comes only from an open ask or a permission dialog, a StopFailure records an error (red), `finish_session` marks Finished (blue; orange with open asks), any `working` write clears both; the state order is pinned. The existing guards that asserted `waiting` → "waiting for you" (orange) were rewritten to Stopped (grey) — the intended change, not a relaxation; the "a dead run's state never shows" assertions are unchanged (`testProj11_StateFromAnEarlierRunIsIgnored` gained an earlier run's error). New guards `testProj11_StateOrder`, `testProj11_TurnEndWithoutAskIsStoppedNotWaiting`, `TestProj11_WorkingClearsFinishedAndError` and `TestProj11_StopFailureRecordsErrorOtherWritesClearIt` (db and hook halves). **PROJ-13 amended** — the ask guard prompt is v2 with the `finish_session` reminder; its pass rules are unchanged; new guard `TestProj13_V1PromptIsUpgradedToV2`. **PROJ-14 added** — a session report shows only that session's work, and only the session itself says it finished. **PROJ-02 strengthened** — the delete also removes the session link rows and the PR cache (`TestProj02_DeleteProjectLeavesNoRows` extended). **Implementation rulings (spec Revision 3):** (1) a plain `waiting` over a failed one is a no-op, so the error clears only on `working`, `approval` or the SessionStart clear (spec Part 4 said "every other write clears"); (2) the spec's "an owner-edited prompt is kept and reported `drifted`" would have contradicted PROJ-04, which sets our edited prompt back — every marker prompt, v1 or edited, becomes v2 and PROJ-04 is unchanged (the planned guard name `TestProj13_V1PromptIsUpgradedEditedIsKept` became `TestProj13_V1PromptIsUpgradedToV2`). The owner-asks v1 note (b) now reads Stopped. PROJ-01, 03–10 and 12 unchanged; DEV-06 lists `finish_session` (`dev-surface.md`).
- 2026-10-03 (workbench owner asks, spec `docs/superpowers/specs/2026-10-03-workbench-owner-asks-design.md`). **Approved by the owner (§9, 2026-10-03):** attached documents, document comments and the Desktop Documents pane are replaced by **owner asks** (`owner_asks`, migration `00100`, which also drops `project_documents` and the document columns of `project_comments`). **PROJ-03 amended** — the document view and its comment re-anchoring are gone (the guard `testProj03DesktopNeverWritesTheDocument` went with `WorkbenchDocumentViewModelTests.swift`); the contract is the Files pane rule plus "no workbench tool writes the folder" (`ask_owner` only reads `doc_path`), new guard `TestProj03_AskOwnerNeverWritesTheFolder`; the Files pane guards are unchanged. **PROJ-08 amended** — "attached documents" becomes every `.md`/`.markdown`/`.txt` file of the folder git does not ignore (or the walk keeps outside git), ≤ 2000 per workbench; visibility, privacy, symlink, caps and PROJ-02 deletion unchanged. (Beyond §9, see the rulings below: explicit triggers render every file gated by content hash (only the daemon is mtime-gated), a file that left the listing loses its entry, the installed skill directories are skipped, and a privacy-protected folder is indexed only by an explicit trigger (`resync`, `create`, `kb reindex`, `ask_owner`'s one file.) Guards renamed in place, assertions kept: `TestProj08_ProjectDocsOnlyInTheirOwnProjectSession` → `TestProj08_FolderFilesOnlyInTheirOwnWorkbenchSession`, `TestProj08_KnowledgeToolsShowProjectDocsOnlyToTheirProject` → `TestProj08_KnowledgeToolsShowFolderFilesOnlyToTheirWorkbench`, `TestProj08_OwnerAttachPathsIndexTheDocumentsAtOnce` → `TestProj08_ResyncAndCreateIndexTheFolderAtOnce` (its "a dry run indexes nothing" step went with `import-docs` and became "a daemon pass never reads a protected folder"). **PROJ-12 added** (the spec's "PROJ-11", renumbered — PROJ-11 is the session state hooks): an ask reaches its session as typed text, never submitted. **PROJ-13 added** (the spec's "PROJ-12"): the ask guard never traps a turn. **PROJ-02** — asks join the cascaded rows and both ask guard hooks the removal (its guards extended, none relaxed); `TestProj02_DeletedProjectDocumentAndCommentIDsAreNeverReused` lost its document half with the table and is now `TestProj02_DeletedProjectAndCommentIDsAreNeverReused`. **Implementation rulings, pending owner confirmation:** (1) the PROJ-13 pass clause "tool_calls contains a call whose name ends with ask_owner" became "last_assistant_message says it filed an ask, e.g. names ask #<number>", since Claude Code's Stop input has no `tool_calls`; (2) the PROJ-08 extras in parentheses above; (3) **PROJ-04 reworded** (widened, no guard relaxed) — `Stop` now holds two entries of ours (the drift command and the ask guard prompt, recognised by its marker line) and `PreToolUse` is a newly owned event (matcher `AskUserQuestion`; malformed counts as a malformed file); new guards `TestProj04_AskGuardReplacesOurEditedPromptAndKeepsOwnerHooks`, `TestProj04_MalformedPreToolUseLeavesTheFileByteIdentical`; (4) `get_ask`'s unaudited `delivered` write, the AGENT-06 scope exception and DEV-06's ask session binding (`dev-surface.md`, `agent-actions.md`). The v1 note "Re-anchor hides an owner root" is retired with re-anchoring; owner-asks limits are added. PROJ-01, 05–07, 09–11 unchanged.
- 2026-10-03 (code navigation phase C, Task 11, ruling R47): **PROJ-03 amendment (owner-approved 2026-10-03)** — the Files pane's editor may also write text the owner explicitly applies from a code-question suggestion (Apply), through the same base-revision and conflict path as the owner's typed edits (spec §9.2). Apply is refused while the buffer has a `CodeFileBuffer.Problem` or when the selected text changed since the question (`CodeQuestionCenterTests.testApplyRefusedWhileTheBufferIsInConflict`, `testApplyRefusedWhenTheSelectedTextChanged`; the editor bridge harness's `applyEdit` checks). No guard test changed.
- 2026-10-03 (board #248): **PROJ-07 amended** and **PROJ-10 approved**, both by the owner on 2026-10-03. `workbench check` now runs the git `internal/gitbin` locates (`ExecRunner` resolves `"git"` through `gitbin.Locate`; `insideRepository` is `gitbin.InsideRepository`) — never a PATH lookup on darwin, never the `/usr/bin/git` shim, closing the check's install-dialog hole; with no git found it runs no git and no gh (gh would run the shim itself), reports `git:false` and notes "git is not available (no Command Line Tools); branch checks skipped" (new guard `TestProj07_GitUnavailableIsANote`, offline and with network). The process runner of `internal/workbenchcheck` and `internal/workbenchgit` is consolidated into `gitbin.Exec`, so the check now also drops the inherited repository variables (`GIT_DIR`, `GIT_WORK_TREE`, …) and sets `GIT_EDITOR=true`, and `workbench git` now also sets `GH_PROMPT_DISABLED=1` (it runs no gh; harmless). This supersedes the 2026-10-02 (#233) entry's "PROJ-07 is unchanged: `workbench check` still runs `git` through PATH". PROJ-10 is now Enforced, locked 2026-10-03, wording unchanged. Every existing `TestProj07_*` and `TestProj10_*` guard runs unchanged.
- 2026-10-03 (board #340): Stop state write gated on the state hooks — the Stop hook records `waiting` only when the workbench's folder has the session state hooks (`devpack.HasStateHooks`), so a folder not yet repaired no longer shows "waiting for you" after its first turn. The PROJ-07 note's state write is narrowed to those folders (it writes in fewer cases, never more); PROJ-07's stdout/exit contract, PROJ-11 and every guard are unchanged.
- 2026-10-03 (board #367, owner approved): a main-thread `PostToolUse` records `working` from any state, not only from `approval` (a subagent's one, `agent_id` set, keeps the `approval`-only rule, so a subagent's tool result alone never ends the main turn's `waiting`; a subagent's permission prompt still can — see the v1 notes) — a turn started without a prompt (a teammate or background-task message, a wakeup) fires no `UserPromptSubmit`, so the stop's `waiting` stayed on screen while the agent worked. The older-event guard is unchanged: events are ordered by hook-process start time (`hookNow` at process start, in both the async `PostToolUse` hook and the sync `Stop` hook), so a `PostToolUse` whose process started before the `Stop` hook's writes nothing, but an async `PostToolUse` whose process starts after the `Stop` hook's can still overwrite `waiting` with `working` until the next stop (v1 note added); the owner-asks v1 note (b) is narrowed to "until the nudged turn's first tool result". PROJ-11's observable and every guard are unchanged.
- 2026-10-03 (board #312): **PROJ-11** added and **PROJ-04** reworded, both approved by the owner on 2026-10-03 — Claude Code sessions in the Desktop's workbench terminal show working / waiting for you / needs approval from new async `workbench session-state` hook entries (`UserPromptSubmit`, `Notification`, `PostToolUse`, `StopFailure`; migration `00098`) and the extended Stop hook, with a macOS notice while the app is inactive. PROJ-04 now says one entry of ours per event we own, with a malformed state event counting as a malformed file (widened, no guard relaxed; two new guards). **PROJ-02** strengthened — remove/delete also take the state entries away (its hook guards extended). **PROJ-07** gains a note on the Stop hook's state write; its stdout/exit contract and guards are unchanged.
- 2026-10-02 (board #234, code viewer): **PROJ-03 amended** with the owner's approval — the Files pane may write the owner's own edits to any file of the folder, attached documents included, but never over a version it has not seen (a changed, deleted or unreadable disk version blocks the save until the owner picks Reload from disk or Keep mine; an edit typed on a stale disk revision is a conflict). New guards `testProj03FilesEditorNeverWritesOverANewerDiskVersion`, `testProj03AnEditTypedBeforeAReloadIsAConflictNotASave`, `testProj03ADeletionUnderEditsIsNeverUndoneByTheAutosave` and `testProj03AnUnreadableDiskVersionIsNeverWrittenOver`; the existing `testProj03DesktopNeverWritesTheDocument` (the document view writes nothing) is unchanged. PROJ-01/02/04..09 unchanged.
- 2026-10-02 (board target #233): **PROJ-10** proposed — pending owner approval — the Workbench header's git branch button and popover switch and create local branches through `watchtower workbench git status|branches|switch|create` (`internal/workbenchgit`, git located by `internal/gitbin`, never the `/usr/bin/git` shim); a switch never loses work (nonce-named stash found by its message and applied back by sha, never popped or dropped; no force/discard/reset/clean), never runs without the owner's confirmation of uncommitted changes or a live Claude Code session in the work tree, and no git runs without the developer tools or outside a repository. Guards listed under PROJ-10. PROJ-07 is unchanged: `workbench check` still runs `git` through PATH (moving it onto `gitbin` is a separate, owner-gated target). PROJ-01..09 unchanged.
- 2026-10-02 (board target #186): **PROJ-09** added — a workbench target can be re-parented within its workbench (`update_target`'s `parent_id`, the Desktop board's drag onto a row and **Move to…**), never into a cycle or across boards; `db.UpdateTarget` (`targets update --parent`) and Swift `TargetQueries.updateParent` refuse a cycle too. PROJ-05's rollup already covered a `parent_id` change; its wording and guards are unchanged. The `watchtower-workbench` skill now has the agent nest a new target under a topical group (creating the group if needed). PROJ-01..08 unchanged.
- 2026-10-02 (board target #207): the Desktop board shows each target's `#id` on list rows, kanban cards and the detail card (copy from the card menu or the detail chip) and gains a search field (`WorkbenchBoardSearch`: `#N` = that id only, a bare number = the id or a title/intent containing it, other text = title/intent; matches keep their ancestors and subtrees, include closed targets and ignore collapse). Read-only UI over existing rows; no contract semantics or guard tests changed.
- 2026-10-02 (Workbench rename, spec `docs/superpowers/specs/2026-10-02-workbench-rename-design.md`, owner decisions O1–O8): the feature is renamed from Projects to **Workbench** and this file moves from `docs/inventory/projects.md` to `docs/inventory/workbench.md`. PROJ-01..08 are reworded to the new names with the **same ids and the same meaning** (rewording approved by the owner, O2); every guard keeps its test function name (`TestProjNN_…`/`testProjNN_…`, A4) and only its file path changed (`project*`/`Project*` test files → `workbench*`/`Workbench*`; the migration tests keep theirs). Storage and wire keep `project` (tables, columns, DB values, `project_doc`, `project_files/`, `projects.*` UserDefaults keys, CLI `--json` keys). **PROJ-02 strengthened:** removal and delete also take away a never-resynced folder's legacy hooks, skill, `watchtower-project` registration and exclude lines — new guard `TestProj02_RemoveLegacyFolderLeavesNothingInstalled`. **PROJ-04 strengthened:** a resync deletes the legacy `watchtower-project` skill only through the DEV-04 marker/digest rule and replaces only our own legacy hook entries; an edited legacy skill is kept byte-identical with its exclude line — new guard `TestProj04_ResyncKeepsAnEditedLegacySkill`. Guard assertions whose expected literal said "project" (for example "workbench N no longer exists") were updated to the new wording with the same strictness. The entries below are historical and keep the names of their date (A11).

- 2026-10-01 (board item #181): project documents render tables as one paragraph per cell and a rule as a blank line (they were `a | b` rows and `———`); `CommentAnchor.locate` gains a last tier that reads those legacy separators (` | `, `———`, and for a `table` artifact its CSV commas) in a stored quote and its context as the new line breaks, and accepts a match only where real stored context still surrounds it, so comments made on the old rendering keep their passage instead of turning `outdated`. PROJ-03 unchanged — the same passage is found, look-alike text elsewhere is not (`testTheLegacyTierNeedsTheOriginalContext`); no guard test changed.
- 2026-10-01 (board target #192, release audit): **PROJ-07 strengthened** — the session brief says when its drift check was cut short or its branch checks could not run (no default branch resolves), so a partial check never reads as a clean board ("a failed or partial check is shown as such" now holds for the brief too); `project check` adds a note when the default branch named by `origin/HEAD` no longer resolves. The brief also frames the recent-in-sources titles as other people's words — data, not instructions. New guards `TestProj07_BriefSaysWhenTheDriftCheckWasPartial`, `TestProj07_UnresolvableDefaultBranchIsANote`. Also: the agent's `attach_document` matches an attached `rel_path` ignoring case (as the import and the owner attach do) and reports the stored spelling.
- 2026-10-01 (board target #192, release audit): **PROJ-04 strengthened** — a remove that leaves a symlinked `settings.local.json` empty writes `{}` to the link's target instead of deleting the link (which left our hooks in the dotfiles target); new guard `TestProj04_RemoveLeavingNothingThroughASymlinkEmptiesTheTarget`.
- 2026-10-01 (board target #192, release audit): **PROJ-07 strengthened** — squash detection compares zero-context patch ids (`git diff -U0`, `git log -p -U0`), so a squash is recognised even when main changed a line next to the branch's hunks (the documented limit stays: a diff changed in conflict resolution); `TestProj07_GitRules` gains that case for an open and a done target.
- 2026-10-01 (board target #192, release audit): **PROJ-08 strengthened** — `project create`, `import-docs` and `attach-doc` now index the project's documents themselves (best-effort, when `knowledge.enabled` is on), so a project in a folder the daemon never reads (~/Documents, ~/Desktop, …) has its owner-attached and imported documents searchable at once; `create --json` and `attach-doc --json` carry the outcome as `index_ok`/`index_error`/`index_skipped` (resync's names); new guards `TestProj08_ResyncAndCreateIndexTheFolderAtOnce`, `TestProj08_IndexFailureIsAWarningNotAnError`.
- 2026-10-01 (board item #153): the per-project board-language override (#122) is retired — the board always follows the session language. `watchtower project update`, `update_project`'s `board_language` (an unknown field again; `description` is required again), the Desktop menu and the `terminal title` override are removed; `tools.BoardLanguageLine` is a constant. The `projects.board_language` column (00087) stays, unread. No contract semantics or guard tests changed.
- 2026-10-01 (board item #105): specs, plans and designs are review documents in the project's Documents pane (not chat artifacts). The `watchtower-project` skill requires attaching every one the agent writes and setting its review target `in_review` (the feature target for a spec on a feature without sub-targets, else a `Review: <title>` sub-target — always for a plan) until the owner approves. The Desktop marks an agent document whose target is `in_review` **In review** (`ProjectDocumentListItem.awaitingReview`) and the existing "ready for review" notification also fires when such a target enters review, titled "awaits your review" and keyed by the revision so attaching and marking never notify twice; an owner's own move to `in_review` (the latest `target_status_history` row is theirs) is not announced back, and a snapshot persisted before this change reads as "review unknown" so an upgrade never re-announces a running review. Known limit: the marker keys on the target's status, so an agent document on a leaf target put `in_review` for a code review is marked too — the skill routes plan and sub-targeted reviews through a dedicated review sub-target to keep that rare. No schema change; no contract semantics or guard tests changed.
- 2026-10-01 (board target #89): **PROJ-08** added — attached project documents are indexed into kb (`project_doc`) and searchable only from their own project's session. `project resync` re-indexes the project right after its import (`index_ok`/`index_error`/`indexed`/`index_skipped`, skipped when `knowledge.enabled` is off) and the Desktop's Re-run Setup summary says so; `attach_document` re-indexes too. **PROJ-02 amended (strengthened):** `db.DeleteProject` also deletes the project's index entries in its transaction, and `TestProj02_DeleteProjectLeavesNoRows` asserts it (plus that another project's entries stay).

- 2026-10-01 (board item #81): the Desktop Documents pane groups its list by kind (Specs, Plans, Docs, Imported — `ProjectDocumentGrouping`, pure), filters it by a title/path search, marks open comments and "changed since last viewed", and offers a Contents menu built from the open document's headings. Read-only UI over existing rows; no contract semantics or guard tests changed.
- 2026-10-01 (board target #91): `watchtower project resync <id>` and the Desktop's **Re-run Setup** re-run the document import and the folder install additively — PROJ-04's never-overwrite rule and the PROJ-03 "Desktop never writes a document" rule hold unchanged (the CLI writes import rows only; the files are never written); nothing is deleted, so PROJ-02 is unaffected. Pinned by `TestProjectResync_IsAdditive` (every project row byte-identical apart from the new document). No contract semantics or guard tests changed.

- 2026-10-01 (board targets #77/#114/#87/#115, spec `docs/superpowers/specs/2026-09-30-project-workspace-sessions-design.md`): projects hold several named terminal sessions (`terminal_sessions`, migration 00084), shown single-pane, split or expanded (per-project layout in UserDefaults), with "Work on it" per board target and standalone terminals (`project_id IS NULL`, no project MCP/hook, nothing in project tables). **PROJ-02**'s delete also removes the project's session rows (`ON DELETE CASCADE`, pinned by `TestProj02_DeleteProjectLeavesNoRows`) after the Desktop closes their processes; Claude Code's own transcripts are left alone. A standalone terminal is no project row and reaches no project reader (PROJ-01). No contract semantics or guard tests changed.

- 2026-10-01 (board target #160): an embedded project terminal follows `/clear` — the Desktop passes the row id to `claude` as `WATCHTOWER_TERMINAL_SESSION_ID`, and the existing `SessionStart` hook (`project brief`) stores the payload's `session_id` on that project's `claude` row for `source` `clear`/`compact`/`resume`/`fork` (`db.SwitchTerminalAgentSessionID`; tests `cmd/project_brief_session_test.go`, `testOpenResumesTheSessionIDTheHookStored`). The installed hook command is unchanged, so **PROJ-04** needs no reinstall; the brief's output and its always-exit-0 rule are unchanged. Standalone terminals (no hook) keep relaunching their launch id — recorded as a v1 limit in `docs/features/projects.md`. No PROJ contract semantics or guard tests changed; DEV-05's "the brief only reads" sentence is amended (see `dev-surface.md`; approved by the owner 2026-10-01).

- 2026-10-01 (board target #90): project sources now matter — `search_knowledge` in a project session ranks the project's Slack channel / Jira project / Confluence space documents first (`project_scope` boost|only|off), and `project brief` adds a budgeted "Recent in project sources" section after the comments that never cuts the open targets (the brief's in-progress-first ordering is unchanged). `person`/`link` sources stay informational. No contract semantics or guard tests changed.

- 2026-10-01 (board item #84): document comments are drafted at the selection (a floating Comment button or the context menu) and kept as in-memory drafts until **Send N comments to Claude**, which writes them as ordinary owner `project_comments` rows in one transaction before typing the unchanged one-line prompt (never submitted, control scalars removed). No draft state reaches the DB, so the agent's channels (`list_comments`, the brief, the board counters) are unchanged; PROJ-03 unchanged. No contract semantics or guard tests changed.

- 2026-10-01 (board target #131, Desktop half): the Board pane shows the PROJ-07 drift (`ProjectDriftBanner`, `ProjectsViewModel.refreshDrift` over `project check --json --no-network`), and `ProjectInstallStatus` decodes `stop_hook` so a project without the Stop hook is offered Repair. PROJ-07's Status and guards updated; no contract semantics changed.
- 2026-10-01 (board target #122): board language — `projects.board_language` (migration `00087`; empty = follow the session language, else a language name or tag validated by `db.NormalizeBoardLanguage`: letters of any script, spaces and hyphens with at least one letter, at most 3 words / 40 runes), set by `watchtower project update <id> --board-language`, the Desktop project page (through that command) and the project-session `update_project` (`board_language`; `description` becomes optional, one of the two is required). The brief and `project_info` carry one `Board language:` line (`tools.BoardLanguageLine`) and the `watchtower-project` skill's Board language section tells every session to write targets, intents and comments in it (code identifiers, paths and plan references unchanged). `terminal title` appends the override to its prompt at run time; imported document titles are the files' own and are not translated. No contract semantics or guard tests changed.

- 2026-10-01 (board item #80): the Desktop Documents pane's **Add Document…** attaches a `.md`/`.txt` file inside the folder as `origin='owner'` through the new `watchtower project attach-doc <id> <path> [--kind --title --target --json]` (the same folder/symlink/extension checks as `attach_document`, shared via `tools.ResolveProjectDocumentPath`; an already attached path — compared ignoring case — is left untouched). The Desktop process itself still writes only `project_comments` rows: the document row is the CLI's write, and no one writes the file (PROJ-03 unchanged); the badge, revised dot and "ready for review" notification now count `origin='agent'` documents only. No contract semantics or guard tests changed.

- 2026-10-01 (board target #117): project targets carry image attachments — `project_target_images` (migration `00088`), files copied by `create_targets` (`images`) / `update_target` (`add_images`, `remove_image_ids`) into `<workspace>/project_files/<project_id>/<sha256>.<ext>` (0700/0600, PNG/JPEG/GIF/WebP sniffed by content, ≤ 5 MB, ≤ 20 per target, one copy per content per project), listed by `get_target` and shown read-only in the Desktop board's detail pane. **PROJ-02** strengthened: a project delete also removes the stored copies, a target delete the ones nothing else names (new guards in `cmd/project_images_test.go`; `TestProj02_DeleteProjectLeavesNoRows` also counts image rows). **PROJ-03**'s "no project tool writes a file" narrowed to "in the project folder" — the image copies land in Watchtower's workspace, the document guarantee is unchanged; the wording was confirmed by the owner 2026-10-01. PROJ-01: the table has no non-board reader.

- 2026-10-01 (board target #131): **PROJ-07** added — project targets carry `branch`/`pr` (migration `00089`), `watchtower project check` finds board drift, a `Stop` hook installed by `integrate claude-code --project N` hands certain git drift back to the agent once per stop, and the brief shows it. **PROJ-02** and **PROJ-04** widened, not weakened: the install owns one `Stop` entry next to the `SessionStart` one under the same rules, and delete/remove take both away (new guards listed above). A project installed before this change gets the `Stop` hook when `integrate claude-code --project N` runs again. Known limits: the check never fetches, so `origin/<default>` is only as fresh as the last `git fetch` (a merge made on GitHub shows once fetched — hence `done_but_unmerged` is advisory); a squash older than 200 commits after the fork, or one whose diff changed in conflict resolution, is not recognised (and since 2026-10-01 squash patch ids are zero-context, so a branch whose whole diff is a small change main also made by itself in the same file reads as squashed); a local branch created at an already-merged tip by `git checkout -b x origin/x` has no commit in its reflog and is not called merged; a commit-less branch that exists only on origin, pushed from a `--no-ff`-merged feature's tip, reads as merged; `git cherry` is skipped once the default branch gained more than 200 commits since the fork.

- 2026-09-30 (board target #119): **PROJ-06** added — project targets gain `in_review` and a trigger-written status history with time and actor (migration `00086`). **PROJ-05** amended with owner approval (the same request): an `in_review` child counts as started, like `in_progress`; the rollup's other rules are unchanged, and its writes are recorded as `system`. The migration rebuilds `targets` and recreates 00085's triggers.

- 2026-09-30 (board items #104, #79): board targets carry a priority (`create_targets`/`update_target`; siblings sort by priority, then status, in `project_board`, `project board` and the brief). `project create` and the new `project import-docs <id>` mechanically attach the folder's README and `docs/**/{specs,plans}` files as `origin='import'` documents (`internal/projectdocs`, migration 00083) — read-only over the folder, so PROJ-03 is unchanged (no project code writes a document file). No contract semantics or guard tests changed.
- 2026-09-30 (follow-up to #34): the Desktop badge, revised dot and "ready for review" notification skip `origin='import'` documents; the brief lists subtrees holding in-progress, then blocked targets first (priority order within a rank); an unreadable path below `docs/` is skipped and reported instead of failing the import, and the Desktop's project page shows a failed import, unreadable paths and files past the cap. No contract semantics or guard tests changed.

- 2026-09-30 (fix wave 4 of PR #30): the Desktop re-anchor keeps a lost root `open` while its thread has an unanswered owner reply, so an owner reply that reopened an `outdated` root is not hidden again on the next load (`testLostThreadWithAnUnansweredOwnerReplyStaysOpen`). PROJ-03's Observable sentence amended to name the exception (owner-approved 2026-09-30); guard test unchanged.
- 2026-09-30 (fix wave 3 of PR #30): an owner reply under a resolved or outdated root reopens it (Go `AddProjectCommentTx`, Swift `ProjectQueries.reply`; tests `TestAddProjectComment_OwnerReplyReopensAClosedThread`, `testOwnerReplyReopensAResolvedOrOutdatedThread`), so wave 2's open-thread new-for-agent rule no longer drops such a reply. Recorded under "v1 limits and notes"; no guard test changed.
- 2026-09-30 (fix wave 2 of PR #30): "v1 limits and notes" section added — TCC attribution accepted for the POC (owner decision), a project session's full read tool set with DEV-06 as a Watchtower-tools guardrail only, project audit rows kept after a delete and never on the action strip, and a re-anchored `outdated` owner root leaving the agent's new-for-agent channels. No contract semantics or guard tests changed.
- 2026-09-29 (Phase 5 of the Projects POC, spec `docs/superpowers/specs/2026-09-29-project-board-poc-design.md`): **PROJ-01** gains its Desktop guards — `testProj01_FetchAllNeverReturnsAProjectTarget`, `testProj01_FetchAllTagFilterNeverReturnsAProjectTarget`, `testProj01_FetchCountsIgnoreProjectTargets`, `testProj01_DueTodayIgnoresProjectTargets`, `testProj01_DistinctTagsNeverListAProjectTargetsTag`, `testProj01_MentionPickerNeverOffersAProjectTarget` (`Tests/Core/ProjectTargetExclusionTests.swift`) and `testProj01_TargetsBadgeIgnoresProjectTargets` (`Tests/SidebarCountsViewModelTests.swift`); the Observable now lists the Swift readers (`TargetQueries.fetchAll/fetchCounts/fetchDistinctTags`, `ChatEntitySearch.targets`). **PROJ-02** is strengthened on the Desktop side: "Wipe LLM data" (`DatabaseManager.wipeLLMData`) no longer deletes project targets, which are `source_type='chat'` (guard `testWipeLLMDataPreservesProjectTargets`) — only a project delete removes a board; the Desktop delete (`ProjectsViewModel.deleteProject`) closes the project's terminal before running `watchtower project delete`, keeps the project listed on a CLI failure, and closes the terminal of a project deleted from outside (`ProjectsViewModelDeleteTests`). The daily briefing reads project boards through `gatherProjects` into its own PROJECTS block (`briefing.daily` v8) — a board reader by design, not a PROJ-01 leak: project targets still never enter the briefing's YOUR TARGETS input (`GetTargetsForBriefing`) nor `target_id`. This also completes the folder-removal half of **PROJ-02** (Task 12) and **PROJ-04** (Tasks 11–12); both now hold the `Enforced` status recorded above in full — the creation entry below's "pending"/"Planned" phrasing described only that day's state.
- 2026-09-29: file created with PROJ-01..04 by the Projects POC (spec `docs/superpowers/specs/2026-09-29-project-board-poc-design.md` §7). PROJ-01 Enforced on the Go side (Task 3's reader exclusions + the registry's session-scoped `list_targets`/`get_target`, Task 7); PROJ-02 Enforced for the database (Task 4) with the folder half pending Task 12; PROJ-03 Planned (Task 16); PROJ-04 Planned (Tasks 11–12). The write path into these tables from Claude Code is contract DEV-06 in `dev-surface.md`.
- 2026-12-19 (agent browser on WebKit, #3215, spec `docs/superpowers/specs/2026-12-18-webkit-agent-browser-design.md`): description only for PROJ-02 and PROJ-04, **no guard relaxed or renamed**. The browser no longer registers an MCP server: `watchtower browser enable` writes only the switch, and the install writes the `watchtower-browser` skill and the allow line `Bash('<bin>' browser:*)` with the rest of the workbench install. PROJ-02's folder removal takes that folder's own skill and line (`removeWorkbenchSettings` calls `RemoveBrowserPermission` for the folder, with no check of other folders; the shared-place wait belonged to the old MCP entry), and takes the old `watchtower-browser` MCP entry too when it is ours (`UnregisterBrowserMCP`), even if another folder shares the place. A manual **Re-run Setup** (`workbench resync`), once per workbench and covering all its folders, is what gives a folder that had the old browser the skill and the allow line, and removes its old entry. PROJ-04's judge names `watchtower-browser` among the exact workbench skill names (`workbenchSkillByName`), so the worktree rule treats an un-edited copy as the install's own and an edited copy stays.
- 2026-12-25 (a blocked task names its step, #1397; spec `docs/superpowers/specs/2026-12-25-watchman-fewer-handoffs-design.md` part 3, **owner approved in ask #1408**): **PROJ-19 amended**: an agent's move to `blocked`, by status or column, needs the `blocked` field, and the field is accepted with another status where `blocked` is turned off. New guard `TestProj19_BlockedNeedsAStep`; the existing guards keep their assertions, and a case that sets `blocked` gets the field. No guard relaxed.
- 2026-12-25 (final review, #1397): PROJ-19 says when `blocked: null` counts and that a circle through sub-targets is refused. No guard changed.
