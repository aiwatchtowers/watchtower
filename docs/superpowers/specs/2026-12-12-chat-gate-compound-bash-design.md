# Chat gate: Allow always for compound Bash commands

**Target:** #2874. **Feature note:** `docs/features/chat-workbench-parity.md`. **Code:** `internal/chat/connectorpolicy/builtin.go` (the gate), `internal/tools/builtin_tool_call.go` and `internal/db/agent_actions.go` (saving a rule).

## Problem

In a chat with tools, almost every Bash command the model writes gets a card with no **Allow always**:

1. Any line with `; && || |` is "not one plain command a rule may cover". The model writes `cd X && git log | head` by habit.
2. Chat children run with `CLAUDE_BASH_MAINTAIN_PROJECT_WORKING_DIR=1`, so a `cd` does not carry to the next call. To look at another folder the model has to start every line with `cd`, and `cd` is never ruled.
3. `~` is in the forbidden set. `ls ~/x` never matches a rule, although the gate already expands `~` itself.
4. A Bash path outside the chat's folders always gets a card, even when the owner pressed **Allow reads in <that folder> always**. Bash does not see Read rules.
5. The other way round, some rules are too broad. **Allow any “curl” command always** lets `curl` reach any host: a URL passes the path check as a relative path inside the chat's folder. **Allow any “rm” command always** and the like are one press away from deleting the workbench.

## Decisions

