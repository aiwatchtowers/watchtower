# Stop and Clean Up on a Not fully cleaned session (target #2999)

Mockup: [index.html](index.html) · viewable: https://claude.ai/artifact/CsH3a3MxN5gRF6enkwyizB

![The six states](screen.png)

## What exists today

A deleted session whose worktree is held by a live process comes back in the finished group as "Not fully cleaned: 1 worktree — a process is running in it." Its row offers **Clean Up Again**, **Delete Anyway** and **Show in Clean Up**. None of them stops the process, so Clean Up Again fails the same way each time.

## What the mockup adds

1. **Row.** When the reason is a live process, **Stop and Clean Up…** takes the place of Clean Up Again. Other reasons keep today's buttons.
2. **Confirmation.** A sheet lists each process: name, pid, its session (or "Not a Watchtower session") and folder. If nothing runs there any more, the sheet is skipped and the cleanup runs.
3. **A session that is not finished** is never stopped. It is listed with the reason, and its worktree stays.
4. **Afterwards.** The stop is SIGTERM with up to 5 seconds to exit, never SIGKILL. Then the usual cleanup runs. A process that did not exit is named on the row.
5. **The other rows** (added with the spec, after ask #2923). Programs a process started, a worktree that will stay anyway, a leftover shell whose owner is unknown, each other reason not to stop, and the scroll after six rows. The title counts every process that gets a signal. The spec also sends a shell SIGHUP together with SIGTERM.
6. **Nothing to stop** (added with the spec). The sheet explains why, and its button is off.

## Not in it

- The automatic cleanup still never stops a process it does not stop today.
- Uncommitted and unpushed work is kept, as today.
- No such button on the Clean Up screen.

## Decisions

- Build the button, with a confirmation first: ask #2922.
