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
| Playwright's injected script (aria snapshot `mode: "ai"`, `aria-ref` selector) in the isolated world | **not run**: extracting the script from the playwright-core bundle was held for the owner's approval; the prototype already loads it with `--injected <file>` |

## What this means for the design

1. **Native input works.** The main risk of option C, "clicks do nothing", did not show on any test page, including GitHub's client-side app.
2. **The panel can never hide the web view.** A collapsed or closed panel must move the `WKWebView` into a window that stays ordered in but sits off screen. An `orderOut` window, or a view detached from any window, stops the page. Untested: a locked screen, the app hidden with ⌘H, a Space switch. These go to the spec's failure list with tests.
3. **Waiting after an action needs more than the load event.** Client-side apps change the URL with no navigation event. After a click, wait for whichever comes first: a navigation, a URL change, or the DOM settling (no mutations for ~300 ms), with a cap.
4. **A small own outline is enough for most pages.** The prototype's outline (headings plus visible interactive elements with refs `o1…`) costs 52 tokens on a login page, ≈1.6k on a GitHub repo page and ≈5.1k on a Wikipedia article. Its gaps: links without a name (6 on the GitHub page), no iframes, no shadow DOM, no `aria-labelledby`. Playwright's injected script covers those. The decision to vendor it waits for its run.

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
- `browser_read(mode: outline | text | tables | links, find?, offset?, max_chars = 4000)` → one read mode per call, paged, with an optional text filter.
- `browser_act(ref, action: click | type | press | select, text?)` → the URL and title after the action settles, plus a one-line note when the page changed.
- `browser_eval(js)` → targeted extraction in the isolated world. Spike #2817 found it 10–1000× cheaper than a snapshot.
- `browser_screenshot()` → only when the layout matters.

Each answer stays small by default. The agent asks for more instead of receiving a whole snapshot after every click.

## Recommendation

Option C (native `WKWebView`) holds on every check that ran. Two items stay open before the spec:

1. Run Playwright's injected script in the isolated world, after the owner approves its extraction. If it works, the outline uses its aria snapshot; if not, the own outline above is extended for names, iframes and shadow DOM.
2. Add the locked-screen, ⌘H and Space-switch cases to the spec with tests (point 2 above).

Not checked in this spike: signed-in GitHub (the owner signs in by hand in the panel), Chrome-only enterprise sites (the owner picked GitHub only, ask #2745).
