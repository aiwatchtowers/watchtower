# Choose phone access before Link: mockup

**Target:** #3547. **Mockup:** [index.html](index.html), [open in the browser](https://claude.ai/artifact/Q4xfuadVLmCuWKv3oNsLNt). Replaces D5 of `docs/superpowers/specs/2026-12-12-pairing-sheet-grants-design.md` (read-only before Link), by ask #3007.

## What changes on screen

1. The code check step gets four switches in place of the read-only list: Chat, Typing into sessions, Starting sessions, Permission prompts.
2. A new phone starts with only Chat on. A phone linked before starts with its saved access.
3. Starting sessions is off and locked while Typing is off.
4. A phone's request to type is marked in blue; the switch stays off.
5. Link applies the link and the switches together. Refuse or a failure gives nothing.
6. The linked step shows the result. It has no Allow… or Revoke; later changes are made in Settings → Mobile.

## To check

- **No extra dialogs.** Today each Allow… opens a confirmation. Here Link confirms all switches at once, and each switch has a line that says what it gives.
- **The linked step loses its controls.** They repeat the choice made one step earlier.
