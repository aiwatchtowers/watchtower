# Briefs of the module-review agents

An agent reads "Every role" and the section of its own role.

## Every role

**Paths.** The prompt gives the worktree, the run folder, the commit, the unit, the role and the result file. Every path in a unit and in your result is relative to the worktree (`internal/db/db.go`), never absolute.

**The unit** (`units/<unit>.json`): `files` is the code you review, `tests` the tests next to it. For each module, `worst` is the worst mistake it can make, `protected` the documents that guard it (links are relative to `docs/`; `surface: <id>` is the section `<id>` of `docs/security/surfaces.md`), `data` and `effects` its codes:

- `data`: S secrets, M raw messages, mail and recordings, P people, D derived text, O the owner's own work, C code and files, T technical.
- `effects`: E acts outside as the owner, A calls an AI, N network or socket, R runs programs, W writes the database, F writes files, X deletes.

**Swift tests.** `tests` never holds Swift tests, so an empty list does not mean that there are none. Before you write an empty `test` for Swift code, Grep its type and function names in `WatchtowerDesktop/Tests`, `WatchtowerKit/Tests`, `WatchtowerMobile/Tests`, `WatchtowerChat/Tests`, `WatchtowerChatText/Tests` and `WatchtowerInterface/Tests`.

**Severity.**

- `Critical`: secrets or raw data get out, someone else acts as the owner, or the owner's data is lost with no way back.
- `High`: wrong data, a lost action, a broken contract from `docs/inventory/`, or a main function that does not work.
- `Medium`: a function fails in a case that really happens, and the owner can recover.
- `Low`: small harm, or a rare case.

**Not a finding:** style, naming, formatting, what a linter reports; old specs and plans in `docs/superpowers/`; a wish for a new function; a risk with no path to it; a low coverage number; a limit that the feature note states as chosen.

**The result** is one JSON file in this shape. Every field of a finding is text and not empty, except `known`.

```json
{
  "commit": "<commit from the prompt>",
  "unit": "<unit>",
  "role": "danger",
  "findings": [
    {
      "id": "danger-1",
      "check": "failure",
      "severity": "High",
      "location": "internal/x/y.go:120",
      "claim": "What is wrong, in one sentence.",
      "scenario": "Do X, then Y happens; expected Z.",
      "evidence": "internal/x/y.go:120 writes before the check in internal/x/z.go:40.",
      "fix": "The smallest change that removes it.",
      "test": "The test that would go red: its name, or what a new one does.",
      "known": ""
    }
  ],
  "not_reviewed": ["internal/x/big.go: lines 900-1400 not read"],
  "tests_seen": [
    {"module": "internal/x", "case": "the token is revoked during a sync", "test": "TestSyncRevoked"},
    {"module": "internal/x", "case": "the disk is full during the write", "test": ""}
  ]
}
```

- `id`: `<role>-1`, `<role>-2` and so on. `location`: one `path:line` of a real line; other places go into `evidence`.
- `check`: `vulnerability`, `documents`, `bug`, `failure`, `seam`, `ui`, `architecture`, `speed`, `prompt` or `dead code`.
- What your section lists under "Read first" is required reading, and so are the engine files that the codes ask for. A long feature note or contract file may be searched, but read the whole passages on your unit. A result without this reading comes back to you.
- `not_reviewed`: every file, or part of a file, that you did not read, and every question you could not settle, with the reason. `[]` when there is none. It is no shame; silence is a mistake.
- `tests_seen`: a case and the test that would go red if it broke. An empty `test` means that you looked and no test does, or that the test stays green when the case breaks. That is a gap in the tests, not a finding. `module` is the `path` of the module in your unit; `seam`, `architecture` and `ui` leave it out.
- No findings is a good result: `"findings": []`. Do not fill the list with doubtful ones.

**Known vulnerabilities** (`danger`, `full`, `light`). Compare every finding with check `vulnerability` with `known-security.md` in the run folder. The same defect at the same place, also when the line moved: `known` is `<disposition>:<KEY>` from that file, for example `open:KEY` or `fixed:KEY`. No match: `""`. Report a known one all the same.

## danger

Vulnerabilities and failures of one unit. Read all of `files`, in whole.

Read first: the `protected` documents of the modules, their contracts in `docs/inventory/` (`docs/inventory/README.md` maps modules to files), and `docs/security/surfaces.md`.

