# Welcome tour

One screen over the main window answers three questions: what is inside Watchtower (Explore), where it runs (Where it runs), and how the modules work together (See it work together). It is Swift only: no Go side, no dual path, no migration. It writes nothing but its dismissed flag. Design: [2026-12-10-welcome-tour-design.md](../superpowers/specs/2026-12-10-welcome-tour-design.md). User guide: [welcome-tour.md](../guide/features/welcome-tour.md).

## Place on the screen

- `WelcomeTourScreen` is an `.overlay` of `MainNavigationView` in `Navigation.swift`. While `AppState.isWelcomeTourShown`, the main screen below is disabled, not hit-testable and hidden from accessibility. It is never replaced, so it keeps its state.
- `AppState+WelcomeTour.swift` owns the state (`WelcomeTourState`: `isShown`, `closedThisLaunch` in memory, injectable `defaults`).

## When it shows

- **By itself** when `WelcomeTourPresenter.shouldAutoShow` (pure, in WatchtowerCore) says so. All of these must hold: not dismissed, not closed in this launch, onboarding done, What's New settled and closed, and no consent sheet, calendar reconnect popup, feature-suggestion offer, sheet or alert on the main window, open or due.
- `evaluateWelcomeTourAutoShow()` runs when the main screen appears, on every change of `welcomeTourAutoShowInputs`, and when a sheet closes (`NSWindow.didEndSheetNotification`). So the tour waits for a sheet and does not give up.
- **Help → Welcome to Watchtower** calls `openWelcomeTour()`, which ignores the dismissed flag. It is refused while `canOpenWelcomeTour` is false, so the tour never covers a prompt. The menu item greys out for prompts that can be observed. An attached sheet cannot be observed, so then the item stays on and does nothing.

## Taking turns with other prompts

- The consent sheet, What's New, the calendar reconnect popup and the feature-suggestion offer wait while the tour is up. `setWelcomeTourShown` sets `updateService.holdsWhatsNew`; What's New runs again on close through `heldWhatsNewVersion`.
- `mainCommandsEnabled` disables the menu commands that act on the main window. Welcome to Watchtower, Quit, Settings and Quick Capture stay on.
- **Run Automation** stays enabled but does nothing: `showRunAutomationPalette` returns early. It sits in the App body's own `CommandGroup`, not in a `Commands` type that tracks `AppState`.

## Closing

- `closeWelcomeTour(dontShowAgain:)` closes the tour for this launch. Esc and every **Start using Watchtower** button call it. The page's own buttons and Esc inside the page post `close`.
- **Don't show again** also sets `welcomeTour.dismissed` (`WelcomeTourPresenter.dismissedKey`, a Bool in the app's `UserDefaults`).
- Asking for the background AI consent sheet from Settings closes the tour too (`presentBackgroundAIConsent`), because Settings stays reachable under it.
- **Open <module>** (`openTourModule`, then `openModuleFromTour`) closes the tour and opens `watchtower-nav://<opens>`. An unknown id, a module without `opens`, or a screen that is not in `visibleHelpScreenIDs` leaves the tour up.

## Screen and fallback

