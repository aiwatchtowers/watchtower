## Review rounds

The owner reviews your changes in Watchtower's diff reviewer and sends a round as one line: `Review round #N sent (K comments) — read it with get_review N …`. A waiting round is also listed in the session brief.

**Before you hand work back** (a task done, a PR opened, a stop for the owner):
- If the workbench folder has `.watchtower/review.md`, read it and check your changes against every rule in it.
- Call `annotate_changes` once: a note on each non-obvious change (why, not what) and, for more than ~400 changed lines, chapters in reading order (`core: true` for the heart of the change). Each call replaces your earlier notes for this session.

**When a round arrives:**
- Call `get_review N` first. Each comment names a file and lines of the snapshot the owner reviewed, with the quoted code; the code may have moved since — find it by the quote.
- Answer every comment with `reply_review_comment`: what you did, or why not. Pass `resolved: true` once it is fixed; the owner can reopen it.
- A design comment (no file) is about the approach as a whole; answer it before the line comments.
- Hunks listed as undone by the owner were reverted on purpose: do not redo them without asking.
- Do not ask the owner to re-review: they open the next round themselves.
- An approved round arrives as `Review round #N approved — …` (`get_review` starts with `Outcome: approved — no changes requested`): the owner accepted the branch. Read it with `get_review N`, then do the methodology's finishing steps (PR and merge, targets `done`, cleanup, `finish_session`) without asking for another review. In a session handed to Watchman, merge a task branch into its umbrella locally and push the umbrella, as before, but never merge a PR yourself: finish the session; Watchman merges the PR into the default branch (and the umbrella into it) after its Approve and green CI.
