# Agent browser: open pages, closed agent — design (board #3418)

Mockup: [panel.html](panel.html), nine states, neutral sample data.

## Why

Today nothing outside the granted sites loads. Modern sites take their scripts, captchas and sign-ins from other hosts, so pages come up bare and "Sign in with …" does not finish. The limit moves from the page to the agent.

## What changes

| Who | Today | New |
|---|---|---|
| The page | loads from granted sites only | loads scripts, styles, pictures and frames from any public site |
| The agent | opens, reads and acts on granted sites | the same; a frame of another site is neither read nor clicked |
| The owner, with the wheel or in a sign-in | granted sites, plus an **Allow … for sign-in** prompt per host | any public site, no prompt |
| `eval` | runs without a question | asks the owner every time |
| Localhost, IP addresses, non-standard ports, downloads | closed | closed, for the page's own requests too |

## New in the panel

1. The line under the address reads "The agent works on: example.com" instead of "Allowed: example.com": other sites load now, so "allowed" would be wrong.
2. On a site outside the grant the status line says "You are using the browser · hidden from the agent". **Give back to agent** there closes the page (states 2, 3).
3. The script question sits in the panel, for a workbench session and for the chat alike (state 4): the page it is about is right there, and only the app itself can hold the script back, whatever the agent's own permission mode is. It cannot be answered from the iPhone; without an answer in 90 seconds the agent goes on without the script.
4. A sign-in window opens over the page from the owner's click and may report back to it (state 6). Without it most "Sign in with …" buttons cannot finish.
5. The prompt **Allow <host> for sign-in** goes away.

States 8 and 9 were drawn after the approval, from the approved spec (§3, §6): **Run once** that waits for Give back, and the warning after a script.

## Risk that stays

A page can fool the agent into typing what it knows into the page's own form, and the page can send that anywhere. Closing it would need the old block. The agent holds no passwords, and `eval`, the direct way out, asks.

Passkeys stay out (ask #2856).
