# Self-hosted CI on the owner's Mac

When the owner's Mac is online, the Go jobs, the linters, the Kit tests and
the checks run on it; when it is offline, CI runs on GitHub-hosted runners
exactly as before. Nothing else changes for contributors.

## How it works

- The `gate` job in `.github/workflows/ci.yml` runs `scripts/ci-pick-runner.sh`
  (tests: `scripts/tests/test-ci-pick-runner.sh`). It lists the repository's
  runners and its organization's (*Organization runners* below) with the
  `RUNNER_STATUS_TOKEN` secret and outputs each job class's
  `runs-on`: `linux` and `macos` → `[self-hosted, wt-general]` while a
  `wt-general` runner is online, else `ubuntu-24.04` / `macos-26`;
  `swifttest` (Swift Test) → `[self-hosted, wt-swift]` while `wt-swift` is
  online, else `macos-26`. `.github/workflows/release.yml`'s `pick-runner`
  job runs the same script for the tag gate's Swift Test, which then queues
  for `wt-swift` behind ci.yml's run of the same commit.
- **Swift Test on the Mac** runs on the one `wt-swift` runner, so its
  checkout keeps `WatchtowerDesktop/.build` warm between runs (no cache
  restore or save; only a top-level change in a module rebuilds much), with
  six test lanes. One runner on purpose: eight runners would keep eight cold
  ~11 GB builds, and two Swift builds at once would take every core from the
  other jobs. Concurrent runs' Swift Tests queue for it. The job sets
  `WATCHTOWER_CI_NO_WINDOW_SERVER=1`: the four classes that need a window
  server (`OwnerAskKeysTests`, `SessionsPanelKeyViewTests`,
  `WorkbenchBackSwipeTests`, `ChatSelectionQuoteTrackerTests`) skip there when none is reachable
  (`WindowServerTestGate`: the variable AND no CGSession — a dev machine or
  a cloud runner never skips them). **Swift UI Tests** runs those four on
  `macos-26` after every push to main, nightly and on `workflow_dispatch`
  (not on pull requests).
- Some jobs always run in the cloud:
  - **Mobile App** (`macos-26`; on a pull request only when the gate's
    `mobile` filter matches, always on a push): a simulator needs a window
    server (see *Why not Swift Test* below);
  - **Swift UI Tests** (`macos-26`, above);
  - **Go Test (race 1..3/3)** (`ubuntu-24.04`, nightly on main and on
    `workflow_dispatch` only): three race shards beside the other jobs and
    the owner's own work oversubscribed the Mac, and timing-bound tests
    failed;
  - the Dedupe gate, Go Build (Linux) and Prune SPM build cache (ubuntu).
- The Mac is picked only for a push, a `workflow_dispatch`, or a pull request
  whose branch lives in this repository. A fork PR, a missing secret, an API
  error or a timeout keeps everything in the cloud.
