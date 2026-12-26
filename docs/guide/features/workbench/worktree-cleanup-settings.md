# Choose how a workbench cleans up

Each workbench decides what happens to a session's worktree after it ends, and which folders in it count as caches. This page is for anyone whose project builds into folders Watchtower does not know, or who wants cleanup switched down for one project.

## Why use it
<!-- learn: none -->

A Rust, Python or Gradle project leaves caches that cleanup used to keep forever. An agent's own output folder, such as `.derived-mobile`, kept a whole worktree on disk because git ignores it but Watchtower could not tell it from work. The **Worktrees** section of **Project setup** fixes both, per workbench.

## How it works
<!-- learn: none -->

Open **Project setup** and scroll to **Worktrees**, between **Board** and **Watchman**. It has three parts.

### After a session ends

**Clean up** has three choices. They steer only the automatic cleanup, the one that runs by itself every hour, when a session ends and when the agent of a session Watchtower put in a worktree exits.

- **Remove merged, drop caches** is the default. Merged or pushed work: the worktree goes. Otherwise its caches go when the session ends, or after 3 idle days for a locked worktree or one with no session.
- **Drop caches only**: worktrees stay, and their caches go when the session ends.
- **Leave everything**: nothing is removed on its own.

**Delete…**, closing a session from the iPhone and the **Clean Up** screen ignore the choice, so you can always remove something by hand. A worktree follows the workbench of the session that worked in it. When sessions of several workbenches did, the hourly pass takes the strictest choice, and both the hourly pass and the Clean Up sweep take the union of their cache folders. When no session is known, or a session's record or workbench is gone, more workbenches join: in the hourly pass those whose folders are in the repository, in the sweep the one you are in and those whose sessions worked in a listed worktree.

### Cache folders

A cache folder is a folder git ignores and the project can rebuild. Only the two kinds of row below are ever deleted, and only when nothing is running in the worktree. A few built-in folders (`Pods`, `.swiftpm`, and a `build` folder at a repository's root) need no row, but they only stop keeping a worktree that is removed; dropping caches frees only the enabled detected kinds found in the worktree itself, each recognised by a marker file beside it or, for the Swift and Xcode build folders, by what it holds, and the added folders, which can differ from the rows this section shows (those come from the workbench's own checkout). Two kinds of row:

- **Detected** rows come from the files your project tracks: `node_modules` beside `package.json`, `target` beside `Cargo.toml` or `pom.xml`, `.next`, `.venv`, `.pytest_cache`, `.gradle`, `build` beside a Gradle file, and the Swift and Xcode build folders. You can switch one off with its toggle; you cannot delete it. A folder of a switched-off kind counts as work again, so it keeps its worktree. The built-in folders have no toggle, so a `build` folder at a repository's root still does not keep a worktree even when the Gradle `build` kind is off.
- **Added** rows are folders you or an agent listed, such as `.derived-mobile`. Each shows who added it and when, and has a **−** button. An added path counts only at its exact spelling, capitals included, though two rows that differ only in case are one row.

Any other git-ignored folder still keeps its worktree whole: that is how `.env` files and plans stay safe. Declare the folder as a cache when it is only rebuildable output. `dist` and `out` are not detected, because they are often committed or hand-made.

### On disk

The **On disk** line reads like "14 worktrees · 9 idle · caches 31 GB of 47 GB". It counts the linked worktrees of every repository this workbench's folders are in, hand-made ones too, so a repository two workbenches share is counted in each. It shows the worktrees, the idle ones, and how much of their size the caches take. A "≥" in front means the count stopped early. APFS clones are counted in full, so a cleanup may free less than the line suggests. **Clean Up…** opens [Clean Up](worktrees-and-cleanup.md#using-it).

## Using it
<!-- learn
id: worktree-cleanup-settings-choose
title: Choose how a workbench cleans up
text: Open **Project Setup…** in a workbench's **…** menu; under **Worktrees**, pick what cleanup removes.
area: development
level: power
kind: feature
since: 0.33.0
action: nav:projects
-->

1. Open **Project setup** and find **Worktrees**.
2. Pick a choice under **Clean up**. The line under it says what it does.
3. To add a cache folder, type its path from the worktree root, like `.cache`, and press **Add** or Return.
4. To stop treating a detected kind as a cache, switch its toggle off. To remove an added folder, click **−**.

From a terminal: `watchtower workbench worktree-cleanup N` shows it; `--mode remove-merged|caches-only|leave`, `--add P`, `--remove P`, `--off K`, `--on K` change it, `--disk` counts the disk. An agent can add and remove folders too, through the workbench tool, and each change shows who made it. An agent never changes the choice, never switches a detected row, and removes only folders an agent added.

## When it's empty or wrong
<!-- learn: none -->

- **No cache folders found in this project's files.** Nothing tracked marks a known kind. Add the folder by hand if your build leaves one.
- **A folder is refused.** The message under the field says why:
  - **… is never a cache: it can hold unsaved work.** `.git`, `.env*`, `.superpowers` and `.watchtower` are never caches.
  - **git does not ignore … Only folders git ignores can be caches.** Add the folder to `.gitignore`, then add it here. **git tracks files in … Only folders git ignores can be caches.** means it holds committed files.
  - **… is already a detected cache folder.** A bare name such as `target` or `node_modules` is reserved for the detected kind, so it cannot be added. It counts as a cache only beside its marker (`Cargo.toml` or `pom.xml`, `package.json`); without one, pick another output path. If the kind was switched off, switch its toggle on.
  - **None of this workbench's folders is a git repository…** Nothing can be a cache there.
  - **git could not be asked…** Nothing was saved; try again.
  - **Give a folder inside the worktree** means an empty or absolute path, or one with "..".
- **A worktree stays after its session ended.** Its reason shows; **kept by this workbench's cleanup setting** means the choice is not **Remove merged, drop caches**.
- **A worktree with a very large cache folder stays.** Checking a huge `node_modules`, `target` or `.venv` can run past the time limit; the worktree is then kept whole, and the next pass tries again.

## Related
<!-- learn: none -->

- [Worktrees and cleanup](worktrees-and-cleanup.md): what cleanup removes and what it keeps.

For developers: [docs/features/workbench.md](../../../features/workbench.md)
