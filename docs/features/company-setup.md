# Company setup

A company sets Watchtower up once (**Set up for my company**), and one link connects every colleague's Slack, Google, Atlassian, Linear and Microsoft 365. The result of the setup is a **company bundle**: the ids of the company's own apps. It reaches a colleague as a localhost link on the Slack app's About page, as a pasted code, or as the MDM key `CompanyBundle`. There is no backend: every sign-in runs between the Mac and the vendor.

The public build needs this because it ships no Google or Atlassian app of ours for company data.

Specs: [behaviour and data](../superpowers/specs/2026-11-17-company-setup-design.md), [screens](../superpowers/specs/2026-11-18-company-setup-screens-design.md), [invite and connection fixes](../superpowers/specs/2026-11-30-company-connections-fixes-design.md). For the owner: [docs/guide/start/company-setup.md](../guide/start/company-setup.md). Its contracts live in the inventory files that `docs/inventory/README.md` names in its "Company setup" row.

## The bundle

Go `internal/companybundle`, Swift `CompanyBundle`. Both parsers run one fixture, `internal/companybundle/testdata/bundle_cases.json`.

- One JSON object. `v` (1) and `company` are required. Optional: `slack {team_id, client_id}`, `google {client_id, client_secret, domain}`, `atlassian {client_id, client_secret, site, confluence}`, `linear {client_id}`, `microsoft {client_id, tenant_id}`.
- The wire form is base64url without padding, at most 3,000 characters (`MaxEncodedLen`).
- `Parse` and `ParseJSON` fail closed: an unknown field, a wrong type, a bad id, a site that is not https or an unknown `v` is refused. `ParseError.Reason` is `damaged`, `too_long`, `newer_version`, `personal` or `site_not_https`.
- `personal` marks a person's own Google project. Only a stored file may carry it (`OriginLocal`): a link, code or MDM bundle with it is refused.
- The Google and Atlassian client secrets travel in clear on purpose: both apps redirect only to `127.0.0.1`.
- **Accepted without effect:** `link_deny_hosts` in a bundle, `deny_hosts` in a draft and the config key `knowledge.link_fetch_deny_hosts`. Watchtower opens no link from synced content (KB-04, [media-knowledge.md](media-knowledge.md)). The fields are still parsed so that published bundles and saved drafts load. `company publish` does not write them.

## Stored companies

`internal/company`, files under `<workspace>/company/` (0700, files 0600, a lock per file, the last confirmed write wins).

- `<slug>.json` is one company. The slug is the lower-cased name in `[a-z0-9-]`, with a number on a clash (`freeSlug`).
- `LoadAll(forcedWire)` puts the MDM bundle on top. It wins over a stored file of the same company and never writes one. A damaged file is reported as a `LoadError` beside the readable ones.
- A rename at Publish (`SaveRenamed`) changes the display name only: slug, file name and the accounts' `company_slug` stay. It is refused for a name another company holds (`ErrNameTaken`) and for the MDM company (`ErrCompanyForced`).
- `ApplyForcedChanges` runs at daemon start, before any sync. It compares the MDM bundle with the last one it saw (`company/.forced-<slug>.seen`) and marks the accounts of the changed vendors `error` with `company_changed_app`.

**The wizard's draft** is `draft.json` in the same folder.

- A draft that does not decode is set aside as `draft.json.bad-<ts>`; the newest stays, older ones go after 30 days (`CleanStaleBadDrafts`).
- `SaveDraft` refuses a Slack configuration token: it must not reach the disk.
- A step whose checked values changed is no longer checked (`CheckHash`, `RecordDraftCheck`).
- `Discover` lists company clients the Mac already knows (stored bundles, the draft, accounts), never our own shared ids.

**What the package writes for people:** `about.go` the Slack About text (link first, the code right under it, because we do not know whether Slack makes a localhost link clickable), `Mobileconfig` the MDM profile, and `Invitation` the message for colleagues. Publish and `company share` use the same `Invitation`, pinned by `internal/company/testdata/invitation.txt`.

