// Tests of the per-session OpenCode plugin, on node:test so both bun and node
// run them (TestOpenCodePluginScript). A shell script stands in for the
// watchtower binary: it records its argv and stdin, then rings a FIFO, so a
// test waits for a call by reading, never by the clock. Timers are fake.
import { afterEach, beforeEach, test } from "node:test"
import assert from "node:assert/strict"
import { execFileSync } from "node:child_process"
import * as fs from "node:fs"
import { tmpdir } from "node:os"
import { dirname, join } from "node:path"
import { fileURLToPath, pathToFileURL } from "node:url"

const here = dirname(fileURLToPath(import.meta.url))
const OWN = "ses_own"
const CHILD = "ses_child"
const MINUTE = 60_000
const CAP = 64 * 1024 * 1024

type Call = { hook: string; pid: number; argv: string; input: any }

// Clock replaces the global timers, which is all the plugin uses.
class Clock {
  now = 0
  next = 1
  timers = new Map<number, { at: number; fn: () => void; hook: boolean }>()
  settling: (() => void)[] = []
  hooks = 0 // timed hook calls started so far (all but permission-wait)
  noHook = () => ![...this.timers.values()].some((t) => t.hook)
  // settled resolves once no hook call is running, so that advance cannot
  // time out one the test is not about.
  settled(): Promise<void> {
    return this.noHook() ? Promise.resolve() : new Promise((done) => this.settling.push(done))
  }
  // drained resolves once the queue has nothing more it may run now, so a
  // test can tell from the hooks count that a call was not made.
  async drained() {
    do {
      await this.settled()
      await new Promise((r) => setImmediate(r))
    } while (!this.noHook())
  }
  real = { set: globalThis.setTimeout, clear: globalThis.clearTimeout }
  install() {
    globalThis.setTimeout = ((fn: () => void, ms: number) => {
      const id = this.next++
      const hook = ms === 5_000 || ms === 30_000
      if (hook) this.hooks++
      this.timers.set(id, { at: this.now + ms, fn, hook })
      return { id, unref() {} }
    }) as any
    globalThis.clearTimeout = ((t: any) => {
      this.timers.delete(t?.id)
      if (this.noHook()) for (const done of this.settling.splice(0)) done()
    }) as any
  }
  restore() {
    globalThis.setTimeout = this.real.set
    globalThis.clearTimeout = this.real.clear
  }
  advance(ms: number) {
    this.now += ms
    for (const [id, t] of [...this.timers]) {
      if (t.at <= this.now && this.timers.delete(id)) t.fn()
    }
  }
}

// Bell reads "<pid> <hook>\n" lines from a FIFO the fake hook writes to.
class Bell {
  calls: Call[] = []
  waiters: { n: number; hook: string; done: (c: Call) => void }[] = []
  closed = false
  text = ""
  root: string
  fd: number
  constructor(root: string) {
    this.root = root
    this.fd = fs.openSync(join(root, "bell"), fs.constants.O_RDWR)
    this.read()
  }
  read() {
    const buf = Buffer.alloc(4096)
    fs.read(this.fd, buf, 0, buf.length, null, (err, n) => {
      if (this.closed || err) return fs.closeSync(this.fd)
      this.text += buf.toString("utf8", 0, n)
      const lines = this.text.split("\n")
      this.text = lines.pop()!
      for (const line of lines) this.ring(line)
      this.read()
    })
  }
  ring(line: string) {
    const [pid, hook] = line.split(" ")
    const raw = fs.readFileSync(join(this.root, "calls", pid), "utf8")
    const cut = raw.indexOf("\n")
    this.calls.push({ hook, pid: Number(pid), argv: raw.slice(0, cut), input: JSON.parse(raw.slice(cut + 1)) })
    this.waiters = this.waiters.filter((w) => {
      const found = this.of(w.hook)[w.n - 1]
      if (found) w.done(found)
      return !found
    })
  }
  of(hook: string) {
    return this.calls.filter((c) => c.hook === hook)
  }
  // nth resolves with the n-th call of the hook, now or when it comes.
  nth(hook: string, n = 1): Promise<Call> {
    const found = this.of(hook)[n - 1]
    return found ? Promise.resolve(found) : new Promise((done) => this.waiters.push({ n, hook, done }))
  }
  close() {
    this.closed = true
    fs.writeSync(this.fd, "\n") // releases the blocked read
  }
}

