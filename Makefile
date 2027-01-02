# ENV_FILE selects the build profile (default .env, the public build). The
# only other profile is dev (.env.dev, the app-dev default), which must set
# BUILD_FLAVOR=dev; it is baked into the binary and artifact names. Any other
# flavor is refused for every target: the corp build is retired (#1988).
# Mirror of the build-app.sh profile-selection guards: `-include` is silent on
# a missing file, which would bake empty credentials with exit 0 on the
# `make build`/`make install` paths that never reach the script.
# app-dev defaults to the dev profile; an explicit ENV_FILE=... on the
# command line or environment still wins (?= never overrides those).
ifneq ($(filter app-dev,$(MAKECMDGOALS)),)
ENV_FILE ?= .env.dev
endif
ENV_FILE ?= .env
-include $(ENV_FILE)
ifneq ($(ENV_FILE),.env)
ifeq ($(wildcard $(ENV_FILE)),)
$(error build profile '$(ENV_FILE)' not found)
endif
ifeq ($(strip $(BUILD_FLAVOR)),)
$(error build profile '$(ENV_FILE)' must set BUILD_FLAVOR)
endif
endif
# Mirror of build-app.sh's corp-flavor-check (ambient or from a profile).
ifneq ($(filter-out dev,$(strip $(BUILD_FLAVOR))),)
$(error BUILD_FLAVOR '$(strip $(BUILD_FLAVOR))': the corp build is retired (#1988) — only the public build (no BUILD_FLAVOR) or dev builds)
endif
export ENV_FILE
# -trimpath for every go invocation: without it the absolute worktree path is part of the
# build-cache key, so each worktree re-caches the whole module graph (docs/superpowers/specs/2026-11-25-build-cache-disk-design.md).
# A pre-set GOFLAGS (environment or `make GOFLAGS=...`) survives; -trimpath is appended once.
# `override` so a command-line value cannot replace this line and drop the flag.
override GOFLAGS := $(strip $(filter-out -trimpath,$(GOFLAGS)) -trimpath)
export GOFLAGS
# A local run leaves the Mac usable (#3432): four threads per Go process and a
# priority below the apps in front, as scripts/local-limits.sh does for the
# scripts. CI sets its own limits.
ifndef CI
GOMAXPROCS ?= 4
export GOMAXPROCS
LOW_PRIO := nice -n 10
# A local `swift test` is killed, with what it started, when it still runs
# after SWIFT_TEST_LIMIT seconds (the build counts): it has no limit of its
# own, and one hung test held a session for 2.5 hours. CI has step timeouts.
SWIFT_TEST_LIMIT ?= 1800
SWIFT_TEST_WATCH := bash "$(CURDIR)/scripts/run-limited.sh" $(SWIFT_TEST_LIMIT)
endif
# Every debug build of WatchtowerDesktop passes the same flags: a build without
# them recompiles everything the last one built. This one makes the driver
# compare a source's content, not its mtime, so a checkout, merge or rebase
# that only touched files recompiles nothing (as in ci.yml's Build step).
DESKTOP_SWIFT_FLAGS := -Xswiftc -enable-incremental-file-hashing
export WATCHTOWER_OAUTH_CLIENT_ID WATCHTOWER_OAUTH_CLIENT_SECRET RETIRED_SLACK_CLIENT_ID WATCHTOWER_GOOGLE_CLIENT_ID WATCHTOWER_GOOGLE_CLIENT_SECRET WATCHTOWER_JIRA_CLIENT_ID WATCHTOWER_JIRA_CLIENT_SECRET BUILD_FLAVOR

BINARY_NAME := watchtower
VERSION     ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo "dev")
COMMIT      ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo "unknown")
BUILD_DATE  ?= $(shell date -u +"%Y-%m-%dT%H:%M:%SZ")
OAUTH_ID    ?= $(WATCHTOWER_OAUTH_CLIENT_ID)
OAUTH_SECRET?= $(WATCHTOWER_OAUTH_CLIENT_SECRET)
GOOGLE_ID   ?= $(WATCHTOWER_GOOGLE_CLIENT_ID)
GOOGLE_SECRET?= $(WATCHTOWER_GOOGLE_CLIENT_SECRET)
JIRA_ID     ?= $(WATCHTOWER_JIRA_CLIENT_ID)
LINEAR_ID   ?= $(WATCHTOWER_LINEAR_CLIENT_ID)
JIRA_SECRET ?= $(WATCHTOWER_JIRA_CLIENT_SECRET)
LDFLAGS     := -ldflags "-X watchtower/cmd.Version=$(VERSION) -X watchtower/cmd.Commit=$(COMMIT) -X watchtower/cmd.BuildDate=$(BUILD_DATE) -X watchtower/cmd.BuildFlavor=$(BUILD_FLAVOR) -X watchtower/internal/auth.DefaultClientID=$(OAUTH_ID) -X watchtower/internal/auth.DefaultClientSecret=$(OAUTH_SECRET) -X watchtower/internal/auth.RetiredSharedClientID=$(RETIRED_SLACK_CLIENT_ID) -X watchtower/internal/calendar.DefaultGoogleClientID=$(GOOGLE_ID) -X watchtower/internal/calendar.DefaultGoogleClientSecret=$(GOOGLE_SECRET) -X watchtower/internal/jira.DefaultJiraClientID=$(JIRA_ID) -X watchtower/internal/jira.DefaultJiraClientSecret=$(JIRA_SECRET) -X watchtower/internal/linear.DefaultLinearClientID=$(LINEAR_ID) -X watchtower/internal/hub/identity.KeychainBuildFlag=false"

.PHONY: golangci-version-check build bridge-build test test-verbose test-cover cover-packages test-race race-packages test-codeindex-full lint lint-diff lint-swift lint-all install clean app app-dev dmg app-swap app-install test-swift test-swift-strict-pool kit-test chattext-test chat-test interface-test gen-interface gen-interface-check docs-check gen-agents e2e-vectors test-scripts hooks leak-check periphery periphery-check periphery-baseline release-check editor-bridge-check mobile-gen mobile-dd-check mobile-build mobile-test mobile-build-for-testing mobile-test-without-building mobile-run mobile-shots desktop-shots design-gallery mobile-archive mobile-appstore asc-key-check mobile-testflight mobile-testflight-upload testflight cloudkit-check cloudkit-subscriptions-deployed relay-go relay-proto relay-interop relay-interop-kit relay-interop-kit-hub hub-smoke hub-staging deck-plugin deck-test

build:
	go build $(LDFLAGS) -o $(BINARY_NAME) .

app dmg:
	./scripts/build-app.sh $(VERSION)

app-dev:
	./scripts/build-app.sh --dev $(VERSION)

# The CloudKit bridge helper alone (debug, unsigned: no iCloud), for a quick
# compile check; `make app` builds, embeds and signs the release one.
bridge-build:
	cd WatchtowerDesktop && swift build $(DESKTOP_SWIFT_FLAGS) --product WatchtowerCloudBridge

# `make app` builds into build.next/ and swaps it into build/ at the end; while
# the app runs from build/ the swap is deferred until you quit it and run
# `make app-swap` (WAIT=1 waits for the quit). `make app-install` copies
# build/Watchtower.app to INSTALL_DIR so build/ stays free for the next build.
INSTALL_DIR ?= /Applications
app-swap:
	./scripts/app-swap.sh