- On the Mac the jobs run as a separate standard macOS user, `ci`, so a
  branch's code cannot reach the owner's Keychain, `~/.config/watchtower` or
  the live database. Five general runners (`actions-runner-general-1..5`
  in `ci`'s home, named `wt-mac-general-N`, label `wt-general`) and one
  `wt-mac-swift` (`actions-runner-swift`, label `wt-swift`), each a
  LaunchAgent that `ci`'s login loads into its Aqua (GUI) session.
- Where a job differs on the Mac it checks `runner.environment`: no
  `apt-get`, no `setup-xcode` (the runners' `.env` sets `DEVELOPER_DIR`),
  no setup-go / golangci-lint caches (the `ci` user's own caches persist),
  Go Lint's timeout is 10 minutes instead of 5, and Go Test's three
  shards run with `GOMAXPROCS=4` each (`go test -p` follows it; about 5
  busy cores a shard), leaving the rest to the jobs beside them and to the
  owner.

## Why not Swift Test

Measured on 2026-11-10 (runs 42908094668 and two probe runs): a process the
runners start has no window server connection — `CGSessionCopyCurrentDictionary`
returns nothing, a new `NSWindow` gets window number 0, so an `NSEvent` made
for it has no window, and no window becomes key. Swift Test's mouse and
keyboard tests (`OwnerAskKeysTests`, `SessionsPanelKeyViewTests`,
`WorkbenchBackSwipeTests`) fail on their first assertion, and a simulator
stays at "Waiting on System App" for ten minutes with the CPU idle. The
runners run while `ci` is switched out (Fast User Switching) and were
started by the setup script's `launchctl bootstrap`; which of the two cuts
them off is not settled. If a later setup gives them a window server, the
probe is: build a window, post a mouse event with its `windowNumber`, and
check `event.window` is that window.

Measured again on 2026-11-18 (PR #750's run 44402149563), with `ci` logged in
at the console (switched out), the runners running in its session: on both
`wt-general` and `wt-swift`, no CGSession, window number 0, the event finds no
window, and a new simulator sat at "Waiting on Data Migration" for the
probe's five minutes (`simctl bootstatus` timed out). Fast User Switching
with `ci` in the background is not enough: a job that needs a window server
or a simulator (Swift Test, Mobile App) needs runners that run inside `ci`'s
Aqua GUI session, which these do not (`cgsession=false`).

The likely cause (2026-11-19): the runner's own `svc.sh` template sets
`SessionCreate`, which starts the job in a new security session cut off from
the window server, and the setup script started the runners with `sudo
launchctl bootstrap gui/<uid>` rather than letting `ci`'s login load them.
The setup script now drops `SessionCreate`, sets `LimitLoadToSessionType` =
`Aqua` and `RunAtLoad`, and starts nothing itself: rerun it, then log `ci`
out and in (*One-time setup*, step 3). Until a run proves a window server
there, Swift Test skips the four classes on the Mac and Swift UI Tests
covers them; Mobile App stays in the cloud.

## One-time setup (owner)

1. **Close your home folder to other users** (the setup script refuses to go
   on otherwise):

   ```sh
   chmod 700 "$HOME"
   ```

2. **Create the runners** (asks for your sudo password and, the first time,
   a password for the new `ci` user):

   ```sh
   scripts/ci-runner/setup-mac-runner.sh
   ```

   It creates the standard user `ci`, installs swiftlint with Homebrew if it
   is missing, accepts the Xcode license (`/Applications/Xcode.app`; another
   one with `--xcode <path>`), downloads actions/runner (pinned version,
   checksum checked), registers the six runners and installs their
   LaunchAgents (in `~ci/Library/LaunchAgents`, loaded only by `ci`'s login,
   into its Aqua session). Your own `xcode-select` choice is not touched: the
   runners use `DEVELOPER_DIR`. Running it again is safe; it removes every
   other runner folder in `ci`'s home (`ci` is for these runners only), so
   run it while no job is running. It never starts or restarts a runner:
   after running it again, log `ci` out and in (step 3).

3. **Log in as `ci` once and leave it logged in.** Turn on Fast User
   Switching (System Settings → Control Center → Fast User Switching), pick
   `ci` from the menu bar, log in, then switch back to your account — do not
   log out of `ci`. The runners start at that login. After a reboot they stay
   offline (CI goes to the cloud) until `ci` logs in again. **After running
   the setup script again** (for example to pick up the Aqua LaunchAgents of
   2026-11-19): while no job runs, switch to `ci`, log it out (Apple menu →
   Log Out), log in as `ci` again, then switch back to your account.

4. **Keep the Mac awake on power:**

   ```sh
   sudo pmset -c sleep 0
   ```

   A Mac that sleeps between the gate's pick and the job's start leaves the
   job queued (GitHub drops it after 24 h): wake the Mac, or cancel and
   re-run the workflow, which picks again.

5. **Create the token the picker reads.** A fine-grained personal access
   token: resource owner `aiwatchtowers`, repository access *Only select
   repositories* → `watchtower`, repository permission **Administration:
   Read-only** (GITHUB_TOKEN cannot list runners). For organization runners
   the token needs the organization permission instead (*Organization
   runners*, step 4). If the organization
   requires approval for fine-grained tokens, approve it under the
   organization's Settings → Personal access tokens. Then:

   ```sh
   gh secret set RUNNER_STATUS_TOKEN --repo aiwatchtowers/watchtower
   ```

   (paste the token when asked). Without the secret, CI stays in the cloud.
   When the token expires, the picker falls back to the cloud: renew it and
   set the secret again.

6. **Fork PRs wait for approval.** The picker never sends a fork PR to the
   Mac, but a fork PR could edit `ci.yml` to ask for `self-hosted` directly.
   The setup script (step 2) therefore requires approval before any outside
   contributor's workflow runs (the repository default only asks for
   first-time contributors), and stops if it cannot. By hand:

   ```sh
   gh api -X PUT repos/aiwatchtowers/watchtower/actions/permissions/fork-pr-contributor-approval \
     -f approval_policy=all_external_contributors
   ```

   (or Settings → Actions → General → *Approval for running fork pull
   request workflows from contributors* → *Require approval for all external
   contributors*). Read a fork PR's workflow changes before approving it.

7. **Check:** Settings → Actions → Runners lists `wt-mac-general-1..5` and `wt-mac-swift` as
   Idle. Push a branch: the gate's *pick* step logs
   `runs-on: linux=["self-hosted","wt-general"] …`.

## Organization runners

Registered with `--org`, the same six runners serve every repository of the
organization that their runner group allows, so a private repository uses
them too (self-hosted minutes are free; the Free plan's hosted minutes for
private repositories run out). The picker lists both the repository's and the
organization's runners: GitHub's repository runner list holds only the runners
registered to that repository, not the organization's.

One-time steps for the owner, in order:

1. **Give `gh` the organization scope** (the runner tokens of an organization
   need `admin:org` and an organization admin):

   ```sh
   gh auth refresh -h github.com -s admin:org
   ```

2. **Re-register the runners at organization level**, while no job runs:

   ```sh
   scripts/ci-runner/setup-mac-runner.sh --org aiwatchtowers
   ```

   Each runner folder's `.runner` records where it is registered; a runner
   registered to a repository is unregistered there (with that repository's
   remove token) and registered again to the organization in the same folder,
   so `actions-runner-swift`'s warm `_work` stays. A runner GitHub could not be
   told about is named in the output: delete it under that repository's
   Settings → Actions → Runners. `--runnergroup <group>` puts newly registered
   runners in another group than Default. The fork PR approval policy is
   still set per repository, on `--repo` (default `aiwatchtowers/watchtower`,
   the public one; *One-time setup*, step 6). Running the script again
   without `--org` moves the runners back to the repository the same way.

3. **Let the public repository use them.** Organization Settings → Actions →
   Runner groups → Default → allow public repositories (by default a group
   serves only private ones; `watchtower` is public), with repository access
   all repositories or the ones that should use the Mac. Why this is safe
   enough: the picker sends a job to the Mac only for a push, a
   `workflow_dispatch` or a pull request from a branch of the repository
   itself, never a fork PR; and every outside contributor's fork PR workflow
   waits for approval (step 2 keeps that on), so a fork's edited `ci.yml`
   asking for `self-hosted` runs only after someone has read it. GitHub's
   general advice stands: forks of a public repository can run code on a
   self-hosted runner, so read every fork PR's workflow changes before
   approving it.

4. **Set `RUNNER_STATUS_TOKEN` in every repository that uses the runners**
   (`watchtower`, and each private repository whose `ci.yml` runs the
   picker). The token needs the organization permission **Self-hosted
   runners: Read-only** (fine-grained token, resource owner `aiwatchtowers`)
   or the classic `admin:org` scope; the repository permission
   **Administration: Read-only** (or classic `repo`) only lists runners
   registered to the repository. One token may serve every repository:

   ```sh
   gh secret set RUNNER_STATUS_TOKEN --repo aiwatchtowers/watchtower
   ```

   (and the same for each other repository). A token that can read neither
   list keeps CI in the cloud.

5. **Log `ci` out and in** (*One-time setup*, step 3): the script re-installs
   the LaunchAgents under new names, and only `ci`'s login starts them.

6. **Check:** organization Settings → Actions → Runners lists
   `wt-mac-general-1..5` and `wt-mac-swift` as Idle, the repository's own
   runner list is empty, and a push's *pick* step logs
   `runs-on: linux=["self-hosted","wt-general"] …`.

## Day to day

- **Stop using the Mac for CI:** log out of `ci` (or shut the Mac down);
  runs go to the cloud from the next push. To remove the runners:
  `scripts/ci-runner/setup-mac-runner.sh --uninstall` (the `ci` user stays;
  `sudo sysadminctl -deleteUser ci` removes it and its caches).
- **Disk:** `ci` keeps the Go build cache, golangci-lint's cache and the Kit's
  SwiftPM build in its home. To reclaim space, delete `~ci/Library/Caches` as
  root while no job runs; the next run rebuilds. An earlier setup's Swift Test
  `.build` (~11 GB) under `actions-runner-swift` and phone DerivedData
  (`~ci/Library/Developer/Xcode/DerivedData`) can go the same way.
- **Cache trim:** runners share `ci`'s Go build cache for builds and tests.
  Go Lint puts its checkout-specific build archives in `RUNNER_TEMP` for the
  job. The runners also share golangci-lint's analysis cache. Go itself only
  drops entries unused for 5 days, which let the
  Go cache grow to 170 GB. A LaunchDaemon
  (`/Library/LaunchDaemons/dev.watchtower.ci-cache-trim.plist`, runs as `ci`)
  starts `~ci/bin/trim-ci-caches.sh` every hour; the script trims at most once
  per 23 hours and never while a runner job is running (it logs
  `skipped: job running`). A trim mirrors Go's own: it removes cache entries
  (`<hash>-a` files, `<hash>-d` executable directories in the two-hex-digit
  folders) whose own mtime is over a day old, and leaves everything else. A
  job that still needs a removed entry rebuilds it. Log, capped at 500 lines:
  `~ci/Library/Logs/ci-cache-trim.log` (errors in `ci-cache-trim.err`). It is
  installed, and the script refreshed, by re-running
  `scripts/ci-runner/setup-mac-runner.sh`; `--uninstall` removes the daemon
  and the script. To run it now: `sudo launchctl kickstart
  system/dev.watchtower.ci-cache-trim` (it still waits a day since the
  last trim: delete `~ci/Library/Logs/ci-cache-trim.stamp` to force one).
- **Logs:** each runner logs to
  `~ci/Library/Logs/actions.runner.aiwatchtowers-watchtower.wt-mac-<name>/`
  (`actions.runner.aiwatchtowers.wt-mac-<name>/` for organization runners)
  and to `_diag/` inside its folder.
- **Xcode:** the Mac runs whatever Xcode `--xcode` points at (the setup
  script prints its version); the cloud runs Xcode 26.4.1. Keep them on the
  same Swift version, or a Mac-only failure may be a toolchain difference.

## Known trade-offs

- **Little Linux CI while the Mac is online.** The `linux` class runs on
  macOS then; only **Go Build (Linux)** stays on ubuntu (`go build` + `go
  vet` with OpenSSL), so a Linux build break still shows on the PR, but the
  Go tests run on Linux only in the release workflow. To test a branch on
  Linux, take the Mac offline (log out of `ci`) and re-run.
- **One Swift Test at a time.** The single `wt-swift` runner serves every
  run's Swift Test in turn; a warm incremental build keeps each one short,
  but a burst of pushes queues there.
- **One home for every job.** Jobs share `ci`'s home and run eight at a
  time, so a test that writes to the real home (rather than a temp folder)
  sees what other jobs and earlier runs left there.
- **No spill-over.** A class goes to the Mac whenever one of its runners is
  online, busy or not; concurrent runs queue for the five general runners rather
  than overflow to the cloud.
