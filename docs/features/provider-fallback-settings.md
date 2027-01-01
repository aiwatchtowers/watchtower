# AI provider settings: paths, saves, checks

How the AI provider keys of `config.yaml` are read and written safely by Go and Swift, what the connection and limits checks prove, and how the running daemon takes a saved change. Overview: [provider-fallback.md](provider-fallback.md). For the user: [Settings](../guide/reference/settings.md).

## Agent paths

`agents.<id>.path` names an agent's CLI. `claude_path` and `codex_path` are the old spelling.

- **Reading.** The new key wins when present, also when it is an empty string. The old key is read only when the new one is absent.
- **Writing.** Every writer writes the new key: Settings, onboarding, and `config set claude_path|codex_path`, which prints the key it stored. No writer changes or removes an old key. `config set` refuses a file whose `agents` or `agents.<id>` is present and not a mapping; null counts as absent.
- **Migration.** `config.MigrateAgentPaths` runs once per daemon start, under the config write lock. It copies an old key into an absent new one and never overwrites, so an explicit write wins before or after it.
- **Shared nodes.** When a YAML merge key, alias or anchor is on the way to the key, the migration and onboarding write nothing (`config.ErrAgentPathsShared`): a literal `agents` map would hide the inherited one. The old key is still read.

## YAML that both sides read alike

Go reads the file with yaml.v3 and the Desktop with Yams, and they disagree on rare forms. Both Desktop writers (`ConfigService.writeLocked` and onboarding) therefore check the whole tree against one allowlist (`GoYAMLText`) before they build anything. Outside it the save is refused, names the key, and leaves the file as it was.

1. **Keys** are quoted scalars, or plain text that Yams reads as a string. Refused: a sequence or mapping as a key; plain null, boolean or number keys; keys with an explicit tag; and `!` or `!!str` keys whose text alone reads as another type.
2. **Scalar values** are untagged, `!!str` or `!!binary`. Any other explicit tag is refused, `!` too.
3. **`!!binary`** is decoded as strictly as Go does, never with Yams's lenient decoder. Bytes that are text are written as plain text, because Yams drops the tag and would leave the base64. Invalid base64, or bytes that are no Swift string, refuse the save unless the edit replaces that very value.
4. **A merge key** takes a mapping or an in-place sequence of mappings; an alias of a sequence is refused. Settings writes the merged values as Go reads them, own keys first.
5. **Sequences and mappings** are free, except `!!set`, `!!omap` and `!!pairs`, which Yams does not build. As the operand of a merge they are allowed.

**Background consent** (`ai.background_runs`) is read as Go's `aiconsent` reads it and fails closed. A file that yaml.v3 cannot decode shows background runs as paused. An `ai` mapping with a key that is no string to Go holds no answer. Only the value that Go would decode counts.

**Unclear paths.** A path key or `workbench.default_agent` present twice in different cases, or a path of bytes that are no text, is an error on that field. A save that edits such a path is refused; an unrelated save leaves the keys alone. An unreadable old key behind a set new one is shown as an error beside the path (`AgentPathConfig.unreadable`). `workbench.default_agent` matches in any case, as viper reads it.

Known gaps:

- Yams reads plain `on`, `off`, `yes`, `no` and `1:30` by YAML 1.1, so an unrelated save can change the type of such a value, and a plain `on:` key is refused.
- A `!!merge`-tagged key, a root `!!binary` key and a `! null` value are not read as yaml.v3 reads them.
- yaml.v3 refuses duplicate keys; the check does not.
- A save can write a quoted string as plain text that yaml.v3 reads as another type.

## What a Settings save writes

The save reads the file again under the config write lock.

