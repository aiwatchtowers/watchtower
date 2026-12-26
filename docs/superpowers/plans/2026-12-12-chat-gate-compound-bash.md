# Chat gate: Allow always for compound Bash lines — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Embedded chats stop carding every compound Bash line: a line of owner-ruled parts runs, its card offers Allow always for the missing parts, `cd`, `~/` and `/dev/null` redirects stop blocking a match, Read rules reach read-only programs, and the too-broad rules (`curl`, `wget`, `rm`…) are narrowed.

**Architecture:** All matching lives in `internal/chat/connectorpolicy/builtin.go`: `bashRule` becomes `bashRules`, which splits the line with `shellread.SplitCommands` and runs today's single-command checks on each part. A `Decision` can carry several rule keys; the stored card row carries them, and the owner's press saves them all in the approve transaction.

**Tech Stack:** Go 1.26, SQLite (goose migrations), `golang.org/x/net/idna`.

**Spec:** `docs/superpowers/specs/2026-12-12-chat-gate-compound-bash-design.md`

## Global Constraints

- `internal/shellread` is not changed (Watchman's hard limits use it).
- At most **8** parts per line; separators `&& || ; |` only; a newline or an empty part → no rule.
- Allowed redirect words, whole words outside quotes only: `2>/dev/null`, `>/dev/null`, `1>/dev/null`, `2>&1`.
- The unmatched-line reason keeps the prefix `not one plain command a rule may cover` (Swift `isCompound` reads it).
- Labels: one key → today's label; several → `Allow always “<p1>”, “<p2>”` (curly quotes, in line order). curl: pattern `curl <host>`, label `Allow “curl” to <host> always`; wget the same with `wget`.
- `readOnlyPrograms = ls cat head tail wc grep stat file du diff` + git subcommands `log show diff status blame grep`.
- Out of `plainPrograms`: `rm rmdir mv cp chmod ln tar zip unzip` (no Allow always), `curl wget` (own matchers).
- No Swift change. No `Test<Module>NN_` guard is weakened; the renamed `TestBashRule_CompoundNeverMatches` is not one.
- Inner loop only: `go test ./internal/<pkg>` for touched packages, `make lint-diff`. Full gate once, before the umbrella merge.
- Public repo: no real hosts, ids or paths in tests — `example.com`, `t.TempDir()`.

## Review Focus

1. A quoted separator: `grep "a|b" f && ls` must never match — the `unplainChars` belt stays on every part and refuses `|` even inside quotes; nothing may loosen the belt to make such a line match — T1 `TestBashRules_QuotedSeparatorNotSplit`.
2. A pipe into an unruled program (`cat f | sh`, `git log | xargs rm`) → no Allow always for that part, since `sh`/`xargs` are not on any list — T1 `TestBashRules_CompoundOffersMissingKeys` has a `| sh` case expecting `ok=false`, not a key.
3. `cd` to a path holding a secret or to a home root: the secret check still fires before matching — T2 `TestBashRules_CdIntoSecretFolderCards`.
4. A duplicate key in one line (`git log && git log`) saves one rule and the label names it once — T1 `TestBashRules_CompoundOffersMissingKeys`.
5. An old row with only `always_key` (written by an older binary) still saves its one rule — T4 `TestApproveSeenAlways_LegacyRowSavesOneRule`.

---

## Lanes

T1 first. Then two lanes: **A** = T2 → T3 (same file, serial), **B** = T4. T5 after both.

### Task 1: Compound reader, redirects, `~/`, `AlwaysKeys`

**Files:**
- Modify: `internal/chat/connectorpolicy/policy.go:45-52` (`Decision`)
- Modify: `internal/chat/connectorpolicy/builtin.go:698-759` (`decideBash`, `bashRule`)
- Test: `internal/chat/connectorpolicy/builtin_compound_test.go` (new), `builtin_test.go` (rename one test)

**Interfaces:**
- Produces:
  - `Decision.AlwaysKeys []string` — every key the card offers, in line order, deduplicated; when non-empty, `AlwaysKey == AlwaysKeys[0]`. Every decide* that sets `AlwaysKey` also sets `AlwaysKeys = []string{AlwaysKey}`.
  - `type bashPart struct { pattern, label string; words []string; dir string }` — `dir` is the folder relative words are placed against (`""` = the chat's Cwd as today).
  - `func (b *BuiltinContext) bashRules(line string) (parts []bashPart, ok bool)`
  - `func (b *BuiltinContext) bashPathsInScope(words []string, dir string, readOnly bool) bool` — T2 fills in `dir`/`readOnly`; T1 passes `"", false`.
  - `func bashPartRule(words []string) (pattern, label string, ok bool)` — today's program/allowlist/subcommand/`neverRuledSub`/`@`/`file:` logic on one part's words; T3 extends it.

- [ ] **Step 1: Write the failing tests** in `builtin_compound_test.go`, using the package's existing `BuiltinContext` test helper (see `builtin_test.go`) with rules `Bash: git log`, `Bash: head`:
  - `TestBashRules_CompoundAllRuledAllows`: `git log --oneline | head -5` → `Allow`; `git log && head a.txt 2>/dev/null` → `Allow`.
  - `TestBashRules_CompoundOffersMissingKeys`: rules only `git log`; `git log | head -5 && wc -l a.txt` → `Ask`, `AlwaysKeys == [AlwaysKey("Bash","head"), AlwaysKey("Bash","wc")]`, `AlwaysLabel == "Allow always “head”, “wc”"`; `git status && git status` (no rules) → one key, label `Allow always “git status”`; `cat a | sh` → `Ask`, `AlwaysKeys == nil`, reason has prefix `not one plain command a rule may cover`.
  - `TestBashRules_HiddenPartsRefused`: each of `ls $(id)`, ``ls `id` ``, `(ls)`, `{ ls; }`, `ls &`, `ls\nls`, `ls > out`, `ls ;; ls`, `ls;`, nine `ls` joined by `&&` → `AlwaysKeys == nil`.
  - `TestBashRules_TildeAndNullRedirect`: home = `t.TempDir()` holding `x/`, Read rule none, chat folder = home/x; `ls ~/x` → ruled; `ls ~other/x`, `ls 2> /dev/null`, `ls >/dev/nullx` → no keys.
  - `TestBashRules_CompoundSecretMarked`: `ls && cat <secret path>` → `TouchesCredentials`, no keys.
  - `TestBashRules_QuotedSeparatorNotSplit`: `grep "a|b" f.txt && ls` → `Ask`, `AlwaysKeys == nil` (the belt refuses the quoted `|`; the belt is not loosened).
- [ ] **Step 2:** `go test ./internal/chat/connectorpolicy -run 'TestBashRules_'` → FAIL (undefined `AlwaysKeys`).
- [ ] **Step 3: Implement.** `bashRules`: `SplitCommands`; reject on `Sep == "\n"`, empty trimmed `Text`, `len > 8`; per part drop the allowed redirect words via `shellread.SplitWords` (compare raw words, so a quoted `"2>/dev/null"` is not dropped — check the raw text with `strings.Fields` and the same token list), rewrite a leading `~/`/`~` to `b.home()`, then the `unplainChars` belt on the rewritten text, `shellread.Simple`, `bashPartRule`. `decideBash`: secrets first (unchanged), then `bashRules`; every part's `bashPathsInScope`; any part out of scope → today's "names a path outside…" Ask with no keys; all parts `hasRule` → Allow (reason names the patterns); else Ask with missing keys. Keep `Reason: "runs a command"` for the Ask with keys.
- [ ] **Step 4:** Rename `TestBashRule_CompoundNeverMatches` → `TestBashRule_UnreadableNeverMatches`, drop its `git status && make clean` and `git status ~/x` rows (now covered above), keep the rest (spec "Guard tests touched").
- [ ] **Step 5:** `go test ./internal/chat/connectorpolicy` → PASS; `make lint-diff` clean.
- [ ] **Step 6: Commit** `feat(chat): compound Bash lines match owner rules part by part (#2874 T1)`.

### Task 2: `cd` part and Read rules for read-only programs

**Depends on:** T1.

**Files:**
- Modify: `internal/chat/connectorpolicy/builtin.go` (`bashRules`, `bashPathsInScope`, new `readOnlyPrograms`)
- Test: `internal/chat/connectorpolicy/builtin_compound_test.go`

**Interfaces:**
- Consumes: T1's `bashPart`, `bashRules`, `bashPathsInScope(words, dir, readOnly)`.
- Consumes (landed in T1 with D8, ask #2442): `var readOnlyPrograms = map[string]bool{…}` keyed by rule pattern (`"ls"`, `"git log"` …; no `jq`, as §3 of the spec lists); `func isReadOnly(pattern string) bool`. T2 reuses them for D4 and does not redefine them.

- [ ] **Step 1: Write the failing tests.** Fixture: chat folder `W`, sibling folder `R` (both under `t.TempDir()`), Read rule on `R`, Bash rules `git log`, `ls`, `cat`, `make build`.
  - `TestBashRules_CdPlacesFollowingParts`: `cd sub && cat a.txt` (W/sub/a.txt) → Allow; `cd sub && cat ../../outside` → Ask, no keys.
  - `TestBashRules_CdOutsideOnlyReadOnly`: `cd R && git log --oneline | head` → keys only for `head` (git log ruled); `cd R && ls` → Allow; `cd R && make build`, `cd R && rm a`, `cd R && git push` → no keys.
  - `TestBashRules_CdShapesRefused`: `cd`, `cd -`, `cd a b`, `cd W && cd sub && ls`, `ls && cd sub`, `cd sub; ls`, `cd sub || ls`, `cd /etc && ls` (no rule) → no keys, not Allow.
  - `TestBashRules_ReadRuleForReadOnly`: `cat R/a.txt` → Allow; `wc -l R/a.txt` → Allow; `sort R/a.txt` (ruled `sort`) → Ask, no keys (outside, not read-only); `git log --output=R/x` → no keys.
  - `TestBashRules_CdIntoSecretFolderCards`: `cd <folder holding a secret> && ls` → `TouchesCredentials`.
- [ ] **Step 2:** run `-run 'TestBashRules_Cd|TestBashRules_ReadRule'` → FAIL.
- [ ] **Step 3: Implement.** In `bashRules`, a first part whose program is `cd` with `Sep` of the next part `&&` and exactly one operand (not `-`, not starting with `-`) is consumed: `locate` it (relative to Cwd), require `inScope` or `ruleCovers("Read", resolved)`; set `dir` for every later part; mark `outside = !inScope`; any other `cd` part → `ok=false`. In `bashPathsInScope`, place relative words against `dir` when set; a path is in scope when `inScope(resolved)` or (`readOnly && ruleCovers("Read", resolved)`). When `outside`, every later part must satisfy `readsOnly` (`isReadOnly(pattern) && !canWrite(part)`). A git part with a writing option (`--output`, `-O`) is `readOnly=false` for all its words (built: simpler than per-word, and stricter). A Read rule covers a word only with no `..` and no hard link (`readRuleCovers`, as `decideRead`). Parts after a `cd` get a placed secret check (`placedSecret`). The `cd` operand is no D8 argument (`TestBashRules_CdOperandNotAnArgumentForD8`). Review round 1: after a leading `cd` every separator is `&&` or `|`; the operand has no `..` and must exist as a folder; where a Read rule places a part, walking/link-following options (`walkOption`) refuse and a git part needs its repo root covered (`gitPastRule`); the `cd`-placed secret check runs before any shape refusal (`cdPlacedSecret`); the chat child env carries `CDPATH=`. Review round 2: where a Read rule places a part, diff needs every operand a regular file (`diffNotFiles`), git refuses `--no-index`, a repository env var, an invalid/`commondir` `.git`, a bare-looking folder on the way up, and no repository at all; grep's digit clusters and `--depth` walk; `pathCandidates` gives every tail of a short cluster (all paths); the gated `ai.Client` child also carries `CDPATH=` (codex has no Bash gate); the leading `cd` is read by the shared `plainWords`, so a null redirect on it no longer hides the placed-secret check. Review round 3: `.git` validated as git does (`validGitDir`: HEAD content or symlink, objects/refs folders); a Read-placed `git diff` needs a valid repository from its folder and every path inside it; a Read-placed diff refuses `--`; ugrep `--config`/`---FILE`/`--save-config` never ruled for grep; a single-dash word over 1024 bytes cards before candidates are built. Review round 4: a relative or empty `PATH` entry refuses every `cd` (`relativePATH`); the repository search (`gitRoot`, now a method) looks paths up through `probe`, which refuses a protected (TCC) path with no syscall (`untouchable`, shared with `locate`), and takes `objects`/`refs` as real folders; `GIT_CEILING_DIRECTORIES` joins the refused env and a root on another device than the run folder refuses (`sameDevice`); `file -m`/`-M`/`--magic-file` never ruled; `pathCandidates` returns `ok=false` for a single-dash word over 1024 bytes and every caller refuses it; a glued value gives relative tails and one absolute tail, from its first `/`. Tests: `TestBashRules_CdRefusedWithRelativePATH`, `TestBashRules_GitProbesSkipProtectedFolders`, `TestBashRules_ReadRuledGitDiscoveryBoundaries`, `TestBashRules_FileMagicOptionsNeverRuled`, `TestBashRules_PathCandidatesBounded`, `TestBashRules_GluedAbsoluteValueInScope`. Review round 5: gated children get `PATH=claude.AbsolutePATH(claude.RichPATH())` and `GREP_OPTIONS=` (`claudeEnv`, gated `childEnviron`; `claude.SetRichPATHForTest`); `relativePATH` also checks the raw rich PATH (`childPATH`, pinned by the package `TestMain`); `GREP_OPTIONS` in the gate's env refuses grep; Read-placed git needs searchable `objects`/`refs` and refuses `--recurse-submodules`; tail `-F`/`--follow` never ruled; `overCandidateBudget` (1024 candidates per reading of a line, folding in the long-word card) replaces `longOptionWord`. Tests: `TestAbsolutePATH`, `TestSetRichPATHForTest`, `TestClaudeEnv_AbsolutePATHAndNoGrepOptions`, `TestChildEnviron_GatedChatAbsolutePATHAndNoGrepOptions`, `TestBashRules_CdRefusedWithRelativeChildPATH`, `TestBashRules_GrepOptionsEnvRefused`, `TestBashRules_ReadRuledGitNeedsSearchableFolders`, `TestBashRules_ReadRuledGitRecurseSubmodulesRefused`, `TestBashRules_TailFollowByNameRefused`, `TestBashRules_LineCandidateBudget`. Review round 6: `--submodule` (any abbreviation) refuses next to `--recurse-submodules` in `gitPastRule`; `gitRoot` refuses a `commondir` in any folder from the run folder up to the root; gated children get `MAGIC=` and a set `MAGIC` in the gate's env refuses file; the package `TestMain` sets a neutral gate env (PATH `/usr/bin:/bin`, GREP_OPTIONS/MAGIC/CDPATH/gitRepoEnv unset); the searchable-folders test skips when chmod leaves the folder searchable (root). Tests: `TestBashRules_ReadRuledGitSubmoduleOptionRefused`, `TestBashRules_ReadRuledGitCommondirOnTheWayUpRefused`, `TestBashRules_MagicEnvRefusesFile`, `TestMain_NeutralGateEnv`, the launcher tests extended with `MAGIC=`. Review round 7: `MAGIC=` broke `file` ("could not find any valid magic files!"), so gated children now get `CDPATH`, `GREP_OPTIONS`, `MAGIC` and `POSIXLY_CORRECT` removed, not emptied (`claude.WithoutEnv` + `claude.GatedChildEnvDrop`, over the inherited env, `ClaudeOptions.Env` and `SetChildEnv`); a Read-placed diff refuses when the gate's own `POSIXLY_CORRECT` is set. Tests: `TestWithoutEnv`, `TestBashRules_ReadRuledDiffRefusedUnderPosixlyCorrect`, the launcher env tests now assert absence. Review round 8: a Read-placed diff takes only allowlisted argument-free options (`diffOption`: short `uqsabwBiEZNTtypcend`, `-U<digits>`/`-C<digits>`, a fixed list of full long names, `=value` only for `--unified`/`--context`/`--color`); `file -p`/`--preserve-date` never ruled; `--ignore-submodules` refuses next to the other submodule options. Tests: `TestBashRules_ReadRuledDiffOptionAllowlist`, `TestBashRules_FilePreserveDateNeverRuled`, `TestBashRules_ReadRuledGitIgnoreSubmodulesRefused`. Review round 9: gated children get `GIT_OPTIONAL_LOCKS=0` (`claude.GitNoOptionalLocksEnv`, appended after any inherited one is dropped), so git read subcommands never write `.git/index`; Limits names the submodule repo-config keys. Tests: the launcher env tests (exactly one `GIT_OPTIONAL_LOCKS=0` even when the parent and `SetChildEnv`/`ClaudeOptions.Env` carry `=1`).
- [ ] **Step 4:** `go test ./internal/chat/connectorpolicy` → PASS (R7 unchanged); `make lint-diff`.
- [ ] **Step 5: Commit** `feat(chat): cd at the start and Read rules for read-only Bash programs (#2874 T2)`.

### Task 3: curl/wget per host, destructive programs out, code-running options, stale-rule migration

**Depends on:** T1 (lane A: after T2).

**Files:**
- Modify: `internal/chat/connectorpolicy/builtin.go` (`plainPrograms`, `bashPartRule`, new `refusedOptions`, `hostRule`)
- Create: `internal/db/migrations/<next>_drop_stale_bash_rules.sql` (next free number; `00230` at plan time)
- Test: `internal/chat/connectorpolicy/builtin_compound_test.go`, `builtin_test.go`, `builtin_review2_test.go`, `internal/db/migrations_bash_rules_test.go` (new)

**Interfaces:**
- Consumes: T1's `bashPartRule`.
- Produces: `var refusedOptions = map[string]optionSet{…}` where `type optionSet struct { short string; long []string; abbrev bool }`, keyed by program or `"git grep"`; `func refusesOption(prog string, words []string) bool`; `func hostRule(prog string, words []string) (host string, urlIdx int, ok bool)`.

- [ ] **Step 1: Write the failing tests.**
  - `TestBashRules_CurlPerHost`: `curl 'https://example.com/a?q=1'` and `curl https://example.com/a#x` → no key (the belt refuses `? & #`, a documented limit); `curl https://example.com/a` → key `AlwaysKey("Bash","curl example.com")`, label `Allow “curl” to example.com always`; with that rule, `curl -s https://example.com/b` → Allow, `curl https://other.example.org` → Ask with its own key; no key for: two URLs, `-L`, `-sL`, `-K f`, `-sKf`, `--config f`, `-x p`, `--proxy p`, `--resolve …`, `--connect-to …`, `--url u`, `-:`, `--next`, `http://localhost`, `http://127.1`, `https://example.com:8443`, `ftp://example.com`.
  - `TestBashRules_WgetPerHost`: `wget --max-redirect=0 https://example.com/a` → key `wget example.com`; no key without `--max-redirect=0`, with `--max-r=5` beside it, or with `-i f`, `-qif`, `-e x`, `-euse_askpass=sh`, `-r`, `-qr`, `--recursiv`, `-H`, `--span-host`, `--input=f`, `-m`, `-B u`, `--use-askpass`.
  - `TestBashRules_DestructiveNeverRuled`: each of `rm a`, `rmdir d`, `mv a b`, `cp a b`, `chmod 644 a`, `ln a b`, `tar xf a.tar`, `zip a.zip a`, `unzip a.zip` → Ask, no keys; `gzip a`, `mkdir d`, `touch a` keep keys.
  - `TestBashRules_CodeRunningOptionsRefused`: no key for `rg --pre sh x`, `rg --pre-glob '*' x`, `fd -x sh`, `fd -lx sh`, `fd --exec sh`, `fd --exec-batch sh`, `sort --compress-program=sh a`, `sort --compress-prog=sh a`, `git grep -Osh x`, `git grep -nOsh x`, `git grep --open-files-in-pager=sh x`, `git grep --open-files x`, `git -c core.pager=sh log`, `git -C d log`, `git --exec-path=d log`, `git --git-dir=d log`, `git --config-env=a=b log`, `GIT_PAGER=sh git log` — alone and as the second part after `ls &&`. `rg -l x` and `fd -l x` keep keys.
  - Update `TestBashRule_LabelsAndPatterns` and `TestReview2_RA_BashAllowlistExactCase`: the curl expectation becomes `curl example.com` / `Allow “curl” to example.com always`; the "curl rule covers any curl" case becomes "covers that host only".
  - `TestMigration_DropsStaleBashRules` (in `internal/db`): seed `chat_tool_rules` with Bash `rm`, `curl`, `wget`, `tar`, `git log`, `curl example.com`, Read `/x`; apply migrations from the version before; remaining = `git log`, `curl example.com`, Read `/x`.
- [ ] **Step 2:** run the new tests → FAIL.
- [ ] **Step 3: Implement.** Remove the nine programs and `curl`, `wget` from `plainPrograms`. `refusesOption` scans every word of the part, `--` included, with no cut at `--`: `--` may be an option's value (`sort -T --`, `git grep -e --`) and getopt and git go on parsing options after it (T1 fixes 6; T1's `unruledOption` and `canWrite` scan the same way). `refusedOptions` per spec §4 exactly: curl short `KLx:` long `config location location-trusted proxy preproxy resolve connect-to url next` abbrev=false; wget short `ieBrmH` long `input-file execute config base recursive mirror span-hosts use-askpass` abbrev=true; fd short `xX` long `exec exec-batch`; rg long `pre pre-glob`; sort long `compress-program` abbrev=true; `git grep` short `O` long `open-files-in-pager` abbrev=true. `refusesOption`: a word `-<cluster>` (single dash, len>2) refuses when any byte after `-` is in `short`; a word `-<c>` equal to a short option refuses; a `--name[=…]` word refuses when `name` equals a long option, or (abbrev) `name` is a prefix of one with `len(name) ≥ 1`. For `subcommandPrograms`, `words[1]` starting with `-` → no rule (git globals); the env-assignment case already fails `Simple`/belt — assert it in the test. `hostRule` reuses `decideFetch`'s host steps (extract a `func ruledHost(raw string) (host string, ok bool)` from `decideFetch` and call it from both). wget: require a word exactly `--max-redirect=0` and refuse any other word whose `--name` is a prefix of `max-redirect`. The URL word is excluded from `bashPathsInScope`; every other word is path-checked.
  Decisions taken in T3 (spec §4 and Limits updated): curl/wget words that are neither an option nor a known option's value count as URLs, exactly one allowed (`hostRule`'s value lists), so `curl https://example.com other.example.org` gets no key; curl long options count in any abbreviation (stricter than abbrev=false); curl also refuses `--proxy1.0 --socks4 --socks4a --socks5 --socks5-hostname --doh-url --dns-servers --unix-socket --abstract-unix-socket --alt-svc`; wget also refuses `-p --page-requisites --input-metalink --metalink-over-http`; rg also `--hostname-bin`; grep (ugrep) `--filter --pager --view -Q --query`; `git --output` for every git subcommand (`refusedOptions["git"]`); `canWrite`'s own git `--output`/`-O` case is gone, since such a part never gets a rule. Tests also cover these (`TestBashRules_CurlPerHost`, `TestBashRules_WgetPerHost`, `TestBashRules_CodeRunningOptionsRefused`). Review round 1 added: `--` refused for both, wget `--max-redirect=0` only among the leading words, curl `--follow`/`--expand-…`/`@` words/`-O`/`-J`/`--remote-name*`/`--output-dir` refused, wget `-x`/`-P`/`--protocol-directories`/`--content-disposition`/`--trust-server-names` refused, sensitive output names and URL segments refused (`hostPartSafe`), curlrc/wgetrc found → no rule unless `-q`/`--no-config` (`TestBashRules_HostDoubleDashRefused`, `TestBashRules_WgetMaxRedirectParsedAsOption`, `TestBashRules_CurlFollowExpandAndAtRefused`, `TestBashRules_HostOutputNotSensitive`, `TestBashRules_HostConfigFiles`, `TestBashRules_HostWordsPathChecked`). Review round 2 added: the curl `@` check skips the URL by index; a Host/:authority header word refused; curl `--interface`, `--request-target` and the `proxy…`/`socks…`/`haproxy…`/`preproxy…`/`dns-…`/`doh-…`/`expand-…` families refused; proxy variables and `SSLKEYLOGFILE` in the gate's env refuse curl/wget (both test mains unset them), `SYSTEM_WGETRC` refuses like `WGETRC`; wget's default save name placed, scope-checked and required absent (covers `-c`/`-N`), `-b`/`--background` refused; config candidates looked up through `locate` (`mayExist`) (`TestBashRules_CurlAtValueSpelledAsURL`, `TestBashRules_HostProxyEnv`, `TestBashRules_WgetDefaultSaveScoped`, `TestBashRules_HostHeaderAndRoutingRefused`, `TestBashRules_HostConfigWalkProtected`). Review round 3 replaced the curl/wget option blocklists with an allowlist (`hostOptions`, spec §4 lists it whole): every option word must be listed and exactly spelled, a value option takes the next word whatever it is, wget `named` comes only from a parsed `-O`; curl/wget left `refusedOptions`, and `valueOptions` and the families field went with them; `-w` is not allowed; a `..` in `CURL_HOME`/`XDG_CONFIG_HOME` cards (`TestBashRules_HostOptionAllowlist`, `TestBashRules_HostConfigDotDotRefused`). Review round 4: wget without an option-read `-O` and a `%` in the URL gets no key (`TestBashRules_WgetPercentURLNeedsOutput`).
- [ ] **Step 4: Migration** (data only, `-- +goose Up`: `DELETE FROM chat_tool_rules WHERE tool = 'Bash' AND pattern IN ('rm','rmdir','mv','cp','chmod','ln','tar','zip','unzip','curl','wget');` `-- +goose Down`: nothing (`SELECT 1;`)). No `schema.sql` change.
- [ ] **Step 5:** `go test ./internal/chat/connectorpolicy ./internal/db` → PASS; `make lint-diff`.
- [ ] **Step 6: Commit** `feat(chat): per-host curl/wget rules, no Allow always for destructive programs (#2874 T3)`.

### Task 4: Saving several rules on one press

**Depends on:** T1.

**Files:**
- Modify: `internal/chat/gate.go:68-71,477`, `cmd/ai_session_gate.go:243` (copy `AlwaysKeys`)
- Modify: `internal/tools/builtin_tool_call.go` (`builtinCallArgs`, `StoredBuiltinCall`, `alwaysRuleOf`, `ApproveSeenAlways`)
- Modify: `internal/db/agent_actions.go:324-375` (`ApproveAgentActionWithRule`, `addChatToolRuleTx`)
- Test: `internal/db/agent_actions_rules_test.go` (new), `internal/tools/builtin_tool_call_test.go`, `internal/hub/actions/handlers/chat_action_answer_test.go`, `internal/inboxfeed/act_always_test.go`, `cmd/actions_test.go`

**Interfaces:**
- Consumes: `connectorpolicy.Decision.AlwaysKeys`.
- Produces:
  - `builtinCallArgs.AlwaysKeys`, `StoredBuiltinCall.AlwaysKeys []string` `json:"always_keys,omitempty"`; the gate struct in `internal/chat/gate.go` gains `AlwaysKeys []string`.
  - `func alwaysRulesOf(row *db.AgentAction) ([]db.ChatToolRule, error)` replaces `alwaysRuleOf` — `always_keys` when present, else `[always_key]`; a key without `\x00` → a rule with empty fields (saved as malformed, as today).
  - `func (db *DB) ApproveAgentActionWithRule(id int64, oldArgs, newArgs string, rules []ChatToolRule, outcome func(error) string) (ok bool, ruleErr error, err error)` — one savepoint around all inserts.

- [ ] **Step 1: Write the failing tests.**
  - `TestApproveWithRules_SavesAll`: two rules → both rows exist, `result_json` = `{"rule":"saved"}`.
  - `TestApproveWithRules_OneFailsNoneKept`: rules `Bash: head`, `Nope: x` (fails the tool CHECK) → no `head` row, row approved, `rule_error` set.
  - `TestApproveWithRules_OverlappingPressesOneRowEach`: two rows offering `{git log, head}` and `{head, wc}` approved in turn → 3 rule rows.
  - `TestApproveSeenAlways_LegacyRowSavesOneRule` (tools): args JSON with only `always_key` → one rule saved.
  - `TestChatActionAnswer_AlwaysSavesEveryKey`, `TestInboxAct_AlwaysSavesEveryKey`, and in `cmd/actions_test.go` `TestActionsApproveAlways_SavesEveryKey` (the Mac CLI `actions approve --always`): a card row with two keys answered `always` → both rules saved.
- [ ] **Step 2:** run them → FAIL (signature).
- [ ] **Step 3: Implement.** Change the signature; update the one non-test caller (`ApproveSeenAlways`) and every test caller (`grep -rn ApproveAgentActionWithRule`). `addChatToolRulesTx(tx, rules)`: validate all first (empty → `ErrMalformedRule`, nothing inserted), one `SAVEPOINT chat_tool_rule`, insert each with `ON CONFLICT DO NOTHING`, `ROLLBACK TO` on the first error, `RELEASE`. Copy `d.AlwaysKeys` in `gate.go:477` and `ai_session_gate.go:243`. `AlwaysRuleOffered` uses `alwaysRulesOf`.
- [ ] **Step 4:** `go test ./internal/db ./internal/tools ./internal/chat ./internal/hub/actions/handlers ./internal/inboxfeed` and `go test ./cmd -run 'Builtin|Gate|Actions'` (includes `TestActionsApproveAlways_SavesEveryKey`) → PASS; `make lint-diff`.
- [ ] **Step 5: Commit** `feat(chat): Allow always saves every rule of a compound card (#2874 T4)`.

### Task 5: Docs

**Depends on:** T1–T4.

**Files:**
- Modify: `docs/features/chat-workbench-parity.md` (Bash rules entry), `docs/features/README.md` summary line if it names Bash rules
- Modify: `docs/guide/features/ai-chat-permissions.md` (lines ~36–43: compound lines, `cd`, Read rules for reading programs, per-host curl/wget, removed rules, and the limit: a curl/wget URL with `?`, `&` or `#` — or any line with a quoted `|`, `;`, `$` — still gets a card every time, because the gate never reads inside such text)
- Modify: `docs/inventory/chat.md` and `docs/inventory/agent-actions.md` — one changelog line each for CHAT-05 and AGENT-07 citing asks #2421, #2423, #2425 and "no guard relaxed; `TestBashRule_CompoundNeverMatches` renamed to `TestBashRule_UnreadableNeverMatches` (not a `Test<Module>NN_` guard)".

- [ ] **Step 1:** Edit per `docs/guide/WRITING.md`.
- [ ] **Step 2:** `go test ./docs/guide` → PASS (8 KB page cap).
- [ ] **Step 3: Commit** `docs: compound Bash lines in the chat gate (#2874 T5)`.

## Gate (controller, once, before the umbrella merge into main)

`make test`, `make lint-all`, `scripts/leak-check.sh`, and every other job in `.github/workflows/*.yml` by its own command. No Swift files change, so `make test-swift` is run only as part of the CI mirror if a workflow job requires it.
