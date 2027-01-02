# Files outside the database

The database is encrypted, so everything Watchtower writes beside it is the readable copy. This note lists those files: what each holds, who writes it and when it goes. The rule behind it is: company content does not go to a file, a log or a temp file when it can go over a pipe or into the database.

- Contracts: FILES-01 and FILES-02 (planned) in [files.md](../inventory/files.md); how prompts reach a CLI is CHAT-04 in [chat.md](../inventory/chat.md).
- Spec: `docs/superpowers/specs/2026-10-25-files-outside-db-design.md`.
- Files that exist for the agent CLIs (OpenCode, Copilot, Antigravity; AI calls and terminal sessions): [files-outside-db-agents.md](files-outside-db-agents.md).

## Logs carry ids, never content (FILES-01)

- Log lines name things by id (`channel=<acct>:<id>`, `user=<acct>:<id>`, `event=<id>`) with counts, durations, phase and error class. Pipelines log a fingerprint of AI output, never AI or source text.
- **Two-view errors** (`internal/logredact`). `logredact.Errorf` with `logredact.Text(s)` arguments builds an error whose `Error()` shows each text only as `<N bytes, shape, sha256:…>`, so every log line, `%v` and wrapper is safe by default. `logredact.Full(err)` gives the whole text. An excerpt would not do: a short body would pass through whole.
- `Full` is for the places where the owner reads an error (`pipeline_runs.error`, account status, history backfill `last_error`, chat error events, `--progress-json`, the CLI's last stderr line but not the detached daemon's, which is `daemon.log`) and for the classifiers that match a provider's words.
- It covers CLI stderr and result envelopes, HTTP bodies, Slack sync and the pipelines. New code that wraps foreign text must use it.
- **Guards:** `go test ./internal/... ./cmd -run TestFILES01`. `internal/logcanary` puts a canary into every synced field and fails when one reaches the log writer.
- **Size:** `watchtower.log` and `sessions.log` rotate at 20 MiB to one `.1` file. The detached daemon points its stderr at `watchtower.log`; `daemon.log` gets only what comes before that and is checked at each start.

## Prompts reach a CLI over pipes

- **Claude.** `fsutil.AttachPayloads` gives each payload to the child as an inherited pipe (`/dev/fd/N`): the system prompt and an MCP config with secrets never touch the disk. One goroutine feeds each pipe; a child that exits without reading ends it with EPIPE. A respawn builds new pipes. The chat child's sandbox profile lets it read them (`TestChildSandbox_RealProfileReadsInheritedFD`).
- **Codex** refuses a pipe for `model_instructions_file`, so it gets a 0600 `wt-system-prompt-*` file. The file stays until codex exits, because codex reads it again for every model request. `fsutil.HoldTempFile` holds a shared flock on it, and the sweep skips a file it cannot lock, so a long run, or a Mac asleep through one, never loses it. A hold that cannot lock is logged and its file is still removed at the end.
- **Claude stores no session.** Every call and chat child passes `--no-session-persistence`, so nothing of ours lands in `~/.claude/projects`. Terminal sessions are the agent's own and keep theirs. A chat therefore never resumes: its history is replayed from the database (`chat.ReplayFromDB`, [embedded-chat.md](embedded-chat.md)), which costs a resend of the history, capped by the replay budget.
- **Desktop to CLI** goes over stdin: `--text-file -`, `transcript save --stdin`, `automations validate -`, `automations save --file -`.

### Stale-temp sweep

`fsutil.SweepStaleTemp` runs in the background at every process start (not for `diagnostics`, which removes nothing) and in the daemon. It removes, in `$TMPDIR`, what is older than 10 minutes and not held:

- files of `StaleTempPatterns`: prompts, MCP configs, chat images, a PR body on its way to `gh` (`watchman-pr-body-*`);
- folders of `StaleTempHomePatterns`: a codex run's home, an agent CLI's call folder (`wt-agent-call-*`), the copy of a browser's cookie database made for an import (`wt-browser-cookies-*`, held by nobody).

The owner of a run's home holds `.wt-hold` in it (`HoldTempHome`; a home that is not held is fair game once old). The probe fails closed: what cannot be opened or locked is kept, and the error is reported without the name. Some patterns match files only older versions wrote (`wt-chat-prompt-*`, `wt-browser-state-*`, `wt-browser-out-*` and others); they stay so that an old leftover still goes. `wt-chat-turn-*` and `wt-mcp-status-*` live for a whole session and are never swept.

