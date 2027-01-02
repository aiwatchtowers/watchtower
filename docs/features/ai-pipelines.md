# AI pipelines

What the features that call a model have in common: the path of a call, the choice of a model, the prompts, and the digest chain that several features stand on. Each feature's own rules are in its note; when the daemon runs each one is in [daemon-cycle.md](daemon-cycle.md).

To add a prompt or a pipeline, follow the skills `.claude/skills/add-ai-prompt` and `.claude/skills/add-pipeline`. This note says how it works, they say what to do.

## The pipelines

| Package | Makes | Reads |
|---|---|---|
| `internal/digest` | Channel digests, the daily rollup, summaries of a period | Slack messages; then its own digests |
| `internal/tracks` | Tracks: what waits on the owner or on somebody else | Channel digests |
| `internal/guide` | People cards and the team summary | Situations from the digests, message statistics |
| `internal/customtracks` | Events of the owner's own tracks | Digests, tracks and Inbox items |
| `internal/briefing` | The morning briefing | Digests, tracks, people cards, calendar, Inbox, targets, workbenches, Jira, memory |
| `internal/dayplan` | The plan of the day | Targets, calendar, briefing, people cards, memory |
| `internal/ideas` | Stream digests of mail, Jira and Linear; ideas and decisions | Mail, Jira, Linear, channel digests, chats, transcripts |
| `internal/memory` | The memory vault | Slack messages, and the other sources that are switched on for it |
| `internal/catchup` | The catch-up page | Digests, stream digests, tracks, Inbox, targets, meetings and decisions in its window |
| `internal/meeting` | Meeting prep, notes, chapters, recap, follow-ups | Calendar, transcripts; the prep also people cards, tracks, targets, Inbox, Jira and memory |
| `internal/media` | Descriptions of images | Images from messages |
| `internal/targets` | Target extraction, links, the next step | Targets and their context |
| `internal/reactioncmd` | The answer to a reaction command | The message and its thread |
| `internal/reviewai` | The AI review of a branch | The diff and its files |
| `internal/watchman`, `internal/coach` | Learning, goals and judging; edits to the owner's agent setup | Agent sessions and files |

The Inbox is not in the list: it finds its items by rules, without a model ([inbox-core.md](inbox-core.md)).

Chats, `watchtower ask` and workbench sessions are not pipelines. They use `ai.Provider` or an agent, not the generator below ([unified-chat.md](unified-chat.md)).

## The path of a call

Every pipeline gets a `digest.Generator` and does not know the provider:

```go
Generate(ctx, systemPrompt, userMessage, sessionID string) (string, *Usage, string, error)
```

`cmd/generator.go` builds it for every pipeline but the coach and Watchman, from the inside out:

1. **The provider's client**, from `transport.For(provider)` (`internal/providers/transport`). Claude, Codex, Ollama and the other harnesses each have one ([adding-a-harness.md](adding-a-harness.md)).
2. **The policy and consent check** (`checkedGenerator`): a provider that the organization forbids is refused, and so is a background call while background AI is paused ([mdm-policy.md](mdm-policy.md), [background-ai-consent.md](background-ai-consent.md)).
3. **A time limit** of 10 minutes (`digest.DaemonAICallTimeout`), so that a hung process cannot stop the daemon's cycle.
4. **The pool** of `ai.workers` (5) calls at once, which also writes `sessions.log`.
5. **Quota routing**: a call goes to the reserve provider when the first one is out of quota ([provider-fallback.md](provider-fallback.md)).
6. **On This Mac Only**: a call that may hold raw text of a ticked source goes to the local model. When that is not available the call waits, or goes to the cloud if the owner chose so ([local-only-raw-data.md](local-only-raw-data.md)).

| Constructor | For | Differs by |
|---|---|---|
| `cliPooledGenerator` | The daemon and the commands that run a pipeline | All of the above |
| `cliBoundedGenerator` | Memory, automations, the AI review of a branch, the spec review | No pool |
| `cliGenerator` | A single call from a command | No pool, and no time limit unless quota routing is on (then 10 minutes): the user can stop it |

