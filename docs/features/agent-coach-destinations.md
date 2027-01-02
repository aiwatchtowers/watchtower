# Agent coach: what an edit may change

Which texts a coach proposal may edit, and how **Accept** and **Roll Back** write each of them. The loop, the verdicts and the CLI are in [agent-coach.md](agent-coach.md), the session that files chat proposals in [tuning-session.md](tuning-session.md). The contract is COACH-01 in [docs/inventory/coach.md](../inventory/coach.md).

## The list

The weekly pass may name only the first four rows and **never** a repository file (`textDestinations`, `TestCOACH01_DestinationsAreNeverRepoFiles`). Everything else comes only from a tuning session.

| Destination | Text | Budget (`coach.BudgetOf`) |
|---|---|---|
| `session`, `procedure`, `chat` | the global or per-workbench session instructions and target procedure; the chat instructions | 1000 runes |
| `prompt_addition` | owner lines added to a Watchtower prompt | 600 runes, 300 a line |
| `claude_settings_allow` | `~/.claude/settings.json`, `permissions.allow` | none, may only grow |
| `claude_md_user` | `~/.claude/CLAUDE.md` | + 400 runes, never past 4000 |
| `claude_skill_user` | `~/.claude/skills/<skill>/SKILL.md` | + 2000 runes, never past 20,000 |
| `codex_skill_user` | `~/.agents/skills/<skill>/SKILL.md` or `<codexHome>/skills/<skill>/SKILL.md` | as a skill |
| `codex_agents_md_user` | `<codexHome>/AGENTS.md` | as `claude_md_user` |
| `codex_rules_allow` | `<codexHome>/rules/default.rules` | none, may only grow |
| `pack_overlay` | owner lines in a Watchtower pack skill | 1000 runes per skill |
| `repo_claude_md`, `repo_agents_md` | the workbench folder's `CLAUDE.md`, `AGENTS.md` | as a skill |
| `repo_claude_skill`, `repo_codex_skill` | `.claude/skills/<skill>/SKILL.md`, `.agents/skills/<skill>/SKILL.md` there | as a skill |
| `repo_workflow` | the workflow file, `workbenchmethod.FileRel`, there | as a skill |
| `instructions_user:opencode`, `skill_user:opencode` | `AGENTS.md`, `skills/<skill>/SKILL.md` in the OpenCode config folder | as the Codex ones |
| `instructions_repo:opencode`, `skill_repo:opencode` | the workbench folder's `AGENTS.md`, `.opencode/skills/<skill>/SKILL.md` | as a skill |
| `instructions_user:agy` | `~/.gemini/GEMINI.md` | as `codex_agents_md_user` |
| `instructions_repo:agy`, `skill_repo:agy` | the workbench folder's `AGENTS.md`, `.agents/skills/<skill>/SKILL.md` | as a skill |
| `skill_user:copilot` | `skills/<skill>/SKILL.md` in the Copilot home | as a skill |
| `instructions_repo:copilot`, `skill_repo:copilot` | the workbench folder's `.github/copilot-instructions.md`, `.github/skills/<skill>/SKILL.md` | as a skill |

- A file at or over its ceiling may only keep its size or shrink. The owner's own edits are not limited.
- `<codexHome>` is an absolute `$CODEX_HOME` (`CodexHomeFromEnv`, set by `cmd`), else `~/.codex`.
- `RepoRelPath` is the only place that spells the repository paths. Swift's twin is `CoachProposal.repoRelativePath`, over one table, `internal/coach/testdata/repo_rel_paths.json`.

## Texts inside Watchtower

- **Prompt additions** never change a template or set `customized`. `prompts.Store` appends them as one `=== OWNER PREFERENCES (approved by the owner) ===` block when the prompt is resolved, so shipped prompt upgrades still reach the owner. An addition is one line without `%`, `{{` or `}}`. Prompts that a built-in automation owns take none.
- **Pack overlays** (`internal/devpack/overlay.go`) are rendered right after the frontmatter of a pack skill, under `## Owner additions (approved by the owner)`. The sidecar digest is that of the rendered text, so an overlay is not drift and a pack upgrade carries it.
  - Accept and Rollback render every installed copy again (`Applier.rerenderPack`). A copy edited by hand is left and counted as drifted; a missing one is not created. A folder that fails gets its copy at the next `integrate claude-code` or workbench open. There is no daemon pass for it.
  - When the overlay rows cannot be read, workbench setup reports pack copies instead of writing them (`WorkbenchInstallOptions.OverlaysUnread`), so a database error never costs the owner's lines.

## Allow rules