class World {
  root = fs.mkdtempSync(join(tmpdir(), "wt-opencode-"))
  dir = join(this.root, "session")
  binary = join(this.root, "watchtower")
  clock = new Clock()
  bell: Bell
  holdFd: number
  aliveFd = -1
  hooks: Record<string, (e: any) => Promise<void>> = {}
  prompts: any[] = []
  promptFails = false
  dispose: () => void = () => {}
  feed: { ev: any; taken: () => void }[] = []
  wake: () => void = () => {}

  constructor() {
    for (const d of [this.dir, join(this.root, "calls")]) fs.mkdirSync(d)
    execFileSync("mkfifo", ["bell", "hold", "alive"].map((n) => join(this.root, n)))
    // A held hook reads this FIFO: it gets EOF as soon as this process is
    // gone, so no stub outlives the test run.
    this.holdFd = fs.openSync(join(this.root, "hold"), fs.constants.O_RDWR)
    this.bell = new Bell(this.root)
    fs.writeFileSync(this.binary, `#!/bin/sh
D='${this.root}'
hook="$5"
{ printf '%s\\n' "$*"; cat; } > "$D/calls/$$"
[ -e "$D/deaf-$hook" ] && trap '' TERM
[ -e "$D/alive-$hook" ] && exec 9> "$D/alive"
printf '%s %s\\n' "$$" "$hook" > "$D/bell"
[ -e "$D/hold-$hook" ] && cat "$D/hold" > /dev/null
[ -e "$D/out-$hook" ] && cat "$D/out-$hook"
[ -e "$D/err-$hook" ] && cat "$D/err-$hook" >&2
[ -e "$D/code-$hook" ] && exit "$(cat "$D/code-$hook")"
exit 0
`, { mode: 0o755 })
  }
  set(kind: "out" | "err" | "code" | "hold" | "alive" | "deaf", hook: string, text = "") {
    fs.writeFileSync(join(this.root, `${kind}-${hook}`), text)
  }
  // hold makes the hook hang, holding the write end of the "alive" FIFO.
  hold(hook: string) {
    this.set("hold", hook)
    this.set("alive", hook)
    this.aliveFd = fs.openSync(join(this.root, "alive"), fs.constants.O_RDWR) // so the hook's open does not wait
  }
  // gone, called while the held hook runs, resolves when none of its
  // processes is left.
  gone(): Promise<unknown> {
    const fd = fs.openSync(join(this.root, "alive"), "r")
    fs.closeSync(this.aliveFd)
    return new Promise((done) => fs.read(fd, Buffer.alloc(1), 0, 1, null, () => done(fs.closeSync(fd))))
  }
  unset(kind: string, hook: string) {
    fs.rmSync(join(this.root, `${kind}-${hook}`))
  }
  get eventLog() {
    return join(this.dir, "events.jsonl")
  }
  lines(name: string): string[] {
    const path = join(this.dir, name)
    return fs.existsSync(path) ? fs.readFileSync(path, "utf8").split("\n").filter(Boolean) : []
  }
  async start(binary = this.binary, file?: string) {
    if (!file) {
      file = join(this.root, "index.ts")
      const source = fs.readFileSync(join(here, "watchtower", "index.ts"), "utf8")
      fs.writeFileSync(file, source
        .replace('"__WATCHTOWER_BINARY__"', () => JSON.stringify(binary))
        .replace('"__WATCHTOWER_SESSION_ID__"', () => JSON.stringify(OWN))
        .replace('"__WATCHTOWER_DIR__"', () => JSON.stringify(this.dir)))
    }
    this.clock.install()
    const world = this
    const plugin = (await import(pathToFileURL(file).href)).default
    this.dispose = await plugin.setup({
      location: { directory: "/work" },
      event: {
        async *subscribe({ signal }: { signal: AbortSignal }) {
          signal.addEventListener("abort", () => world.wake())
          while (!signal.aborted) {
            const item = world.feed.shift()
            if (!item) {
              await new Promise<void>((r) => (world.wake = r))
              continue
            }
            yield item.ev
            item.taken() // the plugin asked for the next event
          }
        },
      },
      tool: { hook: async (name: string, fn: any) => void (world.hooks[name] = fn) },
      permission: { hook: async (name: string, fn: any) => void (world.hooks[name] = fn) },
      session: {
        prompt: async (input: any) => {
          world.prompts.push(input)
          world.promptSeen(input)
          if (world.promptFails) throw new Error("server gone")
        },
      },
    })
    return plugin
  }
  promptSeen: (input: any) => void = () => {}
  nextPrompt(): Promise<any> {
    return new Promise((r) => (this.promptSeen = r))
  }
  // push resolves once the plugin has handled the event.
  push(ev: any): Promise<void> {
    return new Promise((taken) => {
      this.feed.push({ ev, taken })
      this.wake()
    })
  }
  emit(type: string, data: any, seq?: number) {
    return this.push({ id: "evt", type, data, ...(seq === undefined ? {} : { durable: { aggregateID: data.sessionID, seq, version: 1 } }) })
  }
  child() {
    return this.emit("session.created", { sessionID: CHILD, parentID: OWN }, 0)
  }
  before(sessionID = OWN, id = "call_1", tool = "shell") {
    return this.hooks["execute.before"]({ tool, info: { execute() {} }, sessionID, agent: "build", messageID: "msg_1", id, input: { command: "ls" } })
  }
  after(sessionID = OWN, id = "call_1", tool = "shell", metadata = {}) {
    return this.hooks["execute.after"]({ tool, sessionID, agent: "build", messageID: "msg_1", id, input: { command: "ls" }, status: "completed", result: { output: "big", metadata } })
  }
  states() {
    return this.bell.of("session-state").map((c) => [c.input.event, c.input.state])
  }
  close() {
    this.dispose()
    this.clock.restore()
    this.bell.close()
    fs.closeSync(this.holdFd)
    fs.rmSync(this.root, { recursive: true, force: true })
  }
}