app-install:
	INSTALL_DIR="$(INSTALL_DIR)" ./scripts/app-install.sh

# 20m, as in coverage-gate.sh: watchtower/cmd runs its tests one by one, ~9.5 min
# alone, and Go stops a package at 10.
test:
	$(LOW_PRIO) go test ./... -timeout 20m

test-verbose:
	$(LOW_PRIO) go test ./... -v -timeout 20m

# The code index over the full grammar set (-tags codegrammars, the release
# build's). Plain `make test` and the inner loop stay untagged: they compile
# only the Go, Swift and Python grammars the index's own tests need.
test-codeindex-full:
	$(LOW_PRIO) go test -tags codegrammars ./internal/codeindex/...

# Coverage gate — fails when any package in coverage.thresholds
# regresses below its declared floor. Run after touching production
# code to confirm tests still cover the moved/changed paths.
# SHARD=K/N runs and checks only the K-th of N package slices (CI's go-test
# matrix); without SHARD everything runs, as before. `make cover-packages
# [SHARD=K/N]` prints a slice's list. The split lives in the script.
test-cover:
	SHARD='$(SHARD)' ./scripts/coverage-gate.sh

cover-packages:
	@SHARD='$(SHARD)' ./scripts/coverage-gate.sh --packages

# The race pass (CI on main pushes and workflow_dispatch, the release gate):
# every package but cmd (CLI glue over file-backed SQLite fixtures; its
# concurrency lives in internal/*). internal/db runs apart, without its
# migration and schema-snapshot tests: they replay goose migrations — one
# goroutine of SQL — and were 2 910 of the package's 3 170 s under -race
# (local, 2026-10-14), past the 25 m per-package timeout on a CI runner.
# They run without -race in test-cover. The skip matches top-level names, so
# an internal/db test of concurrency keeps those words out of its name.
# internal/db runs alongside the rest (as one invocation did before) and both
# results count; its log follows the rest's.
#
# SHARD=K/N runs only the K-th of N disjoint slices (CI's go-test-race matrix:
# 1/3, 2/3 and 3/3); without SHARD every package runs, as before. `make
# race-packages [SHARD=K/N]` prints a slice's list. The split is deterministic:
# the RACE_HEAVY packages first, in their listed order, then the rest in
# `go list` (sorted) order, dealt round-robin — package i goes to shard
# i mod N + 1. RACE_HEAVY is ordered so that dealing it in threes evens out
# the race-pass seconds per shard, the rest's included (CI, medians of four
# runs up to 2027-01-02: db 1269, harness/agy 684, hub/slices/sources 565,
# harness/opencode 535, workbenchfolders 403, dbencrypt 387, watchman 373,
# daemon 319, transporttest 318, automations 274, freshstart 213, hub 205 —
# ~3.4k package-seconds per shard; the list before this one put ~4.8k on 3/3,
# which ran into the step's 30 m).
# To rebalance, read the per-package seconds off a race run's log and reorder
# (or extend) the list so each shard's heavy sum stays level; a package new
# to the module needs nothing — it lands in a shard by itself.
RACE_SKIP := Migration|DownUp|SchemaGolden|DesktopTestSchema
RACE_HEAVY := hub/slices/sources db harness/agy harness/opencode dbencrypt workbenchfolders daemon transporttest watchman automations hub freshstart
RACE_PACKAGES = go list ./... | grep -v -e '^watchtower/cmd$$' | awk -v shard='$(SHARD)' -v heavy='$(RACE_HEAVY)' ' \
	{ pkgs[NR] = $$0; have[$$0] = 1 } \
	END { \
		if (shard == "") { for (i = 1; i <= NR; i++) print pkgs[i]; exit } \
		if (split(shard, kn, "/") != 2 || kn[1] !~ /^[0-9]+$$/ || kn[2] !~ /^[0-9]+$$/ || kn[1] < 1 || kn[1] > kn[2]) { \
			print "SHARD must be K/N with 1 <= K <= N, got " shard > "/dev/stderr"; exit 1 } \
		n = 0; nh = split(heavy, hs, " "); \
		for (j = 1; j <= nh; j++) { p = "watchtower/internal/" hs[j]; if (p in have && !(p in seen)) { seen[p] = 1; order[n++] = p } } \
		for (i = 1; i <= NR; i++) if (!(pkgs[i] in seen)) order[n++] = pkgs[i]; \
		for (i = 0; i < n; i++) if (i % kn[2] == kn[1] - 1) print order[i] \
	}'

race-packages:
	@$(RACE_PACKAGES)

test-race:
	@pkgs="$$($(RACE_PACKAGES))" || exit 1; \
	[ -n "$$pkgs" ] || { echo "test-race: no packages to test (did go list fail?)" >&2; exit 1; }; \
	db=0; rest=""; for p in $$pkgs; do if [ "$$p" = watchtower/internal/db ]; then db=1; else rest="$$rest $$p"; fi; done; \
	db_log="$$(mktemp)"; \
	if [ $$db -eq 1 ]; then $(LOW_PRIO) go test ./internal/db -race -count=1 -timeout 25m -skip '$(RACE_SKIP)' > "$$db_log" 2>&1 & db_pid=$$!; fi; \
	rc=0; if [ -n "$$rest" ]; then $(LOW_PRIO) go test $$rest -race -count=1 -timeout 25m || rc=$$?; fi; \
	db_rc=0; if [ $$db -eq 1 ]; then wait $$db_pid || db_rc=$$?; fi; \
	cat "$$db_log"; rm -f "$$db_log"; \
	[ $$rc -eq 0 ] && [ $$db_rc -eq 0 ]

# Inner-loop Swift tests: make test-swift FILTER=SomeTestClass runs only that
# class (a regex alternation works too: FILTER='ClassA|ClassB' — the recipe
# single-quotes it so the | never reaches the shell); without FILTER the full
# suite runs as before, followed by the mobile Kit suite (kit-test), the chat
# text package (chattext-test), the interface package (interface-test) and the
# chat package (chat-test), so the gate covers every package.
test-swift:
	cd WatchtowerDesktop && exec $(SWIFT_TEST_WATCH) $(LOW_PRIO) caffeinate -i swift test $(DESKTOP_SWIFT_FLAGS) $(if $(FILTER),--filter '$(FILTER)',)
	$(if $(FILTER),,caffeinate -i $(MAKE) kit-test)
	$(if $(FILTER),,caffeinate -i $(MAKE) chattext-test)
	$(if $(FILTER),,caffeinate -i $(MAKE) interface-test)
	$(if $(FILTER),,caffeinate -i $(MAKE) chat-test)

# Inner-loop tests for the shared mobile Kit package (WatchtowerSync +
# WatchtowerKit): make kit-test FILTER=SomeTestClass (a regex alternation
# works too). Without FILTER the whole Kit suite runs — it is small and links
# no ML stack.
kit-test:
	cd WatchtowerKit && exec $(SWIFT_TEST_WATCH) $(LOW_PRIO) swift test $(if $(FILTER),--filter '$(FILTER)',)

