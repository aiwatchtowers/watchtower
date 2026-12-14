# Welcome tour

One screen over the main window that answers three questions: what is inside Watchtower and how it fits (Explore), where it runs (Where it runs), and how the modules work together (See it work together). Spec: [`docs/superpowers/specs/2026-12-10-welcome-tour-design.md`](../superpowers/specs/2026-12-10-welcome-tour-design.md); plan: [`docs/superpowers/plans/2026-12-12-welcome-tour.md`](../superpowers/plans/2026-12-12-welcome-tour.md). User guide: [`docs/guide/features/welcome-tour.md`](../guide/features/welcome-tour.md).

Swift only: no Go side, no Go↔Swift dual path, no migration. The tour writes nothing but its dismissed flag.

## Screen slot

- `Navigation.swift`, `.main`: `MainNavigationView()` is `.disabled`, not hit-testable and `accessibilityHidden` while `AppState.isWelcomeTourShown`, and `WelcomeTourScreen` sits in its `.overlay`. The main screen keeps its state under the tour; it is never replaced.
- `AppState+WelcomeTour.swift` owns the state (`WelcomeTourState`: `isShown`, in-memory `closedThisLaunch`, injectable `defaults`). `setWelcomeTourShown` also sets `updateService.holdsWhatsNew`.
- **Auto-show:** `WelcomeTourPresenter.shouldAutoShow` (WatchtowerCore, pure) = not dismissed, onboarding done, What's New settled and not open, no background AI consent sheet/alert open or due, not closed this launch, no calendar reconnect popup up or due, no feature-suggestion offer waiting, and no sheet or alert attached to the main window (`mainWindowHasSheet`, seamed for tests). A sheet closing (`NSWindow.didEndSheetNotification`) re-runs the check, so auto-show waits for it rather than giving up. `evaluateWelcomeTourAutoShow()` runs on the main screen's appear and on every change of `welcomeTourAutoShowInputs`. Existing installs follow the same rule.
- **Taking turns:** the consent sheet, What's New (held, re-run on close through `heldWhatsNewVersion`), the calendar reconnect popup and the feature-suggestion offer wait while the tour is up. `mainCommandsEnabled` disables the menu commands that act on the main window; Welcome to Watchtower, Quit, Settings and Quick Capture stay on. **Run Automation** (in the App body's own `CommandGroup`, not in a `Commands` type that tracks `AppState`) stays enabled but inert: `showRunAutomationPalette` returns early while the tour is up.
- **Help → Welcome to Watchtower** (`HelpCommands`) calls `openWelcomeTour()`: ignores the flag, refused while `canOpenWelcomeTour` is false (the consent sheet or its alerts, What's New, the calendar reconnect popup, the feature-suggestion offer, a sheet or alert attached to the main window), so it never covers a prompt or pulls one away. The menu item greys out for the observable prompts; an attached sheet is not observable, so for it the item stays on and does nothing.
- **Closing:** `closeWelcomeTour(dontShowAgain:)`. Esc (`.onExitCommand`, the **Start using Watchtower** button's `.cancelAction`, or the page's `close` message when focus is in the page) and **Start using Watchtower** (the toolbar's, full size in the small header, and the page's own copies — on the home inspector and at the end of each story — which post `close`) close for this launch, and so does asking for the background AI consent sheet from Settings, which stays reachable under the tour (`presentBackgroundAIConsent`); **Don't show again** also sets `welcomeTour.dismissed` (`WelcomeTourPresenter.dismissedKey`, app-wide `UserDefaults` Bool). There is no separate Close button.
- **Open <module>:** `openTourModule` → `openModuleFromTour` closes for this launch, then `openNavLink(watchtower-nav://<opens>)`. An unknown id, a module without `opens`, or one whose screen is not in `visibleHelpScreenIDs` leaves the tour up.

## Screen and fallback

`WelcomeTourScreen`: a native toolbar (`WelcomeTourToolbar` on `KitPaneHeader`: title, sub-line, a `KitSegmentedPicker` of `WelcomeTourMode` `.explore` / `.whereItRuns` / `.flows`, **Don't show again**, primary **Start using Watchtower**) over the page. `WelcomeTourModel` holds `phase` (`loading → ready | slow | failed`, `slow → ready | failed`, `ready → failed`), the mode and `closeRequested`. The page has 3 s (`readyTimeout`) to post `ready`; past it the screen shows `WelcomeTourFallback` (three beats, one line each, and **Start using Watchtower**) and logs the miss with the elapsed time, but keeps the page mounted, hidden and out of hit-testing, under it (`slow`): a late `ready` (a cold launch after a reboot) replaces the fallback with the map. Any `error` message (a page script error, logged with its text; a web content process crash; a rule list that does not compile) or data that does not load is final: the fallback stays for the rest of the screen's life and a later `ready` never brings the map back. The toolbar works whatever the page does.

## Page contract

- The page is `Sources/WelcomeTourWeb/index.html`, copied into the bundle as a folder (`.copy("WelcomeTourWeb")`); the screen finds it through `AppBundle.resources`.
- **In:** `WelcomeTourInjected` (`WT_DATA`): the data files plus `hidden`, a list of `{id, reason}` from `welcomeTourHiddenModules`. The mode goes in through `WT.setMode`, except a mode the page reported itself.
- **Out:** one message handler, `tour`; messages decode to `WelcomeTourMessage`: `ready`, `open(module)`, `close`, `mode(mode)`, `error(text)`.
- **Hidden modules:** a module whose screen is hidden stays on the map dimmed, and its inspector shows the reason (`SidebarVisibility.hiddenReason(...).text`: Settings or a missing connection) in place of **Open**. `policyDisabledFeatures` is empty: `ManagedPolicy` has no feature key, and MDM `AllowedSources` hides tabs through the source gate, so "Turned off by your organization." is not reachable from the tour yet.
- **Reduce Motion:** `prefers-reduced-motion` turns off hover life, pulses and ball flight; layers and steps switch at once.
- **Keys:** the page reports Esc as `close`; ← / → move chapters in Where it runs.
- **Keyboard:** `.disabled` turns off SwiftUI controls only, so the tour takes the window's first responder (`WelcomeTourKeyboard`): the web view on `ready`, `WelcomeTourKeyboardHolder` (behind the screen) while loading and in the fallback (the hidden page under a `slow` fallback takes it only once ready), where Esc closes. When the screen goes it hands the keyboard back to what had it, if that view still shows and nothing took the keyboard since. The AppKit key catchers on the main screen (`OwnerAskKeyCatcher`, `SessionsPanelKeyView`, the double-Shift monitor, `WorkbenchBackSwipeCatcher`) read `context.environment.isEnabled` and take no key, click or swipe while it is off.

## Lockdown

`WelcomeTourWebView` follows `SandboxedHTMLView`'s rules ([HTML artifacts and previews](html-artifacts.md)): a non-persistent data store; a content rule list blocking every `http(s)` and `ws(s)` load, compiled before the first load (when it cannot be compiled nothing loads and the screen falls back); file access to the `WelcomeTourWeb` folder only; WebRTC, DNS prefetch and link preconnect off; every navigation but the page itself cancelled; a UI delegate that opens no window, grants no camera or microphone and picks no file.

## Data files

`Sources/WelcomeTourWeb/data/`, read by the page and by WatchtowerCore `WelcomeTourData.load` (`Models/WelcomeTour.swift`) for the routes and the tests:

- `catalog.json`: the map's modules (`id, name, hook, what, example, under_the_hood, needs, features, guide, opens`). `opens` is a `SidebarDestination` raw value or an Inbox nav host; nil means no **Open**.
- `module-io.json`: each module's IN and OUT rows (module ids or source chips).
- `stories.json`: the stories of See it work together, the three role stories first; each step's minutes add up to its scoreboard.
- `where.json`: the Where it runs article (chapters, availability rows, callouts, security).
- `claims.json`: the claims table and the `tags` that tie tour strings to claims.

## Claims test

Every privacy or availability claim the tour makes is a row of `claims.json`: `id`, `status` (`available` | `planned`), `trigger` (a narrow regex), and for an available claim `source` + `phrase`. `Tests/Core/WelcomeTourDataTests` checks that:

1. each available claim's `phrase` is in its `source` page verbatim (`sealed-sync` and `relay-iphone` rest on `docs/guide/concepts/privacy.md`);
2. each string tagged with a planned claim says planned or coming, or sits under a callout title that does;
3. no untagged string matches a claim's trigger, and every tag points at an existing string and a known claim;
4. each availability row's badge agrees with its claim's status (the four claims are all covered).

So editing the privacy page can fail the Desktop suite: keep a claim's phrase, or change `claims.json` in the same change. Moving Linux, Windows or Nightwatch to available is a one-line status change in the release that ships it. `Tests/WelcomeTourRoutesTests` fails when a catalog `opens` names a screen that no longer exists.

## Tests

Core: `WelcomeTourDataTests`, `WelcomeTourMessageTests`, `WelcomeTourPresenterTests`. App: `WelcomeTourAppStateTests`, `WelcomeTourKeyboardTests`, `WelcomeTourModelTests`, `WelcomeTourPageTests`, `WelcomeTourRoutesTests`, `WelcomeTourWebViewTests` (includes a real network-block check). Design shots: `DesignShotFixtures+WelcomeTour`.

## v1 limits

- No MDM key to turn the tour off.
- Stories are fixed text, not built from the owner's data.
- The map sits outside the style guide's semantic-colour rule and the kit lint; it is always dark and uses the brand palette in hex. The native toolbar and fallback follow the style guide.
- The organization-policy hidden reason is not reachable (see Page contract).
