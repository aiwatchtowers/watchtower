# Stream Deck: allow or deny an agent's request

![The deck's screens](boards.png)

Sample data. The new keys use the plugin's own colours and font. Target #3588, direction from ask #3107.

## What the owner does

1. An agent that waits for a permission blinks on the first row, as today.
2. A press on it opens the session on the Mac, as today. The deck shows the tool, the session's title and the whole request.
3. The owner reads it and presses **Allow** or **Deny**.
4. The key shows **Sending**, then **Allowed** or **Denied**. After 2 seconds the main screen returns.

**Allow** is good for this one request only, as on the Mac's card. It never makes a rule.

## The text of the request

- It is shown whole on 15 keys: first in large letters, then in small letters if it does not fit.
- A new line of the command starts a new line on the key.
- A word that does not fit on a line is cut without a hyphen. A thin amber mark at the edge shows that the word goes on.
- Small letters hold about 500 characters. This depends on the text.

## Added with the spec

![New lines and spaces](boards-2.png)

The boards above do not show whether a line is new or only wrapped, and in a shell a new line starts a new command. A thin blue mark on the left now shows where a new line of the command starts. Spaces are drawn as they are.

## When there is no Allow

**Open on Mac** takes the place of **Allow**. **Deny** stays.

| Request | Text on the deck |
|---|---|
| It does not fit on the keys, or Watchtower stored only a part of it, or it has characters that the deck cannot draw exactly | "Too long to read here." or "Read it on your Mac." |
| It changes agent or shell settings. Watchtower's own card on the Mac does not allow these either | "It changes agent or shell settings." |

A session that waits but has no stored request (Codex, for example) shows only **Open on Mac**, as today.

## Rules

- A press answers only the request on the screen. A new request does not replace it under the owner's finger: the key shows **Already closed**, then the main screen returns.
- **Allow** and **Deny** have an empty key between them.
- The signature, the Keychain key, the locked-Mac check and the switch in Settings are the ones that answers and approvals use. The switch's label gets the new action: **Answer asks, approve reviews and allow agents' requests from the Stream Deck**. It stays off by default.