# Inner-loop tests for WatchtowerChatText (the chat text helpers shared by the
# Mac and the phone, no GRDB, no ML stack): make chattext-test FILTER=SomeTestClass.
chattext-test:
	cd WatchtowerChatText && exec $(SWIFT_TEST_WATCH) $(LOW_PRIO) swift test $(if $(FILTER),--filter '$(FILTER)',)

# Inner-loop tests for WatchtowerInterface (the tower interface's Swift side,
# Foundation only): make interface-test FILTER=SomeTestClass. Its generated
# GoldenRoundTripTests read internal/tower/api/testdata.
interface-test:
	cd WatchtowerInterface && exec $(SWIFT_TEST_WATCH) $(LOW_PRIO) swift test $(if $(FILTER),--filter '$(FILTER)',)

# Writes the tower interface's generated files (WatchtowerInterface/.../Generated,
# internal/tower/interface_version.go) from the commands internal/tower/commands
# registers; gen-interface-check exits 1 with a diff when they are out of date.
gen-interface:
	go run ./internal/tower/gen -root .

gen-interface-check:
	go run ./internal/tower/gen -root . -check
	go run ./internal/harness/agentsjson/gen -root . -check

# Writes the bundled agent_capabilities.json (internal/sessionagent and the
# Kit's Resources, the same bytes) and the Desktop's generated Swift (the
# bundled registry string, the tests' agent fixtures) and the modules' own
# provider rows (internal/providers/caps/module_rows.json) and the chat's
# sign-in commands (WatchtowerChatText's SignInCommands.generated.swift) from
# the harness registry; the check runs in gen-interface-check.
gen-agents:
	go run ./internal/harness/agentsjson/gen -root .

# Inner-loop tests for WatchtowerChat (ChatWire: the chat wire models, operations
# and stores; ChatUI: the chat views and models; both shared by the Mac and the
# phone, no ML stack): make chat-test FILTER=SomeTestClass.
chat-test:
	cd WatchtowerChat && exec $(SWIFT_TEST_WATCH) $(LOW_PRIO) swift test $(if $(FILTER),--filter '$(FILTER)',)

# The Kit E2E vectors the Go hub's golden tests read: padding, envelope, kdf,
# hpke-envelope and asset .json in WatchtowerKit/Tests/Fixtures/e2e
# (hpke-rfc9180-a21.json is hand-transcribed from the RFC, never regenerated).
# The first run regenerates them (each vector test fails with "regenerated" on
# purpose, so its exit code is ignored); the second run verifies the new files.
# The leading "\." and trailing "/" anchor whole class names (no Replica*EnvelopeTests).
E2E_VECTOR_TESTS := \.(E2EPaddingVectorTests|HPKEEnvelopeVectorTests|EnvelopeTests|E2EKeyDerivationTests|ChunkedAssetCipherTests)/
e2e-vectors:  ## regenerate the Kit E2E vectors (expected XCTFail "regenerated"), then verify
	-WT_E2E_REGENERATE=1 $(MAKE) kit-test FILTER='$(E2E_VECTOR_TESTS)'
	$(MAKE) kit-test FILTER='$(E2E_VECTOR_TESTS)'

# iPhone app (WatchtowerMobile, an xcodegen project). Simulator device for
# the mobile targets; override: make mobile-run SIM="iPhone 17e".
SIM ?= iPhone 18 Pro
MOBILE_PROJ := WatchtowerMobile/WatchtowerMobile.xcodeproj
MOBILE_DEST := platform=iOS Simulator,name=$(SIM)
# Explicit precompiled modules go stale between the build and test xcodebuild runs
# sharing DerivedData (SQLCipher-<hash>.pcm, then "missing required module
# 'GRDBSQLCipher'"), so every phone xcodebuild turns them off (#1822).
# Every phone xcodebuild builds into a per-checkout DerivedData (MOBILE_DD, default
# WatchtowerMobile/DerivedData, gitignored; not under build/, which make app
# replaces wholesale) so parallel worktrees do not share Xcode's global
# one; point it elsewhere with MOBILE_DD=<dir>. MOBILE_XCB_EXTRA adds more
# xcodebuild arguments, but not -derivedDataPath. mobile-archive and
# mobile-testflight keep Xcode's default folder.
MOBILE_DD ?= WatchtowerMobile/DerivedData
MOBILE_XCB := SWIFT_ENABLE_EXPLICIT_MODULES=NO -derivedDataPath "$(MOBILE_DD)" $(MOBILE_XCB_EXTRA)

# Checked by the recipes that use $(MOBILE_XCB), not at parse time, so a stray
# MOBILE_XCB_EXTRA in the environment cannot break unrelated targets.
mobile-dd-check:
ifneq (,$(findstring -derivedDataPath,$(MOBILE_XCB_EXTRA)))
	$(error MOBILE_XCB_EXTRA must not carry -derivedDataPath; pass MOBILE_DD=<dir> instead)
endif
	@:
MOBILE_BUNDLE_ID := com.aiwatchtowers.watchtower.mobile
# make mobile-test MOBILE_FILTER=SomeTestClass runs only that class; an
# alternation (MOBILE_FILTER='ClassA|ClassB') becomes one -only-testing per class.
MOBILE_ONLY := $(foreach t,$(subst |, ,$(MOBILE_FILTER)),-only-testing:WatchtowerMobileTests/$(t))

# Regenerates WatchtowerMobile.xcodeproj from project.yml (never hand-edit it).
mobile-gen:
	cd WatchtowerMobile && xcodegen generate

mobile-build: mobile-dd-check
	$(LOW_PRIO) xcodebuild build -project $(MOBILE_PROJ) -scheme WatchtowerMobile \
		-destination '$(MOBILE_DEST)' CODE_SIGNING_ALLOWED=NO $(MOBILE_XCB)

# The test host shares one on-disk replica with the simulator's installed app
# (spec §10), so the recipe boots the simulator and uninstalls the app first:
# a stale replica would fail ReplicaWiringTests' exact counts.
# Signed to run locally with test-only simulated entitlements, not unsigned: storekitd refuses SKTestSession
# otherwise (StoreKitRelayStoreTests; see WatchtowerMobile/StoreKitTesting.entitlements).
# A test that runs longer than MOBILE_TEST_LIMIT fails and the run goes on: without a limit one hung test
# holds the whole run for ever. XCTest rounds the limit up to whole minutes.
MOBILE_TEST_LIMIT := 120
# The build settings of a phone test build. xcodebuild reuses a build only when
# the settings match, so mobile-test and the build-for-testing /
# test-without-building pair below all take them from here.
MOBILE_TEST_SETTINGS = CODE_SIGNING_ALLOWED=YES CODE_SIGNING_REQUIRED=NO CODE_SIGN_IDENTITY=- \
	CODE_SIGN_ENTITLEMENTS="$(CURDIR)/WatchtowerMobile/StoreKitTesting.entitlements"
MOBILE_XCB_DEST = '$(MOBILE_DEST)'
MOBILE_TEST_XCB = -project $(MOBILE_PROJ) -scheme WatchtowerMobile -destination $(MOBILE_XCB_DEST) \
	$(MOBILE_TEST_SETTINGS) $(MOBILE_XCB)