The daemon also sweeps its extract spool `<workspace>/tmp/extract`. The Desktop's `StaleTempSweep` removes the temp files of older app versions at launch.

Limit: the lock is Watchtower's, not the child's. A codex that outlives a killed Watchtower can lose its prompt file, but nobody reads its answer then.

## Small state in the database

| Table | Holds | Writer | Reader |
|---|---|---|---|
| `automation_draft_cache` | last 5 drafts of an automation editor chat | Go, `draft_automation` | Desktop Draft panel; the Desktop deletes the rows of a saved or discarded draft |
| `pending_transcripts` | recordings not saved yet: event, title, kept transcript; `{"dismissed":true}` is a dismissal | Desktop `MeetingRecorderCenter` through `PendingTranscriptStore` | Desktop recovery scan, retry |
| `chat_queued_drafts` | one row per embedded chat: the texts of its turn not started and of its waiting messages; under `inbox_setup.draft` the Inbox setup's unsaved words and marks | Desktop `DatabaseDraftMirror`, `InboxSetupWordsTable` | the same |

**Old copies are imported once, then deleted.**

- Draft files `<workspace>/automation-drafts/*.jsonl`: the daemon's `importLegacyDraftCache`. A conversation that has rows is skipped; a file that does not parse, or whose conversation is gone, is deleted; one that cannot be read waits for the next start.
- Queued-draft defaults: `DatabaseDraftMirror`. This process's own save or clear wins.
- Recording sidecars: `LegacyRecordingSidecarImport`. A stem with a `.meta` file is pending; one without is a dismissal, its text not imported. `.meta` is deleted last and marks the stem as done. Then one pass marks all older audio with no row and no transcript as dismissed, so a recording dismissed in an old version does not come back. It skips busy recordings and audio newer than `recorder.legacyAudioCutoff`, the first launch of that build; `recorder.legacyAudioTombstoned` is set only when the pass finished.

**Recording rules**

- The row is written once the capture runs, so a slow or failing store never delays or stops a recording. After a crash before that, the audio alone is offered, without its event.
- Audio a saved transcript points at is never offered.
- At launch, rows whose audio is gone are pruned, dismissals too, except busy ones and rows written since the launch began (a phone copy may be in flight).
- A phone copy reserves its file name with an `INSERT … ON CONFLICT DO NOTHING` row; without a database it is refused (`PhoneIngestError.databaseUnavailable`).

**State that stays outside**

- Workbench notification snapshot (`WorkbenchNotificationPolicy.Snapshot.persisted`, UserDefaults): names, titles and questions only as `ContentDigest` hashes. `decide` reads only ids, statuses and watermarks from it.
- Workchat pastes (`WorkchatAttachmentStore`): 0600 files under `<workspace>/workchat-attachments/<session>/`. The session's exit removes its folder; the launch sweep removes those of all sessions that do not run.
- The hub's staged files (`<hub dir>/assets`) and the keys an adopted hub state holds for them (`slice_assets` in `hubstate.db`) go together, so no key outlives its file's link (`internal/hub/staged_assets.go`).
- The agent browser's large results: `<workspace db dir>/browser/grant-<id>` (0700), removed by the Desktop when the grant ends ([agent-browser.md](agent-browser.md)).
- AI provider keys (`<provider>.key`) and the chat connectors file are files. Account sign-ins are not: they are sealed in the database ([db-encryption.md](db-encryption.md)).

## Chat reading places

- One UserDefaults value per scope, `chat.readingPlaces.<scope>`: the database's path and creation time on the Mac (`SavedStateScope`, [unified-chat.md](unified-chat.md)), the hub id on the phone. Nothing is synced. `ChatReadingPlaceStore` (`WatchtowerChat`).
- Per chat: a key, the row name at the top of the view, how much of it was hidden, the newest row's name, whether the chat was at its end, and when. No text, no title. At most 200 records; the oldest goes first.
- Written 2 s after the last change, when a chat goes out of sight and at quit. One store per scope and process. If two processes wrote one scope, the last write would win; a lost or damaged record only means that the chat opens at its end.
- "Remove everything" closes the store before it deletes the value, so no late write brings it back. The phone removes a hub's value with the hub. The value of a database that Start fresh set aside stays until "Remove everything".

## Lock files

All are empty flock files that carry no content but an id in the name. The kernel frees them when the holder dies. **Never delete one as a cleanup:** a waiter would lock the deleted file, the next process a new one, and both would run. The one exception is a Tune chat's own lock.

