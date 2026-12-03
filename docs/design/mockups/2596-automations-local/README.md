# Agent Settings — "Automations" section (#2596)

Text mockup of the new section on the Agent Settings screen, below "Folder rules". One row per bench folder, the main folder (`acme-app`) first, marked as where new automations are saved. Fixture data only. The light/dark shots come from `DesignShotCatalog` (`AgentSettingsShotFixtures`) in the Desktop task and are attached to the PR.

```
Automations
┌──────────────────────────────────────────────────────────────────────┐
│ acme-app              [ In Git | Only on This Mac ]                  │
│   New automations are saved here.                                    │
│   Recipes stay on this Mac: git ignores .watchtower/automations/.    │
│   Applies to every checkout of this repository on this Mac,          │
│   session worktrees included.                                        │
│   These recipes are still in git:                                    │
│     .watchtower/automations/release.md                               │
│     .watchtower/automations/triage.md                                │
│                                            [ Remove from Git… ]      │
│                                                                      │
│ acme-docs             [ In Git | Only on This Mac ]                  │
│   Recipes are committed with the repository.                         │
│                                                                      │
│ notes                 Not a git repository                           │
└──────────────────────────────────────────────────────────────────────┘
Footer: Only on This Mac writes one line into .git/info/exclude; nothing is
written into the repository.
```

After **Remove from Git…** and its confirmation:

```
│ acme-app              [ In Git | Only on This Mac ]                  │
│   Removal staged. Commit it yourself to finish.                      │
```

Ignored by a rule that is not Watchtower's (picker disabled):

```
│ acme-app              [ In Git | Only on This Mac ]  (disabled)       │
│   Git already ignores it: .gitignore:12 .watchtower/                 │
```

Our line present but a negation un-ignores it:

```
│ acme-app              [ In Git | Only on This Mac ]                  │
│   Not ignored: .gitignore:3 !.watchtower/automations/ wins over      │
│   Watchtower's line. Recipes still go to git.                        │
```
