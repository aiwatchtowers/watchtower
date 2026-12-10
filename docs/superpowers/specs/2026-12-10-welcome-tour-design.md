# Welcome tour — what Watchtower is, where it works, what is inside (design)

**Status:** draft for the owner's review. **Board:** see the feature target. **Audience of this doc:** the designer drawing the screen and the builder planning it.

## Intent

A new customer finishes onboarding (Goals → Connect → Background AI) and lands in an app with twenty sidebar entries and no idea what ties them together. The welcome tour is one short, interactive screen that answers three questions in under a minute:

1. **What is this?** Watchtower is an IAE, an *Integrated Agent Environment*: one place where your work (chat, mail, calendar, tickets, meetings) and your coding agents (Claude Code, Codex) meet, with an AI layer on top.
2. **Where does it help me?** The surfaces you already work in (Slack, mail and calendar, Jira/Linear, the terminal with your agents, meetings, the iPhone) and what Watchtower does in each, plus the local-first story told honestly.
3. **What is inside?** A quick look at the big modules, each with one line and a way to try it.

It is short, skippable, and carries "a bit of technical stuff": enough to earn a developer's trust, never a lecture.

## Goals

- Read in 15 s per step, under a minute in all; every step skippable.
- Leaves the customer with one concrete next action (a module to turn on or try).
- Reopenable at any time from the **Help** menu, so the owner (and anyone) can look at it again.

## Non-goals

- Not a replacement for onboarding: it collects no goals, connects nothing itself and writes no config except through actions the existing app already has.
- Not marketing for people who have not installed the app (no website, no share link).
- Not a guided tour that drives the real UI (no coach marks over the sidebar).

## Anti-goals (a failure even if it works)

- **Overclaiming "local".** Watchtower sends the text of AI requests to the customer's provider and reads their sources over the network. A screen that says "nothing leaves your Mac" is false; a developer who opens a network monitor catches it. Every privacy claim must match `docs/guide/concepts/privacy.md`.
- **Long.** More than three steps, paragraphs instead of lines, or a video.
- **Nagging.** Auto-showing again after the customer said close.
- **Time- or day-adaptive content** (house rule): the screen is the same whenever it opens.

## When it shows

- **Auto-show:** once onboarding finishes, the tour opens on landing, before Home is used. It then opens at every launch until the customer chooses **Don't show again**. Nothing else stops it: **Close** (✕ / Esc), **Skip**, **Start using Watchtower** and a tile action all close it for this launch only (owner: "until they explicitly close it", ask #1153).
- **Existing installs** (onboarding finished before the version that ships this) follow exactly the same rule from their first launch of that version: every launch until **Don't show again**. (*Builder's call*, see Decisions.)
- **Manual:** **Help → Welcome to Watchtower** opens it any time, whatever the flag. **Don't show again** there sets the flag too; nothing else changes it.
- **Dismissed flag:** one app-wide `UserDefaults` key, `welcomeTour.dismissed` (Bool). App-wide, not per workspace: a person who said no once is not asked again in another workspace. No migration, no Go side, no dual path. (*Builder's call.*)
- **Other launch windows:** the tour never opens on top of another blocking window. A new customer has nothing ahead of it: Background AI consent is onboarding's last step and What's New is not due on a fresh install, so the tour opens right after onboarding. On an existing install it waits until What's New has settled and the consent prompt, if due, is answered (the gate `BackgroundAIConsentPresenter` uses, `isWhatsNewSettled`) and opens in the same launch once they are. (*Builder's call.*)

## The screen

Its own window (`openWindow(id:)`, like Keyboard Shortcuts), not a sheet: the style guide keeps sheets for short blocking flows, and this one must stay open beside the app when it is reopened from Help. The window is centred over the main window, sized by its content with the design kit's spacing tokens (no fixed point sizes), not resizable. Three steps with a pager. Mockups: drawn from this spec as the next step and committed to `docs/design/mockups/welcome-tour/`; the spec links them once they exist, and the window goes to the owner as a review ask with its shots before merge (style guide). Header: step dots and **Skip**. Footer: **Don't show again** on the left, **Back** / **Next →** on the right; the last step's right button is **Start using Watchtower**.

```
┌─────────────────────────────────────────────────────────┐
│ ● ○ ○                                            Skip ✕ │
│                                                         │
│                  <step content>                         │
│                                                         │
│ Don't show again                       ← Back   Next →  │
└─────────────────────────────────────────────────────────┘
```

Keyboard: ← / → change steps, Esc closes, Return = primary button.

### Step 1 — What an IAE is

- Headline: **Your work and your agents, in one place.** Sub-line: *Watchtower is an IAE: an Integrated Agent Environment.*
- A small animation (≤ 3 s, plays once, respects Reduce Motion): scattered source icons (Slack, mail, calendar, Jira, terminal) fold into one stream labelled *Inbox · Chat · Workbench*.
- Three one-line "why it's for you" points: *It tells you what needs you.* · *It gives your Claude Code and Codex sessions a board to work from.* · *It remembers your work so you don't have to.*
- Technical aside (small, monospaced, optional to read): *Go daemon + SwiftUI app + one encrypted SQLite database on your Mac.*

### Step 2 — Where you work, and what Watchtower does there

An interactive map: the Mac in the centre, the surfaces around it. Clicking (or hovering) a surface shows a 2–3 line panel beside the map: what Watchtower reads there and what it gives back.

