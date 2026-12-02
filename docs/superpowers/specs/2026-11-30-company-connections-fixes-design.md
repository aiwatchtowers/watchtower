# Company connections: a flow admins and colleagues can follow (2026-11-30, #2507)

Parent: [company setup](../../features/company-setup.md) (#1887). Board: group #2507, parts #2184, #2508–#2511.

## Problem

The owner set up a company and then tried to bring a second Mac in. What went wrong:

1. After **Done** on the wizard's Publish page, the company's link, code and IT profile are shown nowhere again (`CompanySetupWizardModel.finish()` resets the page; the company card offers only **Connect the rest** / **Connect all** / **Re-login**).
2. The pasted code had to be pasted twice: once Google connected, a second paste connected Slack. The chain (`runCompanyChain`, Slack first) is meant to run every vendor in one go.
3. A colleague is told to open "Watchtower's app in Slack → About", but nothing tells them how to find that app in the workspace.
4. Whether the About text Publish writes is right (checked by code: see §4).
5. Removing an old Slack account "does nothing": `slack remove` soft-removes the row (`status = 'removed'`, SLACK-01), but the Desktop lists every `slack_accounts` row, so the row stays, looking almost the same.

## 1. Invite colleagues (#2184)

Every stored company card (an MDM-forced one included: the invitation is only the same values the card already holds) gets **Invite colleagues**. It opens the company's **Invite** page in the Connections detail panel — a page, not a sheet, per the style guide's "Panels, not pop-ups" (the wizard already lives there the same way, `AppState.selectedConnection`). The page:

- **Invitation** — a ready-to-send message, with **Copy**:
  ```
  Connect Watchtower to <Company>:
  1. No Watchtower yet? Download it: https://github.com/aiwatchtowers/watchtower/releases/latest
  2. Open Watchtower, then open this link: <connect link>
  3. If the link does not open: in Watchtower, Connections → Connect with a company code, paste:
  <code>
  ```
  When this Mac knows the company's Slack app (a `slack_app_setups` row for the bundle's `team_id`/`client_id` with an `app_id`), one more line: `Watchtower's app in Slack: slack://app?team=<T>&id=<A>&tab=about` (Slack's documented deep link to an app's About tab).
