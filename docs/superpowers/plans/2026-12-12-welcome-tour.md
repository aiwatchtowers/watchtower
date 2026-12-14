# Welcome Tour Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Ship the welcome tour of the approved spec inside the main window: the mockup's map as a bundled, locked-down local page, with a native toolbar, the auto-show rule, a Help menu entry and the claims test.

**Architecture:** The tour is a full-cover overlay on the `.main` screen of `NavigationRoot`: `MainNavigationView` stays alive under it (terminals, tabs and typed text survive Help → Welcome to Watchtower), hidden from hit-testing and accessibility while the tour is up. The overlay is a native SwiftUI shell (toolbar, fallback) around `WelcomeTourWebView`, a `WKWebView` that loads `Sources/WelcomeTourWeb/index.html` from the app bundle, blocks every network load, and talks to Swift through one message handler. All tour text and data live in JSON files beside the page; Swift injects them at document start, and Core tests read the same files to check the catalog and the claims.

**Tech Stack:** Swift 5.10 language mode, SwiftUI + WebKit (macOS 14), XCTest; the page is the mockup's plain HTML/SVG/JS (no build step, no dependencies).

**Spec:** `docs/superpowers/specs/2026-12-10-welcome-tour-design.md` (approved, ask #1246). Reference look and motion: `docs/design/mockups/welcome-tour/b-v3.html`; source template and data: `docs/design/mockups/welcome-tour/` (`catalog.json`, `module-io.json`, `stories/`).

## Global Constraints

- UI text English only; the tour's copy is the mockup's approved copy (stories approved in asks #1232, #1235, #1239, #1240, #1243, #1245, #1247–#1251).
- Embedded in the main window, covering sidebar and content while shown; never a separate window or a sheet; never replaces `MainNavigationView` (an overlay over it).
- Dismissed flag: app-wide `UserDefaults` key `welcomeTour.dismissed` (Bool). Only **Don't show again** sets it. No Go side, no migration, no dual path.
- The page loads nothing from the network: every `http(s)` load is blocked by a content rule list; nothing renders until the list is installed.
- Planned features show a **Planned** badge everywhere they appear: database encryption, Linux app, Windows app, Nightwatch.
- The map's palette is hex inside the page only (spec exception); the native toolbar and fallback follow `docs/design/desktop-style-guide.md` (DesignKit, semantic colours).
- Inner loop: `make test-swift FILTER=<Class>`; Core-only tests live in `Tests/Core`. Full gate once per phase by the controller.

## Review Focus

1. **The page never reports ready, or its WebContent process dies later** (load error, JS exception, missing resource, crash after ready): the screen shows the native fallback (within 3 s for a load that never readies, at once for a crash) and Don't show again / Esc / Start using Watchtower still work — tested in Task 5.
2. **A module the customer cannot open** (screen hidden by MDM or a disabled feature): its node is dimmed and its inspector says why in place of **Open** — tested in Tasks 2 and 5.
3. **Help → Welcome to Watchtower mid-work, or after Don't show again**: opens anyway over the live main screen (nothing under it is torn down) and does not clear the flag — tested in Task 4.
4. **An existing install with What's New or the consent prompt pending**: the tour waits and opens in the same launch once both settle — tested in Task 4.
5. **A page script tries the network** (a stray `<img src=https://…>`, `fetch`): blocked, and the page still reports ready — tested in Task 3.

---

### Task 1: Tour data and the claims test (Core)

**Files:**
- Create: `WatchtowerDesktop/Sources/WelcomeTourWeb/data/catalog.json` (from `docs/design/mockups/welcome-tour/catalog.json`, each module gains `"opens"`), `module-io.json` (copy), `stories.json` (the 11 stories as the mockup plays them: role stories then catalog stories), `where.json` (the five chapters, callout facts, security list, availability rows — moved out of the mockup's `STEPS`/`FE`/`SEC` JS), `claims.json`
- Create: `WatchtowerDesktop/Sources/WatchtowerCore/Models/WelcomeTour.swift`
- Test: `WatchtowerDesktop/Tests/Core/WelcomeTourDataTests.swift`, `WatchtowerDesktop/Tests/WelcomeTourRoutesTests.swift` (App tests: `SidebarDestination` and `InboxRoute` live in the App target, not in Core)

**Interfaces:**
- Produces: `struct WelcomeTourModule: Codable { let id, name, hook, what, example, underTheHood, needs: String; let features: [WelcomeTourFeature]; let opens: String }`; `struct WelcomeTourClaim: Codable { let id: String; let status: Status /* available | planned */; let source: String?; let phrase: String?; let trigger: String /* regex */ }`; `struct WelcomeTourClaims: Codable { let claims: [WelcomeTourClaim]; let tags: [String: String] /* JSON path → claim id */ }`; `enum WelcomeTourData { static func load(from folder: URL) throws -> WelcomeTourBundle }` where `WelcomeTourBundle` holds `modules`, `io`, `stories`, `where`, `claims` plus `func allStrings() -> [(path: String, text: String)]` (every string of every file, with a JSON path like `catalog.modules[19].under_the_hood`).
- `opens` values: a `SidebarDestination` raw value or an Inbox nav host. From the spec: Knowledge graph → `memory`, Reactions → `inbox`, Connectors → `connections`, Search → `chat`. **Builder's call, for the owner to confirm in this review** (the spec lists only the four above): Watchman, Agent insights → `projects` (both live inside Workbench), Meetings → `calendar` (meeting prep and recordings sit there); a module with its own screen opens that screen.
- Claims (initial set): `db-encryption` (planned; trigger `(?i)encrypt(ed|ion)?\s+(at rest|database)`), `sealed-sync` (available; source `docs/guide/concepts/privacy.md`; phrase `end-to-end encrypted`; trigger `(?i)end[- ]to[- ]end`), `nightwatch-enclave` (planned; trigger `(?i)attest(ed|ation)|enclave`), `relay-iphone` (available; source privacy.md; phrase fixed in Task 6; trigger `(?i)relay.{0,40}(available|isn.t in|not in|coming|ships)` — a statement about the Relay's availability; a plain mention of the Relay as a channel is not a claim, per the spec, and needs no tag).

- [ ] **Step 1: Write the failing tests**

```swift
// App tests (WelcomeTourRoutesTests)
func testEveryModuleOpensAKnownScreen() // each module's `opens` is a SidebarDestination raw value or InboxRoute.fromNavHost(opens, today:) != nil
// Core tests (WelcomeTourDataTests)
func testIOModulesAreInTheCatalog()     // every id on either side of module-io.json that is not a source chip (EXT keys) is a catalog module id
func testAvailableClaimPhrasesAreInTheirSource() // for status == .available: the file at repoRoot/source contains phrase
func testPlannedClaimStringsSayPlanned()  // every string tagged with a planned claim contains "planned" or "coming" (case-insensitive)
func testNoUntaggedStringStatesAClaim()   // for each (path, text) in allStrings(): if any claim.trigger matches text, tags[path] == that claim's id
func testStoriesAddUpToTheirScoreboard()  // for each story: sum(step.save) > 0 and saved.count == 3
```
Repo root from `#filePath` (four levels up from `Tests/Core/`).

- [ ] **Step 2: Run to see them fail** — `make test-swift FILTER='WelcomeTourDataTests|WelcomeTourRoutesTests'` → FAIL (types undefined).
- [ ] **Step 3: Write the JSON files and `WelcomeTour.swift`.** Copy text verbatim from the mockup; tag each claim-bearing string in `claims.json`'s `tags`. `relay-iphone` stays failing until Task 6 — mark `testAvailableClaimPhrasesAreInTheirSource` with `XCTExpectFailure("privacy.md Relay line, Task 6")` for that claim only.
- [ ] **Step 4: Run** — `make test-swift FILTER='WelcomeTourDataTests|WelcomeTourRoutesTests'` → PASS.
- [ ] **Step 5: Commit** — `feat(welcome-tour): tour data, catalog and claims checks`.

### Task 2: The page

**Depends on:** Task 1.

**Files:**
- Create: `WatchtowerDesktop/Sources/WelcomeTourWeb/index.html` (from the mockup template `b3-template.html` as committed in `b-v3.html`)
- Modify: `WatchtowerDesktop/Package.swift` (add `.copy("WelcomeTourWeb")` to the app target's resources)
- Test: `WatchtowerDesktop/Tests/WelcomeTourPageTests.swift`

**Interfaces:**
- Consumes: the JSON files of Task 1.
- Produces (page ↔ Swift contract):
  - Swift → page: a document-start user script sets `window.WT_DATA = {catalog, io, stories, where, hidden: [{id, reason}]}` (`reason` is the inspector's line, chosen in Task 5); page API `window.WT.setMode('explore'|'where'|'flows')`.
  - Page → Swift: `window.webkit.messageHandlers.tour.postMessage(msg)` with `msg` one of `{type:'ready'}`, `{type:'open', module:'<id>'}`, `{type:'close'}` (Escape pressed inside the page: the web view holds keyboard focus, so the native Esc handler never sees it), `{type:'error', message:'<text>'}`. `ready` is posted after the first frame of the map is drawn; `error` from `window.onerror` and `unhandledrejection`.
- Page changes vs the mockup: remove the HTML toolbar, the `.lights` and the Start/Don't-show buttons (native now); read data from `WT_DATA` instead of the inlined JSON; modules in `hidden` render dimmed, and their inspector shows `reason` in place of the **Open** button (no `open` is posted); every module node and console row gets `role="button"`, `tabindex="0"` and `aria-label` (Return activates); honour `prefers-reduced-motion` (no hover life, pulses, ball flight; layers and steps switch at once); keep the `-shot` hash mode for screenshots.

- [ ] **Step 1: Failing test** — loads the bundled page in an offscreen `WelcomeTourWebView` (Task 3 is not needed: use a bare `WKWebView` with the user script and a recording handler):

```swift
func testPagePostsReadyWithin3Seconds()        // first message == ["type": "ready"]
func testOpenMessageForAModule()               // evaluate `WT_test.click('inbox')` → ["type":"open","module":"inbox"]
func testHiddenModuleIsDimmedAndPostsNothing() // WT_DATA.hidden = [{id:"automations", reason:"Turned off by your organization."}]; click → no message in 500 ms
func testHiddenModuleInspectorSaysWhy()      // after selecting it: inspector text contains the reason, no element with data-act=open
func testEscapePostsClose()                   // dispatch keydown Escape on document → ["type":"close"]
func testEveryModuleIsAnAccessibleButton()     // JS count of [role=button][aria-label] in explore >= catalog module count
func testEachModeRenders()                     // setMode for all three, no 'error' message
```
`WT_test.click(id)` is a tiny test hook in the page (dispatches a click on the node).
- [ ] **Step 2: Run** — `make test-swift FILTER=WelcomeTourPageTests` → FAIL.
- [ ] **Step 3: Build `index.html`** as above.
- [ ] **Step 4: Run** → PASS. Also open the file in a browser with a stub `WT_DATA` and compare with `b-v3.html`.
- [ ] **Step 5: Commit** — `feat(welcome-tour): bundled tour page`.

### Task 3: `WelcomeTourWebView`

**Depends on:** Task 2.

**Files:**
- Create: `WatchtowerDesktop/Sources/Views/WelcomeTour/WelcomeTourWebView.swift`
- Create: `WatchtowerDesktop/Sources/WatchtowerCore/Models/WelcomeTourMessage.swift`
- Test: `WatchtowerDesktop/Tests/Core/WelcomeTourMessageTests.swift`, `WatchtowerDesktop/Tests/WelcomeTourWebViewTests.swift`

**Interfaces:**
- Produces: `enum WelcomeTourMessage: Equatable { case ready, open(module: String), close, error(String); static func parse(_ body: Any) -> WelcomeTourMessage? }` (anything else → nil; `module` must match `^[a-z-]+$`).
- `struct WelcomeTourWebView: NSViewRepresentable { let data: WelcomeTourInjected; let mode: WelcomeTourMode; let onMessage: (WelcomeTourMessage) -> Void }`; `enum WelcomeTourMode: String { case explore, where, flows }`.
- Lockdown, following `SandboxedHTMLView`'s rules: non-persistent data store; a content rule list blocking every `https?` and `wss?` URL (compiled before the first load; on a compile failure nothing loads and `onMessage(.error)` fires); file access to the `WelcomeTourWeb` folder only; navigation policy cancels everything but the initial file load; no UI delegate windows; one message handler `tour`; `webViewWebContentProcessDidTerminate` → `onMessage(.error("web content process terminated"))`.
- Test seam: `WelcomeTourWebView.makeConfiguredWebView(blockingRules: Bool = true) async throws -> WKWebView` (the rules flag exists for the control test only).

- [ ] **Step 1: Failing tests**

```swift
// Core
func testParseReady()                    // ["type":"ready"] → .ready
func testParseOpenRejectsOddIds()        // module "../x" → nil; "people-memory" → .open
func testParseUnknownTypeIsNil()
// App
// A local HTTP server on 127.0.0.1 (NWListener, ephemeral port) counts requests; the page fetches http://127.0.0.1:<port>/ping.png.
func testControlWithoutRulesReachesTheServer() // blockingRules: false → server count == 1 (proves the test can see a load)
func testNetworkLoadIsBlocked()                // blockingRules: true  → server count == 0 after 1 s, page still posts ready
func testProcessTerminationReportsError()      // webView's process terminated (call the navigation delegate method) → onMessage(.error)
func testModeChangeCallsSetMode()        // updating `mode` evaluates WT.setMode
```
- [ ] **Step 2: Run** — `make test-swift FILTER='WelcomeTourMessageTests|WelcomeTourWebViewTests'` → FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** → PASS.
- [ ] **Step 5: Commit** — `feat(welcome-tour): locked-down tour web view`.

### Task 4: When it shows

**Depends on:** none (parallel with Tasks 1–3).

**Files:**
- Create: `WatchtowerDesktop/Sources/WatchtowerCore/Services/WelcomeTourPresenter.swift`
- Create: `WatchtowerDesktop/Sources/App/AppState+WelcomeTour.swift`
- Modify: `WatchtowerDesktop/Sources/App/Navigation.swift` (`NavigationRoot.Screen` is unchanged; the `.main` case becomes `MainNavigationView().disabled(shown).allowsHitTesting(!shown).accessibilityHidden(shown).overlay { if shown { WelcomeTourScreen() } }` (`.disabled` also turns off every in-view `.keyboardShortcut` button under the tour) with `shown = appState.isWelcomeTourShown`; the overlay ignores safe areas so it covers sidebar and content)
- Modify: `WatchtowerDesktop/Sources/App/WorkbenchCommands.swift` (`HelpCommands`: `Button("Welcome to Watchtower") { appState.openWelcomeTour() }` before "Keyboard Shortcuts")
- Test: `WatchtowerDesktop/Tests/Core/WelcomeTourPresenterTests.swift`, `WatchtowerDesktop/Tests/WelcomeTourAppStateTests.swift`

**Interfaces:**
- Produces: `struct WelcomeTourPresenter { static let dismissedKey = "welcomeTour.dismissed"; static func shouldAutoShow(dismissed: Bool, needsOnboarding: Bool, whatsNewSettled: Bool, consentPending: Bool, closedThisLaunch: Bool) -> Bool }`.
- `AppState`: `var isWelcomeTourShown: Bool`; `func evaluateWelcomeTourAutoShow()` (called on launch and whenever `isWhatsNewSettled` or the consent prompt changes); `func openWelcomeTour()` (Help: ignores the flag); `func closeWelcomeTour(dontShowAgain: Bool)` (sets `closedThisLaunch`; sets the flag only when `dontShowAgain`); `var mainCommandsEnabled: Bool { !isWelcomeTourShown }` (every menu command in `WorkbenchCommands`/`HelpCommands` that acts on the main window — navigation, ⌘/ Ask Watchtower included — gets `.disabled(!appState.mainCommandsEnabled)`; only Welcome to Watchtower, Quit, the Settings window and Quick Capture, which opens its own window, stay on; `askWatchtower()` and `openNavLink` also return early while the tour is up, so a path that bypasses the menu cannot open the popup or move the screen); the What's New and background-AI consent presenters also wait while `isWelcomeTourShown` (they show after the tour closes, the reverse of the auto-show wait); `func openModuleFromTour(_ id: String, opens: String)` (closes for this launch, then `openNavLink(URL(string: "watchtower-nav://\(opens)")!)`). Defaults are injectable (`welcomeTourDefaults: UserDefaults`, like `homeDefaultsOverride`).

- [ ] **Step 1: Failing tests**

```swift
func testShowsAfterOnboardingUntilDismissed()   // dismissed=false, onboarding done, settled, no consent → true; dismissed=true → false
func testWaitsForWhatsNewAndConsent()           // whatsNewSettled=false → false; consentPending=true → false
func testClosedThisLaunchHidesUntilNextLaunch() // closedThisLaunch=true → false
func testHelpOpensEvenWhenDismissed()           // AppState with flag set: openWelcomeTour() → isWelcomeTourShown, flag still true
func testCloseDoesNotSetFlagDontShowAgainDoes() // closeWelcomeTour(false) → flag false; (true) → flag true
func testTourDoesNotReplaceMainScreen()         // with isWelcomeTourShown = true, NavigationRoot.screen(isLoading:false, ambiguousWorkspaces:[], needsOnboarding:false) == .main
func testCommandsOffWhileTourShown()          // openWelcomeTour() → mainCommandsEnabled == false; close → true
func testAskWatchtowerAndNavLinksWaitWhileTourShown() // tour shown: askWatchtower() → isHelpChatShown stays false; openNavLink(watchtower-nav://inbox) → selectedDestination unchanged
func testWhatsNewWaitsWhileTourShown()        // tour shown + release notes due → the What's New presenter does not present; after close → presents
func testConsentWaitsWhileTourShown()          // tour shown + consent due → BackgroundAIConsentPresenter does not present; after close → presents
func testHelpMidWorkKeepsSelection()            // selectedDestination = .workbench; openWelcomeTour(); closeWelcomeTour(false) → selectedDestination still .workbench
```
- [ ] **Step 2: Run** — `make test-swift FILTER='WelcomeTourPresenterTests|WelcomeTourAppStateTests'` → FAIL.
- [ ] **Step 3: Implement** (the overlay renders a placeholder until Task 5).
- [ ] **Step 4: Run** → PASS.
- [ ] **Step 5: Commit** — `feat(welcome-tour): auto-show rule, Help menu entry, screen slot`.

### Task 5: The tour screen

**Depends on:** Tasks 3, 4.

**Files:**
- Create: `WatchtowerDesktop/Sources/Views/WelcomeTour/WelcomeTourScreen.swift`, `WatchtowerDesktop/Sources/Views/WelcomeTour/WelcomeTourModel.swift`
- Modify: `WatchtowerDesktop/Sources/App/Navigation.swift` (the overlay's placeholder → `WelcomeTourScreen()`)
- Modify: `WatchtowerDesktop/Tests/DesignShots/DesignShotCatalog.swift` (register the screen: Explore, and the fallback)
- Modify: `WatchtowerDesktop/Sources/WatchtowerCore/Services/SidebarVisibility.swift` (add `hiddenReason`)
- Test: `WatchtowerDesktop/Tests/WelcomeTourModelTests.swift`, `WatchtowerDesktop/Tests/Core/SidebarHiddenReasonTests.swift`

**Interfaces:**
- Consumes: `WelcomeTourWebView`, `WelcomeTourMessage`, `WelcomeTourMode` (Task 3); `AppState.closeWelcomeTour`, `openModuleFromTour` (Task 4); `WelcomeTourData.load` (Task 1).
- Produces: `@Observable final class WelcomeTourModel { enum Phase { case loading, ready, failed }; var phase: Phase; var mode: WelcomeTourMode; init(clock: any Clock<Duration> = ContinuousClock(), readyTimeout: Duration = .seconds(3)); func start(); func handle(_ message: WelcomeTourMessage) -> String? /* returns module id to open */ }`.
- Toolbar (DesignKit): title "Welcome to Watchtower", sub-line "An IAE: communication, knowledge and work in one environment", a `KitSegmentedPicker` Explore · Where it runs · See it work together, **Don't show again**, primary **Start using Watchtower**. Esc closes (`closeWelcomeTour(false)`) both natively (`.onExitCommand`, when focus is in the toolbar or the fallback) and through the page's `close` message. Fallback (`phase == .failed`): the three beats, one line each, and **Start using Watchtower**.
- Hidden modules: `WT_DATA.hidden` = catalog modules whose `opens` is not in `appState.visibleHelpScreenIDs`, each with the reason from `SidebarVisibility.hiddenReason(requiredFeatures:requiredSources:disabledFeatures:policyDisabledFeatures:connected:) -> SidebarHiddenReason?` (new, Core, beside `isVisible`): `enum SidebarHiddenReason: Equatable { case policy, settings, notConnected([SidebarSource]) }`. Order: a failing feature gate first — `.policy` when every failing required feature is disabled by `ManagedPolicy`, else `.settings`; then a failing source gate → `.notConnected(requiredSources)`. Copy: `.policy` "Turned off by your organization.", `.settings` "Turned off in Settings → Features.", `.notConnected` "Shows up once you connect \(names joined by " or ")."

- [ ] **Step 1: Failing tests** (with a test clock)

```swift
// Core: SidebarHiddenReasonTests
func testVisibleHasNoReason()
func testUnconnectedSourceSaysConnect()     // Calendar with no Google connected → .notConnected([.google])
func testPolicyBeatsSettings()              // feature disabled by policy → .policy; disabled by the user → .settings
func testFeatureGateBeforeSourceGate()      // both fail → feature reason
// App: WelcomeTourModelTests
func testReadyMessageMovesToReady()
func testNoReadyIn3SecondsFails()          // advance clock 3 s → .failed
func testErrorMessageFails()
func testLateReadyAfterFailureStaysFailed()
func testOpenMessageReturnsModule()        // .open("inbox") → "inbox"
func testProcessCrashAfterReadyFails()     // .ready then .error("web content process terminated") → .failed
func testCloseMessageCloses()              // .close → model.closeRequested == true, in .ready and in .failed
```
The model gains `var closeRequested: Bool` (the screen watches it and calls `closeWelcomeTour(false)`); the fallback's Esc path is covered by the same flag.
- [ ] **Step 2: Run** — `make test-swift FILTER='WelcomeTourModelTests|SidebarHiddenReasonTests'` → FAIL.
- [ ] **Step 3: Implement the model and the screen.**
- [ ] **Step 4: Run** → PASS; `make desktop-shots DESKTOP_SHOTS=<dir>` and look at the screen against `b-v3.html`.
- [ ] **Step 5: Commit** — `feat(welcome-tour): tour screen with native toolbar and fallback`.

### Task 6: Docs, privacy page, Learn card

**Depends on:** Task 5.

**Files:**
- Modify: `docs/guide/concepts/privacy.md` (the "Relay isn't in the current version of Watchtower for iPhone" line → the Relay as it ships; add the phrase `relay-iphone` in `claims.json` points to), then remove the `XCTExpectFailure` of Task 1
- Create: `docs/guide/features/welcome-tour.md` (per `docs/guide/WRITING.md`, with a `<!-- learn` card pointing at **Help → Welcome to Watchtower**, `since: next`), link it from `docs/guide/README.md` and the menu page
- Modify: `README.md` (introduce the term: Watchtower is an IAE, an *Integrated Agent Environment*: communication, knowledge and work in one environment) and `docs/guide/concepts/how-watchtower-works.md` (the same line, near the top)
- Create: `docs/features/welcome-tour.md` (feature note: screen slot, page contract, lockdown, data files, claims test); add its line to `CLAUDE.md` "Feature Notes" and its summary to `docs/features/README.md`

- [ ] **Step 1:** `go test ./internal/learn ./docs/guide/...` and `make test-swift FILTER=WelcomeTourDataTests` → the expected failure is gone, all PASS.
- [ ] **Step 2: Commit** — `docs(welcome-tour): guide page, feature note, privacy Relay line`.

---

**Phase gate (controller, once):** `make test`, `make test-swift`, `make lint-all`, `scripts/leak-check.sh`; then the owner's look at the running app (`make app-dev`) as a check ask with screenshots.
