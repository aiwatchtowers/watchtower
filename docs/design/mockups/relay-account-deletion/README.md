# Relay account deletion — iPhone mockups (board #3349)

Apple guideline 5.1.1(v): an account the app creates is deleted in the app. Spec: relay repo
`docs/superpowers/specs/2026-12-20-account-deletion-design.md` §4.1. Drawn over the real Towers screen of the
screenshot tour (S04/S07); what is new is outlined in orange. Demo data only.

![frames](mockups.png)

- **D1** — the Relay card on Settings → Towers gets a red last row, **Delete Relay Account**, in every phase while the
  phone has a relay account. It sits on the card because a paying phone's card opens no other screen.
- **D2** — one confirmation: it names which towers are unlinked (Relay only) and which stay on iCloud, says what is
  not erased at once (14 days, 35-day backups) and that Apple's subscription is not cancelled; **Manage Subscription**
  opens Apple's sheet.
- **D3** — Deleting…: spinner on the row.
- **D4** — Deleted: the free phone's card, "Relay account deleted.", and Manage while Apple still bills; the iCloud
  tower's route line names the reason.
- **D5** — Refused (Relay refused, or did not confirm after a repeat): red line, Try Again; the row stays.
- **D6** — Waiting (no answer): finishes by itself when Relay is reachable; Try Again.
- **D7** — Deleted, but a relay-only tower could not be told: the line names it and the manual step.
- **D8** — the deletion could not start (the iPhone could not save its marker): nothing was sent, Try Again.

Live page: `index.html` (light and dark frames).
