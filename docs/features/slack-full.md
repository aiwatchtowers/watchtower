# Slack Full — connect through the company's own app

In Full mode a company has Watchtower's Slack app in its own workspace, and every colleague signs in to that app with PKCE and no client secret. A colleague connects from the app's About page, from a pasted code, or from the MDM key `SlackApps`. Rotated tokens refresh on their own. Accounts still on the retired shared public app keep syncing under a banner and move to Full on the same row.

- How an admin makes or adopts the app: [slack-full-setup.md](slack-full-setup.md).
- Live mode (the owner's Claude or ChatGPT connector): [slack-live.md](slack-live.md). Accounts and sync: [slack-multi-account.md](slack-multi-account.md).
- Specs: `docs/superpowers/specs/2026-11-14-slack-full-and-live-design.md` §5–§6, screens in `docs/superpowers/specs/2026-11-15-slack-full-live-screens-design.md`. Guide: `docs/guide/features/slack-full.md`.
- Contracts: SLACKFULL-01, SLACKFULL-02, SLACK-01, SLACKMODE-01 (`docs/inventory/slack-accounts.md`); POLICY-01 and POLICY-02 cover `SlackApps` (`docs/inventory/policy.md`).

## Data

- `slack_accounts.client_id`: `''` means connected before the column existed; the backfill below fills it. `app_id` comes from every `oauth.v2.access` answer; `''` = unknown. `refresh_token_expires_at`: `''` = no rotation.
- Writers of those columns: `db.SetSlackAccountApp`, `SetSlackAccountClientID` (one statement: keeps `app_id` for the same client id, clears it for another), `SetSlackRefreshExpiry`, `BackfillSlackClientIDs`.
- `slack_app_setups` is the admin's setup record, one row per team ([slack-full-setup.md](slack-full-setup.md)).
- The stored sign-in (`slack_token`, sealed in `account_secrets`) also holds `refresh_token`, `expires_at`, `refresh_expires_at`, `client_id`, `app_id` and `refreshed_at`, each left out when unset.
- `TokenStore.Lock` is a file lock on `<workspace>/slack_token_<id>.json.lock`.

## Which account is on the shared app

- One rule, with no build-flavor input: `slackmode.SharedApp(a, retiredID)` is true when the retired id is set, the account has that client id, and `company_slug` is empty. `auth.RetiredSharedClientID` is an ldflag that the public build sets. Every other id (a setup app, an MDM or link id) is a company app.
- **An account tied to a company bundle is never shared**, even on the retired id: the company's own app once had that same id. Such a row gets no banner and `relogin: connect`; an untied row on that id is shared and gets `relogin: move`. `slackapp.Runner.companyAccount` uses the same rule. Tests: `TestSlackAccountSharedApp_CompanyTiedIsCompanyApp`, `TestSlackAccountsJSON_CompanyTiedRetiredIDConnects`, `TestAdopt_CompanyTiedRetiredIDIsACompanyApp`.
- **Backfill:** `slackmode.BackfillClientIDs` gives rows with an empty id the baked or env client id (no secret needed), else `RetiredSharedClientID`, else nothing. It never overwrites a set id and skips rows tied to a company bundle. `slack accounts`, the sync start (not `--users-only`) and every connect run it.
- **Release guard:** the `retired-slack-id-check` block of `scripts/build-app.sh` refuses a public release (`NOTARIZE_PROFILE` set, not `--dev`) without `RETIRED_SLACK_CLIENT_ID`, or with `WATCHTOWER_OAUTH_CLIENT_SECRET` or any `WATCHTOWER_OAUTH_CLIENT_ID` set (a stale id would become the backfill source). It also refuses any build whose id holds whitespace. Test: `scripts/tests/test-build-app-retired-slack-id.sh` (`make test-scripts`).

## `slack accounts --json`

- Shape: `{"builtin_app": bool, "accounts": [{id, team_id, team_name, label, status, enabled, client_id, shared_app, relogin, home_team_id}]}`. Removed rows are listed with `shared_app: false`. Pinned by `TestSlackAccountsJSON_*`.
- `builtin_app` means `auth.BuiltinApp()` has a client id **and** a secret. No release bakes them, so it is true only for a dev build or with the env variables. An id alone is no built-in app, but still feeds the backfill.
- `home_team_id` is the team a Re-login signs in to: the home team of the account's stored data (`db.SlackAccountHomeTeam`; for a moved account #1 the legacy workspace row), else `team_id`.
- `relogin` (`slackmode.Relogin`, first match wins):
  1. shared row → `builtin` if the build has that app, else `move`. It is never `connect`: the retired app has no loopback redirect, so PKCE would fail;
  2. the built-in id, or an empty id while a built-in app exists → `builtin`;
  3. anything else → `connect`.

## The connect flow

Code: `internal/slackconnect`, `cmd/slack_connect.go`, `cmd/slack_connect_serve.go`.

- **Input:** the link `http://127.0.0.1:18551/slack/connect?team=<T>&client=<id>` or the code `<T>:<id>`. `ParseConnectInput` checks both; its Swift twin is `SlackConnectTarget.parse`. `ConnectLink` and `ConnectCode` build them for the About text.
- **Port 18551 has one owner.** While the Desktop runs, its child `watchtower slack connect serve` holds it. Without the Desktop, `slack connect (--team T --client C | --code CODE) [--account N] [--no-open] [--app-return] [--json]` binds it for one run; a busy port is exit 2. Slack matches the redirect port exactly, so there is no fallback port. `TestOAuthPortRanges_Disjoint` keeps 18551 outside every other listener's range.
- **The listener** answers only `GET /slack/connect` and `GET /callback` with `Host` exactly `127.0.0.1:18551` (else 421; other paths and methods 404/405 with no body).
- `/slack/connect` answers at once with "Switch to Watchtower to confirm" and emits `link`. **Nothing reaches Slack before the owner presses Connect** (SLACKFULL-01). A callback with no live flow gets `oauthpage.Stale()`.
- **The exchange** sends `client_id`, `code`, `code_verifier` and `redirect_uri`, no secret (`TestExchange_NoSecretInForm`), and refuses redirects.

### One flow at a time (`Registry`)

- A second start gets `ErrFlowRunning` with the running flow's id. A flow that came from a link needs `Confirm`; a paste, MDM, Re-login or setup start does not.
- A flow has no deadline: it waits for its callback, **Cancel** or quit. Past 5 minutes the Desktop shows how long it has waited.
- A wrong `state` leaves the flow waiting; a replayed callback finds no flow. **Cancel** during the exchange wins: the grant is dropped, not revoked.

### Serve protocol (JSON lines)

- Out: `listening`, `port_busy` (then exit 3), `link`, `browser`, `connected{account_id, team_id, team_name, rebound_from}`, `failed{reason}`, `busy` (a `start` was refused because a flow runs), `link_busy` (a link was refused because a flow runs; never the answer to a start).
- `failed` reasons: `team_mismatch`, `other_user`, `denied`, `cancelled`, `exchange`, `policy`, `purge_running`, `other`. A `failed` with an empty `flow` answers the latest start.
- In: `start{team_id, client_id, account_id?}`, `confirm`, `cancel`. End of stdin closes the listener and exits 0.
- **Golden:** `internal/slackconnect/testdata/serve_events.jsonl` is written from the real serve loop (`TestSlackConnectServe_WireGolden -update`) and decoded by Swift `SlackConnectListenerHostTests.testDecodesEveryEvent`.

### Which row is written (`writeConnectedAccount`)

- The target is the given account id, else the team's live row, else a new row. An explicit target is refused while another live row holds the team.
- Checks before any write: policy, the grant's team (`team_mismatch`), a running purge, `auth.test`, the home team, and that it is the same Slack user (`other_user`; nothing changes).
- Then, under the token lock: save the token atomically, then the row (app ids, refresh expiry, auth `ok`). Data, watermarks and the account id stay. The old token is dropped, not revoked.
- A crash between the token and the row is repaired by `LoadFresh`. A failed new row is rolled back with its token.

### Re-login

- `slack login --account N` with `relogin: connect` runs the one-run PKCE flow on the row's client id, into `home_team_id`.
- The Desktop never runs that verb while its child holds the port: `connect` sends `start` to the child; `move`, or `connect` without a client id, opens the connect section.
- `auth login` (account #1 through the build's own app) refuses an account #1 whose `relogin` is `connect` or `move`, so it cannot overwrite a company app's client id and rotating token. `connectSlackAccount` applies the same refusal (`slackBuiltinSignInRefusal`) again under the token lock to the account it really writes; the stored token's client id wins over the row's.

### Policy

`slack connect` is wrapped by `applySourceGuards`. `slack connect serve` checks the policy itself at every link, start, confirm and write (`sourceGuardedInside`, `TestSlackLinkConnect_PolicyBlocksSlack`).

## Token refresh (`internal/slackauth`)

- Every token reader calls `LoadFresh` before use: `wireSlackSyncers`, the Slack sender factory, reaction commands, `slack backfill`, `repl` sync. The daemon also calls it for every enabled account at the start of each cycle, even when the adaptive cadence skips that account's run. A token without a refresh token is returned as it is.
- It is due when the access token has less than 1 hour left or the refresh token less than 7 days (`refreshAhead`, `refreshTokenAhead`).
- Under the lock it reads the token again, repairs the row from the token's `client_id` and `app_id` (an empty value never blanks the row), checks again, refreshes without a secret, saves atomically (one retry), then writes `refresh_token_expires_at`. The caller's context bounds only the lock wait.
- Lifetimes Slack does not state: 12 hours for a new access token, 30 days for a new refresh token (`IssuedExpiries`; the connect grant uses it too).
- `refreshed_at` stops a loop: if a refresh left an expiry where it was, that expiry is not due again until it passes. An expired token is always refreshed again.
- `invalid_refresh_token` or `token_revoked` → the row becomes `error` with `ReloginMessage`, and the caller gets `ErrReloginNeeded`. The daemon skips that account until a new sign-in.
- A refresh that succeeds but cannot be saved loses the new refresh token; the next use asks for Re-login.

**Every write or delete of a Slack sign-in runs under the per-account lock** (`withSlackTokenLock`, waits up to one minute): `connectSlackAccount`, `removeSlackAccount`, `ensureLegacySlackAccount`, `writeNewSlackAccount`, `writeSlackGrant`, `LoadFresh` and the purge. `TestSlackTokenWriters_AllLocked` walks the AST of `cmd/` and `internal/` and fails on any other call site.

`removeSlackAccount` is one section under that lock: read the status again, clear the old token in config.yaml, cancel the scheduled purge, refresh a due token (`LoadFreshHeld`), revoke, delete, mark the row. If config.yaml cannot be written it stops with nothing revoked. If the refresh fails it revokes the token that is saved.

## Desktop

- **Child process:** `SlackConnectListenerHost` on `AppState` runs `slack connect serve` once per process, onboarding included. After an unexpected exit it restarts it once, then only on `ensureRunning()`, when Connections → Slack opens. `stop()` closes stdin. `ProcessCLILineStream` starts the child in its own process group and kills and reaps it on cancel.
- **`SlackConnectFlowModel`** goes idle → confirming → starting → browser → connected or failed. Events go straight to it with no buffer; it drops those of unknown flows.
- It refuses a second start, also while `auth login` runs, and cancels a link that arrives while anything runs. Only `busy` answers a start; `link_busy` changes nothing. A `browser` event of a flow it does not own (the late answer to a start it gave up on) is sent `cancel`, because a flow has no deadline.
- A `link` brings the window forward on Connections → Slack; during onboarding it opens the Connect step's Slack sheet.
- **`SlackModePresentation`** owns the pane's strings: mode chip, connect section, shared-app banner, tag and line, **Move to Full**. The connect section leaves out MDM teams that are already connected with that client, and stays unfolded while the port is busy.
- **`SlackAccountsViewModel`** merges `shared_app`, `relogin` and `builtin_app` by id. A failed read keeps the last flags (no banner after a failed first read); an unknown `builtin_app` counts as true.
- **Onboarding** opens `SlackOnboardingConnectSheet` unless `builtin_app` is known to be true, because `AddSlackAccountView` needs a built-in app to sign in. It keeps the Add sheet when the connect listener did not start.
- **MDM:** `ManagedPolicy.slackApps` is the Swift twin of `policy.Policy.SlackApps()`; Settings → Organization policy lists the teams.

## Limits

- With port 18551 busy, neither the link nor a paste can finish: the owner must free the port.
- Slack sends no callback for an install request that waits for an admin's approval. The flow stays on the browser step until **Cancel**.
- The banner names only the first shared-app account; every shared row has its own tag.
- The older Workspace block says **Reconnect Slack** where account rows say **Move to Full**; both go the same way.
- `slack accounts --json` runs the backfill `UPDATE` on every Desktop refresh, also when no row needs it.

## Slack behaviour seen in a live test

- A token issued with the secret keeps working after PKCE is turned on for the app.
- With PKCE on, a sign-in without PKCE on a loopback redirect is refused by Slack ("Must use PKCE to redirect to a non-web URI").
- With PKCE off, Slack's authorize page accepts PKCE parameters and returns a code, but the exchange without a secret answers `bad_client_secret`.
- With PKCE on, the exchange returns a rotating grant (`expires_in` 43200 and a refresh token) even when the app has token rotation off. The previous refresh token still worked once just after a rotation.
- **Not known:** whether a refresh token's 30 days count from the first grant or from each refresh; the code assumes each refresh. If Slack keeps the refresh token and states no lifetime, an access token it also kept is refreshed on every read once it has expired.

## Tests

`internal/slackconnect`, `internal/slackauth`, `internal/slackmode`, `cmd/slack_connect_test.go`, `cmd/slack_token_lock_test.go`; Swift `SlackConnectFlowModelTests`, `SlackConnectListenerHostTests`. Shots `slack-fl-*`: `DesignShotsTests.testSlackFullLiveShotsRender`, `testSlackModePaneShotsRender`, `testSlackNeedsFullShotsRender`.
