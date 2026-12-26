# Worktree cleanup — Project setup setting (target #2987)

Mockup: [index.html](index.html) · published: https://claude.ai/artifact/PHfQzP6VunaPyTWbHWDWaS

## What exists today

The hourly cleanup (`internal/sessioncleanup`, #2131/#2402) already removes merged worktrees and drops the builds of idle kept ones. Its cache list is fixed in code: `.build`, `node_modules`, `DerivedData` (found by its contents), `Pods`, `.swiftpm`, a root `build/`. A Rust (`target`), Python (`.venv`), Gradle (`.gradle`) or Next (`.next`) project keeps its caches forever, and any other git-ignored folder (`.derived-mobile`, lane logs) keeps the whole worktree.

## What the mockup adds

A **Worktrees** heading in Project setup, after Board, before Watchman:

1. **After a session ends → Clean up**: `Remove merged, drop caches` (today's behaviour, default) · `Drop caches only` · `Leave everything`.
2. **Cache folders**:
   - *detected* rows from marker files in the folder (Package.swift → `.build`, package.json → `node_modules`, Cargo.toml → `target`, pyproject.toml → `.venv`/`.pytest_cache`, Gradle → `.gradle`/`build`, DerivedData by content). They can be switched off, not deleted;
   - added rows, by you or by an agent through the workbench tool, each with who added it and when; removable.
   - An added folder must be git-ignored and inside the worktree. Otherwise it is refused, with the same text for you and for the agent.
3. **On disk**: this workbench's worktrees, idle count, caches vs total size, and a **Clean Up…** button that opens the existing Clean Up screen.

## Not in it

- No per-session setting, no schedule picker. The pass stays hourly.
- No size threshold or alert yet ("disk over 90%" stays a separate target).
- An agent cannot change the **Clean up** choice, only the folder list.
