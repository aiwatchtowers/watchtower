# Organization policy (MDM)

A company that installs Watchtower through its MDM can force some settings with a configuration profile for the preference domain `com.watchtower.desktop`. Go and Swift read the same forced values, every path that could break the policy refuses, and the app shows a control that the policy decides as **Managed by your organization**.

Contracts: POLICY-01..03 in [policy.md](../inventory/policy.md). Spec: `docs/superpowers/specs/2026-10-25-mdm-policy-design.md`. What IT needs to know is in the [guide](../guide/reference/organization-policy.md); every key with its type, default and effect is in `docs/mdm/keys.json`. This note says where each key is enforced.

## Rules for every key

- The profile carries them as a Custom Settings payload (`com.apple.ManagedClient.preferences`); example: `docs/examples/watchtower-policy.mobileconfig`.
- **Only forced values count** (`CFPreferencesAppValueIsForced`). A value written with `defaults write` changes nothing. No profile means no limits, in every build.
- **A wrong type gives the most restrictive value** (POLICY-01). Unknown entries of a list are dropped, and a list of only unknown entries is an empty list.
- **Refuse, never rewrite** (POLICY-03). The owner's settings, rows, tokens and data stay, and come back when the profile goes. A looser policy turns nothing on by itself; the one exception is `AllowBackgroundAI = true`.
- **A forbidden provider fails the call.** It is never replaced with another provider.

## Reading the policy

| | Go (`internal/policy`) | Swift (`WatchtowerCore`) |
|---|---|---|
| Normalizes | `Normalize`, pure | `ManagedPolicy.normalize`; the URL matcher follows `net/url` by hand |
| Reads | `reader_darwin.go` (cgo), installed only by `main` through `policy.UseSystemReader` | `ManagedPolicyReader`, empty under XCTest |
| Keeps | `policy.Current()`, cached 30 s | `ManagedPolicyCenter` on `AppState`: read at launch, when the app becomes active and every 60 s; it publishes only a change |

Both sides run the cases of `internal/policy/testdata/policy_cases.json` (POLICY-02: `TestPolicy02_SharedFixture`, `ManagedPolicyTests`). Go tests set a policy with `policytest.Set`.

## Where each key is enforced

**`AllowedSources`** (`slack`, `google` with Gmail and Calendar, `imap` with Outlook, `caldav`, `jira` with Confluence, `linear`)

- Commands: `applySourceGuards` wraps every runnable command of the source groups but an explicit list of exceptions (local reads, settings, log out, remove, disable, purge). `TestPolicyLogin_EverySourceCommandIsGuarded` fails for a new command that is in neither. `sync` checks too.
- Daemon: each sync phase asks `sourceAllowed` and logs a change once. The history backfill skips and leaves its rows as they are.
- Tools refuse in their client factories (`jiraAccountClient`, `linearWriter`, `slackSenderFactory`), which also covers an automation's Slack output.
- The reaction poll skips a forbidden Slack and clears its start marks, so reactions set while it was forbidden never fire later.
- Purge: a forbidden source cannot prove access, so its 30-day lease is held and an open lease row is cancelled (`purge.Rules`). An account whose access was revoked still follows the revoked rule ([revoke-purge.md](revoke-purge.md)).
- Mac: the source's row in Connections is locked with a notice. Onboarding, **+ Connect…** and Home's Getting ready leave the source out (`PolicySourceMap`, `GettingReadyPolicy.connectable`); a row that stands for more sources stays while one of them is allowed.

**`MobileSync`** (`allowed`, `workbench_only`, `off`)

- `off`: the hub stops and deletes what it published, also a hub that is paused or not running (`reconcile` and `wipeStopped` in `internal/hub/hub.go`). The owner's switch (`hub_meta.enabled`) and the linked phones stay, so after the policy goes the hub starts again without new pairing. Only the owner's own switch unlinks phones.
- `workbench_only`: the hub publishes the kinds of `sources.WorkbenchOnlyKinds` with its heartbeat and link records, and deletes the rest. The heartbeat says `inbox: policy_off`, and the phone shows that as the reason. Notifications on the phone are limited to the agents' kinds.
- `workbench_only` refuses a phone's recording with the policy text and writes nothing. The check comes after the exactly-once checks, so a retry of an upload that was received before is answered as received.

**`AllowedQuickConnections`** (`https://` prefixes and absolute command paths)

- Checked before any secret is read: when a connection is mounted, in `connections add`, `enable`, `import`, `oauth` and `tools --refresh`, when its tools are listed, and in an automation's `mcp()`.
- Mac: **Add** is locked when nothing is allowed, **Enable** for a connection outside the list.

**`AllowAutomationShell`**

- `CheckManifestPolicy` refuses at validate, save and confirm, and again when a proposed automation is applied. `shell()` throws `PolicyError` at run time.
- Mac: the automation's row says that the policy blocks it (`AutomationPolicyBlock`).

**`AllowedAIProviders`** (the names come from the provider registry)

