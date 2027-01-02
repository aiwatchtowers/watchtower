# Background AI consent

Watchtower runs AI on its own only after the owner says yes once. Background means started by a timer, a sync cycle or an event, not by the owner's own gesture. While background AI is paused, sync and every gesture keep running; only background model work waits.

Spec: [`2026-11-17-background-ai-consent-design.md`](../superpowers/specs/2026-11-17-background-ai-consent-design.md). Contracts: BGAI-01..03 in [`docs/inventory/background-ai.md`](../inventory/background-ai.md), POLICY-01/02/03 in [`policy.md`](../inventory/policy.md), AUTO-10 in [`automations.md`](../inventory/automations.md). User guide: [settings](../guide/reference/settings.md) (Background AI), [features on and off](../guide/concepts/features-on-and-off.md) (paused vs off), [CLI](../guide/reference/cli.md) (`ai background`), [organization policy](../guide/reference/organization-policy.md) (`AllowBackgroundAI`).

## The answer and the effective state

- **Owner answer:** `config.yaml` `ai.background_runs: allowed | paused`. Absent means not answered; any other value reads as absent (logged once). It is per Mac user, not per workspace. No consent date is stored and there is no telemetry; `watchtower.log` is the only trace.
- **Policy:** the forced MDM key `AllowBackgroundAI` (`policy.Keyset.AllowBackgroundAI *bool`, Swift `ManagedPolicy.allowBackgroundAI`). `true` stands in for an owner who has not answered (no prompt) and never overrides the owner's `paused`. `false`, or a wrong type (POLICY-01), means paused, switch locked, `allow` refused before writing. It is a policy key that grants rather than restricts; POLICY-03 carries the exception.
- **Resolver, one per language:** Go `aiconsent.Resolve(answer, policy) State`, Swift `BackgroundAIConsent.resolve(answer:policy:)` (WatchtowerCore). `State` has effective (`allowed|paused`), reason (`unanswered|owner|organization`), `prompt` and `locked`. The full table is the shared fixture `internal/aiconsent/testdata/consent_cases.json` (BGAI-03: `TestBGAI03_SharedFixture`, `BackgroundAIConsentTests.testSharedFixture`).
- **Go reading** (`internal/aiconsent`, a leaf package): `Current()` stats `config.yaml` on each call and parses it again only when its mtime or mode changed. The policy comes through `policy.Current()` (30 s cache). No config path, a file that cannot be read or parsed, or an ambiguous key case means paused (fail closed). `cmd/root.go` wires `SetConfigPath` for every process.
- **Swift reading:** `ConfigService` reads `ai.background_runs` (keys folded as Go's `lookupFold`) and never writes it from `save()`. When `config.yaml` is gone, `save()` writes the last reload's snapshot without the key: a missing file means not answered, as Go reads it. `AppState.backgroundAI` resolves it with `ManagedPolicyCenter`'s value, observed.
- **Swift refresh:** `BackgroundAIConsentRefresher` reads the answer again when the app becomes active (the policy's trigger too) and after the Desktop's own CLI call; there is no file watcher. An unreadable `config.yaml` reads as paused and sets `AppState.backgroundAIConfigUnreadable`.

## Writers

| Data | Writer | Readers |
|---|---|---|
| `ai.background_runs` | `watchtower ai background allow\|pause` only (`cmd/ai_background.go`, through `setConfigKey`); `config set ai.background_runs …` is refused and writes nothing | `aiconsent.Current()`, `ConfigService` (read only), `ai background status`, `watchtower status` |
| `AllowBackgroundAI` | the organization's profile | `policy.Current()`, `ManagedPolicyCenter` |
| `automation_runs` cancelled rows | the executor's claim check (`db.CancelQueuedBackgroundPaused`) | Automations tab, `automations runs` |
| `last_scheduled_for` | the scheduler (compare and swap) | the scheduler |

### The config lock

Every writer of `config.yaml`, in both languages, reads the file again and writes it inside one exclusive `flock(2)` on `<config.yaml>.lock`. Each writer changes only its own keys, so a Desktop `save()` with a stale snapshot cannot drop the answer.

- **Go:** `config.WithWriteLock(path, func(*config.WriteLock) error)`. The token has no exported constructor and the low-level writers require it, so a write outside the lock does not compile. Go blocks until it gets the lock.
- **Swift:** `ConfigFileLock.withLock` and `ConfigFileWriter.writeConfigFile` (atomic temp file and rename, `0600`). It runs on the main actor, so it tries `LOCK_NB` for about 2 s and then returns a busy error that can be retried.
- **Viper-based Go writers** go through `writeConfigAtomic`. It reads the raw file again under the lock and refuses a file that holds `ai` or `ai.background_runs` twice in different case (`aiconsent.ErrAmbiguousConfig`, `aiconsent.CheckUnambiguous`), instead of saving the value Viper folded.
- The lock is not re-entrant: a nested `WithWriteLock` in one process returns `config.ErrWriteLockHeld` at once. Writers in one process are not queued.
- Readers take no lock. The one exception is the local-only marker, which a read writes when it is missing (`config.KeepLocalOnlyMarker`, Desktop `LocalOnlyMarker.keep`). Both take the lock only if it is free (`ConfigFileLock.ifFree` on the Desktop) and read the file again under it. While a writer holds the lock they do nothing; the next read tries again.
- Guards: `TestConfigWriters_OnlyThroughWriteLock` (Go AST), `ConfigWritersTests.testOnlyConfigFileWriterWritesConfig` (Swift scan).

## Origin: who started a model call

Every model call is `owner` or `background`. The ctx decides first, then the process default.

- **`aiconsent.WithOwnerStarted(ctx)`** means owner: `manual`, `button`, `dry_run` and `reply` runs of the executor, the reaction poll, the daemon-hosted chat title, and the hub's title of a session that the phone started without a target (`daemonSessionTitle`).
- **`aiconsent.WithAdmitted(ctx, unit)`** means background and admitted: a cycle phase (`phase:<name>`), a claimed run, a reviewer relaunch.
- **Process default** (`aiconsent.InitProcess`, `cmd/root.go`): `sync --daemon` is background; `WATCHTOWER_AI_ORIGIN=background` is background, and with `WATCHTOWER_AI_ADMITTED=<unit>` admitted. Under `WATCHTOWER_AUTOMATION_RUN_ID` the run's trigger decides (`aiconsent.BackgroundTrigger`: `schedule`, `catch_up`, `event`, `sync`), read once at start; a failed lookup is background. Everything else is owner.

`aiconsent.Check(ctx)` refuses a background call that is not admitted, while the state is not `allowed`, with `aiconsent.ErrPaused` ("Background AI is paused"). It runs in every process, in the leaves: `policyCheckedGenerator` and `policyCheckedProvider` (`cmd/provider_policy.go`), the tool-route provider, the one-off and REPL clients, the `agentloop` runner and the `agent()` CLI runner.

Callers treat `ErrPaused` as a skip: no `error` row, no "Didn't work yet", no spent attempt (`trackedPipelineRun`, the morning brief, the Jira board refresh).

### Child processes

- A background unit's child gets `aiconsent.ChildEnv(ctx)` (origin and admitted unit): `LaunchSpecReview` from the sweep, the `agent()` children and their `mcp --surface automation` server (codex's `env_vars` names both variables), and the environment of `shell()`.
- **A session that an automation run starts** carries its run's origin (`sessionstart.Mode.OriginEnv` through `originEnv`; Swift `TerminalSession.agentOriginEnvironment` when the Desktop relaunches it). A background trigger's run was claimed under consent, so its agent is admitted as `run:<id>` and finishes after a pause. The session of an owner-triggered run carries none: the run marker reads owner. `TestBGAI01_RunSessionsCarryTheirOrigin` pins every run `Mode`.
- **The chat engine's turn children** (`execStart`, `listenStart`) use `aiconsent.OwnerEnv(os.Environ())`. Each serves one owner request, so the owner's chat works while paused although the daemon hosts the engine. No root ctx is ever marked owner.

### The provider the owner agreed to

The consent text names the provider's own plan from the registry (`Subscription`). For Antigravity it names the Google account or API key set up in Antigravity CLI, whose limits or bill the runs count toward. When Antigravity (`agy`) cannot be kept apart from the owner's own settings, the call fails with "Antigravity can't run background tasks on this Mac" and no other provider runs in its place (`TestBackgroundAI_NoSilentFallbackForAgy`).

## Where the pause is enforced

- **Daemon cycle:** `(*Daemon).aiPhase(ctx, name, fn)` (`internal/daemon/ai_consent.go`) reads `consentNow()` before each AI phase and returns before the phase's own checks, lock or `pipeline_runs` row. It covers digests, media, waiting recaps, stream digests, memory, next step, history backfill, the coach's weekly proposing pass, Watchman's learning, profile and backtest, and the legacy fallbacks of the morning brief, the idea finder and the custom-track scan. Track my threads and people cards read consent once, when their parallel group starts.
- **Not held in the cycle:** the fetch section, the reaction poll, the event flush, the coach's daily commit check (`phaseCoachCommits`, git and the database only) and every other mechanical phase. History backfill holds whole: no fetch, no row change, no strike. Memory does not wait for a paused backfill. The paused line (`aiconsent.LogLine`) is logged once per state change.
- **Built-ins at their slot:** `builtin.Runner.RunSlot` executes a queued Run Now first (`TakeQueuedBuiltinRun`, an owner gesture), then skips an AI built-in as `SkippedPaused` before its gate and row, and checks again after the gate read. Watch slots do the same. Mechanical built-ins (Waiting for me, Needs approval) run.
- **Scheduler:** once per tick, the due time of a runnable AI `schedule` automation moves `last_scheduled_for` forward and inserts nothing. Allowing again therefore never catches up a paused window (AUTO-10).
- **Bus:** `Begin` leaves AI recipes out of the cycle's subscribers while paused.
- **Executor:** `heldForConsent` runs before a claim. A queued `schedule`, `catch_up`, `event` or `sync` run of an AI recipe ends with status and `error_kind` `cancelled` and error `Background AI is paused`. A ctx that the owner started is never held, whatever the trigger: a reaction command queues a `sync` run, and it runs.
- **Spec review:** the sweep holds queued rows while paused (no relaunch, `attempt` unchanged); `runSpecReviewRun` calls `aiconsent.Check` before it claims. The first launch from the owner's session is owner work. See [spec-review.md](spec-review.md).
- **Agent-bus wakes:** the deliverer (`internal/sessionmsg/delivery`, its `Consent` reader) holds the wake of a stopped session: no launch, no `session_wakes` row, no charge. The message stays queued with the reason "Background AI is paused". Consent is read again under the session's reopen lock. The woken agent runs admitted as `wake:<wake id>`, so it finishes after a pause. See [agent-bus.md](agent-bus.md).
- **Jira board auto-refresh** is background and gated; a typed `jira boards analyze` is not.
- **Never gated:** the plan-limit read and the Codex rate-limit read (`TestPlanUsagePoller_NotGatedByConsent`), sync, and every owner gesture.

A unit that was admitted before the owner paused finishes within its budget; the next one does not start.

### Which recipes are AI

`automations.PermissionsUseAI` / `AutomationUsesAI`, Swift twin `AutomationAIUse.usesAI`: `llm:*`, `agent:run`, `session:start`, `track:scan`, or `builtin:<p>` where `automations.PrimitiveUsesAI[p]`. An undecodable `permissions_json` is AI in Go (fail closed).

The shared fixture is `internal/automations/testdata/uses_ai_cases.json` (`TestManifest_UsesAISharedFixture`, `AutomationAIUseTests.testSharedFixture`). `TestManifest_UsesAIFixtureCoversEveryPrimitive` needs a row per primitive, `TestBuiltin_EveryPrimitiveDeclaresAI` a declaration per primitive.

## Desktop

### The consent screen

`BackgroundAIConsentView` over `BackgroundAIConsentModel`, strings in `BackgroundAIConsentCopy` (both in Core; the phone's strings are in the Kit's own `BackgroundAIConsentCopy`). Allow runs `ai background allow --yes`; Not now runs `ai background pause`. It has two hosts: onboarding's `aiConsent` step (`BackgroundAIConsentStep`, see [onboarding-v2.md](onboarding-v2.md)) and the upgrade sheet.

- **What it discloses** (agent, reserve, poll interval, backfill days) is read from `config.yaml` as saved (`BackgroundAIConsentSetup.read`), never from Settings' edit buffer. Keys match in any case, as Go reads them; a key set twice in different case shows the config error.
- **The agent's name, plan and usage-limit lines** come from the provider catalog (`subscription` in `ai models --json`, the registry's `providers.Subscription`). `internal/aiconsent/testdata/consent_text.json` pins them to the CLI's text.
- **Every entry waits for one catalog read** when none has finished. A read that fails offers Try again ("Watchtower can't read your AI providers") instead of a disclosure without those lines.
- **A re-entry makes its own catalog read** each time the sheet opens, after any read in flight, so the reserve pair follows the config as saved then. It is dropped once background AI is allowed.
- **The reserve is over-disclosed on purpose.** A saved reserve that the preferred provider does not pair with is left out only when that re-entry read worked and the config's bytes were the same before and after it. Onboarding, the upgrade sheet and the Settings pause list a saved reserve even when it may not pair. Never hide a reserve that Go can route to.

