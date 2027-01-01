# On This Mac Only: local calls, waiting and sending

How a call for the local model runs, what makes work wait or spend an attempt, and when a call goes to the cloud because the model is missing. Which calls go local, the setting, and what chats and agents get: [local-only-raw-data.md](local-only-raw-data.md). Contracts: LOCAL-01 and LOCAL-02 in [local-only.md](../inventory/local-only.md).

## A local call, step by step

Reply shape → background consent → organization policy → battery → a button takes its place → load and check the model → lock → policy and battery again, and the model again when the lock was waited for → does the prompt fit → a last "still on this Mac?" check → send.

- **A call that goes to the cloud asks the setting again** before it is sent (`localonly.CheckLeaving` in `sendingGenerator`, the last step of every provider): after the wait for a worker, and before the reserve provider gets the prompt. When its source was ticked meanwhile, the guard decides once more: a text runs on this Mac or waits, an image waits. A one-off command with the reserve off (`cliGenerator`) has neither a pool nor a second provider, but its provider asks too.
- **On this Mac** means two things, checked again before every try (`internal/harness/ollama/local.go`): the address is a loopback address, and Ollama does not mark the model as a cloud model (a `remote_host` or `remote_model`, or a `:cloud` / `-cloud` name). The request uses no proxy, follows no redirect and is dropped unless its peer is on this Mac. The guard, the tool loop and `ai local` reach the server through the facet `internal/harness/localserver` (`Server`), which the Ollama module implements, so this feature adds no name of a harness outside its module (HARNESS-03).
- **Context.** The model must report at least 32,000 tokens. The prompt is estimated at three bytes a token with 8,000 kept for the reply, and is not sent when it does not fit: local servers may cut a long prompt without an error.
- **One at a time.** `ai-local.lock` in the data root (`~/.local/share/watchtower`) is shared by the daemon and the commands the app starts, of every workspace: the model is one for the whole Mac. A lock file that cannot be opened makes the work wait with a text of its own, not with "busy". A pressed button takes `ai-local-owner.lock` before its model loads, and background work starts nothing while it is held. The button waits at most 10 minutes, then fails with "The local model is busy".
- **Time.** 10 minutes from taking the lock, the second try included.

## Waiting and failing

**The server's trouble** (`localonly.Waiting`, a `digest.ProviderDeferred`) makes the work wait: no attempt is spent, the watermark stays, the next cycle tries again. The texts are the ones the settings screen shows. They are in `internal/localonly/wait.go`, and Go and Swift hold the same list (`internal/localonly/testdata/reason_texts.json`, `TestReasonTextsMatchTheDesktopList`). Two of them are easy to mix up:

- "The local model couldn't be loaded": the server has the model and answered that it cannot load it, or did not finish in 5 minutes.
- "Local server gives no valid answer": also a server that is gone, overloaded, refuses the call or lost the model during the load. Neither counts as missing.

**One item's trouble** (`localonly.ItemError`) must not hold up the rest: the text is too long, the model took too long, or its answer can't be used. A broken reply gets one second try at once, unless policy or battery stops it by then. After a timeout a one-word call tells whether the server is still there: if not, it is the server's trouble.

An action the owner pressed fails at once with the reason and queues nothing.

### Too long for the model

| Work | What happens |
|---|---|
| Batches | halved, down to one item; when an Idea Finder run ends in the middle, the next one starts with the smaller size (in memory only; a backfill of ideas does not share it) |
| A channel's digests (tracks) | split by topics; a topic that cannot be split spends an attempt of its digest |
| A channel's window (digests, memory) | cut at a whole second, the older half first; one run can write several digests for a channel |
| A mail thread (memory) | loses its older half until it fits |
| Ideas consolidation | a short registry, then fewer units; one unit alone also drops the older part of the registry, down to its newest quarter |
| Recap, chapters | given up: "This meeting is too long for the local model" |

### Attempts

