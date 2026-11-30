# Company connections fixes — implementation plan

**Spec:** [`docs/superpowers/specs/2026-11-30-company-connections-fixes-design.md`](../specs/2026-11-30-company-connections-fixes-design.md) (approved, ask #1981)

**Board:** group #2507. **Umbrella branch:** `feature/company-connections-fixes` (off main). Each task runs in its own worktree/branch off the umbrella, passes its review, then the gate in its worktree, then `git merge` into the umbrella locally (no per-task PR). One PR umbrella → main at the end.

**Every brief carries:** `docs/review/review-rules.md` (Go rules; for Swift tasks also its "Swift / Desktop conventions"), `docs/design/desktop-style-guide.md` for Swift UI tasks, the spec section of the task, and these checks: Go — `go test ./cmd -run '<task tests>'` / `go test ./internal/<pkg>`, `make lint-diff`; Swift — `make test-swift FILTER=<classes>`, `make lint-swift` (lint-diff never checks Swift). No `run_in_background` builds, no sleep/poll loops; tests that spawn processes reap them.

## Dependencies and lanes

| Task | Part | Depends on | Lane |
|---|---|---|---|
| 1 | #2184 Go: `company share`, `company.Invitation` | none | A |
| 2 | #2184 Swift: Invite page, shots | Task 1 (JSON contract below; may start against it in parallel, merges after 1) | B |
| 3 | #2508 Go: shared re-bind rule, refusals, chain step errors | none | C |
| 4 | #2508 Swift: Try again one vendor, Re-login for tied rows | Task 3 for the end-to-end; the Swift side runs against the existing `company_connect` | D |
| 5 | #2509 Swift: hide gone Slack rows | none | E |
| 6 | #2510 Swift + guide: hints for colleagues | Tasks 2 and 4 merged (same presentation file; the guide names Invite) | after B, D |
| 7 | #2511 docs: About note, feature note, README summary | Tasks 1–6 merged | controller |

Lanes A, C, E start at once; B and D start at once against the contracts; 6 after B and D merge; 7 last.

---

## Task 1 — `company share` and the invitation text (Go)

**Files:** `internal/company/invite.go` (new), `internal/company/invite_test.go`, `internal/company/testdata/invitation.txt`, `cmd/company_share.go` (new), `cmd/company_share_test.go`, `cmd/company.go` (register), `cmd/audit_cli_test.go`, `cmd/company_publish.go` (result gains `invitation`).

1. `company.Invitation(company, link, code, slackAppLink string) string` — the spec §1 text, `slackapp.ReleasePage` as the download line, the Slack line only when `slackAppLink != ""`. Golden test against `testdata/invitation.txt` (with and without the Slack line, `-update` flag).
2. `company.SlackAppLink(teamID, appID string) string` → `slack://app?team=<T>&id=<A>&tab=about`; "" when either is empty.
3. `company share --slug S [--json]`: `Store.Get(slug, companyForcedBundle())` (forced included); `companybundle.Encode`; link `company.ConnectLink`; app id from `slack_app_setups` for the bundle's Slack `team_id`/`client_id` (read only; none → ""). The database is opened with `db.OpenExisting(cfg.DBPath(), busy)` (query-only, never creates the file or its directory, runs no migration) — not `openJiraCmdDB`/`db.Open` as the other `company` verbs do, since those create and migrate. A failed open or read (missing, locked, damaged, older schema without the table) is not an error: `slack_app_link` is "" and one line goes to stderr; the rest of the answer stands. JSON `{slug, company, link, code, invitation, slack_app_link}`. Unknown slug → exit 1, "no company S is stored (see 'watchtower company list')"; damaged file → its `LoadError`. Writes nothing.
4. `company publish`'s result gains `invitation` (same `company.Invitation`, so Publish and Invite never drift).
5. Tests: `TestCompanyShare_StoredCompany` (`code` parses back through `companybundle.Parse`, `link` = `ConnectLink(code)`), `_UnknownSlug`, `_ForcedCompany`, `_SlackAppLinkOnlyWhenKnown`, `_DBUnreadableStillShares` (closed/missing DB → link and code returned, `slack_app_link` ""), `_WritesNothing` (store dir unchanged; with no database file none is created; with one, its bytes and mtime unchanged and no `*.migrate.lock` appears), `TestInvitation_Golden`, publish result carries `invitation`; `cmd/audit_cli_test.go` lists `company share`.

Checks: `go test ./internal/company ./cmd -run 'CompanyShare|Invitation|CompanyPublish|AuditCLI'`, `make lint-diff`.

## Task 2 — Invite page (Swift)

**Contract:** Task 1's JSON. **Files:** `WatchtowerCore/Services/Company/CompanyInviteModel.swift` (new), `CompanyCLI.swift` (decode `share`), `CompanyConnectionsPresentation.swift` (card action `.invite`, title "Invite colleagues"), `Views/Company/CompanyInvitePage.swift` (new), the Connections detail destination (`AppState.selectedConnection` gains `.companyInvite(slug)`, as `.companySetup`), `CompaniesZone.swift` (button), `CompanySetupPublishStep.swift` (invitation row from Publish's `invitation`), `Tests/DesignShots/DesignShotCatalog` registration, `Tests/Core/CompanyInviteModelTests.swift`.

