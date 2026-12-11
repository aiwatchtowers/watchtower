# Mobile workchat opens fast — plan (board #2713)

**Spec:** `docs/superpowers/specs/2026-12-08-mobile-workchat-fast-open-design.md` (approved, ask #2208)
**Umbrella:** `feature/mobile-workchat-fast-open` (off `main`). Each task: own worktree and branch off the umbrella,
local `git merge` into the umbrella after its review; one PR umbrella → `main` at the end.

**Every brief carries:** `docs/review/review-rules.md` (Go sections; Swift / Desktop conventions apply to the Kit and
the phone), `CLAUDE.md` Build & Test inner loop, the spec's failure-mode / writer / test rows for the task, and the
guard list of the task below. Inner loop only per task (`go test ./internal/<pkg>`, `make kit-test FILTER=…`,
`make mobile-test MOBILE_FILTER=…`, `make lint-diff` for Go, `make lint-swift` for Swift); the full gate runs once on
the umbrella before the PR. Tests never wait on wall-clock: fake clocks, the existing `ChatTiming`/`Now` seams.

| Task | Lane | Depends on |
|---|---|---|
| T1 Hub timing line | Go | none |
| T2 Phone timings + `last_open` param | Swift | none |
| T3 Tail first + `last_open` on the hub | Go | T1, T2 |
| T4 Kit `kept_chats` | Swift | none |
| T5 Phone shows the kept chat | Swift | T2, T4 |
| T6 Contracts, docs, guide | docs | T3, T5 |

## T1 — Hub timing line (spec Part 1, hub)

Files: `internal/hub/slices/sources/session_chat.go`, `internal/hub/actions/handlers/chat_request.go` (watch carries
the request's `created_at` and receipt time to the source), tests beside them.
- One `log.Printf("hub slices: session chat open: …")` per watch opened by a request (not per run, not per repeat
  inside a live watch): `request_age_ms` (clamped ≥ 0), `read_ms`, `entries`, `payload_bytes`, `stored_to_saved_ms`
  (payload stored → the publisher's acknowledged save of that record; find the publisher's save completion for kind
  `session_chat` — if none exists, add the narrowest callback, no new goroutine). A failed read: `read_failed` + error
  class. Numbers and enums only, no entry text, no title.
- Tests: `TestSessionChatOpenLogsOneLinePerWatch` (two requests in one watch → one line; a watch after expiry → a
  second; the line holds no entry text — assert with a fixture whose text is a unique marker).
- Guards to run: `go test ./internal/hub/...` (FEED-05 `TestFeed05_*`, `TestSessionChat*`, `log_noise_test.go`).

## T2 — Phone timings + `last_open` param (spec Part 1, phone)

Files: `WatchtowerKit/Sources/WatchtowerKit/Models/WorkbenchActionParams.swift` (`SessionChatRequestParams.lastOpen:
SessionChatOpenTiming?`), a new Kit fixture `WatchtowerKit/Tests/Fixtures/workbench/session_chat_request_last_open.json`
(the encoded params with every field), phone `SessionChatViewModel.swift`, `WorkchatView.swift`,
`SessionChatView.swift`.
- `SessionChatOpenTiming {tapToRecordMs, decodeMs, firstFrameMs, abandonedMs, source}` — ints optional, `source`
  `replica|kept`. The view model measures with an injected clock; `os.Logger` category `SessionChatTiming`, `.public`
  numbers; the next `session_chat_request` of any chat carries the last finished open once, then it is cleared.
- Tests: Kit round-trip against the fixture, with and without `lastOpen`; phone `SessionChatTimingTests` (fake clock:
  each field set; closed first → `abandonedMs`; carried once).
- Guards: `make kit-test FILTER='WorkbenchMirrorFixtureTests|WorkbenchActionParams'`, `make mobile-test
  MOBILE_FILTER='SessionChatWiringTests|WorkchatWiringTests|SessionChatTimingTests'`, `make lint-swift`.

## T3 — Tail first + `last_open` on the hub (spec Part 2; Part 1's `last_open`)

Files: `internal/hub/slices/sources/session_chat.go`, `internal/hub/actions/handlers/chat_request.go`.
- `ChatTailEntries = 40`. First run of a new watch (no payload stored for the key): store the tail payload (same
  `SessionChat` shape, `entries_more` counts the cut), nudge, keep the parsed entries on the run, mark it due at once;
  the next pass stores the full payload from those entries without a second read, then drops them. A repeat request
  inside a live watch: no tail.
- The handler reads optional `last_open`; a malformed value is dropped (logged once by class), never refuses the
  request. The T1 line gains the phone's numbers when present.
- Tests: `TestSessionChatColdOpenPublishesTailThenFull`, `TestSessionChatWarmWatchSkipsTheTail`,
  `TestSessionChatTailThenFullParsesOnce`, `TestSessionChatStopBetweenTailAndFullDropsBoth`,
  `TestChatRequestLastOpenLoggedAndMalformedDropped` (decodes T2's Kit fixture via `kitFixture`).
  `TestSessionChatCadence` / `TestSessionChatAChangedFeedNudges` may see the extra store: assert tail-then-full
  explicitly; never loosen the read cadence. FEED-05 guards unchanged.
- Guards: `go test ./internal/hub/...`, `go test -race ./internal/hub/slices/...` once at the end.

## T4 — Kit `kept_chats` (spec Part 3, storage)

Files: `WatchtowerKit/Sources/WatchtowerSync/Replica/ReplicaStore.swift` (+ a new `ReplicaStore+KeptChats.swift`),
Kit tests.
- Table `kept_chats(record_name TEXT PRIMARY KEY, envelope BLOB, epoch INTEGER, seq INTEGER, kept_at REAL)` created in
  the store's schema upgrade. `apply` of a `session_chat` record upserts in the same transaction; a delete of it leaves
  the kept row; the same transaction prunes to 20 rows / 7 days (injected clock). `keptChat(recordName:from:)` opens
  with the store's opener; a row that fails to open is deleted (writer path) and returns nil.
- Tests `KeptChatsTests`: keep on apply; survive the record's delete; prune by count and age; unopenable deleted;
  ciphertext at rest (the row's bytes equal the envelope, no plaintext marker).
- Guards: `make kit-test FILTER='ReplicaStore|KeptChats'`, `make lint-swift`.

## T5 — Phone shows the kept chat (spec Part 3, read)

Files: `WatchtowerMobile/Sources/Features/Workbench/SessionChatViewModel.swift`, `WorkchatView.swift`,
`SessionChatView.swift`.
- `read` returns the replica row, else the kept copy with `asOf = kept_at`; the observation tracks `kept_chats` too.
  A kept chat shows at once with the existing "as of" caption; the request goes out as today; the replica row
  replaces it in place (scroll stays at the bottom). "The record went away under an open screen" no longer blanks a
  screen that has a kept copy. Timing `source` = `kept` when the first frame came from it.
- Tests: `SessionChatWiringTests` "kept copy shows at once, the replica row replaces it", "record deleted under an open
  screen keeps the kept copy".
- Guards: `make mobile-test MOBILE_FILTER='SessionChatWiringTests|WorkchatWiringTests|WorkchatAgentsTests'`,
  `make lint-swift`.

## T6 — Contracts, docs, guide

- `docs/inventory/session-feed.md`: FEED-05 amended (phone-side kept copy), FEED-06 "kept chats stay on the phone"
  with T4/T5 guards; changelog line citing the conversation approval (2026-12-08) and ask #2208.
- `docs/features/session-chat-feed.md` phase 3 (tail first, kept copy, timing line), `docs/features/README.md`
  summary, `docs/features/mobile-companion.md` replica tables, guide `docs/guide/features/iphone-workbench.md`
  (opens at once with the last chat; `go test ./docs/guide`).