MOBILE_TEST_RUN = -test-timeouts-enabled YES -default-test-execution-time-allowance $(MOBILE_TEST_LIMIT) \
	-maximum-test-execution-time-allowance $(MOBILE_TEST_LIMIT) $(MOBILE_ONLY)
mobile-test: mobile-dd-check
	xcrun simctl boot "$(SIM)" 2>/dev/null || true
	xcrun simctl uninstall "$(SIM)" $(MOBILE_BUNDLE_ID) 2>/dev/null || true
	$(LOW_PRIO) xcodebuild test $(MOBILE_TEST_XCB) $(MOBILE_TEST_RUN)

# mobile-test in two halves, so CI compiles once and still reports a compile
# error and a test failure in different steps. The second half compiles nothing:
# it runs what the first left in MOBILE_DD (stale if the sources changed since,
# an error if there is nothing). The first half starts the simulator so that it
# warms up during the compile; the second waits for the boot to finish, or its
# first tests would spend their time limit on a simulator still starting. Both
# look the device up from MOBILE_DEST and hand simctl and xcodebuild the one
# UDID; a destination that names no simulator goes to xcodebuild as it is.
# The second half can run the test classes on MOBILE_TEST_WORKERS clones of that
# simulator at once, made after it has booted; the default is one stream on the
# simulator itself, like mobile-test. CI passes its number in ci.yml.
MOBILE_TEST_WORKERS ?= 1
MOBILE_TEST_PARALLEL = $(if $(filter-out 1,$(MOBILE_TEST_WORKERS)),-parallel-testing-enabled YES -parallel-testing-worker-count $(MOBILE_TEST_WORKERS))
MOBILE_SIM_UDID = udid="$$(python3 scripts/mobile-sim-udid.py '$(MOBILE_DEST)')" || exit 1; dest='$(MOBILE_DEST)'
mobile-build-for-testing mobile-test-without-building: MOBILE_XCB_DEST = "$$dest"
mobile-build-for-testing: mobile-dd-check
	$(MOBILE_SIM_UDID); [ -z "$$udid" ] || { dest="platform=iOS Simulator,id=$$udid"; \
		xcrun simctl boot "$$udid" 2>/dev/null || true; }; \
		$(LOW_PRIO) xcodebuild build-for-testing $(MOBILE_TEST_XCB)

mobile-test-without-building: mobile-dd-check
	$(MOBILE_SIM_UDID); [ -z "$$udid" ] || { dest="platform=iOS Simulator,id=$$udid"; \
		xcrun simctl bootstatus "$$udid" -b || exit 1; \
		xcrun simctl uninstall "$$udid" $(MOBILE_BUNDLE_ID) 2>/dev/null || true; }; \
		$(LOW_PRIO) xcodebuild test-without-building $(MOBILE_TEST_XCB) $(MOBILE_TEST_RUN) $(MOBILE_TEST_PARALLEL)

# Build, boot the simulator, install and launch: the mobile app-dev.
mobile-run: mobile-dd-check mobile-build
	xcrun simctl boot "$(SIM)" 2>/dev/null || true
	open -a Simulator
	xcrun simctl install "$(SIM)" "$$(xcodebuild -project $(MOBILE_PROJ) -scheme WatchtowerMobile -destination '$(MOBILE_DEST)' $(MOBILE_XCB) -showBuildSettings 2>/dev/null | awk '/ BUILT_PRODUCTS_DIR =/{sub(/^[^=]*= /,"");d=$$0} / FULL_PRODUCT_NAME =/{sub(/^[^=]*= /,"");n=$$0} END{print d "/" n}')"
	xcrun simctl launch "$(SIM)" $(MOBILE_BUNDLE_ID)

# The design pass's screenshot tour (WatchtowerMobile/Tests/ScreenshotTourTests.swift):
# every demo screen in light and dark mode as PNGs plus an INDEX.md, written
# to SHOTS_DIR (under the gitignored build/). Compare a before and an after
# set by eye; nothing asserts pixels. xcodebuild hands TEST_RUNNER_-prefixed
# variables to the test process with the prefix stripped.
SHOTS_DIR ?= build/mobile-shots
# SHOTS_ONLY=relay-phase4 runs only the relay client Phase 4 frames (S01 upward), into the same folder;
# SHOTS_ONLY=relay-phase5 only the Phase 5 frames (S58 upward).
# SHOTS_ONLY=chat only the Chats tab's frames (C1a upward, iPhone chat mockups 1a–1j).
# SHOTS_ONLY=inbox only the Inbox tab's frames (inbox-*, mobile Inbox mockups §§1–6).
# SHOTS_ONLY=spec-review only the Sessions tab with a session in Spec review (board #1945).
# SHOTS_ONLY=inbox-approval only the Inbox approval card's mockups (inbox-approval-*, mobile Inbox spec §12).
# SHOTS_ONLY=workchat-agents only the session chat's agents sheet mockups (#2065, P1–P4).
# SHOTS_ONLY=start-form only the automation start form sheet (start-form-*, #2683).
# SHOTS_ONLY=watchman only the Watchman frames (watchman-*: the setup card and section, watchman-settings mockup 4; Project setup and the merge cards on Sessions, One Watchman #3058).
# SHOTS_ONLY=watchman-start only the start of Watchman from the phone (watchman-start-*, phone-watchman mockup E–R, #3675).
# SHOTS_ONLY=watchman-mode only the Watchman mode's session screens (watchman-mode-*, watchman-mode mockup 7).
# SHOTS_ONLY=review-questions only a review with questions answered without a verdict (#1260, P1–P2).
# SHOTS_ONLY=usage only the usage frames (U1–U13: the Inbox line, the Apps tile and the Usage screen with This Mac, #2819).
# SHOTS_ONLY=session-close only the phone session close frames (session-close-*, #2831).
# SHOTS_ONLY=aoh-phase1 only the always-on host Phase 1 mockups (aoh-phone-*, board #2903).
# SHOTS_ONLY=notifications only Settings → Notifications in its four states (notifications-*, the notifications mockup's iPhone frames).
# SHOTS_ONLY=first-sync only the first sync's screen and the Inbox strip (first-sync-*, #3549).
SHOTS_ONLY ?=
mobile-shots: mobile-dd-check
	xcrun simctl boot "$(SIM)" 2>/dev/null || true
	xcrun simctl uninstall "$(SIM)" $(MOBILE_BUNDLE_ID) 2>/dev/null || true
	mkdir -p "$(SHOTS_DIR)"
	TEST_RUNNER_WATCHTOWER_SHOTS_ONLY="$(SHOTS_ONLY)" TEST_RUNNER_WATCHTOWER_SHOTS_DIR="$(abspath $(SHOTS_DIR))" $(LOW_PRIO) xcodebuild test -project $(MOBILE_PROJ) \
		-scheme WatchtowerMobile -destination '$(MOBILE_DEST)' CODE_SIGNING_ALLOWED=NO $(MOBILE_XCB) \
		-only-testing:WatchtowerMobileTests/ScreenshotTourTests$(if $(filter relay-phase5,$(SHOTS_ONLY)),/testTheRelayPhase5Shots,$(if $(filter chat,$(SHOTS_ONLY)),/testTheChatShots,$(if $(filter inbox,$(SHOTS_ONLY)),/testTheInboxShots,$(if $(filter inbox-approval,$(SHOTS_ONLY)),/testTheInboxApprovalMockShots,$(if $(filter spec-review,$(SHOTS_ONLY)),/testTheSpecReviewShots,$(if $(filter workchat-agents,$(SHOTS_ONLY)),/testTheWorkchatAgentsShots,$(if $(filter watchman,$(SHOTS_ONLY)),/testTheWatchmanShots,$(if $(filter watchman-start,$(SHOTS_ONLY)),/testTheWatchmanStartShots,$(if $(filter watchman-mode,$(SHOTS_ONLY)),/testTheWatchmanModeShots,$(if $(filter review-questions,$(SHOTS_ONLY)),/testTheReviewQuestionsShots,$(if $(filter usage,$(SHOTS_ONLY)),/testTheUsageShots,$(if $(filter session-close,$(SHOTS_ONLY)),/testTheSessionCloseShots,$(if $(filter aoh-phase1,$(SHOTS_ONLY)),/testTheAOHPhase1MockShots,$(if $(filter notifications,$(SHOTS_ONLY)),/testTheNotificationsShots,$(if $(filter start-form,$(SHOTS_ONLY)),/testTheStartFormShots,$(if $(filter first-sync,$(SHOTS_ONLY)),/testTheFirstSyncShots,$(if $(SHOTS_ONLY),/testTheRelayPhase4Shots)))))))))))))))))

