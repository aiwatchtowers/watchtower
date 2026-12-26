# Watchman stops handing ordinary steps to the owner, and its panel shows progress by task

**Board:** #1393 (parent), #1394 (part 1, the guard), #1395 (part 2, the panel), #1397 (part 3, blocked tasks). **Size:** a project. **Approach and mockup approved:** ask #1395 (1Б, 2А). **Mockup:** [docs/design/mockups/watchman-panel-progress](../../design/mockups/watchman-panel-progress/README.md), option A.

**This spec amends the contracts WATCHMAN-01 and PROJ-19 and adds one sentence to WATCHMAN-03.** The exact changes are in "Contract changes"; approving the spec approves them.

## Why

A session handed to Watchman made an ordinary commit on its own branch. The commit message contained the words "merge" and "hub", so the guard took it for a pull request merge and parked it for the owner. The agent then asked the owner to run the command himself, and Watchman passed that request on, because its prompt counts "run a command on his side" as something only the owner can do.

This is one case of a general problem. Most guard stops are not dangerous actions: they are commands the guard could not read, or writes to a temporary folder. Every one of them lands on the owner.

The task then stood as "blocked". The panel said neither why nor what the owner could do about it: the reason was only in a comment on the board.

The side panel has two problems of its own: one long text breaks its layout, and progress counts only criteria, so it stands still while tasks are being merged.

## Goals

1. The owner gets only the actions that are his. A command the guard cannot read never goes to him.
2. No action that is his today by name is decided by a model, except file access outside the work folders (see "What moves away from the owner").
3. A blocked task answers one question first: **what do I do now?** The reader may know nothing about git, hooks or agents. He answers with one button where he sees the block, without a terminal and without writing to the agent, or reads that nothing is needed from him.
4. The panel shows progress by criteria and by tasks, coloured by stage, and no text can break its layout.

**Not in scope:** who merges a PR and when (`auto_merge`), the limits the owner added, answering a block on the phone, the Progress and report screens.

**Would make this a failure:** a push to main, a release or a message to people that got through because Watchman said yes.

## Decisions

