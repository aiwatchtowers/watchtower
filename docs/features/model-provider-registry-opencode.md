# OpenCode as a provider

Part of [model-provider-registry.md](model-provider-registry.md). The row, capabilities and clients come from the module `internal/harness/opencode`. The harness as a whole, sessions included, is in [opencode-harness.md](opencode-harness.md), and the transport mechanism in [adding-a-harness.md](adding-a-harness.md).

## Models and calls

- **No default models.** With an empty model OpenCode picks one of the signed-in providers' models. A default in the owner's `opencode.json` does not count, and OpenCode's own free models are refused unless the owner names one (`modelRefusal`).
- **An empty tier is OpenCode's own choice**, also when the other tier is pinned (`TestOpenCodeAgent_LightTierIsNotTheStrongModel`). `ai models` prints "(provider default)", and Test Connection runs without `--model`.
- **One environment per call.** `--version`, the sign-in check and the session all run with that call's environment and private config folder (`withBase`, `callEnv`), so a scrubbed call never counts a key it will not have. An `agent()` child also gets an absolute `XDG_DATA_HOME`, where the sign-in is. A variable set only in the shell profile is not seen (`TestOpenCodeCall_EverySubprocessHasItsEnvironment`). A positive sign-in check is remembered until the owner's provider definitions change; a negative one never is (`signIn`).
- **`ai test --cli-path`** runs that file or fails; a module provider never falls back to the finder (`TestOpenCodeAITest_RunsTheGivenPath`).
- **Never a reserve:** `quota` is false, because OpenCode has no plan windows or numbers.
- **No chat gate:** OpenCode does not ask before every tool under a wildcard `ask`, so the gated config denies all but a list (`gatedActions`), and no caller wires it.
- **A refused tool or a failed isolation** is a `capability` failure: no fallback, no retry. The chat shows the reason `required_capability_missing`. Watchman tries once more, then parks the item for the owner.
- **Folders** are read through Watchtower's own folder tools. Such a turn has no write tools and no Quick Connections.

### The chat keeps one process

`chat.NewTurnBackend` turns `KeepSession` on, sends only the new message to a warm conversation, and hands over the saved chat each turn (`SetReplay`). The client uses that only when it must start a new session: the first turn, a dead process, other tools or another environment. The backend closes the process on every exit, on a provider or model switch, a failed start, Cancel and Close. Other clients live for one call. Tests: `TestOpenCodeChatBackend_KeepsOneProcess`, `internal/chat/turn_backend_test.go`.

### The turn cap of `agent()`

ACP does not name turns, so `acpkit.TurnLimit` counts them from the stream. A new message id is a new turn, and a tool belongs to the turn that announced it, however late it runs. A tool announced behind a returned one, with no new id since, starts a turn. `usage_update` is not a turn (`TestOpenCodeMaxTurns_UsageIsNoTurn`).

**Limit:** when the tools of one message are announced one by one, each after the last returned, each counts as a turn, so such a run can stop early. Turns without a message id are not counted while a tool has not returned; `budget.minutes` still ends the run. Tests: `TestOpenCodeAgent_StopsAtTheSameCap`, `TestOpenCodeMaxTurns_ManyToolsOfOneMessage`, `TestOpenCodeTurnLimit`.

## The owner's own providers: definitions are copied, keys are not

The source is `opencode.json` and `opencode.jsonc` in the global folder (`ownerConfigDir`: `OPENCODE_CONFIG_DIR`, `XDG_CONFIG_HOME/opencode`, `~/.config/opencode`), never a project's file. `providercopy.go` is an allowlist:

