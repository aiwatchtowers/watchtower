# Watchman panel: what it says is true

Design for part 5 of the Watchman manager umbrella (#3950). Open `index.html` in a browser. All data is a neutral sample.

The side panel keeps its sections, rows and links (`WatchmanSidePanel.swift`), minus one: the criteria count and its step bar leave the top of the panel (`WatchmanProgressBars`), and the count moves into the "Done when" header. No control and no section type is new; the one new header, "The tasks are elsewhere", uses the header and the `◈` target row that "Handed through" has today. What changes is what the rows say.

| # | State | Today | After |
|---|---|---|---|
| 1 | The tasks sit under another target | "In work · 0", no hint | a `◈` row names the target and its task count; Watchman moves it under the goal in its start turn, and the plan then fills |
| 2 | Done when shown as progress | "0 of 3 criteria" with its own bar is the panel's first number, so 7 merged tasks of 10 look like no progress | tasks are the progress (the one bar at the top). Done when is the acceptance list: its header carries the count, an open line says how many of its tasks are merged and which it waits for |
| 2a | A criterion no evidence can settle | stays "open" for ever | marked for rewriting when the goal is written; Watchman proposes a checkable wording. No "met" button for the owner: the judge stays the only writer of verdicts |
| 2b | Tasks merged since the last check | verdicts lag | the criteria are judged again when the plan changes or a task merges; only a changed verdict is logged |
| 3 | A session in a long tool run | Watchman calls it stalled in the chat | the task row's second line says what runs and for how long; "Stalled" appears only when the stall watch found one |
| 4 | A line Watchman sent to the agent | shown as applied while it is only queued | the task row's second line says that it waits and why, or that it failed |
| 5 | A decision the owner made in the Watchman chat | not in Decisions | a row "You: …" in Decisions and in the journal |
| 6 | The owner's rule "only I merge into main" against the project setting "everything" | the panel shows the project setting; only the instruction text holds Watchman back | the goal carries the narrower rule, the merge step obeys it, the panel shows it |
| 7 | The session's Watchman button (`WatchmanArmingCopy.stripGoal`) | "Watchman · 0/3 · 10 h": the criteria count | "Watchman · 7/10 tasks · 10 h": merged tasks of the plan; no tasks yet shows only the time; a reached goal says so |
| 8 | The counters line of Progress and the iPhone's Watchman screen | the criteria count comes first | tasks come first; the criteria count stays only beside "Done when" |

The second line of a task row is the note line that a blocked task has today (`WatchmanPanelPlan.Row.note`). A blocked task keeps its own note; the new notes appear only on rows that are not blocked. The iPhone panel gets the same texts in its existing rows.

## Round 4 (spec review, ask #3403)

- State 6: the Merging row is a menu with the modes the project allows; the owner's choice is the rule the merge step obeys.
- "Being checked now" is shown only until the judge ran; after that the line reads "Not shown yet: " and the judge's reason.
- All tasks merged and one criterion needs a rewrite: the top line says so.
- A tool call open for 2 h: one card to the owner, no restart.
- iPhone: the Progress screen and the list row with the same facts and no controls.

## Round 5 (spec review, ask #3408)

- States 2a, 2b and 8 carry their numbers.
- iPhone: the Watchman block of a session counts tasks and draws the bar of tasks; the top line when a rewrite holds the goal.

## Round 6 (plan review, ask #3412)

State 9 added: the chat card of a `watchman_agent_line` action shows the line's state ("waiting: …", "delivered 12:31", "not delivered: …") where it shows "applied" today. The card itself is the existing one; the status text and the icon change: an arrow while the line waits, a check once it arrived, the failure icon when it did not (spec 5.2, "Chat card"). Two texts differ from the picture: every `agent_busy` hold reads "the agent is busy" (states 4 and 9 draw "the agent is in a long run"), and a session that is not running reads "the session is not running" ("closed" stays for one that is gone).