**Own Google project:** `SavePersonal` stores a `personal` bundle named after the signed-in address. An account counts as own project (`IsOwnProject`) when it is tied to a personal bundle, or untied with a stored `google_credentials`.

## Accounts and their client

- `company_slug` on `slack_accounts`, `google_accounts`, `jira_accounts`, `linear_accounts` and `email_accounts` ties an account to a company; `''` means untied. Go writes it, when an account is added from a bundle or replaced. Swift only reads it to group rows.
- Each account keeps its own copy of the client it signed in through: Jira, Linear and Outlook in `internal/oauthclient` (`<source>_client` in `account_secrets`), Google in `google_credentials`. Only a newer bundle that the owner confirmed rewrites it. A purge deletes it with the token (PURGE-02).
- **Which client is used** (`cmd/oauth_resolve.go`): the company's bundle, then the account's own copy, then the environment (development), then the baked default. A tied account whose copy names another client than its bundle gets `errClientChanged`. That and `errNoOAuthClient` ask for Re-login and never count as revoked.
- **A refusal of the client is not a lost access.** `invalid_client`, `unauthorized_client` and Google's `deleted_client` become `oauthclient.ErrClientRejected` with status `error`, never `revoked`, so no 72-hour purge starts (PURGE-01). The code is `invalid_client` for a tied account and `unknown_client` for an untied one.
- `db.BackfillSlackClientIDs` fills `client_id` only on rows without a company, so a company row keeps its bundle's client.

### Re-login or a new code

`CompanyConnectionsPresentation.reloginThroughBundle` decides it for the row and the company card.

- **Re-login** (a chain of one vendor) is offered after `company_changed_app`, and after `invalid_client` only when the stored bundle now carries another client than the one refused.
- Only Slack and Google rows record their client, so only they can be compared. Atlassian, Linear and Microsoft rows, and a refused client that the bundle still carries, get "open the new link" with **Paste a company code**: signing in again through the refused client would only fail again.

## CLI

`cmd/company*.go`. A new verb also goes into `cmd/audit_cli_test.go`.

| Verb | What it does |
|---|---|
| `company list` | stored companies and the MDM one (`forced`), damaged files as `errors` |
| `company inspect` | what a wire on stdin or a stored company would connect; stores nothing |
| `company confirm --source link\|code\|mdm` | stores a wire after the owner's press. A changed company needs `--replace`, which marks the changed vendors' accounts `company_changed_app` |
| `company check google\|atlassian\|linear\|microsoft` | the wizard's check. Google and Atlassian sign in and store the bundle; Linear and Microsoft run `DryAuthorize`, which needs no sign-in |
| `company draft show\|save\|discard` | the wizard's draft |
| `company discover` | the company clients this Mac already knows, to fill the wizard's draft |
| `company publish` | packs and stores the bundle, writes the About text through `apps.manifest.update`, deletes the draft |
| `company profile --slug S` | prints the `.mobileconfig` |
| `company share --slug S` | read-only: link, code, invitation and, when known, the link to the Slack app. Refused for a personal bundle |
| `company connect --slug S [--vendors …]` | the chain without the app, by default for the vendors without a working account |

- All take `--json` except `profile`, `draft save` and `draft discard`. Secrets and wires go through stdin, never argv.
- A `company check` result `rejected` with one of Watchtower's own codes (`grant_too_narrow`, `purge_running`, `other_login`, `account_exists`, `account_gone`; `CompanyCheckResult.isWatchtowerRefusal`) is not the vendor's verdict on the client. The wizard shows its message.
- **`company publish` that stops half-way.** Before the bundle is stored nothing changes, except that an edited name goes into the draft. A Slack failure after that (`token_expired`, `network`, `refused`) keeps the bundle and the draft, so Publish runs again and writes the same bundle and About text. A crash after the Slack write is the same: the draft is still there.
- **`company publish` refuses** a pasted Slack token as the name, Atlassian that is on but not checked (`atlassian_unchecked`), and a bundle that changed since it was read (`stored_changed`).
- **`company share` without a readable database** still makes the invitation, without the Slack app link, and answers `slack_app_link_ok: false` with `slack_app_link_error`.
- Each vendor's own login takes `--company <slug>` (`google add`, `jira add`, `linear add`, `outlook login`). `google add --client-id X --client-secret-stdin` stores an own project.

