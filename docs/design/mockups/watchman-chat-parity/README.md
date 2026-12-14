# Watchman chats, part 2 (#3014) — mockups

Only one new control needs a mockup: the iPhone microphone in every chat (ask #2567: "Делать во всех чатах
телефона"). Everything else in the spec switches on controls the work chat already has (attach, quotes, edit,
branch switcher, model pill) and has no mockup.

- **iPhone voice input in every chat** — [`phone-voice.html`](phone-voice.html), published:
  https://claude.ai/artifact/BPKujEn3ZFohWqZ5RjQW6G

What it shows, drawn from the real composer (`ChatComposerField.row`: attach, field, dictation slot, send — the Mac
fills the slot with `MacDictatedField`, the phone fills none today):

1. Main chat, idle — mic between the field and Send.
2. Speaking — field highlighted, words land live, a capsule with time, level and stop.
3. Watchman goal chat after stop — text stays in the field to edit and send; nothing is sent by voice alone.
4. Watchman console — on ChatUI's composer (spec D10), with the mic.
5. A meeting is recording — mic greyed, one line says why; the recorder always wins.
6. Permission refused — one red line with a link to Settings.

Decisions to check: on-device recognition only; no pause and no AI clean-up on the phone (the Mac's chat mode skips
clean-up too); the workchat terminal bar and board comment fields keep the keyboard's own mic.