# The Desktop style guide's shots (WatchtowerDesktop/Tests/DesignShots, #719):
# every DesignShotCatalog entry in light and dark mode as PNGs, written to
# DESKTOP_SHOTS (under the gitignored build/). Compare a before and an after
# set by eye; nothing asserts pixels. Its own variable, so mobile-shots keeps
# SHOTS_DIR's default.
DESKTOP_SHOTS ?= build/desktop-shots
desktop-shots:
	mkdir -p "$(DESKTOP_SHOTS)"
	cd WatchtowerDesktop && DESKTOP_SHOTS_DIR="$(abspath $(DESKTOP_SHOTS))" exec $(SWIFT_TEST_WATCH) $(LOW_PRIO) caffeinate -i swift test $(DESKTOP_SWIFT_FLAGS) --filter DesignShotsTests

# The design gallery (#760): a separate window over the Desktop design kit,
# one page per token, component and pattern. Never part of the app bundle.
design-gallery:
	cd WatchtowerDesktop && swift run $(DESKTOP_SWIFT_FLAGS) DesignGallery

# TestFlight archive: a Release archive for generic iOS plus an .ipa export
# through the committed ExportOptions.plist. Needs the gitignored
# WatchtowerMobile/Signing.xcconfig (a real DEVELOPMENT_TEAM). The build
# number is the Unix time of the archive, so every upload is unique and newer
# than the last one (App Store Connect refuses a reused or lower number); the
# command line overrides it for the app and both extensions alike. Pin it with
# make mobile-archive MOBILE_BUILD_NUMBER=N. The version (MARKETING_VERSION)
# is the Mac's VERSION without the v, cut to x.y.z because iOS takes at most
# three numbers: git describe's v0.15.0-12-g<sha>-dirty gives 0.15.0, and a
# release's make testflight VERSION=0.16.0 gives 0.16.0, the same number its
# make app VERSION=0.16.0 stamps on the Mac. Override with MOBILE_VERSION=x.y.z.
# make mobile-archive on its own is dark (no relay origin). MOBILE_ARCHIVE_SETTINGS
# is empty here; only mobile-testflight (the staging origin, ask #1156) and
# mobile-appstore (the production origin, ask #2814) fill it.
# MOBILE_OUT is where the archive and its exports go (default build/). /release
# points it outside build/ (e.g. build-mobile/), because make app, running at
# the same time, swaps build.next/ into build/ at its end and would move a
# TestFlight archive there away mid-upload. MOBILE_NO_EXPORT=1 skips the local
# .ipa export (mobile-testflight sets it: its upload export signs the same way).
MOBILE_OUT ?= build
MOBILE_ARCHIVE := $(MOBILE_OUT)/WatchtowerMobile.xcarchive
MOBILE_EXPORT := $(MOBILE_OUT)/WatchtowerMobile-export
ifndef MOBILE_BUILD_NUMBER
MOBILE_BUILD_NUMBER := $(shell date -u +%s)
endif
ifndef MOBILE_VERSION
MOBILE_VERSION := $(shell echo '$(VERSION)' | sed -E 's/^v//; s/^([0-9]+(\.[0-9]+){0,2}).*/\1/')
endif
mobile-archive:
	@if [ ! -f WatchtowerMobile/Signing.xcconfig ]; then \
		echo "error: WatchtowerMobile/Signing.xcconfig not found; archiving needs a real signing identity."; \
		echo ""; \
		echo "  1. cp WatchtowerMobile/Signing.xcconfig.template WatchtowerMobile/Signing.xcconfig"; \
		echo "  2. Fill in DEVELOPMENT_TEAM (developer.apple.com > Membership)."; \
		echo "  3. One-time: open WatchtowerMobile/WatchtowerMobile.xcodeproj in Xcode with"; \
		echo "     automatic signing so it registers the iCloud container, the app group"; \
		echo "     and the provisioning profiles."; \
		echo ""; \
		echo "Signing.xcconfig is gitignored on purpose: never commit a team ID."; \
		exit 1; \
	fi
	@if ! echo "$(MOBILE_VERSION)" | grep -Eq '^[0-9]+(\.[0-9]+){0,2}$$'; then \
		echo "error: version '$(MOBILE_VERSION)' is not x.y.z (VERSION=$(VERSION)); pass VERSION=x.y.z or MOBILE_VERSION=x.y.z"; \
		exit 1; \
	fi
	xcodebuild archive -project $(MOBILE_PROJ) -scheme WatchtowerMobile \
		-configuration Release -destination 'generic/platform=iOS' \
		-archivePath $(MOBILE_ARCHIVE) $(MOBILE_ARCHIVE_AUTH) \
		CURRENT_PROJECT_VERSION=$(MOBILE_BUILD_NUMBER) MARKETING_VERSION=$(MOBILE_VERSION) \
		$(MOBILE_ARCHIVE_SETTINGS)
	$(if $(MOBILE_NO_EXPORT),,xcodebuild -exportArchive -archivePath $(MOBILE_ARCHIVE) \
		-exportOptionsPlist WatchtowerMobile/ExportOptions.plist \
		-exportPath $(MOBILE_EXPORT) $(MOBILE_ARCHIVE_AUTH))
	@echo "Archived $(MOBILE_VERSION) ($(MOBILE_BUILD_NUMBER)): $(if $(MOBILE_NO_EXPORT),$(MOBILE_ARCHIVE),$(MOBILE_EXPORT))"

