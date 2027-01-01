# Slack Full — the company's app setup

An admin puts Watchtower's Slack app into the company workspace with one paste of a Slack configuration token: Watchtower creates the app, or adopts one the company already has, and writes the connect link into the app's About text. How a colleague then signs in is in [slack-full.md](slack-full.md). The wizard that connects every service of a company is in [company-setup.md](company-setup.md).

Specs: `docs/superpowers/specs/2026-11-14-slack-full-and-live-design.md` and `docs/superpowers/specs/2026-11-15-slack-full-live-screens-design.md`. Contract: SLACKFULL-02 (`docs/inventory/slack-accounts.md`).

## Commands (`internal/slackapp`, `cmd/slack_app.go`)

- **The configuration token is the first line of stdin, never argv or an env variable** (SLACKFULL-02).
- Verbs: `slack app create [--new-app]`, `slack app adopt [--team T] [--app-id A] [--confirm-app-id A] [--client-id C] [--dry-run] [--enable-pkce]`, `slack app link [--team T]`, `slack app pending --team T (--clear | --attach --app-id A --client-id C)` (no token), `slack app status`.
- `--json` prints `{"step","state"}` for each step and one final result line. `status` prints `{"setups":[…]}` with the stages `pending_create`, `install`, `approval`, `link_missing`, `done`.
- Every run but `status` holds `slack_app_setup.lock`; a second run answers `busy`.

## The setup record

`slack_app_setups` has one row per team: `team_id`, `team_name`, `app_id`, `client_id`, `link_written`, `install_requested_at` and timestamps. Empty ids mean a pending create. "Connected" is derived from an `ok` account with that client id and is never stored.

## The manifest

- `BuildManifest` is `slackmanifest.Manifest(ConnectBlock)` (17 user scopes, no bot) plus our redirect URL, `oauth_config.pkce_enabled: true` and `settings.token_rotation_enabled: true`. `ConnectBlock` is the About text.
- Slack's create answer is decoded into a struct without a secret field, so Watchtower never holds the `client_secret` (`TestAppSetup_SecretNeverStored`).

## Create