The coach and Watchman build their own in the daemon (`coachGeneratorFactory`, `internal/daemon/coach.go`): the time limit, quota routing and the pool (not for Watchman's twin), but no `sessions.log` and no On This Mac Only layer, because their calls read no Slack, mail or transcript text directly (the coach's hold the owner's own lines to agents and chats). Policy is checked when the generator is built and consent by the phase, not at each call.

Every call is counted in the ledger ([llm-usage-ledger.md](llm-usage-ledger.md)). Calls are independent: no pipeline continues a provider's session.

## Which model

A call carries a tag: `digest.WithSource(ctx, "digest.channel_batch")`. `digest.TierForSource` (`internal/digest/models.go`) maps the tag to a tier, **light** or **strong**. The registry turns the tier into a model of the chosen provider ([model-provider-registry.md](model-provider-registry.md)).

- Light is for bounded work: sorting, short summaries, filling a fixed shape. Strong is for synthesis and judgement.
- **A tag that the table does not name is strong.** So is a call without a tag.

## Prompts

- **Where.** `internal/prompts`: an id, a default text (`Defaults`) and its version (`DefaultVersions`).
- **Lookup.** `prompts.Resolve(store, id, role)` takes the owner's row for the role, then the row for the id, then the default. A failed read falls back to the default, with an error to log.
- **Wiring.** Code that builds a pipeline must call its `SetPromptStore`. Without the store a pipeline reads only the defaults and ignores the owner's edits, with no error. `TestPromptStoreWiring_EveryPipelineConstructionIsWired` (`cmd/prompt_store_scan_test.go`) scans for a missing call.
- **Upgrades.** At seeding a newer default replaces a stored text, unless the owner changed it (`Customized`). `prompts reset` brings the default back.
- **Additions.** Lines of the agent coach that the owner approved are appended to whatever was found. The text itself is not changed, so default upgrades still arrive. Prompts of `MovedToBuiltin` and the three custom-track prompts take none (`TakesAdditions`).
- **Moved texts.** Some prompts belong to a built-in automation now, and are edited there (`MovedToBuiltin`).
- **Language.** `prompts.Directive` sets the reply language to `digest.language` (English by default). Without it a model answers in the language of its input. Chats use `ChatDirective`: the language of the owner's last message.
- **Caching.** `digest.SplitPromptAtData` puts the instructions in the system prompt and the data in the user message, so a provider can cache the first part.

## Text from other people

Messages, mail and names are data, not instructions, and a model's own output is the same once it is fed to the next model. Text that goes into a prompt passes a cleaner such as `sanitizePromptValue`, which removes line breaks from names and breaks up `===` and `---`, so that text cannot imitate a section of the prompt. Replies are parsed into a fixed shape, and what a model cites is checked: a digest drops references to messages that it was not given (`blankInventedMessageRefs`).

## The digest chain

Messages are read once, by the channel digests. So the amount of messages is paid for once. Tracks, custom tracks, the rollup and people cards need the digests and do not run with digests off. The briefing only uses them: it can still be made from targets, tracks, Inbox items, workbenches and automation outputs.

**What goes into a digest**

- Each channel has its own window: from the end of its last digest, or from the last message considered, whichever is later. The window has no maximum length, on purpose: a channel that was silent for weeks gets a window of weeks, because a cap would drop its undigested messages. A channel that was never digested starts `sync.initial_history_days` back. After digests are turned on again no window starts before that moment (FEAT-03).
- Muted channels and one-to-one messages are left out, and so are channels where nothing but bots wrote. A channel digested less than 30 minutes ago waits until it has `digest.min_messages` (10) new messages. Where bots wrote 90 % or more, only the people's messages are kept, with their threads and the three messages before and after each.
- One run reads at most 500 messages of a channel (`db.DefaultTimeRangeLimit`), oldest first. The rest follows in the next run, so nothing is dropped.
- Each message is cut at 500 characters.

**How channels are grouped.** Above 200 messages a channel goes alone. From 30 to 200 they go together, up to `digest.batch_max_channels` (20). Below 30 up to three times as many go together. A group holds at most `digest.batch_max_messages` (1500), and a run makes at most 25 calls. The groups with the most messages go first; the rest waits for the next run.

**What a digest remembers.** With each digest the model returns a running summary, and the next digest of the channel gets it. After 7 days it is marked as outdated, after 30 days it is not used. A channel with fewer than 30 messages to digest does not get it, because it would outweigh them. `watchtower digest reset-context [channel]` clears it, for one channel or for all.

**One run at a time.** `digest.lock` covers the channel digests and the rollup. A second run skips.

**The daily rollup** is made for the UTC day and made again only when a channel digest is newer than it. With fewer than two channel digests there is none.

**People cards** cover 7 days: the owner and the people the owner works with directly, with at least 3 messages each. They go in groups of up to 10, those with more material in groups of up to 5. Without a known owner no card is made ([owner-identity.md](owner-identity.md)).

## When a call fails

- A failed group keeps its channels due; the next run takes them again. The other groups are not affected.
- A provider out of quota, paused AI and a wait for the local model are not failures of the work: nothing is marked as done. Which of them spend an attempt of the daemon differs by phase ([daemon-cycle.md](daemon-cycle.md#how-often-the-slow-phases-run)).
- A channel that the *local* model cannot do is tried in smaller pieces, and after the third failure that piece is passed over (`internal/digest/local_limit.go`).

## Limits

- The thresholds of the groups, the 25 calls and the 30 minutes are constants in `internal/config/defaults.go`, not settings.
- A digest is as good as the cut: what stands after the 500th character of a message does not reach any feature of the chain. Search and memory read the messages themselves.