- **Three attempts** for a channel's window or piece, a mail thread, an ideas unit and a reaction command, for local calls only. Then the item is passed and counted (MEM-04, IDEA-01, REACT-03). Pipelines with a limit of their own keep it; tracks count a digest the local model gave up on here too (`internal/tracks/local_limit.go`). Calls marked `LimitOnce` have nothing to skip.
- **Reactions.** The built-in cancels its run after 2 minutes, less than a call may take. So a run that ends that way while the model has the prompt counts as an attempt (`localonly.CutAsTimeout`). A stop, the model's load, and a call that first waited for the lock do not.

**Tracks** halve a batch down to one digest after a bad reply or a timeout too, before an attempt is spent:

- A run spends at most 25 calls on such halves (`maxHalvingCalls`).
- After three timeouts in a row (`maxTimeouts`) it asks about one digest alone, unless one is charged already, and stops if that times out too. The digests it did not get to keep their attempts and follow in the next run.
- The Track my threads built-in cancels its run after 15 minutes, which one timeout and a second call exceed. So a run cut off after a timeout makes the next one ask about one digest alone first (`cutRuns`, in memory), and its failure is counted at once.
- Digests read by a run that ended before its last batch, from outside or by a wait, are not read again.
- The other phases of the cycle (inbox, ideas, morning brief) wait for the tracks run: at most 15 minutes for the built-in, and about 45 for the legacy phase when every call of a local run times out. Slow calls that succeed have no common limit there, nor have the calls of a run that goes to the cloud: each batch that hangs costs up to 10 minutes.

### Plans while sending is open

Work that is sized or skipped for the local model asks the guard once per plan where its calls go (`digest.PlanFor`, over `PlanCall`): channel digests, the idea e-mail pass, each input of idea consolidation, mail in memory and a tracks run.

- **Planned for the cloud,** it has the usual portions and includes the items the local model gave up on. A tracks run then takes no lock and leaves `cutRuns` alone, so one that the built-in cuts off after 15 minutes starts over in the next cycle and sends its finished batches again.
- **The local model comes back before such a call is sent:** the call ends with "The local model is back. Try again." (`localonly.ModelBack`), a `Waiting` like the others. No attempt is spent, the watermark and the retry rows stay, and the next cycle plans anew.
- Places that only decide what to count or when to rest ask `StaysLocal`.

### What is recorded

Table `ai_local_state` has `waiting`, `failing` and `skipped` rows with ids and codes only. `ai_local_state`, `ai_local_outage` and `ai_local_sent` stay on their host (`HostLocal`).

- **A waiting row keeps why its last call did not run** (`reason`, `reason_at`; `localonly.NoteReason`). `ai local status` never loads the model, so when it finds nothing wrong and the newest reason is `model_not_loaded`, the line says "The local model couldn't be loaded" and since when.
- **The reason goes** from every waiting row noted before it when the local model answers (`localonly.NoteAnswer`), when `ai local test` passes, and on an `ai local set` with another model or server. The rows and their time stay, since that work still waits.
- **A `waiting` row goes** as soon as a call of its tag reaches the model. `failing`, `skipped` and `ai_local_sent` rows are deleted after 30 days (`phaseLocalState`).
- The settings screen shows how many items were skipped this week.

### Recaps, people cards, unticking

- **Recaps.** The app marks a recap as waiting before it calls. `phaseWaitingRecaps` makes waiting recaps, then chapters, for about 10 minutes of each cycle; if the recap waits, its chapters wait too. A recap the local model failed at is not repeated by itself; **Retry recap** runs it again. One that timed out locally rests for a day. A result is kept when the transcript was edited meanwhile, and dropped when the recording became private or was deleted.
- **Ideas behind a waiting recap.** Idea consolidation keeps its mark before that recording for at most 30 days (`waitingRecapWindow`, `internal/ideas/consolidate.go`); then it goes on without the meeting's ideas and logs it. A recap given up on holds nothing.
- **People cards.** Only a person the batch call had no card for gets a call of their own with raw messages (`people.reduce`). When it has to wait, the person gets a `waiting` row with the run's window (`internal/guide/waiting.go`) and the others keep their cards. The next cycles try only these people, with no cloud call. Neither the day's stamp nor the one after a history backfill is written before nobody waits; a new day runs for everyone again.
- **A people call that fails otherwise** drops that person if somebody else got a card in the run. If nobody did, they stay due and the run counts as failed.
- **Unticking.** Waiting work goes the usual way on the next cycle. When something waits, the app and `ai local set` ask first.