1. Model: `load(slug)` runs `company share --slug --json`; states `loading`, `ready(values)`, `failed(line)`; `retry()`.
2. Page per the spec's mockup: header "Invite colleagues to <Company>", caption, invitation in a read-only text block with **Copy invitation** (`.kitPrimary`), link and code rows (`WizardValueRow`, **Copy**), profile row (**Save…**, the Publish page's existing save path). Design-kit components only.
3. Every stored company card shows **Invite colleagues** (MDM-forced included).
4. Shots: wide + narrow, light + dark, fixture `acme`/`example.com`; committed to `docs/design/mockups/company-connections-fixes/`; look at them (`make desktop-shots DESKTOP_SHOTS=<dir>`) before review.
5. Tests: `CompanyInviteModelTests` (ready, failed + retry, values passed through), `CompanyConnectionsPresentationTests` — every card has `.invite`.

Checks: `make test-swift FILTER='CompanyInviteModelTests|CompanyConnectionsPresentationTests|DesignShot'`, `make lint-swift`.

## Task 3 — Shared re-bind rule and chain step errors (Go)

**Files:** `cmd/slack_connect.go` (`slackConnectRow`, `liveSlackAccountForTeam`), `cmd/slack.go` (`refuseDuplicateSlackTeam`), `cmd/company_connect.go` (`companySlackLogin` messages), `cmd/accounts.go` (purge-running message), `cmd/slack_connect_test.go`, `cmd/company_connect_test.go`.