- `SafeAllowRule` is an exact table: `Bash(<verb>:*)` for `cat`, `ls`, `grep`, `head`, `tail`, and the exact commands `go test`, `go build`, `go vet`, `swift test`, `swift build`, `cargo test`, `npm test`, `pytest`. Nothing else, and no arguments.
- The Codex table `codexSafeAllowPatterns` must stay equal to it (`TestCodexSafeAllowTable_EqualsClaudeTable`). Each Codex line is exactly what Codex's own "always allow" appends (`CodexRuleLine`, `internal/harness/codex/coach_rules.go`). The rules file must exist. Rollback removes one occurrence of each line it added.
- **Accepted risk:** a build or test rule runs project code, so `go test -exec` or `go build -toolexec` reaches any program without a prompt, anywhere on the Mac. Every rule needs the owner's Accept.

## Files in the home folder

`internal/coach/userfile.go` holds the rules; `claudemd.go` is one kind of it.

- Only a regular UTF-8 file up to 256 KB is read or written. No symlink at the file or at a folder below the root; the roots themselves (`~/.claude`, `~/.agents`, the Codex home) may be links.
- The write is an atomic rename after one more read. A file that changed is `ErrStale` and the owner's text stays. A small race between that read and the rename remains. Hard links, extended attributes and ACLs are not kept.
- A refusal names the destination's label, never a path or a text (FILES-01).
- **Skills** are never created (`errSkillNotFound`). A copy of a pack skill is refused with a pointer to `pack_overlay`. A Codex skill in both of its folders is refused, because Codex loads both and merges neither.
- **Instruction files** may be missing and are then created (folder 0700, file 0600). Undoing a created one writes it back **empty**, because a created file and an empty one that was there cannot be told apart.
- `settings.json` gets its keys sorted again when written.

## Files of other agents

`internal/coach/harnessfile.go` and `module_dest.go` hold no code per agent: the neutral class (`skill_user`, `instructions_user`, `skill_repo`, `instructions_repo`) picks the rules, and the module's facets (`harness.CoachFolders`, `harness.CoachUserFile`, its skill folders) the paths. All rules above hold.

- **One file, several names.** `instructions_repo:opencode`, `instructions_repo:agy` and `repo_agents_md` are one file, and so are `skill_repo:agy` and `repo_codex_skill`. `textOf` gives them one key and one fingerprint (`TestCoachSharedInstructionsFileOnce`, `TestCoachSharedSkillFileOnce`). The name that was asked for is stored, because it decides whose sessions are measured.
- **Writers:** the owner, the agent itself, Accept and Rollback. The owner wins. A process that died before the status write is finished by the next Accept.
- **OpenCode's config folder** comes from the login shell (`OPENCODE_CONFIG_DIR`, `XDG_CONFIG_HOME`). When the shell does not answer, `~/.config/opencode` is a guess: a file there that holds the expected text may be edited, a missing or different one is refused (`errFolderUnknown`), also for a forced Rollback (`TestHarnessFile_UnknownFolderCreatesNothing`, `TestHarnessFile_UnknownFolderWithAnotherFile`). The failed answer is kept for the process, so a tuning session must be started again.
- A session's own OpenCode folder is never taken for the owner's. An edit of an existing file is in that folder at once; a new `AGENTS.md` or `skills` folder comes with the session's next start (`TestHarnessFile_NextSessionSeesTheEdit`).
- **OpenCode limits:** only `skills/` is read, not the singular `skill/`. A proposal does not store its folder: after the owner moves it, Accept compares the text in the new one. A variable exported only in the shell that starts a session reaches that session but not Accept.
- **Antigravity:** the coach never writes a repository's `GEMINI.md` (`TestAgyCoachNeverWritesRepoGeminiMD`) and has no destination for its user skills. Gemini CLI reads the same `~/.gemini/GEMINI.md`, so an edit reaches it too. An owner with only Gemini CLI can look like an Antigravity user; the edit is then measured on no sessions.
- **Copilot:** `.github/copilot-instructions.md` may be created only when `.github` exists, and Roll Back deletes a file it created (`TestModuleDest_RepoFiles`).

## Files of a workbench repository

Per workbench and only in its own folder (`projects.folder_path`), never in a session's worktree. A folder that is not a git work tree is refused. There are two routes; which one applies is not known before Accept.

`internal/coach` imports no `workbenchgit` and starts no process. It reads git only through seams that `cmd` fills (`Applier.RepoState`, `RepoBranch`, `RepoRoute`, `RepoPublish`, `RepoPRState`, `RepoClosePR`). An empty `RepoRoute` means the working-copy route; any other empty seam that is needed refuses (`TestCOACH01_NoGitWrites`). The daemon fills none of the pull-request seams and never calls `gh` (`TestCoachDaemon_NoPullRequestSeams`).

