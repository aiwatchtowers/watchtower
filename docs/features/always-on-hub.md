# Always-on hub

A second computer of the owner (a Raspberry Pi or another Linux box) keeps the briefing, the Inbox and the automations going while the Mac is away, and hands everything back when the Mac returns. In code and in this note it is the *always-on host* (`aoh`); the Mac is the *primary*.

Spec: `docs/superpowers/specs/2026-11-03-always-on-hub-design.md`. Contracts: [AOH-01 to AOH-05](../inventory/always-on-hub.md). User pages: [set up](../guide/start/always-on-host.md), [sign-ins](../guide/start/always-on-host-sign-in.md), [AI on the host](../guide/start/always-on-host-ai.md).

## The parts of this note

| Part | Read it before you touch |
|---|---|
| [Tables, classes and migrations](always-on-hub-tables.md) | any table or column: which rows travel, their keys, the hub's own goose run, sync watermarks |
| [The journal](always-on-hub-journal.md) | `internal/aoh/journal`: triggers, pack, ship, pull, apply, who wins |
| [Accounts, purge and sign-in](always-on-hub-accounts.md) | the account map, a purge across two hosts, the access stamp, OAuth on the host |
| [The host runner](always-on-hub-host.md) | `internal/aoh/host`, `internal/aoh/link`: lease gate, hand-back, keys, status block, removal |
| [Seed, settings and memory copy](always-on-hub-seed.md) | `internal/aoh/seed`, `internal/aoh/config`, `internal/aoh/memory`, recordings turned private |
| [Owner actions and presses](always-on-hub-owner-actions.md) | `not_holder`, rows that stay local, queued ideas, `press_id` |
| [Automations and external effects](always-on-hub-effects.md) | runs when the lease moves, the barrier before a send, settling a stranded effect |
| [The phone's one workspace](always-on-hub-phone.md) | pairing two hubs, the holder's Inbox, resending a refused press |

## How it works

- **Two databases, one writer.** Each host has its own database. One record in the relay, the writer lease, says which host may write the shared data now (AOH-01). It has a 10-minute TTL, and the holder renews it. Everything else builds on this rule.
- **The journal carries the changes.** Triggers log each change of a shared table. The holder packs the log into numbered batches, seals them and ships them through the relay. The other host applies them in order, once (AOH-02).
- **Everything goes through the relay,** in one peer zone for each link (`peer/<link>`), sealed with a workspace key that the relay does not have. The two hosts never talk directly.
- **The daemon asks before each gated phase.** A host without the lease skips it. Without a link every check says yes and nothing is journalled.
- **Hand-back.** The returning primary asks, the host finishes the open phase, ships its tail and releases, and the primary applies everything before it writes.

### What is where

| Data | Who writes | Travels by |
|---|---|---|
| Synced data, digests, briefing, Inbox, personal automations | the lease holder | the journal |
| Read, done and dismissed marks | the owner, on either host | the journal, without the lease |
| Settings, prompts, Inbox folders, recipe files | the primary | the `config` record |
| Memory vault | the primary | a file copy |
| Sign-ins, tokens, background-AI answer, local meters | each host for itself | never |
| Transcripts, private recordings, workbench, chats | the primary | never (AOH-03) |

## Limits to know first

- **Update both hosts before you use automation start forms, and before you turn on On This Mac Only.** An older host skips form runs silently, and ignores the local-only setting. Details: [formats](always-on-hub-host.md#formats-and-mixed-versions), [local only](always-on-hub-seed.md#on-this-mac-only-on-the-always-on-host).
- There is one always-on host for a workspace, and one workspace for a hub dir. Some code assumes exactly two hosts.
- Knowledge, image descriptions, memory writing, workbench and `slack:live` recipes never run on the host.

## Release and updates of the host

- The host runs the Linux tarball of the same release (`watchtower-v<version>-linux-{arm64,amd64}.tar.gz`, built by `.github/workflows/linux-build.yml`). Every build has `watchtower aoh`.
- `guide.BaseURL` links the guide at the release's own tag, and a prerelease at `main`.
- **`service install` restarts a unit that was running**, also when the unit file did not change, so that a binary replaced in place really runs. It looks at the unit's state, not at the file, and restarts when the state is unknown, because a skipped restart would leave the old binary running (`TestInstallRestartsOnlyARunningUnit`).
- `aoh link` pairs the phone itself, so its service install prints no pairing hint (`TestAOHLinkInstallPrintsNoPairHint`).

## Running on Linux

The `go-linux-arm64` CI job tests the hub, the session host, `internal/aoh/...`, the daemon, Inbox, automations and the source syncs on an arm64 runner. Two places differ from macOS:

- **The daemon's pid file** (`internal/daemon/procident_linux.go`) reads the process identity from `/proc`, not from `ps`. A Pi without a clock chip steps its clock after the start, and that moves every derived start time. So the file also stores the boot id and the start ticks, and these are compared when both sides have them (`TestBootKeySurvivesWallClockStep`). Without a readable boot id the start time alone is compared. A reader that cannot read the boot id, facing a file that has one, answers "unknown", and `sync stop` then sends no signal.
- **The automations folder fingerprint** (`Indexer.Changed`) adds a content hash for a file changed in the last 2 seconds, because Linux file times are coarse (`TestIndexer_SameTickSameSizeEditIsChanged`).

Limits: the spec-review sweep still compares start times, so after a clock step it can leave an old reviewer running. The daemon and the CLI must share a time namespace. Tests that make a path unwritable by its mode fail as root.

## Code and tests

`internal/aoh/` (one package for each job, each with a package doc), `internal/db/aoh_migrations.go`, `cmd/aoh*.go`, `internal/daemon/aoh_phases.go`. `internal/aoh/simtest` runs two hosts against one relay in memory; put a test there when it needs both. Desktop: the Always-on host section of Settings → Mobile (`AlwaysOnHostModel`).
