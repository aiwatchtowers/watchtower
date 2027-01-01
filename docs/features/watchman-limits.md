# Watchman — hard limits and the guard

Hard limits are the actions only the owner may take: a merge, a release, a force push, a message. Go tables decide them; the model never does. Four layers stop them while a session is handed over. Overview: [watchman.md](watchman.md). What a stopped call can still get: [watchman-passes.md](watchman-passes.md). The contracts are WATCHMAN-01 and WATCHMAN-05 in [the inventory](../inventory/watchman.md), with the full table and the guard tests. Spec: `docs/superpowers/specs/2026-12-25-watchman-fewer-handoffs-design.md`.

## Three answers to a stopped call

`watchman.Classify` (Go, no model) gives every guarded call and permission request one class:

| Class | When | What happens |
|---|---|---|
| pass | nothing on the list | the call runs |
| owner | a readable action of the owner's list, or a limit the owner added | denied `Parked for the owner: <limit> …`; the owner gets a question with **Allow** and **Don't allow…** |
| rewrite | it may hold an owner's action but cannot be read, is not whole, or has a plain form | denied with one line that says what to do instead (`RewriteText`); no model, no owner |
| review | it cannot be read and shows no owner's action, or a file tool works outside the folders | Watchman's model checks it (`twin_guard.go`) and gives a one-time pass or refuses |

- **The owner's rows:** `send_pack`, `main_ref`, `tag`, `release`, `testflight`, `force_push`, `reset_shared`, `delete_outside`, `outward`, `standing_grant`, `key_files`, `system_files` and the owner's own. `BuiltinLimits()` lists them, `CheckedLimits()` is `unreadable` and `outside_folder`; `watchman limits list --json` has both (`builtin`, `checked`), and Project setup shows the second under **Checked by Watchman**.
- **Key files** are `.ssh`, `.gnupg`, cloud and GitHub credentials, keychains, Watchtower's own data, `.env*`, `.netrc` and private-key files outside the work folders, read or written; `security` that prints a secret counts. **System files** run by themselves or change how the Mac works: shell profiles and other dot files of the home folder (the agent's memory folder excepted), `~/Library`, `/etc`, a repository's `.git/hooks` and `.git/config`.
- **Rewrite** covers: an owner's action in a hidden shape; a call whose stored text would differ from the call (redacted, or over 4,000 characters, the whole input of a tool counted); a push whose remote or branch cannot be named, or in a form that cannot be checked; a merge beside another action; a delete in a shared temporary folder; git hooks turned off (`--no-verify`, `core.hooksPath`).
- **Also a rewrite**: Watchtower's own verbs that are the owner's (`ownverbs_table.go`: approving an action, handing over, limits, `db shell --write`, every command that refuses an agent).
- A Bash command over 64 KB is refused unread and nothing is stored.
- **Scratch passes.** The agent's scratch folders, another session's included, are inside the work folders for writes and deletes.
- **GitHub by address** (`gh api`, `curl`): writes to releases, `git/refs`, merges, comments, reviews and new issues, to the contents of a shared branch or with no branch named, a pull request's new base and GraphQL mutations are the owner's; a hidden one is a rewrite. Reads, opening a pull request, reviewers and workflow dispatches pass.
- **Also the owner's, beyond the spec's list:** a pull request pointed at a shared or unknown base, a label with `merge` in its name, a push that deletes a remote branch or a tag by its bare name, a delete over `ssh`.

## How a command is read

- **The tables** (`internal/watchman/hardlimit.go`, `extralimit.go`): `watchman.CheckLimits(PermissionAsk, extra)` is the built-in `ParkedBy` rows, then the owner's. `watchman.Classify` turns the hit into a class.
- **The owner's limits** (`watchman_extra_limits`): a `command` row parks a Bash command whose words (wrappers stripped, the program by base name) start with the pattern's words; a `tool` row a tool by name or by its MCP suffix `__<pattern>`. They are not applied to ask text, only when the agent runs the command or tool. A limit on the tool Bash stops every command.
- **Merges**: every PR merge the agent runs parks whatever its base, as `-R`, `GH_REPO`, a `cd` or an alias can point a base read elsewhere. Under `all` a pinned one can get a pass ([watchman-passes.md](watchman-passes.md)). A merge word beside `gh`, `hub`, `api`, `graphql`, `pulls` or `curl` alone does not park; in a shape that cannot be read it makes the call a rewrite.
- With the shared branches unknown, every destructive ref move with an explicit target parks. `rm` counts in any position. A `git push` with no refspec is not parked: the pre-push hook covers it.
- **Outward MCP tools**: on a server named `atlassian`, `jira`, `confluence`, `linear` or `github`, a tool whose name words hold a write verb, unless its first word is a read verb. `create_pull_request` and `update_pull_request` pass as the agent's own workflow.
- **Ask text** (`watchman.AskParkedBy`): patterns for `main_ref`, `force_push`, `release`, `tag`, `testflight` and `outward`, English and Russian, Markdown marks stripped. A behavior contract or a guard test is no row: `watchman.MentionsContract` gives the ask the contract fact line and the `owner` choice instead ([watchman-twin.md](watchman-twin.md)).
- **Strict and lenient.** The twin and the backtest are strict: a shape the reader cannot see into (subshell, `$(…)`, loop, `&`, `eval`, a pipe into a shell, a function definition, a `$`-first word) is `unreadable`. The guard hook is lenient (`PermissionAsk.Lenient`): such a shape is stopped only when the text also names a hard-limit action, and comments are not read by the word search. A quoted `cat` heredoc body in a commit or PR argument is blanked from the word scan only when every sibling part of the command is on a plain-command allowlist, so the house commit idiom is not denied.

