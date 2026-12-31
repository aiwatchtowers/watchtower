# Self-hosted CI on the owner's Mac

When the owner's Mac is online, this repository's Swift Test runs on it;
when it is offline, Swift Test runs on a GitHub-hosted runner like every
other job. Nothing else changes for contributors.

Until 2026-12-21 the Go jobs, the linters, the Kit tests and the checks ran on
the Mac too. They shared its cores and disk with the owner's own work and
failed far more often there than in the cloud, so they moved back (#3439).

## How it works

- The `gate` job in `.github/workflows/ci.yml` runs `scripts/ci-pick-runner.sh`
  (tests: `scripts/tests/test-ci-pick-runner.sh`). It lists the repository's
  runners and its organization's (*Organization runners* below) with the
  `RUNNER_STATUS_TOKEN` secret and outputs Swift Test's `runs-on`,
  `swifttest`: `[self-hosted, wt-swift]` while `wt-swift` is online, else
  `macos-26`. `.github/workflows/release.yml`'s `pick-runner`
  job runs the same script for the tag gate's Swift Test, which then queues
  for `wt-swift` behind ci.yml's run of the same commit.
- **Swift Test on the Mac** runs on the one `wt-swift` runner, so its
  checkout keeps `WatchtowerDesktop/.build` warm between runs (no cache
  restore or save; only a top-level change in a module rebuilds much), with
  six test lanes. One runner on purpose: eight runners would keep eight cold
  ~11 GB builds, and two Swift builds at once would take every core from the
  owner's own work. Concurrent runs' Swift Tests queue for it. The job sets
  `WATCHTOWER_CI_NO_WINDOW_SERVER=1`: the four classes that need a window
  server (`OwnerAskKeysTests`, `SessionsPanelKeyViewTests`,
  `WorkbenchBackSwipeTests`, `ChatSelectionQuoteTrackerTests`) skip there when none is reachable
  (`WindowServerTestGate`: the variable AND no CGSession — a dev machine or
  a cloud runner never skips them). **Swift UI Tests** runs those four on
  `macos-26` after every push to main, nightly and on `workflow_dispatch`
  (not on pull requests).
- Every other job always runs in the cloud. Three of them for reasons of their
  own, so do not move them to the Mac:
  - **Mobile App** (`macos-26`; on a pull request or a branch push only when
    the gate's `mobile` filter matches, always on a push to main): a simulator
    needs a window server (see *Why not Swift Test* below);
  - **Swift UI Tests** (`macos-26`, above);
  - **Go Test (race 1..3/3)** (`ubuntu-24.04`, nightly on main and on
    `workflow_dispatch` only): three race shards beside the owner's own
    work oversubscribed the Mac, and timing-bound tests failed.
- A push to a plan task's branch starts no CI: `feature/<name>-tNN`, also with
  a letter or a suffix (`-t4a`, `-t3-engine`, `-t7b-resolvers`). Its pull
  request and a *Run workflow* by hand do. Name a branch that wants CI on push
  without `-t<digits>`.
- The Mac is picked only for a push, a `workflow_dispatch`, or a pull request
  whose branch lives in this repository. A fork PR, a missing secret, an API
  error or a timeout keeps Swift Test in the cloud.
- On the Mac a job runs as a separate standard macOS user, `ci`, so a
  branch's code cannot reach the owner's Keychain, `~/.config/watchtower` or
  the live database. Five general runners (`actions-runner-general-1..5`
  in `ci`'s home, named `wt-mac-general-N`, label `wt-general`) and one
  `wt-mac-swift` (`actions-runner-swift`, label `wt-swift`), each a
  LaunchAgent that `ci`'s login loads into its Aqua (GUI) session. No job of
  this repository asks for `wt-general`; those five serve the private
  repository that shares the runners (*Organization runners* below).
- Where Swift Test differs on the Mac it checks `runner.environment`: no
  `setup-xcode` (the runners' `.env` sets `DEVELOPER_DIR`), no setup-go or
  `.build` cache restore or save, a checkout that keeps ignored files, six
  test lanes.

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
   runners use `DEVELOPER_DIR`. Running it again is safe: with no arguments
   each runner stays registered where it already is (a repository, or the
   organization — *Organization runners*), and the script stops if the runners
   are split between two places; it moves runners only when asked to with
   `--move` (`--org ORG --move` or `--repo OWNER/NAME --move`), and stops
   rather than register a new runner folder somewhere other than the runners
   it leaves in place. It removes every other runner folder in `ci`'s home
   (`ci` is for these runners only), so run it while no job is running.
   Before it changes anything it gets every token it needs from GitHub and
   stops, with no runner changed, if one is refused; it gets them again right
   before the runners change, since installing the tools can outlast a
   token's hour. On a first install (no `ci` user yet) only the destination is
   checked that early: the registration token and the `--runnergroup`, before
   the fork PR policy is set or anything is installed. The rest (the plan and
   a remove token for each place a runner leaves) is checked after the tools
   are installed, right before the runners change; a refusal there leaves the
   `ci` user and the tools in place, and no runner changed. It never starts or
   restarts a runner: after running it again, log `ci` out and in (step 3).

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
   re-run the workflow, which picks again. On main this matters more: a push
   to main does not cancel main's running run (ci.yml's `concurrency`), so a
   stuck main run holds every later push until it is cancelled.

5. **Create the token the picker reads.** A fine-grained personal access
   token (not a classic one: every CI run reads the secret, so it gets
   read-only rights and nothing else): resource owner `aiwatchtowers`,
   repository access *Only select repositories* → `watchtower`, repository
   permission **Administration: Read-only** (GITHUB_TOKEN cannot list
   runners). For organization runners it also needs the organization
   permission (*Organization runners*, step 5). If the organization
   requires approval for fine-grained tokens, approve it under the
   organization's Settings → Personal access tokens. Then:

   ```sh
   gh secret set RUNNER_STATUS_TOKEN --repo aiwatchtowers/watchtower
   ```

   (paste the token when asked). Without the secret, CI stays in the cloud.
   When the token expires, the picker falls back to the cloud: renew it and
   set the secret again.

6. **Fork PRs wait for approval.** The picker never sends a fork PR to the
   Mac, but a fork PR could edit `ci.yml` to ask for `self-hosted` directly
   (this approval, not the picker, is the guard; for organization runners see
   *Organization runners*, step 3).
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
   Idle. Run CI by hand (Actions → CI → *Run workflow*; a branch push that
   changes nothing Swift Test covers skips the step): the gate's *pick* step logs
   `runs-on: swifttest=["self-hosted","wt-swift"]`.

## Organization runners

Registered with `--org`, the same six runners serve every repository of the
organization that their runner group admits, so a private repository uses
them too (self-hosted minutes are free; the Free plan's hosted minutes for
private repositories run out). The picker lists both the repository's and the
organization's runners: GitHub's repository runner list holds only the runners
registered to that repository, not the organization's. An organization runner
counts only when its runner group admits the repository (*How the picker
checks the group* below); otherwise the job would queue for a runner it may
not use until GitHub drops it after 24 hours.

**Who shares them (owner decision, ask #2721).** The six runners are shared
at organization level by the public `aiwatchtowers/watchtower` and the
private `aiwatchtowers/nightwatch`, and by no other repository. The owner
accepts the residual risk: a fork PR job that someone approved runs as `ci`
on the Mac, where `ci`'s home holds the private repository's checkouts
(`_work`) next to the public one's, so an approved fork job could read them.
The picker is no guard here: a fork PR can change its own copy of `ci.yml` to
ask for `self-hosted` directly and never run the picker. The guard is the
manual approval of every outside contributor's fork PR run (step 3): read a
fork PR's workflow and script changes before approving it.

One-time steps for the owner, in order:

1. **Give `gh` the organization scope** (the runner tokens of an organization
   need `admin:org` and an organization admin). This is for the interactive
   setup only, never for a secret:

   ```sh
   gh auth refresh -h github.com -s admin:org
   ```

2. **Limit the runner group to the two repositories, before the move.**
   Organization Settings → Actions → Runner groups → the group the runners
   join (Default, or the one `--runnergroup` names): *Repository access* →
   **Selected repositories** → `watchtower` and `nightwatch` only. Never *All
   repositories*: that hands the Mac to every repository the organization
   ever gets. Turn on *Allow public repositories* (`watchtower` is public; by
   default a group serves private repositories only). Leave the group's
   workflow access at *All workflows*: the picker does not count a group
   restricted to selected workflows.

3. **Fork PRs wait for approval, in the repository and the organization.**
   The setup script (step 4) sets *Require approval for all external
   contributors* on `--repo` (default `aiwatchtowers/watchtower`; for an
   organization other than `aiwatchtowers` the script stops unless `--repo`
   names its public repository) and stops if it cannot. For a repository
   target it sets that repository's. For an organization target it also sets the organization's own
   policy (`PUT /orgs/{org}/actions/permissions/fork-pr-contributor-approval`);
   a failure there is only a warning, because the public repository's own
   setting is in place. Check both by hand: the repository's under Settings →
   Actions → General, the organization's under Organization Settings →
   Actions → General → *Approval for running fork pull request workflows from
   contributors*. `nightwatch` is private: its forks run workflows only if
   *Run workflows from fork pull requests* is on for it; keep it off.

4. **Move the runners to the organization**, while no job runs:

   ```sh
   scripts/ci-runner/setup-mac-runner.sh --org aiwatchtowers --move
   ```

   Before it changes anything, the script gets the organization's
   registration token and a remove token for every place a runner is leaving
   (each runner folder's `.runner` records where it is registered), and, with
   `--runnergroup <group>`, checks the group exists; any refusal stops it
   with no runner changed. Then it moves one runner at a time: unregistered
   from the repository, registered again to the organization in the same
   folder. So `actions-runner-swift`'s warm `_work` stays. GitHub is asked
   about the registration the folder's `.runner` records (its `agentName` and
   `agentId`), not the folder's name. A runner that is running a job
   (GitHub's runner list says `busy`), or whose state GitHub does not give (a
   failed or truncated answer, or runners of that name but none with the
   recorded id), is not moved: it stays at the repository, and the summary
   names it. If that leaves the runners on two
   targets, the summary says so: a run with no `--org`/`--repo` refuses to
   continue while they are split, and a run naming the target needs `--move`
   to finish the move, so run the same `--move` command again when it is
   idle. A runner GitHub lists nowhere at its old place (a stale
   registration) is not unregistered there (there is nothing to remove): its
   local registration is dropped and the folder is registered to the new
   target. The idle check and the unregistering are a few seconds apart: a job
   GitHub assigns in between is killed, so run a move when CI is quiet. A
   failure part way leaves at most one runner unregistered; the runners moved
   before it are registered to the organization but, like every moved runner,
   stopped until `ci` logs in again. The final summary, and the note a
   failure prints, give each runner the run touched one line with what was
   done to it (moved, removed, unregistered and not registered again, left
   busy, its folder not deleted, …); a failure note also says how to
   restore: fix the cause, run the same command again (it registers the
   unregistered one), and log `ci` out and in. A runner GitHub could not be
   told about stays listed at its old place, and its line says so; delete it
   under that repository's Settings → Actions → Runners. `--runnergroup <group>` puts the
   moved runners in another group than Default. Later runs need no `--org`:
   with no arguments the runners stay where they are registered, and a run
   that names another target without `--move` leaves them where they are and
   says so. To move them back: `--repo aiwatchtowers/watchtower --move`.

5. **Set `RUNNER_STATUS_TOKEN` in both repositories.** A fine-grained
   personal access token (or a GitHub App's installation token), resource
   owner `aiwatchtowers`, with read-only rights only:
   - organization permission **Self-hosted runners: Read-only**: the
     organization's runner groups, their runners and repositories (the
     group check below);
   - repository access *Only select repositories* → `watchtower` and
     `nightwatch`, repository permission **Administration: Read-only**: the
     repositories' own runner lists (*Metadata: Read-only*, which comes with
     it, covers the visibility lookup).

   Never a classic token and never `admin:org` for this secret: every CI run
   reads it, and `admin:org` could re-register the runners. One token may
   serve both repositories:

   ```sh
   gh secret set RUNNER_STATUS_TOKEN --repo aiwatchtowers/watchtower
   gh secret set RUNNER_STATUS_TOKEN --repo aiwatchtowers/nightwatch
   ```

   A token that can read neither list keeps CI in the cloud; one that cannot
   read the runner group leaves the organization runners out.

   **Renewing RUNNER_STATUS_TOKEN.** A fine-grained token expires (30 days
   by default, at most a year), and Swift Test then runs in the cloud without
   failing. The picker reports trouble as a warning annotation on the run's
   summary page:
   - *Runner picker could not list all runners*: a runner listing failed and
     no `wt-swift` runner was found. The annotation names the cause; renew the token when it says so (HTTP 401, 403 or 404). On
     a timeout, a 5xx or another bad answer, check the token only if the
     warning repeats. A token with only one of the two permissions fails one
     listing on every run, so it warns whenever Swift Test falls back, even if
     the Mac is just offline.
   - *RUNNER_STATUS_TOKEN expires soon* (or *has expired*): fewer than 14
     days are left. A token without an expiry never warns.

   To renew, create the token again with the same two permissions as
   above (or regenerate it under *Settings → Developer settings → Personal
   access tokens → Fine-grained tokens*) and run both `gh secret set`
   commands.

6. **Log `ci` out and in** (*One-time setup*, step 3): the moved runners'
   LaunchAgents were stopped and installed again under new names, and only
   `ci`'s login starts them (the script's closing message names them).

7. **Check:** organization Settings → Actions → Runners lists
   `wt-mac-general-1..5` and `wt-mac-swift` as Idle, the repository's own
   runner list is empty, and the *pick* step of a push to main logs
   `runs-on: swifttest=["self-hosted","wt-swift"]` here (the private
   repository has its own copy of the workflow and the picker).

**How the picker checks the group.** It reads the organization's runner
groups (`GET /orgs/{org}/actions/runner-groups`) and, only for a group that
admits the repository, that group's runners
(`GET …/runner-groups/{id}/runners`), so no runner counts unchecked. A group
admits it only on exact values: `restricted_to_workflows` must be `false`
(missing, `null` or `true` never counts); a public repository needs
`allows_public_repositories` to be `true`; visibility `all` admits every
repository, `private` only private and internal ones, `selected` only the
repositories that `GET …/runner-groups/{id}/repositories` lists, and any
other visibility none. The repository's visibility comes from the event
(`REPO_VISIBILITY` in the workflows) or the repository API. Anything it
cannot verify (a failed call, a page that does not parse) leaves those
runners out (the cloud); the repository's own runners need no group check.
All the picker's API calls share one `PICK_TIMEOUT` (20 s).

## Day to day

- **Stop using the Mac for CI:** log out of `ci` (or shut the Mac down);
  runs go to the cloud from the next push. To remove the runners:
  `scripts/ci-runner/setup-mac-runner.sh --uninstall` (the `ci` user stays;
  `sudo sysadminctl -deleteUser ci` removes it and its caches). It first gets
  a remove token for every place a runner is registered (`admin:org` for the
  organization's) and stops, with nothing removed, if one is refused.
- **Disk:** `ci` keeps the Go build cache, golangci-lint's cache and the Kit's
  SwiftPM build in its home. To reclaim space, delete `~ci/Library/Caches` as
  root while no job runs; the next run rebuilds. An earlier setup's Swift Test
  `.build` (~11 GB) under `actions-runner-swift` and phone DerivedData
  (`~ci/Library/Developer/Xcode/DerivedData`) can go the same way.
- **Cache trim:** runners share `ci`'s Go build cache for builds and tests.
  The runners also share golangci-lint's analysis cache. Go itself only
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
  `scripts/ci-runner/setup-mac-runner.sh` with no arguments (the runners stay
  registered where they are); `--uninstall` removes the daemon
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

## When GitHub has no runner to give

A hosted job that no runner takes ends after about 15 minutes as `cancelled`
("The job was not acquired by Runner of type hosted even after multiple
attempts"), and the CI run turns red. `.github/workflows/rerun-unacquired.yml`
then runs `scripts/ci-rerun-unacquired.sh`, which reruns the run's failed jobs:

- only when every job that did not succeed or skip was lost that way. One real
  failure, or a run somebody or a newer push cancelled, is left alone;
- only for this repository's branches (no fork pull requests), and only while
  the run is the latest for its branch and event and its commit is the branch's
  latest: rerunning an older run would cancel the newer one;
- up to attempt 4 of the run, attempts you start yourself included. After that
  it stays red: rerun it by hand once there are runners;
- only for CI. Rerun a red **Release** run yourself.

Jobs that already passed are not repeated, the Dedupe gate among them, so a
rerun keeps its choice of runners: a job lost in the cloud waits in the cloud
again even if the Mac has come online since. One exception: from attempt 2,
Swift Lint + Kit Test asks for `macos-26-intel` instead of `macos-26`, a
separate pool that is usually free when the arm64 one is not; it runs ~25 min
there against ~14 on arm64. Mobile App stays on arm64 (its simulator suite is
~25x slower on Intel), and so do Swift Test and Swift UI Tests (mlx-swift has
no x86_64 macOS build). The run "Rerun unacquired jobs"
in the Actions tab says why it did or did not rerun; it does not fail on its own
account (its Linux job can still miss a runner), and a broken checkout or a
failing script only leaves a warning. A GET that fails is tried up to 3 times; the rerun request is sent once. An annotation
text the script does not know (GitHub rewording its message) leaves a warning
instead of a quiet "no".

## Known trade-offs

- **No Go tests on macOS in CI.** The Go tests and the linter run on Linux
  only. Swift Test's `go build .` compiles the CLI's darwin code when that job
  runs. The rest needs the local gate (`make test` and `make test-scripts` on
  a Mac): the `*_darwin_test.go` files, the chat file-sandbox tests against
  the real `sandbox-exec`, the Go suite on the CommonCrypto SQLCipher engine
  that ships, and the `test-build-app-*.sh` signing and bundling suites.
- **One Swift Test at a time.** The single `wt-swift` runner serves every
  run's Swift Test in turn; a warm incremental build keeps each one short,
  but a burst of pushes queues there.
- **One home for every job.** Jobs share `ci`'s home and run up to six at a
  time, so a test that writes to the real home (rather than a temp folder)
  sees what other jobs and earlier runs left there.
- **No spill-over.** Swift Test goes to the Mac whenever `wt-swift` is online,
  busy or not; concurrent runs queue for it rather than overflow to the cloud.
