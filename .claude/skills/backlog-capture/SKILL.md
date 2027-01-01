---
name: backlog-capture
description: Use when the owner drops a rough thought, idea, bug, or chore to save for later while working on something else — triggers like «в бэклог», «закинь находку», «запиши в беклог», «backlog this», "capture this finding". Saves it as a target in the Backlog column of the workbench board; writes no file and makes no commit.
---

# Backlog Capture (Watchtower)

Turn a raw thought, dropped in the middle of other work, into one clear target on the workbench board. The board is the only backlog: there is no `docs/backlog/` folder, so never create one.

The owner dumps, you shape. Do not start work on the finding and do not change what the session is working on.

## Steps

1. **Look for a neighbour.** Call `workbench_board`. If a target already covers the thought, add what is new to that target's intent (`update_target`, keep the old text) and stop: no duplicate.
2. **Shape the finding** in the board's language:
   - `text`: the problem or idea in one line, at most 200 characters.
   - `intent`: the type (idea, bug, chore or question); what is wrong or wanted; where (`file:line`, the branch or target you were on); what done means. End with the owner's own words, quoted.
   - `priority`: `low`, `medium` or `high`.
   Check a claimed bug with a quick look at the code only if that takes a minute; otherwise write that it was not checked.
3. **Create it** with `create_targets`, under the group target of its topic when there is one (`parent_id`).
4. **Put it in Backlog:** `update_target` with `column: "Backlog"`. If the board has no such column, leave the target in To Do.
5. **Report** in one line: the type, the title and the target's number.

## When it fails

- The `watchtower-workbench` tools are missing, or the call fails: say so and give the owner the shaped text in your reply. Do not write it to a file in the repository.
- Step 4 fails after step 3: the target exists. Say that it is in To Do, and do not create it again.

Nothing private goes into a commit or a doc because of a capture. The board is private; this repository is public.
