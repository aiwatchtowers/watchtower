# Watchman mode — mockups (target #2732), v8

View: https://claude.ai/artifact/V4WunjxKFtato8TY4y82wC (add `#light` for the light
theme), or open `index.html` here. Full-page renders: `watchman-mode-dark.png`,
`watchman-mode-light.png`. All data is synthetic.

![dark](watchman-mode-dark.png)

## What the mockups show

1. **Watchman view = a chat with Watchman plus a status panel.**
   - The chat is the main area. Watchman reports what it did and why, shows
     each real decision with OK / Correct… (the journal's actions), and answers
     questions.
     Small decisions are one-line events. The owner writes to Watchman (ask,
     correct, change the goal), never to the agent.
   - The side panel is a dense status list, one line per row: goal, criteria
     with Watchman's verdicts, the decisions Watchman took for this session
     (its journal, filtered), the plan, merging. Every row opens something: a
     criterion or a decision drills into the panel (verdict, evidence, history;
     the journal entry with OK / Correct…), a task jumps to its session or
     commit, Journal › / Report › / Project › open those screens. There is no "waiting for you" block: Watchman
     decides and the owner corrects afterwards. Hard limits (merge to main,
     messages to people, releases) still park in Inbox → Watchman as today.
2. **Strip: Watchman, then one button as wide as two.** Hand to Watchman is
   renamed Watchman; every strip button has one fixed width, so the group never
   changes width. After Hand over, Watchman and Workchat merge into one button as
   wide as the two (`◈ Watchman · 2/5 · 6 h ▾`). Its menu: Goal
   and criteria…, Instruction…, Journal, Take back. While Watchman has the
   session the pane shows only the Watchman view; Take back (toast with Undo)
   returns today's strip, the same terminal process and the same workchat.

3. **Hand-over sheet = today's sheet plus a goal and criteria.**
   - The goal and the criteria are drafted by Watchman from the target's intent
     and plan, specific to that goal. There is no built-in list. When the target
     already has them, they are filled in and Return confirms.
   - The limits box gets one line with the project's merging setting (#2730).
     The first time on a project it is a picker (I merge / Watchman into the
     umbrella, I merge into main / Watchman everything); later it is read-only
     with a link to the project settings.
4. **Following progress (section 5).** A Progress screen opened from the bar
   or Plan ›: one row per plan task with its stage (Plan · Code · Review · Gate
   · Merged, red = sent back), what it does now and for how long, the session
   doing it; below, today's timeline of what moved the goal. A task opens in
   the side panel: stage, now, review rounds, criteria it serves, changes.

5. **Goal reached (section 6).** Watchman hands the session back: today's strip
   returns, the chat ends with the final report (criteria with evidence, what
   is left for you) and Finish session / New goal….

6. **iPhone (section 7).** Seven screens: the Watchman chat with a live status
   card, Progress, a task, a criterion, the ◈ button's menu, the hand-over
   sheet, goal reached.

## Changes since v1 (owner's reviews)

- v8: Hand to Watchman renamed Watchman; fixed-width strip buttons; after
  Hand over Watchman + Workchat become one button as wide as the two.

- v7: the Watchman control is a normal strip button (no chip, no Show block in
  its menu, no terminal/workchat while handed over); Progress screens; goal
  reached hands the session back; seven iPhone screens.

- v6: no three-way switch (the app has none): Hand to Watchman → a chip; the
  chip's menu holds the modes and Take back.
- v4: the side panel is a dense list (one line per row) and every row navigates.
- v3: "Waiting for you" replaced by the decisions Watchman took.
- The chat is the main area; the status moved to a side panel.
- The hand-over starts from today's sheet.
- There are no project-wide default criteria: criteria are written for each goal.
