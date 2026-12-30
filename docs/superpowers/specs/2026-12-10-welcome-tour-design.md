# Welcome tour — what Watchtower is, where it runs, how it works together (design)

**Status:** approved (ask #1246). **Board:** the feature target (Welcome tour, under First run). **Audience:** the builder planning it.

**Mockup (the reference for look and motion):** [`docs/design/mockups/welcome-tour/b-v3.html`](../../design/mockups/welcome-tour/b-v3.html), with its data in `catalog.json` and `module-io.json` and the approved stories in [`stories/`](../../design/mockups/welcome-tour/stories/). Earlier rounds: `a-vs-b.html` (format comparison), `b-v2.html`.

## Intent

A new customer finishes onboarding (Goals → Connect → Background AI) and lands in an app with twenty sidebar entries and no idea what ties them together. The welcome tour is one screen that answers three questions:

1. **What is inside, and how does it fit?** Watchtower is an IAE, an *Integrated Agent Environment*: communication, knowledge and work in one environment. The modules sit on one map in three zones around a shared core, each with what flows into it and what comes out.
2. **Where does it run?** On your computer. Not a cloud service: the Mac app and the tower run on your Mac; your AI is your own subscription; the iPhone is a window onto your tower over iCloud or the Relay; a headless tower can keep running on a machine you own. With honest availability badges and the security story.
3. **How does it work together?** A few role stories (developer, product manager, team lead) play one working morning across the modules, the sources it pulls from, the Mac and the iPhone, and end with what you saved.

It is skippable, carries "a bit of technical stuff" to earn a developer's trust, and is a little futuristic in look: the console style of the mockup.

## Goals

- The customer understands the three zones and that it all runs on their computer, in about a minute of looking.
- Every module is one click from its "how it works" and from opening it.
- Reopenable at any time from the **Help** menu.

## Non-goals

- Not a replacement for onboarding: it collects no goals, connects nothing itself and writes no config except through actions the app already has.
- Not marketing for people who have not installed the app (no website, no share link).
- Not a guided tour over the real UI (no coach marks).

## Anti-goals (a failure even if it works)

- **Overclaiming "local".** Watchtower sends the text of AI requests to the customer's provider and reads their sources over the network. Every privacy and security claim must match `docs/guide/concepts/privacy.md` and the feature notes it rests on; a developer with a network monitor must not catch a lie.
- **Presenting the planned as shipped.** Anything not in a release carries a **Planned** badge (Linux and Windows apps, Nightwatch).
- **Fake measurements.** The minutes on the story scoreboards are an illustration and say so on the screen.
- **Nagging.** Auto-showing again after **Don't show again**.
- **Time- or day-adaptive content** (house rule): the screen is the same whenever it opens.

## When it shows

Unchanged from the first draft, already settled:

- **Auto-show:** after onboarding finishes, the tour opens on landing, and then at every launch until the customer chooses **Don't show again**. Esc, **Start using Watchtower** and opening a module close it for this launch only (ask #1153).
- **Existing installs** follow the same rule from their first launch of the version that ships it. (*Builder's call.*)
- **Manual:** **Help → Welcome to Watchtower** opens it whatever the flag.
- **Dismissed flag:** one app-wide `UserDefaults` key, `welcomeTour.dismissed` (Bool); no Go side, no dual path. (*Builder's call.*)
- **Other launch windows:** it never opens over another blocking prompt; on an existing install it waits until What's New has settled and the Background AI consent, if due, is answered (`isWhatsNewSettled`, the gate `BackgroundAIConsentPresenter` uses). (*Builder's call.*)

## The screen

The tour takes the **whole content area of the main window**, not a popup and not a separate window, and hides the sidebar while it is open (conversation). macOS look with translucency:

- **Toolbar:** title *Welcome to Watchtower* with the sub-line *An IAE: communication, knowledge and work in one environment*; a segmented control with three modes, **Explore · Where it runs · See it work together**; **Don't show again** and the primary **Start using Watchtower** on the right.
- **Map** on the left, over the whole height.
- **Inspector** on the right: a glass panel, full height, no border (vibrancy material), about 380 pt wide. All explanatory text lives here.

Keyboard: Esc closes; ← / → move chapters in *Where it runs*.

### Mode 1 — Explore

- **The map:** a circle of three sectors around the Watchtower core: **Communication** (blue: Inbox, Your day, Catch-up, Tracks, Reactions, Meetings), **Knowledge** (purple: Knowledge graph, Chat, Search, Digests, Ideas & Decisions, People), **Work** (orange: Workbench, Targets, Watchman, Automations, Agent insights, Connectors). Thick, two-strand "bridges" link each zone to the core, equally weighted in all three zones.
- **Brand:** the Watchtower mark (three towers) sits in the core; the palette is the brand's aubergine background with amber accents and the three zone colours; on opening, the sectors unfold out of the core.
- **Zone cores:** each zone has a core module, drawn larger and nearest the centre: **Inbox** (Communication), **Knowledge graph** (Knowledge), **Workbench** (Work). Jira and Linear are not modules: they are sources under **Connectors**.
- **Life on hover:** each zone has its own quiet animation on hover (the mockup's `LIFE`). Hovering the **core** closes the gaps between the sectors, lights the bridges to the centre and wakes all three zones at once.
- **Searchlight:** a cone from the tower follows the pointer around the map; a module it lands on gets a yellow ring, on its own layer, so a module's pulse never wipes it.
- **Zone click:** the zone comes forward; the inspector explains the zone in two lines and lists its modules.
- **Module click: the module console.** The module sits in the middle with its **IN** rows (what flows into it: sources and other modules) and **OUT** rows (what it gives back), each wired to the module. Hovering a row lights its wire, sweeps the row and fires pulses along the wire; clicking a row opens that module. Under the module, **WHAT IT CAN DO**: a console of numbered keys, one per feature in the catalog (`features`); clicking a key shows that feature in the inspector. The inspector shows the module's hook, what it does, an example, "under the hood", what it needs, and **Open <module>**.
- Content comes from a catalog (the mockup's `catalog.json`: `name, hook, what, example, under_the_hood, needs, features, guide`, plus `opens`: the screen **Open <module>** goes to) and an IN/OUT table (`module-io.json`). A module without a screen of its own opens the screen it lives in: Knowledge graph → Memory, Reactions → Inbox, Connectors → Connections, Search → Chat (search lives in the chat; **open for the owner**, see Builder's calls).

### Mode 2 — Where it runs

A console of layers, the mockup's style: a status line (`RUNS ON: YOUR COMPUTER · WATCHTOWER CLOUD: NONE`), framed panels, wires with locks on sealed links.

- **The host frame, "Runs on your computer":** the **Mac app** (*the window you work in*) wired to the **tower** (*background service*), and three keys inside: **Database · encrypted** (badge **Planned** until database encryption ships, see Contracts), **Voice · on device**, **Local LLM · this machine**. Platform chips: **macOS · Available**, **Linux · Planned**, **Windows · Planned**.
- **In · your sources** (Slack, Mail, Calendar, Jira · Linear, Meetings) wired into the tower.
- **AI · yours, text only:** Claude (default, Claude Code) and Codex (reserve, Codex CLI).
- **Channels to the iPhone, end to end:** **iCloud** (free, tens of seconds) and **Relay** (paid, live, under a second).
- **Device · iPhone app:** Asks, Workbench, Calendar · recaps, Record, Chat (Relay).
- **Always on · other towers:** **Headless tower** (any Mac or Linux box, via the Relay) and **Nightwatch** (*Planned*).
- Clicking any element shows a small console callout beside it with 3–4 facts.

**Navigation is a scrolling story** (ask #1219: option A plus the chapter rail of B). The inspector is one long article of five chapters — **01 Host · 02 AI · 03 iPhone · 04 Always on · 05 Security**; the chapter whose top passes the upper third of the panel reveals its layer on the console (earlier layers stay, later ones are dimmed). A **chapter rail** of five keys under the console shows where you are and jumps to a chapter; ← / → do the same. Each chapter ends with an **Availability** block (Available / Available · free / Available · paid / Planned). The article closes with **Explore the modules →**. The copy is the mockup's `STEPS`; its claims:

- the app and the tower run on your Mac; no Watchtower account, no Watchtower server holding your data; one database on this Mac ("encrypted at rest" only once database encryption ships; until then the chapter says encryption is coming); closing the window leaves the tower running from the menu bar, **Pause Sync** stops it;
- AI is your own Claude or Codex, with a preferred one and a reserve; only the text a task needs is sent; nothing runs in the background until allowed; companies can pin providers; a local model through Ollama, LM Studio or vLLM; speech recognised on the Mac (WhisperKit, Parakeet, Apple Speech);
- the iPhone never talks to an AI provider and never holds your sources; two channels, both sealed end to end, keys only on your devices; iCloud vs Relay compared side by side (Relay: under a second, chat from the phone, drives a headless tower, pushed alerts, one iPhone for up to three Macs, we see sizes and timing, never content); pairing needs a 4-digit code confirmed on the Mac;
- a headless tower runs on any machine you own (Mac mini, Mac Studio, Linux box, even a Raspberry Pi), listens on no port, reaches the phone only through the Relay, runs Workbench sessions only; Nightwatch, planned: your own always-on secure environment where agents run with your secrets in a hardware enclave, only you hold access, attestation proves its code, and you talk to it from the phone while your tower sleeps.

### Mode 3 — See it work together

A story list in the inspector; picking one plays it on the Explore map (conversation: the playing dot over a scroll-driven version).

- **Playback:** a ball flies from module to module in order. It **enters** a module, the module **fills** with its zone colour and stays lightly tinted, and the ball flies on. The trail is drawn between modules and **stops at each module's rim**: no line crosses into a circle. Pace: about 2 s per hop, a pause of about 1.25 s on each step.
- **Sources:** a step that pulls from or sends to an outside tool (Jira, Slack, Calendar, Mail, Confluence, Linear, GitHub) shows that tool as a chip on the rim, with pulses flowing in (or out, marked `→`). Past steps' chips stay as faint traces, so by the end the whole picture of where things came from and went is visible.
- **Steps list:** each step shows the module, its zone and a **Mac** or **iPhone** badge, with the time at the start of its text; the current step is highlighted.
- **Time saved:** a counter on the map adds each step's minutes; at the end the inspector shows the payoff line and a scoreboard, **What you saved today**, with the total and three lines, and the note *An illustration of a typical day, not a measurement.*
- **Stories:** the three role stories, approved one by one: Developer (ask #1232), Product manager (ask #1235), Team lead (ask #1239), in `docs/design/mockups/welcome-tour/stories/`. They come first in the list; the catalog's eight single-thread stories follow (see Open questions).

## Approaches

**Format** (decided): A — a three-step pager window (first draft); **B — one map that unfolds, the chosen one** (conversation, after `a-vs-b.html`); C — an intro inside the Goals step.

**How to build the screen** (open for the owner):

- **1. Native SwiftUI** (`Canvas`/`Path` drawing, `TimelineView` animation, DesignKit for the inspector and toolbar). Fits the style guide and accessibility; costs a rewrite of the mockup's SVG, its motion and its hit-testing, which is most of the mockup.
- **2. A bundled local page in a `WKWebView`** (the mockup turned into a shipped resource, no network, the data files generated from the catalog), with the toolbar and the inspector frame native. Keeps the look and motion exactly and is far cheaper; the map is a web view, so VoiceOver and keyboard focus need explicit work, and the style-guide rules apply only to the native frame.
- **What 2 gives up, explicitly:** the kit lint and DesignShots do not see the map; VoiceOver and keyboard focus for the map are built by hand (each module and row an accessible element in the page); the map's colours sit outside the semantic-colour rule (see Contracts).
- **Recommendation: 2**, with the inspector text rendered in the page and the toolbar native; the app already ships local HTML previews (`docs/features/html-artifacts.md`), so the WebKit plumbing exists.

## Contracts

- UI text is English only.
- **One catalog** of the map's modules and one IN/OUT table, checked into the repo. The map's set is its own (it is not the sidebar: Calendar and Home are not on it; Knowledge graph, Reactions and Connectors are). A test fails when a catalog entry's `opens` names a screen that no longer exists, or a module in the IN/OUT table is missing from the catalog.
- **Privacy and security claims** in *Where it runs* live in one table, each with the phrase of `docs/guide/concepts/privacy.md` (or the feature note) it rests on; a test reads the page and fails when a phrase is gone.
- **Claims ahead of their page.** Two claims the owner made are not in the privacy page yet: database encryption (`docs/features/db-encryption.md`: Stage 1 only, every file still plaintext) and the Relay on the iPhone (the page still says the Relay is not in the iPhone version). The database claim ships with a **Planned** badge and switches to *Available* in the release that encrypts existing installs, with its phrase added to the privacy page then. The rule covers every text of the tour, not only *Where it runs*: the catalog (`under_the_hood` and the rest), the inspector copy and the chapters.
- **How the claims test decides.** The claims table lists each claim with an id, a status (*available* or *planned*) and, for an available claim, the phrase of its source page. Every tour string that states a claim carries that claim's id (a field next to the string in the catalog and copy files), and the test checks three things: (1) each available claim's phrase is present in its source page; (2) each string tagged with a planned claim also contains the planned wording ("planned", "coming") or is drawn with the **Planned** badge; (3) no untagged string matches a claim's trigger pattern. Trigger patterns are per claim and narrow: `encrypt(ed|ion)? (at rest|database)` for the database, `end[- ]to[- ]end` for sealed sync, `attest(ed|ation)` and `enclave` for Nightwatch; a plain mention of the Relay as a channel or a badge is not a claim and is not a trigger. So "encryption at rest is coming" passes as a tagged planned claim, and an untagged "encrypted database" fails. The Relay line of `privacy.md` is corrected before the tour ships, so the claims test passes against the page.
- **Availability badges** live in the same table; moving Linux, Windows or Nightwatch to *Available* is a one-line change made in the release that ships it.
- **Open <module>** and opening a module from a console row go through existing `AppState` entry points (`openNavLink`); the tour writes nothing but its dismissed flag.
- No Go side, no Go↔Swift dual path, no migration.
- **The page can fail.** The toolbar is native, so Esc, **Don't show again** and **Start using Watchtower** work whatever the map does. If the map has not reported ready within 10 s, or reports an error, the content area shows a short native fallback (the three beats in one line each) with **Start using Watchtower**; auto-show never leaves a blank window. (*Builder's call* on the deadline; 10 s since ask #1269.)
- **Colours.** The tour is always dark and uses the brand palette in hex inside the map: a deliberate exception to the style guide's semantic-colours rule, limited to the map. The native toolbar and frame follow the style guide.
- User-facing change: a guide page for the tour and the Help menu item, per `docs/guide/WRITING.md`; a Learn card points at **Help → Welcome to Watchtower**.

## Left to the builder

- Final copy polish from the guide pages, within the claims above.
- Reduce Motion: no hover life, no pulses, no ball flight — steps and layers switch without animation.
- Modules hidden by MDM policy or a disabled feature: their node stays on the map dimmed, with the inspector saying why, so the map keeps its shape.
- Window sizes below the mockup's: the inspector keeps its width; the map scales.

## v1 limits

- No MDM key to turn the tour off.
- Stories are fixed text, not built from the customer's own data.

## Open questions for the owner

- **How to build it:** native SwiftUI or the bundled page (recommendation: the bundled page).
- **The eight old single-thread stories:** keep them under the three role stories, or drop them.
- **Database encryption and the Relay claims** ship as described under Contracts (encryption badged Planned until it ships; the Relay line of the privacy page fixed first).
- **IAE** is spelled out as *Integrated Agent Environment*; the term is not in the README or the guide yet, so shipping it means adding it there.

## Decisions

- Three beats: what is inside and how it fits, where it runs and why it is local, how it works together; short, interactive, a little technical. — conversation
- In the app, not on a website or behind a link. — ask #1153
- Shows after a new customer's onboarding and at every launch until **Don't show again**; reopenable from the Help menu. — ask #1153, conversation
- Format B: one map that unfolds, over the three-step pager. — conversation
- Full content area of the main window, no sidebar, macOS look with translucency; a glass inspector, full height, no border. — conversation
- Three modes, with *Where it runs* between *Explore* and *See it work together*. — conversation
- Bridges to the core equally bold in all three zones, two-strand, restrained. — conversation
- The map carries the brand: the mark in the core, the aubergine and amber palette, the lookout's searchlight. — conversation
- The searchlight follows the pointer; the background darker. — conversation
- Hovering the core closes the sectors, lights the bridges and keeps all three zones alive. — conversation
- Zone composition: Workbench is the core of Work; Jira and Linear go under Connectors; Review and Agents ↔ Watchtower are not on the map. — conversation
- The module console carries WHAT IT CAN DO keys, in the style of a ship's console. — conversation
- Module console: hover lives on the IN/OUT rows, not on the module mark. — conversation
- The searchlight's yellow highlight survives a module's pulse. — conversation
- No "One System" caption. — conversation
- *Where it runs* in the console style of the module view, layered, not a cloud picture; the Mac app shown beside the tower; "runs on your computer". — conversation
- iCloud and the Relay are two channels, described side by side with the Relay's benefits; the Relay is live, not "coming". — conversation
- The iPhone app is shown as its own panel. — conversation
- Database encryption is shown in the tour, as the owner is building it (the owner: "I'm building encryption"); until it ships it carries a **Planned** badge everywhere it appears (proposed in review, **open for the owner**). — conversation
- Navigation in *Where it runs*: a scrolling article that drives the console, plus a chapter rail and arrow keys. — ask #1219
- Linux and Windows apps in chapter 01, badged Planned; availability badges per chapter. — conversation
- A headless tower runs on any Mac or Linux box. — conversation
- Nightwatch is planned: your own always-on secure environment, agents with your secrets, only you have access, talk to it while the tower sleeps. — conversation
- *See it work together* keeps the playing dot (no scroll-driven version, no pinball); the ball enters and fills a module; trails stop at rims; sources stay as traces; a slightly slower pace. — conversation
- Role stories with Mac/iPhone per step and a "what you saved" ending; abstract copy, no invented specifics. — conversation
- Developer story — ask #1232; Product manager story — ask #1235; Team lead story — ask #1239.
- Ready deadline 10 s, fallback stays final for the launch (a cold WebKit start after a restart missed 3 s). — ask #1269

- The spec was approved without comments on its open points, so each takes the option the spec recommends, except how to build the screen, which is being discussed with the owner and recorded separately: database encryption badged **Planned** until it ships, and the privacy page's Relay line corrected first; existing installs follow the new-install rule; hidden modules stay dimmed; the **Open** targets as listed; the catalog's stories stay below the role stories. — ask #1246
- How to build it: option 2, the mockup as a bundled local page in a `WKWebView`, embedded in the main window's content area (not a separate window), with a native toolbar. — conversation
- **Open** routes beyond the spec's four, approved with the plan: Watchman and Agent insights → Workbench, Meetings → Calendar. — ask #1255
- No separate Close button in the embedded overlay: Esc and Start using Watchtower close it. — conversation (plan execution ruling)
- The eight catalog stories are retold like the role stories, each with something at stake (a promise forgotten, a duplicate fix, a debate already decided), times, Mac/iPhone, source chips and a saved scoreboard; approved one by one: asks #1240, #1243, #1245, #1247, #1248, #1249, #1250, #1251. Their text lives in `docs/design/mockups/welcome-tour/stories/`.

### Builder's calls (the owner confirms or overturns them in review)

- Existing installs get the tour with the same rule as new ones. **Open for the owner:** a long-time user may read every launch as nagging; the alternative is once for existing installs.
- The dismissed flag is app-wide `UserDefaults`, not per workspace.
- The tour waits for What's New and the consent prompt on existing installs.
- The story scoreboard carries the line *An illustration of a typical day, not a measurement.*
- **Open** for a module without its own screen: Knowledge graph → Memory, Reactions → Inbox, Connectors → Connections, Search → Chat. **Open for the owner.**
- Hidden modules stay on the map dimmed rather than disappear, so the map keeps its shape. **Open for the owner.**
- No MDM key in v1.