// Go holds our stdin open: when go test dies, so do we (a test that waits for
// a call that never comes has no deadline of its own).
if (process.env.WATCHTOWER_PLUGIN_TEST_CHILD) {
  process.stdin.on("end", () => {
    w?.dispose() // stops the running stubs
    process.kill(process.pid, "SIGKILL") // process.exit waits for a read blocked on a FIFO
  }).resume()
  ;(process.stdin as any).unref?.()
}

let w: World
beforeEach(() => { w = new World() })
afterEach(() => w.close())

const deny = (reason: string) => JSON.stringify({ hookSpecificOutput: { hookEventName: "PreToolUse", permissionDecision: "deny", permissionDecisionReason: reason } })
const decide = (behavior: string, message?: string) => JSON.stringify({ hookSpecificOutput: { hookEventName: "PermissionRequest", decision: { behavior, message } } })
const block = (reason: string) => JSON.stringify({ decision: "block", reason })
const golden = (name: string) => fs.readFileSync(join(here, "..", "testdata", "l0", name), "utf8").split("\n").filter(Boolean).map((l) => JSON.parse(l))

test("setup sends hello, the heartbeat", async () => {
  await w.start()
  const c = await w.bell.nth("session-state")
  assert.equal(c.argv, "workbench hook --agent opencode session-state")
  assert.deepEqual(c.input, { event: "hello", session_id: OWN, cwd: "/work", payload: {} })
})

