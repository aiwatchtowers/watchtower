# Behavior Inventory — Developer Surface

> Each item below is a **behavioral contract** that must be preserved.
> Modifying or weakening the protecting test requires explicit approval
> from @Vadym.
>
> AI assistant: when working in `internal/mcp/`, the registry's read tools
> (`internal/tools/taskcontext.go`, `experts.go`), the workbench tools
> (`internal/tools/workbenches.go`, `workbench_targets.go`, `workbench_docs.go`,
> `workbench_scope.go`, `workbench_names.go`) or the registry's `DirectApply` path, `internal/devpack/`,
> `cmd/mcp.go`, or `cmd/integrate.go`, read this file first. Any proposed change
> that would break a guard test or remove a contract must be raised as a
> question before touching code.

The MCP tools, skill pack, and installer that make Watchtower addressable
from a developer's coding agent. Design:
`docs/superpowers/specs/2026-08-09-dev-knowledge-base-design.md`.

**Module:** `internal/mcp/` (`get_task_context`, `find_experts`) +
`internal/devpack/` + `cmd/integrate.go` + `cmd/mcp.go` (`--workbench`, DEV-06) +
`internal/tools/{workbenches,workbench_targets,workbench_docs,workbench_images,workbench_scope,workbench_names}.go`
**Last full audit:** 2026-08-09

## DEV-01 — read-only forever

**Status:** Enforced

