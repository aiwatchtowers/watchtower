# Behavior Inventory — Files outside the database

> Each item below is a **behavioral contract** that must be preserved.
> Modifying or weakening the protecting test requires explicit approval
> from @Vadym.
>
> AI assistant: when adding a log line, an error that wraps a CLI's stderr
> or an HTTP body, or any file Watchtower writes outside its database, read
> this file first. Any proposed change that would break a guard test or
> remove a contract must be raised as a question before touching code.

**Module:** `internal/logredact/`, `internal/logcanary/`, `internal/fsutil/prompt_pipe.go`, `internal/fsutil/private_temp.go`, the `files01_test.go` files listed below
**Last full audit:** 2026-10-25

## FILES-01 — logs carry no synced names or text

**Status:** Enforced

**Observable:** `watchtower.log`, `daemon.log` and `sessions.log` name what they are about by id (`channel=<acct>:<id>`, `user=<acct>:<id>`, `event=<id>`, target and track ids), with counts, durations, phase and error class. They never carry a channel, person or meeting name, message or mail text, AI output or a prompt. AI output that fails to parse is logged as a fingerprint: byte count, shape and sha256. A CLI's stderr or result envelope and an HTTP error body ride a two-view error (`logredact.Errorf` with `logredact.Text` arguments): `Error()` — what every log line, `%v`, wrapper and progress line sees — shows that text only as a fingerprint, and `logredact.Full(err)` gives the whole text only where the owner reads an error (`pipeline_runs.error`, account status text, history backfill `last_error`, chat error events, `--progress-json` errors, the CLI's final stderr outside the detached daemon) and to the classifiers that match a provider's words.

**Test guards:**
- Guard: `internal/sync/files01_test.go::TestFILES01_SyncNeverLogsNames`, `internal/meeting/files01_test.go::TestFILES01_MeetingNeverLogsTitles`, `internal/digest/files01_test.go::TestFILES01_DigestNeverLogsContent`, `internal/digest/generator_files01_test.go::TestFILES01_GeneratorStderr`, `TestFILES01_TransportFailureSeesFullText`, `internal/tracks/files01_test.go::TestFILES01_TracksNeverLogsContent`, `internal/targets/files01_test.go::TestFILES01_TargetsNeverLogsContent`, `internal/briefing/files01_test.go::TestFILES01_BriefingNeverLogsContent`, `internal/guide/files01_test.go::TestFILES01_PeopleNeverLogsContent`, `internal/ai/files01_test.go::TestFILES01_ClaudeStderrStaysOnTheError`, `internal/harness/codex/files01_test.go::TestFILES01_CodexStderrStaysOnTheError`, `internal/jira/files01_test.go::TestFILES01_JiraBodyStaysOnTheError`, `internal/harness/ollama/files01_test.go::TestFILES01_OllamaBodyStaysOnTheError`, `cmd/watchman_checkin_quiet_test.go::TestFILES01_CheckinDigestLogsNoGitText`, `TestFILES01_CheckinDigestLogsNoPath`, `internal/watchmanact/files01_test.go::TestFILES01_WatchmanRunnerErrorsCarryNoGitText`, `internal/watchmanact/files01_test.go::TestFILES01_WatchmanMergeLogsNoGhText`, `TestFILES01_WatchmanTellsTheAgentNoRawError`, `TestFILES01_WatchmanReasonKeepsGitWords`, `TestFILES01_WatchmanParkKeepsGitWords`, `TestFILES01_WatchmanFixParkReason`, `TestFILES01_WatchmanGuardErrorsCarryNoPath`
- Supporting: `internal/logredact/` and `internal/logcanary/` unit tests (the canary harness puts a canary in every synced field and fails when one reaches the log writer)

**Why locked:** Log files are plain text outside the database: once the database is encrypted (#603), they would be the readable copy of the company's correspondence, and support asks people to send them. A name or a sentence in one log line is enough to leak. Ids and fingerprints keep the logs useful for debugging without that.

**Locked since:** 2026-10-25

## FILES-02 — the sealed-file format and its key

**Status:** Planned (Stage B of `docs/superpowers/specs/2026-10-25-files-outside-db-design.md`)

**Observable:** Files that must stay files (recordings, chat attachments) are sealed with a key derived from the database key; the format and the key derivation are fixed once shipped. Not implemented yet: no guard test exists.

## Changelog

- 2026-10-25: file created with FILES-01 (Enforced) and FILES-02 (Planned), introduced by board #604 Stage A (owner approval in asks #571 and #577).
- 2026-12-12: no contract change — the stale-temp sweep in `internal/fsutil/private_temp.go` also removes `wt-browser-cookies-*` dirs (the agent browser's cookie-import copies, `fsutil.BrowserCookieCopyPrefix`) older than 10 minutes; agent browser Task 5.
- 2026-12-13: no contract change — the agent browser (board #2816) keeps its cookies in the encrypted database (`browser_logins`), never in a file; the child's storage state is a 0600 `wt-browser-state-*` temp file held for the child's run, removed on stop and in `fsutil.StaleTempPatterns` for a crash; the browser server's output dir is a held `wt-browser-out-*` temp dir (`fsutil.BrowserOutDirPrefix`, in `StaleTempHomePatterns`), removed on exit and swept after a crash only once unheld. Audit rows and logs carry ids and sizes only (FILES-01, `TestFILES01_AgentBrowser`, BROWSER-03).
- 2026-12-19: no contract change — the WebKit agent browser (#3215) keeps no profile folder and writes no browser temp file: `wt-browser-state-*`, `wt-browser-config-*` (in `fsutil.StaleTempPatterns`) and `wt-browser-out-*` (in `StaleTempHomePatterns`) stay only as sweep patterns for a killed run of v0.33 and before; `wt-browser-cookies-*` (the cookie-import copy) is still made. Big results go to `<workspace db dir>/browser/grant-<id>`, removed when the grant ends. Audit rows still carry ids and sizes only (`TestFILES01_AgentBrowser`).
- 2026-12-29: no contract change — FILES-01 gains two guards for Watchman's check-in digest: git's stderr, a session's folder and the session host's socket reach `daemon.log` as a class and a fingerprint.
- 2026-12-30: no contract change — two guards: the errors of Watchman's git and gh runners (`internal/watchmanact`) carry git's and gh's words and local paths only in `logredact.Full` and the stored reasons, which the owner's cards and command output print; `Error()`, which the logs print, fingerprints them.
- 2026-12-30: no contract change — guards for Watchman's stored reasons: what a parked item keeps (`error`, `park_reason`) and its card, its agent and the goal chat's and the check-in's prompts show has git's and gh's words whole, as before the two views (`reasonText`, `internal/watchmanact/gitlog.go`), and any other two-view error (a provider's stderr, an HTTP body) only as its `Error()`; the logs have neither. The one two-view error a session start returns, git's refusal of its worktree, stays whole on the start-failure, stall and hand-over cards; the wait for the sidecar's or the hooks' lock and a repository the guard cannot be installed in name their path only in `logredact.Full`.
