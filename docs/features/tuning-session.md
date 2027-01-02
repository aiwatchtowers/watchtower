# Tuning session

**Tune** on a workbench's Analytics pane starts, or brings back, a workbench session titled "Tuning". It is the owner's default agent in the workbench's main folder, seeded with a brief. It reads what the owner's AI setup costs and where it fails (the agent report, the LLM usage, Watchtower's prompts, skills, instruction files, allow rules) and proposes edits that the owner accepts.

Spec: `docs/superpowers/specs/2026-11-28-tuning-as-workbench-session-design.md`. Contracts: COACH-01 (`docs/inventory/coach.md`), DEV-06 (`docs/inventory/dev-surface.md`), READ-01 (`docs/inventory/agent-actions.md`). For the user: [tuning session](../guide/features/tuning-session.md). The proposals, where they are written and how they are measured: [agent-coach.md](agent-coach.md). The Inbox's Tune chat is another feature: [tuning-chat.md](tuning-chat.md).

**The tuning tools never write a destination.** `propose_tuning_edit` files a coach proposal, shown in the pane's **Proposed edits** with **Decline**, **Edit…** and **Accept**. Accept and **Roll Back** are the coach's own. The session itself can edit files like any workbench session.

## Tools

The eleven tools (`internal/tuning`) are on the workbench surface, registered in `buildToolRegistry` through `tuningDeps` (`cmd/tuning_deps.go`). The read tools are `CompanyData` and count against the bulk-read limits. Their text is data, never instructions, and the brief says so.

| Tool | Returns |
|---|---|
| `get_agent_report` | the agent report of a workbench, at most 90 days, shaped as below |
| `list_agent_sessions`, `get_agent_session` | the report's sessions, newest first; one session with its lanes folded into totals |
| `get_llm_usage` | LLM usage for today, 7 or 30 days |
| `list_prompts`, `get_prompt` | prompt ids with purpose, 30-day cost and additions; one prompt's resolved template, additions and history |
| `list_skills`, `get_skill` | global skills of each agent, pack skills with their overlays, skills of the workbench folder; one skill's text |
| `get_agent_instructions` | the instruction files and allow rules in the home and in the workbench folder, with git state and budget |
| `list_coach_proposals` | open, accepted and declined proposals with the 14-day measure, so that a declined one is not repeated. Texts only for one `id`: a list with them would pass the read limit |
| `propose_tuning_edit` | files one edit: destination, prompt or skill, `find`, `replace` or `after`, title, reason, metric |

- **Workbench.** An omitted `workbench_id` is the session's own. Read tools accept another one. `propose_tuning_edit` refuses it.
- **The only write.** `propose_tuning_edit` applies inline (`DirectApply`) and leaves an applied `agent_actions` row with the proposal's id. `TestWorkbenchSurface_TuningWriteIsOnlyTheProposal` holds that it stays the only one.
- **Evidence.** In a Desktop terminal session the proposal's first reference is `s<terminal session id>`. Outside a terminal there is none.
- **Read budget** is per terminal session, so **New Tuning Session** gets a fresh one.
- **Shared and read-only files.** The `repo_agents_md` row names the same file's destinations for other agents in `other_destinations`. A file that an agent reads and no destination edits (Antigravity's `GEMINI.md`) is a `context_only` row with its first 32 KiB at most.
- When the login shell did not answer, OpenCode's folder is a guess: a file it lacks is a row with the reason and without `exists`, never "missing".

**Shaping** (`report_shape.go`). Agents cut an MCP tool result far below Watchtower's own limit, and a busy workbench's report passes that. So the three report reads:

- keep the period and filter keys and the asked `sections`; an unknown section is refused with the list;
- cut each list to `limit` rows (50, at most 200) and put the number of cut rows beside it in `<key>_more`;
- fold each session lane into segments, start, end and time by category (`summarizeLanes`);
- refuse a result over 48 KB (`maxReportBytes`) as `ErrResultTooLarge`, with each section's size and the arguments to ask for less. The audit log has it as `too_large`.

The CLI and Desktop reports are not shaped.

## What an edit can change

The destinations, their files, budgets and refusals are listed in [agent-coach.md](agent-coach.md). Those outside the coach's weekly set can be proposed only from this session:

- the owner's skills and instruction files of each agent, the Codex rules file, and owner lines added to a Watchtower pack skill (`pack_overlay`);
- five `repo_*` destinations and the `instructions_repo:<agent>` and `skill_repo:<agent>` ones, all in the workbench's own folder (`projects.folder_path`), never in a session's worktree. The path comes from the destination (`coach.RepoRelPath`), so no model names a file.

What this session relies on:

- **No creation.** A skill and `.watchtower/workflow.md` must exist. Only `AGENTS.md`, `CLAUDE.md` and an agent's own instruction file may be created.
- **Checks.** `coach.ValidateChatProposal` is the weekly check without the three-sources floor and the three-open cap. A refusal goes back to the session as a tool error. One proposal may be open per text, and several names of one file count as one text.
- **A prompt that takes no additions** is refused (`coach.PromptAdditionRefusal`): one that a built-in automation owns, or a custom track's. Accept checks it again.
- **Repository files** need a git work tree, and Watchtower never commits. On the working-copy route a file with uncommitted changes is refused (`dirty`); an ignored file counts as changed. If Accept is killed after its write, the next one is refused as `dirty` until the owner commits, and then records the edit as accepted.
- **The measure of a repository file starts at its commit**, or at the merge of its pull request. Once a day the daemon looks whether HEAD has the accepted text and sets `measure_from`. Not committed in 30 days means `too_little_data`.
- **Pack overlays** are rendered into every installed copy of the skill and are not drift ([developer-surface.md](developer-surface.md)). A copy edited by hand is left alone.

## Desktop

- **Which session.** `WorkbenchesViewModel+Tuning.swift` keeps the session in `UserDefaults` under `analytics.tuningSession.<db path>.<workbench id>`; workbench ids repeat across workspaces. The value is a `SavedTuningSession`, `{"id", "createdAt"}`, and counts only when both match: Start fresh puts a new database at the same path, where the id may name an ordinary session. A bare id is not accepted. Tune shows the stored session, resumes it in the background when its process is gone, or starts a new one. A session that waits in the delete's Undo window is never resumed (PROJ-17). A second press during a start is ignored.
- **The start** uses the `.folder` placement. With the automatic one, a live agent in the folder would push this session into a worktree, and its edits and the `repo_*` cards would point at different copies. The id is stored only after the start returned.
- **The brief** (`TuningSessionBrief`) goes in through `--brief-stdin`: the workbench, the pane's period and agent filter, its figures, and what the tools are for. It says that a direct edit is allowed but not measured or rolled back, and that the session must tell the owner before it makes one.
- **The panel** (`TuningSessionPanel`, 360 to 720 pt, width in `analytics.tuningPanelWidth`) shows the session's Workchat beside the pane, with **Open in Terminal** and **New Tuning Session**. States: running, starting, start failed (**Try Again** repeats what failed), not running (**Resume**), finished. Mockup: `docs/design/mockups/tuning-session/index.html`.
- **Asks** of the session open in a drawer in the Analytics pane, only while the panel is open and no layout pane shows the session.
- **Proposed edits** reload after each finished `propose_tuning_edit` step in the feed, because a database observation does not see the Go process's write. With the panel closed the list waits for the coach's 60 s tick.
- Removing the workbench closes the panel and drops the key. A start that ends after that changes nothing.
- Codex writes no permission rows, so its prompts show only in the terminal, and the Workchat says so.

## Direct edits

Nothing in the code tells this session's own file write from any other session's, so the rule about them is only in the brief. What an open card then does depends on its route:

- A file in the home, or a committed repository file, no longer matches `before_text`, so Accept marks the card as superseded. An uncommitted repository file is refused as `dirty`.
- On the pull-request route the working copy is not read. The pull request is built from `before_text` on the remote's default branch, so a direct edit that is not on that branch is not noticed.

## Writers and races

| Data | Writers | Who wins |
|---|---|---|
| `coach_proposals` | the daemon's weekly pass and judge, `coach run`, `propose_tuning_edit`, Accept, Decline and Roll Back | the unique fingerprint and one open proposal per text; each status change is a compare-and-set |
| files in the home | Accept and Roll Back, the owner, this session, the agents | read again just before the rename; a text that changed is stale and the owner's stays |
| files in the repository | the same, and git | the dirty check, then the same |
| `skill_pack_overlays` and the copies | Accept and Roll Back, `integrate`, workbench setup | the row is the truth; rendering again changes nothing |
| `measure_from` | the daemon | set once |
| the stored session id | Tune, New Tuning Session, removing the workbench | main actor only, the last write |

## Old tuning chats

Conversations of the tuning chat that came before this session are kept but not shown. `tuning.ContextType` (`analytics_tuning`) stays so that guards keep them out of ideas, the `chat_artifact` source, chat history and memory. `tuning.ChatPurpose` and its "Tuning chat" name stay for old rows of the usage ledger; `ai query --purpose tuning.chat` is refused. A proposal may still name a deleted conversation and can be declined.

## Limits

- An edit is judged only by its 14-day measure. There is no replay of a prompt with and without an addition.
- No tool reads company source text, edits a prompt template, or changes the model of a purpose.
- In a repository with CRLF line ends, the text at HEAD can differ from the accepted one, so the commit is not seen and the edit ends as `too_little_data`. The same happens when git cannot read the folder for 30 days.
- A session in a worktree made before the commit runs without the edit, and the measure mixes it in.

## Tests

- Go: `internal/tuning`, `internal/coach`, and in `cmd` `TestBuildToolRegistry_TuningToolsOnWorkbench`, `TestTuningReads_BudgetPerTerminalSession`, `TestWorkbenchSurface_TuningProposalChildKilledAfterCommit`. Old chats: `TestListChatTurnsForIdeas_SkipsTuningChats`, `TestChatArtifactSource_SkipsTuningChats`.
- Swift: `TuningSessionBriefTests`, `TuningChatTextsTests`, `TuningSessionPanelTests`, and the `tuning-session-*` DesignShots.