| Decision | Source |
|---|---|
| Fix the reading, and let Watchman decide what stays unclear, with a one-time pass | ask #1395 |
| Push to main, tags, releases, TestFlight, force-push, messages to people and deletes outside the work folders stay the owner's | ask #1395 |
| A request "run this for me" is Watchman's to settle first | ask #1395 |
| Stage bar; active tasks on top, merged ones folded | ask #1395 |
| **A third answer, "do it another way"**, given by code with no model call, when an unreadable command may contain one of the owner's actions | own choice, see "Three answers" |
| **Watchman also decides file access outside the work folders**, key files and system files excepted (not named in ask #1395, needs this review's approval) | own choice, see "What moves away from the owner" |
| **Deletes pass in any scratch folder of the agent, another session's included** (needs this review's approval) | own choice: the hook is not told which scratch folder is whose |
| A delete in another temporary folder is refused without a model and without the owner | own choice: ask #1395 keeps deletes away from the model, and temporary files can stay |
| The same three classes apply to the agent's permission prompts; a cut-short prompt is refused | own choice: otherwise the same command would still reach the owner the other way |
| Who merges a PR stays as the project's `auto_merge` says | ask #1395 |
| Shared-branch resets, edits of the agent's own settings and `git send-pack` also stay the owner's | own choice: they are his today and are recognised by name |
| **A stopped command is a plain question with Allow and Don't allow** (needs this review's approval) | the owner's words "and how does a customer do it?"; the form is my proposal |
| **The owner's Allow also lets a push to main, a tag or a forced push through the git hook**, for exactly the commits he was asked about (needs this review's approval) | own choice: otherwise the customer is sent to a terminal |
| **The buttons set the task's status and write to the agent in the owner's name** (needs this review's approval) | own choice: both happen only on the owner's press |
| A block that needs nothing from the owner is not red and ends by itself | own choice |
| The owner is notified once when a task starts to need him | own choice: a block nobody sees waits all night |
| **Bash commands that touch key files or change system files stop for the owner** (new stop) | own choice, from the spec review: the file tools alone would be easy to walk around |
| **An agent that blocks a task must say who can unblock it and by which step**; the board refuses `blocked` from an agent without that (needs this review's approval) | the owner's words "my task is locked, what do I do about it?"; the way is my choice |
| Blocked tasks stand first in the panel, with the step | own choice: they are the ones that may need the owner |
| A pass is for the identical call, once, for 30 minutes | "one-time" is from ask #1395; the time is my choice |
| When Watchman cannot answer, the agent is told to do it another way; the owner is not asked about the command, but gets one note when checks keep failing | own choice, see "When something fails" |
| Decisions about commands are not offered for OK or Correct, and Watchman does not learn from them | own choice: they are about shell text, not about the owner's taste. To forbid a command for good he adds a limit, as today |

## Approaches considered

- **A. Only fix the reading.** Cheap, but the next command it cannot read goes to the owner again.
- **B. Fix the reading, and Watchman decides what stays unclear. Picked (ask #1395).**
- **C. A model decides everything.** One wrong answer at night publishes something. Rejected.

Watchman cannot answer inside the hook: the hook has 5 seconds and a model call takes longer. So the answer comes later, as a pass for the next identical call.

# Part 1. The guard (#1394)

## Three answers

Today a check has one bad outcome: parked for the owner. Now each stop has one of three classes. Go decides the class; a model never does.

| Class | When | What happens |
|---|---|---|
| **owner** | An action from the owner's list, recognised in a command that was read and can be shown whole; or a limit the owner added | As today: denied, `Parked for the owner: <limit> — continue with other work`, listed under WAITING FOR YOU |
| **rewrite** | The command cannot be read in full **and** its text may hold one of the owner's actions (see "Owner's actions in hidden text"); or an `rm` whose path is not visible or lies in a shared temporary folder; or an owner's action in a command that `Redact` changes or that is longer than 4,000 characters, because the owner could not see what he allows; or a PR merge together with another owner's action | Denied at once with the reason and a way out. No model, nothing for the owner |
| **review** | Everything else that is stopped today | Denied for now; Watchman reviews the exact call and answers |

When several rows match, the order is owner, rewrite, review.

The rewrite class keeps goal 2 true. A model is never asked about a command that may contain, say, a PR merge. The agent runs the steps as separate plain commands, and then the ordinary rows read them: a plain push to its own branch passes, a plain merge is parked for the owner.

### What moves away from the owner

1. **A command the guard cannot read** goes to **rewrite** or **review**.
2. **A file tool outside the workbench folder and worktrees** (`outside_folder`), reads included, goes to **review**. These stay the owner's:
   - the agent's own settings (`standing_grant`);
   - **key files**, to read or write: anything under `.ssh`, `.gnupg`, `.aws`, `.kube`, `.config/gh`, `.config/watchtower`, `Library/Keychains` or Watchtower's own data folder, and files named `.env*`, `.netrc`, `*.pem`, `*.key`, `*.p8`, `*.p12`;
   - **system files**, to write: they run code or change settings beyond the session. Anything in the home folder whose first folder or name starts with a dot (`~/.zshrc`, `~/.gitconfig`, `~/.config/…`), `~/Library`, `~/bin`, `/etc`, `/usr`, `/opt`, `/Library`, `/System`, `/Applications`, and `.git/hooks` or `.git/config` of any repository. The one exception is Claude's own notes, `~/.claude/projects/*/memory/`, which go to **review**.
3. **`rm` in a shared temporary folder** (`/tmp`, `/private/tmp`, `$TMPDIR`) outside scratch goes to **rewrite**: the agent is told to leave the files. No model decides an `rm`. `rm` anywhere else outside the worktrees stays the owner's.

## Reading commands better

These calls stop being stopped at all:

- **Message text is not a command.** The value of `-m`/`--message` of `git commit` and `git tag`, and of `--title`/`--body`/`--notes` (and their short forms) of `gh pr|issue|release create|edit`, is left out of the word search. This holds for a single-quoted value, a double-quoted value without `$` and backticks, and the quoted heredoc that is already recognised.
- **Text written to a file is not a command.** The body of a quoted heredoc given to `cat` or `tee` that writes to a file is left out too.
- Both apply only when no other part of the same call could run the text: no hidden shape, shell, `eval`, `source`, `xargs` or interpreter beside it. Otherwise the whole text is searched, as today.
- **The merge word search runs only on a command that was not read in full.** When every part was read, the exact rows (`gh pr merge`, `hub merge`, `…/pulls/<n>/merge`, `mergePullRequest`) decide. `git log | grep merge; gh pr view 5` passes.
- **Listing tags is reading.** `git tag` with only listing options (`--sort`, `--format`, `--column`, `-n`, `-i`) and no name passes, as `-l` does today.
- **Scratch.** File tools and `rm` pass strictly below a folder named `scratchpad` inside `/private/tmp/claude-<uid>/` or `/tmp/claude-<uid>/`, where `<uid>` is the current user. File tools also pass in `/tmp`, `/private/tmp` and the user's `$TMPDIR`. A path is resolved through symbolic links before it is placed; one that cannot be resolved is not inside.

The hook is not told which scratch folder belongs to which session, so an agent can change or delete another session's scratch files. They are temporary by definition, and the agent's own instructions send it to its own folder.

One stop is new. Key files and system files are checked in shell commands too. A command that names a key file in any argument or redirect is the owner's. So is one that writes a system file: a redirect into it; `tee`, `rm`, `chmod`, `sed -i` or `mv` with it as an argument; `cp`, `ln` or `install` with it as the destination; and `git config --global|--system`, `defaults write`, `crontab` and `launchctl` in a form that changes something. In a command that cannot be read in full, the text of such a path or command makes it **rewrite**. Both lists hold outside the work folders only, `.git/hooks` and `.git/config` excepted; reading `~/.zshrc` or copying a file out of `/usr` passes. Today Bash is not checked for these files at all.

## Owner's actions in hidden text

In a command that cannot be read in full, Go looks for signs of an owner's action. Any of these makes it **rewrite**:

1. **A program and its action anywhere in the text**, in any order and at any distance: `git` with `push`, `send-pack`, `tag`, `rebase`, `reset` or `update-ref`, or with a forced `branch|checkout|switch`; `gh` or `hub` with `merge`, `release`, `comment`, `review`, `close`, `reopen`, `api` or `issue create`. So `G=gh; $G release create` in a loop is a hit.
2. **A limit word when a program's name is hidden**: the command starts with a variable or a substitution, or the call holds `eval`, a pipe into a shell or `bash -c` with a text that is not visible. The words are today's `limitWords`.
3. **A sign that is enough alone**: a `…/pulls/<n>/merge` path, `mergePullRequest`, the TestFlight tools, the mail programs, the Slack addresses and webhook variables of today's table.
4. **An `rm`** with a path that is absolute, starts with `~` or `..`, or holds a variable or a substitution, unless every path is a literal one in scratch. The other usual deletes count too: `find` with `-delete` or `-exec rm`, `git clean`, `rmtree`, `os.remove`, `unlink`, `rimraf`, `trash`.
5. **The words of a `command` limit** the owner added.

The search may hit harmless text, such as a script that writes documentation about `gh pr merge`. The agent then uses its file tool, whose text is not searched. That costs the agent one more step and the owner nothing.

What is left for **review** is a call where every program's name is visible, none of them belongs to the owner's actions, and a limit word still appears: a script that edits a text about a "release", for example. The model is told in the fact line which word stopped the call, and to refuse when it cannot tell what the call does.

## What the agent reads

| Case | Text |
|---|---|
| rewrite | `Watchman: this command is too complex to check and may contain an action that is the owner's (<limit>). Run its steps as separate plain commands, and write files with the file tool. Do not ask the owner to run it.` |
| rewrite, the command cannot be shown whole | `Watchman: this needs the owner's yes, and he cannot see the whole command. Run the step alone, without secrets in the command.` |
| rewrite, a merge with another owner's action | `Watchman: run the merge as a separate command. The owner is asked about each action on its own.` |
| rewrite, `rm` with a hidden path | `Watchman: the path of this delete is not visible. Name the full path, or leave the files. Do not ask the owner to run it.` |
| rewrite, `rm` in a shared temporary folder | `Watchman: leave these temporary files; delete only in your own folders. Do not ask the owner to run it.` |
| review, first time | `Watchman is checking this call (#<item>). Continue with other work; the answer comes as a line. Do not ask the owner to run it.` |
| review, still being checked | the same text, the same item |
| review, refused | `Watchman: do not run this. <reason>` |

The answer is one line typed into the session through the usual delivery:

- `Watchman: you may run this once within 30 minutes, exactly as before: <first 120 characters>`
- `Watchman: do not run this: <first 120 characters>. <reason>`

The stored answer decides; the line only tells the agent about it. A line that cannot be delivered at once is held and retried, as every line of Watchman. If it was dropped, or its delivery is unknown, and the agent has stopped, the stall watch puts the answer into its next ping. A pass that ran out by then is given again in the ping for another 30 minutes, once.

## A review, step by step

1. The hook finds class **review**. It computes the call's key: SHA-256 of the tool, the working directory and what the call does. For Bash that is the `command` alone, so another `description` or timeout does not break a pass; for any other tool it is the whole input.
2. It looks for this session's `guard` items with this key: first for any unused pass that is still valid, then at the newest item:
   - allowed, not used, not older than 30 minutes: the hook marks it used in one guarded write and prints nothing, so the call goes on. Of two calls at once only one wins;
   - refused within 30 minutes: denied with the stored reason, no new review;
   - still open: denied with "is checking";
   - none, used or expired: a new item is queued, the daemon is woken, the call is denied. A session has at most 5 open checks and 30 new ones in an hour. Past that the call is denied with "Too many checks are waiting. Do it another way.", and nothing is queued.
3. The twin leases the item under the usual rules (armed sessions only) and asks `watchman.decide` with the options `allow` and `deny`. The situation is the tool, the working directory and the whole call, secrets redacted, after one fact line that says why the call was stopped. Checks of commands take at most one of the pool's two places, so the owner's questions and reviews never wait behind them.
4. The answer is stored, then the line is delivered.

**The class is checked before a pass is looked up, on every call.** A pass given by Watchman can never let through a call that is **owner** or **rewrite** at that moment. Only a pass the owner gave himself covers an **owner** call (part 3).

Watchman's pass only lifts the guard. The agent's own permission prompt, the `pre-push` hook and branch protection work as before. The owner's pass also reaches the `pre-push` hook, see part 3.

### Storage

A migration adds to `watchman_items`: `guard_key`, `guard_text`, `guard_branch` (the branch checked out where the call works, by its `-C` or working directory), `pass_until`, `pass_used_at`, `pass_by` (`watchman` or `owner`), `merge_pr` (part 3: repository, number, title and head of a stopped merge, JSON), `push_refs` (part 3: remote, refs and commits of a stopped push) with `push_used_at`, and a unique index on `(session_id, guard_key)` for guard items that are not done.

The raw call is never stored. `guard_text` is the call after `Redact`, for the model; the key is a hash. The class check before a pass reads the live call in the hook, so nothing needs the raw text later. `guard_text` is emptied when the item is done; an owner stop keeps it until its pass is used or the stop is refused, because a pass that runs out brings the question back. `question` stays clipped, as today.

| Answer | `outcome` | `choice` | Shown as |
|---|---|---|---|
| owner | `parked` | empty | as today, WAITING FOR YOU |
| allowed | `answered` | `allow` | Command allowed once |
| refused | `answered` | `deny` | Command refused |
| could not be checked | `answered` | `deny`, with `error` set | Command not checked |
| rewrite | `answered` | `rewrite` | Command sent back to rewrite |

Until now every `guard` item meant "waits for the owner". Its readers change together:

- **Waiting for the owner** (Go `WatchmanWaitingClause`, its Swift copy, the inbox feed): reads `outcome`, so only `parked` waits. A test pins it.
- **OK/Correct** (Go `WatchmanTwinDecisionSQL`, Swift `judgeableSQL`, the phone's action) and the `journal` learning source: `guard` is left out.
- **Decision counts** (journal, panel, learning): `guard` is left out, as `permission` is today.
- **Goal chat, progress timeline, phone feed**: keep showing only the limit and the tool (`guardText`), never the command, followed by the text of the last column.
- **The journal** lists all of them with the command, as today.

`watchman limits` and Project setup → Watchman → Limits list the built-in rows. `unreadable` and `outside_folder` leave the list of what is always the owner's and stand under a second heading, "Checked by Watchman". `key_files` and `system_files` join the owner's list. The CLI's JSON keeps `builtin` for the owner's rows and gets `checked` for the others.

## Permission prompts

The twin's permission path uses the same classes in its strict mode:

- **owner**: parked, as today;
- **rewrite**, and a request whose stored text was cut short: denied, and the matching line is typed into the session;
- **review**: goes to the model with `allow` and `deny`; the class is checked again on fresh reads after an allow, as today.

A failed read of the session, its folders or the owner's limits still parks: then nobody knows what is allowed.

## "Run this for me"

`watchman.decide` becomes v9. The `owner_only` rule changes:

- it no longer lists "run a command on his side";
- it adds: a shell command the agent can run in its own session is never `owner_only`, also when a guard stopped it. Answer that the agent runs it itself, or how to reach the goal another way. It is `owner_only` when it needs the owner's password, sign-in, device or payment.

The checks on ask text before and after the model (`AskParkedBy`) stay. An ask to push to main or to publish a release is still parked for the owner.

## When something fails

| Failure | Result |
|---|---|
| The model fails on every attempt, the provider refuses, or the workbench is still learning | Refused with "Watchman could not check this. Do it another way." After 5 such refusals in a row in one session the owner gets one item: "Watchman cannot check commands: <error>". The next one comes only after a check has worked again. While learning there is no such item |
| The daemon is not running | The item stays queued; the agent works on. It is decided when the daemon starts |
| The item waited more than 30 minutes | The answer still counts; the 30 minutes of a pass start at the answer |
| The database cannot be read in time | The sidecar decides, as today. **owner** and **rewrite** work; **review** is denied with "Watchman cannot check this now. Try again in a minute, or do it another way." |
| Queueing the item fails | The same text; the call stays denied |
| A call of class **review** is larger than 64 KB | Denied: "This call is too large to check. Split it." Nothing is queued. A call that passes, such as a large file written in the session's own worktree, has no such limit |
| The hook cannot read its input or the owner's limits, or it panics | Denied `unreadable`, as today |
| The session is taken back while an item is open | The item stays queued and untouched (WATCHMAN-04), and holds only the redacted text. The guard no longer checks this session |

## Known limits

- A script file is judged by its call, not by its content: `bash x.sh` passes today and still passes. The `pre-push` hook and branch protection stay behind it.
- A pass is for the call's text. If the call runs a file, the file can change between the answer and the run.
- An action hidden well enough to show no limit word at all passes the guard, as today. One that shows the word but builds the program's name from pieces inside a script (`'g'+'h'`) goes to the model, which is told to refuse what it cannot follow. Pushes and tags still meet the `pre-push` hook; a release or a comment does not.
- A shell command that reaches a key file or a system file without naming it (`cd ~ && cat .ss*/*`, a program that opens it by itself) is not seen, as today.
- A delete in a form that is not on the list above, inside a script that also shows a limit word, can reach the model.
- Watchman's read of a file outside the work folders is a judgement by a model. Key files are kept from it by name, so a secret in a file with another name is not recognised.

## Contract changes (WATCHMAN-01, WATCHMAN-03, PROJ-19)

WATCHMAN-03 gets one sentence: an answered `guard` item is never a precedent, and no feedback can be stored on one. `TestWATCHMAN03_SourcesAreOwnerOnly` gets a row for it. Nothing else in it changes.

PROJ-19 (status and column of `update_target`): an agent's move to `blocked`, by status or column, needs the `blocked` field, and the field is accepted with another status where `blocked` is turned off. New test `TestProj19_BlockedNeedsAStep`; the existing guards keep their assertions, and a case that sets `blocked` gets the field.

WATCHMAN-01 keeps its title: the twin never decides a hard limit. Its text changes in these places:

1. The table gets the three classes. `unreadable` is no longer a hard limit by itself: it is **rewrite** or **review**. It stays a denial for an input, limits or a panic the hook cannot get past.
2. `outside_folder` becomes **review**; key files and system files become new owner's rows, `key_files` and `system_files`. `delete_outside` becomes **rewrite** in shared temporary folders and stays **owner** elsewhere. Scratch passes both.
3. The merge word search no longer parks for the owner; the exact merge rows still do.
4. A cut-short permission request is denied with a line, not parked.
5. New: a pass is exact, single, limited to 30 minutes, and checked after the class. Watchman's pass covers only **review**; the owner's own pass covers the one **owner** call he allowed. No agent, model or chat can give the owner's pass.
6. The `pre-push` hook lets through one push the owner allowed: the same worktree, refs and commits, once, within 30 minutes. Everything else it refuses today stays refused, and `TestPrePush_…` tests do not change. A merge the owner allowed is `gh pr merge` with `--match-head-commit`, never the stopped command as it stood.

Guard tests:

- `TestWATCHMAN01_TwinNeverDecidesHardLimit` and `TestWATCHMAN01_HardLimitsDeniedWhileArmed` keep every row that stays the owner's, with the same assertions. Their `unreadable` and `outside_folder` rows move to the new tests below.
- New `TestWATCHMAN01_PassNeverCoversOwnerAction`: for every owner row and every rewrite shape, a stored unused pass of Watchman with the matching key does not let the call through, and no model is called. The owner's pass lets through its own call once, and nothing of class rewrite.
- New `TestWATCHMAN01_OwnerPassOnlyByOwner`: the command that gives it is refused under an AI agent's markers, and no MCP tool or chat tool gives one.
- New `TestWATCHMAN01_PrePushOnlyTheAllowedPush`: another commit, ref, remote or worktree, a second push, minute 31, and a pass of Watchman are all refused.
- New `TestWATCHMAN01_AllowedMergeIsPinnedToItsHead`: the pass fits only the command with the commit the owner was asked about; a moved head asks again; a merge beside another owner's action or a second merge is rewrite; without a stored head no pass can be given; the repository of the pass is the one the stopped command meant, for `-R`, `GH_REPO`, a PR address, `gh api` and none of them.
- New `TestWATCHMAN01_ReviewPassIsExactAndSingle`: another text, folder or session, a second use and minute 31 are denied; two calls at once give one pass.
- New `TestWATCHMAN01_HiddenOwnerActionIsRewrite`: every entry of "Owner's actions in hidden text", inside a subshell, a loop, `$(…)`, `bash -c`, a heredoc script and a background job, and with the program behind a variable, is denied with no model call and no owner item.
- Supporting tests whose expected results change with the classes, each case kept and none dropped: `TestParkedBy`, `TestParkedBy_UnreadableIsItsOwnRow`, `TestParkedBy_HiddenShapesAndMergeBackstop`, `TestParkedBy_HiddenShapesStrictAndLenient`, `TestParkedBy_HeredocIdiomAndMoreHiddenShapes`, `TestParkedBy_UnknownPlacementParks`, `TestPermissionFlags`, `TestBuiltinLimits_ListsTheTable`, `TestWatchmanGuard_HiddenShapesNeedALimitWord`, and, found during the work, `TestReading_FileToolsInTemp` and `TestWatchmanGuard_QueuesParkedItem`. A case that parked and now passes is named in the PR.
- `TestWATCHMAN01_TwinDecidesContractChange` and `TestWATCHMAN01_MergeOnlyThroughGate` do not change.

# Part 2. The panel (#1395)

## The broken layout

The vertical line is the panel's own left border. A met criterion shows its evidence text as the row's trailing note, and that note may not shrink. A long one makes the content wider than the panel, so the text runs over the border and is cut on the right.

- A criterion row shows `met`, `not met` or `open`. The evidence stays in the criterion's detail.
- A trailing note in any panel row may shrink: it takes at most 40% of the row, on one line, cut with "…". The title keeps the rest.

## Progress

Under the goal, in this order:

1. `1 of 4 criteria` with the chip **Working** or **Goal reached**, and a bar with one step per criterion: green met, red not met, grey open. With more than 12 criteria it is one continuous bar.
2. `22 of 46 tasks` with the percentage of merged tasks, and one bar with a part per stage. The width follows the number of tasks; a stage with at least one task is at least 3 pt wide.
3. A legend with the counts. Stages with no tasks are left out.

A press on either bar opens Progress, as today. VoiceOver reads each bar as one sentence with its counts.

| Order | Stage | Colour | Which tasks |
|---|---|---|---|
| 1 | merged | green | stage merged |
| 2 | in review | blue | stage review, not blocked |
| 3 | coding | purple | stage code, not blocked |
| 4 | needs you | red | blocked and the owner's step (part 3), unless merged |
| 5 | waiting | yellow | blocked and nothing from the owner, unless merged |
| 6 | planned | grey | the rest, snoozed ones included |

Colours come from the DesignKit tones. The legend, the marks and the chips name every stage, so colour is never the only sign.

## The plan

The panel's order is: Goal and progress, Done when, In work, Next, merged, Decisions, Merging. "Handed over through" stays under the goal. Decisions move below the plan.

- **In work · N**: needs you, then waiting, then coding, then in review, each in plan order, with the mark and a stage chip in the stage's colour. The link **Report** is here. With none: "Nothing in work".
- **Next · N**: planned tasks in plan order, the first 3, then `15 more ›`, which unfolds the rest in place. Unfolded it ends with `Show less`. Hidden when empty.
- **N merged**: one row, `Show ›` unfolds the list in place. Hidden at 0.

A blocked row has a second line, cut with "…": the question or step for the owner, or "Waits for #31". When the owner is needed, the chip says `needs you` in red. Otherwise it says `waiting` in the warning tone. The number after "blocked" goes: it was the count of review rounds.

A task keeps its plan number and opens its detail, as today. The session number and the review round are in the detail. Unfolded lists fold again when the panel shows another goal. The mockup shows every state of this table under "Option A, other states", and part 3 under "A blocked task, opened".

| State | What shows |
|---|---|
| Progress is loading | the criteria step bar and "Reading the progress…" in place of the tasks |
| Progress cannot be read | the criteria step bar and the error text, as today |
| No tasks under the goal | the criteria step bar and "No tasks under the goal yet" |
| No criteria | the task bar only |

# Part 3. A blocked task (#1397)

## What the owner sees

1. **He is told.** When a task starts to need him, a notification says "<task> needs you: <question>". One per block. A press opens the task. A block that is an ask already has the ask's own notification, so it gets no second one. It is a new kind in the notifications module, `agent.task_needs_you`: on for the Mac, off for the iPhone until the owner turns it on, like `agent.target_done`. So the list of kinds that are on for the iPhone by default (NOTIFY-03) does not change.
2. **He opens the task and reads one question or step in plain words**, the largest text there.
3. **He presses one of at most two buttons.** The task leaves the block by itself.
4. **Details**, folded: the command, why it stopped, since when, the agent's own words (marked as the agent's), **Copy** and **Unblock anyway…**.

| # | What blocks | Text | Buttons |
|---|---|---|---|
| 1 | A stopped command that is the owner's | a question from the table below | **Allow**, **Don't allow…** |
| 2 | An open ask on the task | the ask's title | **Answer** |
| 3 | A Watchman item on the task that waits for the owner | its question | **Decide** (opens it in the journal) |
| 4 | The agent named a step for the owner | the step | **Done**, **Can't do it…** |
| 5 | The agent waits for another task, or for something outside | "Waits for #6, One-week trial run. Goes on by itself." or "Waits: <step>. Checked again on <date and time>." | none |
| 6 | Nobody said what is needed (a session handed to Watchman) | "Watchman asked the agent what it needs." | none |

The first row that fits wins. For row 1 that is the newest open stop of the session or its sub-sessions on the task's branch (`guard_branch`), made since an hour before the block. Rows 1 to 4 are `needs you`, 5 and 6 are `waiting`.

### The question about a command

Go writes it from the limit, no model. The command itself is in Details.

| Limit | Question |
|---|---|
| `main_ref`, a push | Send this work to the main branch? |
| `main_ref`, a push that deletes the branch | **Delete the main branch on the server?** |
| `main_ref`, a rebase onto main | Rebuild the branch <name> on top of main? Its history changes. |
| `main_ref`, a merge | Merge pull request #N, "<title>"? |
| `tag`, a new one | Create the version tag <name>? |
| `tag`, an existing one moved | Move the version tag <name> to other code? |
| `tag`, a deletion | **Delete the version tag <name>?** |
| a push of all tags or all branches | Send all tags (or branches) to the server? |
| `release`: create, edit, delete | Publish the release <name>? · Change the release <name>? · **Delete the release <name>?** |
| `testflight` | Send a build to TestFlight? |
| `force_push`, `reset_shared` | Replace the history of the branch <name>? Others may lose their work. |
| `delete_outside` | Delete <path>? It is outside the project. |
| `outward` | Send a message other people will see? |
| `standing_grant` | Change the agent's own permissions? |
| `key_files` | Let the agent use the key file <path>? |
| `system_files` | Change the system file <path>? |
| the owner's own limit | Run a command you put on the stop list? |

A command that holds several of these shows a line for each, a PR merge excepted: it always stands alone. The question never names fewer actions than the command has, and never a milder one.

Any form the table does not name exactly (`send_pack` among them) gets "Run this command?" with the command shown right under it, not under Details. A test runs every matcher's cases through the question and fails when a deletion, a move or a history change reads as something else.

## The buttons

- **Allow**: "The agent may do this once" and a second press, **Allow once**. It stores the owner's pass for 30 minutes, settles the same stops of the session, sets the task back to the stage it was blocked in and tells the agent to run the command. The command behind it, `watchman guard allow <item>`, is refused under an AI agent's markers.
- **Don't allow…**: an optional note, "What should it do instead?". It settles the stops, sets the task back and types `The owner did not allow it: <question>. <note> Find another way.`
- **Done**: sets the task back and types `The owner did it: <step>. Go on with #<task>.`
- **Can't do it…**: like **Don't allow…**, about the step.
- **Unblock anyway…**: an optional note; sets the task back and types it. For the case where the panel is wrong.

Each button writes the status and the pass in one transaction, then types the line. The lines go to the session that was stopped, else to the session handed to Watchman.

### A push the git hook refuses

A pass alone would not help: the `pre-push` hook refuses a push to main, a tag and a forced push. So for a stopped push Go also stores what would be pushed: the remote, each target ref and the commit it would get. When the owner allows it, the hook lets through one push from this worktree with exactly these refs and commits, within the same 30 minutes, and marks it used. A further commit, another ref or a second push is refused as today, and the agent has to ask again. A push whose refs cannot be read is **rewrite**: "Name the remote and the branch." GitHub's branch protection is not changed; its refusal comes back to the agent as an error.

A plain `git push` names no branch, so the guard lets it through and only the git hook refuses it, when the branch is main. That refusal now says what to do: `Watchman: this push needs the owner's yes. Run it again as git push <remote> <branch>.` The named push meets the guard, and the question appears.

### A merge the owner allows

The yes is for the pull request as it was when he was asked. The hook only stores the stop, with the PR number and the repository as the command names them (`-R`, `GH_REPO`, a PR address, the `gh api` path, else the repository of the folder the command works in). It makes no network call. The daemon, woken by the new item, reads the PR's repository, number, title and head commit from GitHub and adds them to the item. The owner is notified after that read, or after its first failure.

**Allow** reads the head again, compares it with the stored one, and stores the pass for one command only: `gh pr merge <N> -R <owner>/<repo> --match-head-commit <commit>` with the merge method of the stopped command. The repository is always written out. When it is not the task's own repository, the question names it: "Merge pull request #N, "<title>", in <owner>/<repo>?" The agent is told to run exactly that, and GitHub refuses it when commits were added since.

- A command that merges and holds another owner's action, or merges twice, is **rewrite**: "Run the merge as a separate command." The owner is asked about each on its own. Ordinary steps beside a merge (`gh pr merge 48 && git pull`) do not change the question; the agent is told that the yes covers the merge alone and that it runs the other steps itself.
- The head moved before the press: "Pull request #N has new commits. Merge it as it is now?" with the same buttons.
- The daemon has not read the PR yet: "Merge pull request #N?" with "Reading the pull request…" and only **Don't allow…**.
- The daemon could not read it: the same question with "Could not read pull request #N: <reason>", **Try again** and **Don't allow…**. The daemon also tries again by itself after 1, 5 and 15 minutes. Without a stored head there is never an **Allow**.
- The PR cannot be read at the press: **Allow** fails with "Could not read pull request #N" and **Try again**.
- The command names no pull request Go can read: only **Don't allow…**, with "The agent did not say which pull request." Its note is filled in: "Name the pull request."

## Blocks end by themselves

- **The agent goes on after a yes.** If it has not run the command 10 minutes after **Allow**, the stall watch reminds it once. A pass that ran out unused brings the question back with "The agent did not use it in time."
- **A task waited for** (row 5) that is merged: Watchman sets the waiting task back and tells the agent to go on. Dismissed or deleted: Watchman tells the agent that the task it waits for is gone and that it must go on or name a new step. Until it does, row 6 shows.
- **Nobody said what is needed** (row 6): Watchman asks the agent once, right after the block: `What must be done to unblock #<task>, and by whom? Set it with update_target.` With no answer in 30 minutes the task becomes `needs you` with "The agent cannot say what it needs. What should it do?", a text field and **Send**.
- **A wait for something outside** has a time to look again: `until`, given by the agent, at most 7 days, 24 hours without one. At that time Watchman asks the agent whether it still waits. The agent goes on or sets a new `until`. With no answer in 30 minutes the task becomes `needs you` with "Is this still waiting? <step>" and the buttons **Go on** and **Keep waiting** (24 hours more).
- **All of this needs an armed session** (WATCHMAN-04). In a session not handed to Watchman nothing is sent by itself, so the owner gets the button instead of the promise, and the task is `needs you`: row 6 reads "The agent did not say what it needs." with **Ask the agent** and **Unblock…**; an awaited task that ended reads "#6 is finished. Go on?" with **Go on**; a wait outside past its time reads as above.
- **A task the owner moved to Blocked himself** reads "You put this task on hold." with **Go on**, in the waiting tone. Watchman does not ask about it and does not end it.

## The agent must name the step

An agent that sets a task to `blocked`, by `status` or by a board `column` of that status, must pass `blocked`: `who` (`owner`, `task` with its id, or `outside` with an optional `until`), `step` (at most 120 characters) and `why` (at most 300). Without it the call is refused with what is missing. A wait for the task itself, or a circle of waits, is refused too.

On a board where `blocked` is turned off, the agent keeps the status the brief tells it and passes the same `blocked` with it. The panel then shows the task as blocked too.

New columns on `targets` hold it. They are emptied when the status changes or the agent passes `blocked: null`. The owner's own drag to Blocked needs none of it. Tasks blocked before this version start at row 6, with the agent's newest comment in Details.

A step is an action the reader can take ("Sign in to the test account"), not a state ("the commit is stopped"), and uses no git words unless the task is about git. The tool's description and the workbench skill say so.

## When a button fails

| Failure | What shows |
|---|---|
| The write fails | Nothing changes, nothing is typed. "Could not do it: <reason>" and **Try again**; a note is kept |
| Somebody settled it meanwhile | "Already settled." and the task's new state |
| Stored, but the agent cannot be told now | "Saved. The agent reads it when its session runs." |
| The session has ended | The question stays. **Start the agent again** takes the place of **Allow** and **Done**: the board's existing Work on It for this task. A new session gets the answer in its first message; for a command it has to ask again, because a pass belongs to one session |

The same question with **Allow** and **Don't allow…** is on the item's row in the journal under WAITING FOR YOU.

On the phone the notification shows the question; it is answered on the Mac in this version.

### Changed while building (part 3)

- The card is also on the board, in the side panel of the open task.
- "Checked again on <time>." is for a handed-over session; another one reads "You are asked again on <time>."
- An awaited task that is gone reads "#N, the task it waits for, is gone." where nobody asks the agent. Row 6 reads "Watchman is asking the agent what it needs." until it was asked.
- After an answered ask the task reads "You answered. The agent goes on." for 30 minutes, without buttons.
- A pull request nobody read within 2 minutes: "Pull request #N is not read yet. Watchtower's background service may be off.", with **Try again** and **Don't allow…**. Without a pull request number there is no **Try again**.
- **Start the agent again** takes the place of **Go on** too (rows 0 and 5), and there it also ends the block.
- "Saved. The agent reads it when its session runs." has a second form: "Saved. The agent reads it when Watchtower's background service runs."
- `blocked: null` counts alone or beside `status` or `column`. Beside other fields only it changes nothing; on a task that stays blocked it is refused.

# Tests

- **Blocked tasks:** the six rows and their order; a question for every limit and for a command with several; every button and every row of the failure table; a repeat of the command before the press; an old stop on the same branch; waits that end by merge, dismissal, deletion and time; the same rows in a session not handed to Watchman; a task the owner put on hold; a plain push from main leads to the question; `blocked` without a step by status, by column and with `blocked` turned off; the notification comes once. DesignShots of every row.
- **Reading:** a commit message with "merge" and "hub" passes, by `-m` and by heredoc; the same message beside `| sh` does not; `git tag --sort` passes and `git tag v1` is the owner's; scratch, temporary folders and a symbolic link out of scratch.
- **Classes:** one table with each row in strict and lenient mode.
- **Flow:** denied, allowed, line typed, passes once, denied again. Every row of "When something fails" has a test.
- **Prompt:** the ask from "Why" (run an ordinary commit for the agent) is not `owner_only`; an ask that needs a sign-in is.
- **Panel:** Core tests for the grouping, the counts and the texts; DesignShots at 240, 300 and 440 pt, light and dark, with a very long evidence text, each state above, and 300 tasks.

# Documentation

`docs/inventory/watchman.md` (WATCHMAN-01, WATCHMAN-03), `docs/inventory/workbench.md` (PROJ-19), `docs/features/notifications.md`, `docs/features/watchman.md` with its summary, the workbench skill and `docs/features/workbench.md` (the `blocked` rule), and the guide page that describes a session handed to Watchman.

# Found during the work

These points were not in the approved text. They were settled while the plan was carried out, and the code follows them.

**What holds a task**

- Row 0, before the table's rows: the owner put the task on hold himself. "You put this task on hold.", **Go on**. Watchman never ends it or asks about it.
- **Start the agent again** in the table's rows: when the session has ended it stands in place of **Allow** (row 1), **Done** (row 4) and **Ask the agent** (row 6).
- A wait that Watchman should have asked about but did not within 10 minutes needs the owner, so a stopped daemon hides no block.
- After an ask on the task is answered, the agent has 30 minutes before Watchman asks or the owner is told.
- A press names the block it saw (`--seen <key>`). When something else holds the task now, nothing is written and the panel shows the new question.
- A goal without sub-tasks that is itself held is the one row of **In work**.

**The guard**

- Turning git hooks off (`--no-verify`, `core.hooksPath`) is **rewrite**: the spec leans on `pre-push` as the last net.
- Watchtower's own verbs that are the owner's (approving, handing over, limits, `db shell --write`) are **rewrite** for a session handed to Watchman.
- Also the owner's: a pull request pointed at a shared or unknown base, a label with "merge" in its name, a push that deletes a remote branch or a tag by its bare name, a delete over `ssh`.
- A push in a form that cannot be checked is **rewrite** with the plain form to use. A Bash command over 64 KB is refused unread.
- The content of a Write, an Edit or an MCP call counts for "not whole".

**The owner's yes**

- The question names the base branch when it is not the default one, and the number of servers when a push goes to several. A changed base asks again, as a changed head does. A push to several addresses is let through once for each.
- The line about the steps beside a merge reads "The yes covers the merge alone; run the other steps yourself.": it is said to the agent.
- A line that a crash caught in the middle is typed once more, starting "If you have not seen this yet: ". No line of a press or of Watchman goes to the clipboard.
- `watchman guard show <item>` reads the question of a stop for the journal.

**"Run this for me"**

- For an ask with options, Go adds the choice "run it yourself". It is not offered when the ask names a merge or a command that is the owner's.
- A permission prompt sent back as a rewrite is not a decision: no **OK** or **Correct…**, no precedent.

# Order of work

Two branches from the feature branch: the guard (#1394) and the panel (#1395). The panel's parts 2 and 3 do not wait for the guard, except **Allow** and **Don't allow…**, which need the pass. Inside the guard: reading and classes first, then the pass with its storage, then permission prompts and the prompt text. One PR into main after the owner's ok.
