# Release Watchtower

You are creating a new GitHub Release for Watchtower. Follow these steps precisely.

A release ships two things: the public Mac app (GitHub release, which also bumps the Homebrew cask) and the iPhone app (TestFlight). There is **no corp build any more** (company setup D3, ask #1442): 0.29.0 is the bridge release and 0.29.1 the last corp build published — a corp install whose bridge ran takes the public feed, and one whose bridge has not run yet keeps retrying it on its current build. Do not build or publish a corp flavor unless the user asks for it explicitly.

**How the time is spent.** The slow parts are the Mac build with its notarization, the TestFlight archive and upload, and waiting for the user's answers. So the release commits are made locally first, the builds then run in the background (`run_in_background`; wait for the completion notification, never poll), and the release notes and issue replies are written and confirmed while they build. Nothing is pushed or published until Step 8.

## Step 0: Preflight

1. Work on an up-to-date `main`: `git fetch origin --tags && git switch main && git pull --ff-only`. `HEAD` must equal `origin/main`.
2. `main`'s latest CI run must be green (`gh run list --branch main --workflow ci.yml --limit 1`); a red `main` is fixed first, never tagged. Step 4 reads the same run in detail.
3. Fetch the PRs merged since the previous tag **once** — Steps 2 and 6 read this file instead of calling `gh` per PR (a per-PR loop exhausts the GitHub API limit):
   ```bash
   prev=$(git tag -l 'v*' --sort=-v:refname | head -1)
   mkdir -p build-release && rm -f build-release/*   # gitignored; shell variables do not survive between commands, so later steps read these files
   echo "$prev" > build-release/prev && git rev-parse origin/main > build-release/base
   gh pr list --state merged --base main --limit 300 \
       --search "merged:>=$(git log -1 --format=%cI "$(cat build-release/prev)")" \
       --json number,title,body,files > build-release/prs.json \
     && jq -e 'type == "array"' build-release/prs.json > /dev/null \
     && jq length build-release/prs.json || echo "PR LIST FAILED"
   ```
   `PR LIST FAILED` (a `gh` error, the API limit) halts the release until the list is fetched: an empty list would silently skip Steps 2 and 6. A count of 300 means the limit cut the list: raise `--limit` and fetch again.

## Step 1: Determine Version

1. Get the current version from `cmd/version.go` (the `Version` variable)
2. The previous tag is in `build-release/prev` (Step 0).
3. Get commits since it (or the last 20 if there are no tags): `git log "$(cat build-release/prev)"..HEAD --oneline` (if no tags, use `git log --oneline -20`)
4. Based on the changes, suggest a version following semver:
   - PATCH (0.2.x): bug fixes, minor tweaks
   - MINOR (0.x.0): new features, new commands
   - MAJOR (x.0.0): breaking changes
5. Present the suggestion to the user and ask for confirmation. Show the commits that will be included. Nothing is committed or built under a version before the user has answered.

## Step 2: Check the user guide is current

List the PRs that changed user-facing code but not the guide:

```bash
jq -r '.[]
  | select(any((.files // [])[].path; test("^(WatchtowerDesktop/Sources/Views/|cmd/|.*[Ss]ettings)")))
  | select(all((.files // [])[].path; startswith("docs/guide/") | not))
  | "#\(.number) \(.title)"' build-release/prs.json
```

Show the list to the user with a one-line "does the guide need an update?" for each PR (what changed on screen, which page would cover it). For the ones the user marks, propose guide edits following `docs/guide/WRITING.md` and apply them in a separate commit before the version bump. This step never blocks the release: if the user says skip, or the list is empty, continue.

Then stamp the new Learn cards (Home's Learn zone, `docs/guide/WRITING.md` "Learn cards") with the version being released, and list new feature sections that have no card:

```bash
grep -rl --exclude=WRITING.md '^since: next$' docs/guide | xargs -r sed -i '' 's/^since: next$/since: <version>/'
git diff --unified=0 "$(cat build-release/prev)" -- docs/guide/features | grep -E '^\+##' || true
```

The stamp always runs and goes into the guide commit. For each new `##` heading the second command prints, check that a `<!-- learn` card or `<!-- learn: none -->` sits under it; list the ones without as a **warning** in the release report (this never blocks the release).

Then run `go test ./docs/guide/ ./internal/learn/ ./internal/kb/ ./internal/chat/ ./internal/connectplay/` (guide links, catalogue, page size, the guide knowledge source, the prompt golden, the connect playbooks — CI's Guide Check set). If the guide's catalogue changed (a page added, renamed or re-titled), regenerate the chat prompt golden with `go test ./internal/chat -run TestBuildSystemPrompt_Golden -update` and commit it with the guide edits. Any other failure halts the release.

The Swift tests that read the guide run too — `main`'s CI has not seen the guide edits or the Learn stamps, and Step 4's fast path does not rerun them:

```bash
make test-swift FILTER="$(grep -rl 'docs/guide' WatchtowerDesktop/Tests --include='*Tests.swift' | xargs -n1 basename | sed 's/\.swift$//' | paste -sd'|' -)"
```

A failure halts the release.

Then check the IT page's key list: if `docs/mdm/keys.json` changed since the previous tag (`git diff --quiet "$(cat build-release/prev)" -- docs/mdm/keys.json || echo changed`), tell the user the website needs a rebuild — in the website repository, `python3 scripts/sync-mdm.py v<version>` after the tag is pushed (or `main`), then `python3 scripts/build-guide.py`, a PR, and a deploy — so https://aiwatchtowers.com/guide/mdm/ lists the same keys as the release. This never blocks the release.

## Step 3: Version bump commit (local)

Update the `Version` variable in `cmd/version.go` to the new version and commit it locally — **do not push**:

```bash
git add cmd/version.go && git commit -m "release: v<version>"
```

The commit comes before the build because the build stamps `HEAD`'s hash into the binary and embeds the guide. If a later step fails, the unpushed commits stay local: fix and amend, or drop them with the user's OK.

## Step 4: Pre-release gate

The tests `make release-check` runs (Go, Swift, Kit, chat text, interface, scripts) are the ones `main`'s CI has already run on the commit the release commits sit on. They are not rerun locally when all of these hold — the **fast path**:

1. The release commits sit directly on the base recorded in Step 0: `git log --oneline "$(cat build-release/base)"..HEAD` lists only the guide commit (if any) and the bump.
2. The release commits touch only the version, the guide and the chat prompt golden (every test that reads the guide ran in Step 2):
   ```bash
   git diff --no-renames --name-only "$(cat build-release/base)" HEAD | grep -vE '^(cmd/version\.go|docs/guide/.*|internal/chat/testdata/system_prompt_main\.golden)$' || echo "scope ok"
   ```
   Any other file listed → full path. `--no-renames` lists both sides of a rename, so code moved under `docs/guide/` still counts.
3. The working tree is clean (`git status --porcelain` prints nothing): `make app` builds the tree, not the commits, so an uncommitted or untracked file would ship untested.
4. The CI run of the push of `origin/main`'s exact commit is complete and every job succeeded:
   ```bash
   sha=$(cat build-release/base)
   id=$(gh run list --workflow ci.yml --branch main --event push --commit "$sha" --limit 1 --json databaseId --jq '.[0].databaseId')
   gh run view "$id" --json status,conclusion --jq '"\(.status) \(.conclusion)"'
   gh run view "$id" --json jobs --jq '.jobs[] | select(.conclusion != "success") | "\(.name): \(.conclusion)"'
   ```
   The run must be `completed success`. The jobs list may hold only `skipped` lines for `Go Test (race …)`, `Code Index (full grammars)` and `Prune SPM build cache` (they run nightly or only on their own changes); any other line — a skipped `Swift Test`, `Mobile App` or `Swift UI Tests` included — or no run for this commit → full path. A run still in progress: wait for it (`gh run watch "$id" --exit-status` in the background), not the full path.

On the fast path run only what CI does not — periphery, and the Go packages with tests that build or run only on macOS (CI's Go jobs run on Linux, so those tests never ran there): `_darwin_test.go` files, `//go:build … darwin` tags and `runtime.GOOS != "darwin"` skips. `git ls-files`/`git grep` keep other worktrees under `.claude/worktrees/` out:

```bash
pkgs=$( { git ls-files '*_darwin_test.go'; \
  git grep -lE '^//go:build.*[^!]darwin|GOOS != "darwin"' -- '*_test.go'; } \
  | xargs -n1 dirname | sort -u | sed 's#^#./#')
make periphery-check && test -n "$pkgs" && go test $pkgs && echo "FAST PATH OK"
```

Only `FAST PATH OK` passes the gate.

(The guide tests already ran in Step 2.) Otherwise — the **full path** — run the whole gate:

```bash
make release-check
```

Either way any failure halts the release. If `periphery-check` fails (dead-code count above baseline), either clean up the new dead code or — only after a deliberate review — refresh the baseline with `make periphery-baseline` and explain in the release notes why. Tell the user which path ran and why.

The tag push also starts `release.yml`, which runs the Go suite with `-race` and the Swift suite on the tagged commit; check its result in Step 8.

## Step 5: Start the builds in the background

First check the build profile: a public release must not set `WATCHTOWER_JIRA_CLIENT_ID/SECRET` (our shared Atlassian app is retired, company setup D4, D15 amended, ask #1600). `scripts/build-app.sh` refuses such a release (`shared-jira-check`); remove the two values from `.env` (keep them only for `--dev` builds).

Check the TestFlight prerequisites (Step 7's list) now, so a missing one is reported before anything runs, and that the tree is still clean (`git status --porcelain` prints nothing) — `make app` builds the tree, not the commits.

Then start both builds at once, each with `run_in_background` (each ends with a completion notification — never poll its output):

```bash
make app VERSION=<version>
```
```bash
make testflight VERSION=<version> MOBILE_OUT=build-mobile TESTFLIGHT_ARCHIVE_ONLY=1
```

`make app` goes through the Makefile so `.env` is loaded and the OAuth credentials are injected via ldflags. `MOBILE_OUT=build-mobile` keeps the iPhone archive out of `build/`: `make app` swaps `build.next/` into `build/` at its end and would move an archive there away mid-upload. The two builds use different toolchains and directories, and most of the Mac build's tail is waiting for Apple's notary service.

`TESTFLIGHT_ARCHIVE_ONLY=1` stops after the archive: nothing reaches App Store Connect before the user has approved the release; Step 8 uploads it. If a prerequisite is missing, start only `make app` and handle TestFlight as Step 7 says.

## Step 6: Release notes and issue replies (while the builds run)

### Release notes

Based on the commits since the last release, generate release notes in this format:

```
## What's New

### Features
- [list new features, if any]

### Improvements
- [list improvements, if any]

### Bug Fixes
- [list fixes, if any]

**Full Changelog**: [previous_tag]...[new_tag]
```

Group commits by type. Skip merge commits. Write in English. Be concise — one line per change.

### Issue reply drafts

Issue fixes reference their issue with `Refs #N` (not `Closes`), so the issue stays open until the fix reaches a release. Draft the replies now; they are posted in Step 9.

1. List the PRs in this release that name an issue:
   ```bash
   jq -r '.[] | select((.body // "") | test("(?i)(refs|closes|fixes) #[0-9]+")) | "\(.number) \(.title)"' build-release/prs.json
   ```
   Pull the `#N` numbers out of each body. Keep only issues that are still open, and skip PR numbers.
2. For each issue, read its thread (`gh issue view N --comments`) — the triage comment says what was accepted — and every PR in this release that names it. Decide:
   - **Done:** everything the triage comment accepted has shipped → reply and close.
   - **Partly done:** some accepted parts are still pending → reply with what shipped and what is still coming, and leave it open.
3. Draft each reply in English, short, addressed to the author: what shipped in `v<version>`, with the PR links, and a thank-you.

If no PR in the range names an issue, say so and skip the drafts.

Show the release notes and all reply drafts (with the close / keep-open decision) to the user in one message and wait for confirmation — the replies are public.

## Step 7: Wait for the builds

**Mac (`make app`).** A failed `make` whose output carries `BUILD OK, NOT YET IN build/` is not a failure (the script exits 3, `make` reports it as an error): Watchtower was running from `build/`, so the finished build stayed in `build.next/` — ask the user to quit the app, run `make app-swap`, then go on. Any other failure: show the error and stop. Then verify the build artifacts exist:
- `build/Watchtower-arm64.dmg` (install — new users, stable URL)
- `build/Watchtower-<version>-arm64.zip` (auto-update)
- `build/checksums.txt` (SHA-256 verification)

**iPhone (`make testflight`).** It first runs `cloudkit-check` (CloudKit Production must carry every record type and field Development has — a TestFlight phone talks to Production — and the owner must have recorded the query subscription types as deployed, which cktool cannot read: `make cloudkit-subscriptions-deployed` after deploying them, #1749), then archives a Release build into `build-mobile/` and stamps `MARKETING_VERSION=<version>` and a fresh build number (Unix time). The upload to App Store Connect waits for Step 8.

Prerequisites on this machine (all live outside the repo — never commit them):
- `WatchtowerMobile/Signing.xcconfig` with a real `DEVELOPMENT_TEAM`
  (from `Signing.xcconfig.template`)
- `~/.appstoreconnect/private_keys/AuthKey_<KEY_ID>.p8` and
  `~/.appstoreconnect/watchtower.mk` with `ASC_KEY_ID` / `ASC_ISSUER_ID`
- a CloudKit management token (`xcrun cktool save-token --type management`)
- the subscription-types stamp
  `~/.config/watchtower/cloudkit-subscription-types.<container>`, written by
  `make cloudkit-subscriptions-deployed` once the owner has deployed the
  listed query subscription types (the check prints the steps)
- the staging relay's origin in `~/.config/watchtower/relay-testflight-origin`
  (one `https://host[:port]` line; `RELAY_TESTFLIGHT_ORIGIN_FILE=<path>`
  points elsewhere). Every TestFlight build talks to the staging relay
  (ask #1156); a missing file fails the upload. Never pass
  `RELAY_TESTFLIGHT_DARK=1` without the user's go-ahead.

**A TestFlight build is never the App Store build.** It carries the staging relay origin, so never promote it to App Store review: a submission for review gets its own `make mobile-appstore VERSION=<version>` build (production relay origin from `~/.config/watchtower/relay-appstore-origin`, ask #2814), and only the build number it prints is submitted. Never run it without the user's go-ahead.

If a prerequisite is missing, or `cloudkit-check` reports a schema gap (deploy it to Production by hand in the CloudKit Console) or a missing subscription-types stamp (only the user can confirm the deploy; never write the stamp yourself), tell the user exactly what is missing and go on with the Mac release — a TestFlight failure never holds or undoes it; once the user has fixed it, rerun Step 5's `make testflight … TESTFLIGHT_ARCHIVE_ONLY=1` if Step 8 has not run yet (the upload stays in Step 8), or `make testflight VERSION=<version> MOBILE_OUT=build-mobile` (archive and upload in one go) after it. Never pass `SKIP_CLOUDKIT_CHECK=1` without the user's go-ahead.

## Step 8: Push & Create Release

Only after the Mac artifacts exist and the user confirmed the release notes.

First check `main` has not moved since Step 0: `git fetch origin && test "$(git rev-parse origin/main)" = "$(cat build-release/base)"`. If it moved, stop: the build stamps the release commit's hash and the gate checked the old base, so a rebase means Step 4 onwards again on the new base — redo Step 0's snapshot after the rebase (it rewrites `build-release/base` and refetches `prs.json`), and run Steps 2 and 6 again for the PRs that landed meanwhile (tell the user what they are). Never force-push `main`. `--atomic` below pushes `main` and the tag together or neither.

1. Push the commits and the tag:
   ```bash
   git tag "v<version>" && git push --atomic origin main "v<version>"
   ```
2. Create the GitHub release with all artifacts attached:
```bash
gh release create "v<version>" \
    "build/Watchtower-arm64.dmg" \
    "build/Watchtower-<version>-arm64.zip" \
    "build/checksums.txt" \
    --title "Watchtower v<version>" \
    --notes "<release_notes>"
```
3. **Headless hub artifacts — only from the Go hub's launch release on**
   (before it, skip this step): the release build also wrote
   `build/Watchtower-CLI-<version><flavor suffix>-arm64.zip` (the signed CLI
   for a CLI-only Mac, already in `checksums.txt`; the flavor suffix is
   `-<BUILD_FLAVOR>`, empty for the default build), and the tag's push started
   the `linux-build` workflow, which builds the two Linux tarballs. The tag
   build needs the repository variable `RELAY_ORIGIN` and `.env`'s
   `WATCHTOWER_RELAY_ORIGIN_DEFAULT`; without them both builds refuse. Wait
   for that run (in the background), download its artifacts and attach them
   (`gh run list --branch` takes the tag name, `v<version>`, for a
   tag-triggered run):
```bash
run_id=$(gh run list --workflow linux-build.yml --branch "v<version>" --limit 1 --json databaseId --jq '.[0].databaseId')
gh run watch "$run_id" --exit-status
gh run download "$run_id" --dir build/linux
gh release upload "v<version>" \
    "build/Watchtower-CLI-<version><flavor suffix>-arm64.zip" \
    build/linux/*/watchtower-v<version>-linux-*.tar.gz \
    build/linux/*/watchtower-v<version>-linux-*.tar.gz.sha256
```
4. Show the release URL to the user.
5. Upload the iPhone archive (in the background) — only when this release's Step 5 archive finished successfully; otherwise follow Step 7's rerun note:
   ```bash
   make mobile-testflight-upload MOBILE_OUT=build-mobile VERSION=<version>
   ```
   Tell the user the uploaded version and build number it prints; the build appears in TestFlight after Apple finishes processing it. A failure here is reported and leaves the Mac release as is.
6. Watch the tag push's `release.yml` run in the background and report its result; a red gate is reported to the user at once. Pick the push run of the tagged commit — publishing the release starts a second `release.yml` run (the Homebrew bump) whose gate jobs are skipped:
   ```bash
   id=$(gh run list --workflow release.yml --event push --commit "$(git rev-parse "v<version>^{commit}")" --limit 1 --json databaseId --jq '.[0].databaseId')
   gh run watch "$id" --exit-status
   ```
   An empty `$id` means GitHub has not registered the run yet: run the `gh run list` line again before watching (never `gh run watch` with an empty id — it turns interactive).

### Requiring a minimum version (only when asked)

A release can force every older app to update first — for a one-way
server-side change. Do this only when the user asks for it for this release;
never by default. Builds before the one that shipped this feature ignore it.

- **Public channel:** put the marker on its own line in the release notes
  (`--notes`, or `gh release edit "v<version>" --notes-file …` afterwards):
  `<!-- min_version: X.Y.Z -->`. GitHub hides it; the app strips it from the
  notes it shows. Running builds older than `X.Y.Z` get the **Software
  Update** window with no Later at their next check (within 6 h, or at launch).
- **Corp (gated) channel:** no corp build is published any more (see the
  top). A corp install that has not bridged yet reads only
  `manifest/corp.json` in the gated feed; to require a minimum there, add
  `"min_version": "X.Y.Z"` to that manifest by hand (the key wins over the
  marker) — only when the user asks.
- Format: `X`, `X.Y` or `X.Y.Z`, digits only, optional leading `v`; it must
  not be newer than the release being published. Anything else is ignored
  (the app logs it and requires nothing).
- The app reads the minimum from the **latest** release only. Every later
  release must carry the same marker (or key) for as long as the minimum
  should hold — a release published without it lifts the requirement for
  every old build at its next check. To lift it on purpose, remove the marker
  (or the key) from the latest release.

## Step 9: Post the issue replies

Post the replies the user confirmed in Step 6: `gh issue comment N --body "..."`, then for the done ones `gh issue close N --reason completed`. List the issue URLs to the user.

## Important

- Always confirm version and release notes with user before proceeding; nothing is pushed or published before Step 8
- If any step fails, stop and report — do not continue (a TestFlight failure is the one exception: report it, the Mac release goes on)
- Long commands (`make app`, `make testflight`, `make release-check`, `gh run watch`) run in the background; wait for their notification, never poll
- The build script handles code signing automatically
- **DMG** = for new users (drag to Applications)
- **ZIP** = required for in-app auto-update (`UpdateService` looks for `.zip` asset)
- **checksums.txt** = SHA-256 verification for install script
- All three artifacts MUST be attached to every release
- The iPhone app goes to TestFlight with the same version: archived alongside the Mac build (Step 5), uploaded only after the Mac release is published (Step 8); a failure there does not undo the Mac release — report it and leave the rest as is
- Issues shipped in the release get a reply and are closed (Step 9); post only after the user confirms the drafts
