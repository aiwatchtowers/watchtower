# Connect assistant in the Watchtower browser — design (board #3904)

Mockup: [panel.html](panel.html), seven states, neutral sample data.

## Why

The connect assistant clicks through vendor consoles in the owner's Chrome through the Claude extension. That needs an install and a claude.ai sign-in before the first connection, works for Claude only, and breaks when the extension is lost. Watchtower now has its own browser, so the assistant uses it.

## Decisions it rests on (ask #3347)

1. The extension path is removed. What stays: Watchtower's browser, **Guide me in words**, **Set up by hand**.
2. **Start** copies the owner's Chrome logins into the browser. Without Chrome the owner signs in in the browser.
3. **Start** is the permission for the playbook's sites. No separate permission card.

## What changes

| | Today | New |
|---|---|---|
| Where the assistant clicks | the owner's Chrome, through the extension | the browser inside Watchtower |
| Setup before the first run | install the extension, sign in to claude.ai | none |
| Codex | words only | the browser too |
| "The browser isn't connected", **Check again** | a panel state | gone |
| Sites the assistant can reach | only its first open is checked | it stays on the playbook's sites |
| A page that shows a secret | the owner is asked to close it | the assistant cannot read the browser while the secret card is open |

## New on screen

1. Mode line: "Using the browser in Watchtower" (state 1).
2. One line under **Start** says what Start allows: the playbook's sites, the Chrome logins, a possible macOS password prompt (state 1).
3. During a run the browser takes the place of the Connections list, or of the onboarding step's rows; the assistant panel stays (states 2, 3). The bars are the agent browser's own. ✕ on the address bar returns to the list and keeps the run; **Show the browser** in the panel brings it back. The run's **Cancel** and the panel's ✕ end the browser too, so the browser's own **Stop** is not shown.
4. The onboarding window grows to 1100 pt wide while the browser is open, and returns after (state 3).
5. A sign-in uses the browser's sign-in row (state 4). A failed Chrome read is one line in the panel.
6. While a secret card is open the owner has the browser and the assistant does not see it (state 5).
7. A site that refuses this browser moves the run to words (state 6).

## Unchanged

Words mode, by hand, the secret and confirm cards, the states thinking, waiting, failed, busy and done.

## Risk that stays

Google and some captcha providers can refuse a sign-in inside an app's browser. Two of the fourteen playbooks work on `console.cloud.google.com`; they fall back to words (state 6). Passkeys do not work in this browser.