- **Written only when edited since the load**: `ai.provider`, `ai.fallback.enabled`, `ai.fallback.provider`, all model tiers, and `agents.<id>.path`. Otherwise the value on disk stays, also one that another writer set later.
- **An absent `ai.provider`** is shown as the default and written only when the owner picks another.
- **An edited model tier** goes to the bucket of the provider the form showed, never to one that another writer switched to. The flat `ai.model` and `ai.models` keys take it only while that provider's values still live there.
- **`calendar.enabled` and `gmail.enabled`** are written when they differ from the last value read or saved. **`privacy.purge_revoked_data`** stays absent until the owner sets it. **`workbench.default_agent`** is skipped while the key is absent and the form holds the default.
- Every other field that the form shows is written from the form.
- **The fallback pair** is checked as staged, only when the save edits it. An invalid pair on disk reads as off, is never changed into another pair, and shows a warning with **Clear** (`ConfigServiceStaleReserveTests`).

Settings → System → AI edits the preferred provider and the other cloud provider's own models and path. Installing, checking or testing a CLI never turns the reserve on. Switching Claude and Codex keeps both buckets. Ollama turns the reserve off.

## Checks

- **Check connection** only looks for the executable. It runs no auth command and reads no credentials, so an installed CLI stays **Not verified**.
- **Test connection** sends one short request with the selected provider's strong model, from the form's unsaved values, without fallback. It may spend quota, and the row says so first. A provider whose CLI picks its own model (`AIModelCatalog.picksOwnModel`) is tested without `--model` and compared by provider only. Ollama gets one request per distinct tier model against the form's URL.
- **How it runs.** `ai test` uses the isolated batch leaf: no startup hooks, tools or shell snapshots. `--cli-path` is for this test only, and HTTP providers reject it. Real attempts write usage rows. Errors reach the Desktop as cleaned text with an `error_code`, never raw stderr.
- **Codex** gets a fresh nonce in its system prompt. An answer without it fails as `invalid_output`, so a broken system-prompt path fails the test. That message names its own next step, so `ProviderConnection.testFailureMessage` adds no general advice. Tools are not part of the probe; `scripts/check-codex-features.sh` with `--live` covers them.
- **Check again** under Saved provider limits reads the saved configuration, not the form. `ai routing-status` with `--check-again` is limited to once a minute for each scope (`manual_allowed` is false when throttled). It sends no prompt, takes no lease and never clears a block: only a real call proves recovery. Ollama has no cloud scope.
- `ai models`, `ai test` and `ai routing-status` skip the root command's schema upgrade, so a check never migrates a database or rewrites the file (`TestAIModelsCommandPreservesLegacySavedFile`).

## Applying a change without a restart

- **Generations.** Each sync cycle and automation run captures one immutable routing generation. A started job keeps its provider, models, paths and deadlines; later jobs take the published one. All generations share one worker pool, and a lower limit waits for running calls. Schedulers, journals and checkpoints do not change owner (`TestRoutingReloadLogicalJobsAndSDKKeepSnapshot`).
- **`GeneratorForContext`.** `digest.Preflight`, `RoutingEnabled` and `ImageCapable` inspect the generation that the job selected, so callers must pass the job's context, also through nested wrappers. Otherwise an old job would gain or lose durable receipts when the setting changes.
- **Acknowledgement.** After publishing, the daemon writes a sidecar beside its PID file, readable by the owner only. Readers require the daemon's confirmed kernel start identity. `ai routing-status` reports `saved_version`, `application` and `application_error`.
- **`saved_version`** includes the file's identity, mtime and size, so a late acknowledgement cannot confirm a save of A→B→A. It is not the routing revision.
- **A failed acknowledgement** does not roll jobs back. Settings says that the background configuration is unconfirmed and shows the last confirmed provider. Retry only reads the state again. If the daemon stops, the confirmation goes away.
- **A process-level provider pin** stays in effect and is reported as an apply error when it differs from the saved route.
- **Chats.** An idle session retires after its turn when the revision changes. A new automatic chat reads the latest preference.
- **Stale answers.** Connection, limits and apply are separate operations. A reload, a save, or a changed form or workspace drops answers that are still on the way. `--workspace` selects whose daemon is read; quota health is one for the installation.
