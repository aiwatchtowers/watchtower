# Always-on host Phase 1 — UI mockups

Board #2903; spec `docs/superpowers/specs/2026-12-13-aoh-phase1-ui-design.md` (§10 lists every shot).
`index.html` shows each PNG in light and dark. Demo data only.

Regenerate:
- Desktop: `make desktop-shots DESKTOP_SHOTS=<dir>`, then copy `aoh-*.png`
  (fixture `WatchtowerDesktop/Tests/DesignShots/DesignShotFixtures+AOHPhase1Mock.swift`).
- iPhone: `make mobile-shots SHOTS_ONLY=aoh-phase1 SHOTS_DIR=<dir>`, then copy the light and dark
  `aoh-phone-*.png`, scaled to 900 px (`sips -Z 900`)
  (fixture `WatchtowerMobile/Tests/AOHPhase1MockShots.swift`).
