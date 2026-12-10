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

- **Auto-show:** once onboarding finishes, the tour opens over Home on landing. It keeps opening at each launch until the customer chooses **Don't show again** (or finishes the last step, see below). **Close** (✕ / Esc) only hides it for this launch.
- **Existing installs** (onboarding finished before the version that ships this) — *builder's call, flagged for the owner:* they see it once at the first launch of that version, with the same close rules. The owner's words were "for every customer until they explicitly close it" and later "a screen after a new customer's onboarding"; showing it to existing installs once satisfies both.
- **Manual:** **Help → Welcome to Watchtower** opens it any time, regardless of the dismissed flag; opening it manually never changes the flag.
- **Dismissed state** lives in the database (the workspace's settings/profile row family the app already uses for onboarding state), not only in `UserDefaults`, so it follows the workspace like `onboarding_done` does. *Builder's call* which table.
- **What sets the flag** (*builder's call*): on an auto-shown tour, **Don't show again**, **Start using Watchtower** and a tile action all set it: someone who walked through all three steps, or acted on a tile, should not get it again. On a tour opened from Help, only an explicit **Don't show again** sets it; Start and tile actions leave the flag as it was.
- **Queue with other launch sheets** (*builder's call*): the tour never stacks on another modal. It waits until What's New has settled and the Background AI consent prompt is answered or not due (the same gate `BackgroundAIConsentPresenter` uses, `isWhatsNewSettled`), then shows. A launch that ends with neither settled shows no tour; the next launch tries again.

## The screen

A sheet over Home (not a separate window), roughly 720×520, three steps with a pager. Header: step dots and **Skip**. Footer: **Don't show again** on the left, **Back** / **Next →** on the right; the last step's right button is **Start using Watchtower**.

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

An action closes the tour (counting as seen) and performs it. A new customer sees mostly Turn on / Open; that is the "onboarding" half of the screen.

## Approaches

- **A. Three-step sheet with interactive steps 2 and 3** (chosen). Matches the three-beat structure; easy to draw, skip and reopen; interaction lives where it pays: the map and the module grid.
- **B. One "tower map" screen** whose layers unfold on click. More striking, harder to draw, and no clear "finished" moment for the dismissed flag.
- **C. Intro folded into the Goals step.** Cheapest, but leaves no place for the IAE pitch or the surfaces, and existing customers would never see it.

## Contracts

- Text is English only (house rule for UI strings).
- Module tiles reuse Learn's signals (`LearnSignal`) and feature readiness; the tour adds no new signal and no Go↔Swift dual path.
- The privacy panel's claims live in one Swift table with a test that fails when a claim key is added/removed without updating the copy; the copy is checked against the privacy guide page by review.
- The tour writes nothing but its dismissed flag; actions go through existing `AppState` entry points.
- A user-facing change: `docs/guide/features/home.md` (or a new `welcome-tour.md`) and `docs/guide/features/menu.md` get the Help item, per `docs/guide/WRITING.md`; a Learn card points at **Help → Welcome to Watchtower**.

## Left to the builder

- Final copy per surface and tile (from the guide pages), icon set, animation details within the limits above.
- Which table holds the dismissed flag.
- Tiles with no Learn signal (Inbox, Targets, Catch Up / Digests) never show **In use**; they show **Open**. Intended for v1: no new signal.
- Exact list of the eight tiles if a module is hidden by MDM policy or a disabled feature: a hidden screen's tile is omitted, not shown disabled.

## v1 limits

- No managed-preferences (MDM) key to turn the tour off; a managed install sees it like any other. A key can follow if a company asks.

## Decisions

- The screen has three beats: what an IAE is and why; the surfaces and what Watchtower does in each, with the local story; a quick look at the big modules. Short, interactive, a little technical. — conversation
- It lives in the app, not on a website or behind a link. — ask #1153
- It shows after a new customer's onboarding and keeps showing until the customer explicitly closes it. — ask #1153, conversation
- It can be opened again at any time from the Help menu. — conversation
- Format A (three-step sheet) — proposed in conversation, no objection from the owner.
- IAE = Integrated Agent Environment — builder's reading, the owner did not spell it out; confirm in review.