- D1. A compound line matches when each of its parts is a plain command an owner rule covers; Allow always saves a rule for each part that lacks one (ask #2421, A).
- D2. `cd <dir> &&` at the start of a line is allowed as a part (ask #2421, B).
- D3. `~/` at the start of a word and the redirects `2>/dev/null`, `>/dev/null`, `2>&1` no longer stop a match (ask #2421, C).
- D4. For read-only programs a path under a Read rule counts as in scope (ask #2421, D).
- D5. Narrow the broad rules: `curl` is ruled per host, as WebFetch is; `rm`, `rmdir`, `mv`, `cp`, `chmod`, `ln` get no Allow always (ask #2421, "Ужать").
- D5a. `wget` is ruled per host too, only with `--max-redirect=0` in the command (ask #2423).
- D6. `git log/show/diff/status/blame/grep` are on the read-only list of D4. A Read rule on a folder means the owner also trusts that repository's `.git/config`, which git may run (`core.fsmonitor`, diff and textconv drivers). The screenshot's `cd ~/IdeaProjects/nightwatch && git log …` then runs under the rules (ask #2423).
- D7. A migration deletes the stored whole-program Bash rules the narrowing makes dead (`rm mv cp chmod ln rmdir tar zip unzip curl wget`) (ask #2425).
- D8. A part that can change files plus a path in another part → card, no Allow always (ask #2442).
- D9. In a partial clone a Read-ruled `git show`/`git diff`/`git log -p` may lazily fetch a missing object from the promisor remote (network, a write to `.git/objects`): left as a listed limit, not blocked (ask #2479).

## Design

### 1. Reading a compound line (D1, D3)

`bashRule(line)` becomes `bashRules(line) (rules []bashPart, ok bool)`. `bashPart` holds a part's pattern, label word, words and placing folder.

1. The line is split with `shellread.SplitCommands`. Allowed separators: `&&`, `||`, `;`, `|`. A newline separator, an empty part (`a ;; b`, a trailing `;`) or more than **8** parts → `ok=false`.
2. From each part, the allowed redirect words are removed: `2>/dev/null`, `>/dev/null`, `1>/dev/null`, `2>&1`. They count only as whole words outside quotes. `2> /dev/null` with a space, or `>/dev/nullx`, is not removed and fails the belt.
3. A word starting with `~/` (or the word `~` alone) is rewritten to the chat's home before the belt, for the check only. The model's line runs unchanged. `~user` is refused as today (R9).
4. Each part then goes through today's single-command checks unchanged: `unplainChars` belt, `shellread.Simple`, the program allowlists, `neverRuledSub`, the `@`/`file:` refusal, and `bashPathsInScope` with its placing folder.
5. `shellread` itself is not changed: Watchman's hard limits use the same reader.

The decision for a line:

- any part fails 1–4 → Ask with no Allow always. The reason keeps the prefix `not one plain command a rule may cover`, so the Swift card still shows "Several commands — each run needs your OK.";
- a part that can change files (its pattern is not on `readOnlyPrograms`, see §3, nor one of `echo pwd which date df`; a `git log/show/diff` with `--output`, or a `git grep` with `-O`/`--open-files-in-pager`, in any long abbreviation down to `--o` and a short `-O` anywhere in a cluster, counts as one; every word is scanned, `--` included, since `--` may be an option's value and getopt and git go on parsing after it: `git grep -e -- -O<cmd>` still runs `<cmd>`) and another part that takes any argument word after its program (and subcommand): which option takes a file is not guessed (`grep -f5`, `git diff -O5`, `du -X5` all name one); only a head/tail count is exempt (`-5`, `-n5`, `-n 5`, `-c10`, `-c 10`) → Ask with no Allow always, reason `not one plain command a rule may cover: an earlier part may change what a later path points to…` (D8). `git checkout x && cat link` and `make build && ls bin/` card every run, and so does `make build && git log --oneline`; `go test ./... 2>&1 | tail -5`, `make build && head -n5` and `make build && git status` do not, since those parts take no argument beyond a head/tail count. `readOnlyPrograms` and `isReadOnly` land in T1 for this; T2 reuses them for D4;
- a part after `|` is ruled only when its program is a pipe filter (`cat head tail wc grep jq`): anything else there may take the pipe's text as code, config, a URL list or a file list (`git apply`, `curl -K -`, `tar -T -`, `zip -@`, `wget -i -`);
- `--files0-from` (GNU `sort`, `wc`, `du`) and `file -f`/`--files-from` read file names no word of the line carries, `file -C`/`--compile` writes a compiled magic file, `file -p`/`--preserve-date` writes the file's times back (`TestBashRules_FilePreserveDateNeverRuled`), and `file -m`/`-M`/`--magic-file` take a colon-separated list of magic files, each read with a compiled `.mgc` beside it (`TestBashRules_FileMagicOptionsNeverRuled`) → that part has no rule, piped or not. So does `jq --run-tests`, which reads jq programs from its input, and tail's `-F`/`--follow` (any value): following by name reopens the file, so one swapped for a link after the check is read too (`TestBashRules_TailFollowByNameRefused`; `tail -n 20` keeps its rule). With `GREP_OPTIONS` set in the gate's own environment (BSD grep prepends it to its words) no grep part gets a rule (`TestBashRules_GrepOptionsEnvRefused`), and with `MAGIC` set (file's magic path; a relative one resolves against the folder it runs in) no file part does (`TestBashRules_MagicEnvRefusesFile`); the gated child gets neither variable in both launchers. Long options count in any abbreviation down to three bytes, a short one anywhere in a cluster; every word is scanned for them, `--` included (`sort -T -- --files0-from=list` and `file -m -- -C` refuse);
- every part ruled and in scope → **Allow**;
- otherwise → Ask with `AlwaysKeys` = the parts' keys that have no rule yet, deduplicated, in line order. The label is `Allow always “git log”, “head”`; with one key it is today's label.

`bashTouchesSecrets` still runs first over the whole line, and a hit still means a credentials card with no rule.

### 2. `cd` at the start (D2)

`cd <dir> && …` is accepted only:

- as the **first** part;
- followed by `&&`, and with every later separator `&&` or `|`. A failed `cd` skips only the `&&` list it heads (a pipeline is one command of that list, skipped with it); a later `;` or `||` part would then run in the chat's folder, where the gate did not place it (`cd nope && ls; rm ../x`);
- with exactly one operand that is not a flag, not `-`, and has no `..` component anywhere (bash's `cd` reads `..` logically, after a symlink, the gate physically);
- whose folder exists as a folder at decision time (`stat`, a directory), so the `cd` does not fail for a missing name or a file.

The operand is placed with `locate`. It must be inside the chat's folders, or under an owner Read rule (`ruleCovers("Read", …)`). The rest of the line places relative words against that folder. The gated chat child's environment carries no `CDPATH` at all (`claude.WithoutEnv` with `claude.GatedChildEnvDrop`: `CDPATH`, `GREP_OPTIONS`, `MAGIC`, `POSIXLY_CORRECT` are removed from the inherited environment, `ClaudeOptions.Env`/`SetChildEnv` included; unset, not empty, because `file` fails on an empty `MAGIC` and GNU tools honour `POSIXLY_CORRECT` set to anything; test `TestWithoutEnv`; it also carries `GIT_OPTIONAL_LOCKS=0`, added after any inherited one is dropped, so `git status` and other read subcommands never refresh and write `.git/index` in a Read-ruled repository, tests `TestClaudeEnv_AbsolutePATHAndNoGrepOptions`, `TestChildEnviron_GatedChatAbsolutePATHAndNoGrepOptions`), so an inherited `CDPATH` cannot send a relative `cd sub` elsewhere (`claudeEnv`, test `TestClaudeEnv_DropsCDPATH`; the gated one-shot path `ai.Client.childEnviron`, test `TestChildEnviron_GatedChatDropsCDPATH`). Codex runs no Bash through this gate (its shell runs under codex's own read-only sandbox), so its environment is unchanged. After a `cd` a bare program name resolves through `PATH`, and a relative or empty `PATH` entry (`.`, `::`, a trailing `:`, an empty `PATH`) names a file in the `cd` folder, so the gated child gets only the absolute entries of the rich PATH it is built from (`claude.AbsolutePATH` in `claudeEnv` and the gated branch of `ai.Client.childEnviron`; an ungated child keeps the rich PATH as is; tests `TestAbsolutePATH`, `TestClaudeEnv_AbsolutePATHAndNoGrepOptions`, `TestChildEnviron_GatedChatAbsolutePATHAndNoGrepOptions`), and as a belt a relative or empty entry in the gate's own `PATH` or in the raw rich PATH refuses every `cd` (`TestBashRules_CdRefusedWithRelativePATH`, `TestBashRules_CdRefusedWithRelativeChildPATH`). An owner whose login-shell PATH holds a relative entry (`node_modules/.bin`) therefore gets no rule for any line led by a `cd`. The leading `cd` is read as `bashRules` reads every part (`plainWords`: null redirects dropped), so `cd sub >/dev/null && cat ../../vault` still gets the placed-secret credentials card (`TestBashRules_CdWithRedirectStillPlacesSecrets`).

If the folder is outside the chat's folders (only a Read rule covers it), every later part must be a read-only program (§3) given no option that writes (`git log --output=…`, `git grep -O…`), with no option that walks a tree or follows a symlink (§3), and a git part there needs its repository root (the nearest folder up holding `.git`) in the chat's folders or under a Read rule: git reads the whole repository, not only the ruled subfolder. That `.git` must be a valid repository folder, checked as git checks it: `HEAD` a symlink into `refs/` or a file holding `ref: refs/…` or a 40/64-hex object id, `objects` and `refs` folders, no `commondir`; any lookup error counts as invalid. git skips an invalid one for one higher up, so an invalid one refuses (`TestBashRules_ReadRuledGitValidatesHEAD`). A `.git` file (a worktree pointing at a repository elsewhere) refuses; so does any folder from the `cd` folder up to the root that looks like a bare repository (`HEAD`, `objects`, `refs`), no repository up to `/` (git diff there runs as `--no-index`), and any of `GIT_DIR`, `GIT_WORK_TREE`, `GIT_COMMON_DIR`, `GIT_OBJECT_DIRECTORY`, `GIT_ALTERNATE_OBJECT_DIRECTORIES`, `GIT_INDEX_FILE`, `GIT_CEILING_DIRECTORIES` set in the environment the chat's CLI inherits. git stops its search at a device boundary (unless `GIT_DISCOVERY_ACROSS_FILESYSTEM`), and a ceiling stops it early, after which `git diff` runs as `--no-index`; so a repository root on another device than the run folder refuses too, whatever `GIT_DISCOVERY_ACROSS_FILESYSTEM` says (`TestBashRules_ReadRuledGitDiscoveryBoundaries`). Every lookup of this search (`.git`, `HEAD`, `objects`, `refs`, `commondir` up the folder chain) goes through the protected-folder check `locate` uses: a path in a protected (TCC) folder outside the trusted folders that open it is never touched and refuses, so the gate raises no privacy prompt in Watchtower's name (`TestBashRules_GitProbesSkipProtectedFolders`); `objects` and `refs` must be real folders, not symlinks, that the gate can search (`TestBashRules_ReadRuledGitNeedsSearchableFolders`). `--recurse-submodules`, `--submodule` and `--ignore-submodules` (any abbreviation down to three bytes, any value) on a Read-placed git part refuse: they make git look into submodules' repositories and work trees (`TestBashRules_ReadRuledGitRecurseSubmodulesRefused`, `TestBashRules_ReadRuledGitSubmoduleOptionRefused`, `TestBashRules_ReadRuledGitIgnoreSubmodulesRefused`). A folder holding `commondir` anywhere on the walk from the run folder up to the repository's root (the root included), like one inside `.git`, refuses: git may take it for a linked worktree's admin folder whose objects live elsewhere (`TestBashRules_ReadRuledGitCommondirOnTheWayUpRefused`). Test: `TestBashRules_ReadRuledGitRepositoryChecks`. `cd` itself never becomes a rule key. A second `cd` anywhere in the line → `ok=false`.

The later parts' relative words are placed against the walked folder (the shell opens them from it), and each part's words are checked for a secret placed there too, after the whole-line check (which placed them in the chat's folder) and before any shape refusal of the rest of the line: a hit is the credentials card (`cd sub && cat ../../vault; ls` too).

D8 and `cd`: the consumed `cd` part writes nothing and runs before every later part, so no part of the line can change the folder its operand names before it runs. It is not a writer and its operand is not an argument for D8: `cd sub && make build` matches, `cd sub && make build && cat a` cards (the `cat` argument beside the `make` writer), as without the `cd`. Test: `TestBashRules_CdOperandNotAnArgumentForD8`.

### 3. Read rules for read-only programs (D4, D6)

`readOnlyPrograms = ls cat head tail wc grep stat file du diff`, plus the git subcommands `log show diff status blame grep` (D6). A git word that writes a file (`--output`, `-o` …) is still path-checked, so it must land in the chat's folders. `git log/show/diff --output` (any abbreviation down to `--o`) writes a file: T1 counted such a part as a writer for D8; T3 refuses it for a rule outright (for every git subcommand), so the part never reaches D8 and `canWrite` lost its git special case. `git grep -O<cmd>` / `--open-files-in-pager[=<cmd>]` runs a program the line names: T3 refuses it for a rule (`refusesOption`), so T1's writer special case is gone; it is on §4's list of code-running options and refuses the rule everywhere, not only in Read-ruled folders. D6 accepts the repository's `.git/config`, never a program named by the model's line.

For these programs, a path word is in scope when it is inside the chat's folders (today's rule) **or** `ruleCovers("Read", resolved)` holds and, as `decideRead` requires for a Read rule, the word has no `..` and the file has a single name (a hard link may be a secret's other name). Every other program keeps today's rule: chat's folders only. A read-only git part given `--output` or `-O` loses the Read-rule reach for all its words. The secret and protected-folder checks run as today.

Where a Read rule is what places a part (a path only a Read rule covers, or a leading `cd` into a Read-ruled folder), an option that walks a tree or follows a symlink could read past the ruled folder through a link inside it (`R/keys -> ~/.ssh`), so the part gets a card with no Allow always: grep `-r -R -S -O -d`, a digit in a short cluster (ugrep's `-1 … -N` depth; GNU grep's `-NUM` context lines are refused with it), `--recursive`, `--dereference-recursive`, `--dereference`, `--directories`, `--depth` (BSD grep, GNU grep and ugrep, which Claude Code's shell may run as `grep`; test `TestBashRules_ReadRuledGrepDepthOptions`, head and tail counts unaffected); diff `-r`/`--recursive`; ls `-R -L -H`, `--recursive`, `--dereference`, `--dereference-command-line…`; du `-L -H -D`, `--dereference`, `--dereference-args`; file and stat `-L`/`--dereference`. Short options count anywhere in a cluster, long ones down to three bytes. In the chat's own folders these options keep today's behaviour. Test: `TestBashRules_ReadRuleRefusesWalkingOptions`.

There, `diff` gets no rule unless every operand (and every long option's `=` value, `--from-file=R`) is a regular file: given a folder, diff compares that folder's children even without `-r`, following a symlinked child (`R/idlink -> ~/.ssh/id_rsa`), and `diff file R` compares with `R/<name>`. Its options must be on an allowlist of ones that take no argument in BSD and GNU diff (`diffOption`): a cluster of `uqsabwBiEZNTtypcend`, `-U<digits>`, `-C<digits>`, or `--unified`, `--context` (both with an optional `=<digits>`), `--color` (optional `=never|always|auto`), `--brief`, `--report-identical-files`, `--text`, `--ignore-case`, `--ignore-all-space`, `--ignore-space-change`, `--ignore-blank-lines`, `--new-file`, `--side-by-side`, `--normal`, `--minimal`, written out in full. Any other option (`--from-file`/`--to-file` in any form, `-x`, `-X`, `-S`, `-I`, `-F`, `-L`, `--label`, `--exclude*`, `-l`, `-r`, an abbreviation) gets no rule: an option that takes a value could take the next word and hide a folder operand (`diff --from-file -d a.txt`; `TestBashRules_ReadRuledDiffOptionAllowlist`). `--` refuses there too: after it a word starting with `-` (a folder named `-d`) is an operand (`TestBashRules_ReadRuledDiffRefusesDoubleDash`). So does a `POSIXLY_CORRECT` in the gate's own environment (set to anything): GNU diff then takes every word after the first operand as an operand, so a later `-d` is an unchecked folder (`TestBashRules_ReadRuledDiffRefusedUnderPosixlyCorrect`); the gated child gets no `POSIXLY_CORRECT`. `git diff --no-index` (and its abbreviations) is refused there for the same reason. git diff also runs as `--no-index` when a path lies outside the repository it runs in, so where a Read rule placed a `git diff` part, the repository found from its folder (the `cd` folder, else the chat's folder) must be valid and every path its words name must lie inside it (`TestBashRules_ReadRuledGitOperandInsideRepo`). Other git subcommands stop on such a path ("outside repository"), so `git log -- R` from the chat's folder keeps its rule. Tests: `TestBashRules_ReadRuledDiffNeedsRegularFiles`, `TestBashRules_ReadRuledGitRepositoryChecks`.

A short option may glue its value after any letter of a cluster (`grep -if<file>` is `-i -f <file>`), and which letters take a value differs per program and version, so `pathCandidates` gives every relative tail of a single-dash cluster, not only the one after its first letter, and one absolute tail, from its first `/`: a later `/` lies inside the value, so `grep -f<W>/pats a.txt` keeps its rule (`TestBashRules_GluedAbsoluteValueInScope`). This holds everywhere, not only under a Read rule: a candidate only adds a check, and a false one costs a card. Test: `TestBashRules_GluedValueAfterAnyLetter`. Every tail is quadratic in the word's length, so a line with a single-dash word longer than 1024 bytes gets the card (with the credentials mark when it names a secret) before any candidate is built (`TestBashRules_LongOptionWordCards`, a 1 MB word). The early card also covers a line whose words, in any reading the gate makes of them, give more than 1024 path candidates in all (`maxLineCandidates`, `overCandidateBudget`; `TestBashRules_LineCandidateBudget`): each candidate is placed and walked by several checks. `pathCandidates` itself refuses such a word (every caller then gives no key or a card), so a caller reading words that check never saw stays bounded too: a quoted option holding blanks, read whole by `SplitWords` after a `cd` when another part fails `Split` (`TestBashRules_PathCandidatesBounded`, 64 KB).

ugrep, which Claude Code's shell may run as `grep`, loads options from a file with `--config[=FILE]` and `---FILE` and writes one with `--save-config`: no grep rule covers a line carrying them, anywhere (any abbreviation down to three bytes; `TestBashRules_GrepConfigOptionsNeverRuled`).

`sort` (`-o`), `tree` (`-o`), `fd` (`-x`), `rg` (`--pre`) and `jq` are left out: they can write a file or run a program.

### 4. Narrowed rules (D5)

- `rm rmdir mv cp chmod ln tar zip unzip` leave `plainPrograms`. They get a card every time, with no Allow always.
  - `rm` through `ln` delete or overwrite.
  - `tar` runs code (`--to-command`, `--checkpoint-action=exec`, `-I`).
  - `zip` runs code (`-TT`, `--unzip-command`).
  - `unzip` overwrites files anywhere its archive says.
  - `gzip`, `gunzip`, `touch`, `mkdir` stay: they act only on the paths they name, and those are path-checked.
- Options that run a program refuse a rule for the programs that keep one, whether the line is single or compound:
  - `rg --pre`, `rg --pre-glob`;
  - `fd -x`, `fd -X`, `fd --exec`, `fd --exec-batch`;
  - `sort --compress-program`.
  - `git grep -O[<cmd>]`, `git grep --open-files-in-pager[=<cmd>]`. Because git clusters short options (`-nO<cmd>`), any `git grep` word that starts with a single `-` and holds an `O` refuses the rule.
  - `git <any subcommand> --output[=<file>]` (git log/show/diff write the file it names; T3 decision: refused for every git subcommand, not only those three).
  - `rg --hostname-bin` (rg 14 runs the program it names) (T3 decision).
  - grep, which Claude Code runs as ugrep: `--filter` (runs a program per file), `--pager`, `--view`, `-Q`/`--query` (an interactive viewer that can open an editor or the `--view` program) (T3 decision; `--config`, `---FILE`, `--save-config` were refused in T2). GNU and BSD grep have none of these, so nothing they need is lost.

  A word equal to the option, or starting with `<option>=`, refuses the rule.

  Glued short options. Every program here (`rg`, `fd`, `sort`, the git subcommands, `curl`, `wget`) takes short options glued into one word, and an argument glued to its option: `fd -lx`, `git grep -nO<cmd>`, `curl -sL`, `curl -sKf`, `wget -qr`, `wget -qif`, `wget -euse_askpass=sh`. So one rule covers them all: a word that starts with a single `-` and is longer than two characters refuses the rule when any character after the `-` is one of that program's refused short options (`curl`: `K L x :`; `wget`: `i e B r m H`; `fd`: `x X`; `git grep`: `O`). It reads every character, not only the first or the cluster up to an argument-taking letter, so it may refuse a harmless word whose glued argument holds such a letter (`curl -oxfile`). That costs a card, never a silent run.

  Abbreviated long options. GNU `getopt_long` (`sort`, `wget`) and git's parse-options take any unambiguous prefix of a long option (`--compress-prog=sh`, `--recursiv`, `--span-host`, `--input=f`, `git grep --open-files`). `rg` and `fd` (clap) and `curl` do not. So for `sort`, `wget` and the git subcommands, a word `--<name>` or `--<name>=…` refuses the rule when `<name>` is a prefix of any refused long option of that program. The shortest prefix any of them accepts is still caught, because the check runs on every prefix, not on known spellings.
- git global options never match a rule. The subcommand must be the second word, so `git -c core.pager=sh log`, `git -C dir log`, `git --exec-path=… log`, `git --git-dir=… log` and `git --config-env=… log` get a card. A leading `VAR=value` assignment (`GIT_PAGER=sh git log`) is not a plain command and gets no rule either.
- `curl` leaves `plainPrograms` and gets its own matcher. The rule pattern is `curl <host>`, the label `Allow “curl” to <host> always`.
  - The command must carry exactly one word that parses as an `http`/`https` URL. T3 decision: curl and wget read every word that is neither an option nor an option's value as a URL, a bare `example.org` included, so the matcher counts every such word: a word after an option known to take a value (`-o`, `-H`, `--header` …, `hostRule`'s lists) is that value; any other non-option word is a URL, and exactly one is allowed. An option missing from the value lists only makes its value look like a second URL, which costs a card. Its host goes through `idna` and `localHost` exactly as `decideFetch` does: default port only, no IP literal, no local name.
  - That word is skipped by the path check; every other word is path-checked.
  - These options refuse a rule: `-K`, `--config`, `-L`, `--location`, `--location-trusted`, `-x`, `--proxy`, `--preproxy`, `--resolve`, `--connect-to`, `--url`, `-:`, `--next`. T3 decision, options that send the request or a DNS query to another host than the URL's: `--proxy1.0`, `--socks4`, `--socks4a`, `--socks5`, `--socks5-hostname`, `--doh-url`, `--dns-servers`, `--unix-socket`, `--abstract-unix-socket`, `--alt-svc`. Long options count in any abbreviation (older curl releases accept an unambiguous prefix; T3 decision, stricter than the plan's abbrev=false).
  - T3 review round 1, also no rule for curl: `--follow` (curl 8.16 redirects), any `--expand-…` word (curl 8.3 takes every option under that prefix), a word besides the URL holding `@` (`name@file`, `--variable`, `--url-query`, `-F f=@file`, `-H @file` read a file into the request), `-O`, `-J`, `--remote-name`, `--remote-name-all`, `--remote-header-name`, `--output-dir` (curl would pick the name or folder it writes, so every file it writes is a word the gate places), and a part whose first word is not `-q`/`--disable` while the gate finds a curlrc (`$CURL_HOME/.curlrc`, `$XDG_CONFIG_HOME/curlrc`, `~/.config/curlrc`, `~/.curlrc`, both names in each folder; a file can turn on `location` or a proxy).
- For curl and wget alike (T3 review round 1): a `--` word anywhere gets no rule (both read every later word as a URL); a URL with a path segment in `sensitiveNames` (`.git`, `.claude`, `.mcp.json`, `.vscode`, `.idea`, case folded) gets none; and no word besides the URL may place (lexically or through a link) on such a name, the Edit gate's `sensitive` check (`hostPartSafe`).
- For curl and wget alike (T3 review round 2): the URL word is found by its index, never by its text (a value word spelled as the URL, `curl --data-urlencode https://example.com/@/f https://example.com/@/f`, is still checked for `@`); a word besides the URL matching `host\s*:` or `authority\s*:` (any case: `-H 'Host: x'`, `--header=HOST : x`, wget `--header`) gets no rule; a set `http_proxy`, `HTTP_PROXY`, `https_proxy`, `HTTPS_PROXY`, `all_proxy`, `ALL_PROXY` or `SSLKEYLOGFILE` in the gate's own environment gives no curl/wget part a key (the chat's child keeps them: a run the owner approves works as before); curlrc/wgetrc candidates are looked up through the protected-aware walk (`locate`): a candidate behind a link into a protected folder, a dangling link, or a relative `CURL_HOME`/`XDG_CONFIG_HOME` counts as found (card), and no protected folder is touched. curl also refuses `--interface`, `--request-target` and every option in the `proxy…`, `socks…`, `haproxy…`, `preproxy…`, `dns-…`, `doh-…`, `expand-…` families (`refusedOptions` families, any abbreviation).
- For curl and wget alike (T3 review round 3): an option **allowlist** replaces the per-program refused lists above and below, which three review rounds showed always had holes (an unknown option that takes a value, `curl --ciphers -o evil.example.org https://example.com/`, shifted every later word and let a listed value option eat a second URL). Those lists stay here as the history of what each round closed; the code keeps only the allowlist (`hostOptions`), and a curl/wget part gets a rule only when every option word is in it, spelled exactly (no abbreviation, no `--no-` form unless listed, no unknown cluster letter). The complete lists, checked against curl 8.7 `--help all` and GNU Wget 1.25 `--help`:
  - curl flags: `-s`/`--silent`, `-S`/`--show-error`, `-f`/`--fail`, `--fail-with-body`, `-i`/`--include`, `-I`/`--head`, `-v`/`--verbose`, `-G`/`--get`, `--compressed`; `-q`/`--disable` as the first word only.
  - curl options with a value: `-o`/`--output` (path-checked), `-X`/`--request`, `-H`/`--header` (no Host/:authority, no `@`), `-d`/`--data`, `--data-raw`, `--data-urlencode`, `--json` (no `@`), `-A`/`--user-agent`, `-e`/`--referer`, `-m`/`--max-time`, `--connect-timeout`, `--retry`. A long name takes its value from the next word (curl has no `--name=value`); a short one from the rest of its word or the next word.
  - `-w`/`--write-out` is left out: its useful formats need braces, which no plain word carries, and `%output{file}` (curl 8.3) writes a file no word places.
  - wget: the leading `--max-redirect=0` (required) and `--no-config`; flags `-q`/`--quiet`, `-nv` (whole word)/`--no-verbose`, `-S`/`--server-response`, `--spider`; options with a value `-O`/`--output-document` (path-checked), `-T`/`--timeout`, `--header` (no Host/:authority), `-U`/`--user-agent`, `-t`/`--tries`, as `--name=value` or the next word, short ones glued or the next word.
  - A cluster may join flags and end in one value letter (`-sSo out`, `-qO out`, `-XPOST`); the word after a value option is its value whatever it looks like. wget's `named` (no default save name) is set only by an `-O`/`--output-document` read as an option. Everything else (`-L`, `-k`, `-u`, `-b`, `-c`, `-N`, `-E`/`--adjust-extension`, `--default-page`, `--warc-*`, `--ciphers`, `--cert-type` …) gets the card every run.
  - T3 review round 4: a wget part without an option-read `-O` whose URL holds `%` gets no rule: wget names the file from the URL as written (`https://example.com/a%2Fb` saves `a%2Fb`), the decoded path the gate would check ends elsewhere.
  - A `CURL_HOME` or `XDG_CONFIG_HOME` with a `..` component counts as a curlrc found: curl follows a link before the `..`, which a lexical join folds away.
- `wget` leaves `plainPrograms` and gets the same matcher as `curl` (D5a).
  - Pattern `wget <host>`, label `Allow “wget” to <host> always`.
  - The command must carry the word `--max-redirect=0`. No other word may be `--max-redirect…` or a prefix of it (`--max-r=5`), since the last one given wins. T3 review round 1: `--max-redirect=0` counts only among the part's leading words (`wget --max-redirect=0 …`, optionally with `--no-config` beside it), where it is wget's own option: later it may be another option's value (`-O --max-redirect=0`, `--bind-address --max-redirect=0`, an option the matcher does not know).
  - T3 review round 1: also no rule for `-x`/`--force-directories`, `--protocol-directories`, `-P`/`--directory-prefix`, `--content-disposition`, `--trust-server-names` (wget would pick the folder or name it saves under); the file wget saves without `-O` (the URL's last segment, or `index.html`, in the part's folder) must not be sensitive either; and without `--no-config` among the leading words a set `WGETRC` or an existing `~/.wgetrc` refuses the rule. T3 review round 2: that default name (when no `-O`/`--output-document` is read as wget's own option; `-U -O` names nothing) is placed as an `-O` word is: through links, protected-aware, it must land in the chat's folders and be absent. A name already there gets the card, since wget would then write `name.1` (a name no word shows) or, with `-c`/`--continue` or `-N`/`--timestamping`, write through the old file, a link included; so the scope check covers both options and they need no refusal. `-b`/`--background` is refused (it writes `wget-log` in the folder); a set `SYSTEM_WGETRC` refuses like `WGETRC`.
  - These options refuse a rule: `-i`, `--input-file`, `-e`, `--execute`, `--config`, `-B`, `--base`, `-r`, `--recursive`, `-m`, `--mirror`, `-H`, `--span-hosts`, `-e robots=…`, `--use-askpass`. T3 decision: also `-p`/`--page-requisites` (page requisites may come from other hosts), `--input-metalink` and `--metalink-over-http` (a metalink names mirrors on other hosts).
- Rules already stored for these programs (`Bash` + `rm`, `curl`, `tar` …) would match nothing and only confuse Settings. A goose migration deletes the `chat_tool_rules` rows with `tool = 'Bash'` whose pattern is exactly one of the removed program names (`curl` and `wget` as whole-program patterns, which the host rules replace). The guide's "Allowed without asking" section says these rules were removed and why.

### 5. Saving several rules (D1)

- `connectorpolicy.Decision` gains `AlwaysKeys []string`. `AlwaysKey` stays and is `AlwaysKeys[0]`, so every non-Bash caller is unchanged.
- The gate (`internal/chat/gate.go`, `cmd/ai_session_gate.go`) copies `AlwaysKeys` into the proposal.
- `StoredBuiltinCall` gains `always_keys`. `alwaysRulesOf` (was `alwaysRuleOf`) returns every key: `always_keys` when present, else `always_key`. `always_key` stays written (the first key) for older readers.
- `db.ApproveAgentActionWithRule` takes `[]ChatToolRule` and writes them all inside one savepoint. If any insert fails, none is kept, the approve stands alone, and `rule_error` goes on the row, as today; a savepoint that cannot be opened, rolled back to or released rolls the whole approve back instead. The approve, the rules and the outcome stay one transaction.
- An older binary reading a new row sees only `always_key` and saves only the first rule. The next run of the line then cards again, offering the missing keys. That is degraded, not unsafe.
- Swift: no new code. The label comes from Go, and `isCompound` is already false when a label is present. The phone gets the label through the hub unchanged.

## Failure

| Event | Result |
|---|---|
| Host crash, kill or power loss during the approve transaction | SQLite rolls it back. The row stays `pending`, no rule is saved, and the next gate start's orphan sweep expires it (existing `TestBuiltinCall_OrphanExpiredAtStart`). |
| One of several rule inserts fails part-way (an insert that fails, e.g. a CHECK) | All of this press's rules roll back to the savepoint; the call is approved once; `rule_error` on the row; the card shows "Allowed once — the rule was not saved". Test: T4 `TestApproveWithRules_OneFailsNoneKept`. |
| The savepoint cannot be opened, rolled back to or released | A hard error: the whole approve rolls back, no rule is kept and the card stays pending. Tests: `TestApproveWithRules_SavepointLostRollsBackTheApprove` (rollback), `TestAddChatToolRulesTx_SavepointFailuresAreHard` (open, release). |
| Daemon or chat restart after the rules are saved | Rules are in `chat_tool_rules`; the next decision loads them (`LoadRules` per decision). Nothing in memory to lose. |
| The folder a `cd` names is replaced by a symlink between the decision and the run | Time-of-check gap, the same as today's path checks (feature note limits). The sandbox still denies its list. |
| The model sends a line the reader splits differently from the shell | The split is the conservative `SplitCommands`; any `$(`, backtick, subshell or group is `Hidden` and refused. Test: T1 `TestBashRules_HiddenPartsRefused`. |

## Writers of `chat_tool_rules` and races

Writers:

- `ApproveAgentActionWithRule`, reached from the Mac CLI `actions approve --always`, the hub `chat_action_answer` (phone) and `inbox.act`;
- `AddChatToolRule` (tests and tooling);
- `RemoveChatToolRule` (Settings).
- migration `00232_drop_stale_bash_rules` (T3), once, at `db.Open` under the migrate flock: one `DELETE` in goose's transaction, so a crash or kill mid-migration rolls it back and the next open runs it again whole.

| Race | Winner |
|---|---|
| Two Allow always presses on cards with overlapping keys | Both commit. `ON CONFLICT(tool, pattern) DO NOTHING` keeps one row per key. Test: T4 `TestApproveWithRules_OverlappingPressesOneRowEach`. |
| A remove in Settings and a press that saves the same key | The later commit wins. A remove after the save deletes it; a save after the remove re-adds it. This is the same as today. |
| The migration and a press (another process still on the old binary) | The migration's `DELETE` and the press are separate write transactions under `BEGIN IMMEDIATE`; whichever commits later wins. A whole-program key saved after the migration stays, as a dead row (Limits). |
| A decision that reads the rules while a press commits | WAL snapshot: the decision sees the rules before or after the press, never half of them, because one transaction writes them all. |

## Promises, tasks, tests

| Promise | Task | Test |
|---|---|---|
| A compound line of ruled parts runs without a card | T1 | `TestBashRules_CompoundAllRuledAllows` |
| A compound line offers Allow always for the missing parts only | T1 | `TestBashRules_CompoundOffersMissingKeys` |
| `$(`, backtick, subshell, `&`, newline, `>file`, over 8 parts → no rule | T1 | `TestBashRules_HiddenPartsRefused` |
| `~/x` and `2>/dev/null` match; `~user`, `2> /dev/null`, `>/dev/nullx` do not | T1 | `TestBashRules_TildeAndNullRedirect` |
| A secret anywhere in a compound line → credentials card, no rule | T1 | `TestBashRules_CompoundSecretMarked` |
| A part after `\|` is ruled only for a pipe filter | T1 | `TestBashRules_PipeOnlyIntoFilters` |
| `--files0-from`, `file -f`/`--files-from`, `file -C`/`--compile`, `jq --run-tests` in any spelling, `--` included → no rule | T1 | `TestBashRules_FilesFromListRefused`, `TestBashRules_FileFilesFromRefused`, `TestBashRules_FileCompileRefused`, `TestBashRules_DashDashValueNotTerminator`, `TestBashRules_JqRunTestsRefused` |
| A part that can change files next to a path in another part → card, no Allow always (D8) | T1 | `TestBashRules_WriterThenPathRefused`, `TestBashRules_WriterThenPathBranches` |
| `cd <in-scope> && ruled` matches; relative words are placed against the cd folder | T2 | `TestBashRules_CdPlacesFollowingParts` |
| `cd <Read-ruled folder> && <read-only>` (`git log` included) matches; `&& rm`, `&& make` or `&& git push` there do not | T2 | `TestBashRules_CdOutsideOnlyReadOnly` |
| A second `cd`, `cd -`, a bare `cd`, `cd x; …`, `cd x \|\| …`, `cd x && a; b`, `cd x && a \|\| b`, a missing folder or a file, a `..` in the operand → no rule | T2 | `TestBashRules_CdShapesRefused`, `TestBashRules_CdFailureCannotReachLaterParts`, `TestBashRules_CdDotDotRefused` |
| Where a Read rule places a part, a walking or link-following option → no rule; a git part needs its repository root covered | T2 | `TestBashRules_ReadRuleRefusesWalkingOptions`, `TestBashRules_CdReadRuledGitNeedsRepoRoot` |
| A secret placed against the `cd` folder marks the card even when the line is shape-refused | T2 | `TestBashRules_CdSecretBeforeShapeRefusal`, `TestBashRules_CdWithRedirectStillPlacesSecrets` |
| Where a Read rule places a part, diff needs regular-file operands, git needs a valid non-bare repository and no `--no-index` or repository env, grep's depth options refuse | T2 | `TestBashRules_ReadRuledDiffNeedsRegularFiles`, `TestBashRules_ReadRuledGitRepositoryChecks`, `TestBashRules_ReadRuledGrepDepthOptions` |
| A glued short-option value is placed whichever letter it follows; a single-dash word over 1024 bytes cards | T2 | `TestBashRules_GluedValueAfterAnyLetter`, `TestBashRules_LongOptionWordCards` |
| A Read-placed git part needs a `.git` valid as git checks it; a Read-placed `git diff` names only paths inside its repository; a Read-placed diff refuses `--` | T2 | `TestBashRules_ReadRuledGitValidatesHEAD`, `TestBashRules_ReadRuledGitOperandInsideRepo`, `TestBashRules_ReadRuledDiffRefusesDoubleDash` |
| ugrep `--config`, `---FILE`, `--save-config` never ruled | T2 | `TestBashRules_GrepConfigOptionsNeverRuled` |
| A relative or empty `PATH` entry refuses every `cd` | T2 | `TestBashRules_CdRefusedWithRelativePATH` |
| The repository search touches no protected folder; `GIT_CEILING_DIRECTORIES` or a root on another device refuses | T2 | `TestBashRules_GitProbesSkipProtectedFolders`, `TestBashRules_ReadRuledGitDiscoveryBoundaries` |
| `file -m`/`-M`/`--magic-file` never ruled | T2 | `TestBashRules_FileMagicOptionsNeverRuled` |
| A Read-placed diff takes only allowlisted argument-free options; `file -p`/`--preserve-date` never ruled; `--ignore-submodules` refuses on a Read-placed git part | T2 | `TestBashRules_ReadRuledDiffOptionAllowlist`, `TestBashRules_FilePreserveDateNeverRuled`, `TestBashRules_ReadRuledGitIgnoreSubmodulesRefused` |
| A gated child gets only absolute PATH entries and no `CDPATH`/`GREP_OPTIONS`/`MAGIC`/`POSIXLY_CORRECT`; a relative entry in the raw rich PATH refuses every `cd`; `GREP_OPTIONS` / `MAGIC` in the gate's env refuses grep / file | T2 | `TestBashRules_MagicEnvRefusesFile`, `TestAbsolutePATH`, `TestClaudeEnv_AbsolutePATHAndNoGrepOptions`, `TestChildEnviron_GatedChatAbsolutePATHAndNoGrepOptions`, `TestBashRules_CdRefusedWithRelativeChildPATH`, `TestBashRules_GrepOptionsEnvRefused` |
| A Read-placed git part needs searchable `objects`/`refs` and no `--recurse-submodules`/`--submodule`, and no `commondir` folder from the run folder up to the root; tail `-F`/`--follow` never ruled; a line over 1024 path candidates cards | T2 | `TestBashRules_ReadRuledGitNeedsSearchableFolders`, `TestBashRules_ReadRuledGitRecurseSubmodulesRefused`, `TestBashRules_ReadRuledGitSubmoduleOptionRefused`, `TestBashRules_ReadRuledGitCommondirOnTheWayUpRefused`, `TestBashRules_TailFollowByNameRefused`, `TestBashRules_LineCandidateBudget` |
| `pathCandidates` refuses a single-dash word over 1024 bytes for every caller; a glued absolute value gives one absolute candidate | T2 | `TestBashRules_PathCandidatesBounded`, `TestBashRules_GluedAbsoluteValueInScope` |
| Gated chat children run with no `CDPATH`; a Read-placed diff refuses under the gate's own `POSIXLY_CORRECT` | T2 | `TestClaudeEnv_DropsCDPATH`, `TestChildEnviron_GatedChatDropsCDPATH`, `TestWithoutEnv`, `TestBashRules_ReadRuledDiffRefusedUnderPosixlyCorrect` |
| `cd` into a folder holding a secret, or a later word that is a secret once placed against the `cd` folder → credentials card | T2 | `TestBashRules_CdIntoSecretFolderCards` |
| A leading `cd` is no writer and its operand no argument for D8; a writer after it still cards | T2 | `TestBashRules_CdOperandNotAnArgumentForD8` |
| Read-only programs accept Read-ruled paths; other programs do not | T2 | `TestBashRules_ReadRuleForReadOnly` |
| `curl` is ruled per host; a second URL, `-L`, `-K`, a proxy or a local host → no rule | T3 | `TestBashRules_CurlPerHost` |
| curl/wget: `--` anywhere → no rule | T3 | `TestBashRules_HostDoubleDashRefused` |
| wget `--max-redirect=0` counts only among the leading words | T3 | `TestBashRules_WgetMaxRedirectParsedAsOption` |
| curl `--follow`, `--expand-…`, a word with `@` → no rule | T3 | `TestBashRules_CurlFollowExpandAndAtRefused` |
| curl/wget never write a sensitive name; curl/wget never choose the name or folder | T3 | `TestBashRules_HostOutputNotSensitive` |
| A curlrc / wgetrc found → no rule unless `-q` / `--no-config` | T3 | `TestBashRules_HostConfigFiles` |
| No home (HOME unset; curl and wget read the password database's) → no rule unless `-q` / `--no-config` | review | `TestBashRules_HostConfigWithoutHome` |
| curl/wget words besides the URL stay path-checked | T3 | `TestBashRules_HostWordsPathChecked` |
| curl `@` check skips the URL by index: a value spelled as the URL is checked | T3 | `TestBashRules_CurlAtValueSpelledAsURL` |
| A proxy variable or `SSLKEYLOGFILE` in the gate's env, or `SYSTEM_WGETRC` without `--no-config` → no rule | T3 | `TestBashRules_HostProxyEnv`, `TestMain_NeutralGateEnv` |
| wget's default save name is placed and scope-checked, must be absent; `-b` refused | T3 | `TestBashRules_WgetDefaultSaveScoped` |
| A Host / :authority header, another interface, resolver, socket, proxy or request target → no rule | T3 | `TestBashRules_HostHeaderAndRoutingRefused` |
| Config candidates go through the protected-aware walk; a link into a protected folder or a relative dir → card | T3 | `TestBashRules_HostConfigWalkProtected` |
| curl/wget get a rule only with every option in the allowlist, exactly spelled; an unknown value option cannot shift words | T3 | `TestBashRules_HostOptionAllowlist` |
| A `..` in `CURL_HOME`/`XDG_CONFIG_HOME` → card | T3 | `TestBashRules_HostConfigDotDotRefused` |
| wget without an option-read `-O` and a `%` in the URL → no rule | T3 | `TestBashRules_WgetPercentURLNeedsOutput` |
| `wget` is ruled per host only with `--max-redirect=0`; `-i`, `-e`, `-r`, `-H` → no rule | T3 | `TestBashRules_WgetPerHost` |
| `rm mv cp chmod ln rmdir tar zip unzip` → card, no Allow always | T3 | `TestBashRules_DestructiveNeverRuled` |
| `rg --pre`, `fd -x`/`-lx`, `curl -sL`/`-sKf`, `wget -qr`/`-qif`/`-euse_askpass=sh`, `sort --compress-program`/`--compress-prog`, `git grep -O…`/`--open-files…`, wget `--recursiv`/`--span-host`/`--input=f`/`--max-r=5`, `git -c … log`, `GIT_PAGER=sh git log` → no rule, single or compound | T3 | `TestBashRules_CodeRunningOptionsRefused` |
| Stale whole-program rules are deleted at migration; other rules are kept | T3 | `TestMigration_DropsStaleBashRules` |
| Allow always saves every key of the card in one transaction | T4 | `TestApproveWithRules_SavesAll`, `TestApproveWithRules_OneFailsNoneKept`, `TestApproveWithRules_OverlappingPressesOneRowEach` |
| The phone, Inbox and Mac CLI Allow always save every key | T4 | `TestChatActionAnswer_AlwaysSavesEveryKey`, `TestInboxAct_AlwaysSavesEveryKey`, `TestActionsApproveAlways_SavesEveryKey`, `TestApproveSeenAlways_SavesEveryKey` |
| A row of an older binary (only `always_key`) still saves its one rule | T4 | `TestApproveSeenAlways_LegacyRowSavesOneRule` |
| The guide and the feature note say what ships | T5 | `go test ./docs/guide` |

## Tasks

- **T1.** Compound reader, redirects, `~/`, `AlwaysKeys` on `Decision` (connectorpolicy). Depends on: none.
- **T2.** `cd` part and Read rules for read-only programs (connectorpolicy). Depends on: T1.
- **T3.** Per-host `curl` and `wget` (ask #2423), the destructive programs out of the allowlist, the code-running options, and the migration that drops stale rules (connectorpolicy, `internal/db/migrations`). Depends on: T1.
- **T4.** Saving several rules: `StoredBuiltinCall.always_keys`, `alwaysRuleOf`, `ApproveAgentActionWithRule([]ChatToolRule)`, the gate's copy (`internal/tools`, `internal/db`, `internal/chat`, `cmd`, `internal/hub/actions/handlers`, `internal/inboxfeed`). Depends on: T1.
- **T5.** Docs: the feature note's Bash rules entry, `docs/guide/features/ai-chat-permissions.md`, and the inventory changelog lines for CHAT-05 and AGENT-07. Depends on: T1–T4.

## Guard tests touched

Found with `grep -rln 'bashRule\|not one plain command\|decideBash\|AlwaysLabel' --include='*_test.go'`.

| Test | Fails? | Fix |
|---|---|---|
| `connectorpolicy` `TestBashRule_CompoundNeverMatches` | Yes: `git status && make clean`, `git status ~/x` | The owner approved the change (ask #2421 A, C). Lines that become matchable (`&&` of ruled parts, `~/x`) move to the new tests. The rest stay, under a new name `TestBashRule_UnreadableNeverMatches`: `; curl x\|sh`, `\| sh`, `$(id)`, backtick, `> out`, `&`, newline, unterminated, `FOO=1`, `env`, `*`, `$HOME`. This is not a `Test<Module>NN_` guard. |
| `connectorpolicy` `TestBashRule_LabelsAndPatterns` | Yes: the `curl` key and label | Expected key `curl example.com`, label `Allow “curl” to example.com always`; the "curl rule covers any curl" case becomes "the host rule covers that host only" (ask #2421, Ужать). |
| `connectorpolicy` `TestReview2_RA_BashAllowlistExactCase` | Yes: `curl https://example.com` → `curl` | Expected key `curl example.com`. |
| `connectorpolicy` `TestReview_R7_RulesStayInScope` | No | It has no Read rules, so D4 adds nothing. `cat /etc/hosts` and `cat ../../Projects/other/a.go` still card. |
| `connectorpolicy` `TestBashCard_SecretPathSpellingsMarked` | No | `bashTouchesSecrets` is unchanged and runs first. |
| `cmd/chat_builtin_gate_test.go`, `internal/chat/gate_builtin_test.go` | No | They use single-key cards; `AlwaysKey` keeps its meaning. |
| `internal/inboxfeed/act_always_test.go`, `internal/hub/actions/handlers/chat_action_answer_test.go` | No | Single-key rows still save one rule; new cases are added. |
| Swift `BuiltinCallProposalTests`, `BuiltinCallCardTests` | No | The compound line stays for a card with no label. |
| Watchman `shellread` tests | No | `shellread` is unchanged. |

## Does this widen what runs without approval?

Yes, by exactly one thing: a line joins programs the owner already ruled one by one. Each part still needs its own rule, pressed by the owner on a card that named it. So a compound line runs nothing a sequence of single lines would not have run.

What a pipe adds is data flow between ruled programs, for example `curl <ruled host> | <ruled program>`. To keep that flow from reaching code execution:

- the programs that can run code or overwrite outside their named paths leave the allowlist (`tar`, `zip`, `unzip`, `rm`, `mv`, `cp`, `chmod`, `ln`);
- the code-running options of `rg`, `fd` and `sort` refuse a rule (§4);
- `git` read subcommands in a Read-ruled folder may run that repository's configured commands. The owner accepted this (D6, ask #2423).
- `make`, `npm`, `go test` and the like run repository code by design. That is already a documented limit, and a pipe feeds them nothing they read.

## Limits

- curl and wget config files and proxies: the gate looks for them with its own environment (`CURL_HOME`, `XDG_CONFIG_HOME`, `WGETRC`, `SYSTEM_WGETRC`, the proxy variables, `SSLKEYLOGFILE`, the home). A variable only the chat's shell snapshot sets (a proxy exported in the owner's shell profile included) is the same limit as `GREP_OPTIONS`, and the system wgetrc (`/etc/wgetrc`, Homebrew's `etc/wgetrc`), are not seen; a model that puts `-q` / `--no-config` first avoids both.
- The curl/wget allowlist is small on purpose: a line using any other option (`-L`, `-k`, `-u`, `-b`, `-w`, `-c` …) or an abbreviation gets the card every run, even when the option is harmless. Widening it is a spec change, one option at a time.
- wget writes `~/.wget-hsts` (its HSTS cache) on every run unless `--no-hsts`: a fixed name in the home, outside the chat's folders, that no word shows. The gate does not check it.
- The checks run when the gate decides; a file created between the decision and the run (another process, never an earlier part of the same line: D8 cards a writer beside a path) is not seen, as for every path check.
- wget's rule needs `--max-redirect=0` first (`wget --max-redirect=0 -q …`): `wget -q --max-redirect=0 …` gets the card with no Allow always.
- Option abbreviations: `refusesOption` counts a prefix of any length, `longOptionPrefix` (`unruledOption`, `walkOption`) one of three bytes or more. Both refuse; they differ only in how short an abbreviation counts.

- Pipes feed only the pipe filters (`cat head tail wc grep jq`), so `cat a | curl -T - https://<ruled host>` cards every run. A curl part before a pipe still sends what its own words name, as a host rule does today.
- D8 is coarse: any part that is not read-only (or `echo pwd which date df`) counts as a writer, and next to one any argument word of another part cards, a bare option too; only head/tail counts are exempt (`make build && git log --oneline`, `make build && head -n 5 x` and `ls -la && make x` card).
- Refused options are looked for in every word, so an operand that looks like one loses the rule: `file -- -fixture` and `jq --r` card every run.
- A word whose glued value holds a refused short letter loses the rule: `curl -oout.txt` (the `x` of `txt`), `wget -Oout.html` (the `m`), `git grep -e -O`. Spelled as two words (`-o out.txt`) they keep it.
- A pending card offering a whole-program key (`Bash curl`, `Bash rm` …) made before the upgrade still saves that rule when the owner presses Allow always after the migration ran; so does an older binary (an older Mac app or CLI sharing the database) that offers one. The row matches nothing in this build (curl, wget and the destructive programs no longer reach `hasRule` under a whole-program pattern) and only shows in Settings until removed; an older binary keeps honouring it, as it did before. The migration runs once and does not delete such a later row.
- Time-of-check on paths, as today.
- Two refusals give a card that does not say it touches credentials (no `TouchesCredentials` mark) when the line has no secret name: a line over the candidate budget (`overCandidateBudget`) and a line whose leading `cd` fails (`cdPlacedSecret` returns early; `bashRules` then refuses it). Both still card every run; only the credentials wording is missing.
- A Read-placed `diff` takes only its allowlisted options (§3), so `diff -x pat` or `diff -L name` there cards every run.
- `cd`: the child gets no `CDPATH`, but a `CDPATH` set by a shell profile Claude Code sources, a `cd` wrapper function or alias, or zsh options such as `cdable_vars` can still send `cd` elsewhere. The operand must exist as a folder, which removes zsh's fallback for a missing name, not a profile's own `cd`.
- A relative or empty `PATH` entry was already a risk before this change for a line with no `cd`: a bare program name may run a file of that name in the chat's own folder. The gated child now gets only absolute entries, and the gate refuses a `cd` when the PATHs it can see hold one.
- Claude Code's shell snapshot re-exports the interactive shell's PATH and variables (from `.zshrc`) before each Bash call. The gate's check of the raw rich PATH (before `AbsolutePATH` filters it) is deliberate: it approximates the PATH that snapshot brings back, so it refuses a `cd` even though the child's own PATH is filtered. A relative PATH entry, a `GREP_OPTIONS`, a `MAGIC`, a `POSIXLY_CORRECT` or a `GIT_OPTIONAL_LOCKS` set there is invisible to the gate: the owner's own shell config, a residual risk for lines with or without a `cd`.
- A repository's own config may set `submodule.recurse`, `submodule.*`, `status.submoduleSummary` or `diff.submodule` (git then reads submodules' repositories with no option on the line), as it may set `core.worktree`: trusted with the Read rule (D6).
- `git status` (and other git read subcommands) no longer refresh `.git/index` in a Read-ruled repository from the gated child (`GIT_OPTIONAL_LOCKS=0`); an alias or wrapper the shell snapshot brings back may still set it otherwise.
- A partial clone (`--filter=blob:none` and the like) lets a Read-ruled git read subcommand fetch a missing object from the promisor remote: a network call and a write to `.git/objects` with no card. `GIT_OPTIONAL_LOCKS=0` does not stop it; `GIT_NO_LAZY_FETCH=1` would, and was not set (D9, ask #2479).
- git in a Read-ruled repository honours that repository's own config: `core.worktree` can point the work tree elsewhere and `objects/info/alternates` can add another object store. The gate does not read the config; a Read rule trusts the repository's config with D6.
- The `unplainChars` belt stays on every part, quotes or not. A curl/wget URL with `?`, `&` or `#`, or any part with a quoted `|`, `;` or `$` (`grep "a|b"`), still gets a card every time. The guide says so.