| File | Held by, for |
|---|---|
| `<db dir>/chat_turns/<conv>.lock` | the Go child that runs a Tune turn ([tuning-chat.md](tuning-chat.md)). The Mac only probes it (`ChatTurnLockProbe`, never creates; missing reads as free). `chat.delete` removes it after its commit |
| `<workspace>/meeting_locks/<id>.recap.lock`, `<id>.chapters.lock` | whoever makes and stores that result (`internal/meeting/save_generations.go`), so it is made once |
| `<data root>/ai-local.lock`, `ai-local-owner.lock` | a call of the local model; a button that waits for it. One pair for all workspaces ([local-only-raw-data.md](local-only-raw-data.md)) |
| `<db>.session-locks/<row>.lock` | see below |

Both spellings of a database path must give the same lock, so `chatstore.TurnLockPathFor` resolves links first.

### Session reopen locks

`sessionstart.lockReopen` holds `<db>.session-locks/<row>.lock` from before it lists the session host until the host holds the launch. It orders the Go reopens (the daemon's wake, the hub's open, `workbench session resume`), so the second one sees the first one's run ([agent-bus.md](agent-bus.md)). The Desktop's launches and first launches do not take it; the host refuses a second run of a row on every path. One file stays per row ever reopened.

## The marker of On This Mac Only

`config.yaml.local-only` is an empty 0600 file beside config.yaml. It says that the switch was turned on and not off again. Without it, a config.yaml that lost `ai.local_only`, or is lost itself, would read as "off" and raw text could go to the cloud.

- **Effect.** With the marker, a missing or damaged file, or one that does not say on or off, holds everything and hides every source. `enabled: false` in the file is off, marker or not. Both languages run the table `internal/config/testdata/local_only_marker.json` (`config.ReadLocalOnly`, `LocalOnlySettings.current`).
- **Writers.** Any process that reads "on" while the marker is missing (`config.KeepLocalOnlyMarker`, `LocalOnlyMarker.keep`); a failure never fails the read. `ai local set --enabled=true` writes it before the settings and refuses when it cannot. On an always-on host `config.WriteLocalOnlyCopy` writes it: for "on", for a setting the Mac cannot read (then it also takes an "off" out of the file), and when the settings cannot be written.
- **Removers.** `ai local set` or that apply, after it has written settings that say off; "Remove everything" with the folder. No reader removes it.
- **Races.** Writes and removals happen under config.yaml's write lock, and a reader reads the file again under it, so a reader that is late does not bring the marker back. Exception: the marker the host's apply leaves after a failed write, since the lock may be what failed. That host's daemon also remembers the failure and holds everything until a write succeeds.
- **Sources.** The marker does not name them. "On" with no `sources` value is damaged and holds everything; `sources: []` is nothing ticked. An `enabled` that is no boolean is damaged too.
- **Limits.** A process that read "on" forgets it only when it reads a file that loads and says off; until then it holds everything, while a new process (the settings screen too) may say "off". Neither file is synced to the disk, so a power cut right after the first "on" can lose both.

## The download of a local model

Three 0600 files beside config.yaml, with a model's name and byte counts only. Ollama's error text in the state file may hold a path or URL, so it is never logged. The model is in Ollama's own folder.

- `ai-local-pull.lock`: held by the one `ai local pull` that downloads.
- `ai-local-pull.json`: its state, written only by the lock's holder, atomically, at most once a second. `running` with the lock free means stopped.
- `ai-local-pull-<id>.cancel`: written by `ai local pull --cancel`. The id is the download's own, so a late cancel cannot hit the next one. A new download removes old ones.

## The push of automation recipes

Everything here is written by `watchtower automations push` only ([automations-workbench.md](automations-workbench.md#committing-and-pushing-recipes)).

- `<workspace>/automation-push.lock`: held by the one push that runs.
- `<workspace>/automation-push/main-branches.json` (0600): each repository's main branch at the last fetch. Replaced atomically; missing or broken counts as empty.
- Scratch beside it (0700): a private git index per repository, and a checkout of main when a hook exists only there. A killed run's leftover goes with the next push of the same repository.

## Not done yet

- FILES-02, files sealed with a key derived from the database key (`dbkey.Store.Existing`, `DatabaseKeyStore.key(forDatabaseAt:)`): recordings, chat attachments, `hubstate.db` and the memory vault are not sealed.
- No step deletes log text that versions before FILES-01 wrote; rotation replaces it.