**Scope (amended 2026-09-29, spec `docs/superpowers/specs/2026-09-29-project-board-poc-design.md` D5; flag renamed 2026-10-02, legacy spelling removed 2026-10-15):**
"read-only forever" is a promise about `watchtower mcp` **without**
`--workbench` — the server plain
`integrate claude-code` registers for any coding agent. `watchtower mcp
--workbench N` is the one writable mode of this surface and has its own
contract, DEV-06; `--chat` is governed by AGENT-01/02/06
(`agent-actions.md`). Plain `watchtower mcp` still mounts no
workbench tool, no write tool and no `get_action`, and still runs under
`query_only` (`TestDev06_PlainMCPStaysReadOnly`).
`--targets` is not the plain surface: `watchtower mcp --targets` (personal
target proposals, ask #1308) is governed by AGENT-08 (`agent-actions.md`).

**Connect mode (note, agent connect board #2133, approved in ask #1721 Q2):**
`watchtower mcp --connect <svc>` is not this surface either. It is the
Desktop connect assistant's server: it opens no database (so no
`query_only` is needed), mounts none of the data tools, and only forwards
its connect tools to the Desktop's per-run connect socket; it refuses
every other `mcp` flag and exits unless the run's socket and token are in
its environment. In browser mode (`--connect-browser`) it opens the
database for the browser grant, audit and saved logins (`browser_logins`,
a connect sign-in's cookies) only, still mounts no registry
tool and writes no `agent_actions` row. The two hidden CLI verbs the app
runs for that browser, `browser connect-hosts` (no database) and
`browser connect-grant` (refused under an agent; BROWSER-04), are not this
surface. AGENT-01's connect-mode note covers it; `integrate`
never registers it, and plain `watchtower mcp` is unchanged.

**Browser note (agent browser, board #3215, spec `docs/superpowers/specs/2026-12-18-webkit-agent-browser-design.md`):**
there is no `watchtower mcp --browser` any more (the Chrome engine's second MCP
server is gone). The browser's one MCP tool, the read `browser_request`
(`internal/tools/browser_request.go`), is in this registry on the workbench
surface and, for the main chat only, on `main`; the verbs are the CLI
`watchtower browser <verb>` over `browser.sock` (`internal/browserwire`), not
MCP. They write only `browser_grants`, `browser_logins`, `browser_audit` and
`browser_sign_ins` plus the grant and sign-in asks and cards. Its contracts are BROWSER-01..07
(`agent-browser.md`); plain `watchtower mcp` and `--workbench` are unchanged.

**Observable:** Every tool on the plain `watchtower mcp` surface is a read. The real enforcement is
connection-level: `cmd/mcp.go` calls `database.SetReadOnly()` before serving,
which flips the connection to `PRAGMA query_only=ON` (`internal/db/db.go`'s
`SetReadOnly`) — any write a handler attempted would fail at the SQLite
level, not just by convention. The MCP test session helper
(`internal/mcp/server_test.go`'s `newTestSession`) mirrors this exactly,
calling `SetReadOnly()` on the same database before wiring the test server,
so a handler that tried to write fails in tests the same way it would in
production.

Since the read-tool migration (2026-09-06), the pure-`db` read tools no longer
live in per-domain `internal/mcp` handlers: they are `tools.Tool{Access:
AccessRead}` entries in the registry (`internal/tools`, listed by
`tools.ReadTools()`), dispatched through `Registry.CallRead` — which runs the
tool's `Execute` and records **no** `agent_actions` row (a read is not a
proposal). Dev mode builds a read-only registry (`tools.NewReadRegistry`) so
`NewServer` mounts these reads from the one registry both server modes share;
the `query_only=ON` fence above is unchanged and still the real enforcement.

Since slice 2b (2026-09-07) the dependency-carrying read tools moved too:
`memory_map`/`memory_open`/`memory_recall` (`internal/tools/memory.go`) and
`load_skill` (`internal/tools/skills.go`) are now `tools.Tool{Access:
AccessRead}` entries as well, but — because they close over a vault path, a
skills directory and the optional recall-compare shadow handle rather than only
`*db.DB` — they cannot sit in the zero-arg `tools.ReadTools()` list. `NewServer`
builds them from the paths it resolved (`tools.DependentReadTools`) and
registers them onto its registry, so `registerRegistry` mounts them through
`CallRead` like every other read; `internal/mcp` no longer carries any
per-domain handler. The documented telemetry-write exception is unchanged and
still runs through the Execute-supplied connection: `memory_open`'s
`memory_node_stats` bump lands on the writable chat session and fails silently
under `query_only` on the dev session; `memory_recall`'s shadow row writes only
when the separate writable shadow handle is wired
(`memory.retrieve.recall_compare`). (The runtime-B loop builds its registry from
`tools.ReadTools()` alone, so it does not mount these four yet — a follow-up.)
Automations (spec `docs/superpowers/specs/2026-10-14-automations-design.md`
§6.1, §20.1 D23) mount the three memory tools — not `load_skill` — through
`buildAutomationRegistry` (`cmd/automations_registry.go`), with no shadow
handle, so an automation's `memory_recall` writes no shadow row; and
`memory_open` skips its `memory_node_stats` bump when the binding's surface is
`automation`. The telemetry exception is therefore narrower there: an
automation's memory reads write nothing.

`TestAllToolsAreReadOnly` is a **naming-convention lint only** — it checks
that every registered tool name starts with `list_`/`get_` or appears in an
explicit `readVerbs` allow-list (`memory_map`, `memory_open`,
`memory_recall`, `find_experts`). It says nothing about what a handler
actually does to the database.

The behavioral guard is `TestNoToolMutatesDatabase`: it seeds rows, opens a
read-only session, calls a fixed list of tools, and asserts table row counts
are unchanged, on top of asserting a direct write against the same
connection fails. The tools this surface introduced (`get_task_context`,
`find_experts`) are in that explicit call list; the two other tools it shipped,
`list_situations` and `get_situation`, were removed on 2026-09-14 with the
situations pipeline and left the call list with them. `list_transcripts` — a
pre-existing tool this branch extended with
an optional `query` argument (`db.SearchTranscripts`) — is exercised with
both its bare and `query` forms.

The chat-mode server (`watchtower mcp --chat`, launched only by the Desktop's
`ai query --tools chat`) is a separate entry point governed by AGENT-01/02
(`agent-actions.md`); it mounts write tools that record proposals and is never
registered for external clients.

**Known gap (pre-existing, not introduced or closed by this branch):** the
explicit call list in `TestNoToolMutatesDatabase` still omits four tools
added in earlier features — `list_messages`, `get_transcript`, `list_ideas`,
`get_idea` — which are registered and read-only in practice but not
exercised by this test, so a regression in any of them would not be caught
by this guard. (The `memory_map`/`memory_open`/`memory_recall` tools are a
separate case: they have a documented deliberate-write exception and their
own dedicated tests in `internal/mcp/memory_test.go`, so their absence from
this list is by design, not drift.) This branch did not introduce the gap
and does not close it — flagging it here so the next person doesn't assume
every tool is covered.

**Why locked:** This surface exists specifically so a customer's coding
agent can be pointed at Watchtower's data with no write risk. A write path
here — even an accidental one — would turn a knowledge-base integration into
a way for an external agent session to mutate the product's data.

**Test guards:**
- `internal/db/db_test.go::TestSetReadOnlyBlocksWrites`
- `internal/mcp/server_test.go::TestAllToolsAreReadOnly` (naming lint only)
- `internal/mcp/server_test.go::TestNoToolMutatesDatabase` (the real guard)
- `cmd/mcp_test.go::TestDev06_PlainMCPStaysReadOnly` (the `cmd` wiring: no `--chat`/`--workbench` → `query_only` on, no write/workbench tool, no `get_action`)

**Locked since:** 2026-08-09

## DEV-02 — no AI in the data layer

**Status:** Enforced

**Observable:** `get_task_context` (`internal/tools/taskcontext.go`) and
`find_experts` (`internal/tools/experts.go`) are mechanical SQL plus plain
Go arithmetic (`find_experts`'s recency-decayed scoring). None calls a
`digest.Generator`, loads a prompt, or shells out to `claude`/`codex`.
Interpretation happens in the consumer's own coding agent, on the consumer's
own tokens — which is also what keeps this surface free at Watchtower's
expense-side. (These read tools moved from `internal/mcp` into the registry in
the 2026-09-06 read-tool migration; `internal/tools` still imports no AI/prompt
package.)

**Why locked:** A tool on this surface that needed a model call would be the
wrong tool for this layer — it would tie a "give me the facts" call to an AI
provider, a cost, and a latency budget the dev-facing use case (fast lookups
inside an agent session) cannot afford.

**Test guards:** no dedicated guard test; enforced by code review — neither
`taskcontext.go` nor `experts.go` imports an AI/prompt package, checkable with
`grep -l "internal/ai\|internal/prompts" internal/tools/{taskcontext,experts}.go`
(expected: no match).

**Locked since:** 2026-08-09

## DEV-03 — evidence, not verdicts

**Status:** Enforced

**Observable:** `find_experts` never asserts that someone is an expert.
Every candidate carries an `Evidence []expertEvidence` list where each entry
has a `kind`, a `count`, and a resolvable `ref` (a Slack `channel|ts` pair, a
Jira or Linear issue key — kind `jira` or `linear` — or an email) — never a bare score with no way to check it. The
response ships `expertWeights` (`internal/tools/experts.go`'s package-level
map: `messages: 1.0`, `thread: 1.5`, `jira: 2.0`, `linear: 2.0`, `code: 2.5`) so the caller
can see exactly what produced the ranking, not just trust it. An unmatched
git author passed via the `emails` argument is returned in
`UnmatchedEmails`, never silently dropped from the response.

**Test guards:**
- `internal/tools/experts_test.go::TestFindExperts_RanksByEvidenceAndCitesIt`
- `internal/tools/experts_test.go::TestFindExperts_ReportsUnmatchedEmails`

**Locked since:** 2026-08-09

## DEV-04 — the installer never clobbers

**Status:** Enforced

**Observable:** `devpack.Install` (`internal/devpack/install.go`) writes a
skill file only when `planFor` decides the target is absent
(`StateInstalled`), byte-identical to what we ship (`StateUnchanged`, no
write needed), or still matches the digest recorded the last time we wrote
it (`StateUpdated` — a legitimate pack upgrade). That digest is a sidecar,
`.watchtower-shipped`, written next to each skill's `SKILL.md`
(`writeShippedDigest`/`readShippedDigest`); comparing the file's *current*
hash against that sidecar, not against the newly-shipped content, is what
tells "we changed the pack" apart from "the user edited their copy". A file
that differs from both what we ship and what the sidecar recorded is
`StateDrifted` and left untouched. A file with no
`x-watchtower-pack` frontmatter marker at all (`devpack.HasMarker`,
`pack.go`) is `StateForeign` and never touched by `Install` or `Remove`.
`Remove` deletes only marker-carrying, non-drifted files — a drifted file is
reported and kept, since it is the user's now. The workbench skill
(`watchtower-workbench`, embedded separately from the pack by
`//go:embed workbenchskill/*/SKILL.md` in `internal/devpack/workbench.go`)
follows the same rules, and so does the removal of the pre-rename
`watchtower-project` skill when a workbench folder is resynced
(`removeSkill`: only a marked, un-edited copy is deleted).

Since 2026-10-15 (board #266) the workbench install ships two skills under these rules — the core (v23 since the multi-folder tools and the agent-message rule merged with main, 2026-11-19; v22 was the Watchman approve merge rule, 2026-11-18; v17 was the spec review, 2026-10-25; v16 was board #907, the reader line for AI-described images and links; v15 board #964, v14 board #947, v13 board #558) and the watchtower-flow preset (v13); the upgrade fixtures cover v1..v22 → v23 core + preset (an edited pre-v10 copy is kept as a single file, with no preset).

**Pack overlays (board #1517, tuning chat; spec `docs/superpowers/specs/2026-11-03-tuning-chat-design.md` §4.3, D15, ask #999):** the owner's accepted `pack_overlay` coach proposals are lines in `skill_pack_overlays`, rendered into a pack skill at a fixed position (after the frontmatter, under `devpack.OverlayHeading`) by `devpack.Render`. The rendered text is what Watchtower ships for that copy: the sidecar records the rendered digest, so a rendered copy is `StateUnchanged`, not drift, and a pack upgrade carries the overlay into the new shipped text. A copy that differs from the rendered text and from its sidecar is still `StateDrifted` and left untouched by `Install` (`integrate`, every workbench setup path) and by the re-render (`RerenderSkill`/`RerenderFolderSkill`) that runs on the coach's Accept/Rollback of an overlay; a missing copy is not created by a re-render. A copy byte-identical to the plain shipped skill whose sidecar was lost is still Watchtower's and takes the overlay. When the overlay rows cannot be read, an install keeps every existing copy as it is (`OverlaysUnread`).

**Test guards:**
- `internal/devpack/install_test.go::TestInstallWritesThePackAndIsIdempotent`
- `internal/devpack/install_test.go::TestInstallNeverClobbersAUserEditedSkill`
- `internal/devpack/install_test.go::TestRemoveDeletesOnlyMarkedFiles`
- `internal/devpack/install_test.go::TestStatusReportsMissingWithoutWriting`
- supporting (the workbench skill): `internal/devpack/workbench_test.go::TestWorkbenchSkill_UpgradesAnUneditedPreviousVersionAndKeepsAnEditedOne` — each shipped earlier text (`internal/devpack/testdata/watchtower-workbench-v1.md` … `-v5.md`; v4 and v5 added 2026-10-11 with pack v6) is replaced when un-edited and kept byte-identical when edited
- supporting (2026-10-15, now v1..v16 → v17 core + preset): `internal/devpack/workbench_test.go::TestWorkbenchSkill_UpgradesAnUneditedPreviousVersionAndKeepsAnEditedOne`
- pack overlays (board #1517): `internal/devpack/overlay_test.go::TestInstall_OverlayIsNotDrift`, `TestInstall_UpgradeCarriesOverlay`, `TestRerenderSkill_HandEditedCopyUntouched`, `TestRerenderSkill_MissingCopyNotCreated`, `TestInstallWorkbench_OverlaysUnreadKeepsCopies`, `TestOverlay_PlainCopyWithoutSidecarIsAdopted`; `internal/coach/apply_test.go::TestAccept_PackOverlayRendersEveryCopy` (a hand-edited copy is never touched by Accept)

**Why locked:** `watchtower integrate` writes into a directory
(`~/.claude/skills` by default) the user may also hand-edit or fill with
unrelated skills. Clobbering a hand-edited skill, or deleting a foreign file
during `remove`, would make the installer untrustworthy the first time
someone customizes what we shipped.

**Locked since:** 2026-08-09

## DEV-05 — pull only

**Status:** Enforced

**Observable:** Nothing on this surface initiates contact with the
developer. `watchtower integrate claude-code`/`status`/`remove`
(`cmd/integrate.go`) run only when the developer types the command; there is
no daemon phase for this feature (unlike every AI pipeline cataloged
elsewhere in this repo, which run on `internal/daemon`'s phase loop), no
hook, and no notification. The three skills
(`internal/devpack/skills/watchtower-{task-context,who-to-ask,
why-decision}/SKILL.md`) are all invoked *by* the developer's
agent recognizing a trigger in the conversation — the agent asks, the MCP
tools answer; Watchtower never pushes.

**Why locked:** The whole design premise (`docs/superpowers/specs/
2026-08-09-dev-knowledge-base-design.md` §2/§3) is "pull, not push" — a push
mechanic (a hook firing mid-session, an unsolicited context injection) would
interrupt the exact flow this feature exists to protect. Adding one requires
an explicit, CLI-controlled opt-in and an owner decision, not an
implementation detail slipped into a handler.

**Amended 2026-09-29 (spec `docs/superpowers/specs/2026-09-29-project-board-poc-design.md` D5/D6; names updated 2026-10-02):**
the hooks on this surface are the `SessionStart` hook
`watchtower integrate claude-code --workbench N` installs into that workbench
folder's `.claude/settings.local.json`, running
`watchtower workbench brief --workbench N`, and its `Stop` hook
(`workbench check --workbench N --stop-hook`, PROJ-07). They are the
explicit, CLI-controlled opt-in this contract requires: only that command
installs them (typed by the owner, or run by the Desktop's Open Folder /
Re-run Setup flows the owner starts; a folder set up before the rename keeps
its `project brief --project N` entry, which serves no brief since
2026-10-15: since 2026-10-16 (ask #312) it reaches the CLI's hidden `project`
tombstone, which reads no config or database, exits 0 and prints only one
line asking the agent to have the owner run Repair install, until such a
resync — the Desktop's Repair — replaces it in place); `integrate remove --workbench N` and
`watchtower workbench delete N` remove them, our pre-rename entries included;
plain `integrate claude-code` never installs
one; and they run only when the owner's own Claude Code session starts or
stops in that folder. There is still no
daemon phase for this surface, and the brief only reads the board. (2026-10-01,
board #160: inside a session the Desktop's embedded terminal launched —
`WATCHTOWER_TERMINAL_SESSION_ID` set — it also stores the conversation's
session id on that terminal row after `/clear`, `/compact`, a resume or a fork;
that is bookkeeping for the Desktop's relaunch, never contact with the developer.)
(2026-10-12, board #399: a Codex session in a workbench terminal gets the
same hooks, `workbench <verb> --agent codex`, as launch flags the Desktop
passes when the owner starts or resumes that session; nothing is persisted in
the folder. `watchtower integrate codex --workbench N`, run only by the owner
or the Setup / Repair / Set up Codex flows the owner starts, trusts exactly
those hook strings in `~/.codex/config.toml`. They run only inside that
owner-started session, so this contract holds unchanged.)

**Test guards:** no dedicated guard test (the absence of a push mechanism is
not independently unit-testable); enforced by the lack of any
`internal/daemon` phase registration for this feature — checkable with
`grep -n "devpack\|integrate" internal/daemon/daemon.go` (expected: no
match) — and by code review against this contract.

**Locked since:** 2026-08-09

## DEV-06 — the workbench-bound mode writes only its own workbench

**Status:** Enforced

**Observable:** `watchtower mcp --workbench N` (`cmd/mcp.go`'s
`mcpWorkbenchOptions`; registered in the workbench folder as the local
`watchtower-workbench` server by `watchtower integrate claude-code --workbench N`)
is the one writable mode of this surface. It refuses to start when workbench N
does not exist or together with `--chat`, keeps the connection writable, and
mounts the registry (`buildToolRegistry`) on the `project` surface (the
stored surface value keeps its pre-rename spelling) with
`tools.Binding{Surface: "project", WorkbenchID: N, DirectApply: true}`: the
thirty workbench tools (`internal/tools/workbenches.go`, `workbench_targets.go`,
`workbench_docs.go`, since 2026-10-03 the owner-ask tools `ask_owner`,
`get_ask`, `list_asks` and `withdraw_ask` in `workbench_asks.go`, `finish_session` in `workbench_finish.go`, since 2026-10-31 `set_session_target` in `workbench_session_target.go`, since 2026-10-16 `get_review` in
`workbench_review.go`, and the diff reviewer's two writes `annotate_changes`
(`workbench_review_annotate.go`) and `reply_review_comment`
(`workbench_review_reply.go`), since 2026-10-26 the spec review loop's read `get_spec_review` (`workbench_spec_review.go`), and since 2026-11-08 `answer_review_question` (`workbench_spec_review_question.go`): the author's answer to the one question an owner's spec review thread asked its session — it writes only the `answer` of an open `spec_review_questions` row of an ask of workbench N filed from the calling terminal session (an unknown or foreign id reads "question N not found", another session's "this question is not for your session", a closed one "the question is closed"), takes `question_id`, `answer` (≤ 2000 runes) and a required `reason`, and since 2026-11-18 `send_to_session` (`workbench_messages.go`): queues a message from the calling terminal session to another agent session of workbench N for the daemon to type in — since 2026-12-13 (agent bus, ask #2498) a stopped one too, which the daemon wakes when it is wakeable (PROJ-23, PROJ-26 in `workbench.md`) or which waits for its next run — refused with `self`, `not_same_workbench`, `not_found`, `folder_gone`, `too_long` or `empty`, nothing queued on a refusal, and since 2026-11-18 `start_session` and `list_sessions` (`workbench_sessions.go`): `start_session` starts a sub-session of the calling terminal session in a folder of workbench N only through `workbench session start --workbench N --folder F --parent <caller>` (the CLI's `checkSessionCaller` confines it to the caller's own workbench), refused with `limit` past 3 levels or 6 live sub-sessions under one root, and with the start's own `not_found`, `folder_removed`, `folder_missing` and `not_installed`; `list_sessions` reads workbench N's agent sessions only — the live ones by default, and since 2026-12-13 (agent bus) with `include_stopped` also its stopped ones of the last 30 days, live and starting rows first, before the `limit` (default 50, at most 200) — each row with its target, branch, last summary, claim keys and `wakeable`, and since 2026-11-18 `suggest_workbench_folder` (`workbench_folder_suggest.go`): files an owner ask of kind `folder` on workbench N for a folder outside it — one open ask per bench and folder (a second call answers it), refused with `declined`, `not_found`, `already_here`, `nested` or `not_allowed`, never writing `workbench_folders` itself, and since 2026-12-04 `record_decision` (`workbench_decisions.go`): appends one row to the calling terminal session's decisions journal (`session_decisions`), refused before any row or audit row outside a terminal session of workbench N; who decided is derived by Go from an answered ask of that session or an owner quote found in its transcripts, never taken from the call, SDEC-01 in `workbench.md`) and since 2026-12-14 `set_cache_folder` (`workbench_cache_folders.go`): adds or removes one cache-folder row of the calling workbench's worktree cleanup setting, with the mandatory `reason`; it cannot change the cleanup mode or a detected kind and removes only rows an agent added, PROJ-18 in `workbench.md`), and since 2026-12-13 the agent bus's `claim` (`workbench_claims.go`; takes or releases a key of workbench N for the calling terminal session only, refused `held_by` for a key another session holds and `not_yours` for releasing one; note at most 300 runes), `post_to_channel` (a write: one `channel_posts` row on a channel of workbench N, `bench`, `target:<id>` of a target of N or `group:<name>`, refused `unknown_channel`, `too_long` or `empty`; never typed into a session) and `read_channel` (a read whose only write moves the caller's own channel cursors; `limit` 1 to 100, 0 refused) (`workbench_channels.go`; spec `docs/superpowers/specs/2026-12-13-agent-bus-design.md` §4.2–4.3, PROJ-26 in `workbench.md`) plus the eleven tuning tools (since 2026-11-28; ten reads, `get_agent_report` through `list_coach_proposals`, and the surface's one more write, `propose_tuning_edit`: it only files an open coach proposal and changes nothing until the owner's Accept, COACH-01; it refuses a `workbench_id` other than N before any row; it is the only tuning tool bound to the session's own workbench: the ten reads accept another `workbench_id`, and `list_skills` and `get_agent_instructions` then read that workbench's folder files, spec 2026-11-28 §2.1), and since 2026-12-18 the agent browser's `browser_request` (`internal/tools/browser_request.go`, #3215, owner decision ask #2760): a read that files one question to the owner, an ask of workbench N with its `browser_grants` row, and waits for the answer; it takes no `workbench_id` and no proposal precedes it, since what it files is the question itself, and only the owner's answer grants anything (BROWSER-04 in `agent-browser.md`), plus every
surface-less read tool and `get_action`; no other write tool is visible
there. The mode is served only under the Workbench names (since
2026-10-15): no `--project N` flag serves anything and no pre-rename tool name is on
the surface — a call to `project_info`, `project_board`, `update_project`,
`add_project_source` or `remove_project_source` is an unknown tool. The one
remnant is read-only: `tools.CanonicalToolName` maps those five old names to
the current ones, so an `agent_actions` row recorded under an old name before
the rename still resolves through `Registry.Get`, applies on a retry and
reads under the current name in `get_action`. A folder registered as
`watchtower-project` and never resynced has no server that starts until a
resync (the Desktop's Repair) migrates it: its `mcp --project N` reaches a
hidden `--project` flag whose only effect is that `mcp` fails with the
"run Repair install" line (since 2026-10-16, ask #312) — it binds and serves
nothing. Since 2026-10-17 (PROJ-22) `update_target` has one additive result key, `procedure`: the owner's target procedure text, present only on a call whose `status` is `in_progress` and only when a procedure text exists; no existing key changed and no tool was added. Three rules keep it narrow:

1. **Only workbench N's rows.** Every workbench write resolves what it touches —
   target, parent, source, comment, ask (its target, its `previous_ask_id`) —
   and its `Tool.Scope` refuses
   anything outside `Binding.WorkbenchID` ("… is not in this workbench") before
   any row, data or audit, is written; new rows take `project_id` from the
   binding only (a `project_id` argument is an unknown field and refused).
   Target images (`create_targets`'
   `images`, `update_target`'s `add_images`) attach only to workbench N's
   targets and `remove_image_ids` detaches only the target's own images
   (`scopeImageIDs`); the source file is read, never modified, and its copy
   lands only in workbench N's own `<workspace>/project_files/N/`.
   A review ask's `doc_path` resolves only to a regular `.md`/`.markdown`/`.txt`
   file inside workbench N's folder (`tools.ResolveWorkbenchDocumentPath`:
   relative, no `..` out of the folder, symlinks only inside it, then read
   through `os.OpenRoot` on the folder; ≤ 2 MiB, valid UTF-8) and is only
   read, never written (PROJ-03). An ask's session is bound only when
   `WATCHTOWER_TERMINAL_SESSION_ID` names a `terminal_sessions` row of
   workbench N, else it is filed session-less; the same resolution picks the
   session `finish_session` marks (none resolves → refused, nothing written)
   and the session a write tool links its targets to (PROJ-14);
   `annotate_changes` needs that session too ("annotate_changes needs a
   Watchtower terminal session") and replaces only that session's notes, and
   `reply_review_comment` answers only a sent comment of a sent or delivered
   round of workbench N.
   `get_ask`/`list_asks`/
   `withdraw_ask` see only workbench N's asks (another workbench's reads
   `no ask with id N`).
   `list_targets`/`get_target` see only
   workbench N's targets; `get_action` shows only workbench N's rows
   (`actionVisible`).
2. **Applied directly, audited.** Under `DirectApply`, `Registry.Propose`
   inserts the call's `agent_actions` row `approved` with
   `trust_at_create='execute'` and `context_type='project'`/`context_id=N`,
   then applies it inline through the ordinary `Apply` claim (AGENT-05) — for
   that call only: `tool_trust` is neither read nor written. `Apply` rebuilds
   the binding from the row (`bindingOf`) and re-runs `Scope`, so a retried
   row (`watchtower actions apply`) is re-scoped too. Deliberate
   exceptions, reads that write without an audit row of their own, include
   these. (2026-10-03) `get_ask`, a read tool, moves an `answered` ask to
   `delivered` (`delivered_at`, guarded `WHERE status='answered'`) without an
   audit row — the read is the delivery receipt; only a workbench session's
   read delivers (a chat's `get_ask` returns the answer and writes nothing),
   so it is outside `readOnlyGuardCalls` (DEV-01, AGENT-06). (2026-12-18,
   #3215, owner's ask #2763) `browser_request`, a read tool, files an owner
   ask and its `browser_grants` row from a workbench session: the ask and its
   grant are the record. It is outside `readOnlyGuardCalls` too.
3. **Never External inline.** `DirectApply` refuses an `External` tool
   outright (a ValidationError, no row) and any tool whose `Surfaces` does not
   name `project` explicitly — a surface-less tool cannot inherit direct apply
   (`directApplyGate`). The one exception (owner decision 2026-10-02, board
   #166): an External tool that opts in with `Tool.ProposeUnderDirectApply`
   and names `project` — today only `send_slack_message` — is recorded as a
   **pending** proposal bound to workbench N (`trust_at_create='ask'`, never
   applied inline, a stale `execute` trust row ignored) and runs only after the
   owner's Approve in the Desktop's Inbox → Actions strip, through the ordinary
   `Apply` claim (AGENT-05).

Once workbench N is deleted, every tool on a still-connected session — workbench
tool or not, read or write, `get_action` included — answers `workbench N no
longer exists` and writes nothing (`Registry.WorkbenchAlive`, the first check of
every call).

**The workbench tools in chats (2026-12-03, spec
`docs/superpowers/specs/2026-12-03-chat-workbench-parity-design.md` §1, asks
#2068, #2069, #2078).** Every workbench tool but the six that act for the
calling terminal session (`finish_session`, `set_session_target`,
`annotate_changes`, `send_to_session`, `start_session`,
`answer_review_question`, which stay on `project` only) is also on every chat
surface (`main`, `target`, `automation_editor`, `inbox_tuning`), with a new
read `list_workbenches` (chats only). A chat never runs one under
`DirectApply`: its writes are ordinary chat proposals (AGENT-01) — pending
behind the owner's Approve card unless the owner set that tool to `execute`
on that chat surface (`TrustSurfaces` lists every chat surface of a workbench
write tool, never `project`). The chat's binding carries the workbench its
context names (`tools.ResolveChatWorkbench`: target → its workbench,
automation → its workbench, spec review thread / "Not clear?" → the ask's,
Reviewer → its context's, New automation → `--chat-workbench N`), re-read on
every call (`Binding.WorkbenchIDFunc`); with none, the tool takes a required
`workbench_id` (`Tool.AcceptsWorkbenchArg`), and in a bound chat that argument
may only name the bound workbench. Rule 1 holds unchanged on the resolved
workbench: the registry resolves it (`workbenchArgOf`), checks it exists, and
the tool's own `Scope` then refuses every row outside it; a chat row keeps the
chat's context and pins the resolved id into its stored args, so `Apply`
re-checks it ("workbench N no longer exists" lands the row `failed`, nothing
executes). Beyond the workbench tools, a bound chat's workbench reaches only
`list_targets`, `get_target`, `search_knowledge` and `get_knowledge_document`,
which read as that workbench's session would — its own targets and folder
files, never another workbench's (owner decision ask #2118, 2026-12-04; see
PROJ-01 and PROJ-08 in `docs/inventory/workbench.md`); every other tool runs
as in a chat with none, and an unbound chat keeps the non-session scope.
A chat whose workbench is deleted keeps its other tools (the binding falls
back to none). `get_action` in a chat still shows only its own conversation's
rows.

DEV-06's scoping is a guardrail on Watchtower's own tools only: the agent runs
as the owner with a shell, so Claude Code's own permission prompt is the real
boundary. A workbench session also mounts the full read tool set plain
`watchtower mcp` does (`workbench.md`, "v1 limits and notes").
That read set includes the owner's DMs, transcripts, memory and writing
style, and the session's agent also holds Bash and WebFetch, so a prompt
injection in the folder could read them and send them off the machine. This
is an accepted risk (security review board #152, owner decision 2026-10-14,
ask #106 «Оставить как есть»): the reads are not narrowed for the workbench
surface, and the agent's own permission prompts remain the boundary.

Since 2026-10-12 (board #399) the mode also takes `--agent claude|codex`
(only with `--workbench`; any other value is refused). It changes no tool,
scope or apply rule: it only labels the agent's comments (`agent_label`) when
no Desktop terminal row resolves, the row's kind winning when one does. A
Codex session receives the server as launch flags
(`mcp_servers.watchtower-workbench`, `default_tools_approval_mode="approve"`,
owner decision D3, so codex does not ask per call), never through a persisted
registration. Codex's own approval prompt is then not a boundary for
Watchtower's tools; the three rules above are.

**Why locked:** This is the only place an external coding agent writes into
Watchtower without a per-call owner click. It is acceptable because the blast
radius is one workbench the owner created and bound to the very folder the agent
works in. A tool that wrote outside it, a non-workbench write tool visible on
this surface, or an External call would turn a folder-scoped board into an
unreviewed write path into the owner's whole app — or off the machine.

**Test guards:**
- `internal/tools/workbenches_test.go::TestDev06_WriteOutsideTheBoundProjectIsRefused` (every write aimed at another workbench's target/source/comment, a non-workbench target, or smuggling a `project_id` is refused; the other workbench's rows are byte-identical; no audit row)
- `internal/tools/registry_workbench_test.go::TestDev06_ExternalToolRefusedUnderDirectApply`
- `internal/tools/registry_approve_test.go::TestDev06_ProposeOnlyExternalToolLandsPendingUnderDirectApply` (one pending row bound to the workbench, never executed on propose even with a stale execute trust row; runs once after Approve), `TestDirectApply_ProposeOnlyToolStillNeedsTheSurface`; `internal/tools/slack_send_test.go::TestSendSlackMessage_ProjectSessionOnlyProposes`
- `internal/tools/workbench_docs_test.go::TestDev06_DocumentPathStaysInsideTheFolder` (`../`, nested `../`, absolute path, symlinked file, symlinked directory, missing file, wrong extension, directory, the folder itself — the check `ask_owner`'s `doc_path` goes through); supporting: `TestAskOwner_ReviewRefusesAnyFileItMustNotRead`, `TestReadInsideFolder_RefusesASymlinkOutOfTheFolder`, `TestAskOwner_SessionBinding` (`internal/tools`)
- `cmd/mcp_test.go::TestDev06_PlainMCPStaysReadOnly` (the boundary with DEV-01)
- supporting: `TestDirectApply_AppliesInlineWithAuditRow`, `TestDirectApply_RefusesToolNotOnTheSurface`, `TestScope_RunsInProposeAndAgainInApply`, `TestProjectBinding_DeletedProjectAnswersNoLongerExists` (`internal/tools`); `TestProjectMode_DeletedProjectEveryToolAnswersNoLongerExists`, `TestGetAction_ProjectSessionSeesOnlyItsRows` (`internal/mcp`); `TestMCPProjectMode_BindsTheProjectAndAppliesDirectly`, `TestMCPProjectMode_RefusesMissingProjectAndChat`, and the workbench-surface block of `TestBuildToolRegistry_PinsWriteToolsReadToolsAndSurfaces` (exact tool set; none External except `send_slack_message`, which must be propose-only) (`cmd`); the served names and the pre-rename rows: `TestWorkbenchMode_ListsThirtyToolsUnderTheCurrentNames`, `TestWorkbenchMode_ServesTheAskTools`, `TestWorkbenchMode_OldNamesAreUnknownAndOldRowsResolve` (`internal/mcp`), `TestCanonicalToolName_MapsTheRenamedWorkbenchTools`, `TestRegistryGet_ResolvesBothSpellings`, `TestLegacyName_RowStoredUnderAnOldNameStillApplies` (`internal/tools`); the pre-rename `mcp --project N` tombstone: `TestWorkbench_NoPreRenameCommandOrFlag` (`cmd`); the `--agent` flag (2026-10-12): `TestMCPWorkbenchMode_AgentFlagLabelsComments` (`cmd`), `TestAgentLabel_StoredRowApplyFallsBackToClaude` (`internal/tools`).

**Locked since:** 2026-09-29

## Changelog

- 2026-12-29 (connect assistant on the own browser, #3904, spec `docs/superpowers/specs/2026-12-29-connect-own-browser-design.md`, approved in ask #3359): DEV-01's note on `mcp --connect` is amended — in browser mode (`--connect-browser`) it opens the database for the browser grant, audit and saved logins only, still no data tools and no `agent_actions` row; the hidden verbs `browser connect-hosts` and `browser connect-grant` are named. No guard changed.
- 2026-12-20 (personal target hierarchy, spec `docs/superpowers/specs/2026-12-20-personal-target-hierarchy-design.md`, **owner approved in ask #1308**): DEV-01's scope gains one line — `--targets` is not the plain surface; `watchtower mcp --targets` is governed by AGENT-08. Plain `watchtower mcp` is unchanged and `TestDev06_PlainMCPStaysReadOnly` untouched. `integrate claude-code` now also registers `watchtower-targets` (`integrate remove` takes it out). No guard relaxed or renamed.
- 2026-12-18 (agent browser on WebKit, #3215, spec `docs/superpowers/specs/2026-12-18-webkit-agent-browser-design.md`, **owner approved in ask #2760**): the tools the registry has on DEV-06's workbench surface grow from seventy-two to **seventy-three** (the registry's count, not the length of the server's `tools/list`) — the read `browser_request` (`internal/tools/browser_request.go`), which files the owner's question about the sites an agent wants to browse and waits for the answer. It is not one of the thirty workbench tools, so that count and its guards stay. The workbench-surface block of `TestBuildToolRegistry_PinsWriteToolsReadToolsAndSurfaces` (`cmd/actions_registry_test.go`) names it, pins it as a read and keeps it off the main, target and reaction surfaces; of the chats only the big one (surface `main`, no context type) is offered it, and only a Claude chat with its built-ins (`TestBrowserRequestListedForClaudeChatsOnly`). Rule 2 (**owner approved in ask #2763**) records that `browser_request` files an ask and its grant row with no `agent_actions` row. Every other assertion unchanged, no guard relaxed.
- 2026-12-21 (lean agent context, #3123, spec `docs/superpowers/specs/2026-12-15-lean-agent-context-design.md`, **owner approved in asks #2677 and #2736**): the workbench skill is pack **v32**, a core of at most 14,000 characters (`TestWorkbenchSkill_CoreSizeBudget`, `TestWorkbenchSkill_CoreKeepsHardRules`); seven more sections are read through `load_skill` with `section`, among them Review rounds, Finishing a session and "Other agents of this workbench", which v31 kept in the body. The tool set is unchanged (DEV-06): no tool added or removed, only descriptions got shorter, and the new guard `cmd/tool_schemas_test.go::TestToolSchemasUnchanged` pins every registry tool's input schema without its descriptions. DEV-04 unchanged: the v31 text joins the adopt-by-digest list (`v31CoreSHA256`) and the fixtures (`testdata/watchtower-workbench-v31.md`). Guards whose phrase moved read it from the guide with the same assertions; none was renamed or relaxed.
- 2026-12-17 (workbench skill on demand, target #3174, spec `docs/superpowers/specs/2026-12-17-workbench-skill-on-demand-design.md`, **owner approved in ask #2718**): the workbench skill is pack **v31** (main's agent bus took v30) — its body keeps what nearly every session needs (37 519 → 26 398 bytes; the agent bus's "Other agents of this workbench" stays in the body, its guard reads the body); Tool reference, Setup, the design/spec/plan review bullets, Keeping the board in step with git and Images moved word for word to `internal/devpack/workbenchguide/watchtower-workbench.md`, embedded and served by `load_skill` with the new optional `section` (for `watchtower-workbench` it needs no skills directory). The tool set is unchanged (DEV-06). DEV-04 unchanged: the v30 text joins the adopt-by-digest list (`v30CoreSHA256`) and the fixtures (`testdata/watchtower-workbench-v30.md`). Guards whose phrase moved read it from the guide with the same assertions. The Stop hook names `load_skill watchtower-workbench, section "Keeping the board in step with git"`.
- 2026-12-15 (agent bus docs, #2965, spec `docs/superpowers/specs/2026-12-13-agent-bus-design.md`, ask #2498): DEV-06's text catches up with the bus — `send_to_session` queues for a stopped session too (no `not_running` refusal; `folder_gone` instead), `list_sessions` lists stopped sessions with `include_stopped` (live and starting rows first, before the limit), and the three bus tools are described; the old "live sessions only" wording is gone. Marker bump: the workbench skill is pack **v30**, with a section "Other agents of this workbench" (the directory, channels, claims, wakes and the owner-only `workbench wakes off`) and the bus tools' lines. The v29 text (main's, byte for byte) joins the adopt-by-digest list (`v29CoreSHA256`) and the DEV-04 fixtures (`internal/devpack/testdata/watchtower-workbench-v29.md`); new `internal/devpack/workbench_test.go::TestWorkbenchSkill_TeachesChannelsAndClaims`. No tool, count or guard changed; the watchtower-flow preset is unchanged.
- 2026-12-15 (main merged into the agent bus umbrella, #2965): counts only — main's `set_cache_folder` (twenty-seven) and the bus's `claim`, `post_to_channel` and `read_channel` together make DEV-06's workbench tool set **thirty**; the bus's 2026-12-13 entry below said twenty-eight before `claim` landed. `TestWorkbenchMode_ListsTwentySevenTools…`/`…ListsTwentyNineTools…` renamed in place to `…ListsThirtyTools…` (it names `record_decision`, `set_cache_folder`, `claim`, `post_to_channel` and `read_channel`); the workbench-surface block of `TestBuildToolRegistry_PinsWriteToolsReadToolsAndSurfaces` lists all of them. No guard relaxed.
- 2026-12-14 (worktree cleanup settings, target #2987, spec `docs/superpowers/specs/2026-12-13-worktree-cleanup-settings-design.md`, **owner approved in ask #2538**): DEV-06's workbench tool set grows from twenty-six to **twenty-seven** — the write tool `set_cache_folder` (`internal/tools/workbench_cache_folders.go`; workbench surface only, applied directly and audited, with the mandatory `reason`; it adds or removes a cache-folder row of the caller's own workbench only, runs the owner's add checks (a refused path or a git check that fails writes nothing), cannot change the cleanup mode or a detected kind, and removes only rows an agent added — a row the owner added or a detected kind is refused; PROJ-18 in `workbench.md`). `TestWorkbenchMode_ListsTwentySevenToolsUnderTheCurrentNames` (`internal/mcp/workbench_test.go`, renamed in place from `…ListsTwentySixTools…`) and `TestCanonicalToolName_MapsTheRenamedWorkbenchTools` count twenty-seven, only the counts changed; `pinProjectSurface` in `cmd/actions_registry_test.go` lists the tool on the workbench surface only. No guard relaxed.
- 2026-12-13 (agent browser, board #2816): no contract change — DEV-01's scope gains a note that `mcp --browser --workbench N` is the agent browser's own server (`watchtower-browser`, registered only by `watchtower browser enable`, other `mcp` flags refused), not this surface; its contracts are BROWSER-01..04 in `agent-browser.md`. The workbench server, `InstallWorkbench` and `registerWorkbenchMCP` are untouched.
- 2026-12-12 (main merged into the Watchman v2 umbrella, #2732 with board #1260 and ask #1168): marker bump only — the workbench skill is pack **v29**: main's v28 text plus #2732's `doc_type: design` and the order design, spec, plan (the umbrella's own v27 never reached main). The v28 text joins the adopt-by-digest list (`v28CoreSHA256`) and the DEV-04 fixtures (`internal/devpack/testdata/watchtower-workbench-v28.md`). No tool, contract or guard changed; the watchtower-flow preset is v16.
- 2026-12-12 (no-link-fetch, spec `docs/superpowers/specs/2026-12-10-no-link-fetch-design.md`, **owner approved in ask #1168**): marker bump only — the workbench skill is pack **v28**: its `search_knowledge` line keeps only the image half of the media reader line (`kb.MediaReaderLine`), since Watchtower never opens links and no link summary exists. The v27 text (board #1260) joins the adopt-by-digest list (`v27CoreSHA256`) and the DEV-04 fixtures (`internal/devpack/testdata/watchtower-workbench-v27.md`). No tool, contract or guard changed; the watchtower-flow preset stays v15.
- 2026-12-11 (board #1260): marker bump only — the workbench skill is pack **v27**: the `ask_owner` line names a decision that needs a document (`kind: review`, `doc_path`, `doc_type: other` and `questions`); **When to ask** says a decision whose context does not fit the 2000-character summary goes into a `.md` file of the folder filed as such a review (without `doc_type: other` a file under `specs/` or named `*-design.md` counts as a spec, gets the independent reviewer and needs Approve); **The answer** says a review with questions answered without a verdict is a decision, acted on as a question's. The v26 text joins the adopt-by-digest list (`v26CoreSHA256`) and the DEV-04 fixtures (`internal/devpack/testdata/watchtower-workbench-v26.md`). No tool, contract or guard changed; the watchtower-flow preset is unchanged.
- 2026-12-10 (checkpoints, board #2732, spec `docs/superpowers/specs/2026-12-10-watchman-checkpoints-design.md` §4): marker bump only — the workbench skill was pack **v27** on the umbrella (shipped as v29, above) and the watchtower-flow preset **v16**: both name `doc_type: design` and the order design, spec, plan that `ask_owner` keeps. The v26 text joins the adopt-by-digest list (`v26CoreSHA256`) and the DEV-04 fixtures (`internal/devpack/testdata/watchtower-workbench-v26.md`). No tool, contract or guard changed.
- 2026-12-07 (board #1170): marker bump only — the workbench skill is pack **v26**: a short **Your replies** section asks the session agent to put the gist of a reply (the outcome, or the one thing the owner must read or do) in bold, one phrase or sentence per message, since the session chat renders Markdown. The v25 text joins the adopt-by-digest list (`v25CoreSHA256`) and the DEV-04 fixtures (`internal/devpack/testdata/watchtower-workbench-v25.md`). No tool, contract or guard changed; the watchtower-flow preset stays v15.
- 2026-12-04 (session decisions journal, #2640, spec `docs/superpowers/specs/2026-12-04-session-decisions-design.md`, **owner approved in ask #2123**): DEV-06's workbench tool set grows from twenty-five to **twenty-six** — the write tool `record_decision` (`internal/tools/workbench_decisions.go`; workbench surface only, applied directly and audited, with the mandatory `reason`; it only inserts into `session_decisions`, SDEC-01/SDEC-02 in `workbench.md`). `TestWorkbenchMode_ListsTwentyFiveToolsUnderTheCurrentNames` renamed in place to `…ListsTwentySixTools…` (it also names the tool) and `TestCanonicalToolName_MapsTheRenamedWorkbenchTools` counts twenty-six, only the counts changed; the workbench-surface block of `TestBuildToolRegistry_PinsWriteToolsReadToolsAndSurfaces` lists the tool and keeps it off the automation surface. No guard relaxed.
- 2026-12-03 (chat workbench parity, board #2595 Task 2, spec `docs/superpowers/specs/2026-12-03-chat-workbench-parity-design.md` §1, **owner approved in asks #2068, #2069, #2078**): the workbench tools join the chat surfaces as described in the paragraph above — never under `DirectApply`, a proposal (or the owner's per-surface `execute` trust) like every chat write; the six terminal-session tools and the tuning tools stay on `project` only; `get_ask` delivers only from a workbench session. **Guard relaxed:** the workbench-surface block of `cmd/actions_registry_test.go::TestBuildToolRegistry_PinsWriteToolsReadToolsAndSurfaces` no longer asserts "project-surface only" for the chat-capable workbench tools (it now pins their exact surfaces — `project` plus every chat — and `AcceptsWorkbenchArg`, and keeps the session and tuning tools project-only); `internal/tools/workbenches_test.go::TestProjectTools_AllOnProjectSurfaceNeverExternal` and `internal/tools/workbench_asks_test.go::TestAskTools_AreWorkbenchTools` pin the same split. The DEV-06 mode itself (`mcp --workbench N`: its tool set, `DirectApply`, scoping, `TestWorkbenchMode_ListsTwentyFiveToolsUnderTheCurrentNames`) is unchanged; `TestMCPChatOptions_NoChatSurfaceBindsDirectApply` is unchanged. New guards: `internal/tools` `TestListFor_UnboundChatOffersWorkbenchToolsWithArg`, `TestWorkbenchTool_UnboundChatScopesWorkbenchID`, `TestWorkbenchTool_BoundChatRejectsOtherWorkbench`, `TestWorkbenchTool_ApplyRechecksWorkbench`, `TestTrustSurfaces_WorkbenchToolsOnChatSurfaces`, `TestGetAsk_ChatReadDoesNotDeliver`, `TestChatWorkbench_ResolvesTargetAutomationAndAsk`, `TestChatWorkbench_NewAutomationHint`, `TestChatBinding_DeletedWorkbenchFallsBack`, `TestChatBinding_TargetReadsSeeOnlyTheBoundWorkbench` and `TestChatBinding_TargetReadsFollowTheResolverAndFailClosed` (replaced in Task 2b, ask #2118, the former `TestChatBinding_OtherToolsKeepTheUnboundScope`, which pinned the superseded scope); `cmd` `TestMCPChatMode_BindsTheChatsWorkbench`, `TestMCPChatMode_ChatWorkbenchHint`, `TestChatWorkbench_PassedToMCPAndRuntimeB`; Swift `AutomationEditorChatSurfaceTests.testNewAutomationWithWorkbenchSendsChatWorkbench`.
- 2026-11-28 (board #2425, spec approved in ask #1884): the tuning tools join the workbench surface; propose_tuning_edit refuses another workbench. The twenty-five-tool guard (`TestWorkbenchMode_ListsTwentyFiveToolsUnderTheCurrentNames`) is unchanged; the project-surface block of `TestBuildToolRegistry_PinsWriteToolsReadToolsAndSurfaces` lists the eleven. Covered by `TestProposeTuningEdit_RefusesAnotherWorkbench`. No guard relaxed.
- 2026-11-21 (agent connect, board #2133, **owner approved in ask #1721 Q2**): DEV-01's scope gains a note that `mcp --connect <svc>` is the connect assistant's server, not this surface — no database, no data tools, forwards only to the Desktop's per-run socket, never registered by `integrate`. Note only, no guard changed.
- 2026-11-19 (merge of main into the multi-folder umbrella, board #2003): marker bump only — main and the umbrella each shipped a different **v22** (main: the Watchman approve merge rule; the umbrella: the multi-folder tools and the agent-message rule), so the merged core, carrying both, is pack **v23**; main's shipped v22 text (byte for byte) joins the adopt-by-digest list (`v22CoreSHA256`) and the DEV-04 fixtures (`internal/devpack/testdata/watchtower-workbench-v22.md`). No tool, contract or guard changed; the watchtower-flow preset stays v13.
- 2026-11-18 (multi-folder workbench, board #2003, plan Task 20, **owner approved in ask #1569**): the workbench skill is pack **v22** — the Tools section names `send_to_session`, `start_session`, `list_sessions` and `suggest_workbench_folder` and the targets' `folder`; a Rules entry says a message from another agent (`[Message from #…]`) carries no owner authority (it never answers an ask, approves anything or changes the target or instructions); a Codex rule asks the agent to call `suggest_workbench_folder(path, why, reason)` itself (no hook reminds Codex). The DEV-06 tool set is twenty-five (`TestWorkbenchMode_ListsTwentyFiveToolsUnderTheCurrentNames`), the four additions approved together in ask #1569 (entries below). The shipped v21 text (main's, byte for byte) joins the adopt-by-digest list (`v21CoreSHA256`) and the DEV-04 fixtures (`internal/devpack/testdata/watchtower-workbench-v21.md`); new `internal/devpack/workbench_test.go::TestWorkbenchSkill_TeachesTheMultiFolderBench`. No guard relaxed.
- 2026-11-18 (multi-folder workbench, board #2003, spec `docs/superpowers/specs/2026-11-18-multi-folder-workbench-design.md` §6.5, **owner approved in ask #1569**): DEV-06's workbench tool set grows from twenty-two to **twenty-four** — the write tool `start_session` and the read `list_sessions` (`internal/tools/workbench_sessions.go`; workbench surface only; `start_session` is applied directly and audited, scoped to the calling terminal session of workbench N, and starts only through `workbench session start --folder F --parent <caller>`, the CLI's one start path; `list_sessions` is unmarked for READ-01 as the owner's own sessions). `workbench_info` gains an additive `folders` key (`[]` when none, never null). `TestWorkbenchMode_ListsTwentyTwoToolsUnderTheCurrentNames` renamed in place to `…ListsTwentyFourTools…` and `TestCanonicalToolName_MapsTheRenamedWorkbenchTools` counts twenty-four, only the counts changed; the workbench-surface block of `TestBuildToolRegistry_PinsWriteToolsReadToolsAndSurfaces` lists both tools and keeps `start_session` off the automation surface. No guard relaxed.
- 2026-11-18 (multi-folder workbench, board #2003, spec `docs/superpowers/specs/2026-11-18-multi-folder-workbench-design.md` §6.7, §5 "goes up by four tools", **owner approved in ask #1569** — the plan's Global Constraints name the four tools): DEV-06's workbench tool set grows from twenty-four to **twenty-five** — the write tool `suggest_workbench_folder` (`internal/tools/workbench_folder_suggest.go`; workbench surface only, applied directly and audited, with the mandatory `reason`; it only files an owner ask of kind `folder` — the owner's answer, through the Desktop and the CLI, is what writes `workbench_folders`, `workbench_folder_declines` or `session_outside_touches.quiet`). `TestWorkbenchMode_ListsTwentyFourToolsUnderTheCurrentNames` renamed in place to `…ListsTwentyFiveTools…` and `TestCanonicalToolName_MapsTheRenamedWorkbenchTools` counts twenty-five, only the counts changed; the workbench-surface block of `TestBuildToolRegistry_PinsWriteToolsReadToolsAndSurfaces` lists the tool and keeps it off the automation surface. No guard relaxed.
- 2026-11-18 (multi-folder workbench, board #2003, spec `docs/superpowers/specs/2026-11-18-multi-folder-workbench-design.md` §6.6, **owner approved in ask #1569**): DEV-06's workbench tool set grows from twenty-one to **twenty-two** — the write tool `send_to_session` (`internal/tools/workbench_messages.go`; workbench surface only, applied directly and audited, scoped to the calling terminal session of workbench N; it only queues a `session_messages` row, the daemon delivers it, PROJ-23). `TestWorkbenchMode_ListsTwentyOneToolsUnderTheCurrentNames` renamed in place to `…ListsTwentyTwoTools…` and `TestCanonicalToolName_MapsTheRenamedWorkbenchTools` counts twenty-two, only the counts changed; the workbench-surface block of `TestBuildToolRegistry_PinsWriteToolsReadToolsAndSurfaces` lists the new tool and keeps it off the automation surface. No guard relaxed.
- 2026-11-11 (tuning chat, board #1517; spec D15, ask #999): **DEV-04 extended, no guard relaxed.** The pack overlay renders into the shipped digest, so a rendered copy is not drift and an upgrade carries it; a hand-edited copy stays drifted and untouched by every re-render. Guards added in `internal/devpack/overlay_test.go` and `internal/coach/apply_test.go`; the four DEV-04 guards unchanged.
- 2026-11-08 (spec review open-ended loop and Discuss threads, board #1036, spec `docs/superpowers/specs/2026-11-08-spec-review-discuss-design.md`, **owner approved in ask #593**): DEV-06's workbench tool set grows from twenty to **twenty-one** — the write tool `answer_review_question` (`internal/tools/workbench_spec_review_question.go`; workbench surface only, applied directly and audited, scoped to an open question of the calling session's own ask in workbench N; the spec names it the twentieth tool, written before `set_session_target` landed). The workbench skill is pack **v20** (the question line and the tool); the v19 text joins the adopt-by-digest list and the DEV-04 fixtures. `TestWorkbenchMode_ListsTwentyToolsUnderTheCurrentNames` renamed in place to `…ListsTwentyOneTools…` (the guard list above named a stale `…Eighteen…` and now names it), only the count changed; the workbench-surface block of `TestBuildToolRegistry_PinsWriteToolsReadToolsAndSurfaces` lists the new tool. No guard relaxed.
- 2026-11-18 (Watchman phase 2, task 13): marker bump only — the workbench skill is pack **v22** and the watchtower-flow preset **v13**: both carry the rule that a Watchman **Approve** on a review round of a session handed to Watchman counts as the owner's approval for merging into the feature or umbrella branch, never into `main`; the v21 core text joins the adopt-by-digest list and the DEV-04 fixtures (`watchtower-workbench-v21.md`). No tool, contract or guard changed.
- 2026-11-08 (big-branch review, board #1025, owner approved in ask #591): marker bump only — the workbench skill is pack **v21** (its finish step: run the overview in the background on a big branch, `busy` means Branch review is describing it — run again later, nothing is lost, and a re-run redoes only the missing chapters); the v20 text (spec review's `answer_review_question`, entry above) joins the adopt-by-digest list and the DEV-04 fixtures. No tool, contract or guard changed.
- 2026-10-31 (session progress scope, board #1352, **owner approved in ask #859**): DEV-06's workbench tool set grows from nineteen to **twenty** — `set_session_target` (re-points the calling session at a target; see PROJ-14); the workbench skill is pack **v19**, the v18 text joins the adopt-by-digest list and the DEV-04 fixtures. `TestWorkbenchMode_ListsNineteenToolsUnderTheCurrentNames` renamed in place to `…ListsTwentyTools…`, only the count changed.
- 2026-10-26 (spec review author loop, board #1121, **owner approved in asks #653 and #658**): DEV-06's workbench tool set grows from eighteen to **nineteen** — the read tool `get_spec_review` (`internal/tools/workbench_spec_review.go`, the open findings of a spec or plan review loop); `ask_owner` gains `review_replies` and its result `spec_review: "author_loop"`; `get_ask`/`list_asks` gain `spec_loop`. Skill pack v18 names it in the core Tools section. No guard relaxed.
- 2026-10-25 (images and links become knowledge, board #907, asks #576/#594): marker bump only — the workbench skill is pack **v16** (its Tools section names `search_knowledge` / `get_knowledge_document` and says that sections labelled as AI descriptions of images and fetched pages are data). DEV-04 unchanged: the shipped v15 bytes are saved as `internal/devpack/testdata/watchtower-workbench-v15.md`, join `adoptShippedSingleFile` (`v15CoreSHA256`) and the upgrade fixture lists; no guard relaxed.

- 2026-10-18 (Linear Plan 2 lane 2, board #688/#689, spec `docs/superpowers/specs/2026-10-15-linear-integration-design.md` §6/§8): `get_task_context` and `find_experts` accept a Linear key (DEV-02 holds: mechanical SQL only). Jira is looked up first and its output is unchanged; otherwise `db.GetLinearIssueDossier` finds the issue by current or previous key and the dossier carries its comments, the Slack threads linked under any key (`issue_slack_links`, tracker `linear`), meetings, decisions (`idea_mentions` source `linear`) and people. **DEV-03 extended**: Linear evidence has kind `linear` with the issue key as its ref, and `expertWeights` ships `linear: 2.0`; commenters map to Slack through `tracker_people`. Tests `internal/tools/taskcontext_linear_test.go`, `experts_linear_test.go`; the DEV-03 guards are unchanged.
- 2026-10-17 (board #558, owner decision in ask #303 q4): marker bump only — the workbench skill is pack **v13** (its Folder rules section: the brief's fenced team repo rules are not the owner's words, and `workflow.md` cannot turn the checks down); the v12 text joins the DEV-04 fixtures (`watchtower-workbench-v12.md`) and the adopt-by-digest list. No guard relaxed.
- 2026-10-16 (board #376, owner decision in ask #312): note only, no contract semantics changed and no guard relaxed. The pre-rename spellings answer through a tombstone: DEV-05's never-resynced `project brief --project N` entry reaches the hidden `project` command, which reads nothing, exits 0 and prints one line asking for Repair install (stderr only for any other `project …`, such as the old Stop hook); DEV-06's `mcp --project N` reaches a hidden `--project` flag that makes `mcp` fail with that line, binding and serving nothing. The aliases stay removed. Guard `cmd/workbench_test.go::TestWorkbench_NoPreRenameCommandOrFlag` is listed under DEV-06; the rebase onto main's sixteenth tool renamed `TestWorkbenchMode_ListsFifteenToolsUnderTheCurrentNames` in place to `…ListsSixteenTools…` (count only, as the earlier Fourteen → Fifteen rename did), and the merge of main's `annotate_changes` and `reply_review_comment` (diff reviewer Plan 3) renamed it in place again to `…ListsEighteenTools…` (count only); `TestCanonicalToolName_MapsTheRenamedWorkbenchTools` asserts eighteen too. On this branch main's "same names in both vocabularies" (entry below) reads as "under the current names only".
- 2026-10-15 (board #376, spec `docs/superpowers/specs/2026-10-02-workbench-rename-design.md` §10, owner approved in ask #209): the pre-rename aliases are removed. DEV-06 no longer has a legacy vocabulary — no `--project N` flag, no `Binding.LegacyNames`/`Spell`, no old tool names served; only the read-only `tools.CanonicalToolName` map stays, so an `agent_actions` row stored under an old name still resolves, applies and reads under the current name. DEV-01's scope sentence and its guard note drop `--project`; DEV-05's hook amendment says a never-resynced folder's `project brief --project N` entry no longer runs until a resync (the Desktop's Repair) replaces it, and the removal still takes our pre-rename entries. Guards: `TestMCPProjectMode_LegacyFlagServesTheOldToolNames` is removed with the flag it pinned; `TestWorkbenchMode_EachVocabularyListsFifteenToolsUnderItsOwnNames` → `TestWorkbenchMode_ListsFifteenToolsUnderTheCurrentNames`, `TestWorkbenchMode_AskToolsServedUnderTheSameNamesInBothVocabularies` → `TestWorkbenchMode_ServesTheAskTools`, `TestLegacyMode_WritesRecordTheCanonicalNameAndOldRowsResolve` → `TestWorkbenchMode_OldNamesAreUnknownAndOldRowsResolve` (an old name is now an unknown tool; the old-row half is kept), `TestLegacyName_WriteRecordsTheCanonicalName` is removed (no session writes under an old name any more; the existing `TestLegacyName_RowStoredUnderAnOldNameStillApplies` now pins the old-row path), and `TestLegacyWorkbenchToolNames_CoverTheRenamedWorkbenchTools` → `TestCanonicalToolName_MapsTheRenamedWorkbenchTools`, both now listed. The fifteen-tool set, the scoping rules and the other guards are unchanged.
- 2026-10-15 (board #778, owner decision in ask #281): wording only, no contract semantics changed. DEV-05's list of Desktop flows that run `integrate claude-code --workbench N` names **Open Folder** instead of New Workbench — the Desktop's one entry point to a workbench now; the install it runs is the same.
- 2026-10-14 (Automations P1 Task 5b, ask #277): note only — the DEV-01 telemetry-write exception narrows. `memory_open` writes no `memory_node_stats` bump on the `automation` surface, and `buildAutomationRegistry` mounts `memory_map`/`memory_open`/`memory_recall` for automations without the recall-compare shadow handle (no shadow row). The D23 automation reads (`list_inbox`, `list_calendar_events`, …) and `get_writing_style` stay out of `tools.ReadTools()`, so the dev surface is unchanged. No guard changed.
- 2026-10-14 (session cleanup, board #535, spec `docs/superpowers/specs/2026-10-12-session-cleanup-design.md` §11, owner approved 2026-10-12, ask #193): the workbench skill is pack **v8** (`x-watchtower-pack: v8`; `origin/main` already shipped v7 with board #399, so the spec's "v7" became the next free version) — "Finishing a session" gains a cleanup step before `finish_session`: leave any worktree, `git fetch`, run the brief's `Cleanup:` command, then the same command with `--apply` when it lists anything to remove (`--worktree`/`--branch` for what the list misses), never remove a worktree or branch by hand, and carry the command's `summary` line into the finish summary, which keeps the `finish_session` schema's limit (2–3 lines, at most 4) with the cleanup line counted within it; a refused (exit 2) or failed (exit 1) plan is reported, not retried with other flags, and with no `Cleanup:` line in the brief the step is skipped and the summary says cleanup was not available. One text serves both agents, so the Codex copy in `.agents/skills` follows. The shipped v7 text joins the DEV-04 re-install fixtures (`watchtower-workbench-v7.md`), so an un-edited v1–v7 copy is updated by resync/Repair and an edited one is kept. The same install (board #535, PR #251) adds one `permissions.allow` rule to the folder's `.claude/settings.local.json`, `Bash(<bin> workbench cleanup:*)`, so the step runs in auto mode: `<bin>` is the hooks' absolute binary, quoted only when it holds an unsafe character (the same text as the brief's `Cleanup:` command); install, removal and status take no workbench id for it; only a rule whose bin is an absolute path with the basename `watchtower` is ours — a bare or relative form is the owner's and is never rewritten or removed. That rule is a settings entry, not a DEV-04 artifact: its contract is PROJ-04/PROJ-02 in `workbench.md`. No DEV-04 wording change; no guard relaxed.
- 2026-10-14 (security review board #146/#152, owner decision in ask #106): note only, no contract semantics changed. DEV-06 now names the full read set on the workbench surface (DMs, transcripts, memory, writing style next to an agent with Bash/WebFetch) as an accepted risk rather than leaving it implicit.
- 2026-10-12 (board #399, Codex as a Workbench agent, spec `docs/superpowers/specs/2026-10-12-codex-workbench-agent-design.md`, owner approved in ask #189): note only, no contract semantics changed. DEV-05's hook amendment covers a Codex session's hooks, which arrive as launch flags of the owner-started session and are trusted by `integrate codex`. DEV-06 gains the `--agent claude|codex` flag (comment labels only; tools, scope and apply unchanged) and notes that a Codex session approves Watchtower's tools without a per-call prompt (D3). The workbench skill is pack **v7** (names both tool spellings and Codex's `request_user_input`).
- 2026-10-11 (owner asks v2, board #395, spec `docs/superpowers/specs/2026-10-10-owner-asks-v2-design.md` Part 7): the workbench skill is pack **v6** (`x-watchtower-pack: v6`; `origin/main` already shipped v5 with board #499, so the spec's "v5" became the next free version) — "Asking the owner" teaches the Chat / Quick / Full levels, a do-not-ask list, one ask with up to 4 questions, re-filing a withdrawn ask only as a revision with `changes`, and asks raised from chat (`origin: chat`); the `ask_owner` line names `level`. The shipped v4 and v5 texts join the DEV-04 re-install fixtures (`watchtower-workbench-v4.md`, `-v5.md`), so an un-edited v1–v5 copy is updated by resync/Repair and an edited one is kept. No DEV-04 wording change; no guard relaxed. DEV-06's `ask_owner` gains the optional `level` argument and the `level`/`level_note`/`hint` result keys, `get_ask`/`list_asks` add `level`, `origin` and `chat_asked_at`; the tool set is unchanged.
- 2026-10-24 (board #947, **owner approved in ask #550**): `finish_session` gains an optional `handover_ask_id` and two read-only gates (PROJ-14 in `workbench.md`); the tool count and surfaces are unchanged and no guard is relaxed. The workbench skill is pack **v14**.
- 2026-10-16 (diff reviewer Plan 3, board #328, **owner approved in ask #214**): DEV-06's workbench tool set grows from sixteen to **eighteen** — `annotate_changes` (`internal/tools/workbench_review_annotate.go`: the agent's line notes and reading-order chapters for the reviewer, checked against a fresh snapshot of the session's folder and stored in `review_notes`, replacing the session's earlier ones; needs a `terminal_sessions` row of workbench N named by `WATCHTOWER_TERMINAL_SESSION_ID`) and `reply_review_comment` (`workbench_review_reply.go`: a reply to one sent comment of workbench N, optionally resolving it and its open copy). Both are `AccessWrite` tools on the workbench surface, applied directly and audited like `finish_session`; rule 1 names their scoping. Same names in both vocabularies. The cited guard `TestWorkbenchMode_EachVocabularyListsFifteenToolsUnderItsOwnNames` keeps its historical name; it now asserts eighteen, and the workbench-surface block of `TestBuildToolRegistry_PinsWriteToolsReadToolsAndSurfaces` names both tools. No guard relaxed. The workbench skill is pack **v12** (PROJ-04 in `workbench.md`; v11 went to board #267 on main first).
- 2026-10-16 (diff reviewer, board #328, spec review ask #179): DEV-06's workbench tool set grows from fifteen to **sixteen** — `get_review` (`internal/tools/workbench_review.go`, a read of the session workbench's sent rounds whose only write is the unaudited `sent → delivered` mark, like `get_ask`: an AGENT-06 scope exception). The cited guard `TestWorkbenchMode_EachVocabularyListsFifteenToolsUnderItsOwnNames` keeps its historical name; it now asserts sixteen.
- 2026-10-03 (workbench session report, spec `docs/superpowers/specs/2026-10-03-workbench-session-report-design.md`; owner-approved via asks #2 and #4): DEV-06's workbench tool set grows from fourteen to **fifteen** — `finish_session` (a workbench write, applied directly and audited like the others; `summary` 1–600 runes in at most 4 lines, optional `target_id` of workbench N) marks the calling terminal session finished. Rule 1 names its session resolution: only a `terminal_sessions` row of workbench N named by `WATCHTOWER_TERMINAL_SESSION_ID`, else it is refused with `finish_session needs a Watchtower terminal session` before any row or audit row (PROJ-14 in `workbench.md`). `update_target`, `create_targets`, `add_comment` and `ask_owner` now also link their targets to that session, best-effort after their own write (PROJ-14). `TestWorkbenchMode_EachVocabularyListsFourteenToolsUnderItsOwnNames` was renamed in place to `…FifteenTools…` (count only); no guard relaxed.
- 2026-10-03 (workbench owner asks, spec `docs/superpowers/specs/2026-10-03-workbench-owner-asks-design.md`). **Approved by the owner (spec Parts 4 and 9):** DEV-06's workbench tool set changes from eleven to **fourteen** — `attach_document` is removed (documents were replaced by asks; `list_comments`' `document_id` is refused with "documents were replaced by asks — use ask_owner (kind review)") and `ask_owner`, `get_ask`, `list_asks`, `withdraw_ask` are added under the same names in both vocabularies (no legacy spelling). Rule 1 now names asks instead of documents and restates the document-path rule for `ask_owner`'s `doc_path` (the check `TestDev06_AttachDocumentStaysInsideTheFolder` pinned for `attach_document`, now pinned on `ResolveWorkbenchDocumentPath` itself as `TestDev06_DocumentPathStaysInsideTheFolder`, which also accepts `.markdown`; the old guard's "a refused attach writes no audit row" assertion went with the tool, and `TestAskOwner_RefusesBadInputWithoutWriting` pins the same for asks). `TestWorkbenchMode_EachVocabularyListsElevenToolsUnderItsOwnNames` was renamed in place to `…FourteenTools…` (count only). No guard relaxed beyond the removed tool. **Implementation rulings, pending owner confirmation:** rule 2's exception for `get_ask`'s unaudited `delivered` write (with the matching AGENT-06 scope note in `agent-actions.md`), and rule 1's ask session binding (bound only when `WATCHTOWER_TERMINAL_SESSION_ID` names a row of workbench N, else session-less).

- 2026-10-02 (Workbench rename, spec `docs/superpowers/specs/2026-10-02-workbench-rename-design.md`): Projects is renamed **Workbench**. DEV-06 is reworded with the same meaning — `watchtower mcp --workbench N`, registered as `watchtower-workbench`, still exactly eleven tools on the `project` surface under `DirectApply`, scoped to one workbench; the hidden legacy `--project N` serves the same tools with the five renamed ones under their old names and records the canonical name in the audit row (new tests `TestWorkbenchMode_EachVocabularyListsElevenToolsUnderItsOwnNames`, `TestLegacyMode_WritesRecordTheCanonicalNameAndOldRowsResolve`, `TestMCPProjectMode_LegacyFlagServesTheOldToolNames`). DEV-01's scope sentence names `--workbench` and `--project`. DEV-04 now names the workbench skill's embed (`workbenchskill/*/SKILL.md`) and the resync's removal of the legacy skill through the same marker/digest rule. DEV-05's amendment names the renamed hook commands and also lists the `Stop` hook installed since PROJ-07 (2026-10-01), which it had not named; a resync replacing our own legacy hook entry is still the explicit CLI/Desktop opt-in. Guard file paths updated; no guard test renamed or relaxed.
- 2026-10-02 (board #166, Slack send): DEV-06 rule 3 amended by owner decision — an External tool that opts into `ProposeUnderDirectApply` (only `send_slack_message`) is recorded pending in a workbench session and sent after the owner's Approve in the Desktop; it is still never applied inline. `TestDev06_ExternalToolRefusedUnderDirectApply` is unchanged and green; the registry pin's "nothing External on the project surface" assertion now names the one propose-only exception and requires the flag on it. New guards listed above. The project surface also gains the read tool `get_writing_style` (not in `ReadTools()`, so plain `watchtower mcp` is unchanged, DEV-01).

- 2026-10-01 (board target #160): DEV-05's 2026-09-29 amendment no longer says the brief "only reads" without qualification — inside a session the Desktop's embedded terminal launched, the `SessionStart` hook also stores the conversation's session id on that `terminal_sessions` row after `/clear`, `/compact`, a resume or a fork (see `projects.md` changelog); approved by the owner 2026-10-01. Still pull-only: no new hook, no daemon phase, no output change. No guard tests changed.
- 2026-09-30 (fix wave 2 of PR #30): DEV-06's Observable now says `get_action` answers `project N no longer exists` after a delete too (it skipped the liveness check before; `Registry.ProjectAlive` is exported for it), and states that DEV-06 is a guardrail on Watchtower's tools only — Claude Code's permission prompt is the real boundary. `TestGetAction_ProjectSessionSeesOnlyItsRows` now also pins the `context_id` clause with a second project's row. No guard relaxed.
- 2026-09-29: the Projects POC's install lands on the DEV-04 installer rules unchanged — the `watchtower-project` skill carries the `x-watchtower-pack` marker and `.watchtower-shipped` digest and is embedded separately (`//go:embed projectskill/*/SKILL.md`; `workbenchskill/*/SKILL.md` since the 2026-10-02 rename), so plain `integrate claude-code` never installs it; `integrate remove --project N` deletes only marker-carrying files, our own `SessionStart` entry and the exclude lines it added. No DEV-01..05 semantics beyond Task 9's DEV-01/DEV-05 amendments and the new DEV-06 changed.
- 2026-09-29 (Projects POC, spec `docs/superpowers/specs/2026-09-29-project-board-poc-design.md` §4.2/§4.3/§7, owner decision D5): **DEV-06 added** (Enforced) — `watchtower mcp --project N`, this surface's one writable mode: eleven project tools on the `project` registry surface, applied directly under `tools.Binding.DirectApply` with an `agent_actions` audit row, scoped to project N, never an `External` tool. **DEV-01 amended**: "read-only forever" is scoped to `watchtower mcp` without `--project`; no DEV-01 guard changed, and `TestDev06_PlainMCPStaysReadOnly` joins its guard list. **DEV-05 amended**: the `SessionStart` hook installed by `integrate claude-code --project N` is the explicit CLI opt-in the contract requires (the installer itself lands in Phase 3). `Registry.CallRead` now takes the caller's `Binding` (dev mode passes the zero value, so its reads are unchanged), and `get_target` answers "no target with id N" for a project target outside that project's session (PROJ-01, `projects.md`).
- 2026-09-14: **inbox demolition** (spec `docs/superpowers/specs/2026-09-14-inbox-demolition-design.md`) — the pack is now **three skills, not four**. `list_situations`/`get_situation` (`internal/tools/situations.go`) are deleted along with the situations pipeline, and the `watchtower-whats-changed` skill, which was built entirely on those two tools, is removed from `internal/devpack/skills/` rather than left pointing at a table frozen on 2026-09-06 (audit finding L4). DEV-01's `TestNoToolMutatesDatabase` call list and DEV-02's Observable/grep drop the two tools; DEV-05's skill list drops the skill. **No contract semantics changed and no guard relaxed** — the installer needs no special handling for a shipped file that leaves the pack (DEV-04: `integrate status` reports it, `integrate remove` deletes only marker-carrying files), and the pack-install guards in `internal/devpack/install_test.go` are untouched. A "what changed" skill over Catch-Up would need Catch-Up exposed as a read tool first — a follow-up, not this spec.
- 2026-09-07: read-tool migration slice 2b — the dependency-carrying read tools
  (`memory_map`/`memory_open`/`memory_recall`, `load_skill`) moved from the last
  per-domain `internal/mcp` handlers (`memory.go`, `skills.go`, both deleted)
  into `internal/tools` (`memory.go`, `skills.go`), registered via
  `tools.DependentReadTools` in `NewServer` because they carry vault/skills/shadow
  dependencies that keep them out of the zero-arg `tools.ReadTools()` list.
  `internal/mcp` is now a thin lister with no domain handlers. No contract
  semantics, guard tests, or gates changed: `query_only=ON`,
  `TestNoToolMutatesDatabase` (memory/skills deliberately still outside its call
  list), and the memory telemetry-write exception behave exactly as before —
  proven by the unchanged `internal/mcp/{memory,skills,server}_test.go` passing
  through the registry adapter, plus new direct-`CallRead` unit tests in
  `internal/tools/{memory,skills}_test.go` (including the read-only-connection
  graceful-bump path the integration tests never exercised).
- 2026-09-06: read-tool migration — every pure-`db` read tool moved from
  per-domain `internal/mcp` handlers into the `internal/tools` registry
  (`tools.ReadTools()`), dispatched through `Registry.CallRead`; `internal/mcp`
  became a thin lister over it. DEV-01's and DEV-02's Observables were updated to
  point at `internal/tools` and to note that dev-mode reads are now
  registry-sourced. No contract semantics, guard tests, or gates changed — the
  `query_only=ON` fence and `TestNoToolMutatesDatabase` are the same. `memory_*`
  and `load_skill` stay in `internal/mcp` pending a later slice.
- 2026-09-04: DEV-01's Observable gains a paragraph noting the chat-mode MCP
  server (`--chat`) as a separate entry point governed by AGENT-01/02
  (`docs/inventory/agent-actions.md`); no contract semantics, guard tests, or
  gates on this surface changed.
- 2026-08-09: file created with 5 contracts (DEV-01..05), all Enforced.
  Introduced by the Developer Surface feature (spec
  `docs/superpowers/specs/2026-08-09-dev-knowledge-base-design.md`), which
  exposes Watchtower's product data to a developer's coding agent via three
  new MCP tools, a four-skill pack embedded in the binary, and a
  `watchtower integrate` control-layer command.
- 2026-10-24 (board #964, Branch review polish, ask #559): marker bump only — the workbench skill is pack **v14** (Review rounds: an approved round means finish the branch, `get_review` `outcome`); the v13 text joins the DEV-04 fixtures (`watchtower-workbench-v13.md`) and the adopt-by-digest list. No guard relaxed.
- 2026-12-13 (agent bus channels, #2965, spec `docs/superpowers/specs/2026-12-13-agent-bus-design.md` §4.2/§8): DEV-06's workbench tool set grows from twenty-six to **twenty-eight** — `post_to_channel` (write; applied directly, audited, mandatory `reason`, scoped to the calling session's workbench) and `read_channel` (read; moves the reader's channel cursors, listed in READ-01's `unmarkedReadTools`), both on the workbench surface only (`internal/tools/workbench_channels.go`). `TestWorkbenchMode_ListsTwentySixTools…` renamed in place to `…ListsTwentyEightTools…` (it also names both tools) and `TestCanonicalToolName_MapsTheRenamedWorkbenchTools` counts twenty-eight, only the counts changed; the workbench-surface block of `TestBuildToolRegistry_PinsWriteToolsReadToolsAndSurfaces` lists both and keeps them off the automation surface. No guard relaxed.
- 2026-12-19 (agent browser on WebKit, #3215 T13): no contract change — DEV-01's scope note on `mcp --browser --workbench N` is replaced by a note that the flag is gone and the browser is the CLI `watchtower browser <verb>` plus the read tool `browser_request` (DEV-06 counts it among its seventy-three tools, see the 2026-12-18 entry). `integrate`, `InstallWorkbench` and `registerWorkbenchMCP` register no browser server.
