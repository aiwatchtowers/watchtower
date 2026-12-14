# Choose how a workbench cleans up

Each workbench decides what happens to a session's worktree after it ends, and which folders in it count as caches. This page is for anyone whose project builds into folders Watchtower does not know, or who wants cleanup switched down for one project.

## Why use it

A Rust, Python or Gradle project leaves caches that cleanup used to keep forever. An agent's own output folder, such as `.derived-mobile`, kept a whole worktree on disk because git ignores it but Watchtower could not tell it from work. The **Worktrees** section of **Project setup** fixes both, per workbench.

## How it works

Open **Project setup** and scroll to **Worktrees**, between **Board** and **Watchman**. It has three parts.

### After a session ends

**Clean up** has three choices. They steer only the automatic cleanup, the one that runs by itself every hour and when a session ends.

- **Remove merged, drop caches** is the default. Merged or pushed work: the worktree goes. Otherwise its caches go when the session ends, or after 3 idle days for a locked worktree or one with no session.
- **Drop caches only**: worktrees stay, and their caches go when the session ends.
- **Leave everything**: nothing is removed on its own.

**Delete…**, closing a session from the iPhone and the **Clean Up** screen ignore the choice, so you can always remove something by hand. A worktree that a session made follows that session's workbench. A worktree no session made follows the strictest choice among the workbenches whose folders are in its repository.

### Cache folders

A cache folder is a folder git ignores and the project can rebuild. Only these are ever deleted, and only when nothing is running in the worktree. Two kinds of row:

- **Detected** rows come from the files your project tracks: `node_modules` beside `package.json`, `target` beside `Cargo.toml` or `pom.xml`, `.next`, `.venv`, `.pytest_cache`, `.gradle`, `build` beside a Gradle file, and the Swift and Xcode build folders. You can switch one off with its toggle; you cannot delete it. A folder of a switched-off kind counts as work again, so it keeps its worktree.
- **Added** rows are folders you or an agent listed, such as `.derived-mobile`. Each shows who added it and when, and has a **−** button.

Any other git-ignored folder still keeps its worktree whole: that is how `.env` files and plans stay safe. Declare the folder as a cache when it is only rebuildable output. `dist` and `out` are not detected, because they are often committed or hand-made.

### On disk

The **On disk** line reads like "14 worktrees · 9 idle · caches 31 GB of 47 GB". It counts this workbench's worktrees, the idle ones, and how much of their size the caches take. A "≥" in front means the count stopped early. APFS clones are counted in full, so a cleanup may free less than the line suggests. **Clean Up…** opens the [Clean Up screen](worktrees-and-cleanup.md#using-it).

## Using it

1. Open **Project setup** and find **Worktrees**.
2. Pick a choice under **Clean up**. The line under it says what it does.
3. To add a cache folder, type its path from the worktree root, like `.cache`, and press **Add** or Return.
4. To stop treating a detected kind as a cache, switch its toggle off. To remove an added folder, click **−**.

An agent can add and remove folders too, through the workbench tool, and each change shows who made it. An agent never changes the choice, never switches a detected row, and removes only folders an agent added.

## When it's empty or wrong

- **No cache folders found in this project's files.** Nothing tracked marks a known kind. Add the folder by hand if your build leaves one.
- **A folder is refused.** The message under the field says why:
  - **… is never a cache: it can hold unsaved work.** `.git`, `.env*`, `.superpowers` and `.watchtower` are never caches.
  - **git does not ignore …** Add it to `.gitignore` first. **git tracks files in …** means it holds committed files; only folders git ignores can be caches.
  - **… is already a detected cache folder.** Switch its toggle on instead.
  - **None of this workbench's folders is a git repository…** Nothing can be a cache there.
  - **git could not be asked…** Nothing was saved; try again.
  - **Give a folder inside the worktree** means an empty or absolute path, or one with "..".
- **A worktree stays after its session ended.** Its reason shows; **kept by this workbench's cleanup setting** means the choice is not **Remove merged, drop caches**.
- **A large `node_modules` is never cleared.** A very large folder can run past the time limit; the worktree is then kept.

## Related

- [Worktrees and cleanup](worktrees-and-cleanup.md): what cleanup removes and what it keeps.

For developers: [docs/features/workbench.md](../../../features/workbench.md)
