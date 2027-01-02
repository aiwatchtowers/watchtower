# Diff reviewer: Undo, the agent's side and the Reviewer chat

How a round reaches the agent and comes back, how the owner takes a hunk back, where the review lenses live, and the independent Reviewer chat beside the diff. Part of [diff-reviewer.md](diff-reviewer.md).

## Undo one hunk

`workbench review revert-hunk` (`reviewdiff.Repo.RevertHunk`). REVIEW-01 and REVIEW-02 in the [inventory](../inventory/review.md) hold the checks, their order and the refusal texts.

- It runs from the repository top (`git rev-parse --show-toplevel`): a round's paths are top-relative and a workbench may be a subfolder.
- It works on raw content, because filter drivers are blanked; it is not LFS-aware.
- `--since` takes the hunk from the Since view.
- Each undone hunk is a row in `review_reverts`, unique per `(round_id, hunk_id)`. The Desktop lists them under **Undone**, and `get_review` tells the agent not to redo them without asking.

## The agent's tools

All three belong to the workbench surface (DEV-06). The two that write are `AccessWrite`, applied at once and audited.

- **`get_review`** (`internal/tools/workbench_review.go`): a sent round's comments with quote, body, lens and where each was carried from; the outcome; the place (`source`, `branch`); the undone hunks. It marks the round `delivered` after the comments were read; this one write is not audited (an AGENT-06 exception). Open rounds, drafts and other workbenches' rounds are not readable.
- **`annotate_changes`** (`workbench_review_annotate.go`): at most 40 line notes and 20 chapters. Every note must name a text file of the current changes and lines that exist. Each call replaces the session's earlier notes and chapters (`review_notes`), whatever round they were made for.
- **`reply_review_comment`** (`workbench_review_reply.go`): a reply, and `resolved`. Only a comment of a sent or delivered round. The open carried copy in the same session follows in the same transaction (REVIEW-03).
- On a branch-tip place, notes are checked against the tip's tree. A file that exists only in the folder is refused and the refusal names the branch.
- The Desktop places a note by its stored lines on the same tree, else by its quote (`ReviewNotePlacement`). In the walkthrough, notes of files that are not selected show their stored lines.
- The `watchtower-workbench` skill (`internal/devpack`) teaches the agent this loop.

## Lenses (`internal/reviewdiff/lenses.go`, `lenses.md`)

- Built in: `correctness`, `tests`, `security`, `simplicity`, `house_rules`. A lens id is the lowercased name with every other character run turned into `_`. `intent` is reserved for Wrap-up.
- The workbench folder adds its own in `.watchtower/review.md`: `## <name>` extends a built-in or adds a lens, `- <question>` adds a question. Other lines, a name without a Latin letter or digit, and `intent` are skipped with a note.
- It is read from the **workbench folder** (`projects.folder_path`), not the session's worktree.
- Read rules: `.watchtower` must be a real directory; the file a regular one, opened with `O_NOFOLLOW` and `O_NONBLOCK`, checked again with `fstat`, at most 65,536 bytes. Any refusal gives the built-in lenses and one note; a missing file gives no note.
- A lens labels comments and proposed rules. The pane has no per-chapter checklist and no lens picker; the AI overview does not use lenses.

## Find repeats (`workbench review lessons propose|accept|dismiss`)

- Input: the owner's comments of the newest 20 sent or delivered rounds, without carried copies and without comments that a decided lesson already cites. Fewer than two comments call no model.
- A lesson needs two different source comments from the input. An unknown lens becomes `house_rules`. A reply without a `lessons` list is an error and the earlier proposals stay; an empty list is an answer.
- `propose` replaces the `proposed` rows of `review_lessons` and keeps the decided ones. The command has 5 min (`reviewAIBudget`).
- **Accept** moves the row from `proposed` to `accepted` first, then writes the rule with `reviewdiff.AppendLessonRule`, the file's only writer. So a second Accept never writes a second copy. When the write fails, the row goes back to `proposed`.
- All three verbs refuse under an agent marker.

## The Reviewer chat

The chat panel beside the diff switches between **Author** (the session's Workchat) and **Reviewer**, an independent reader that did not write the code. The side is stored per workbench. Code: `ReviewerSurface`, `ReviewerMapBrief`, `ReviewerCenter`.

- A tool-mode chat on the `main` surface ([chat-workbench-parity.md](chat-workbench-parity.md)), ledger purpose `review.reviewer`. Each turn carries the branch map (at most 6,000 characters) and the question.
- **Folder:** `ai query --read-folder-round <round>` reads the round's recorded `folder_root`, with symlinks resolved, and refuses an unknown round or a missing folder. Do not widen `--read-folder` instead: it takes workbench folders only.
- **Providers** (`read_folder`): Claude has file tools, Codex a read-only sandbox, OpenCode, Antigravity and Copilot Watchtower's folder tools. Ollama reads nothing and answers from the map. On every one but Claude, a turn that reads the folder has no write tools and no Quick Connections (`ChatSurfaceSpec.turnToolMode`).
- **Threads:** one per branch for its lifetime, in `review_reviewer_threads` with the key workbench, workbench folder and branch; written by Go's `chat.reviewer_thread`. A detached HEAD uses `session:<id>`. A trigger deletes the conversation with the row. A renamed branch starts a new thread.
- Reviewer threads are not mined for ideas and are not in the knowledge index.
- **Send to author** (`ReviewerCenter.send`) writes one design comment in the open round and nothing else. `ReviewQueries.requireOpenRound` refuses a round that was sent meanwhile. Once the comment is written, a failed reload is shown but is not reported as a failed send, so nobody sends it twice. The **Sent** line is kept in memory only.
- On a branch-tip round the folder is on another branch. The panel and the system prompt say so; Codex reads the tip with `git show <tree>:<path>`, the other providers see the folder's version of a file.

## Tests

- `internal/reviewdiff` (`revert_test.go`, `lessonfile_test.go`), `internal/tools` (`workbench_review_*_test.go`), `cmd` (`-run WorkbenchReview`).
- Guards of REVIEW-01 to REVIEW-03 are listed in the inventory.
