# Watchman panel: what it says is true

Design for part 5 of the Watchman manager umbrella (#3950). Open `index.html` in a browser. All data is a neutral sample.

The side panel keeps its sections, rows and links (`WatchmanSidePanel.swift`). No control and no section type is new; the one new header, "The tasks are elsewhere", uses the header and the `◈` target row that "Handed through" has today. What changes is what the rows say.

| # | State | Today | After |
|---|---|---|---|
| 1 | The tasks sit under another target | "In work · 0", no hint | a `◈` row names the target and its task count; Watchman moves it under the goal in its start turn, and the plan then fills |
| 2 | Tasks merged since the last criteria check | every criterion stays "open" until the next daily check | the criteria are judged again when the plan changes; meanwhile one note line says so |
| 3 | A session in a long tool run | Watchman calls it stalled in the chat | the task row's second line says what runs and for how long; "Stalled" appears only when the stall watch found one |
| 4 | A line Watchman sent to the agent | shown as applied while it is only queued | the task row's second line says that it waits and why, or that it failed |
| 5 | A decision the owner made in the Watchman chat | not in Decisions | a row "You: …" in Decisions and in the journal |
| 6 | The owner's rule "only I merge into main" against the project setting "everything" | the panel shows the project setting; only the instruction text holds Watchman back | the goal carries the narrower rule, the merge step obeys it, the panel shows it |

The second line of a task row is the note line that a blocked task has today (`WatchmanPanelPlan.Row.note`). A blocked task keeps its own note; the new notes appear only on rows that are not blocked. The iPhone panel gets the same texts in its existing rows.
