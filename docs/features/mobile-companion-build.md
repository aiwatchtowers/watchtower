# Mobile companion: build, test, sign and ship

How to build and test the phone app, sign a Mac app that can sync over iCloud, keep the two CloudKit environments right, and send a phone build to Apple. Overview: [mobile-companion.md](mobile-companion.md). The everyday commands are in "Build & Test" of `CLAUDE.md`, the recipe details in [development.md](../development.md#iphone-app); the comments in the `Makefile` explain every variable.

## Trees

`WatchtowerKit/` (Kit), `WatchtowerChat/`, `WatchtowerChatText/` and `WatchtowerInterface/` are Swift packages the phone uses. `WatchtowerMobile/` is an xcodegen project: `project.yml` is the source and the committed `WatchtowerMobile.xcodeproj` comes from `make mobile-gen`. Never edit the project by hand. The CloudKit bridge is in `WatchtowerDesktop/Sources/CloudBridgeCore` and `WatchtowerDesktop/Sources/WatchtowerCloudBridge`.

## Tests

- **Hub**: `go test ./internal/hub/...` and `go test ./cmd -run TestHub`. Canaries that no plain text leaves: `TestCanary_NoPlaintextLeavesTheHub`, `TestE2ECanary_AlertPushCarriesNoPlaintext`, `TestStatusFileHasNoContent`. `make hub-smoke` is the headless smoke test.
- **Against the relay's local stand**: `make relay-interop RELAY=<relay checkout>` (hub and a Go phone), `make relay-interop-kit` (Kit) and `make relay-interop-kit-hub` (both), each with the same `RELAY`. The stand has no APNs, so a push answers `push_off`.
- **Vectors**: [mobile-companion-encryption.md](mobile-companion-encryption.md), "Frozen vectors". `make e2e-vectors` regenerates them (its first run fails on purpose) and then verifies the new files.
- **Phone**: `make mobile-test MOBILE_FILTER=<Class>` uninstalls the app first, because the test host shares the installed app's replica on disk. A test longer than `MOBILE_TEST_LIMIT` (120 s) fails and the run goes on.
- **In two halves**: `make mobile-build-for-testing`, then `make mobile-test-without-building`, which compiles nothing and runs what the first left in `MOBILE_DD`, stale or not. Both find one simulator through `scripts/mobile-sim-udid.py`.
- **Clones.** With `MOBILE_TEST_WORKERS` above 1 each clone has its own container, Keychain and storekitd, and runs only some classes. So a test must not rely on what an earlier class left. CI uses 1: on its runner only one of three clones ran tests.
- **CI** (the Mobile App job) compiles once (`scripts/tests/test-mobile-ci-single-compile.sh`). Then `scripts/mobile-test-count.py` fails when fewer tests ran than its `FLOOR`, or when it finds no readable result. Raise `FLOOR` by hand as tests are added. The job caches the package checkouts (`WatchtowerMobile/DerivedData/SourcePackages`, never build products) per `Package.resolved`; raising the key's `v1` in `ci.yml` discards a bad entry.
- **Screenshots**: `make mobile-shots SHOTS_DIR=<dir> SHOTS_ONLY=<set>` writes every demo screen in light and dark mode plus an `INDEX.md`. It compares no pixels: look at a before and an after set. Without `WATCHTOWER_SHOTS_DIR` the tour is skipped. `drawHierarchy` does not draw the scroll-edge effect, so content under the tab bar shows as plain text.

## Signing the phone app

- `WatchtowerMobile/Base.xcconfig` is unsigned and includes the gitignored `Signing.xcconfig` (copy `Signing.xcconfig.template` and set `DEVELOPMENT_TEAM`; never commit a team id). A signed build carries the iCloud entitlement and goes live. An unsigned one runs the in-memory demo.
- **`make mobile-test` is signed to run locally** with the test-only `WatchtowerMobile/StoreKitTesting.entitlements`. It holds one private key, `com.apple.appstored.octane`: without it storekitd in the simulator refuses `SKTestSession`, and `StoreKitRelayStoreTests` fail, as they do from Xcode's own test button. The key is undocumented, so check it again after each new Xcode or simulator runtime. There is no iCloud entitlement in it, so the test host still boots the demo.
- These signed runs reach the simulator's real Keychain, so `KeychainKeyStoreDeviceTests` and `RelayKeychainDeviceTests` run instead of being skipped.
- `NotifyService` reads the alert record itself. Its App ID therefore needs the iCloud capability with the container in its provisioning profile.

## TestFlight and the App Store

- `make mobile-archive` needs `Signing.xcconfig`. The build number is the archive's Unix time (`MOBILE_BUILD_NUMBER` pins it). The version is the Mac's `VERSION` cut to `x.y.z`; any other form fails.
- **`make testflight`** archives and uploads. `/release` archives beside the Mac build (`TESTFLIGHT_ARCHIVE_ONLY=1 MOBILE_OUT=build-mobile`) and uploads with `make mobile-testflight-upload` only after the Mac release is out. `MOBILE_OUT` must not be `build` there: `make app` swaps that folder at its end and would move the archive away.
- **Relay origin.** A TestFlight build carries the **staging** relay, read from a file outside the repo (`RELAY_TESTFLIGHT_ORIGIN_FILE`). A missing or bad file fails the upload unless `RELAY_TESTFLIGHT_DARK=1`. A plain `make mobile-archive` has no origin.
- **`make mobile-appstore`** is the only build to submit for review. It carries the production origin (`RELAY_APPSTORE_ORIGIN_FILE`), refuses the staging one, and prints the build number to submit. **Never promote a TestFlight build to review.**
- The App Store Connect key lives outside the repo: `ASC_KEY_ID` and `ASC_ISSUER_ID` in `~/.appstoreconnect/watchtower.mk` or the environment, the key file beside it.
- `Info.plist` declares `ITSAppUsesNonExemptEncryption = NO`, so uploads skip the export question.
- **Checks only a signed phone can make**: real file protection classes, a capture finished or recovered while locked, a hold while locked, `protectedDataWillBecomeUnavailable` on a suspended app, and the work-alert path.

## A Mac app that syncs over iCloud

The CloudKit transport needs a Developer ID build with the iCloud entitlements and **two** provisioning profiles for the container `iCloud.com.aiwatchtowers.watchtower`. Both need iCloud and Push Notifications. `scripts/build-app.sh` checks them before the Swift build.

| | App | Bridge (`WatchtowerCloudBridge.app`) |
|---|---|---|
| Variable | `WATCHTOWER_PROVISION_PROFILE` | `WATCHTOWER_BRIDGE_PROFILE` |
| App ID | `com.watchtower.desktop` | `com.watchtower.desktop.cloudbridge` |
| Entitlements | `scripts/Watchtower-cloud.entitlements` | `WatchtowerDesktop/Resources/WatchtowerCloudBridge/WatchtowerCloudBridge.entitlements` |

- The app's profile must match the App ID on its team and grant the container, CloudKit, the chosen environment and the matching `aps-environment`. A missing grant fails the build and is named.
- **Signing** copies the profile into the bundle and merges its application and team identifiers into a temporary copy of the entitlements. A bundle signed by hand needs both; Xcode adds them, `codesign` does not. No team id is in the repo. `scripts/Watchtower-cloud.entitlements` must keep every key of `scripts/Watchtower.entitlements`; the test checks it.
- **Without the app's profile** the app is signed with the base entitlements and a warning, and Settings → Mobile says that it needs a signed build.
- **Ad-hoc signing** (`make app-dev`) never embeds a profile: macOS kills an ad-hoc app with restricted entitlements. Hub logic needs no signing to test (`memfake`, `bridgefake`).
- Every `BUILD_FLAVOR` uses the same bundle id and container.
- Tests: `scripts/tests/test-build-app-cloud.sh`, `scripts/tests/test-build-app-bridge.sh` (`make test-scripts`). `scripts/check-bridge-signing.sh` checks a built bridge.

## CloudKit environments

Development and Production are separate. A record saved in one is never seen from the other. If the Mac and the phone use different ones, the phone sees no hub and the hub no actions, **with no error on either side**.

| Mac | Phone | Result |
|---|---|---|
| Developer ID | TestFlight or App Store | both Production, works |
| Development-signed | run from Xcode | both Development, works |
| Developer ID | run from Xcode | never meet |

- **A Development Mac** needs an Apple Development identity, a macOS development profile and `WATCHTOWER_CLOUDKIT_ENV=Development`. The script then rewrites both environment keys in the temporary signing copy; the repo's file stays Production. A Developer ID profile grants Production only.
- **Schema.** Production refuses record types it was not given. They appear in Development at the first save, and only Deploy Schema Changes in the CloudKit Console moves them; `cktool` cannot. The types are `WatchtowerEnvelope` and `WatchtowerSignal`.
- **`make cloudkit-check`** names what Production lacks. Every upload target runs it first (`SKIP_CLOUDKIT_CHECK=1` skips it). It needs a management token saved once with `xcrun cktool save-token --type management`.
- **Query subscription types** are a separate part of the schema. Without one, Production refuses the phone's work-alert subscription (CKError 12) and no work-alert push comes. `cktool` does not show them. So the check lists the ones the apps save (`SUBSCRIPTION_TYPES`, pinned by `AskAlertSubscriptionTests`) and fails until the owner's stamp file holds that list.
- **To deploy one**: run a phone from Xcode with notifications on, linked to a Development Mac, so that it saves the subscription. Use Deploy Schema Changes even when the diff looks empty. Then `make cloudkit-subscriptions-deployed` writes the stamp.