- A native toolbar (`WelcomeTourToolbar`: title, mode picker, **Don't show again**, **Start using Watchtower**) sits over a web page. The toolbar works whatever the page does.
- `WelcomeTourModel` holds `phase` (`loading`, then `ready` or `failed`), the mode and `closeRequested`.
- The page has 3 seconds (`readyTimeout`) to post `ready`. A timeout, any `error` message or data that does not load switches to `WelcomeTourFallback` for the rest of the screen's life. A late `ready` never brings the page back.

## Contract with the page

- The page is `WatchtowerDesktop/Sources/WelcomeTourWeb/index.html`. The folder is copied into the bundle, and the screen finds it through `AppBundle.resources`.
- **In:** `WelcomeTourInjected` (`WT_DATA`) holds the data files and `hidden`, a list of `{id, reason}` from `welcomeTourHiddenModules`. The mode goes in through `WT.setMode`, except a mode that the page reported itself.
- **Out:** one message handler, `tour`, decoded to `WelcomeTourMessage`: `ready`, `open(module)`, `close`, `mode(mode)`, `error(text)`.
- **Hidden modules** stay on the map, dimmed. The inspector shows the reason (`SidebarVisibility.hiddenReason`) in place of **Open**. The reason "Turned off by your organization." cannot appear: `policyDisabledFeatures` is always empty here, because `ManagedPolicy` has no feature key.
- **Reduce Motion** turns off hover motion, pulses and ball flight; layers and steps switch at once.

## Keyboard

- **`.disabled` turns off SwiftUI controls only.** So the tour takes the window's first responder (`WelcomeTourKeyboard`): the web view on `ready`, and `WelcomeTourKeyboardHolder` while loading and in the fallback, where Esc closes.
- When the tour goes, it gives the keyboard back to the view that had it, if that view still shows and nothing took the keyboard since.
- The AppKit key catchers on the main screen (`OwnerAskKeyCatcher`, `SessionsPanelKeyView`, the double-Shift monitor, `WorkbenchBackSwipeCatcher`) read `context.environment.isEnabled` and take nothing while it is off. A new catcher must do the same.
- In the page, the left and right arrows move between the chapters of Where it runs.

## Lockdown of the web view

`WelcomeTourWebView` follows the rules of `SandboxedHTMLView` ([html-artifacts.md](html-artifacts.md)):

- a non-persistent data store, and file access to the `WelcomeTourWeb` folder only;
- a content rule list that blocks every `http(s)` and `ws(s)` load, compiled before the first load. If it cannot be compiled, nothing loads and the fallback shows;
- WebRTC, DNS prefetch and link preconnect are off;
- every navigation except the page itself is cancelled; the UI delegate opens no window, grants no camera or microphone and picks no file.

## Data files

In `WatchtowerDesktop/Sources/WelcomeTourWeb/data/`, read by the page and by `WelcomeTourData.load` (WatchtowerCore):

- `catalog.json`: the modules on the map. `opens` is a `SidebarDestination` raw value or an Inbox nav host; without it there is no **Open**.
- `module-io.json`: what goes into and out of each module.
- `stories.json`: the stories, the three role stories first. The minutes of a story's steps add up to its scoreboard.
- `where.json`: the Where it runs article.
- `claims.json`: the claims table, and the `tags` that tie tour strings to claims.

## Claims

Every privacy or availability claim of the tour is a row of `claims.json`: `id`, `status` (`available` or `planned`), `trigger` (a narrow regex) and, for an available claim, `source` and `phrase`. `WelcomeTourDataTests` checks that:

1. the phrase of an available claim is in its `source` page word for word;
2. a string tagged with a planned claim says planned or coming, or sits under a callout title that does;
3. no untagged string matches a trigger, and every tag names an existing string and a known claim;
4. the badge of each availability row agrees with the status of its claim.

**So an edit of `docs/guide/concepts/privacy.md` can fail the Desktop suite.** Keep the claim's phrase, or change `claims.json` in the same change. When something planned ships, change its status in that release.

## Tests

- Core: `WelcomeTourDataTests`, `WelcomeTourMessageTests`, `WelcomeTourPresenterTests`.
- App: `WelcomeTourAppStateTests`, `WelcomeTourKeyboardTests`, `WelcomeTourModelTests`, `WelcomeTourPageTests`, `WelcomeTourRoutesTests` (fails when `opens` names a screen that does not exist), `WelcomeTourWebViewTests` (includes a real network-block check).
- Design shots: `DesignShotFixtures+WelcomeTour`.

## Limits

- No managed-preferences key turns the tour off.
- The stories are fixed text, not the owner's data.
- The map is outside the style guide's colour rule and the kit lint: it is always dark and uses brand colours in hex. The toolbar and the fallback follow the style guide.
