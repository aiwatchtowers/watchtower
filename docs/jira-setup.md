# Jira Integration Setup

## Prerequisites

1. Atlassian OAuth 2.0 (3LO) app created at https://developer.atlassian.com/console/myapps/
2. App configured with:
   - **Authorization**: OAuth 2.0 (3LO), callback URL: `http://localhost:18511/callback`
   - **Permissions**: Jira API (`read:jira-work`, `read:jira-user`), User identity API
   - **Distribution**: Sharing enabled (required for non-owner access)
3. Client ID and Secret from app Settings

## Build Configuration

Add credentials to `.env` in project root (gitignored):

```
WATCHTOWER_JIRA_CLIENT_ID=<your-client-id>
WATCHTOWER_JIRA_CLIENT_SECRET=<your-client-secret>
```

Build:

```bash
make build          # CLI only
make app-dev        # Desktop app (dev, no signing)
make app            # Desktop app (signed + notarized)
```

Both `Makefile` and `scripts/build-app.sh` read `.env` (or an alternative profile selected with `ENV_FILE=<file>`) and inject credentials via ldflags. A non-default profile must set `BUILD_FLAVOR` — see the build-profiles section in `README.md`.

## First-Time Connect

```bash
watchtower jira add               # Opens browser for OAuth, creates the site's account row
watchtower jira accounts          # List connected sites and their ids
watchtower jira status            # Verify connection
watchtower jira boards            # List available boards
watchtower jira boards select 1 2 # Select boards for sync
watchtower jira users             # Show Jira-to-Slack user mapping
watchtower jira sync              # Manual sync
```

Or via Desktop App: Settings → Jira Sites → Add Jira Site.

`jira add` is the command for every site, including the first — run it again for
each additional site, and each one gets its own account row, its own token, and
its own sync watermarks. Two optional flags: `--label` names the site in the UI,
and `--site https://<site>.atlassian.net` picks one non-interactively when your
Atlassian account can reach several. `jira login` is kept as a legacy alias that
operates on account #1 (creating it on first use); to re-consent a specific site
later, use `jira login --account <id>` with an id from `jira accounts`.

With more than one site connected, add `--account <id>` to the board, sync, and
fields commands (they default to your single connected site).

## Token Details

- **Access token**: 1 hour TTL, auto-refreshed
- **Refresh token**: 90 days TTL, rotating (each refresh gives new refresh token)
- The token is sealed inside `watchtower.db`, one per connected site. A token
  file from an earlier version moves into the database automatically and is
  deleted.
- As long as daemon runs regularly, tokens refresh indefinitely

## Transfer to Another Machine

The simplest path is to re-connect: run `watchtower jira add` on the target
machine for each site. Nothing is lost — issues re-sync from Jira.

To move an existing connection instead, take the database with its key: the
tokens and the site identity (`cloud_id`, `site_url`) are both inside
`watchtower.db`.

- **Linux to Linux:** stop the background sync and copy the whole workspace
  folder (`~/.local/share/watchtower/<workspace>/`): the database and its key
  files `dbkey.json` and `dbkey.dev`.
- **Mac to Mac:** the key stays in the Mac's Keychain, so a copied folder does not
  open elsewhere. Move the whole Mac with a recovery phrase (see
  [Move Watchtower to a new Mac](guide/concepts/privacy.md#move-watchtower-to-a-new-mac)).

An account whose token is missing, or whose API token is damaged, is reported as
needing a re-login and skipped by sync, without affecting the other sites. A
damaged OAuth token does not mark the account: each sync reports "the saved
sign-in cannot be read, sign in again", in `watchtower.log` and in the output of
`watchtower jira sync`. Sign in again with `watchtower jira login --account <id>`
(ids from `watchtower jira accounts`). A token that only cannot be read right now
(a locked Keychain, say) marks nothing and needs no new sign-in.

### 1. Config (if not already set up)

Ensure `~/.config/watchtower/config.yaml` enables the integration:

```yaml
jira:
  enabled: true
```

### 2. Verify

```bash
watchtower jira accounts               # Should list the transferred sites
watchtower jira status                 # Per-site status: each should read "ok"
watchtower jira boards --account <id>  # Should list that site's boards
```

The access token may be expired — that's fine. On first API call, the refresh token will automatically obtain a new access token.

## Troubleshooting

### "We couldn't identify the app" / "authorise request was incomplete"
- Ensure callback URL in Atlassian Console matches exactly: `http://localhost:18511/callback`
- Atlassian requires `localhost`, not `127.0.0.1`
- Check that Distribution is set to "Sharing"

### "only the owner of this application may grant it access"
- Enable Sharing in Distribution settings
- Or log in with the Atlassian account that created the app

### Token expired, no refresh
- Re-consent the affected site: `watchtower jira login --account <id>` (ids from
  `watchtower jira accounts`), or the **Re-login** button on its row in
  Settings → Jira Sites
- Sign in with the Atlassian identity that can reach that site: re-login refuses
  to continue when the site is not among the ones the new grant covers, rather
  than re-pointing the account at a different site
- Ensure `offline_access` scope is in the authorization request

### Port 18511 busy
- Kill stale watchtower processes: `pkill -f "watchtower.*jira"`
- Or the code will auto-increment to 18512 (add this to callback URLs in Console)