## The link and the chain

- The Slack connect listener (`slack connect serve`, `127.0.0.1:18551`) also serves `GET /company/connect?b=<wire>` (`cmd/company_listener.go`). A valid bundle redirects to `/company/connected`, so a reload never submits it twice. The request log keeps the path only. The pages are pinned in `cmd/testdata/company/pages.json`.
- The server tells the Desktop `company_link`, `company_vendor` and `company_done`, and reads `company_dismiss`, `company_connect`, `company_skip` and `company_stop` (pinned in `internal/slackconnect/testdata/company_events.jsonl`).
- **A chain** runs one vendor at a time, each as a child `watchtower` process; Slack runs in-process. It stops when stdin closes. It refuses a second chain or a Slack start (`busy`), and a Slack link that arrives meanwhile gets `link_busy`.
- A failed vendor keeps its message and **Try again** runs that vendor alone, without pasting the link again.
- During onboarding a link waits until onboarding ends, and a pasted code is refused (`pasteDuringOnboarding`).

### Which Slack row a connect writes

One rule for every connect: the link or code in the Slack pane, Re-login, the chain, and `slack add` for hidden rows (`slackConnectRow` and `teamRowForConnect` in `cmd/slack_connect.go`, `addSlackAccount` in `cmd/slack.go`).

- It takes the team's newest visible row, whatever its status. Without one, it takes the newest hidden row (`removed`, `purged`), but only if the same Slack user signs in. Another user gets a new row, never a takeover. The id and the data of a taken row stay.
- A Re-login aimed at one row is refused only when another **visible** row holds the team. So no refusal names a row the list does not show.
- **Against a running purge (PURGE-02):** the connect is refused while the data is being deleted, and also when a purge started after the first check. The chain checks right before the sign-in opens and the write checks once more (`refuseSlackTeamDuringPurge`, `refuseSlackConnectDuringPurge`, `slackconnect.Target.PurgeCheckedAt`).
- A Slack sign-in already waiting in the pane fails the chain's Slack step with a line that says so; neither is cancelled. A workspace other than the company's fails it too.

## What the shared apps still do

- **Google:** our shared client asks for Calendar only (`googleScopesFor`). Gmail needs a company's or an own project.
- **Atlassian:** a public release may not carry our client. `scripts/build-app.sh` (`shared-jira-check`) refuses one; development builds may have it. An old account without a client fails with `unknown_client`: Re-login, no purge countdown. An API token is the other way in, see [jira-multi-account.md](jira-multi-account.md).
- **Linear and Microsoft:** our shared apps work; a bundle may bring the company's own.
- A workspace once set up by our retired corp builds has an ordinary stored bundle and tied rows, and is read like any other company's.

## Personal data reporting (Atlassian)

Atlassian requires apps to report the people whose data they keep. `internal/atlassianpdr` does this for each Jira account every 7 days (`last_pdr_at`), after the sync.