test("the captured turn: hooks in order and every durable event logged as received", async () => {
  await w.start()
  await w.bell.nth("session-state", 1)
  const mine = (v: any) => JSON.parse(JSON.stringify(v).replaceAll("ses_0000", OWN))
  const durable: any[] = []
  for (const line of mine(golden("L0-2-plugin-events.jsonl"))) {
    if (line.kind === "event") {
      if (line.data.durable) durable.push(line.data)
      if (line.data.type === "permission.replied") await w.bell.nth("permission-wait")
      await w.push(line.data)
      if (line.data.type === "session.execution.started") await w.bell.nth("session-state", 2)
    }
    if (line.kind === "tool.before") await w.hooks["execute.before"](line.data)
    if (line.kind === "tool.after") await w.hooks["execute.after"](line.data)
    if (line.kind === "permission.evaluate") {
      await w.hooks["evaluate"](line.data)
      assert.equal(line.data.effect, "ask")
    }
  }
  const stop = await w.bell.nth("ask-guard-stop")
  await w.bell.nth("check")
  assert.deepEqual(w.states(), [
    ["hello", undefined], ["session.execution.started", "working"],
    ["permission.replied", "working"], ["session.execution.succeeded", "idle"],
  ])
  assert.equal(durable.length, 20)
  assert.deepEqual(w.lines("events.jsonl").map((l) => JSON.parse(l)), durable)
  assert.ok(stop.input.last_assistant_message.startsWith("Here ar"))
  assert.equal(stop.input.stop_hook_active, false)
  const guard = w.bell.of("watchman-guard")[0].input
  assert.equal(guard.event, "tool.execute.before")
  assert.deepEqual(Object.keys(guard.payload).sort(), ["agent", "id", "input", "messageID", "sessionID", "tool"])
  assert.equal(guard.payload.input.command, "ls -a")
  assert.equal(w.bell.of("ask-guard-pre-tool-use").length, 1)
  assert.equal(w.bell.of("outside-touch")[0].input.event, "tool.execute.after")
  assert.equal(w.bell.of("permission-wait")[0].input.payload.action, "shell")
  assert.deepEqual(w.prompts, [])
})

test("binary missing: logged once, no turn or tool blocked", async () => {
  await w.start(join(w.root, "gone"))
  await w.emit("session.execution.started", { sessionID: OWN }, 1)
  await w.before()
  await w.after()
  const ask: any = { sessionID: OWN, action: "shell", effect: "ask" }
  await w.hooks["evaluate"](ask)
  assert.equal(ask.effect, "ask")
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 2)
  assert.equal(w.lines("plugin.log").length, 1)
  assert.match(w.lines("plugin.log")[0], /ses_own.*could not start/)
  assert.equal(w.lines("events.jsonl").length, 2)
})

test("a guard denial throws its reason", async () => {
  await w.start()
  w.set("out", "watchman-guard", deny("Parked for the owner: push"))
  await assert.rejects(w.before(), { message: "Parked for the owner: push" })
  w.unset("out", "watchman-guard")
  w.set("out", "ask-guard-pre-tool-use", deny("use ask_owner"))
  await assert.rejects(w.before(), { message: "use ask_owner" })
  w.unset("out", "ask-guard-pre-tool-use")
  w.set("code", "watchman-guard", "2")
  w.set("err", "watchman-guard", "refused by exit code\n")
  await assert.rejects(w.before(), { message: "refused by exit code" })
})

test("a tool of any session in this process passes the guard", async () => {
  await w.start()
  w.set("out", "watchman-guard", deny("no"))
  await assert.rejects(w.before("ses_other"), { message: "no" })
})

test("a guard that exits non-zero or prints garbage lets the tool run, logged once each", async () => {
  await w.start()
  w.set("out", "watchman-guard", "not json")
  await w.before()
  await w.before()
  w.set("code", "watchman-guard", "1")
  w.set("out", "watchman-guard", deny("a crashed hook decides nothing"))
  await w.before()
  assert.equal(w.lines("plugin.log").length, 2)
})

test("a guard that hangs is killed with its children after 5 s and the tool runs", async () => {
  await w.start()
  w.hold("watchman-guard")
  await w.clock.settled() // hello
  const run = w.before()
  await w.bell.nth("watchman-guard")
  const gone = w.gone()
  w.clock.advance(4_999)
  assert.equal(w.lines("plugin.log").length, 0)
  w.clock.advance(1)
  await run
  await gone
  assert.match(w.lines("plugin.log")[0], /watchman-guard timed out/)
})