## Sending while the model is missing

With `when_unavailable: cloud` a call that would wait goes to Claude or Codex with its raw text, once the model has been missing for 30 minutes (`internal/localonly/{outage,send}.go`). The default waits.

**Missing** is one of two answers, found before any sending: nothing listens at the loopback address, or the server says that it has no such model: a valid model list does not have the name, and `/api/show` answers `model … not found` for it. The server knows a model by more names than it lists, so the list alone proves nothing. A model that the call itself has loaded does not count as missing when it is gone a moment later: the call waits. A slow or invalid answer, battery, a small context, a busy model, the policy, unreadable settings, an image, a prompt shortened for the local model and a `CloudOnly` refusal never send.

**All of these must hold** (`SendingAllowed`, `sendingOpen`):

- The switch is on, the source is ticked, the choice is `cloud`.
- The provider can take ticked data (`providers.TakesTicked`: Claude or Codex), by the settings file and by the environment.
- The policy allows the choice (`AllowCloudWhenLocalUnavailable`), local AI, and the main provider. An allowed reserve does not help: the router stops at a forbidden main provider.
- This computer is not an always-on host. A host link that can't be read counts as one.
- The outage is open: 30 minutes long, last seen at most 2 minutes ago, for the same server and model. Names of models are compared as Ollama does, whatever their case (`ollama.SameModel`).

**The count** (`OutageWatch`, daemon only) looks once a minute, also while sync is paused. Any other answer, more than 2 minutes between two looks (sleep), a start or an orderly stop of the daemon and every `ai local set` start it anew. Table `ai_local_outage` has one row: `since`, `seen`, `server`, `model`.

**The call** tries the local model first, takes `ai-local.lock`, and has 10 minutes in all from there, the wait for a pool worker and a try with the reserve included. Right before a provider gets the text, `cloudSend.check` reads the setting, the outage and the provider again and writes a row to `ai_local_sent`: time, tag, ticked sources, provider, outage, reason, no text. Without the row nothing is sent. The reserve's try has a row of its own. A provider the organization forbids by then ends such a call as a `Waiting` too, not with the policy error; so does a forbidden reserve when the main provider is out of quota. A row says that a call was about to be handed over, not that it succeeded.

**Who sends.** Every call that goes through the guard: background work, pressed buttons, waiting recaps, an automation's `llm()`. Consent to background AI is asked before, so paused background AI sends nothing in the background, while a button may still send. **Pause Sync** stops neither the count nor a button. Nothing changes for chats, agents, their tools and images.

**What the owner sees.** In Settings the orange line, the weekly number with its list, and the state line (`cloud_from`, `sending`); and one notification per outage (`account.local_sent`, [notifications.md](notifications.md)). The app looks every 30 s and names the sources ticked at that moment.

**Known limits:**

- The log line `local model: <tag> waits: …` is written when the check finds the model missing, so it can precede a call that is then sent. The list is what counts.
- Automation agents that hold all pool workers can keep a send, and with it the lock for the whole Mac, for up to 10 minutes.
- A terminal whose environment names another server or provider than the daemon's says "waits", though the daemon sends.
- If everything is unticked between the first row and the app's next look (30 s), there is no notification. The list still shows the calls.
- If the settings file is damaged in those 30 s, the notification names all three sources.
- Up to 5 s can pass between the look of `status` and a `set` that follows it.
- After a crash of the daemon an open outage stays good for up to 2 minutes.
- The count misses what comes and goes between two looks: an Ollama that answered for a moment, a hand edit of the file, a change of the provider and back. A clock step of less than 2 minutes counts as time.