1. `check_token` (`auth.test`).
2. The team already has a setup record → `exists`.
3. The team has a live account on a company app → `existing_app`: no second app. `--new-app` (the wizard's **Create a new app instead**) skips only this answer, never `exists` or `builtin_app_pkce_deferred`.
4. `create_app`: a pending record with empty ids is written **before** `apps.manifest.create` and filled after it. A known refusal from Slack deletes the record. Any unknown outcome leaves `pending_create`, because the app may exist.
5. `write_link`: export the manifest, replace `long_description`, update. A failure is `link_failed`, and the record stays.

`pending --clear` drops only a record without ids. `pending --attach` fills one, until its link is written.

## Adopt

- The client id comes from the team's live company-app row, the App ID from that row or from `--app-id`. When no account on this Mac is on the app, pass `--app-id` and `--client-id` together; without both the answer is `no_app`. A `--client-id` that differs from the row's is refused.
- An App ID known only from the flag takes two runs: the first answers `confirm_app` with the app's name, the second passes `--confirm-app-id`.
- `--dry-run` reads the app and prints what adopt would change. It changes nothing.
- `MergeManifest` adds our redirect and the missing user scopes, replaces `long_description` and sets `pkce_enabled`. It keeps every other field and never touches token rotation.
- **PKCE is one-way on Slack's side** (undone only by Slack support), so adopt needs `--enable-pkce`. Without it, an app that has no PKCE is left unchanged and the answer is `needs_pkce_consent`. The Desktop passes the flag only from screens that show the PKCE sentence. Slack may ask colleagues who are already connected to allow Watchtower again.
- The record is written only after the update succeeds.
- **The build's own app is never adopted.** When the team's row has the client id this build signs in through (`Runner.BuiltinClientID`), create and adopt answer `builtin_app_pkce_deferred`, with or without `--enable-pkce`. `auth.Login` uses the client secret without PKCE, so turning PKCE on would break it. No release bakes an app, so only a dev build or the env variables reach this. An id without a secret does not count (`TestAppSetup_CorpIDWithoutSecretNotDeferredCLI`).

## Result kinds

- Done: `ok`, `exists`, `existing_app`, `dry_run` (adopt `--dry-run`: `changes` lists `add_scopes`, `add_redirect_urls`, `enable_pkce`; `confirm_app` carries them too).
- The owner must act: `pending_create`, `confirm_app`, `needs_pkce_consent`, `need_app_id` (`app_id_missing`, `app_id_format`, `app_id_mismatch`), `bad_ids` (`client_id_format`, `client_id_mismatch`).
- Nothing to work on: `no_app`, `no_record`, `no_pending`.
- Wrong place: `wrong_team`; `wrong_workspace` (the `--app-id`, which may be an `https://api.slack.com/apps/A…` URL, belongs to another workspace this Mac knows); `builtin_app_pkce_deferred`.
- Slack refused: `not_collaborator`, `app_not_found`, `bad_token`, `not_allowed` (`restricted_action`), `refused`.
- Failed: `network`, `link_failed`, `storage` (detail on stderr only), `busy`.

## Desktop: `SlackAppSetupModel`

- One model on `AppState.slackAppSetup`, shown by `SlackAppSetupSheet`; record rows are `SlackSetupRecordRows`. The token goes only to stdin and lives only while a run lasts; the field empties on submit. Closing the sheet never stops a run.
- A result line that does not decode is its own problem (`unreadableAnswer`, the raw line is logged), never "no answer".
- `builtin_app_pkce_deferred` is the outcome `builtinAppDeferred`: a text and **Done**, no token form.
- The not-allowed and not-collaborator states offer **Copy a note for your admin**, which links `guideURL`: the guide's `features/slack-full.md#set-up-slack-for-your-company` on `main`. Keep that heading.
- `SlackSetupConnector` starts the admin's own connect after the setup, and its **Cancel connecting**. It never answers `approvalRequested`, because Slack sends no callback for an install request; the approval row therefore never appears.

### The connect assistant (`SlackConnectDriver`)

`prepareUpdate()` puts up the adopt form for the token's workspace, then `startAdopt(token:appID:)` runs `slack app adopt --enable-pkce`. The driver calls it only after the customer pressed the PKCE confirm card in the assistant's panel. The update opens no sign-in. See [agent-connect.md](agent-connect.md).

### Wizard mode (`mode: .wizard`)

The company wizard's Slack step uses the same runs with no sheet, no admin connect and no link retry; Publish writes the company link.

- A run reports `onFinished` after its status read: `.created(appID:)`, `.reused(appID:)`, `.existingApp(appID:clientID:)` or `.failed(Problem)`. An empty App ID is `.failed(.stopped)`.
- `exists` (a resumed step) and an attached pending create are `.reused`, never a second app.
- `.existingApp`: the wizard reads that app with the same token (a dry-run adopt). If its App ID is not known here, it asks for it with the Client ID filled in.
- `not_collaborator` on a reused app offers **Create a new app instead** (`startCreate(token:newApp: true)`).
- A run that ends on a form (`need_app_id`, `confirm_app`, `pending_create`) reports nothing and leaves the new `form` for the wizard to show.
- The step reads the app's state from the setup record (`record(appID:)`), never from the draft. `recordsRead` stays false until a status read succeeds, so a failed read is never taken for a missing record.

## Limits

- `--app-id` and `--attach` trust the ids the owner copies: Slack has no API that ties an App ID to a client id.
- `notCreatedCodes` and the `not_allowed` code are our own list, not a set Slack documents.

## Tests

`internal/slackapp`, `internal/slackmanifest` (`TestSlackManifest_ScopesAreTheRequestedOnes`), `cmd/slack_app_test.go`; Swift `SlackAppSetupModelTests`.