test("a hook that floods stdout is stopped and decides nothing", async () => {
  await w.start()
  w.set("out", "watchman-guard", " ".repeat(2 * 1024 * 1024) + deny("late"))
  await w.before()
  assert.match(w.lines("plugin.log")[0], /too much output/)
})

test("evaluate: allow and deny are set, no opinion leaves ask, a set effect is not reopened", async () => {
  await w.start()
  const ask = async (effect = "ask") => {
    const e: any = { sessionID: OWN, agent: "build", action: "shell", resources: ["ls"], source: {}, effect }
    await w.hooks["evaluate"](e)
    return [e.effect, e.message]
  }
  assert.deepEqual(await ask(), ["ask", undefined])
  w.set("out", "permission-evaluate", decide("allow"))
  assert.deepEqual(await ask(), ["allow", undefined])
  assert.deepEqual(await ask("deny"), ["deny", undefined])
  w.set("out", "permission-evaluate", decide("deny", "Parked for the owner: push"))
  assert.deepEqual(await ask(), ["deny", "Parked for the owner: push"])
  w.set("out", "permission-evaluate", "garbage")
  assert.deepEqual(await ask(), ["ask", undefined])
  assert.deepEqual(w.bell.of("permission-evaluate")[0].input.payload,
    { sessionID: OWN, agent: "build", action: "shell", resources: ["ls"], source: {} })
})

test("evaluate hook times out -> ask", async () => {
  await w.start()
  w.set("hold", "permission-evaluate")
  w.set("out", "permission-evaluate", decide("allow"))
  const e: any = { sessionID: OWN, action: "shell", effect: "ask" }
  const run = w.hooks["evaluate"](e)
  await w.bell.nth("permission-evaluate")
  w.clock.advance(5_000)
  await run
  assert.equal(e.effect, "ask")
})

test("a blocked stop re-prompts once; the turn it caused is marked stop_hook_active", async () => {
  await w.start()
  w.set("out", "ask-guard-stop", block("File an ask"))
  const prompted = w.nextPrompt()
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 1)
  assert.deepEqual(await prompted, { sessionID: OWN, text: "File an ask" })
  assert.equal(w.bell.of("check").length, 0)
  w.unset("out", "ask-guard-stop")
  await w.emit("session.execution.started", { sessionID: OWN }, 2)
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 3)
  assert.equal((await w.bell.nth("ask-guard-stop", 2)).input.stop_hook_active, true)
  await w.bell.nth("check")
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 4)
  assert.equal((await w.bell.nth("ask-guard-stop", 3)).input.stop_hook_active, false)
})

test("a blocked board check re-prompts too", async () => {
  await w.start()
  w.set("out", "check", block("Move the target"))
  const prompted = w.nextPrompt()
  await w.emit("session.execution.failed", { sessionID: OWN, error: { type: "x" } }, 1)
  assert.equal((await prompted).text, "Move the target")
})

test("ask guard re-prompt fails: the turn ends unguarded and the decision is logged", async () => {
  await w.start()
  w.set("out", "ask-guard-stop", block("File an ask"))
  w.promptFails = true
  const prompted = w.nextPrompt()
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 1)
  await prompted
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 2)
  const next = await w.bell.nth("ask-guard-stop", 2)
  assert.equal(next.input.stop_hook_active, false)
  assert.match(w.lines("plugin.log")[0], /ses_own.*unguarded.*server gone.*File an ask/)
})

test("a new turn stops the guards of the last one and never gets their re-prompt", async () => {
  await w.start()
  w.hold("ask-guard-stop")
  w.set("out", "ask-guard-stop", block("late"))
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 1)
  await w.bell.nth("ask-guard-stop")
  const gone = w.gone()
  await w.emit("session.execution.started", { sessionID: OWN }, 2)
  await gone
  await w.bell.nth("session-state", 3)
  assert.deepEqual(w.states().at(-1), ["session.execution.started", "working"])
  assert.equal(w.bell.of("check").length, 0)
  assert.deepEqual(w.prompts, [])
})