# Archive and upload to App Store Connect; the build then shows up in
# TestFlight once Apple has processed it. Authenticates with an App Store
# Connect API key that lives outside the repo (the repo is public):
#   ~/.appstoreconnect/private_keys/AuthKey_<KEY_ID>.p8
#   ~/.appstoreconnect/watchtower.mk with ASC_KEY_ID := ... and ASC_ISSUER_ID := ...
# (or the two as environment variables). It first runs cloudkit-check
# (SKIP_CLOUDKIT_CHECK=1 skips it). The upload re-exports the archive
# with destination=upload; the key (Admin role) also lets xcodebuild mint the
# certificates and profiles the archive and the App Store export need.
# Fails when CloudKit Production lacks record types or fields Development has
# (deployed only by hand in the CloudKit Console; cktool cannot), and until
# the owner records the query subscription types as deployed
# (make cloudkit-subscriptions-deployed; cktool cannot read them, #1749).
# Needs a management token saved once: xcrun cktool save-token --type management.
cloudkit-check:
	bash scripts/cloudkit-schema-check.sh

# Records that the query subscription types cloudkit-check lists were deployed
# to Production (cktool cannot read them; see the script's header).
cloudkit-subscriptions-deployed:
	bash scripts/cloudkit-schema-check.sh --subscriptions-deployed

-include $(HOME)/.appstoreconnect/watchtower.mk
ASC_KEY_ID ?=
ASC_ISSUER_ID ?=
ASC_KEY_PATH ?= $(HOME)/.appstoreconnect/private_keys/AuthKey_$(ASC_KEY_ID).p8
ASC_AUTH = -allowProvisioningUpdates -authenticationKeyPath "$(ASC_KEY_PATH)" \
	-authenticationKeyID "$(ASC_KEY_ID)" -authenticationKeyIssuerID "$(ASC_ISSUER_ID)"
# The App Store Connect API key the upload targets authenticate with.
asc-key-check:
	@if [ -z "$(ASC_KEY_ID)" ] || [ -z "$(ASC_ISSUER_ID)" ]; then \
		echo "error: ASC_KEY_ID and ASC_ISSUER_ID are not set."; \
		echo "  Put them in ~/.appstoreconnect/watchtower.mk:"; \
		echo "    ASC_KEY_ID := <key id>"; \
		echo "    ASC_ISSUER_ID := <issuer id>"; \
		echo "  (App Store Connect > Users and Access > Integrations > App Store Connect API)"; \
		exit 1; \
	fi
	@if [ ! -f "$(ASC_KEY_PATH)" ]; then \
		echo "error: API key not found at $(ASC_KEY_PATH)"; \
		exit 1; \
	fi

# Every TestFlight build talks to the staging relay (ask #1156): the origin
# comes from RELAY_TESTFLIGHT_ORIGIN_FILE, a file outside the repo holding one
# https://host[:port] line, read and checked by scripts/relay-origin.sh.
# A missing or malformed file fails the upload; RELAY_TESTFLIGHT_DARK=1 uploads
# a dark build on purpose. The command-line setting beats project.yml's
# Release "" for the archive action. Never send a TestFlight build to App Store
# review: it carries the staging origin; review gets make mobile-appstore.
RELAY_TESTFLIGHT_ORIGIN_FILE ?= $(HOME)/.config/watchtower/relay-testflight-origin
RELAY_TESTFLIGHT_DARK ?=
testflight: mobile-testflight
mobile-testflight:
	@bash scripts/relay-origin.sh testflight "$(RELAY_TESTFLIGHT_ORIGIN_FILE)" "$(RELAY_TESTFLIGHT_DARK)" > /dev/null
	@$(MAKE) --no-print-directory asc-key-check
	@if [ -z "$(SKIP_CLOUDKIT_CHECK)" ]; then bash scripts/cloudkit-schema-check.sh; fi
	origin=$$(bash scripts/relay-origin.sh testflight "$(RELAY_TESTFLIGHT_ORIGIN_FILE)" "$(RELAY_TESTFLIGHT_DARK)") && \
	$(MAKE) mobile-archive MOBILE_BUILD_NUMBER=$(MOBILE_BUILD_NUMBER) MOBILE_VERSION=$(MOBILE_VERSION) MOBILE_ARCHIVE_AUTH='$(ASC_AUTH)' MOBILE_NO_EXPORT=1 \
		MOBILE_ARCHIVE_SETTINGS="WATCHTOWER_RELAY_ORIGIN=$$origin"
	$(if $(TESTFLIGHT_ARCHIVE_ONLY),@echo "Archived for TestFlight (not uploaded); make mobile-testflight-upload MOBILE_OUT=$(MOBILE_OUT) MOBILE_VERSION=$(MOBILE_VERSION) uploads it.",$(MAKE) mobile-testflight-upload SKIP_CLOUDKIT_CHECK=1)

# The App Store build (ask #2814): the one build sent to App Store review. It
# talks to the production relay; the origin comes from RELAY_APPSTORE_ORIGIN_FILE,
# a file outside the repo holding one https://host[:port] line, read and checked
# by scripts/relay-origin.sh, which also refuses the TestFlight file's (staging)
# origin. A missing or malformed file fails; there is no dark mode (a dark App
# Store build is a plain make mobile-archive). It archives into APPSTORE_OUT, not
# MOBILE_OUT, so a TestFlight archive is never uploaded in its place, and uploads
# through mobile-testflight-upload (the same App Store Connect upload);
# APPSTORE_ARCHIVE_ONLY=1 stops before the upload. Submit for review only the
# build number this target prints.
RELAY_APPSTORE_ORIGIN_FILE ?= $(HOME)/.config/watchtower/relay-appstore-origin
APPSTORE_OUT ?= build-appstore
mobile-appstore:
	@bash scripts/relay-origin.sh appstore "$(RELAY_APPSTORE_ORIGIN_FILE)" "$(RELAY_TESTFLIGHT_ORIGIN_FILE)" > /dev/null
	@$(MAKE) --no-print-directory asc-key-check
	@if [ -z "$(SKIP_CLOUDKIT_CHECK)" ]; then bash scripts/cloudkit-schema-check.sh; fi
	origin=$$(bash scripts/relay-origin.sh appstore "$(RELAY_APPSTORE_ORIGIN_FILE)" "$(RELAY_TESTFLIGHT_ORIGIN_FILE)") && \
	$(MAKE) mobile-archive MOBILE_OUT=$(APPSTORE_OUT) MOBILE_BUILD_NUMBER=$(MOBILE_BUILD_NUMBER) MOBILE_VERSION=$(MOBILE_VERSION) MOBILE_ARCHIVE_AUTH='$(ASC_AUTH)' MOBILE_NO_EXPORT=1 \
		MOBILE_ARCHIVE_SETTINGS="WATCHTOWER_RELAY_ORIGIN=$$origin"
	$(if $(APPSTORE_ARCHIVE_ONLY),@echo "Archived for the App Store (not uploaded); make mobile-testflight-upload MOBILE_OUT=$(APPSTORE_OUT) APPSTORE_OUT=$(APPSTORE_OUT) RELAY_APPSTORE_ORIGIN_FILE=$(RELAY_APPSTORE_ORIGIN_FILE) RELAY_TESTFLIGHT_ORIGIN_FILE=$(RELAY_TESTFLIGHT_ORIGIN_FILE) MOBILE_VERSION=$(MOBILE_VERSION) uploads it.",$(MAKE) mobile-testflight-upload MOBILE_OUT=$(APPSTORE_OUT) APPSTORE_OUT=$(APPSTORE_OUT) SKIP_CLOUDKIT_CHECK=1)
	@echo "App Store build: $(MOBILE_VERSION) ($(MOBILE_BUILD_NUMBER)). Submit this build number for review, never a TestFlight one."

