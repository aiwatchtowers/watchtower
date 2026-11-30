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

A stored, non-forced company card gets **Invite colleagues**. It opens a sheet with:

- **Invitation** — a ready-to-send message, with **Copy**:
  ```
  Connect Watchtower to <Company>:
  1. No Watchtower yet? Download it: <release page>
  2. Open Watchtower, then open this link: <connect link>
  3. If the link does not open: in Watchtower, Connections → Connect with a company code, paste:
  <code>
  ```
  When this Mac knows the company's Slack app (a `slack_app_setups` row for the bundle's `team_id`/`client_id` with an `app_id`), one more line: `Watchtower's app in Slack: slack://app?team=<T>&id=<A>&tab=about` (Slack's documented deep link to an app's About tab).
- **Connect link**, **Connect code** — each with **Copy** (the same rows as Publish's, `WizardValueRow`).
- **Configuration profile for IT** — **Save…** (`company profile --slug`, as Publish does).

Go: `company share --slug S --json` → `{slug, company, link, code, invitation, slack_app_link}` (`slack_app_link` empty when unknown). It reads the stored bundle (`Store.Get`), `companybundle.Encode`s it, builds the link (`company.ConnectLink`) and the text (`company.Invitation`). Read-only: no file, row or lock written. The Publish page's values come from the same `company.Invitation` (the page gains the invitation row), so the two never drift.

Not shown for a forced (MDM) company — colleagues there get it from IT — and not for a personal bundle (no card).

**Failure modes.** No such slug / damaged file → the sheet shows the CLI's error line and **Try again**; nothing else changes. A company file replaced between open and copy → the sheet shows what it read at open (re-opened, it reads again). No writers: the command and the sheet only read.

**Tests.** Go: `TestCompanyShare_StoredCompany` (link/code round-trip through `companybundle.Parse`), `_UnknownSlug`, `_ForcedRefused`, `_SlackAppLinkOnlyWhenKnown`, `TestInvitation_Golden` (fixture `internal/company/testdata/invitation.txt`). Swift: `CompanyInviteModelTests` (load, error, copy values), `CompaniesZone` presentation test that the action shows on stored cards only; `cmd/audit_cli_test.go` lists the verb.

## 2. One chain for a pasted code (#2508)

The chain code has no path that ends after the first vendor (traced: `CompanyConnectFlowModel.paste` → `company confirm` → one `company_connect` with every ticked vendor → `runCompanyChain`, which continues past a failed or cancelled vendor and sends `company_done` once). The owner's run is consistent with **the Slack step failing at once, Google then succeeding, and the second paste offering Slack only**. Candidate causes, in the order the task tries them:

- the workspace already had a Slack row for the same team (the owner's has one `purged` row): `liveSlackAccountForTeam` treats a `purged` row as live, so the chain re-binds into it — any refusal there (`refuseLoginDuringPurge`, `slackTeamMismatchError`) fails the step;
- `companySlackLogin` refused with `ErrFlowRunning` (a Slack connect flow from the Slack pane still open);
- the step failed and the failure line was easy to miss, and the only way back the UI offers is **Paste a company code** (`CompanyConnectionsPresentation.swift` row action `.pasteCode` for a tied Slack row in error).

**Work.** First a failing test that reproduces it end to end through `slack connect serve` with the real Slack step against a fake Slack (the serve tests today fake every non-Slack vendor and never start with an existing row): paste a Slack+Google bundle on a workspace holding a `purged` and a `removed` row of the same team → expect Slack and Google both `connected`, one `company_done`. Then fix what it shows. Independently of the cause:

- a failed vendor's line in the chain sheet keeps Slack's message and a **Try again** that re-runs only that vendor (`company_connect` with that vendor — no second paste);
- a tied row of a company whose bundle still has the vendor shows **Re-login** (a one-vendor chain), not **Paste a company code**; **Paste a company code** stays only for a vendor the bundle no longer has.

**Failure modes.** Try again while the chain still runs → refused `busy` as today (the button is disabled while `running`). The listener dies mid-retry → `childEnded` fails the row as today. Writers of the Slack row: the chain's `writeConnectedAccount` and a parallel Slack pane connect; the slackconnect registry admits one flow (`ErrFlowRunning`), so the second is refused, never two writes.

**Tests.** Go: `TestCompanyChainServe_ExistingPurgedRowSameTeam`, `TestCompanyChainServe_RetryOneVendor`. Swift: `CompanyConnectFlowModelTests.testPasteRunsSlackThenGoogleToDone`, `.testRetryFailedVendorOnly`; `CompanyConnectionsPresentationTests` — tied Slack row in error with the vendor still in the bundle → `.relogin`.

## 3. Telling a colleague where things are (#2510)

- **Connect with a company code** field: a caption under it — "Your company's admin sends an invitation with this code. It is also on the About page of Watchtower's app in your company's Slack: in Slack, open **Apps** in the sidebar (or search for Watchtower) → the app → **About**."
- The empty Companies zone (no company stored) gets one line: "Joining your company's Watchtower? Ask your admin for the invitation, or paste the code from Slack."
- The invitation (§1) carries the direct About link, so a colleague who got it never has to search.

Copy only; strings in `CompanyConnectionsPresentation`. User guide `docs/guide/start/company-setup.md` gains "Invite colleagues" and "Where to find the code". Tests: presentation strings asserted in `CompanyConnectionsPresentationTests`; `go test ./docs/guide`.

## 4. The About text (#2511) — checked by code, no change

`company publish` writes (`company.AboutText`, `internal/company/about.go`): "Watchtower for <Company> — connect: <link>", then "Connect code: <code> — paste it in Watchtower → Connections → Connect with a company code if the link does not open.", then the download line, then the fixed scope and AI paragraphs. Over Slack's 4,000-character `long_description` cap the download line goes first, then the code; the link line is never cut. With a typical bundle (wire ≈ 1,000 characters: link + code + ~900 characters of paragraphs ≈ 3,000) everything fits; only a bundle near the 3,000-character wire cap loses the code line. The ids in the text come from the same packed bundle as the link (`packCompanyBundle` → `Encode`), so they cannot disagree with what the colleague connects.

Open: whether Slack makes `http://127.0.0.1:…` clickable on About (spike S1.2) cannot be read from code. With the code line beside it and the invitation (§1) carrying both, an unclickable link no longer blocks anyone, so S1.2 stops being a blocker; `aboutLeadsWithCode` stays false. No code change; #2511 closes with this section.

## 5. Removed Slack accounts leave the list (#2509)

Decision (ask #1977): hide them, as Linear does (`LinearAccount` filters `status == "removed"`).

- `SlackAccountQueries.fetchAll` stays raw (other readers — sync status, namespaced mentions — need every row); the Slack list the Connections detail and the company groups use filters `status != "removed"` (`SlackAccountsViewModel` load). A `purged` row stays listed for its Re-login, as `SlackAccount.isGone`'s doc says (ask #491); its **Remove** soft-removes it and it then disappears.
- Data: unchanged — SLACK-01 (remove keeps the data) holds; only the list hides the row. Re-adding the same workspace re-binds the removed row as today (`writeConnectedAccount`), and it shows again.

**Failure modes.** `slack remove` fails → the row stays and the footer shows the error (unchanged). The daemon or another process writes the row between the remove and the re-read → the list shows whatever status the next read finds (the read is the only writer the list follows). Writers of `status`: `slack remove`, a connect/re-bind, the purge; the last commit wins, and the list follows the database.

**Tests.** Swift: `SlackAccountsViewModelTests.testRemovedRowsHidden`, `.testPurgedRowStaysListed`; company groups do not receive a removed Slack row. Go: none (no Go change).

## Guard tests

- SLACK-01 (`docs/inventory/slack-accounts.md`, `TestSlackRemove_*`): untouched — the remove stays soft; §5 is display-only. Will not fail.
- SLACKFULL-01 (nothing connects without the owner's press): §2's **Try again** and **Re-login** are presses; the chain still starts only from `company_connect`. Will not fail.
- POLICY-01 (`CompanyBundle` forced): §1 hides **Invite** for a forced company and `company share` refuses it. Will not fail.
- `internal/company/about_test.go` (`TestAboutText_*`): §4 changes nothing. Will not fail.
- `CompanyConnectionsPresentationTests.testUnconnectedVendorsShowConnect` passes a removed **Linear** row into the card; the card counts it not connected. §5 hides removed Slack rows before the presentation, so this test is unchanged. The test asserting `.pasteCode` for a tied row whose bundle dropped the vendor (`rowStatus` with `noGoogle`) keeps passing; a new case covers the vendor-still-present branch.
- `cmd/audit_cli_test.go`: gains `company share`.

## Decisions

- All five parts at once, in parallel — ask #1977.
- Removed Slack accounts are hidden, as Linear's — ask #1977.
- The About text is judged by code, no live Slack check — ask #1978.
- **Invite colleagues** copies an invitation the admin sends themselves; Watchtower does not post it to a Slack channel (posting needs a channel picker and an approval card for the same result) — conversation (proposal), to confirm in this review.
- `purged` Slack rows stay listed (their Re-login), only `removed` ones hide — conversation, following ask #491.
