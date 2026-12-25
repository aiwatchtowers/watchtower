# Stream Deck

## Keychain check

Checked by hand on 2026-12-25, macOS 27.0.1 (26A434), before any product code (Gate G1 of `docs/superpowers/plans/2026-12-25-stream-deck-answers.md`). A small command-line app signed with the app's Developer ID identity added a login keychain item the way the app does; `/usr/bin/security find-generic-password -w` read it, as the plugin does.

| Read by | The owner pressed | Result |
|---|---|---|
| `security` | Allow, five reads in a row | the key each time, exit 0, after 10–18 s |
| `security` | Deny | no key, exit 128 |
| the app that added the item, no dialog allowed | — | the key |
| a second version of that app, same signature (an app update) | — | the key |
| a program with another signature, no dialog allowed | — | refused, `-25293` |

- Allow is good for one read: `security` was still not in the item's access list after three reads, so macOS asks again each time. Always Allow was not tested; it would let every process that runs `security` read the key.
- The first four Allow reads were meant to include a Deny; the owner reported pressing Allow in them. The dialogs were seen by the owner, not recorded by the check.
