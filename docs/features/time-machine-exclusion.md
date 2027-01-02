# Watchtower data out of Time Machine

Time Machine skips everything Watchtower writes, on every Mac, with no switch and no UI. A backup disk is often unencrypted, gets plugged into other Macs and stays with the person after they leave. For an encrypted database the exclusion is defence in depth; it also covers files outside the database and the `*.db.bak-*` copies.

Contract: [BACKUP-01](../inventory/backup.md). Guide: [Watchtower stays out of Time Machine](../guide/concepts/privacy.md#watchtower-stays-out-of-time-machine). Design: [spec](../superpowers/specs/2026-10-25-time-machine-exclusion-design.md).

## How it works

`backupexclude.Apply(dirs)` (`internal/backupexclude/`) writes the sticky item exclusion: the extended attribute `com.apple.metadata:com_apple_backup_excludeItem` (`backupexclude.Attr`), the one `tmutil addexclusion <path>` (no `-p`) writes. On a folder it covers everything inside, files created later included. It survives a rename on the same volume. It is lost when the folder is deleted and recreated, copied by a tool that drops attributes, or restored.

- **Bytes.** The value is the binary plist that `tmutil` writes (the string `com.apple.backupd`), embedded from `internal/backupexclude/testdata/excludeitem.bin`: the test fixture is the production value.
- **Per folder.** `filepath.EvalSymlinks` runs first, so a symlinked data root gets the attribute on its target, never on the link. A missing folder is skipped silently and never created. The value is written only when it is missing or differs. Each failing folder yields one error that names it; the others still run.
- **darwin only.** `backupexclude_darwin.go` holds the code, `backupexclude_other.go` is a no-op, so Linux builds. No cgo, subprocess or root. `tmutil isexcluded` is only the test oracle.

## Folders

`backupDirs()` in `cmd/backup_exclude.go` names two:

1. `config.DataRoot()`, `~/.local/share/watchtower`: every workspace, current and future, with everything beside its database.
2. `config.AppSupportDir()`, `~/Library/Application Support/Watchtower`: recordings, `MobileHub/`, `session-host.log`, `bin/`. `applyBackupExclusion` creates it `0700` (`fsutil.MakePrivateDir`), so a recording made before the daemon's first start is covered.

A new folder outside these two that holds Watchtower's data joins `backupDirs`.

- **`~/.config/watchtower` stays in backups on purpose**: mostly settings and workspace names, and the one thing worth restoring on a new Mac. A config that was never migrated can still hold a legacy `slack_token`.
- **`transcripts.recordings_dir` is not excluded**: the Desktop recorder (`MeetingRecorderCenter`) does not read it and always writes to `recordings` in Application Support; only the daemon's orphan cleanup scans it. If the recorder ever honours it, its resolved target needs the exclusion.

## When it runs

`applyBackupExclusion()` runs at every start, because a recreated folder loses the attribute. The check costs one `getxattr` per folder. Off macOS it writes nothing and creates no folder. Hooks, MCP servers and other commands never call it.

- `watchtower workspace init`, right after it creates the workspace folder.
- `watchtower db migrate`, before it opens the database. The Desktop runs it at every launch (`DatabaseManager.runCLIMigrations`), so there is no Swift code. Running before the open also puts the attribute back on a new Mac while the database key is still missing ([db-encryption.md](db-encryption.md)).
- The daemon start (`runSyncDaemon`), for a CLI-only install.

## Failures

A failure (an exFAT or SMB data root that answers `ENOTSUP`, a folder that someone else owns) never changes the exit code. Each is written to stderr as `backup exclusion: <dir>: <err>`, once per process, and the next start tries again.

The Desktop reads the stderr of `db migrate` only on a non-zero exit, so a failure at launch is silent there. The daemon start applies it again and its stderr goes to `daemon.log`.

## Not covered

- **Moving Watchtower with a backup.** A Time Machine backup holds no Watchtower data, so restoring one brings none. Move Mac to Mac with Migration Assistant; the database key follows through a recovery phrase ([db-encryption.md](db-encryption.md)).
- **Other backup tools** (Backblaze, Arq, Carbon Copy Cloner, corporate agents). Most keep their own lists; the guide says which folders to exclude by hand.
- **Backups made before the exclusion.** Nothing is automatic; the guide gives the steps. **Delete All Backups of "…"** and `tmutil delete -p` exist only on HFS+ backup disks. An APFS backup disk deletes whole backups only (`sudo tmutil delete -d <disk> -t <timestamp>`, with Full Disk Access).
- **APFS local snapshots** (whole volume, on the FileVault disk, kept for up to 24 hours), **UserDefaults** (`cfprefsd` rewrites the plist, so the attribute would not stick), the Claude CLI's `~/.claude/projects`, and the owner's repositories and worktrees.

## Tests

`internal/backupexclude/backupexclude_darwin_test.go` and `cmd/backup_exclude_test.go`. The seams are `backupExcludeApply`, `backupExclusionStderr` and `backupExclusionGOOS`. The `TestMain` of `cmd` stubs the Apply seam, so no `cmd` test writes a real attribute.
