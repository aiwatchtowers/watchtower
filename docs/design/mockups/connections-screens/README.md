# Connections screens — mockups

Spec: `docs/superpowers/specs/2026-12-01-connections-screens-jira-fields-design.md`. Sample data only (`acme`, `example`).

## Jira — page picker (KitSegmentedPicker)

```
┌ Connections ────────────────┬──────────────────────────────────────────────────────┐
│ ‹ All Connections           │ Jira                                                 │
│                             │ [ Accounts | Boards | People | Sync ]                │
│ SOURCES                     │ ──────────────────────────────────────────────────── │
│   Slack                     │  (the selected page's content)                       │
│ ▸ Jira                      │                                                      │
│   Google                    │                                                      │
│   Linear                    │                                                      │
│ TOOLS FOR AI                │                                                      │
│   Quick Connections         │                                                      │
└─────────────────────────────┴──────────────────────────────────────────────────────┘
```

Before a site is connected: no picker, the Accounts content only.

## Jira — Boards page

```
 Jira
 [ Accounts | Boards | People | Sync ]

 🔍 Search boards or project keys        [ All | Selected ]   Site: [ All sites ▾ ]

 ☑ ACME Platform         PLAT   acme.atlassian.net    1,204 issues   Analyzed   ›
 ☑ ACME Mobile           MOB    acme.atlassian.net      388 issues   Analyzed   ›
 ☐ Example Support       SUP    example.atlassian.net    —            Not analyzed
 ☐ Example Web           WEB    example.atlassian.net    —            Not analyzed
 …
```

Selected boards come first, then by name. The site column shows only with **All sites**.

Typing with no match:

```
 🔍 zzz                                   [ All | Selected ]   Site: [ All sites ▾ ]

            No boards match "zzz".   [ Clear ]
```

A board's row › opens its profile in place, with **‹ Boards** to go back.

## Jira — adding an account (board choice)

```
 Choose boards to sync
 🔍 Search boards or project keys        [ All | Selected ]

 ☑ ACME Platform   PLAT
 ☐ ACME Mobile     MOB
 …
                                              [ Cancel ]  [ Sync 1 board ]
```

## Slack — page picker

```
 Slack
 ⚠ Shared app retiring …                       (banner stays above the picker)
 [ Workspaces | Reaction commands ]
 ────────────────────────────────────────────────
  Slack mode · setup rows · connect section · Slack Workspaces · legacy block
```
