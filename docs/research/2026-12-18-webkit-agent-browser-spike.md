# WebKit agent browser — spike results (board #3216)

**Question.** Can the workbench agent browser run on a `WKWebView` inside the Desktop app (owner asks #2742, #2743) instead of headless Chrome driven by `@playwright/mcp`, without losing reliability? And which tool shape gives an agent the most for the fewest tokens (ask #2745)?

**Prototype.** `spikes/webkit-browser/` — a throwaway SwiftPM AppKit app: one `WKWebView` in a window, non-persistent data store, an isolated `WKContentWorld` named `agent`, and JSON-line commands on stdin. Input is native: `NSEvent` mouse and key events sent through `NSWindow.sendEvent`. `drive.py` runs a script of commands and prints each step's time and result size (tokens ≈ chars / 4). Throwaway code, not for the product.

## Results

| Check | Result |
|---|---|
| Native click and typing reach the page as trusted input | **yes**: every `mousedown`, `click`, `keydown` and `input` has `isTrusted: true` |
| Form login (public test login page), by CSS and by outline ref | **pass**: typing fills the fields, Enter and the button both submit, lands on `/secure` |
| Read an article (Wikipedia) | **pass**: `innerText` ≈ 5.2k tokens; raw HTML ≈ 181k |
| Large table (Wikipedia population list) | **pass**: every table as JSON rows ≈ 5.2k tokens (Chrome engine's aria snapshot of the same kind of page in spike #2817: ≈ 149k) |
| Network JSON (fake REST site) | **pass**: `fetch` from the page in the agent world, 18 tokens |
| GitHub, public pages: repo page, README, search, issues tab | **pass**: pages render, search gives 10 results, clicking the Issues link by ref navigates (a client-side navigation: URL changes about 1–2 s later, no load event) |
| Screenshot (`takeSnapshot`) | **pass**: 40–50 ms, 1280×860 |
| Element check before a click | works: scroll into view, then `elementFromPoint` at the centre says whether something covers the element (an off-screen "Skip to content" link reported `hits: false`) |
| Window **hidden** (`orderOut`) | **fails**: `requestAnimationFrame` stops (0/s), `document.hidden = true`, keys arrive but no text is entered, the submit click does nothing |
| Window **shown but off screen** (origin −20000) | **pass**: rAF 60/s, `visible`, login works, screenshot works |
| Playwright's injected script (aria snapshot `mode: "ai"`, `aria-ref` selector) in the isolated world | **pass** (owner approved the extraction, ask #2746): the 334 KB script from playwright-core 1.66 runs unchanged in the `agent` world; aria snapshot takes 10–260 ms; `aria-ref=e17` resolves and a login by refs succeeds |

## Aria snapshot sizes (Playwright's script in WKWebView)

| Page | aria snapshot `mode: "ai"` | own outline | best targeted read |
|---|---|---|---|
| login page | 309 tokens | 52 | — |
| GitHub repo page | 12.3k | 1.6k | `eval`, 50 |
| Wikipedia article | 30.9k | 5.1k | `text`, 5.2k |
| Wikipedia population list | 122k (Chrome engine, spike #2817: ≈149k) | — | `tables`, 5.2k |

The full aria snapshot is the most faithful view (names, states, iframes and shadow DOM handled) and the most expensive one. It belongs behind an explicit read mode, never in an action's answer.

## Window states (owner's question in ask #2746)

What the page does when the Watchtower window is minimised, hidden or behind other apps. "Window input" sends `NSEvent`s through `NSWindow.sendEvent`; "direct input" calls `mouseDown`/`keyDown` on the `WKWebView` itself.

| State | Timers and rAF | Window input | Direct input |
|---|---|---|---|
| visible, app active | rAF 60/s | works | works |
| another app active (Watchtower in the background) | rAF 60/s | **fails**: keys arrive, no text, the click does not submit | **works**, events trusted |
| window covered by another window | rAF 0/s, `visibilityState: hidden`, timers run | works | works |
| window ordered out (`orderOut`) | rAF 0/s, hidden | fails | not run |
| app hidden (⌘H) | rAF 0/s, hidden | fails | — |
| helper window off screen with `canHide = false`, then ⌘H | rAF 60/s, visible | fails | **works**, events trusted |
| window minimised | not measured: `miniaturize` did nothing in the spike app; treated as `orderOut` | | |

So:
- **Input is always direct** to the web view. It works with Watchtower in the background and keeps `isTrusted: true`.
- **The web view never lives in a hidden window.** While its panel is on screen it sits in the panel. When the panel closes, the main window is minimised or hidden, or the app is hidden, the web view moves into a helper window that stays ordered in off screen with `canHide = false`, and moves back when the panel shows again. That keeps timers and rAF running, so pages behave as in a visible tab.
- **A covered window still works** (input passes, timers run), only rAF stops; pages that animate through rAF pause until uncovered. The helper window avoids this too if the web view moves there whenever the panel is fully occluded (`NSWindow.didChangeOcclusionStateNotification`).

## What this means for the design

1. **Native input works, delivered straight to the web view.** The main risk of option C, "clicks do nothing", did not show on any test page, including GitHub's client-side app.
2. **The panel can never hide the web view** (see Window states). Untested: a locked screen, a Space switch, a display going to sleep. These go to the spec's failure list with tests.
3. **Waiting after an action needs more than the load event.** Client-side apps change the URL with no navigation event. After a click, wait for whichever comes first: a navigation, a URL change, or the DOM settling (no mutations for ~300 ms), with a cap.
4. **Two read modes for structure.** A compact outline (headings plus visible interactive elements with refs) answers "what can I click"; the prototype's own one costs 52 tokens to 5k but misses unnamed links, iframes, shadow DOM and `aria-labelledby`. Playwright's aria snapshot covers those at 6–7× the cost. Proposed: vendor Playwright's injected script (Apache 2.0) for its element resolution, accessible names and actionability checks, and build the compact outline from its aria tree (interactive and heading nodes only, refs kept), with the full aria snapshot as an explicit mode.
5. **Cross-origin iframes need per-frame work.** Playwright stitches frames by driving each frame separately; `WKWebView` runs scripts in a given frame only through a `WKFrameInfo`, which public API hands out in delegate callbacks, not as a list. Same-origin iframes are reachable from the main frame. A spec item with a test.

## Agent interface (ask #2745)

Measured on the same pages, cheapest first:

| Read mode | Typical cost | Good for |
|---|---|---|
| targeted `eval` returning JSON | 10–100 tokens | the agent knows what it wants (a count, a field, an API call) |
| outline with refs | 50–5k | finding what to click or fill |
| `tables` as JSON rows | ≈5k for a large table | tabular data |
| `innerText` | ≈5k for an article | reading prose |
| raw HTML | ≈181k | never by default |
| screenshot | ≈1.5k as an image | layout questions only |

Proposed tools (about 600 tokens of schemas, against ≈1.4k for today's 19 tools and ≈5.5k for Playwright's own set):

- `browser_open(url)` → final URL and title only. Before a grant this is the only tool the agent sees (≈100 tokens), as the owner decided in ask #2742.
- `browser_read(mode: outline | aria | text | tables | links, find?, offset?, max_chars = 4000)` → one read mode per call, paged, with an optional text filter.
- `browser_act(ref, action: click | type | press | select, text?)` → the URL and title after the action settles, plus a one-line note when the page changed.
- `browser_eval(js)` → targeted extraction in the isolated world. Spike #2817 found it 10–1000× cheaper than a snapshot.
- `browser_screenshot()` → only when the layout matters.

Each answer stays small by default. The agent asks for more instead of receiving a whole snapshot after every click.

## Recommendation

Option C (native `WKWebView`) holds on every check that ran, with Playwright's injected script vendored for snapshots and element resolution, input delivered directly to the web view, and an off-screen helper window that keeps the page alive while the panel is not on screen. Go to the spec. Open items for it: cross-origin iframes, waiting after client-side navigation, a locked screen, a Space switch, display sleep.

Not checked in this spike: signed-in GitHub (the owner signs in by hand in the panel), Chrome-only enterprise sites (the owner picked GitHub only, ask #2745).
