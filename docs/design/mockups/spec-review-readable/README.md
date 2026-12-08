# Spec review — readable chapters, short cards, clear steps, Discuss on a chapter (mockups)

Spec: [`docs/superpowers/specs/2026-12-08-spec-review-readable-design.md`](../../../superpowers/specs/2026-12-08-spec-review-readable-design.md) (board #2685). Rendered by `make desktop-shots` from `WatchtowerDesktop/Tests/DesignShots/DesignShotFixtures+SpecReviewReadableMock.swift`: static sample data (a spec "Acme: export button"), design only, no logic wired. Each screen has a light and a dark PNG. The numbers in brackets are the owner's complaints in the spec's "Why".

## Read by chapter

- [Chapter rendered](spec-review-readable-chapter-rendered-light.png) ([dark](spec-review-readable-chapter-rendered-dark.png)) — the chapter text as Markdown (headings, bold, code spans, a list), folded under "Section text · 84 words" with the hint "Select text to comment", above the cards (1, 4; spec §1).
- [Chapter comment](spec-review-readable-chapter-comment-light.png) ([dark](spec-review-readable-chapter-comment-dark.png)) — a saved margin comment beside its tinted passage, and a fresh selection offering **Comment**, as under **Read the spec** (4; spec §1, D4).
- [Chapter rendering](spec-review-readable-chapter-rendering-light.png) ([dark](spec-review-readable-chapter-rendering-dark.png)) — the chapter opened while the renderer still works: a progress view in its place (spec §1 "Failure").
- [Empty chapter](spec-review-readable-chapter-empty-light.png) ([dark](spec-review-readable-chapter-empty-dark.png)) — a chapter with no text: "No text in this section", no hint, no **Comment** (spec §1 "Failure").

## The cards

- [Cards](spec-review-readable-cards-light.png) ([dark](spec-review-readable-cards-dark.png)) — chips on their own line above a full-width title (the long Russian title of the owner's screenshot), one quote, the reviewer's note only when it says more than an id, the buttons in one flow row; a Differs card keeps both quotes and its id-only note "D4." became the label "Decisions · D4"; As agreed as one row with **Discuss** / **Not useful**, folded and opened (2, 6; spec §2).
- [Cards in a finished loop](spec-review-readable-cards-loop-light.png) ([dark](spec-review-readable-cards-loop-dark.png)) — **Fix** and **Discuss** only, As agreed never gets **Fix**, and the bottom button "Back to Answer →" (2, 3; spec §2, §3).

## The steps

- [Plain review](spec-review-readable-steps-plain-light.png) ([dark](spec-review-readable-steps-plain-dark.png)) — the picker "1 Summary · 2 Read by chapter · 3 Answer" on Summary, "Next: Read by chapter →" at the foot; the Read by chapter screens above end in "Next: Answer →" (3; spec §3).
- [Finished loop](spec-review-readable-steps-loop-light.png) ([dark](spec-review-readable-steps-loop-dark.png)) — the picker "1 Answer · 2 Summary · 3 Read by chapter", opening on Answer: the dispute, what you marked, the note, **Request changes** / **Approve** (3; spec §3).

## Discuss

- [Chapter thread](spec-review-readable-chapter-thread-light.png) ([dark](spec-review-readable-chapter-thread-dark.png)) — **Discuss** next to the chapter heading opens a thread under it; the composer reads "Ask about this chapter" (5; spec §4, D3).
- [Document thread](spec-review-readable-document-thread-light.png) ([dark](spec-review-readable-document-thread-dark.png)) — **Discuss the document** on Summary; the composer reads "Ask about the document" (5; spec §4, D3).