test("an interrupted turn goes idle without the guards", async () => {
  await w.start()
  await w.bell.nth("session-state")
  await w.emit("session.execution.interrupted", { sessionID: OWN, reason: "user" }, 1)
  await w.bell.nth("session-state", 2)
  assert.deepEqual(w.states()[1], ["session.execution.interrupted", "idle"])
  await w.clock.drained()
  assert.equal(w.clock.hooks, 2) // hello and idle, no guard
})

test("idle with running child: working and no guards until the child ends", async () => {
  await w.start()
  await w.bell.nth("session-state")
  await w.child()
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 5)
  await w.bell.nth("session-state", 2)
  assert.deepEqual(w.states()[1], ["session.execution.succeeded", "working"])
  await w.emit("session.execution.succeeded", { sessionID: CHILD }, 9)
  await w.bell.nth("check")
  assert.deepEqual(w.states()[2], ["session.execution.succeeded", "idle"])
  // The guards ran after the idle that followed the child, not before it.
  assert.deepEqual(w.bell.calls.map((c) => c.hook), ["session-state", "session-state", "session-state", "ask-guard-stop", "check"])
  // A child's events are not in the session's own log.
  assert.deepEqual(w.lines("events.jsonl").map((l) => JSON.parse(l).data.sessionID), [OWN])
})

test("child failed or deleted releases the parent; a grandchild holds it", async () => {
  await w.start()
  await w.child()
  await w.emit("session.created", { sessionID: "ses_grand", parentID: CHILD }, 0)
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 5)
  await w.clock.drained()
  const before = w.clock.hooks
  await w.emit("session.execution.failed", { sessionID: CHILD, error: {} }, 2)
  await w.clock.drained()
  assert.equal(w.clock.hooks, before)
  await w.emit("session.deleted", { sessionID: "ses_grand" }, 3)
  await w.bell.nth("check")
  assert.deepEqual(w.states().at(-1), ["session.execution.succeeded", "idle"])
})

test("a child known only from the subagent tool's result counts", async () => {
  await w.start()
  await w.bell.nth("session-state")
  await w.after(OWN, "call_1", "subagent", { sessionID: CHILD, status: "running" })
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 5)
  await w.bell.nth("session-state", 2)
  assert.deepEqual(w.states()[1], ["session.execution.succeeded", "working"])
})

test("child silent 10 min releases the parent; each of its events restarts the wait", async () => {
  await w.start()
  await w.child()
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 5)
  await w.bell.nth("session-state", 2)
  await w.clock.drained()
  const before = w.clock.hooks
  w.clock.advance(9 * MINUTE)
  await w.emit("session.text.delta", { sessionID: CHILD })
  w.clock.advance(9 * MINUTE)
  await w.clock.drained()
  assert.equal(w.clock.hooks, before)
  w.clock.advance(MINUTE)
  await w.bell.nth("ask-guard-stop")
  assert.deepEqual(w.states().at(-1), ["session.execution.succeeded", "idle"])
})

test("child with an open tool call silent 30 min stays running", async () => {
  await w.start()
  await w.bell.nth("session-state")
  await w.child()
  await w.before(CHILD, "call_9")
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 5)
  await w.bell.nth("session-state", 2)
  await w.clock.drained()
  const before = w.clock.hooks
  w.clock.advance(30 * MINUTE)
  await w.clock.drained()
  assert.equal(w.clock.hooks, before)
  await w.after(CHILD, "call_9")
  w.clock.advance(9 * MINUTE)
  await w.clock.drained()
  assert.equal(w.clock.hooks, before + 1) // outside-touch
  w.clock.advance(MINUTE)
  await w.bell.nth("check")
  assert.deepEqual(w.states().map((s) => s[1]), [undefined, "working", "idle"])
})