### The upgrade sheet and re-entry

- `BackgroundAIConsentPresenter` on `MainNavigationView`, state in `BackgroundAIConsentSheet` (Core). It shows once per launch while `onboarding_done = 1` and `prompt`. It waits for the What's New pass to settle (`UpdateService.isWhatsNewSettled`) and for the release-notes window to close. It has no close button and ignores Esc.
- A re-entry only brings a sheet on screen to the front. A sheet that was wanted but never mounted is asked for again with a model rebuilt from the saved file. An unreadable `config.yaml` shows the alert "Watchtower can't read config.yaml" instead of the sheet.
- `AppState.presentBackgroundAIConsent()` is the one entry for Settings' switch (on), Home's card, the empty states and the Automations notice. Switching off in Settings runs `pause` directly (`BackgroundAISettingsModel`); a failed pause says so and that background AI is still on.

### Where the state shows

- **Settings → System → AI → Background AI:** `BackgroundAISettingsSection` in `ProviderSettings`, captions from `BackgroundAISettingsPresentation` (the caption's agent is `ConfigService.savedAIProvider`).
- **Readiness, Home, empty states:** `Readiness.backgroundAIPaused(managed:)` for features with `ReadinessFeature.usesBackgroundAI`; Home's `HomeBackgroundAICard` above Getting ready. See [first-run.md](first-run.md).
- **Automations:** `AutomationsBackgroundAINotice` and the row chip **Waiting** (`AutomationRowPresentation.isHeld`: runnable, trigger `schedule|event|sync`, AI). See [automations.md](automations.md).
- **Phone:** the heartbeat's optional `background_ai` key (`allowed|paused|organization`, see [go-hub-publishing.md](go-hub-publishing.md)) drives one line at the top of the phone's Inbox. The phone cannot allow.

### Model launches carry an origin

Model commands launch only through `CLIRunnerProtocol.runModel(args:origin:…)` (`CLIOrigin.owner|background`, no default). Every generic `CLIRunner` entry refuses a final argv that matches the model-command list, however it was built. `TerminalTitleService` takes the origin from the session: owner, unless a background automation run started it. Guards: `DesktopModelLaunchSitesTests` (every Process launch of the CLI is listed with a reason, no stale entries, model-argv literals only beside `runModel`) and `ModelCommandsTests`.

## The model-command list

`internal/aiconsent/testdata/model_commands.json` lists every CLI command path that can call a model. `TestModelCommands_ExistInCLI` keeps each path real and `TestModelCommands_JSONIsSorted` its order.

The Desktop's `ModelCommands.paths` is a compiled Swift literal, because Core has no resource bundle in the packaged app. `ModelCommandsTests.testBundledListMatchesGoFixture` checks it byte for byte against the JSON. `ModelCommands.globalValueFlags` must name every root persistent flag that takes a value (`testGlobalValueFlagsMatchTheGoRoot`).

## Adding something that calls a model

- **A new CLI command** goes into `model_commands.json` and the Swift `ModelCommands.paths` literal in the same change. Nothing finds the command for you: `TestModelCommands_ExistInCLI` only checks that the listed paths exist.
- **A new in-daemon path that serves the owner** (a hub or chat-engine callback, a handler) marks that request's ctx `aiconsent.WithOwnerStarted`; never mark a root ctx. Unmarked, it stays background and is refused while paused.
- **A new background unit** gates where it starts (`aiPhase`, or a consent reader read before its row), admits its ctx (`WithAdmitted`) and gives every child `aiconsent.ChildEnv(ctx)`. `TestBGAI01_EveryDaemonSpawnSetsOrigin` walks `internal/daemon`, `internal/automations`, `internal/chatengine`, `internal/hub` and the launchers in `cmd`.
- **A new component with a consent reader** defaults to `aiconsent.Current` when nil, never to "not gated". Test packages that build gated components call `aiconsenttest.AllowByDefault()` in `TestMain`.
- **A new built-in primitive** declares `automations.PrimitiveUsesAI` and gets a row in `uses_ai_cases.json`.

## CLI

- `watchtower ai background status [--json]`: keys `effective`, `reason`, `answer` (`allowed|paused|""`), `policy` (`true|false|null`). It reads config and policy only, no database.
- `watchtower ai background allow [--yes]`: refused under policy `false` before anything else. Without `--yes` it needs a terminal, prints the consent text and asks; no changes nothing. It writes `allowed` (and creates a missing `config.yaml`), then sends the daemon `SIGUSR1` best effort: a failure is a stderr line and the write stands.
- `watchtower ai background pause`: writes `paused`; never refused.
- `watchtower status` prints one Background AI line with the state and its reason.
- A daemon run without the Desktop is paused until `allow`; its log says how.

## Limits

- **Started units finish.** Up to one run's budget, one running phase or one launched reviewer can still spend after a pause.
- **Policy cache.** A profile change applies within the 30 s cache of `policy.Current()`.
- **Mixed versions.** A daemon too old to know the key keeps running AI until it restarts; the Desktop restarts it after an upgrade.
- **Tray-only launch.** The upgrade sheet lives on the main window, so it appears when that window next opens.
- **The Antigravity reason** is in the failed run; Settings → Background AI shows only the consent state.
- **Phone wording on a headless server.** The phone's paused line says "on your Mac" also when the hub runs on a headless server; another text needs new copy from the owner.
- **Automation terminal titles.** A session's AI title is background only for a `schedule`, `event`, `sync` or `catch_up` run (`TerminalSession.isBackgroundRunSession`, the trigger joined by `TerminalSessionQueries.sessionColumns`). `terminal_sessions.automation_run_id` becomes NULL when its run row is deleted; a session titled after that reads as the owner's and is titled while paused. A fix needs a launch-origin column. A title refused while paused is not a spent attempt.
- **Undecodable `permissions_json`.** Go reads it as AI and holds the run; Swift decodes it to `[]`, so the row shows no **Waiting** chip.
- **Stale unreadable flag.** The retry of an unmounted sheet trusts the cached `configUnreadable`; a file repaired in between shows a stale alert until the app is next activated.
- **Spawn checker.** `TestBGAI01_EveryDaemonSpawnSetsOrigin` matches `ProcAttr` evidence by name across blocks, so a rare unmarked spawn that shares a name could pass. The per-call `Check` still refuses it.
- **Callback checker.** `TestBGAI02_HostedCallbacksNameTheirOrigin` inspects func literals handed to the hub or chat engine only, not a named func, method value or constructor result. A missed one is refused while paused.
- **Track my threads.** Its "no row while paused" test proves nothing alone (the gate also needs digests and an owner); the morning brief and the idea finder prove the runner's shared check before it queues.
- **Key folding.** Go and Viper may fold a hand-written non-ASCII duplicate of the key differently (config keys are ASCII).
- **A dry run started inside an admitted background run** (by its `agent()` child) has the `dry_run` trigger, so its calls get owner origin.