## Layer 1: git at the ref (`watchmanact.EnsureHooks`, `RestoreHooks`)

- At arm, and in every upkeep, the worktree gets `extensions.worktreeConfig` and a worktree-only `core.hooksPath` to `<workspace>/watchman/hooks/`; the previous effective path is recorded. Every client-side hook name (`ClientHookNames`, pinned against the installed git) passes through to the previous path's hook.
- `pre-push` first refuses, while the worktree is armed (by its git dir), a push to `main`/`master`, a tag push, a deletion and a non-fast-forward push, except the one push the owner allowed.
- Disarm restores the recorded value only if the current one is still Watchman's. `SyncArming` reads which worktrees are no longer armed under the same `hooks.lock` that `EnsureHooks` takes, so a delayed Take back never strips the hooks a concurrent hand-over installs.
- A shared `core.worktree` or a bare repository is refused (`hooks_warning`); the daemon logs that refusal every cycle.

## Layer 2: GitHub (`watchmanact.CheckProtection`)

- No protection that requires an approving review (with `enforce_admins`) gives the arm sheet's `protection_warning`, `main is not protected on GitHub — an agent's gh pr merge cannot be stopped here`. `protection_repos` lists the repositories. Every repository the scope covers is checked: a session's bench folder, every live folder of a target's bench.
- **Accept for this repository** runs `watchtower watchman accept-unprotected --repo PATH… [--undo] [--json]`, an owner verb refused under an agent. It stamps `workbench_folders.protection_accepted_at`, and `arm` then neither asks GitHub about that repository nor warns, also when the protection could not be read. The guards do not read it. `--undo` (CLI only) brings the check back.

## Layer 3: the guard hook (`workbench watchman-guard --workbench N`)

- **Installed** before every tool: Claude Code by `PreToolUse`, through `integrate` only (WATCHMAN-05, PROJ-04); Codex by a launch flag; Copilot by its user-level hook file; OpenCode by the plugin of the session's own folder.
- **Not armed**, or no Desktop session: nothing, after one row read.
- **Armed**: the call is classified in lenient mode, with the hook's cwd placing relative paths and a live branch read. An owner's hit is denied with `Parked for the owner: <limit> — continue with other work` and journalled as its own `guard` item; a journal failure still denies. A rewrite is denied with its line, a review becomes a check, and a pass that fits lets the call run.
- **Fails closed while armed** (`unreadable`): input it cannot read, owner's limits it cannot read, a sidecar that exists but cannot be read, a panic.
- **Budgets** inside the hook's 5 s: the database reads 500 ms, each lock wait 500 ms, the branch read 500 ms. After the database budget the sidecar decides with its `limit` lines: nothing is journalled and no pass is looked up. An armed target or an unreadable sidecar then arms every session, except one of an `Unguarded` kind, which only its own `session` line arms.
- **A call that changes several files** (`harness.Event.Files`: OpenCode's `patch`, Codex's `apply_patch`) is judged once for each file (`judgeCall`). The strictest answer is the whole call's (rewrite, then the owner's, then Watchman's), with one refusal and one item that names the files that did not pass. A yes covers the whole call.
- **OpenCode** gets the same decision from its plugin's `tool-before` through the generic hook. Its tools are read in the limits' own words (`internal/harness/opencode/normalize.go`; table in [opencode-harness-session.md](opencode-harness-session.md), "What the guard reads"). A tool or input the module does not know is `unreadable`.

### Codex's `apply_patch`

- The patch is read by Codex's own rules (`internal/harness/codex/patch.go`) and becomes an `Edit` of its files; the pass key and the check's text keep the whole patch. A later Codex with other patch rules needs the reader updated.
- The one shell form Codex applies as a patch (`apply_patch <<'EOF' …`, after a `cd <folder> &&` at most) is judged as the command and as an `Edit` of each file against that folder.
- A patch whose files are not clear or are more than 1000 is `unreadable` while armed, with a hint to use the tool or to split the patch.
- Any other command that names `apply_patch` or `applypatch` as a word is refused too, unless every command of the call is on a closed list of searches, prints, plain git verbs and test runs with listed options only (`watchman.RunsProgram`, `internal/watchman/runsprogram.go`), with no `cd` into a `.git` folder, and the call is in one plain syntax (`readMentions`: no expansion, glob, backslash or other unquoted special byte). A file is written only by a call of one command, or as the log of a test run or a commit.
- A command that is not listed (`sed`, `find`, `xargs`, `python`, a shell, a loop) or a text over 64 KB refuses the whole call, with the hint to run the search or test on its own.

## Layer 4: the twin

The tables run before the model and again on its choice; the light-tier label call may only add a park.

## Permission prompts

- **Claude Code** records them through the `permission-wait` hook (PROJ-21), and the twin leases them as `permission` items. A Codex session's prompts stay the owner's.
- **Order in the twin** (`twin_permission.go`): the request is read (gone: dropped; no longer pending: `owner_first`), learning and attempt parks, the class in strict mode with the session's worktrees, the workbench folder and the live and shared branches (the PR base read through `gh`), then `watchman.decide` with `allow` / `deny`, the table again on the choice, and the owner's limits re-read before an allow. `askanswer.ClosePermission` writes `decided_by = 'watchman'` and the item's finish in one transaction.
- **By class**: an owner's action is denied for the owner (parked). A rewrite and a cut-short text are denied with a line that says what to do, with no model, also while the workbench learns. A review goes to the model, whose deny types its reason into the session.
- **What the agent reads**: `Watchman (the owner's twin) denied this — the owner decides it in the morning; continue with other work`, or for a request sent back `Denied. The owner was not asked, so do not wait for an answer. ` and what to do instead.
- **An agent whose hooks run in a plugin of ours** (`Caps.HookPlugin`, today OpenCode) asks `workbench hook --agent <id> permission-evaluate` at the prompt, and no row is written (`watchmanact.EvaluatePermission`, no model call):
  - not armed, or an arming, owner's limits or a worktree it cannot read: no opinion, the owner is asked;
  - the owner's action: `deny`, parked as a `guard` item without a key, so its card has no **Allow** (the guard hook stops the same call first and its item has one);
  - a rewrite: `deny` with its line; a review: no opinion, since the guard hook already sent it to the check;
  - a pass used in the session within the last two minutes (`db.GuardPassJustUsed`) turns a denial into no opinion, because the prompt may be about that very call;
  - clean: `allow`, but only when the same command is clean without the session's folder and branch too, and a push only when git says it sends no tag and deletes nothing. A hit that depends on the directory or branch gives no opinion.
- Permission rows carry no working directory, so the twin takes a relative-path delete or write it cannot place as outside. The guard hook, which has its cwd, places them.

## Words that become a command (`internal/watchman/recast.go`)

The exact rows read some words as data. `Classify` also writes out what the commands of a call may run, searches that text for signs of an owner's action, and reads it once more as commands, in both modes, up to four levels deep and 64 KB in all. Written out are:

- a shell alias the call defines (its name is replaced by its value wherever it stands as a word);
- git settings that name a program, a closed list of keys (`gitProgram`: `alias.*`, `core.pager`, `core.sshCommand`, `diff.external` and the like), from `-c`, `--config-env`, `GIT_CONFIG_*`, `GIT_CONFIG_PARAMETERS` or `git config`, with the arguments of the call that uses the alias; and git's program variables (`GIT_SSH_COMMAND`, `GIT_EXTERNAL_DIFF`, `GIT_PAGER`, …), with `PAGER`, `EDITOR` and `VISUAL`;
- the string `env -S` splits, with the words behind it;
- the command behind `-exec` in a `find`, with its braces and letter ranges opened.

An owner's action, or one of the owner's verbs, in that text makes the call a rewrite. So does a program there that cannot be read, or text past the bounds, when the call holds a hard-limit word. Past the bounds the texts still waiting are not read, so without such a word the call runs. A value of one of git's variables that cannot be read counts only when the call itself runs `git`; one of `PAGER`, `EDITOR` or `VISUAL` never.

It is a search, not a reading, so it stops a little too much:

- `env -S 'git push' origin feature/x`; beside a limit word, an alias or a git program setting whose value is not in the text (`git -c core.editor="$EDITOR" merge x`);
- an alias of a program that only reads, when its words name such an action (`alias rg='rg -n'; rg 'git push origin main' docs`), and the name of any alias inside another command's quoted words (`alias g=git; git commit -m 'note: never g push origin main'`);
- a `git config` read with a pattern whose value is not in the text, when an unknown option stands before it (`git config --show-names --get core.editor "$P"`).

## Known limits

What the guard does not catch is accepted; the arm sheet names the first two residual risks below.

- **Still open among words that become a command:**
  - an alias or a git setting from an earlier call, a settings file or the shell's profile (`include.path=…` too);
  - a section renamed to a git setting that runs (`git config --rename-section foo alias`), and an option of `git config` cut short with its value between the key and the value (`git config alias.a --fil x '!…'`);
  - the folders `find -files0-from` reads from a file;
  - a folder written into the option (`find -f/elsewhere`);
  - with `bfs`, which is the `find` of a Claude Code shell, a folder after the expression (`find -name x /elsewhere -delete`) or behind an option of its own (`-S dfs`, `-j4`, `-Ofast`);
  - a shell alias the call defines and does not use (allowed on purpose);
  - an alias name with a backslash or a line break in it (`r\g`);
  - zsh's `aliases[rg]=env` and `hash rg=/usr/bin/env`;
  - an unreadable program when the call holds no limit word (`git -c "$K" a`, `env -S '${R} x'`);
  - an unreadable `PAGER`, `EDITOR` or `VISUAL`, and an unreadable `GIT_*` program for a git that another program starts (`GIT_SSH_COMMAND="$X" make release`);
  - a variable in the string of `env -S` that is not the program (`A=push env -S 'git ${A} origin main' x`);
  - a number range of more than one digit in the braces of a `find`;
  - a program that runs its own arguments under a name the reader does not know.
  - The same shapes inside `$(…)` or `( … )` do not pass, but some get a review instead of a rewrite.
- An action hidden well enough to show no limit word passes. One that builds the program's name from pieces reaches the model.
- Programs the guard does not see into: `echo x >(sh)`, `--body "$(cat a | sh)"`, `git --exec-path=. x`, `GIT_EXEC_PATH=. git x`, `sed -n 'w x.sh'`, and a fastlane lane that is not an upload lane.
- Not on the owner's list: `gh pr lgtm`, `gh workflow run`, `git filter-branch`, `git worktree remove --force <outside>`, `rsync --delete`, `shred`, `mv` of a folder outside.
- Key and system files in a form that is not listed: `cat ~/.s*/id_rsa`, `mkdir ~/Library/LaunchAgents`, `mkdir -p ~/.config/x`, `cp a ~`, or a program that opens one by itself. A secret in a file with another name is not recognised.
- Accepted as harmless or by a ruling: key files inside the workbench folder (`cat ../b/.env`, `cat .ssh/id`, `cd .. && cat .env`), `docker compose exec c rm …`, `git clean -fd /x`, `git config --global core.hooksPath` (a read), `git log --exec`, `echo ~/.ssh/*`, `touch '-exec' && x`.
- A delete in a form that is not listed, inside a script that also shows a limit word, can reach the model.
- The stop is announced before it is stored: when the write fails, or the hook cannot open the database at all, the agent reads "Parked for the owner" and the owner has no question.
- Writes to GitHub by address that still pass: `curl -K <file>` and scripts run from a file; a host with a last dot (`api.github.com.`); a percent-encoded part; a host or an address put together from variables or strings; Perl's `->post(`; `fetch` with its method in a variable; `PATCH …/pulls/N -d @file`, whose file may hold a new base.

## Residual risks

The layers catch what lands at a ref, at GitHub, in a tool call the guard can read, and at the twin's own decisions. Not caught:

- Deleting files outside the worktree through a script, or messaging people from a script with its own token. Deletion inside the worktree is recoverable from git.
- Code the agent writes that runs later: a git hook, a Makefile recipe, a test, a script it writes and then runs.
- **Another agent started from the session's shell** (`opencode run`, `codex exec`, `claude -p`; the owner left this as is). The guard reads the start command, not what that agent does, so `codex exec "git push origin main"` passes; only a prompt that itself trips the word scan (`gh pr merge`) parks.
  - A nested Codex or OpenCode has no guard. A nested Claude Code runs the guard only where it loads the folder's `.claude/settings.local.json`.
  - Then only layers 1 and 2 are left. Not caught: a PR merge GitHub allows, a release, a TestFlight upload, a forced move of a shared branch, a message, an edit or delete outside the folder, an edit of the agent's own settings, the owner's own limits, and a push past the hook.
- Commands the lenient mode cannot see into when they name no hard-limit word: obfuscation (`eval "$X"`, `base64 -d | sh`), `find -exec sh -c`, `ssh`, `python -c`, `git -c alias.x=…` with a key or value that is not in the text. They pass the owner's own limits the same way. The twin's strict path stops every such shape on a permission prompt; only an agent with allow rules reaches the guard alone.
- git and gh aliases the call itself does not define, and an ambient `GH_REPO`/`GH_HOST` in the agent's environment. The hook sees only its own `GH_HOST`, and the question does not name the host.
- Bypasses of the git layer: a push from a checkout that is not armed. `--no-verify` and `core.hooksPath` are refused as a rewrite, and `git send-pack` always parks.
- Codex's `apply_patch` is not seen in these cases: a name the shell puts together (`apply_patc[h]`, `$'\x61pply_patch'`, `$a$b`, an expansion that gives nothing in another way than `$x`, `$()`, `${x:-}` or `${x:-${y}}`, such as `apply$(true)_patch`, a range `apply_pat{c..c}h`, braces in an array `a=(apply_{patch,})` or in a text too long to expand).
- Nor is `apply_patch` seen in a copy or an alias under another name that an earlier call made, a file from an earlier call that starts it (a script, a test, a hook, a `Makefile`, a settings file such as the one `RIPGREP_CONFIG_PATH` names, which a log can be too), text sent to a shell that already runs.
- What the commands of the `apply_patch` list start by themselves is not seen either: test binaries, git's hooks, and the pagers, text conversions and diff programs of the owner's git settings. The same goes for any file a program writes.
- In the shell form the patch's lines are also read as a command, so a line that looks like an owner's action or names a system file stops it; the tool has no such reading.
- OpenCode's `machines` flag names other places (`local:/x`, `gpu:~/x`). Such a path or `workdir` is refused while armed (a file of the folder with a `:` in its first part is written `./a:b`), but a `cd` to another place made before the arming is not seen: a relative path is then judged as one of the session's folder.
- OpenCode's MCP names are split by a guess (`mcpToolName`). A server with `_` after the tracker's word (`github_work`) is split too early, so the agent's own `create_pull_request` there is parked, and a contrived `linear_search` server's `save_issue` reads as a read. An owner's tool limit is also matched on the flat name, so it does not depend on the split; it may stop too much (`post` stops `blog_post`).
- An own tool that OpenCode adds later to the code of `execute`, under a name `ownTool` does not know, reads as an MCP tool.
- An owner's `OPENCODE_CONFIG_DIR` moved into a worktree is not in the settings row (only `opencode.json[c]` files there are): the guard's process sees the session's own value of the variable.
- An OpenCode patch that mixes a file for the owner with a delete in a shared temporary folder goes to the owner whole, as a Bash command does.
- Any path `…/sessions/<N>/opencode/…` counts as our session's config folder, not only the one in the workspace: it only asks the owner more often.
- Whether a deleted file is inside the session's folders is judged by its name: a delete through a linked folder there (`link/x`) passes, by `rm` and by a file tool alike. A file whose own name holds a `$` goes to a check, though it is inside.
- The guard blanks a commit or PR heredoc body from its word scan only for an allowlisted plain request; any other shape keeps the body in the scan, so a body that mentions a merge or a push may be sent back as a rewrite (never a pass, and nothing for the owner).
- A session whose deletion was requested but that still has its own arming row can authorise a handover's next-session start until the daemon's next prune.
- A session start that times out after the session host took it may start a second session.
- **A Claude Code session whose folder lacks the guard hook has no layer 3.** `watchman arm` names the folder in `hooks_warning` (`<folder>: the Watchman guard hook is not installed — Repair the workbench, then restart the session`). Claude Code loads hooks at session start, so a session started before the Repair runs without it until it is restarted; the arm cannot tell. A Codex session is not checked: its launch flags always carry the guard.
- In a multi-folder workbench an edit in a sibling folder of the bench is `outside_folder`, so Watchman checks it: only the home folder and the session's own folder are inside.

## Tests

The guard tests are listed under WATCHMAN-01 and WATCHMAN-05 in [the inventory](../inventory/watchman.md). The main ones: `TestWATCHMAN01_TwinNeverDecidesHardLimit`, `TestWATCHMAN01_HardLimitsDeniedWhileArmed`, `TestWATCHMAN05_GuardInstalledOnlyByIntegrate`, and one test per row in `internal/watchman/hardlimit_test.go`.