test("a child's refused tool call is not left open", async () => {
  await w.start()
  await w.child()
  w.set("out", "watchman-guard", deny("no"))
  await assert.rejects(w.before(CHILD, "call_9"))
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 5)
  await w.bell.nth("session-state", 2)
  await w.clock.settled()
  w.clock.advance(10 * MINUTE)
  await w.bell.nth("check")
})

test("child asks permission -> parent row shows the wait, reply -> working", async () => {
  await w.start()
  await w.bell.nth("session-state")
  await w.child()
  w.hold("permission-wait")
  await w.emit("permission.asked", { id: "per_1", sessionID: CHILD, action: "shell", resources: ["ls"] })
  const wait = await w.bell.nth("permission-wait")
  const gone = w.gone()
  assert.equal(wait.input.session_id, OWN)
  assert.equal(wait.input.payload.sessionID, CHILD)
  // The parent's idle must not paint over the wait, and the wait has no limit.
  await w.clock.drained()
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 5)
  w.clock.advance(24 * 60 * MINUTE)
  await w.clock.drained()
  assert.equal(w.clock.hooks, 1) // hello only
  await w.emit("permission.replied", { sessionID: CHILD, requestID: "per_1", reply: "once" })
  await gone
  await w.bell.nth("session-state", 2)
  assert.deepEqual(w.states()[1], ["permission.replied", "working"])
  assert.equal(w.bell.of("ask-guard-stop").length, 0)
})

test("the next state waits for a closing permission wait, killed after 2 s if it ignores SIGTERM", async () => {
  await w.start()
  w.hold("permission-wait")
  w.set("deaf", "permission-wait")
  await w.emit("permission.asked", { id: "per_1", sessionID: OWN })
  await w.bell.nth("permission-wait")
  const gone = w.gone()
  await w.emit("permission.replied", { sessionID: OWN, requestID: "per_1" })
  await w.clock.drained()
  assert.equal(w.clock.hooks, 1) // hello only
  w.clock.advance(2_000)
  await gone
  await w.bell.nth("session-state", 2)
  assert.deepEqual(w.states()[1], ["permission.replied", "working"])
})

test("states that pile up behind a slow hook are sent as the last one", async () => {
  w.set("hold", "session-state")
  await w.start()
  await w.bell.nth("session-state") // hello hangs
  for (let seq = 1; seq < 50; seq++) await w.emit("session.execution.started", { sessionID: OWN, seq }, seq)
  w.unset("hold", "session-state")
  w.clock.advance(5_000)
  assert.equal((await w.bell.nth("session-state", 2)).input.payload.seq, 49)
  await w.clock.drained()
  assert.equal(w.clock.hooks, 2)
})

test("two permission waits: working only after the last reply", async () => {
  await w.start()
  await w.bell.nth("session-state")
  w.set("hold", "permission-wait")
  await w.emit("permission.asked", { id: "per_1", sessionID: OWN })
  await w.emit("permission.asked", { id: "per_2", sessionID: OWN })
  await w.bell.nth("permission-wait", 2)
  await w.emit("permission.replied", { sessionID: OWN, requestID: "per_1" })
  await w.emit("permission.replied", { sessionID: OWN, requestID: "per_2" })
  await w.bell.nth("session-state", 2)
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 5)
  await w.bell.nth("check")
  assert.equal(w.states().length, 3)
})

test("a permission wait ends with its session's turn when no reply comes", async () => {
  await w.start()
  w.hold("permission-wait")
  await w.emit("permission.asked", { id: "per_1", sessionID: OWN })
  await w.bell.nth("permission-wait")
  const gone = w.gone()
  await w.emit("session.execution.interrupted", { sessionID: OWN, reason: "user" }, 5)
  await gone
  await w.bell.nth("session-state", 2)
  assert.deepEqual(w.states()[1], ["session.execution.interrupted", "idle"])
})

test("dispose stops a permission wait", async () => {
  await w.start()
  w.hold("permission-wait")
  await w.emit("permission.asked", { id: "per_1", sessionID: OWN })
  await w.bell.nth("permission-wait")
  const gone = w.gone()
  w.dispose()
  await gone
})