# Uploads the archive mobile-testflight (MOBILE_OUT) or mobile-appstore
# (APPSTORE_OUT) made. TESTFLIGHT_ARCHIVE_ONLY=1 / APPSTORE_ARCHIVE_ONLY=1 stop
# before this step, so /release archives while the Mac builds and uploads only
# once the user has approved the release. Pass the same MOBILE_OUT as the
# archive. An archive in APPSTORE_OUT is uploaded only when the app inside it
# carries the App Store origin, so a staging archive put there is refused.
# Xcode keeps the archive's build number (manageAppVersionAndBuildNumber off),
# so the number printed is the one App Store Connect gets.
mobile-testflight-upload: asc-key-check
	@if [ ! -d "$(MOBILE_ARCHIVE)" ]; then \
		if [ "$(MOBILE_OUT)" = "$(APPSTORE_OUT)" ]; then maker="make mobile-appstore APPSTORE_ARCHIVE_ONLY=1"; else maker="make mobile-testflight TESTFLIGHT_ARCHIVE_ONLY=1 MOBILE_OUT=$(MOBILE_OUT)"; fi; \
		echo "error: no archive at $(MOBILE_ARCHIVE); $$maker makes one"; exit 1; \
	fi
	@if [ -d "$(APPSTORE_OUT)" ] && [ "$$(cd "$(MOBILE_OUT)" && pwd -P)" = "$$(cd "$(APPSTORE_OUT)" && pwd -P)" ]; then \
		want=$$(bash scripts/relay-origin.sh appstore "$(RELAY_APPSTORE_ORIGIN_FILE)" "$(RELAY_TESTFLIGHT_ORIGIN_FILE)") || exit 1; \
		have=$$(/usr/libexec/PlistBuddy -c 'Print :WTRelayOrigin' "$(MOBILE_ARCHIVE)"/Products/Applications/*.app/Info.plist) || exit 1; \
		if [ "$$have" != "$$want" ]; then \
			echo "error: the app in $(MOBILE_ARCHIVE) carries relay origin '$$have', not the App Store one ($$want); make mobile-appstore archives it again"; exit 1; \
		fi; \
	fi
	@if [ -z "$(SKIP_CLOUDKIT_CHECK)" ]; then bash scripts/cloudkit-schema-check.sh; fi
	@have=$$(/usr/libexec/PlistBuddy -c 'Print :ApplicationProperties:CFBundleShortVersionString' $(MOBILE_ARCHIVE)/Info.plist); \
	if [ "$$have" != "$(MOBILE_VERSION)" ]; then \
		echo "error: $(MOBILE_ARCHIVE) is version $$have, not $(MOBILE_VERSION) (a stale archive?); archive again or pass VERSION=$$have"; exit 1; \
	fi
	cp WatchtowerMobile/ExportOptions.plist $(MOBILE_OUT)/ExportOptions-upload.plist
	plutil -replace destination -string upload $(MOBILE_OUT)/ExportOptions-upload.plist
	plutil -replace manageAppVersionAndBuildNumber -bool NO $(MOBILE_OUT)/ExportOptions-upload.plist
	xcodebuild -exportArchive -archivePath $(MOBILE_ARCHIVE) \
		-exportOptionsPlist $(MOBILE_OUT)/ExportOptions-upload.plist \
		-exportPath $(MOBILE_EXPORT)-upload $(ASC_AUTH)
	@plist=$(MOBILE_ARCHIVE)/Info.plist; \
	echo "Uploaded $$(/usr/libexec/PlistBuddy -c 'Print :ApplicationProperties:CFBundleShortVersionString' $$plist) ($$(/usr/libexec/PlistBuddy -c 'Print :ApplicationProperties:CFBundleVersion' $$plist)); it appears in TestFlight after processing."

# The suites that spawn child processes, on a one-thread Swift concurrency
# pool: a blocking pipe read or waitUntilExit on a pool thread (instead of
# ProcessPipes' own threads) hangs or times out here, as it did on the 3-core
# CI runner. Runs after a test build (--skip-build); CI runs it in Swift Test.
# A new suite that spawns a child process belongs in this list.
STRICT_POOL_SUITES = ProcessPipes|CLIRunner|JiraBoardsCLITests|DaemonManager|UpdateService|FoundationChatSessionProcessTests|CodeCLIProcessTests|CodeIndexCenterTests|CodeNavRealCLITests|OpenQuicklyCenterTests|CodeUsagesCenterTests|CodeNavQuitTests|AssistantConnectorsModelTests
test-swift-strict-pool:
	cd WatchtowerDesktop && LIBDISPATCH_COOPERATIVE_POOL_STRICT=1 exec $(SWIFT_TEST_WATCH) $(LOW_PRIO) swift test $(DESKTOP_SWIFT_FLAGS) --skip-build --filter '$(STRICT_POOL_SUITES)'

# Shell-level tests for build-app.sh and the app-swap/app-install scripts. They
# extract marked blocks or run the scripts in a temp tree against stubbed
# binaries — no real build, no codesign. The self-hosted runner setup needs
# sudo, so it gets only a syntax check.
test-scripts:
	@# bash 3.2 exits 0 on a syntax error in a script with an EXIT trap.
	@rc=0; for t in scripts/tests/test-*.sh; do \
	  bash -n "$$t" || { echo "test-scripts: syntax error in $$t"; rc=1; }; \
	done; \
	exit $$rc
	@rc=0; for t in scripts/tests/test-*.sh; do \
	  echo "==> $$t"; \
	  bash "$$t" || rc=1; \
	done; \
	echo "==> bash -n scripts/ci-runner/setup-mac-runner.sh"; \
	bash -n scripts/ci-runner/setup-mac-runner.sh || rc=1; \
	echo "==> bash -n scripts/ci-runner/trim-ci-caches.sh"; \
	bash -n scripts/ci-runner/trim-ci-caches.sh || rc=1; \
	exit $$rc

# The Stream Deck plugin (streamdeck/): its Node tests, and the installable
# build/Watchtower.streamDeckPlugin (opening it installs it).
deck-test:
	$(LOW_PRIO) node --test streamdeck/test/*.test.js

deck-plugin:
	python3 streamdeck/build.py

# Copies the hosted relay's Go client + proto into internal/hub/transport/relay,
# pinned to REF (default: the commit in that dir's VERSION). Refuses a dirty or
# unpinned RELAY checkout. Public CI never runs it (Go hub design §6.1).
RELAY ?= ../relay
REF ?=
relay-go:
	bash scripts/relay-go.sh "$(RELAY)" $(REF)

# Copies the hosted relay's relay.proto into WatchtowerKit/Sources/WatchtowerRelayProto
# and generates its Swift, pinned to the commit in that folder's VERSION (pass
# REF=<commit> to move the pin). Needs buf; see scripts/relay-proto.sh.
relay-proto:
	bash scripts/relay-proto.sh "$(RELAY)" $(REF)

# Runs the Go hub's interop tests (internal/hub/interop_test.go, build tag
# interop) against the relay's local stand: `wrangler dev` from
# $(RELAY)/worker in its own process group (needs Node and `npm ci` there),
# killed and waited for on exit, failure and signal. Any relay dir works; it
# warns when a git checkout is not at the vendored client's pin. KIT=1
# (macOS) runs the Kit suite's GoHubInteropTests against a live headless hub
# on the stand instead (see the script's header).
KIT ?=
relay-interop:
	KIT="$(KIT)" bash scripts/relay-interop.sh "$(RELAY)"

# The headless hub smoke test (cmd/hub_headless_smoke_test.go, build tag
# smoke): builds the binary, runs `sync --daemon` against an in-process fake
# relay and session host, pairs a Go phone from the terminal-free `hub pair`
# stream, starts a stub claude session and types one line into it. Live mode
# on Linux, the test workspace mode on darwin. CI runs it on amd64 and arm64.
hub-smoke:
	$(LOW_PRIO) go test -tags smoke ./cmd -run TestHeadlessSmoke -timeout 5m

# The relay client Phase 5 staging run's headless hub (ask #1077): the binary
# with a 10-minute relay epoch (or WATCHTOWER_RELAYSTAGING_EPOCH) and 30-minute
# retention, for a test host only. No release path builds it
# (internal/hub/identity TestNoReleasePathSetsRelayStaging).
hub-staging:
	go build -tags relaystaging $(LDFLAGS) -o $(BINARY_NAME)-staging .

# Runs the mobile Kit's relay interop tests (the *InteropTests classes of
# WatchtowerKit, which skip without WATCHTOWER_RELAY_INTEROP_URL) against the
# relay's local stand: `wrangler dev` from $(RELAY)/worker in its own process
# group (needs Node; `npm ci` runs there when node_modules is missing), killed
# and waited for on exit, failure and signal. See scripts/relay-interop-kit.sh.
relay-interop-kit:
	bash scripts/relay-interop-kit.sh "$(RELAY)"

# The Kit phone against the Go hub on the relay's local stand (relay client
# Phase 3 Task 13): internal/hub/interop_kit_test.go (build tag interop) and
# the Kit's KitGoHubInteropTests side by side, handing off through files. The
# stand, the Go test and the Kit run each get a process group, killed and
# waited for on exit, failure and signal. See scripts/relay-interop-kit-hub.sh.
# Both Kit targets honour RELAY_INTEROP_CI=1 (the relay CI mode) and
# WATCHTOWER_CHECKOUT, see docs/features/relay-client-testing.md.
relay-interop-kit-hub:
	bash scripts/relay-interop-kit-hub.sh "$(RELAY)"

# Installs the repo's git hooks (scripts/git-hooks: pre-push runs leak-check)
# for every worktree of this clone. Run once per clone.
hooks:
	git config core.hooksPath scripts/git-hooks

# Scans this branch's commits for live-install data (see scripts/leak-check.sh).
leak-check:
	bash scripts/leak-check.sh origin/main..HEAD

# CI pins golangci-lint (.github/workflows/ci.yml); keep this in step with it.
# Another local version can disagree with CI both ways — gosec rules and
# nolintlint's unused-directive check differ between releases — so lint warns.
GOLANGCI_VERSION := 2.11.4
golangci-version-check:
	@golangci-lint version 2>/dev/null | grep -q 'version $(GOLANGCI_VERSION) ' || \
		echo "warning: golangci-lint is not v$(GOLANGCI_VERSION) (the CI version); results may differ from CI" >&2

# Without -trimpath go/packages reads the correct cgo sources (#2403).
# Keep those checkout-specific archives out of the shared Go cache (#2737).
lint: golangci-version-check
	GOFLAGS='$(filter-out -trimpath,$(GOFLAGS))' bash scripts/lint-go.sh ./...

# Inner-loop lint: only issues introduced relative to origin/main.
# The full `lint` target remains the pre-PR gate.
lint-diff: golangci-version-check
	GOFLAGS='$(filter-out -trimpath,$(GOFLAGS))' bash scripts/lint-go.sh --new-from-rev origin/main ./...

# kit-lint-guard covers the Desktop's Views/App, the phone's Features and the
# shared chat views (WatchtowerChat/Sources/ChatUI); each package's own
# .swiftlint.yml carries the kit_* rules for its views.
lint-swift:
	bash scripts/kit-lint-guard.sh
	cd WatchtowerDesktop && swiftlint lint --strict --baseline .swiftlint-baseline.json
	cd WatchtowerKit && swiftlint lint --strict
	cd WatchtowerChatText && swiftlint lint --strict
	cd WatchtowerInterface && swiftlint lint --strict
	cd WatchtowerChat && swiftlint lint --strict
	cd WatchtowerMobile && swiftlint lint --strict

lint-all: lint lint-swift gen-interface-check docs-check

# Dead links, paths and citations in the documents, the feature index, the
# docs/README.md table (CI's Docs Check job, on every change).
docs-check:
	$(LOW_PRIO) go test -count=1 ./internal/docscheck

install:
	go install $(LDFLAGS) .

clean:
	rm -f $(BINARY_NAME)
	rm -rf build/ build.next/ build.old/ .build/go-lint/

# Dead Swift code detection. Periphery scans the WatchtowerDesktop SPM target
# and reports unused declarations. The check target gates new dead code:
# the current count is frozen in WatchtowerDesktop/.periphery-baseline-count.txt
# and any increase fails the gate. Refresh after intentional cleanup with
# `make periphery-baseline`.
PERIPHERY ?= $(shell command -v periphery 2>/dev/null || echo /usr/local/bin/periphery)
periphery:
	cd WatchtowerDesktop && swift build $(DESKTOP_SWIFT_FLAGS) && $(PERIPHERY) scan --skip-build

periphery-check:
	@cd WatchtowerDesktop && swift build $(DESKTOP_SWIFT_FLAGS) >/dev/null 2>&1 && \
	current=$$($(PERIPHERY) scan --skip-build 2>/dev/null | grep -cE "warning:" || echo 0); \
	baseline=$$(cat .periphery-baseline-count.txt 2>/dev/null || echo 0); \
	if [ "$$current" -gt "$$baseline" ]; then \
	  echo "✗ Periphery: dead-code count $$current > baseline $$baseline (+$$(($$current - $$baseline))). Clean it up or refresh with 'make periphery-baseline'."; \
	  exit 1; \
	else \
	  echo "✓ Periphery: $$current ≤ baseline $$baseline"; \
	fi

periphery-baseline:
	@cd WatchtowerDesktop && swift build $(DESKTOP_SWIFT_FLAGS) >/dev/null 2>&1 && \
	count=$$($(PERIPHERY) scan --skip-build 2>/dev/null | grep -cE "warning:" || echo 0); \
	echo "$$count" > .periphery-baseline-count.txt; \
	echo "Periphery baseline saved: $$count warnings"

# Manual check of the Files pane's editor page (CodeEditorWeb/index.html
# protocol + languages.js grammars + textmate.js highlighting) in a headless
# WKWebView. Not in any gate; needs scripts/fetch-monaco.sh first.
editor-bridge-check:
	bash scripts/editor-bridge-check.sh

# Pre-release gate. Runs the periphery dead-code check (vs baseline), Go
# tests, and Swift tests. Failing any of these halts the release. Used by
# .claude/commands/release.md before `make app`.
release-check: periphery-check test test-swift test-scripts
	@echo "✓ release-check passed"