| Field (`provider` and `providers`) | Rule |
|---|---|
| `npm`, `package` (also of a model) | copied only when it is `@ai-sdk/…` or a documented `@opencode/ai/…`; another package, a version, a path or a `file:` URL refuses the provider |
| `api`, `baseURL`, `enterpriseUrl`, `instanceUrl`, `endpoint`, `url`, `HTTP-Referer` | a reference, or plain http(s) (a valid `{env:NAME}` inside is fine, any other text in braces is refused) without a user, query or fragment and with nothing that looks like a key |
| `options`, `settings`, `body`, `headers`, variants, at any depth and of a model too | numbers, yes/no and the texts `true`/`false` copied; other text must be a reference (`{env:NAME}`, `{file:path}`, also behind `Bearer`, `Basic` or `token`) or empty. Exceptions, when the text does not look like a key: `plainSettings` (region, order, effort, …) and `plainHeaders` (`X-Title`, `X-Team`, `Helicone-User-Id`, …), each with the documentation it comes from. Once a name says key (`saysKey`, by the words of the name: `subscriptionKey`, `clientPin`, `pat`, `sig`, `gateway_token`, but not `maxTokens`, `stop_token_ids`, `keyRotationDays` or `setCacheKey`), only references and yes/no are copied from there down |
| `env` | names only, checked as below |
| model ids, `family`, `type`, `status`, `canonical`, `limit`, `cost`, `modalities`, `capabilities`, `compatibility`, `discovery`, `interleaved` and the yes/no fields | copied when they are plain names, numbers or yes/no |
| `whitelist`, `blacklist` | copied as lists of model ids, so that a model the owner blocked stays blocked; an id that is not plain refuses the provider |
| `name`, `id`, `release_date`, `releaseDate`, `experimental`, `realtime` | left out, no reason to refuse |
| `identity` | refuses the provider |
| any other field | left out; with any text in it, refuses the provider |

**The cost of the allowlist:** harmless text in an option or header that Watchtower does not know refuses the provider, also one that is signed in and would work without its definition. The error says that the value *may* be a key, and gives both ways out: a reference, or removing the field. A harmless name that OpenCode's documentation shows belongs on the list.

### What a refusal does

- It stops only that provider, in every place that defines it. The model list leaves it out. A call for its model starts nothing and gets a typed error with the whole path to the field, never the value (a name that looks like a key is left out too): `model`, or `auth` for a variable that is not set or a key file that is not there, because OpenCode would take either for an empty key.
- An old `provider` entry that OpenCode no longer uses still refuses the provider. The error names the field, and removing the entry helps.
- **A config file that is broken, unreadable, over 4 MiB or changing under the reader** fails every call and the model list with `capability`: it may define the very gateway that the prompt must go through. Both files are read as of one moment (`readSnapshot`, three tries).

### Two sections, two files

Of one id in both sections of one file OpenCode uses only `providers`. When both files have it under `providers`, their models add up and the key of `opencode.jsonc` is used. Each form is copied as it is, into a file of its own name, and OpenCode joins them: `providers` wins over `provider`. `provider` in one file with `providers` in the other was never captured (`testdata/l1live` A7).

### Variables and key files

OpenCode would send a referenced value to the provider's server. So:

- **Refused names:** variables of the system, the loader, node, OpenCode, Watchtower and other agents' sign-ins (`ownEnv`, `ownEnvPrefixes`), `GH_TOKEN` and `COPILOT_*` among them. `ANTHROPIC_API_KEY`, `OPENAI_API_KEY` and `GITHUB_TOKEN` may be named; a gateway is set up that way.
- **Refused files**, after links are followed: everything on `chatsandbox.SecretPaths`' list, the sign-in folders of Codex, Claude, Copilot and Gemini and OpenCode's own data folder (also where this process's variables move them), and the `config.yaml` in use with its backup. So is a path with a vendor's key prefix in it, which is likely the key itself. A sign-in kept anywhere else is not recognised.
- The child already has this process's environment, so nothing is added. An automation's `agent()` child gets no key (AUTO-07); `{file:…}` or `opencode auth login` works there. `llm()` runs on the configured generator with the host's environment.
- **Redaction:** a named variable's value is removed from OpenCode's errors (`acpkit.Spec.Secrets`). When neither name nor text looks like a key, two things stay readable: a known setting (`us-east-1`), and an address's scheme, host and port. Its path, query and fragment are always hidden, an address with an `@` as a whole, and everything in a header. A key file is looked at, never read, so only a key-shaped text is redacted.

### Known limits

- A file caught empty during an in-place save defines nothing for that one call. A pipe put in place of the file between check and read is not guarded against.
- A secret under 6 characters is not redacted. A short key made of words, in a place that takes plain text, is not recognised.
- Folders of older definitions are not removed ([files-outside-db.md](files-outside-db.md)).
- A changed definition starts a kept chat's process anew at the next turn; a new key in the same `{file:…}` does not.

Tests: the `TestOpenCodeProviders` family, `TestOpenCodeKeyLike`, `TestOpenCodeSaysKey`.