| Surface | What it gives back (one line each, final copy by the builder from the guide) |
|---|---|
| Slack | Digests, tracks, what needs your reply, actions by emoji reaction |
| Mail & calendar | Daily briefing, meeting prep, mail in the Inbox |
| Jira / Linear | Tickets in your plan, status history |
| Meetings | Recorded and transcribed on your Mac |
| Terminal (Claude Code / Codex) | Workbench: sessions, a board, asks, reviews |
| iPhone | Inbox, chat and agent asks on the phone |

**What's local**, a toggle or a second layer of the same map: the arrows change to show what goes where:

- stays on the Mac: synced data, AI results, sign-ins, search index, meeting audio and transcription;
- goes out: requests to the sources you connected, the text of AI requests to *your* provider (Claude or Codex), and, only if you turn it on, iPhone sync, end-to-end encrypted, through your own iCloud (or the Relay, once the phone app supports it): only ciphertext leaves;
- never: no Watchtower account, no analytics, and no Watchtower server that can read your data. (*Builder's call:* "no Watchtower cloud" is not used, since the hosted Relay exists; the claim is "nothing readable", which the privacy page supports.)

Copy for this panel is taken from `docs/guide/concepts/privacy.md` and must change when that page does (a test pins the claim keys, see "Contracts").

### Step 3 — What's inside

A grid of the big modules, about eight tiles: **Inbox**, **Chat**, **Workbench**, **Targets**, **Memory**, **Meetings**, **Catch Up / Digests**, **Automations**. Each tile: icon, name, one line; hover or click flips it to a second line of "how it works" (the technical bit) and its action.

Each tile carries a state chip and one action, reused from Learn and feature readiness, never computed anew:

- **In use**: the module's Learn signal is true (e.g. `workbench.bound`, `meeting.recorded`, `chat.used`, `automation.created`);
- **Turn on**: the feature has a switch and it is off (`turnOnFeatureFromEmptyState`);
- **Connect**: it needs a source that is not connected (`openAccountConnection`);
- **Open**: otherwise (`openNavLink` to its screen).

An action closes the tour for this launch (it does not set the flag) and performs it.

**Before the signals load:** the window can open while `LearnCenter` and feature readiness are still loading. Tiles render at once with no chip and no action button; chips and actions appear together when both sources have loaded, never one guess replaced by another (no **Turn on** flicking to **In use**). If either source fails, or has not loaded within 3 s of the window opening, every tile falls back to **Open** (its screen, `openNavLink`), so each tile always has an action; when the late source arrives, chips and the other actions appear in one step. (*Builder's call* on the 3 s.) A new customer sees mostly Turn on / Open; that is the "onboarding" half of the screen.

## Approaches

- **A. Three-step window with interactive steps 2 and 3** (chosen). Matches the three-beat structure; easy to draw, skip and reopen; interaction lives where it pays: the map and the module grid.
- **B. One "tower map" screen** whose layers unfold on click. More striking, harder to draw, and its layers make a poor fit for a pager.
- **C. Intro folded into the Goals step.** Cheapest, but leaves no place for the IAE pitch or the surfaces, and existing customers would never see it.

## Contracts

- Text is English only (house rule for UI strings).
- Module tiles reuse Learn's signals (`LearnSignal`) and feature readiness; the tour adds no new signal and no Go↔Swift dual path.
- The privacy panel's claims live in one Swift table; each claim carries the phrase of `docs/guide/concepts/privacy.md` it rests on. A test reads that page from the repo and fails when a claim's phrase is no longer in it, so a privacy page edit that drops a promise breaks the build until the tour's copy follows.
- The tour writes nothing but its dismissed flag; actions go through existing `AppState` entry points.
- A user-facing change: `docs/guide/features/home.md` (or a new `welcome-tour.md`) and `docs/guide/features/menu.md` get the Help item, per `docs/guide/WRITING.md`; a Learn card points at **Help → Welcome to Watchtower**.

## Left to the builder

- Final copy per surface and tile (from the guide pages), icon set, animation details within the limits above.
- Tiles with no Learn signal (Inbox, Targets, Catch Up / Digests) never show **In use**; they show **Open**. Intended for v1: no new signal.
- Exact list of the eight tiles if a module is hidden by MDM policy or a disabled feature: a hidden screen's tile is omitted, not shown disabled.

## v1 limits

- No managed-preferences (MDM) key to turn the tour off; a managed install sees it like any other. A key can follow if a company asks.

## Decisions

- The screen has three beats: what an IAE is and why; the surfaces and what Watchtower does in each, with the local story; a quick look at the big modules. Short, interactive, a little technical. — conversation
- It lives in the app, not on a website or behind a link. — ask #1153
- It shows after a new customer's onboarding and keeps showing until the customer explicitly closes it; only **Don't show again** sets the flag. — ask #1153, conversation
- It can be opened again at any time from the Help menu. — conversation

### Builder's calls (the owner confirms or overturns them in review)

- Format A, a three-step window, over B (one tower map) and C (inside Goals): proposed in conversation; the owner said "continue" without picking.
- IAE is spelled out as *Integrated Agent Environment*; the term is not in the README or the guide yet, so shipping it means adding it to both. **Open for the owner.**
- Existing installs get the tour with the same rule as new ones.
- The dismissed flag is app-wide `UserDefaults`, not per workspace.
- The tour waits for What's New and the consent prompt on existing installs; a new customer sees it right after onboarding.
- Its own window, not a sheet.
- "No Watchtower cloud" is replaced by "no Watchtower server that can read your data", because the hosted Relay exists.
- No MDM key in v1.