- `ClientReporter` reports account ids in chunks of 90. An API-token account looks profiles up instead (`LookupReporter`).
- **`closed`** erases the person: `db.PlanAtlassianErase` computes every edit before the write lock, `db.EraseAtlassianPeople` applies them in one short transaction (user map, `ext_users`, names in columns and custom fields, blanked payloads, documents marked dirty). **`updated`** fetches the profile again. An error erases nothing.
- **Custom user fields** keep their people's ids in the `_people` key of `custom_fields_json` (`db.CustomFieldPeopleKey`, written by the Jira sync), so a person named only there is reported and erased one entry at a time. A row without that key is erased only where the whole value equals a known name. A role that also holds a plain value keeps no ids, so the erase never rewrites that text and those people are not reported from it.
- **An id that a lookup leaves out** is `StatusUnknown`, never closed. The run does not stamp `last_pdr_at`, and the daemon retries after 6 hours (`pdrRetryAfter`), at most 3 incomplete runs in a row (`pdrIncompleteCap`). The last one stamps, so that an id the token can never see does not keep the account in the retry loop.
- The sign-in of a company-tied account asks for the scope `report:personal-data` and tries again without it when the app refuses (`WithPersonalDataReporting`). Without the scope the account shows `pdr_scope_missing`.
- Memory and other AI-written texts are not touched, by an owner decision.

## Desktop

- Models `CompanyBundle` and `CompanyVendor`; logic in `WatchtowerCore/Services/Company/`; views in `Views/Company/`, `Views/Connections/` and `Views/Settings/`. `CompanyConnectionsPresentation` holds every string and row status.
- `AppState` owns three models: `companiesZone` (`CompaniesZoneModel`), `companyConnect` (`CompanyConnectFlowModel`: confirm, replace, chain sheet) and `companySetup` (`CompanySetupWizardModel`).
- **Connections** shows the Companies zone above Sources, and in a service's detail one group per company, then own Google project, API tokens, API keys, Watchtower's shared app and other accounts. `CompanyLockCard` stands under a group that the organization forbids.
- **Connect the rest / Connect all** is offered only while a missing vendor can start: not one whose client was just refused, and not one outside the organization's `AllowedSources`. Dual path: `PolicySourceMap.policySource(for:)` and Go's `companyVendorPolicySource`.
- **Invite colleagues** opens `CompanyInvitePage`, which reads `company share` and writes nothing.
- **Hidden Slack rows:** removed and purged accounts (`SlackAccount.isGone`) leave the lists here; `SlackAccountQueries.fetchAll` stays unfiltered for other readers.
- **Cancel of a waiting sign-in:** the card's **Cancel** is the chain's Stop, which re-reads the lists and re-wires the daemon for the vendors already connected. In the wizard `cancelCheck` ends the child, puts the step back to not-run and reads the draft again.
- **App ID field:** the Slack step accepts the bare id or any link to the app. Dual path with one fixture, `internal/slackapp/testdata/app_id_inputs.json`: `CompanySetupWizardModel.slackAppID(from:)` and Go's `slackapp.ParseSlackAppID`. The connect assistant's `company_draft` tool takes `app_id`; `settings_link` is its older name, and both at once is refused.

## Limits

- The draft is not saved on quit. Atlassian's checklist and the Google project name stay in memory. "Confluence off" is not written back to the bundle.
- `jira add --company` and `outlook login --company` always add a new row.
- The one-shot `company connect` has no `--no-open`: if the browser does not open, the sign-in address of a vendor other than Slack is lost. It also has no fallback when another app holds port 18551.
- **Answers we do not have from the vendors.** The code carries a default for each:
  - how long a personal Gmail sign-in lives on an unverified project. If it is 7 days, set `OwnProjectWeeklyRelogin` in Go and `OwnGoogleProjectModel.weeklyReloginShipped` in Swift together and wire the weekly notice ([runbook](../superpowers/plans/2026-11-20-s2-personal-gmail-runbook.md));
  - the base URL of a scoped and a classic Atlassian token (`jira.APITokenBaseURL`);
  - how `user/bulk` marks a closed account (`atlassianpdr.classifyBulkUsers`);
  - what a dry authorize answers for a wrong client or a missing Microsoft consent (`company.classifyDryAuthorize`);
  - whether the report endpoint accepts a token without the `report:personal-data` scope. If it does, the scope request and the `pdr_scope_missing` hint can go.