test("another top-level session writes nothing on the row or in the log", async () => {
  await w.start()
  await w.bell.nth("session-state")
  await w.emit("session.created", { sessionID: "ses_other" }, 0)
  await w.emit("session.execution.succeeded", { sessionID: "ses_other" }, 1)
  await w.emit("permission.asked", { id: "per_1", sessionID: "ses_other" })
  await w.emit("session.execution.started", { sessionID: OWN }, 1)
  await w.bell.nth("session-state", 2)
  assert.equal(w.bell.calls.length, 2)
  assert.equal(w.lines("events.jsonl").length, 1)
})

test("garbage events are skipped", async () => {
  await w.start()
  await w.bell.nth("session-state")
  for (const ev of [null, undefined, 1, {}, { type: 5 }, { type: "session.created" }, { type: "permission.replied", data: null }]) await w.push(ev)
  await w.emit("session.execution.started", { sessionID: OWN }, 1)
  await w.bell.nth("session-state", 2)
})

test("log write fails: hook calls go on, logged once", async () => {
  fs.mkdirSync(w.eventLog) // appending to a directory fails
  await w.start()
  await w.bell.nth("session-state")
  await w.emit("session.execution.started", { sessionID: OWN }, 1)
  await w.bell.nth("session-state", 2)
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 2)
  await w.bell.nth("check")
  assert.equal(w.lines("plugin.log").length, 1)
  assert.match(w.lines("plugin.log")[0], /event log/)
  // Writable again: the next event is logged.
  fs.rmdirSync(w.eventLog)
  await w.emit("session.execution.started", { sessionID: OWN }, 3)
  assert.equal(w.lines("events.jsonl").length, 1)
})

test("the whole session dir gone: hook calls still go out", async () => {
  await w.start()
  fs.rmSync(w.dir, { recursive: true })
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 1)
  await w.bell.nth("check")
})

test("cap reached: one truncated line, no more appends, not even after a restart", async () => {
  const fill = CAP - 200
  fs.writeFileSync(w.eventLog, "")
  fs.truncateSync(w.eventLog, fill - 1)
  fs.appendFileSync(w.eventLog, "\n")
  await w.start()
  const tail = () => fs.readFileSync(w.eventLog).subarray(fill).toString("utf8")
  await w.emit("session.execution.started", { sessionID: OWN }, 1)
  assert.equal(JSON.parse(tail()).durable.seq, 1)
  const first = tail()
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 2)
  await w.emit("session.execution.started", { sessionID: OWN }, 3)
  assert.equal(tail(), first + '{"truncated":true}\n')
  assert.ok(fs.statSync(w.eventLog).size <= CAP)
  w.dispose()
  await w.start()
  await w.emit("session.execution.started", { sessionID: OWN }, 4)
  assert.equal(tail(), first + '{"truncated":true}\n')
})

test("restart after a half line: the next event starts on its own line", async () => {
  fs.writeFileSync(w.eventLog, '{"seq":1}\n{"half')
  await w.start()
  await w.emit("session.execution.started", { sessionID: OWN }, 2)
  const lines = w.lines("events.jsonl")
  assert.equal(lines.length, 3)
  assert.equal(JSON.parse(lines[2]).durable.seq, 2)
})

// Set by TestOpenCodePluginScript: the file renderPlugin made for a binary
// whose path holds quotes, a backslash, "$&" and a newline.
if (process.env.WATCHTOWER_RENDERED_PLUGIN) {
  test("the plugin rendered by Go starts the binary at an awkward path", async () => {
    fs.symlinkSync(w.binary, process.env.WATCHTOWER_RENDERED_BINARY!)
    const plugin = await w.start("", process.env.WATCHTOWER_RENDERED_PLUGIN)
    assert.equal(plugin.id, "watchtower")
    const c = await w.bell.nth("session-state")
    assert.equal(c.input.session_id, process.env.WATCHTOWER_RENDERED_SESSION)
  })
}
