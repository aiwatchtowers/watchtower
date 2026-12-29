# Organization policy for admins

If you deploy Watchtower through an MDM (Jamf, Kandji, Intune and the like), you can force a few settings with a configuration profile, as you do for other apps. The person on the Mac sees each one as **Managed by your organization** and cannot change it in the app, in `config.yaml` or with `defaults write`.

## How the profile reaches Watchtower

Deploy a Custom Settings payload for the preference domain `com.watchtower.desktop`. Watchtower reads only **forced** (managed) values of that domain, so a value someone writes with `defaults write` is ignored. Without a profile nothing is restricted, whatever the build.

The app re-reads the policy at launch, when it comes to the front and every minute; the command line and the sync daemon read it at least every 30 seconds. Tightening a key never deletes data and never rewrites anyone's settings: they come back when you remove the key.

Every key with its type, default and effect, and a sample profile with placeholder values, is on the website's [MDM keys for IT](https://aiwatchtowers.com/guide/mdm/) page; the same sample is in the repository at `docs/examples/watchtower-policy.mobileconfig`.

## The keys

| Key | Type | Effect |
|---|---|---|
| `AllowedSources` | array of `slack`, `google`, `imap`, `caldav`, `jira`, `linear` | Only these can be connected and synced. `google` covers Gmail and Google Calendar, `imap` covers Outlook, `caldav` covers CalDAV and ICS feeds, `jira` covers Confluence. An empty array allows none. A source already connected stops syncing and keeps its data. A source outside the list offers no [**Connect with Claude**](../features/connect-with-an-agent.md). |
| `MobileSync` | `allowed`, `workbench_only` or `off` | `off` turns iPhone sync off and removes what the phone held. `workbench_only` keeps workbenches, board targets and comments, sessions with their reports and timelines, asks and ask alerts, session chat, permission prompts and the Mac's CPU, memory and disk numbers (only while the owner has [**Show this Mac's load**](../features/mac-load.md) on), and removes briefings, inbox, digests, people, calendar, transcripts, recordings, day plan and accounts from the phone. |
| `AllowedQuickConnections` | array of `https://` URL prefixes or absolute command paths | A Quick Connection that matches none is never started, added, enabled or called. An empty array allows none. |
| `AllowAutomationShell` | boolean | `false` refuses automation recipes that run shell commands. |
| `AllowedAIProviders` | array of `claude`, `codex`, `ollama`, `opencode`, `copilot`, `agy` | The only providers any part of Watchtower may use. A configured provider outside the list fails each AI call with the policy error; it never switches to another provider by itself. Only a listed Claude or Codex offers [**Connect with …**](../features/connect-with-an-agent.md). |
| `AllowClaudeAITools` | boolean | `false` turns off claude.ai publishing and connectors in the chat. |
| `SlackApps` | array of dictionaries with `team_id` (`T…`) and `client_id` (the Client ID of your workspace's Watchtower app) | **Connections → Slack** lists each workspace under **Set up by your organization** with a one-press **Connect**. An entry with a missing or malformed id, or a second entry for the same `team_id`, is dropped. It only offers the connect; it never connects anyone. See [Slack Full](../features/slack-full.md). |
| `PurgeRevokedData` | boolean | Forces [deleting a revoked account's data](../concepts/revoked-access.md) on or off. Without it the switch is each person's, off by default. |
| `PurgeGraceHours` | integer, 0 to 720 | Hours of notice before a revoked or removed account's data is deleted, instead of 72. `0` deletes it after a later sync, unless that sync shows the account works again. For an account not reached for 30 days the warning still comes 72 hours before the 30-day mark, and the data goes at the mark or this many hours after the warning, whichever is later. It applies however the deletion was turned on. A value that is not a whole number, or is outside 0 to 720, is ignored and the notice stays 72 hours. |
| `AllowBackgroundAI` | boolean | `true` is your organization's consent to AI that runs in the background, so people are not asked; each person can still pause it for themselves. `false` keeps background AI off, whatever a person chose, and locks the switch in Settings. |
| `CompanyBundle` | string: your company's connect code | Your company's apps for every connector, without the link. **Connections → Companies** shows the company with **Connect all**; nothing connects until the person presses it. It wins over a stored copy of the same company; when you change an app in it, that app's accounts ask for a new sign-in at the next start. It never deletes an account. |
| `AllowAtlassianAPIToken` | boolean | `false` hides connecting Jira with an API token and refuses `jira add\|login --api-token-stdin`; token accounts stop syncing and keep their data. |
| `AllowOwnGoogleProject` | boolean | `false` hides and refuses **Use my own Google project**; accounts on a person's own project, including one added earlier with a custom OAuth client, stop syncing and keep their data. Company and shared Google accounts are not affected. |
| `AllowCloudWhenLocalUnavailable` | boolean | `false` locks **When the local model is unavailable** on **Wait**: text of a source kept [on this Mac only](../concepts/privacy.md#keep-raw-text-on-this-mac) never goes to Claude or Codex because the local model is missing, whatever the person chose before. Without the key each person may choose, so add it to the profile you already deploy if you want this closed. |

The person who ran [Set up for my company](../start/company-setup.md) gets a ready profile with `CompanyBundle` from its **Publish** step (**Configuration profile for IT**), or from `watchtower company profile --slug <slug>`.

A key with the wrong type counts as its most restrictive value (for example an integer `1` where a boolean belongs counts as `false`), and the problem is listed in the policy.

`RequireDatabaseEncryption`, `RetentionDays` and `BulkReadLimits` are reserved: Watchtower reads and shows them but does not enforce them in this version.

## What happens to existing data

- A forbidden source's accounts stay listed under **Blocked by your organization** and keep their synced data. Its data is never deleted for being unreached while the rule holds; an account whose access is revoked still follows [revoked access](../concepts/revoked-access.md).
- After `MobileSync` was `off`, a phone has to be paired again once you allow sync.

## Pinning the AI account

Watchtower restricts the provider; the account the provider's own tool signs in with is forced by that tool's managed settings, which you deploy next to Watchtower's.

- **Claude Code:** set `forceLoginMethod` to `claudeai` and `forceLoginOrgUUID` to your organization's id (domain `com.anthropic.claudecode`, or `/Library/Application Support/ClaudeCode/managed-settings.json`). Claude Code then refuses a login from another organization. See [Restrict login to your organization](https://code.claude.com/docs/en/authentication#restrict-login-to-your-organization).
- **Codex:** set the requirements `allowed_login_methods` and `allowed_chatgpt_workspaces` (domain `com.openai.codex`, key `requirements_toml_base64`, or the system `requirements.toml`). See [Managed configuration](https://developers.openai.com/codex/enterprise/managed-configuration).

## Checking a Mac

Run `watchtower policy show` for the effective policy in plain words, or `watchtower policy show --json` for scripts (keys `managed`, `domain`, `keys`, `reserved_not_enforced`, `errors`). In the app, the same list is under **Settings → System → Privacy → Organization policy**. `watchtower policy keys` lists every key with its type, default and effect (`--json` for scripts).

## Related

- [Managed by your organization](../concepts/managed-by-your-organization.md)
- [Privacy](../concepts/privacy.md)
- [Command line](cli.md)

For developers: [docs/features/mdm-policy.md](../../features/mdm-policy.md)
