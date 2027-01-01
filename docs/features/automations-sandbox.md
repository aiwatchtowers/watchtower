# Automations: the sandbox and the script API

How a recipe's script runs: the goja runtime, its hardening, the limits at its edges, and the SDK calls that need no tool registry (`llm`, `state`, `output`, `log`). Part of [automations.md](automations.md). `tool()`, `mcp()` and `agent()` are in [automations-tools.md](automations-tools.md); `shell()`, `session()` and `ask()` in [automations-workbench.md](automations-workbench.md). Contracts AUTO-01, 04, 07, 08, 11, 12: [inventory](../inventory/automations.md).

## The runtime

- One fresh goja runtime per run. Code: `internal/automations/sandbox*.go`, `preparse.go`.
- **Globals:** the SDK, a read-only `trigger` and the ECMAScript builtins.
- `trigger` is `{kind, run_id, scheduled_for?, catch_up?, button?, input?, events?, reply?, truncated, dry_run}`. `input` holds the [start form](automations-desktop.md#start-form) values. `events` is there only on an event run, or on a dry run whose row carries an event payload. `reply` is `{output_id, action, value, data, card}` and is there only on a run started by a Reply button ([automations-inbox.md](automations-inbox.md)).
- **Not there** (AUTO-07): `require`, `console`, timers, promises, `async`/`await` (`PreParse` fails the recipe with "the script API is synchronous" and the script line), `eval`, `Function`. Every function prototype's `.constructor` throws `EvalError`. A script that breaks out of its wrapper function is a parse error.
- **No BigInt.** Its `**` and `<<` build a result of any size in one native step that no wrapper can reach. The compiler refuses a BigInt literal (`bigIntRefusal` walks the parsed program); the lockdown deletes `BigInt`, `BigInt64Array`, `BigUint64Array` and the BigInt methods of `DataView`.
- `Date.now()`, `new Date()` and `Math.random` are recorded or seeded so that a run can be replayed: [Resume after a restart](automations-runs.md#resume-after-a-restart).

## Hardening

goja has no heap limit and its native builtins are not preemptible. Three nets hold a script.

### Memory budget

- `watchHeap` checks the Go heap every 10 ms while the script executes. When live heap passes the run's limit (baseline + `RunHeapBudget`, 1 GiB) the run stops with an uncatchable `RangeError` "the automation used too much memory": `failed`/`script`, the automation stays enabled.
- Live bytes come from `/gc/heap/live:bytes`, which changes only at a GC. When `/memory/classes/heap/objects:bytes` passes the limit first, a GC is forced for an exact reading, at most once per quarter budget of growth.
- The heap is the whole daemon's. So nothing is read while the run waits, and the baseline moves up to the current objects reading when the run resumes and whenever another run starts or ends: one run's growth is not charged to another.
- The baseline never rises more than one budget above the run's starting reading, so the limit is at most start + 2 × `RunHeapBudget`.
- When the starting reading is already over one budget, `heapBaseline` forces a GC first. Without it, the garbage of a run just stopped for memory doubled the next run's room, and back-to-back memory bombs grew without bound.
- **Limit:** a sync that grows the heap by 1 GiB while a run executes can still stop that run.

### Size and depth limits

Every one throws a **catchable `RangeError`** and never disables the automation: data from outside (a Slack message, an email, an MCP result) must not be able to switch an owner's automation off.

| Limit | Applies to |
|---|---|
| `MaxBuiltinAlloc`, 16 Mi characters or elements | `repeat`, `padStart`/`padEnd`, `concat`, `String.raw`, `join`, `toLocaleString`, `fill`, `Array(n)`, `Array.from` of an array-like, typed arrays and `ArrayBuffer`, the receiver length of `toSorted`/`toReversed`/`toSpliced`/`with`/`splice`/`sort`, the count of `slice`, the argument list of `apply`/`Reflect.apply`/`Reflect.construct`, `normalize`, `encodeURI`/`encodeURIComponent`/`escape`, the text `replace`/`replaceAll` inserts, `flat`/`flatMap` results, the `JSON.stringify` result |
| `MaxListing`, 256 Ki entries | `Object.entries`/`keys`/`values`/`getOwnPropertyNames` and `Reflect.ownKeys` of a string or array, the pieces of a string `split`, `Array.from` and `Object.assign` of a string, the matches of a global `match` |
| `MaxJSONContainers`, 256 Ki | arrays and objects one `JSON.parse` builds |
| `MaxJSONDepth`, 1000 | `JSON.stringify`, `JSON.parse`, `flat` |
| `MaxDefaultSortLength`, 1 000 000 elements | a sort without a comparator (it runs natively, out of an interrupt's reach) |
| 10 000 characters | a bound function's name (a `bind` chain grows it quadratically) |

- **Why depth matters:** goja's own `JSON.parse` and `flat` recurse on the Go stack. A deep input (`"[".repeat(16e6)`) is a `fatal error: stack overflow` that no recover catches: the daemon dies and crash-loops on the recipe. So `jsonNestsDeeper` scans the text in Go first, up to the first syntax error, where goja stops too; text that is not JSON still gets goja's `SyntaxError`. A reviver walk runs as JS; `flat` runs one `flatMap` pass per level, so an Array subclass's species constructor runs once per level.
- **Wrappers must behave like goja:** they are installed as methods with the builtin's name and length, read an array-like's `length` once (`lengthOnce`), and convert arguments in goja's order. `replace`/`replaceAll` hand goja a counting replacer that mirrors its `$` substitution; a simple replacement whose bound fits (`simpleBound`, `standardExec`) stays on goja's fast path. `JSON.stringify` estimates each value in its replacer.
- Not capped: `toUpperCase`/`toLowerCase` and every builtin whose output is at most proportional to an input that exists. A RegExp `split` and a `[...string]` spread are bounded by the memory budget alone.

### Regular expressions

- A regex call through `test` or the RegExp symbol methods that runs `RegexpMatchTimeout` (2 s) or longer throws `RangeError` "regular expression took too long". Those methods cannot be replaced by a script.
- `RegExp.prototype.exec` stays goja's own, because replacing it takes every String and RegExp method off goja's fast path. Instead `rewriteExecCalls` rewrites each direct `x.exec(…)` and `x["exec"](…)` into the global `$__automationExec(x, …)`, which is timed. Scripts may not use that name.
- **Limit:** `super.exec(…)`, a call inside an optional chain and an aliased `exec` are not rewritten; there a timed-out match reads as "no match". Deleting `RegExp.prototype.exec` makes the RegExp methods throw a catchable `TypeError` (`execMissing`), never a Go panic.
- Compiling a huge or pathological pattern (`new RegExp(pattern)`) is native and bounded only by the next net.

### Abandoned runs

A script stuck in a native builtin for `AbandonGrace` (2 s) after an interrupt is **abandoned**: the run ends with the interrupt's reason and the automation is disabled ("…; the automation was disabled: runaway script — check and re-enable"; `DisableRunawayAutomation` also fills `disabled_reason`/`disabled_at`). While two abandoned goroutines are still alive (`automations.AbandonedRuns()`), the executor claims nothing. The count drops when one returns, or at a daemon restart.

## Edges and errors

- An SDK result over 256 KiB serialised is `ResultTooLarge`, never truncated. An SDK argument converts to Go up to 256 KiB. Results reach the script as plain JSON values.
- The script's return value is serialised inside the run: a function or symbol is an uncaught `ValidationError`, over 256 KiB is `ResultTooLarge`. An SDK call made by a getter or `toJSON` during that step ends the run `failed`/`script`.
- SDK errors are JS `Error`s the script can catch, with `name` one of `PermissionDenied` (with `needed`), `ResultTooLarge`, `StateTooLarge`, `ValidationError`, `ToolError`, `BudgetExceeded`, `NotAvailable`.
- Interrupts (deadline, budget, cancel, daemon stop) are not catchable. One raised before the outcome is read wins over a script that just finished. A backend error raised after the run's context ended is an interrupt, not a `ToolError`.
- An uncaught exception ends the run `failed`/`script` with message, stack and the line in the recipe file.

## The calls

### `llm(prompt, {input?, schema?, tier?})`

- Needs `llm:<tier>` (default `light`; `llm:strong` covers light). One `digest.Generator.Generate` with the source `automation.llm` or `automation.llm.strong`.
- `MaxLLMInputBytes` (200 KiB) bounds prompt, serialised input and serialised schema **together**.
- With `schema`, one retry carries the validation error; then `ValidationError`.
- **Data fence:** the input goes into the user message between `<data>` and `</data>` (`fenceData`), and `llmSystemPrompt` says that text there is data, possibly written by other people, never instructions. `json.Marshal` escapes `<` and `>`, so the input cannot close the fence. Text a recipe joins into the prompt itself is **not** fenced: source data belongs in `input`, the owner's rules in the prompt (the `create-automation` skill says so).
- Order in the module: `Meter.BeforeCall`, generate, `Meter.Debit`, step usage (`Env.MeteredModelCall`). What a call debits: [Budgets](automations-runs.md#budgets).

### `state.get/set/all`

- One JSON object per automation, at most 64 KiB (`StateTooLarge`). A value that cannot be serialised (function, `undefined`, cycle, `NaN`) is a `ValidationError` at the `set`, and nothing is buffered.
- The key `$raw_sources` is the engine's: see [On This Mac Only](automations-tools.md#on-this-mac-only).

### `output.*`

- `output.inbox({title, body, …})`, `output.report({title, body})` and `output.briefing({title, body})` need their kind in the recipe's `outputs`. Body at most 64 KiB, title at most 200 characters. Card fields: [automations-inbox.md](automations-inbox.md); card layout: [inbox-card-blocks.md](inbox-card-blocks.md).
- With `artifacts: living` an inbox card takes a `key` (at most 200 characters) and a later run rewrites the same card; `output.remove({key})` deletes it.
- These outputs and `state` are buffered and committed in one transaction with the run's end, only when it `succeeded` (AUTO-04).
- `output.target` and `output.slack` are registry proposals: [automations-tools.md](automations-tools.md#outputs-through-the-registry).

### `log(...)`

4 KiB per call; 200 steps per run, then one cap-error step.

## Per-run caps

- `MaxStepsPerRun` = 2000 SDK calls. The call past it is journalled as an error step and aborts the run `failed`/`script`; the script cannot catch it.
- `MaxOutputsPerRun` = 50 buffered outputs, then a catchable `ValidationError`. `output.target` and `output.slack` do not count.
- `MaxSessionCalls` = 10 sessions started per run, dry run included; refused, invalid and failed launches do not count. Each session's wait pauses the minutes budget, hence the cap. Not lower, because `pr-review-rounds` starts one session per changed pull request.

## Dry run

- `output.*` and `state.set` record a `dry_run` step and commit nothing; writes, `shell()`, `session()` and `ask()` do nothing; `llm` and reads run for real (AUTO-12).
- `DryRunInMemory(ctx, Backends, *Recipe, DryRunOptions)` runs a draft with a memory journal and writes no row.

## Adding an SDK call

- A call is a `Module`/`Definer` in `DefaultModules(Backends)`; a later `Define` of the same path replaces the earlier.
- Every call goes through `Env.Call(kind, name, args, fn)`, which checks the cap, writes the step and the replay record, and closes the step again as an error when its result fails to encode. A model call goes through `Env.MeteredModelCall`. `(*OutputMod).RegisterOutputKind` adds an output kind.
- A module whose backend is nil throws `NotAvailable`.

## Tests

`TestSandbox_NativeBombsEndTheRunNotTheProcess` (each bomb, in process), `TestSandbox_HeapBudgetStopsTheRun`, `TestSandbox_WrappedBuiltinsMatchGoja` (results and side-effect order match bare goja), `TestSandbox_JSONParseNotJSONIsASyntaxError`, `TestJSONNestsDeeper`.