- One-shot calls: `cliGenerator` and `newAIClient` build a `refusedProvider`. What lives long checks at each call (`checkedGenerator`, `checkedAIClient`, the instruction miner).
- Chats: `ai session` checks at start and at each turn. A warm session ends when the policy forbids one of its Quick Connections or its claude.ai mode.
- Also `config set`, `workbench launch-args`, and `session()` and `agent()` of automations.
- Mac: the picker lists the allowed providers, and a stored forbidden one with a mark. Agent menus leave a forbidden agent out. A terminal that already runs can be shown; starting its process is refused.

**`AllowClaudeAITools`**: `ClaudeAIAvailability` checks it first. The switch in Settings is locked off.

**`AllowBackgroundAI`**: `aiconsent.Resolve` joins it with the owner's choice. `true` answers for an owner who was not asked yet and never overrides the owner's pause. `false` pauses whatever the owner chose, and `ai background allow` is refused ([background-ai-consent.md](background-ai-consent.md)).

**`AllowCloudWhenLocalUnavailable`**: `false` makes calls with ticked data wait for the local model; the last check before a send looks at it too (`localonly.SendingForbidden`). `ai local set --when-unavailable cloud` is refused. The Mac reads it as `cloud_allowed` of `ai local status` ([local-only-raw-data.md](local-only-raw-data.md)).

**`PurgeRevokedData`**: `purge.Enabled` takes the forced value before the owner's.

**`PurgeGraceHours`** (0 to 720)

- `purge.EffectiveGrace` uses it for revoked and removed accounts, whatever turned the purge on. 0 means deleted after a later sync, if that sync did not prove access (`purge.NoNotice`).
- For the 30-day rule the warning stays 72 h before the mark. The data goes at the mark or this many hours after the warning, whichever is later (`purge.LeaseDue`).
- A bad value counts as absent, which is the 72 h notice.
- The Mac takes the number for its texts from `grace_hours` of `accounts purges --json`, not from the policy.

**`SlackApps`** (`team_id` and `client_id` of the company's own Slack apps): Connections offers a **Connect** with one press for each workspace that is not yet connected with that app ([slack-full.md](slack-full.md)). Nothing connects by itself.

**`CompanyBundle`** (the text of a company link)

- It is kept only when `companybundle.Parse` accepts it. It goes before the stored bundle of the same company and is never written to `company/<slug>.json`.
- At daemon start, before any sync, `company.ApplyForcedChanges` compares it with the last one seen (`company/.forced-<slug>.seen`) and marks the accounts of changed apps with `company_changed_app`, so that they log in again. With no usable record, or a stored bundle written after it, it compares with the stored bundle of that company. Only with neither does a first sight mark nothing.
- The Mac shows the company with **Connect all**; nothing connects before the press ([company-setup.md](company-setup.md)).

**`AllowAtlassianAPIToken`**, **`AllowOwnGoogleProject`**

- `false` refuses a new token or project before the secret is read, and makes the accounts that already have one stop syncing: `internal/jira` refuses each request with a token (`ErrAPITokenForbidden`), the daemon skips an account on its own Google project (`SetAccountSyncAllowed`). Logging in again and syncing by command are refused too.
- Their purge lease is held. Accounts of the company's or the shared Google client are not touched (`company.IsOwnProject`).

**Reserved**: `RequireDatabaseEncryption`, `RetentionDays` and `BulkReadLimits` are read and shown, not enforced (`reserved_not_enforced`).

## Commands and the page for IT

- `watchtower policy show [--json]`: the policy in force; it needs no workspace and no database. The JSON keys `managed`, `domain`, `keys`, `reserved_not_enforced` and `errors` are fixed. It names the forced company only, never the bundle, which carries client secrets.
- `watchtower policy keys [--json]`: every key with its type, default and effect (`policy.KeyDocs`).
- `docs/mdm/keys.json` is the output of `policy keys --json` (`TestPolicyKeys_JSONEqualsDocsFile`). The public page for IT is built from it in the website repository. So a new key updates this file in the same PR: `go test ./cmd -run TestPolicyKeys -update`.
- The page's address is `policy.ITGuideURL`, `docs/mdm/site.json` and `ManagedPolicyHelp.itGuideURL`. `TestITGuideURL_NotPlaceholder` and `ManagedPolicyHelpTests` keep them real and equal.

## GitHub Copilot's own policy

Copilot has an organization policy of its own, and a call must not widen it. A call inherits only the `COPILOT_*` variables of `keptVars` (`internal/harness/copilot/isolation.go`): the token, the Enterprise host, the proxy settings and `COPILOT_CLI_POLICY_HELPER_FAILURE_MODE`. Variables that widen what a call may do, such as `COPILOT_ALLOW_ALL`, are dropped. The call runs in a home folder of its own, so the owner's Copilot settings do not reach it, and it never updates the CLI (`--no-auto-update`).

## Limits

- The card that asks who the owner is still names every source, also a forbidden one (`NoOwnerEmptyState`).

## Checking by hand

1. Fill in the placeholders of `docs/examples/watchtower-policy.mobileconfig` and install it on a test Mac.
2. `watchtower policy show --json` says `managed: true`, the keys as set, and no errors.
3. Without a profile, `defaults write com.watchtower.desktop AllowedSources -array` leaves `managed: false`.
4. Settings → System → Privacy shows **Organization policy**, and a forbidden source's row in Connections is locked.
5. Remove the profile: within 60 s, or when the app becomes active, the controls unlock and the owner's settings are back.