- **Connect link**, **Connect code** — each with **Copy** (the same rows as Publish's, `WizardValueRow`).
- **Configuration profile for IT** — **Save…** (`company profile --slug`, as Publish does).

The download line is `slackapp.ReleasePage`, the constant the About text already uses (build-independent, always set), so it cannot be missing.

Mockup (the page in the Connections detail panel, design-kit components only):

```
┌ Invite colleagues to Acme ───────────────────────────────┐
│ Send this to colleagues in Slack or by mail. Anyone with │
│ it connects Acme's apps; it holds no one's sign-in.      │
│                                                          │
│ Invitation                                               │
│ ┌──────────────────────────────────────────────────────┐ │
│ │ Connect Watchtower to Acme:                          │ │
│ │ 1. No Watchtower yet? Download it: https://github…   │ │
│ │ 2. Open Watchtower, then open this link: http://12…  │ │
│ │ 3. If the link does not open: … paste: eyJ2Ijox…     │ │
│ │ Watchtower's app in Slack: slack://app?team=T…       │ │
│ └──────────────────────────────────────────────────────┘ │
│                                       [Copy invitation]  │  ← kitPrimary
│ Connect link   http://127.0.0.1:18551/comp…     [Copy]   │
│ Connect code   eyJ2IjoxLCJjb21wYW55Ijoi…        [Copy]   │
│ Configuration profile for IT  Acme-Watchtower…  [Save…]  │
└──────────────────────────────────────────────────────────┘
```

The page is registered in `DesignShotCatalog` on fixture data (`acme`, `example.com`) — wide and narrow frames, light and dark — and the shots are committed to `docs/design/mockups/company-connections-fixes/` and looked at (`make desktop-shots`) before the task's review.

Go: `company share --slug S --json` → `{slug, company, link, code, invitation, slack_app_link, slack_app_link_ok, slack_app_link_error}` (`slack_app_link` empty when unknown; `slack_app_link_ok` false with its error when the database could not be read — the Invite page says why the About link is missing). A personal bundle is refused explicitly. `company profile --slug S` (the page's **Save…**) reads the forced overlay too, so the MDM-forced company's profile is made like a stored one's. It reads the stored bundle (`Store.Get`), `companybundle.Encode`s it, builds the link (`company.ConnectLink`) and the text (`company.Invitation`). Read-only: no file, row or lock written. The Publish page's values come from the same `company.Invitation` (the page gains the invitation row), so the two never drift.

A personal bundle has no card, so no **Invite**. `company share --slug` of the forced company encodes the forced wire as delivered.

**Failure modes.** No such slug / damaged file → the page shows the CLI's error line and **Try again**; nothing else changes. A company file replaced between open and copy → the page shows what it read at open (re-opened, it reads again). No writers: the command and the sheet only read.

**Tests.** Go: `TestCompanyShare_StoredCompany` (link/code round-trip through `companybundle.Parse`), `_UnknownSlug`, `_ForcedCompany`, `_SlackAppLinkOnlyWhenKnown`, `TestInvitation_Golden` (fixture `internal/company/testdata/invitation.txt`). Swift: `CompanyInviteModelTests` (load, error, copy values), `CompaniesZone` presentation test that the action shows on stored cards only; `cmd/audit_cli_test.go` lists the verb.

## 2. One chain for a pasted code (#2508)

The chain code has no path that ends after the first vendor (traced: `CompanyConnectFlowModel.paste` → `company confirm` → one `company_connect` with every ticked vendor → `runCompanyChain`, which continues past a failed or cancelled vendor and sends `company_done` once). The owner's run is consistent with **the Slack step failing at once, Google then succeeding, and the second paste offering Slack only**. Candidate causes, in the order the task tries them:

- the workspace already had a Slack row for the same team (the owner's has one `purged` row): `liveSlackAccountForTeam` treats a `purged` row as live, so the chain re-binds into it — any refusal there (`refuseLoginDuringPurge`, `slackTeamMismatchError`) fails the step;
- `companySlackLogin` refused with `ErrFlowRunning` (a Slack connect flow from the Slack pane still open);
- the step failed and the failure line was easy to miss, and the only way back the UI offers is **Paste a company code** (`CompanyConnectionsPresentation.swift` row action `.pasteCode` for a tied Slack row in error).

**Work — every candidate gets an explicit fix and its own test, whether or not the first end-to-end test fails** (the owner's run cannot be replayed, so no single test is allowed to decide the fix):

- **Old rows of the same team — one shared rule for every Slack connect.** The row a connect writes is picked by `slackConnectRow` / `liveSlackAccountForTeam` (`cmd/slack_connect.go`), shared by the Slack pane's **Add account**, Re-login and the company chain, so the rule changes there, for all of them at once: a connect for a team re-binds that team's existing row whatever its status — the newest visible row (`ok`, `revoked`, `error`), else the newest hidden one (`purged`, `removed`, §5) — only for the same Slack user; for another user the hidden row is left alone and a new row is added — and the write brings it back to `ok` (`writeConnectedAccount`; SLACK-01's data stays). A connect aimed at a specific row (`t.AccountID`, Re-login) is refused only by another **visible** row of the team ("account N is on this workspace already; use Reconnect on it"); a hidden one never blocks it and is left as it is. `refuseDuplicateSlackTeam` (`cmd/slack.go`, the CLI `slack add` path) skips hidden rows the same way, so neither refusal ever names a row the list does not show. `refuseLoginDuringPurge` still refuses only while a purge is *running* (its data is half-deleted); the chain checks every row of the team before the sign-in, hidden ones included (the grant's user, and so the row it re-binds, is not known yet); its message names the wait ("Slack data of <workspace> is being deleted; try again in a minute") and the chain step offers **Try again**.
- **A Slack pane flow still waiting.** Unchanged rule, the registry admits one flow (`ErrFlowRunning`): the chain step fails with "A Slack connection is waiting in Connections → Slack: finish or cancel it, then Try again", and the row's **Try again** re-runs Slack alone. No flow is cancelled behind the owner's back.
- **A team mismatch** (the person signs in to another workspace in the browser): the step fails with "You signed in to <other>; Acme's Slack is <team>" and **Try again**.

The end-to-end test through `slack connect serve` with the real Slack step against a fake Slack (the serve tests today fake every non-Slack vendor and never start with an existing row) runs each case: paste a Slack+Google bundle → Slack and Google both `connected`, one `company_done`, one paste. Acceptance for #2508: those tests pass. Also:

- a failed vendor's line in the chain sheet keeps Slack's message and a **Try again** that re-runs only that vendor (`company_connect` with that vendor — no second paste);
- a tied row of a company whose bundle still has the vendor shows **Re-login** (a one-vendor chain), not **Paste a company code**, for a changed app (`company_changed_app`), and for a refused client (`invalid_client`) only when the stored bundle's client for that vendor differs from the client the row was refused with (ask #1987). The same refused client in the bundle would only be refused again, so that row keeps the pre-#2508 "Re-login needed — your company changed its app; open the new link" with **Paste a company code**, and its company card counts the vendor as not connected (no Re-login, the "Not connected" line names it). Slack and Google rows record their client (`client_id`); Atlassian, Linear and Microsoft rows record none, and a client Watchtower cannot compare is not a new one, so theirs get the new-link guidance. Row and card use one rule (`CompanyConnectionsPresentation.reloginThroughBundle`). **Paste a company code** also stays for a vendor the bundle no longer has.

**Failure modes.** Try again while the chain still runs → refused `busy` as today (the button is disabled while `running`). The listener dies mid-retry → `childEnded` fails the row as today. Writers of the Slack row: the chain's `writeConnectedAccount` and a parallel Slack pane connect; the slackconnect registry admits one flow (`ErrFlowRunning`), so the second is refused, never two writes.

**Tests.** Go: `TestSlackConnectRow_RebindsHiddenRow` (pane Add account on a team with a `removed` and a `purged` row → the newest is re-bound, no new row; the pane path had no such test), `TestSlackConnectRow_HiddenRowNeverBlocksRelogin`, `TestRefuseDuplicateSlackTeam_SkipsHiddenRows`, `TestCompanyChainServe_ExistingRowSameTeam` (table: removed, purged, revoked, error → one paste connects Slack and Google, the row id is kept), `_PurgeRunningRefusesThenRetry`, `_PaneFlowWaitingFailsWithTryAgain`, `_TeamMismatchMessage`, `TestCompanyChainServe_RetryOneVendor`. Swift: `CompanyConnectFlowModelTests.testPasteRunsSlackThenGoogleToDone`, `.testRetryFailedVendorOnly`; `CompanyConnectionsPresentationTests` — tied Slack row in error with the vendor still in the bundle → `.relogin`; `.testInvalidClientReloginOnlyForANewClient` (same client → `.pasteCode` and the card's missing line; new client → `.relogin` on row and card).

## 3. Telling a colleague where things are (#2510)

- **Connect with a company code** field: a caption under it — "Your company's admin sends an invitation with this code. It is also on the About page of Watchtower's app in your company's Slack: in Slack, open **Apps** in the sidebar (or search for Watchtower) → the app → **About**."
- The empty Companies zone (no company stored) gets one line: "Joining your company's Watchtower? Ask your admin for the invitation, or paste the code from Slack."
- The invitation (§1) carries the direct About link, so a colleague who got it never has to search.

Copy only; strings in `CompanyConnectionsPresentation`. User guide `docs/guide/start/company-setup.md` gains "Invite colleagues" and "Where to find the code". Tests: presentation strings asserted in `CompanyConnectionsPresentationTests`; `go test ./docs/guide`.

## 4. The About text (#2511) — checked by code, no change

`company publish` writes (`company.AboutText`, `internal/company/about.go`): "Watchtower for <Company> — connect: <link>", then "Connect code: <code> — paste it in Watchtower → Connections → Connect with a company code if the link does not open.", then the download line, then the fixed scope and AI paragraphs. Over Slack's 4,000-character `long_description` cap the download line goes first, then the code; the link line is never cut. With a typical bundle (wire ≈ 1,000 characters: link + code + ~900 characters of paragraphs ≈ 3,000) everything fits; only a bundle near the 3,000-character wire cap loses the code line. The ids in the text come from the same packed bundle as the link (`packCompanyBundle` → `Encode`), so they cannot disagree with what the colleague connects.

Open: whether Slack makes `http://127.0.0.1:…` clickable on About (spike S1.2) cannot be read from code, and the owner asked for a code-only judgement (ask #1978). The order stays link first (`aboutLeadsWithCode` false): a clickable link is one click; an unclickable one still shows the code line right under it with where to paste it, and the invitation (§1) carries both. Flipping the order would bury the one-click path to fix a case the code line already covers. S1.2 stays open in the parent note as a live check for whoever next has the Slack app at hand; it no longer blocks anything. No code change; #2511 closes with this section.

## 5. Removed Slack accounts leave the list (#2509)

Decision (ask #1977): hide them, as Linear does (`LinearAccount` filters `status == "removed"`).

- `SlackAccountQueries.fetchAll` stays raw (other readers — sync status, namespaced mentions — need every row); the Slack list the Connections detail and the company groups use drops every gone row, `removed` **and** `purged` (`SlackAccount.isGone`, `SlackAccountsViewModel` load). A purged row is a removed or dead account whose data is already deleted — the owner's leftover row is exactly that, and keeping it listed is the complaint. Its Re-login is not lost: connecting the same workspace again (Add account, or a company chain) re-binds that row and it shows again — the shared re-bind rule of §2, which covers the pane path too, and whose refusals never name a hidden row. `SlackAccount.isGone`'s doc comment ("stays listed for its Re-login", ask #491) is updated to say the row leaves the list.
- Data: unchanged — SLACK-01 (remove keeps the data) holds; only the list hides the row.
- PURGE-01's notice: a hidden row's red line (scheduled, failed, **Data deleted**) goes with the row; its notice is the Home banner and the notification only (ask #1987, noted in `docs/inventory/account-purge.md`).

**Failure modes.** `slack remove` fails → the row stays and the footer shows the error (unchanged). The daemon or another process writes the row between the remove and the re-read → the list shows whatever status the next read finds (the read is the only writer the list follows). Writers of `status`: `slack remove`, a connect/re-bind, the purge; the last commit wins, and the list follows the database.

**Tests.** Swift: `SlackAccountsViewModelTests.testGoneRowsHidden` (removed and purged), `.testRevokedRowStaysListed`; company groups do not receive a removed Slack row. Go: none (no Go change).

## Guard tests

- Existing `cmd` Slack connect tests that expect a **new** row after a remove (grep `TestSlackLinkConnect_*`, `TestSlackConnect*Removed*` in the task): with the re-bind rule they get the old row's id back; each such assertion is updated to the new rule in the same task, named in its brief. `TestSlackLinkConnect_RebindKeepsHistory` keeps passing.
- SLACK-01 (`docs/inventory/slack-accounts.md`, `TestSlackRemove_*`): untouched — the remove stays soft; §5 is display-only. Will not fail.
- SLACKFULL-01 (nothing connects without the owner's press): §2's **Try again** and **Re-login** are presses; the chain still starts only from `company_connect`. Will not fail.
- POLICY-01 (`CompanyBundle` forced): §1 only reads the forced bundle and writes nothing, so the forced company still never gets a stored file. Will not fail.
- `internal/company/about_test.go` (`TestAboutText_*`): §4 changes nothing. Will not fail.
- `CompanyConnectionsPresentationTests.testUnconnectedVendorsShowConnect` passes a removed **Linear** row into the card; the card counts it not connected. §5 hides removed Slack rows before the presentation, so this test is unchanged. The test asserting `.pasteCode` for a tied row whose bundle dropped the vendor (`rowStatus` with `noGoogle`) keeps passing; a new case covers the vendor-still-present branch.
- `cmd/audit_cli_test.go`: gains `company share`.

## Decisions

- All five parts at once, in parallel — ask #1977.
- Removed Slack accounts are hidden, as Linear's — ask #1977.
- The About text is judged by code, no live Slack check — ask #1978.
- **Invite colleagues** copies an invitation the admin sends themselves; Watchtower does not post it to a Slack channel. The proposal named a send button; the spec drops it under the owner's standing rule "no extra complexity in designs or user flows" (2026-10-15): a post needs a channel picker and an approval card (`send_slack_message` is an External tool) for the result one paste gives — owner's standing rule; the owner can overrule it in this review.
- Hidden Slack rows are `removed` and `purged` alike — ask #1977 (the owner's own leftover row is `purged`; hiding only `removed` would leave the complaint standing).
- The About order stays link first, S1.2 no longer blocks — ask #1978 (judge by code).
- **Invite** shows for every stored company, MDM-forced included — no new rule: the page shows values the card already holds.
- Every §2 candidate is fixed explicitly, not only the one a test reproduces — review round 1 of ask #1979.
- A waiting Slack pane flow is not cancelled by the chain; the chain step fails with a clear line and **Try again** — review round 2 of ask #1980 (no new rule: the registry's one-flow rule stays).
- The re-bind rule lives in the shared `slackConnectRow`, so the pane's Add account re-binds a hidden row too — review round 2 of ask #1980 (follows ask #1977: a hidden row must come back when its workspace is connected again).
- A tied `invalid_client` row (and its company card) offers **Re-login** only when the stored bundle's client for that vendor differs from the client the row was refused with; with the same client it keeps "…; open the new link" and **Paste a company code**; a row or bundle with no client to compare (Atlassian, Linear and Microsoft rows) is not a new client and gets the same guidance — ask #1987 (verify-round ruling).
- Hidden Slack rows (removed, purged) and removed Linear rows stay hidden; their PURGE-01 notice is the Home banner and the notification only, and adding the workspace again re-binds the row and cancels the purge (`docs/inventory/account-purge.md`, note of 2026-12-01) — asks #1977, #1987.