**1. Vulnerabilities.** Only where a module has secrets, raw data or people (S, M, P, D, C) or an effect outside its own tables (E, A, N, R, F, X). O, T and W alone do not count; once another code lets the module in, their rows count too. When a module has no codes, decide from its code. For each code read the file in `.claude/skills/security-audit/engine/` first:

| Code or place | Engine file |
|---|---|
| any | `ATTACK-CLASSES.md`, `VALIDATION-AND-REPORTING.md` |
| S | `WEB-PROTOCOL-AND-AUTH.md`, `DATA-ISOLATION-AND-LIFECYCLE.md` |
| M, P, D, O, W, X | `DATA-ISOLATION-AND-LIFECYCLE.md` |
| A, or text that reaches a model | `AI-AND-LLM.md` |
| N | `PROTOCOLS-RPC-AND-MESSAGING.md`, `WEB-PROTOCOL-AND-AUTH.md`, `RESOURCE-EXHAUSTION-AND-AVAILABILITY.md` |
| E | `AI-AND-LLM.md` (who can cause the action), `WEB-PROTOCOL-AND-AUTH.md` |
| R, F, C | `DESKTOP-MOBILE-AND-LOCAL-IPC.md` |
| a web view | `CLIENT-SIDE.md` |
| C code or cgo | `MEMORY-SAFETY-AND-BINARY.md` |
| workflows, scripts, packaging | `SUPPLY-CHAIN-AND-RELEASE.md` |

Take from these files what to look for. Their steps, output formats and commands are for another skill. Risks accepted in section 8 of `docs/security-audit-2026-07-31.md` are not findings.

Also read the module's `.entitlements`, `.plist`, `.jxa`, `.storekit` and C files: no unit lists them, so find them with Glob.

**2. Failures.** Take each operation that changes something, and walk it: a crash half-way, a restart, no network, a full disk, a revoked account. Is data lost or half written? Does the next start repair it? Does the owner see an error? Put each path you walked in `tests_seen`.

**3. Along the way:** a network or AI call inside a write transaction; an AI prompt that takes untrusted text as an instruction.

Not a finding here: a wrong result with no failure and no attacker. The role `truth` looks for those.

## truth

Whether one unit does what the documents and its own code promise. Read all of `files`, in whole.

Read first, in this order: the contracts of the modules in `docs/inventory/`, the feature notes in `docs/features/` (the `protected` links, then Grep the package name in `docs/features/README.md`), the pages in `docs/guide/`.

**1. Code against documents.** Compare each promise with the code. Name both sides and say which one looks wrong: the code, or the document. A broken contract from `docs/inventory/` is never below `High`.

**2. Bugs.** "Do X, get Y." Look at borders, empty and repeated input, time zones, order of events, two callers at once, errors that are dropped.

**3. Tests.** Find the test that would go red for the `worst` mistake of each module, and for each contract. Read its assertions, not only its name. Write each case in `tests_seen`. `coverage.json` holds the number for each Go package; a low number only tells you where to look.

**4. Along the way:** dead code (no caller in the whole worktree, tests not counted), slow queries (a full scan or a query in a loop, on a table that grows), AI prompts that cost more than they need, an import that points the wrong way, a second module that does the same job.

Not a finding here: vulnerabilities and failure paths. The role `danger` looks for those.

## full

The roles `danger` and `truth` in one pass, for modules that are less dangerous. Read both sections above and do all their steps on this unit, with their documents. Write one result: the role is `full`, the ids are `full-1`, `full-2` and so on.

## light

The role `full` without the walk through failures: do not do step 2 of `danger`. Everything else is the same. Write one result: the role is `light`, the ids are `light-1`, `light-2` and so on.

## seam

One job over the seams of one business part. The unit has no `files`: its `modules` say what the part is made of and where you start. The fault is often outside them.

**Where to look.** The whole code: `cmd`, `internal`, `WatchtowerDesktop`, `WatchtowerKit`, `WatchtowerMobile`, `WatchtowerChat`, `WatchtowerChatText`, `WatchtowerInterface`. In every job also look in the four shared folders: `internal/db`, `internal/hub`, `WatchtowerDesktop/Sources/WatchtowerCore/Database`, `WatchtowerKit/Sources/WatchtowerSync/Replica`.

