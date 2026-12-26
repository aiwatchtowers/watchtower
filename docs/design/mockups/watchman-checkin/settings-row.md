# Watchman check-in — the project setting row

Drawn from the real views: the Mac's `WatchmanProjectSettingsSection` (`WatchmanSetupRow` with a caption and a menu,
the shape of the "Who merges" row) and the phone's `WatchmanSettingsView` (a picker under its own section label, the
shape of `WatchmanMergePicker`). One new row, placed right after "Who merges"; nothing else on either screen moves.

## Mac — Workbench settings → Watchman

```
┌ Watchman ──────────────────────────────────────────────────────────────┐
│ Who approves         …                                     [ … ]       │
│ Who merges           Off · Tasks into the umbrella · All   [ All ▾ ]   │
│                      Off: Watchman does not merge and asks …           │
│ Progress report      While a goal is handed over, Watchman  [ 2 h ▾ ]  │   ← new
│                      checks the plan and writes a short report         │
│                      in the goal chat.                                 │
│ Goal                 …                                     [ Edit ]    │
└────────────────────────────────────────────────────────────────────────┘
   menu: Off · Every hour · Every 2 h · Every 3 h · Every 4 h · Every 6 h
```

A save failure shows the same `WatchmanErrorLine` under the caption as "Who merges" does.

## iPhone — Workbench → Watchman settings

```
WHO MERGES
[ Off | Umbrella | All ]
PROGRESS REPORT                                  ← new
[ Every 2 h                                 ▸ ]  (menu picker, same six values)
While a goal is handed over, Watchman checks the plan and writes a short report in the goal chat.
GOAL
…
```

## Goal chat

No new element. Watchman's report is an ordinary Watchman message (header "Watchman · 14:05"). The row that
starts the check-in is not shown on either device.