### Pull-request route

It applies when `origin` is a GitHub repository that `gh` can reach: `github.com`, or a host with a `gh auth status` login (`coachRoute` in `cmd/coach_pr.go`). [Spec](../superpowers/specs/2026-11-19-coach-repo-edits-as-prs-design.md).

- **Accept** opens a pull request and never touches the working copy, `HEAD` or a local ref (`TestCOACH01_PublishTouchesOnlyItsBranch`). `workbenchgit.Publish` fetches the default branch's head by id, commits the one file in a scratch worktree `<workspace>/coach-pr/<id>` (no hooks, the owner's signing kept), pushes `coach/<token>/proposal-<id>` and runs `gh pr create`, or takes the open PR of that branch. `<token>` is 8 hex digits in `<workspace>/coach_branch_token`.
- The push goes out only when `origin`'s push URL is the same repository. In a nested workbench the path gets the folder's offset in the repository.
- A base file that differs from `before_text` is refused (`base_differs`). Only an instruction file may be missing there.
- **Failures** leave the proposal open. A GitHub folder without `gh`, without a login or without a connection is refused, never dropped to the working copy. Each call has 60 seconds, a whole Accept or Roll Back 3 minutes.
- **One decision at a time:** a lock per proposal (`<workspace>/coach-locks/<id>.lock`) is held through the status write. Without it two processes would remove each other's worktree, or open a PR for a proposal that was declined meanwhile. The second one gets `in_progress`.

**Roll Back** reads the PR first:

| PR | What happens |
|---|---|
| merged | opens a PR from `coach/<token>/revert-<id>` and stores `revert_pr_url`. A base that moved is `changed_since` with the diff; `--force` does not apply |
| open | closes it and deletes its remote branch |
| closed | deletes the leftover branch, only when `origin` and the real push URL are the PR's repository; a failure is only logged |

A row that `sync-prs` rolled back in between counts as done. Any other failure leaves the row `accepted`.

**The window of the verdict** comes from `coach sync-prs`, which the Desktop runs when the Accepted edits list or the tuning panel appears. Merged within 30 days: `measure_from` is the later of the merge and the Accept. Merged later, or still open then: `too_little_data`. Closed without a merge: `rolled_back`. The owner sees one sentence chosen by `sync_code`, never `gh`'s own output (`CoachPRTexts`).

`workbench cleanup --apply` in a terminal removes `coach-pr` folders older than a day; the Desktop's cleanup does not list them.

### Working-copy route

Every other git folder: no `origin`, a host without a login, an ssh host alias.

- **Accept** checks, in this order: the workbench row, the folder, the file's git state, the text, then writes. Any entry of the file in `git status` refuses it, an ignored path included, because git does not hold that text (`ErrRepoDirty`). A failed read refuses and never counts as clean.
- `CLAUDE.md` and `AGENTS.md` may be created (0644). Skills and the workflow file must exist.
- It stores the branch it wrote on (`written_branch`, `detached:<sha>` on a detached HEAD). **Watchtower runs no git write here**: the owner commits.
- If the workbench is deleted meanwhile, the write is undone.
- **Roll Back** does no git check. It deletes an instruction file that Accept created while it still holds that text.
- **The window of the verdict** starts when the daemon first sees the accepted text at the folder's HEAD: `phaseCoachCommits`, once a day, with the read-only `workbenchgit.FileAtHead`, then `db.SetCoachMeasureFrom` (compare-and-set). A folder that cannot be read is skipped that day. The phase calls no model, so it runs also while background AI is paused.

### Limits

- A commit on another branch, or in a worktree that never reaches the folder's HEAD, is not seen. A folder that cannot be read for all 30 days ends as "not committed".
- The push's `GIT_SSH_COMMAND` overrides the owner's `core.sshCommand`. A signing prompt may appear, within the 3 minutes.
- The revert line stays on the card after the revert PR is merged: nothing syncs it.
- A session's worktree starts from the local HEAD. A merged edit reaches sessions only after the owner pulls, while the measuring starts at the merge.
- Reverting an instruction file whose `before_text` was empty deletes it, also when an empty file had been there.
- `FileAtHead` reads the committed file without a size cap.
- Two rollbacks at the same moment can restore a line twice. A restored prompt addition has no `proposal_id`.

## Tests

`internal/coach/coach01_test.go` pins the set of destinations and their paths. `harnessfile_test.go`, `module_dest_test.go`, `repofile_test.go` and `repopr_test.go` cover the routes and their races.