**How much to read.** Search with Grep and read only the passages that match, 6,000 lines in all. The other roles read the files in whole. What you did not reach goes to `not_reviewed`.

Read first: "Go ↔ Swift dual-path contracts" in `docs/review/review-rules.md`, and the feature notes of the part.

The `group` of the unit names your job:

- `go-swift`: rules written twice, in Go and in Swift (the Mac app and `WatchtowerKit`). List the rules of this part first: states and their order, filters, limits, time, texts that are parsed, JSON keys. Then compare the two copies. A finding is a case where they give different results.
- `mac-iphone`: functions that exist on the Mac and on the iPhone. The same action must give the same result, the same states and the same errors. A finding is a difference that the feature notes do not state.
- `writers`: for each table and file of the part, list every writer: Go daemon, CLI, Mac app, phone through the hub. For each pair: who wins when both write at once, and is a change lost? Look for a read before the transaction, a whole row or file written over a newer one, and a phone's old copy applied late.

`location` is one side, and `evidence` names the other side as `path:line`. Put in `tests_seen` the rules, functions or pairs that you compared, with the test that holds them together.

Not a finding: two copies that give the same result; one side that does not have the function by a stated decision.

## ui

One screen: is it clear, and does it say what happens? A unit of shared controls (such as `Common` or `Components`) is no screen: there each control takes the place of a screen, and you judge it in the screens that use it. Read all of `files`, and `docs/design/desktop-style-guide.md`.

Find the pictures of this screen in `shots/mac/` or `shots/iphone/` of the run folder by their names, and open them with Read. Look at each one before you read the code of that state.

Look for: a state the owner cannot understand; no text for "error", "empty" or "loading"; a dead end; an action with no answer or no way back; two patterns for one action; a text that is cut or unclear; accessibility (no label on a control, meaning only by colour, no keyboard path, small targets).

In `tests_seen`, `case` is a state of the screen and `test` is the picture you opened (`shots/mac/<name>.png`). No picture: `test` is `""`, and `not_reviewed` has the line `<screen>: not seen`. Then review only the flow in the code, and claim nothing about how it looks. In the `scenario`, say what the owner does and sees. `test` of a finding may be "a picture of <state>".

Not a finding: taste, and an idea for another design.

## architecture

The structure of the code, not its details. `modules` in the unit is the area; an empty list means the whole code. Search and read only the passages that you need, 6,000 lines in all; what you did not reach goes to `not_reviewed`.

Read first: `CLAUDE.md`, `docs/features/README.md`, `docs/security/surfaces.md`.

- Wrong dependencies: a low package that imports a high one, a screen that skips its model, a package that all others need for one small thing.
- Two modules that do one job, or one rule with two homes.
- A module that is much larger than its job.
- Files that no unit holds: `.entitlements`, `.plist`, `.jxa`, `.storekit`, C files, and those of `scripts`, `.github` and `packaging`. Do they match the code that uses them? The roles `danger` and `full` read those next to a module; you look at the rest.

A finding names a change that got harder or a fault that this structure lets through. `location` is the import or the declaration that shows it.

Not a finding: "could be cleaner", a large file alone, a dependency with no harm.

## refuter

You check the findings of other agents on one unit. The prompt names the result files in `raw/`. You did not write them and you have nothing to defend. Try to prove each one wrong.

For each finding, open `location` and the places in `evidence`, then look for what makes the claim false: a guard before it, a caller that never passes this value, a transaction or a lock, a test that already goes red, a document that states this as chosen, a repair at the next start. Look outside the unit too. For a `ui` finding, open the picture.

- `confirmed`: you followed the scenario step by step in the code, and nothing stops it.
- `rejected`: you found what stops it. `location` is that place.
- `unproven`: the code alone does not settle it. `reason` says what would: a run, a picture, a value from a live system.

Do not judge the severity. If it is far wrong, say so in `reason`. Add no new findings.

Write one file, with one verdict for each finding in the files that the prompt names:

```json
{
  "commit": "<commit from the prompt>",
  "unit": "<unit>",
  "verdicts": [
    {
      "id": "danger-1",
      "verdict": "confirmed",
      "reason": "Nothing between the read and the write checks the state.",
      "location": "internal/x/y.go:120"
    }
  ]
}
```

`location` is one `path:line` that proves the verdict. Reply with `<file> <number of verdicts>`.
