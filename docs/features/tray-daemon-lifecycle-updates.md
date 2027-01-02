# App updates

`UpdateService` finds, announces and installs a new version, shows release notes, and enforces a minimum version. Part of [tray-daemon-lifecycle.md](tray-daemon-lifecycle.md). User view: [Menu bar and updates](../guide/features/menu-bar-and-updates.md).

## Finding a version

- The public channel is GitHub's releases API without sign-in (60 requests an hour for one address), so the app checks at launch and every 6 h (`UpdateService.checkInterval`). A build that is not the public flavor has the `.disabled` channel and runs no loop.
- A new version is announced once (`lastAnnouncedUpdateVersion`) and its **Software Update** window opens once (`lastPresentedUpdateVersion`). The two memos are separate. The window waits while `isBusy()` (a recording or transcription) and until a scene has wired `presentUpdateWindow`; the next check tries again. A manual check only marks the version as seen.

## Installing

- All steps run inside the app: download next to the bundle, check the signature against the running app's Team ID, stop the daemon (bounded), swap with `FileManager.replaceItemAt`, quit. A detached waiter then only runs `open`.
- Do not move the swap into a script that runs after the app exits: macOS App Management blocks it with a permission prompt.
- The waiter retries `open` up to 10 times, 0.5 s apart, because LaunchServices lists the exited process for a moment and `open` then fails with -600.
- The quit is posted to the main run loop (`UpdateService.performOnRunLoop`), never called inside a MainActor task. `NSApp.terminate` there blocks the main queue and the app hangs on "Restarting…".
- A translocated app is resolved to the owner's copy first (`SecTranslocateCreateOriginalPathForURL`, looked up with `dlsym`).

## Release notes

- The notes are the body of the GitHub release.
- After an update each background pass runs `showWhatsNewIfUpdated`: on the first launch of a newer version (`lastLaunchedAppVersion`) it opens the window on that version's notes. Without the memo only a version this app had offered counts, so a fresh install shows nothing. The memo is written once the notes were shown or there is nothing to show; offline or busy, the next pass tries again. A newer offer wins the window.
- **About Watchtower** (`AboutPanel`) links the repository and this release (`ReleaseLinks`).

## Required updates

- A release can require a minimum version, for a server-side change that every user must be past. The marker is a line in its notes: `<!-- min_version: X.Y.Z -->`. The app strips it from the notes it shows. How to set it: `.claude/commands/release.md`.
- Accepted: one to three numeric parts, with an optional `v`. A malformed value, or one that the offered release does not meet, requires nothing and is logged (`minVersionVerdict`).
- The minimum is read again from every successful check, so **each later release must repeat the marker** while it should hold. An up-to-date answer lifts it, a failed check keeps it. It is in memory only: offline at launch nothing is required.
- While required, the window opens at every check, has no **Later** or **Close**, and its close button is off (`WindowCloseLock`). It never opens over a busy recorder. **Quit Watchtower** stays.
- At **Ready to install** a check reads only the minimum (`refreshRequirementOnly`) and keeps the download, unless the download no longer meets the minimum.

## Tests

`UpdateServiceTests`, `UpdateWindowCopyTests`.