1. Hidden = `status IN ('removed','purged')`. `liveSlackAccountForTeam` → `teamRowForConnect`: the newest visible row of the team, else the newest hidden one, else 0. `slackConnectRow`: an explicit `t.AccountID` is refused only by another **visible** row; no target → that row (re-bind). `refuseDuplicateSlackTeam` skips hidden rows.
2. `writeConnectedAccount` on a re-bound hidden row sets `status='ok'`, `enabled=1` (check what it does today; SLACK-01's data stays).
3. Messages: purge running → "Slack data of <workspace> is being deleted; try again in a minute"; `ErrFlowRunning` in the chain → "A Slack connection is waiting in Connections → Slack: finish or cancel it, then Try again"; team mismatch → "You signed in to <other>; <Company>'s Slack is <team>".
4. A chain started with one vendor (`company_connect` `vendors:["slack"]`) runs that vendor only — confirm and cover (`TestCompanyChainServe_RetryOneVendor`).
5. Every re-bind test (unit and end-to-end) asserts the row afterwards: same id, `status = 'ok'`, `enabled = 1`, `company_slug` set by the chain, and that the Desktop's list filter would show it.
6. End-to-end serve test with the real Slack step against a fake Slack (OAuth access + `auth.test` stubs; the existing serve tests fake only non-Slack vendors): `TestCompanyChainServe_ExistingRowSameTeam` table — removed, purged, revoked, error → one paste connects Slack and Google, row id kept, one `company_done`; `_PurgeRunningRefusesThenRetry`, `_PaneFlowWaitingFailsWithTryAgain`, `_TeamMismatchMessage`.
7. Unit: `TestSlackConnectRow_RebindsHiddenRow`, `_HiddenRowNeverBlocksRelogin`, `TestRefuseDuplicateSlackTeam_SkipsHiddenRows`.
8. Update existing `cmd` tests that expect a new row after a remove (grep `slackConnectRow`, `refuseDuplicateSlackTeam`, `TestSlackLinkConnect_`, `Removed` in `cmd/*_test.go`); list each changed assertion in the hand-back. `TestSlackLinkConnect_RebindKeepsHistory`, `TestSlackRemove_*` (SLACK-01) and SLACKFULL-01's tests must pass unchanged.

Checks: `go test ./cmd -run 'Slack|CompanyChain|CompanyConnect'`, `go test -race ./cmd -run 'CompanyChainServe'`, `make lint-diff`.

## Task 4 — Try again one vendor, Re-login for tied rows (Swift)

**Files:** `CompanyConnectFlowModel.swift`, `Views/Company/CompanyConnectSheet.swift`, `CompanyConnectionsPresentation.swift` (`rowStatus`), `AppState+Companies.swift`, tests in `Tests/Core/CompanyConnectFlowModelTests.swift`, `CompanyConnectionsPresentationTests.swift`.

1. A failed vendor row in the chain sheet keeps its message and shows **Try again**, disabled while the chain runs; it sends `company_connect` with that vendor only (`startChain([vendor])`) and the row goes back to running.
2. `rowStatus`: `codeChangedApp` **or** `codeInvalidClient` on a tied row whose company's bundle still has the vendor → `.relogin` (one-vendor chain) — both codes are spec §2's "a tied row of a company whose bundle still has the vendor" (`invalid_client` on a tied row means the vendor refused the client the bundle still names, so a fresh sign-in through it is the way; today it already reads "your company changed its app"); `.pasteCode` only when the bundle dropped the vendor or the row is untied (`codeUnknownClient`).
3. Tests: `testPasteRunsSlackThenGoogleToDone` (scripted events: slack connected, google connected, done → one paste), `testRetryFailedVendorOnly`, `testRetryDisabledWhileRunning`; presentation — invalid_client tied + vendor in bundle → `.relogin`; the existing `.pasteCode` case (`noGoogle`) unchanged.
4. Shots: the chain sheet with a failed vendor and its **Try again** (wide + narrow, light + dark, fixture data) registered in `DesignShotCatalog`, committed to `docs/design/mockups/company-connections-fixes/`, looked at before review.

Checks: `make test-swift FILTER='CompanyConnectFlowModelTests|CompanyConnectionsPresentationTests|CompanyConnectAppStateTests'`, `make lint-swift`.

## Task 5 — Hide gone Slack rows (Swift)

**Files:** `ViewModels/SlackAccountsViewModel.swift` (the list it publishes), `WatchtowerCore/Models/SlackAccount.swift` (`isGone` doc), `Tests/SlackAccountsViewModelTests.swift`.

1. The view model's account list (Connections → Slack detail and the company groups, `AppState+Companies.swift`) drops `isGone` rows; `SlackAccountQueries.fetchAll` stays raw for other readers — grep its callers and leave them.
2. After **Remove** succeeds, the refresh no longer shows the row.
3. `isGone`'s doc: a removed or purged account leaves the Connections list; connecting its workspace again re-binds it.
4. Tests: `testGoneRowsHidden` (removed, purged), `testRevokedRowStaysListed`, company groups receive no gone Slack row.

Checks: `make test-swift FILTER='SlackAccountsViewModelTests|CompanyConnectionsPresentationTests'`, `make lint-swift`.

## Task 6 — Hints for colleagues (Swift + guide)

**Files:** `CompanyConnectionsPresentation.swift` (strings), `Views/Connections/CompaniesZone.swift`, `docs/guide/start/company-setup.md`.

1. Caption under **Connect with a company code**: the spec §3 text.
2. Empty Companies zone line: "Joining your company's Watchtower? Ask your admin for the invitation, or paste the code from Slack."
3. Guide: "Invite colleagues" (the Invite page, the invitation) and "Where to find the code" sections, per `docs/guide/WRITING.md`; learn markers as the page's others.
4. Tests: strings asserted in `CompanyConnectionsPresentationTests`; `go test ./docs/guide`.
5. Shots: the Companies zone empty (with the new line) and with the code field open (with the caption), wide + narrow, light + dark, registered in `DesignShotCatalog`, committed to `docs/design/mockups/company-connections-fixes/` (the folder Task 2 creates; Task 6 runs after it), looked at before review.

Checks: `make test-swift FILTER=CompanyConnectionsPresentationTests`, `make lint-swift`, `go test ./docs/guide`.

## Task 7 — Docs close-out (controller)

1. `docs/features/company-setup.md`: `company share` in the CLI table; Invite page in Desktop; S1.2 no longer blocking (spec §4); the shared re-bind rule; hidden Slack rows. `docs/features/README.md` summary line updated. `docs/inventory/slack-accounts.md`: a dated note that hidden rows leave the list and re-bind (SLACK-01 unchanged).
2. #2511 closes with spec §4 (no code change).

## Gate and merge

Per task: review (Claude reviewer + codex-review on the same diff), then in the task worktree the gate (`make test`, `make test-swift`, `make lint-all`, `scripts/leak-check.sh`, other `.github/workflows` jobs locally), then `git merge` into the umbrella. Once all merged: the gate on the umbrella, debate-review of the whole branch, PR into main.
