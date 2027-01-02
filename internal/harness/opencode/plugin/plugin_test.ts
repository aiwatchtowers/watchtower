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

// Clock replaces the global timers and performance.now, which is all the
// plugin uses.
class Clock {
  // One count for all clocks: a hook of a closed World may end later, and its
  // clearTimeout must not hit a timer of the next World.
  static next = 1
  now = 0
  timers = new Map<number, { at: number; ms: number; fn: () => void; hook: boolean }>()
  arming: { ms: number; done: () => void }[] = []
  settling: (() => void)[] = []
  hooks = 0 // hook calls started so far
  noHook = () => ![...this.timers.values()].some((t) => t.hook)
  // settled resolves once no hook call is running, so that advance cannot
  // time out one the test is not about.
  settled(): Promise<void> {
    return this.noHook() ? Promise.resolve() : new Promise((done) => this.settling.push(done))
  }
  heard: () => Promise<void> = async () => {} // Bell.heard, set by World
  // drained resolves once the queue has nothing more it may run now and the
  // bell has told of every call that ended, so a test can tell from the hooks
  // count, or from the calls, that one was not made.
  async drained() {
    let hooks: number
    do {
      hooks = this.hooks
      await this.settled()
      await this.heard()
      await new Promise((r) => setImmediate(r))
      // A hook started since may have ended too, its line still unread.
    } while (!this.noHook() || this.hooks !== hooks)
  }
  // armed resolves once a timer of ms is pending.
  armed(ms: number): Promise<void> {
    return [...this.timers.values()].some((t) => t.ms === ms) ? Promise.resolve() : new Promise((done) => this.arming.push({ ms, done }))
  }
  real = { set: globalThis.setTimeout, clear: globalThis.clearTimeout }
  install() {
    performance.now = () => this.now
    globalThis.setTimeout = ((fn: () => void, ms: number) => {
      const id = Clock.next++
      const hook = ms === 5_000 || ms === 30_000
      if (hook) this.hooks++
      this.timers.set(id, { at: this.now + ms, ms, fn, hook })
      this.arming = this.arming.filter((a) => a.ms !== ms || a.done())
      return { id, unref() {} }
    }) as any
    globalThis.clearTimeout = ((t: any) => {
      this.timers.delete(t?.id)
      if (this.noHook()) for (const done of this.settling.splice(0)) done()
    }) as any
  }
  restore() {
    delete (performance as any).now // the prototype's is back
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
  hearing: (() => void)[] = []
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
  // heard resolves once every line now in the FIFO is read: a hook may be seen
  // to exit before the line it wrote is.
  heard(): Promise<void> {
    return new Promise((done) => {
      this.hearing.push(done)
      fs.writeSync(this.fd, "heard\n")
    })
  }
  ring(line: string) {
    if (line === "heard") return this.hearing.shift()!()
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
  promptAnswer?: Promise<void> // a failing prompt fails once this resolves
  dispose: () => void = () => {}
  feed: { ev?: any; over?: string; taken: () => void }[] = []
  subscriptions = 0
  open = 0 // subscriptions being read now
  subscribeFails = false
  refusedHook = "" // the host throws when the plugin registers this one
  wake: () => void = () => {}

  constructor() {
    for (const d of [this.dir, join(this.root, "calls")]) fs.mkdirSync(d)
    execFileSync("mkfifo", ["bell", "hold", "alive"].map((n) => join(this.root, n)))
    // A held hook reads this FIFO: it gets EOF as soon as this process is
    // gone, so no stub outlives the test run.
    this.holdFd = fs.openSync(join(this.root, "hold"), fs.constants.O_RDWR)
    this.bell = new Bell(this.root)
    this.clock.heard = () => this.bell.heard()
    // The held cat starts before the bell rings, so a SIGTERM sent on the bell
    // reaches it too, and "hold" is open by then, so release cannot come before
    // the open; opened read-write, the bell never blocks an orphan.
    fs.writeFileSync(this.binary, `#!/bin/sh
D='${this.root}'
hook="$5"
{ printf '%s\\n' "$*"; cat; } > "$D/calls/$$"
[ -e "$D/deaf-$hook" ] && trap '' TERM
[ -e "$D/term-$hook" ] && trap 'printf "%s %s\\n" "$$" "term-$hook" 1<> "$D/bell"; exit 143' TERM
[ -e "$D/alive-$hook" ] && exec 9> "$D/alive"
[ -e "$D/hold-$hook" ] && { exec 8< "$D/hold"; cat <&8 > /dev/null & }
printf '%s %s\\n' "$$" "$hook" 1<> "$D/bell"
wait
[ -e "$D/out-$hook" ] && cat "$D/out-$hook"
[ -e "$D/err-$hook" ] && cat "$D/err-$hook" >&2
[ -e "$D/code-$hook" ] && exit "$(cat "$D/code-$hook")"
exit 0
`, { mode: 0o755 })
  }
  set(kind: "out" | "err" | "code" | "hold" | "alive" | "deaf" | "term", hook: string, text = "") {
    fs.writeFileSync(join(this.root, `${kind}-${hook}`), text)
  }
  // hold makes the hook hang, holding the write end of the "alive" FIFO.
  hold(hook: string) {
    this.set("hold", hook)
    this.set("alive", hook)
    this.aliveFd = fs.openSync(join(this.root, "alive"), fs.constants.O_RDWR) // so the hook's open does not wait
  }
  // release lets a hook held by set("hold", hook) go on to its end.
  release(hook: string) {
    this.unset("hold", hook)
    fs.closeSync(this.holdFd) // its cat reads EOF
    this.holdFd = fs.openSync("/dev/null", "r")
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
  // spawnModule stands in for node:child_process.
  async start(binary = this.binary, file?: string, spawnModule = "node:child_process", session = OWN) {
    process.env.WATCHTOWER_SESSION_ID = session // the plugin reads it when it loads
    if (!file) {
      file = join(this.root, "index.ts")
      const source = fs.readFileSync(join(here, "watchtower", "index.ts"), "utf8")
      assert.ok(source.includes('from "node:child_process"'))
      fs.writeFileSync(file, source
        .replace('from "node:child_process"', () => `from ${JSON.stringify(spawnModule)}`)
        .replace('"__WATCHTOWER_BINARY__"', () => JSON.stringify(binary))
        .replace('"__WATCHTOWER_DIR__"', () => JSON.stringify(this.dir)))
    }
    this.clock.install()
    const world = this
    const plugin = (await import(pathToFileURL(file).href)).default
    this.dispose = await plugin.setup({
      location: { directory: "/work" },
      event: {
        async *subscribe({ signal }: { signal: AbortSignal }) {
          world.subscriptions++
          if (world.subscribeFails) throw new Error("no stream")
          signal.addEventListener("abort", () => world.wake())
          world.open++
          try {
            while (!signal.aborted) {
              const item = world.feed.shift()
              if (!item) {
                await new Promise<void>((r) => (world.wake = r))
                continue
              }
              if (item.over !== undefined) {
                item.taken()
                if (item.over) throw new Error(item.over)
                return
              }
              yield item.ev
              item.taken() // the plugin asked for the next event
            }
          } finally {
            world.open--
          }
        },
      },
      tool: { hook: (name: string, fn: any) => world.register(name, fn) },
      permission: { hook: (name: string, fn: any) => world.register(name, fn) },
      session: {
        prompt: async (input: any) => {
          world.prompts.push(input)
          world.promptSeen(input)
          await world.promptAnswer
          if (world.promptFails) throw new Error("server gone")
        },
      },
    })
    return plugin
  }
  async register(name: string, fn: any) {
    if (name === this.refusedHook) throw new Error("not here")
    this.hooks[name] = fn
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
  // endStream ends the event stream, with an error when it has a message.
  endStream(over = ""): Promise<void> {
    return new Promise((taken) => {
      this.feed.push({ over, taken })
      this.wake()
    })
  }
  text(assistantMessageID: string, ordinal: number, text: string) {
    return this.emit("session.text.ended", { sessionID: OWN, assistantMessageID, ordinal, text })
  }
  // inbox is a message put into the session's input, as L0-13 shows it.
  inbox(text: string) {
    return this.emit("session.inbox.enqueued", { sessionID: OWN, inboxID: "inb", item: { type: "user", payload: { text }, delivery: "steer" } })
  }
  // step begins an assistant message, as L0-2 shows it.
  step(assistantMessageID: string) {
    return this.emit("session.step.started", { sessionID: OWN, assistantMessageID, agent: "build" })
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
  assert.deepEqual(c.input, { event: "hello", session_id: OWN, cwd: "/work", tool_guard: true, payload: {} })
})

test("the host refuses the hook before a tool: hello and the states go on, and say there is no guard", async () => {
  w.refusedHook = "execute.before"
  await w.start()
  assert.equal((await w.bell.nth("session-state")).input.tool_guard, false)
  await w.emit("session.execution.started", { sessionID: OWN }, 1)
  const { input } = await w.bell.nth("session-state", 2)
  assert.equal(input.state, "working")
  assert.equal(input.tool_guard, false)
  assert.match(w.lines("plugin.log")[0], /refused the execute.before hook: not here/)
})

test("the host refuses the permission hook: fetch would go unseen, so there is no guard", async () => {
  w.refusedHook = "evaluate"
  await w.start()
  assert.equal((await w.bell.nth("session-state")).input.tool_guard, false)
})

test("the host refuses the hook after a tool: the guard stands", async () => {
  w.refusedHook = "execute.after"
  await w.start()
  assert.equal((await w.bell.nth("session-state")).input.tool_guard, true)
})

test("the captured turn: hooks in order and every durable event logged as received", async () => {
  await w.start()
  await w.bell.nth("session-state", 1)
  const mine = (v: any) => JSON.parse(JSON.stringify(v).replaceAll("ses_0000", OWN))
  const durable: any[] = []
  for (const line of mine(golden("L0-2-plugin-events.jsonl"))) {
    if (line.kind === "event") {
      if (line.data.durable) durable.push(line.data)
      if (line.data.type === "permission.replied") await w.bell.nth("session-state", 4)
      await w.push(line.data)
      if (line.data.type === "session.execution.started") await w.bell.nth("session-state", 3)
    }
    if (line.kind === "tool.before") await w.hooks["execute.before"](line.data)
    if (line.kind === "tool.after") await w.hooks["execute.after"](line.data)
    if (line.kind === "permission.evaluate") {
      await w.hooks["evaluate"](line.data)
      assert.equal(line.data.effect, "ask")
    }
  }
  const stop = await w.bell.nth("ask-guard-stop")
  await w.clock.drained()
  // No idle: the Go stop handler writes it once the stop passes.
  assert.deepEqual(w.states(), [
    ["hello", undefined], ["session.inbox.enqueued", undefined], ["session.execution.started", "working"],
    ["permission.asked", "approval"], ["permission.replied", "working"],
  ])
  assert.equal(durable.length, 20)
  assert.deepEqual(w.lines("events.jsonl").map((l) => JSON.parse(l)), durable)
  assert.ok(stop.input.last_assistant_message.startsWith("Here ar"))
  assert.equal(stop.input.stop_hook_active, false)
  const guard = w.bell.of("watchman-guard")[0].input
  assert.equal(guard.event, "tool.execute.before")
  assert.deepEqual(Object.keys(guard.payload).sort(), ["agent", "codemode", "id", "input", "messageID", "sessionID", "tool"])
  assert.equal(guard.payload.input.command, "ls -a")
  assert.equal(w.bell.of("ask-guard-pre-tool-use").length, 1)
  assert.equal(w.bell.of("session-state")[3].input.payload.action, "shell")
  assert.deepEqual([...new Set(w.bell.calls.map((c) => c.hook))].sort(),
    ["ask-guard-pre-tool-use", "ask-guard-stop", "permission-evaluate", "session-state", "watchman-guard"])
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

test("a guard that hangs is stopped after 5 s and the tool runs; deaf to SIGTERM, it is killed 2 s later", async () => {
  await w.start()
  w.hold("watchman-guard")
  w.set("deaf", "watchman-guard")
  await w.clock.settled() // hello
  const run = w.before()
  await w.bell.nth("watchman-guard")
  let left = true
  const gone = w.gone().then(() => (left = false))
  w.clock.advance(4_999)
  assert.equal(w.lines("plugin.log").length, 0)
  w.clock.advance(1)
  await run // not held up by the grace
  assert.match(w.lines("plugin.log")[0], /watchman-guard timed out/)
  w.clock.advance(1_999)
  await new Promise((r) => setImmediate(r))
  assert.equal(left, true)
  w.clock.advance(1)
  await gone
})

test("a timed out or cancelled hook gets SIGTERM and time to stop its own children", async () => {
  await w.start()
  w.set("hold", "watchman-guard")
  w.set("term", "watchman-guard")
  await w.clock.settled()
  const run = w.before()
  await w.bell.nth("watchman-guard")
  w.clock.advance(5_000)
  await run
  await w.bell.nth("term-watchman-guard")

  w.set("hold", "ask-guard-stop")
  w.set("term", "ask-guard-stop")
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 1)
  await w.bell.nth("ask-guard-stop")
  await w.emit("session.execution.started", { sessionID: OWN }, 2)
  await w.bell.nth("term-ask-guard-stop")
})

test("no descriptors left: spawn's child without pipes is a hook that could not start", async () => {
  const module = join(w.root, "spawn.mjs")
  fs.writeFileSync(module, `import { EventEmitter } from "node:events"
export function spawn() {
  const child = new EventEmitter()
  process.nextTick(() => child.emit("error", new Error("spawn EMFILE")))
  return child
}
`)
  await w.start(undefined, undefined, module)
  await w.before()
  const ask: any = { sessionID: OWN, action: "shell", effect: "ask" }
  await w.hooks["evaluate"](ask)
  assert.equal(ask.effect, "ask")
  await new Promise((r) => setImmediate(r))
  assert.equal(w.lines("plugin.log").length, 1)
  assert.match(w.lines("plugin.log")[0], /could not start/)
})

test("what a hook that exits 0 says on stderr is logged once per hook", async () => {
  await w.start()
  w.set("err", "watchman-guard", "watchtower: no database\n")
  w.set("err", "ask-guard-pre-tool-use", "watchtower: no database\n")
  await w.before()
  await w.before()
  const lines = w.lines("plugin.log")
  assert.equal(lines.length, 2)
  assert.ok(lines.every((l) => l.includes("watchtower: no database")))
  assert.ok(lines.some((l) => l.includes("watchman-guard")))
})

test("a hook that floods stdout is stopped and decides nothing", async () => {
  await w.start()
  w.set("out", "watchman-guard", " ".repeat(2 * 1024 * 1024) + deny("late"))
  await w.before()
  assert.match(w.lines("plugin.log")[0], /too much output/)
})

test("the guard is told which calls come from the code of an execute call", async () => {
  await w.start()
  for (const codemode of [true, false, undefined]) {
    await w.hooks["execute.before"]({ tool: "acme_do", codemode, sessionID: OWN, id: "c", input: {} })
  }
  await w.bell.nth("watchman-guard", 3) // a hook's exit may be seen before its bell
  assert.deepEqual(w.bell.of("watchman-guard").map((c) => c.input.payload.codemode), [true, false, undefined])
})

const fetchAsk = (over: any = {}): any => ({
  sessionID: OWN, agent: "build", action: "webfetch", resources: ["https://example.com/a"],
  metadata: { method: "POST", url: "https://example.com/a" }, source: { type: "tool", id: "call_x" }, effect: "allow", ...over,
})

test("a fetch in an execute call passes the guard whatever OpenCode's answer; a refusal throws", async () => {
  await w.start()
  await w.before(OWN, "call_x", "execute")
  for (const effect of ["allow", "ask", "deny"]) {
    const e = fetchAsk({ effect })
    await w.hooks["evaluate"](e)
    assert.equal(e.effect, effect)
  }
  await w.bell.nth("watchman-guard", 4)
  const calls = w.bell.of("watchman-guard")
  assert.equal(calls.length, 4)
  assert.equal(calls[1].input.event, "tool.execute.before")
  assert.deepEqual(calls[1].input.payload,
    { tool: "execute.fetch", sessionID: OWN, agent: "build", id: "call_x", input: { url: "https://example.com/a", method: "POST" } })
  assert.equal(w.bell.of("permission-evaluate").length, 1) // the ask, as before
  w.set("out", "watchman-guard", deny("Parked for the owner: unreadable"))
  for (const effect of ["allow", "ask", "deny"]) {
    await assert.rejects(w.hooks["evaluate"](fetchAsk({ effect })), { message: "Parked for the owner: unreadable" })
  }
  await assert.rejects(w.hooks["evaluate"](fetchAsk({ metadata: undefined })), /unreadable/) // no method: the guard decides
  assert.equal(w.bell.of("permission-evaluate").length, 1)
})

test("a fetch in an execute call of another session, or of a call this plugin did not see start, is checked", async () => {
  await w.start()
  await w.before("ses_other", "call_x", "execute")
  w.set("out", "watchman-guard", deny("no"))
  await assert.rejects(w.hooks["evaluate"](fetchAsk({ sessionID: "ses_other" })), { message: "no" })
  await assert.rejects(w.hooks["evaluate"](fetchAsk({ source: { type: "tool", id: "call_unseen" } })), { message: "no" })
})

test("other permission questions are not a fetch: the webfetch tool's, another action's", async () => {
  await w.start()
  await w.before(OWN, "call_x", "execute")
  await w.before(OWN, "call_w", "webfetch")
  w.set("out", "watchman-guard", deny("no"))
  const metadata = { url: "https://example.com/a", format: "text" }
  await w.hooks["evaluate"](fetchAsk({ source: { type: "tool", id: "call_w" }, metadata }))
  await w.hooks["evaluate"](fetchAsk({ source: { type: "tool", id: "call_unseen" }, metadata }))
  await w.hooks["evaluate"](fetchAsk({ action: "shell" }))
  await w.hooks["evaluate"]({ sessionID: OWN, action: "webfetch", effect: "allow" })
  await w.bell.nth("watchman-guard", 2)
  assert.equal(w.bell.of("watchman-guard").length, 2)
})

test("the guard on a fetch crashes or hangs: the request goes out", async () => {
  await w.start()
  await w.before(OWN, "call_x", "execute")
  w.set("code", "watchman-guard", "1")
  w.set("out", "watchman-guard", deny("a crashed hook decides nothing"))
  const e = fetchAsk()
  await w.hooks["evaluate"](e)
  assert.equal(e.effect, "allow")
  w.unset("code", "watchman-guard")
  w.hold("watchman-guard")
  await w.clock.settled()
  const run = w.hooks["evaluate"](e)
  await w.bell.nth("watchman-guard", 3)
  w.clock.advance(5_000)
  await run
  assert.equal(e.effect, "allow")
  assert.match(w.lines("plugin.log").join("\n"), /watchman-guard timed out/)
})

test("a prompt of the user is reported whole, our own re-prompt is not", async () => {
  await w.start()
  await w.bell.nth("session-state")
  await w.inbox(" Work on\n\ttarget 1. ")
  const { input } = await w.bell.nth("session-state", 2)
  assert.deepEqual(input, { event: "session.inbox.enqueued", session_id: OWN, cwd: "/work", tool_guard: true, prompt: " Work on\n\ttarget 1. ", payload: {} })
  await w.emit("session.inbox.enqueued", { sessionID: OWN, item: { type: "user", payload: { text: "" } } })
  await w.emit("session.inbox.enqueued", { sessionID: OWN, item: { type: "system", payload: { text: "not the user's" } } })
  await w.emit("session.inbox.enqueued", { sessionID: "ses_other", item: { type: "user", payload: { text: "another session" } } })
  w.set("out", "ask-guard-stop", block("ask with ask_owner"))
  const prompted = w.nextPrompt()
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 1)
  await prompted
  await w.inbox("ask  with ask_owner")
  await w.clock.drained()
  assert.equal(w.bell.of("session-state").length, 2)
})

test("a prompt behind a slow hook is not dropped for the states around it, nor by a lost stream", async () => {
  w.set("hold", "session-state")
  await w.start()
  await w.bell.nth("session-state") // hello hangs
  await w.inbox("Work.")
  await w.emit("session.execution.started", { sessionID: OWN }, 1)
  w.subscribeFails = true
  await w.endStream()
  for (let i = 0; i < 4; i++) {
    await w.clock.armed(1_000)
    w.clock.advance(1_000)
  }
  w.unset("hold", "session-state")
  w.clock.advance(1_000) // the hello's 5 s are over
  assert.equal((await w.bell.nth("session-state", 2)).input.prompt, "Work.")
  assert.equal((await w.bell.nth("session-state", 3)).input.state, "lost")
})

const guardLost = () => fs.existsSync(join(w.dir, "guard-lost"))

test("the guard fails three times in a row over 10 s: guard-lost, until it answers again", async () => {
  await w.start()
  await w.bell.nth("session-state")
  w.set("code", "watchman-guard", "1")
  const fail = async (ms: number) => {
    await w.clock.settled()
    w.clock.advance(ms)
    await w.before()
  }
  await fail(0)
  await fail(0)
  await fail(0)
  await fail(9_999)
  assert.equal(guardLost(), false, "four failures in less than 10 s: an app update")
  w.unset("code", "watchman-guard")
  await w.before()
  w.set("code", "watchman-guard", "1")
  await fail(1)
  await fail(10_000)
  assert.equal(guardLost(), false, "the good answer began the count again: two failures")
  await fail(0)
  assert.equal(guardLost(), true)
  await fail(0)
  assert.equal(guardLost(), true)
  w.unset("code", "watchman-guard")
  await w.before()
  assert.equal(guardLost(), false)
  assert.equal(w.lines("plugin.log").length, 1, "only the hook's own exit")
})

test("a guard-lost of before the plugin's setup goes with the first good answer", async () => {
  fs.writeFileSync(join(w.dir, "guard-lost"), "")
  await w.start()
  await w.before()
  assert.equal(guardLost(), false)
})

test("guard-lost cannot be written: the calls run, plugin.log says so once, and it is tried again", async () => {
  await w.start(join(w.root, "gone"))
  fs.mkdirSync(join(w.dir, "guard-lost"))
  await w.before()
  await w.before()
  w.clock.advance(10_000)
  await w.before()
  await w.before()
  const said = w.lines("plugin.log").filter((l) => l.includes("the guard's file could not be written"))
  assert.equal(said.length, 1)
  fs.rmdirSync(join(w.dir, "guard-lost"))
  await w.before()
  assert.equal(fs.statSync(join(w.dir, "guard-lost")).isFile(), true)
})

test("the guard stopped by dispose is no failure", async () => {
  await w.start()
  await w.bell.nth("session-state")
  w.set("code", "watchman-guard", "1")
  await w.before()
  await w.before()
  await w.clock.settled()
  w.clock.advance(10_000)
  w.hold("watchman-guard")
  const run = w.before()
  await w.bell.nth("watchman-guard", 3)
  w.dispose()
  await run
  assert.equal(guardLost(), false)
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
  assert.deepEqual((await w.bell.nth("permission-evaluate")).input.payload,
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
  await w.clock.drained()
  assert.deepEqual(w.states().filter((s) => s[1]), []) // a blocked turn is not idle
  w.unset("out", "ask-guard-stop")
  await w.emit("session.execution.started", { sessionID: OWN }, 2)
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 3)
  assert.equal((await w.bell.nth("ask-guard-stop", 2)).input.stop_hook_active, true)
  await w.clock.drained()
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 4)
  assert.equal((await w.bell.nth("ask-guard-stop", 3)).input.stop_hook_active, false)
})

test("stop_hook_active outlives a re-prompted turn that leaves a child running", async () => {
  await w.start()
  await w.bell.nth("session-state")
  w.set("out", "ask-guard-stop", block("File an ask"))
  const prompted = w.nextPrompt()
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 1)
  await prompted
  await w.inbox("File an ask") // ours
  await w.emit("session.execution.started", { sessionID: OWN }, 2)
  await w.child()
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 3) // no guard: the child runs
  await w.emit("session.execution.started", { sessionID: OWN }, 4) // the child's result
  await w.emit("session.execution.succeeded", { sessionID: CHILD }, 1)
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 5)
  assert.equal((await w.bell.nth("ask-guard-stop", 2)).input.stop_hook_active, true)
})

test("the owner's own message ends stop_hook_active", async () => {
  await w.start()
  w.set("out", "ask-guard-stop", block("File an ask"))
  const prompted = w.nextPrompt()
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 1)
  await prompted
  await w.inbox("File an ask")
  await w.emit("session.execution.started", { sessionID: OWN }, 2)
  await w.emit("session.execution.interrupted", { sessionID: OWN, reason: "user" }, 3)
  await w.inbox("do something else")
  await w.emit("session.execution.started", { sessionID: OWN }, 4)
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 5)
  assert.equal((await w.bell.nth("ask-guard-stop", 2)).input.stop_hook_active, false)
})

test("our re-prompt is known again when the host changed its whitespace", async () => {
  await w.start()
  w.set("out", "ask-guard-stop", block("File an ask.\n\nThen stop."))
  const prompted = w.nextPrompt()
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 1)
  await prompted
  await w.inbox("File an ask.\r\n\r\nThen  stop.\n")
  await w.emit("session.execution.started", { sessionID: OWN }, 2)
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 3)
  assert.equal((await w.bell.nth("ask-guard-stop", 2)).input.stop_hook_active, true)
})

test("a message that failed before its first text leaves no last_assistant_message", async () => {
  await w.start()
  await w.step("msg_1")
  await w.text("msg_1", 0, "Which one?")
  await w.step("msg_1")
  await w.text("msg_1", 1, "A or B")
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 1)
  assert.equal((await w.bell.nth("ask-guard-stop")).input.last_assistant_message, "Which one?\n\nA or B")
  await w.step("msg_2")
  await w.emit("session.execution.failed", { sessionID: OWN, error: { type: "x" } }, 2)
  assert.equal((await w.bell.nth("ask-guard-stop", 2)).input.last_assistant_message, "")
})

test("last_assistant_message is every text block of the last message", async () => {
  await w.start()
  await w.text("msg_1", 0, "an earlier step")
  await w.text("msg_2", 0, "Which one?")
  await w.text("msg_2", 1, "A or B")
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 1)
  assert.equal((await w.bell.nth("ask-guard-stop")).input.last_assistant_message, "Which one?\n\nA or B")
  await w.emit("session.execution.started", { sessionID: OWN }, 2)
  await w.text("msg_3", 0, "x".repeat(70_000))
  await w.text("msg_3", 1, "end")
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 3)
  const long = (await w.bell.nth("ask-guard-stop", 2)).input.last_assistant_message
  assert.equal(long.length, 64 * 1024)
  assert.ok(long.endsWith("x\n\nend"))
})

test("a stop guard that passes sends no idle; one that did not complete does", async () => {
  await w.start()
  await w.bell.nth("session-state")
  const end = async (n: number) => {
    await w.emit("session.execution.succeeded", { sessionID: OWN }, n)
    await w.bell.nth("ask-guard-stop", n)
  }
  await end(1)
  await w.clock.drained()
  w.set("out", "ask-guard-stop", "garbage")
  await end(2) // exit 0: the handler ran to its end
  await w.clock.drained()
  assert.equal(w.states().length, 1)

  w.set("code", "ask-guard-stop", "1")
  await end(3)
  await w.bell.nth("session-state", 2)
  await w.clock.drained()
  w.unset("code", "ask-guard-stop")
  w.set("hold", "ask-guard-stop")
  await end(4)
  w.clock.advance(30_000)
  await w.bell.nth("session-state", 3)
  assert.deepEqual(w.states().slice(1), Array(2).fill(["session.execution.succeeded", "idle"]))
})

test("the stop guard refuses by exit code 2: re-prompt, no idle", async () => {
  await w.start()
  w.set("code", "ask-guard-stop", "2")
  w.set("err", "ask-guard-stop", "Move the target")
  const prompted = w.nextPrompt()
  await w.emit("session.execution.failed", { sessionID: OWN, error: { type: "x" } }, 1)
  assert.equal((await prompted).text, "Move the target")
  await w.bell.nth("session-state")
  await w.clock.drained()
  assert.equal(w.states().length, 1) // hello
  assert.equal(w.clock.hooks, 2) // hello and the guard
})

test("a turn that fails again after the re-prompt ends: one re-prompt, never a loop", async () => {
  await w.start()
  await w.bell.nth("session-state")
  const error = { type: "provider.auth", message: "no key" }
  w.set("out", "ask-guard-stop", block("Move the target"))
  const prompted = w.nextPrompt()
  await w.emit("session.execution.failed", { sessionID: OWN, error }, 1)
  const first = await w.bell.nth("ask-guard-stop")
  assert.equal(first.input.stop_hook_active, false)
  assert.deepEqual(first.input.payload, { sessionID: OWN, error }) // the failure and its type
  assert.equal(first.input.state, undefined)
  await prompted
  w.unset("out", "ask-guard-stop") // stop_hook_active: the Go handler never blocks
  await w.inbox("Move the target")
  await w.emit("session.execution.started", { sessionID: OWN }, 2)
  await w.emit("session.execution.failed", { sessionID: OWN, error }, 3)
  assert.equal((await w.bell.nth("ask-guard-stop", 2)).input.stop_hook_active, true)
  await w.clock.drained()
  assert.equal(w.bell.of("ask-guard-stop").length, 2)
  assert.deepEqual(w.states().slice(1), [["session.execution.started", "working"]])
})

test("a failed turn whose stop guard or re-prompt fails still names the failure", async () => {
  await w.start()
  await w.bell.nth("session-state")
  const error = { type: "provider.auth" }
  w.set("code", "ask-guard-stop", "1")
  await w.emit("session.execution.failed", { sessionID: OWN, error }, 1)
  const idle = (await w.bell.nth("session-state", 2)).input
  assert.deepEqual([idle.event, idle.state, idle.payload], ["session.execution.failed", "idle", { sessionID: OWN, error }])
  await w.clock.drained()

  w.unset("code", "ask-guard-stop")
  w.set("out", "ask-guard-stop", block("Move the target"))
  w.promptFails = true
  await w.emit("session.execution.failed", { sessionID: OWN, error }, 2)
  const again = (await w.bell.nth("session-state", 3)).input
  assert.deepEqual([again.event, again.state, again.payload], ["session.execution.failed", "idle", { sessionID: OWN, error }])
})

test("a failed turn with a running child: working, and its own failure once the child ends", async () => {
  await w.start()
  await w.bell.nth("session-state")
  await w.child()
  const error = { type: "provider.auth" }
  await w.emit("session.execution.failed", { sessionID: OWN, error }, 5)
  await w.bell.nth("session-state", 2)
  assert.deepEqual(w.states()[1], ["session.execution.failed", "working"])
  await w.emit("session.execution.succeeded", { sessionID: CHILD }, 9)
  const end = (await w.bell.nth("ask-guard-stop")).input
  assert.deepEqual([end.event, end.payload], ["session.execution.failed", { sessionID: OWN, error }])
})

test("a failed child leaves the parent its own end", async () => {
  await w.start()
  await w.child()
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 5)
  await w.emit("session.execution.failed", { sessionID: CHILD, error: { type: "provider.auth" } }, 2)
  const end = (await w.bell.nth("ask-guard-stop")).input
  assert.deepEqual([end.event, end.payload], ["session.execution.succeeded", { sessionID: OWN }])
})

test("the stop guard cannot start: idle is still tried", async () => {
  const module = join(w.root, "spawn.mjs")
  fs.writeFileSync(module, `import { spawn as real } from "node:child_process"
export function spawn(bin, args, options) {
  if (args.at(-1) === "ask-guard-stop") throw new Error("no more processes")
  return real(bin, args, options)
}
`)
  await w.start(undefined, undefined, module)
  await w.bell.nth("session-state")
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 1)
  await w.bell.nth("session-state", 2)
  assert.deepEqual(w.states()[1], ["session.execution.succeeded", "idle"])
})

test("ask guard re-prompt fails: the turn ends unguarded, says idle, and the decision is logged", async () => {
  await w.start()
  await w.bell.nth("session-state")
  w.set("out", "ask-guard-stop", block("File an ask"))
  w.promptFails = true
  const prompted = w.nextPrompt()
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 1)
  await prompted
  await w.bell.nth("session-state", 2) // nobody else ends the turn on the row
  assert.deepEqual(w.states()[1], ["session.execution.succeeded", "idle"])
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 2)
  const next = await w.bell.nth("ask-guard-stop", 2)
  assert.equal(next.input.stop_hook_active, false)
  assert.match(w.lines("plugin.log")[0], /ses_own.*unguarded.*server gone.*File an ask/)
})

test("ask guard re-prompt fails late: no idle over a new turn or a child's permission wait", async () => {
  await w.start()
  await w.bell.nth("session-state")
  await w.child()
  await w.emit("session.execution.succeeded", { sessionID: CHILD }, 1)
  await w.clock.drained()
  w.set("out", "ask-guard-stop", block("File an ask"))
  w.promptFails = true
  const failsAfter = async (seq: number, meanwhile: () => Promise<void>) => {
    let fail = () => {}
    w.promptAnswer = new Promise((r) => (fail = r))
    const prompted = w.nextPrompt()
    await w.emit("session.execution.succeeded", { sessionID: OWN }, seq)
    await prompted
    const sent = w.states().length
    await meanwhile()
    await w.bell.nth("session-state", sent + 1)
    fail()
    await new Promise((r) => setImmediate(r))
    await w.clock.drained()
    return w.states().slice(sent).map((s) => s[1])
  }
  assert.deepEqual(await failsAfter(5, () => w.emit("session.execution.started", { sessionID: OWN }, 6)), ["working"])
  assert.match(w.lines("plugin.log")[0], /re-prompt failed/)
  assert.deepEqual(await failsAfter(7, () => w.emit("permission.asked", { id: "per_1", sessionID: CHILD })), ["approval"])
})

test("ask guard re-prompt fails after the next one went out: stop_hook_active stays", async () => {
  await w.start()
  w.set("out", "ask-guard-stop", block("File an ask")) // the same text both times
  w.promptFails = true
  let fail = () => {}
  w.promptAnswer = new Promise((r) => (fail = r))
  let prompted = w.nextPrompt()
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 1)
  await prompted
  w.promptAnswer = new Promise(() => {})
  prompted = w.nextPrompt()
  await w.emit("session.execution.started", { sessionID: OWN }, 2)
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 3)
  await prompted
  fail()
  await new Promise((r) => setImmediate(r))
  assert.match(w.lines("plugin.log")[0], /re-prompt failed/)
  await w.emit("session.execution.started", { sessionID: OWN }, 4)
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 5)
  assert.equal((await w.bell.nth("ask-guard-stop", 3)).input.stop_hook_active, true)
})

test("a permission request stops the running stop guard: no re-prompt, the guard runs again after the reply", async () => {
  await w.start()
  await w.bell.nth("session-state")
  await w.child()
  await w.emit("session.execution.succeeded", { sessionID: CHILD }, 1)
  await w.clock.drained()
  w.hold("ask-guard-stop")
  w.set("out", "ask-guard-stop", block("late"))
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 5)
  await w.bell.nth("ask-guard-stop")
  const gone = w.gone()
  await w.emit("permission.asked", { id: "per_1", sessionID: CHILD })
  assert.equal((await w.bell.nth("session-state", 2)).input.state, "approval")
  await gone
  await w.clock.drained()
  assert.deepEqual(w.prompts, [])
  for (const kind of ["hold", "alive", "out"] as const) w.unset(kind, "ask-guard-stop")
  await w.emit("permission.replied", { sessionID: CHILD, requestID: "per_1" })
  await w.bell.nth("ask-guard-stop", 2)
})

test("a permission request drops a stop guard that has not started", async () => {
  w.set("hold", "session-state")
  await w.start()
  await w.bell.nth("session-state") // hello hangs
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 1)
  await w.emit("permission.asked", { id: "per_1", sessionID: OWN })
  w.unset("hold", "session-state")
  w.clock.advance(5_000)
  assert.equal((await w.bell.nth("session-state", 2)).input.state, "approval")
  await w.clock.drained()
  assert.equal(w.bell.of("ask-guard-stop").length, 0)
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
  await w.bell.nth("session-state", 2)
  await w.clock.drained()
  assert.deepEqual(w.states().map((s) => s[1]), [undefined, "working"]) // and no idle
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
  await w.bell.nth("ask-guard-stop")
  assert.deepEqual(w.bell.calls.map((c) => c.hook), ["session-state", "session-state", "ask-guard-stop"])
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
  await w.bell.nth("ask-guard-stop")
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
  assert.equal(w.clock.hooks, before)
  w.clock.advance(MINUTE)
  await w.bell.nth("ask-guard-stop")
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
  await w.bell.nth("ask-guard-stop")
})

test("child asks permission -> parent row shows the wait, reply -> working", async () => {
  await w.start()
  await w.bell.nth("session-state")
  await w.child()
  await w.emit("permission.asked", { id: "per_1", sessionID: CHILD, action: "shell", resources: ["ls"] })
  const wait = await w.bell.nth("session-state", 2)
  assert.deepEqual(wait.input, { event: "permission.asked", session_id: OWN, cwd: "/work", tool_guard: true, state: "approval",
    payload: { id: "per_1", sessionID: CHILD, action: "shell", resources: ["ls"] } })
  // The parent's end must not paint over the wait, and the wait has no limit.
  await w.clock.drained()
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 5)
  w.clock.advance(24 * 60 * MINUTE)
  await w.clock.drained()
  assert.equal(w.clock.hooks, 2)
  await w.emit("permission.replied", { sessionID: CHILD, requestID: "per_1", reply: "once" })
  await w.bell.nth("session-state", 3)
  assert.deepEqual(w.states()[2], ["permission.replied", "working"])
  assert.equal(w.bell.of("ask-guard-stop").length, 0)
})

test("the asking child ends without a reply: working, or the parent's stop guard", async () => {
  await w.start()
  await w.bell.nth("session-state")
  await w.child()
  await w.emit("permission.asked", { id: "per_1", sessionID: CHILD })
  await w.bell.nth("session-state", 2)
  await w.emit("session.execution.failed", { sessionID: CHILD, error: {} }, 1)
  await w.bell.nth("session-state", 3)
  assert.deepEqual(w.states()[2], ["session.execution.failed", "working"]) // the parent still runs

  await w.emit("session.execution.started", { sessionID: CHILD }, 2)
  await w.emit("permission.asked", { id: "per_2", sessionID: CHILD })
  await w.bell.nth("session-state", 4)
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 5)
  await w.emit("session.execution.failed", { sessionID: CHILD, error: {} }, 3)
  await w.bell.nth("ask-guard-stop")
  assert.equal(w.states().length, 4)
})

test("a child that asks after the parent's guard passed: the guard runs again when it ends", async () => {
  await w.start()
  await w.child()
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 5)
  await w.bell.nth("session-state", 2)
  await w.clock.drained()
  w.clock.advance(10 * MINUTE) // the silent child is given up
  await w.bell.nth("ask-guard-stop")
  await w.clock.drained()
  await w.emit("permission.asked", { id: "per_1", sessionID: CHILD })
  await w.bell.nth("session-state", 3)
  await w.emit("session.execution.failed", { sessionID: CHILD, error: {} }, 3)
  await w.bell.nth("ask-guard-stop", 2)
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

test("an approval not sent yet gives way to the reply, and replaces a working", async () => {
  w.set("hold", "session-state")
  await w.start()
  await w.bell.nth("session-state") // hello hangs
  await w.emit("permission.asked", { id: "per_1", sessionID: OWN })
  await w.emit("permission.replied", { sessionID: OWN, requestID: "per_1" })
  w.clock.advance(5_000)
  assert.equal((await w.bell.nth("session-state", 2)).input.state, "working")
  await w.emit("session.execution.started", { sessionID: OWN }, 1)
  await w.emit("permission.asked", { id: "per_2", sessionID: OWN })
  w.clock.advance(5_000)
  assert.equal((await w.bell.nth("session-state", 3)).input.state, "approval")
  assert.equal(w.clock.hooks, 3)
})

test("two permission waits: working only after the last reply", async () => {
  await w.start()
  await w.bell.nth("session-state")
  await w.emit("permission.asked", { id: "per_1", sessionID: OWN })
  await w.bell.nth("session-state", 2)
  await w.emit("permission.asked", { id: "per_2", sessionID: OWN })
  await w.bell.nth("session-state", 3)
  await w.emit("permission.replied", { sessionID: OWN, requestID: "per_1" })
  await w.clock.drained()
  assert.equal(w.clock.hooks, 3)
  await w.emit("permission.replied", { sessionID: OWN, requestID: "per_2" })
  await w.bell.nth("session-state", 4)
  assert.deepEqual(w.states().map((s) => s[1]), [undefined, "approval", "approval", "working"])
})

test("a permission wait ends with its session's turn when no reply comes", async () => {
  await w.start()
  await w.bell.nth("session-state")
  await w.emit("permission.asked", { id: "per_1", sessionID: OWN })
  await w.bell.nth("session-state", 2)
  await w.emit("session.execution.interrupted", { sessionID: OWN, reason: "user" }, 5)
  await w.bell.nth("session-state", 3)
  assert.deepEqual(w.states()[2], ["session.execution.interrupted", "idle"])
})

test("dispose stops a running hook", async () => {
  await w.start()
  w.hold("ask-guard-stop")
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 1)
  await w.bell.nth("ask-guard-stop")
  const gone = w.gone()
  w.dispose()
  await gone
})

// form is the question tool's form, as l1live C has it; none of its text may
// reach a hook.
const form = (id: string, sessionID = OWN, kind: string | undefined = "question") => ({
  form: {
    id, sessionID, title: "secret title",
    ...(kind === undefined ? {} : { metadata: { kind, tool: { messageID: "msg_1", id: "call_1" }, message: "secret message" } }),
    fields: [{ key: "q0", title: "secret field", description: "secret question", type: "string", options: [{ value: "secret option", label: "secret option" }] }],
  },
})

test("an open form shows the wait and its reply ends it; no hook gets its text", async () => {
  await w.start()
  await w.bell.nth("session-state")
  await w.emit("session.execution.started", { sessionID: OWN }, 1)
  await w.bell.nth("session-state", 2)
  await w.emit("form.created", form("frm_1"))
  const wait = await w.bell.nth("session-state", 3)
  assert.deepEqual(wait.input, { event: "form.created", session_id: OWN, cwd: "/work", tool_guard: true, state: "approval", payload: { id: "frm_1", sessionID: OWN } })
  await w.emit("form.replied", { id: "frm_1", sessionID: OWN, answer: { q0: "secret answer" } })
  const back = await w.bell.nth("session-state", 4)
  assert.deepEqual([back.input.event, back.input.state, back.input.payload], ["form.replied", "working", { id: "frm_1", sessionID: OWN }])
  await w.clock.drained()
  assert.doesNotMatch(JSON.stringify(w.bell.calls), /secret/)
  assert.doesNotMatch([...w.lines("events.jsonl"), ...w.lines("plugin.log")].join(), /secret/)
})

test("a cancelled form: working while the turn runs, idle once it is interrupted, in either order", async () => {
  await w.start()
  await w.bell.nth("session-state")
  await w.emit("session.execution.started", { sessionID: OWN }, 1)
  await w.bell.nth("session-state", 2)
  await w.emit("form.created", form("frm_1"))
  await w.bell.nth("session-state", 3)
  await w.emit("form.cancelled", { id: "frm_1", sessionID: OWN })
  await w.bell.nth("session-state", 4)
  assert.deepEqual(w.states()[3], ["form.cancelled", "working"])
  await w.emit("form.created", form("frm_2"))
  await w.bell.nth("session-state", 5)
  await w.emit("session.execution.interrupted", { sessionID: OWN, reason: "user" }, 2)
  await w.bell.nth("session-state", 6)
  assert.deepEqual(w.states()[5], ["session.execution.interrupted", "idle"])
  await w.emit("form.cancelled", { id: "frm_2", sessionID: OWN })
  await w.clock.drained()
  assert.equal(w.clock.hooks, 6) // the late cancel says nothing
})

test("the turn fails with a form open: the stop guard", async () => {
  await w.start()
  await w.bell.nth("session-state")
  await w.emit("session.execution.started", { sessionID: OWN }, 1)
  await w.bell.nth("session-state", 2)
  await w.emit("form.created", form("frm_1"))
  await w.bell.nth("session-state", 3)
  await w.emit("session.execution.failed", { sessionID: OWN, error: {} }, 2)
  await w.bell.nth("ask-guard-stop")
})

test("the session is deleted with a form open: idle", async () => {
  await w.start()
  await w.bell.nth("session-state")
  await w.emit("session.execution.started", { sessionID: OWN }, 1)
  await w.bell.nth("session-state", 2)
  await w.emit("form.created", form("frm_1"))
  await w.bell.nth("session-state", 3)
  await w.emit("session.deleted", { sessionID: OWN }, 2)
  await w.bell.nth("session-state", 4)
  assert.deepEqual(w.states()[3], ["session.deleted", "idle"])
})

test("a child's form holds the parent's row without a limit; the child's end closes it", async () => {
  await w.start()
  await w.bell.nth("session-state")
  await w.child()
  await w.emit("form.created", form("frm_1", CHILD))
  assert.deepEqual((await w.bell.nth("session-state", 2)).input.payload, { id: "frm_1", sessionID: CHILD })
  await w.clock.drained()
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 5)
  w.clock.advance(24 * 60 * MINUTE)
  await w.clock.drained()
  assert.equal(w.clock.hooks, 2)
  await w.emit("form.replied", { id: "frm_1", sessionID: CHILD, answer: {} })
  await w.bell.nth("session-state", 3)
  assert.deepEqual(w.states()[2], ["form.replied", "working"])
  await w.emit("form.created", form("frm_2", CHILD))
  await w.bell.nth("session-state", 4)
  await w.emit("session.execution.failed", { sessionID: CHILD, error: {} }, 1)
  await w.bell.nth("ask-guard-stop")
  assert.equal(w.states().length, 4)
})

test("two forms and a permission: working only after the last one is closed", async () => {
  await w.start()
  await w.bell.nth("session-state")
  await w.emit("session.execution.started", { sessionID: OWN }, 1)
  await w.bell.nth("session-state", 2)
  await w.emit("form.created", form("frm_1"))
  await w.bell.nth("session-state", 3)
  await w.emit("permission.asked", { id: "per_1", sessionID: OWN })
  await w.bell.nth("session-state", 4)
  await w.emit("form.created", form("frm_2"))
  await w.bell.nth("session-state", 5)
  await w.emit("form.replied", { id: "frm_1", sessionID: OWN, answer: {} })
  await w.emit("permission.replied", { sessionID: OWN, requestID: "per_1" })
  await w.clock.drained()
  assert.equal(w.clock.hooks, 5)
  await w.emit("form.cancelled", { id: "frm_2", sessionID: OWN })
  await w.bell.nth("session-state", 6)
  assert.deepEqual(w.states().map((s) => s[1]), [undefined, "working", "approval", "approval", "approval", "working"])
})

test("every kind of form waits for the owner, an MCP server's too, which names no session", async () => {
  await w.start()
  await w.bell.nth("session-state")
  await w.emit("session.execution.started", { sessionID: OWN }, 1)
  let n = (await w.bell.nth("session-state", 2), 2)
  for (const [session, kind] of [[OWN, "env-secret"], [OWN, "websearch.provider"], [OWN, undefined], ["global", "mcp-elicitation"]] as const) {
    await w.emit("form.created", form(`frm_${n}`, session, kind))
    assert.equal((await w.bell.nth("session-state", ++n)).input.state, "approval", kind)
    await w.emit("form.replied", { id: `frm_${n - 1}`, sessionID: session, answer: {} })
    assert.equal((await w.bell.nth("session-state", ++n)).input.state, "working", kind)
  }
  await w.clock.drained()
  assert.doesNotMatch(JSON.stringify(w.bell.calls), /secret/)
})

test("a form before the first turn goes back to idle, not to a working that never ends", async () => {
  await w.start()
  await w.bell.nth("session-state")
  await w.emit("form.created", form("frm_1", "global", "mcp-elicitation"))
  await w.bell.nth("session-state", 2)
  await w.emit("form.cancelled", { id: "frm_1", sessionID: "global" })
  await w.bell.nth("session-state", 3)
  assert.deepEqual(w.states()[2], ["form.created", "idle"])
})

test("the plugin set up again in a tool call: the form's reply is working", async () => {
  await w.start()
  await w.bell.nth("session-state")
  await w.before(OWN, "call_1", "question") // no start of the turn was seen
  await w.emit("form.created", form("frm_1"))
  await w.bell.nth("session-state", 2)
  await w.emit("form.replied", { id: "frm_1", sessionID: OWN, answer: {} })
  await w.bell.nth("session-state", 3)
  assert.deepEqual(w.states()[2], ["form.replied", "working"])
})

test("a form's reply lost with the stream: the next turn ends the wait", async () => {
  await w.start()
  await w.bell.nth("session-state")
  await w.emit("session.execution.started", { sessionID: OWN }, 1)
  await w.bell.nth("session-state", 2)
  await w.emit("form.created", form("frm_1"))
  await w.bell.nth("session-state", 3)
  await w.endStream()
  await w.clock.armed(1_000)
  await w.clock.drained()
  w.clock.advance(1_000)
  await w.emit("session.execution.started", { sessionID: OWN }, 4)
  await w.bell.nth("session-state", 4)
  assert.deepEqual(w.states()[3], ["session.execution.started", "working"])
})

test("a form open when the plugin is disposed: no hook after it", async () => {
  await w.start()
  await w.bell.nth("session-state")
  await w.emit("form.created", form("frm_1"))
  await w.bell.nth("session-state", 2)
  await w.clock.drained()
  w.dispose()
  w.clock.advance(24 * 60 * MINUTE)
  await w.clock.drained()
  assert.equal(w.clock.hooks, 2)
})

test("a form is counted once; unknown, foreign and garbage form events change nothing", async () => {
  await w.start()
  await w.bell.nth("session-state")
  await w.emit("session.execution.started", { sessionID: OWN }, 1)
  await w.bell.nth("session-state", 2)
  await w.emit("form.replied", { id: "frm_0", sessionID: OWN, answer: {} })
  await w.emit("form.cancelled", { id: "frm_0", sessionID: OWN })
  await w.emit("form.created", form("frm_9", "ses_other"))
  for (const data of [undefined, null, {}, { form: null }, { form: 1 }, { form: { id: "frm_1" } }, { form: { id: 5, sessionID: OWN } }, { sessionID: OWN }]) await w.push({ type: "form.created", data })
  for (const data of [{ sessionID: OWN }, { id: 5, sessionID: OWN }]) await w.push({ type: "form.replied", data })
  await w.clock.drained()
  assert.equal(w.clock.hooks, 2)
  await w.emit("form.created", form("frm_1"))
  await w.bell.nth("session-state", 3)
  await w.emit("form.created", form("frm_1"))
  await w.clock.drained()
  assert.equal(w.clock.hooks, 3)
  await w.emit("form.replied", { id: "frm_1", sessionID: OWN, answer: {} })
  await w.bell.nth("session-state", 4)
  await w.emit("form.replied", { id: "frm_1", sessionID: OWN, answer: {} })
  await w.clock.drained()
  assert.deepEqual(w.states().map((s) => s[1]), [undefined, "working", "approval", "working"])
  assert.deepEqual(w.lines("plugin.log"), [])
})

// lastState is the row's state once every hook has run.
const lastState = async () => (await w.clock.drained(), w.states().at(-1))
const mcpForm = (id: string) => form(id, "global", "mcp-elicitation")
const reconnect = async () => {
  await w.endStream()
  await w.clock.armed(1_000)
  await w.clock.drained()
  w.clock.advance(1_000)
}

test("a subagent's MCP form outlives the end of the parent's turn", async () => {
  await w.start()
  await w.emit("session.execution.started", { sessionID: OWN }, 1)
  await w.child()
  await w.before(CHILD, "call_9", "srv_tool")
  await w.emit("form.created", mcpForm("frm_1"))
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 2)
  await w.clock.drained() // before the clock moves: the jump would time out the approval still being sent
  w.clock.advance(24 * 60 * MINUTE)
  assert.deepEqual(await lastState(), ["form.created", "approval"])
  await w.emit("form.replied", { id: "frm_1", sessionID: "global", answer: {} })
  assert.deepEqual(await lastState(), ["form.replied", "working"]) // the child goes on
  assert.equal(w.bell.of("ask-guard-stop").length, 0)
  await w.emit("session.execution.succeeded", { sessionID: CHILD }, 1)
  await w.bell.nth("ask-guard-stop")
})

test("a subagent's MCP form outlives the turn another child's result starts", async () => {
  await w.start()
  await w.child()
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 1)
  await w.before(CHILD, "call_9", "srv_tool")
  await w.emit("form.created", mcpForm("frm_1"))
  await w.emit("session.execution.started", { sessionID: OWN }, 2)
  assert.deepEqual(await lastState(), ["form.created", "approval"])
  await w.emit("form.cancelled", { id: "frm_1", sessionID: "global" })
  assert.deepEqual(await lastState(), ["form.cancelled", "working"])
})

test("an MCP form and no known child: the turn's end waits for the form, then the stop guard", async () => {
  await w.start()
  await w.emit("session.execution.started", { sessionID: OWN }, 1)
  await w.emit("form.created", mcpForm("frm_1"))
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 2)
  assert.deepEqual(await lastState(), ["form.created", "approval"])
  assert.equal(w.bell.of("ask-guard-stop").length, 0)
  await w.emit("form.replied", { id: "frm_1", sessionID: "global", answer: {} })
  await w.bell.nth("ask-guard-stop")
})

test("an MCP form's reply lost with the stream: the own turn's next end or start closes it, a later form it does not", async () => {
  await w.start()
  await w.emit("session.execution.started", { sessionID: OWN }, 1)
  await w.emit("form.created", mcpForm("frm_1"))
  await reconnect()
  assert.deepEqual(await lastState(), ["form.created", "approval"])
  await w.emit("session.execution.interrupted", { sessionID: OWN, reason: "user" }, 2)
  assert.deepEqual(await lastState(), ["session.execution.interrupted", "idle"])

  await w.emit("form.created", mcpForm("frm_2"))
  await reconnect()
  await w.emit("session.execution.started", { sessionID: OWN }, 3)
  assert.deepEqual(await lastState(), ["session.execution.started", "working"])
  await w.emit("form.created", mcpForm("frm_3"))
  await w.emit("session.execution.started", { sessionID: OWN }, 4)
  assert.deepEqual(await lastState(), ["form.created", "approval"])
})

test("the session is deleted with an MCP form open: idle", async () => {
  await w.start()
  await w.emit("session.execution.started", { sessionID: OWN }, 1)
  await w.emit("form.created", mcpForm("frm_1"))
  await w.emit("session.deleted", { sessionID: OWN }, 2)
  assert.deepEqual(await lastState(), ["session.deleted", "idle"])
})

test("a form after a passed stop guard: idle again, the old turn is not judged twice", async () => {
  await w.start()
  await w.emit("session.execution.started", { sessionID: OWN }, 1)
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 2)
  await w.bell.nth("ask-guard-stop")
  await w.clock.drained()
  w.set("out", "ask-guard-stop", block("file the ask"))
  await w.emit("form.created", mcpForm("frm_1"))
  assert.deepEqual(await lastState(), ["form.created", "approval"])
  await w.emit("form.cancelled", { id: "frm_1", sessionID: "global" })
  assert.deepEqual(await lastState(), ["session.execution.succeeded", "idle"])
  assert.equal(w.bell.of("ask-guard-stop").length, 1)
  assert.deepEqual(w.prompts, [])
})

test("a form that stops the running stop guard: the guard runs again after it", async () => {
  await w.start()
  await w.bell.nth("session-state")
  w.hold("ask-guard-stop")
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 1)
  await w.bell.nth("ask-guard-stop")
  const gone = w.gone()
  await w.emit("form.created", mcpForm("frm_1"))
  await gone
  for (const kind of ["hold", "alive"] as const) w.unset(kind, "ask-guard-stop")
  assert.deepEqual(await lastState(), ["form.created", "approval"])
  await w.emit("form.cancelled", { id: "frm_1", sessionID: "global" })
  await w.bell.nth("ask-guard-stop", 2)
})

test("the turn's start was missed: any sign of the turn makes a form's end working", async () => {
  const signs = [() => w.step("msg_1"), () => w.text("msg_1", 0, "hi"), () => w.before()]
  for (const [i, sign] of signs.entries()) {
    if (i > 0) {
      w.close()
      w = new World()
    }
    await w.start()
    await w.emit("form.created", mcpForm("frm_1"))
    await sign()
    await w.emit("form.replied", { id: "frm_1", sessionID: "global", answer: {} })
    assert.deepEqual(await lastState(), ["form.replied", "working"], String(i))
  }
  // The sign comes after the form is closed.
  w.close()
  w = new World()
  await w.start()
  await w.emit("form.created", mcpForm("frm_1"))
  await w.emit("form.replied", { id: "frm_1", sessionID: "global", answer: {} })
  assert.equal((await lastState())![1], "idle")
  await w.step("msg_1")
  assert.equal((await lastState())![1], "working")
})

test("the turn's start was lost with the stream: its first step is the new turn, not the old turn's end", async () => {
  await w.start()
  await w.emit("session.execution.started", { sessionID: OWN }, 1)
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 2)
  await w.bell.nth("ask-guard-stop")
  await w.clock.drained()
  await reconnect() // started, seq 3, goes by
  await w.emit("session.step.started", { sessionID: OWN, assistantMessageID: "msg_2" }, 4)
  assert.deepEqual(await lastState(), ["session.step.started", "working"])
  await w.before()
  await w.emit("form.created", form("frm_1"))
  await w.emit("form.replied", { id: "frm_1", sessionID: OWN, answer: {} })
  assert.deepEqual(await lastState(), ["form.replied", "working"])
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 5)
  await w.bell.nth("ask-guard-stop", 2) // the new turn is judged
})

// A script of an execute call may outlive the turn, and its tools fire the hook.
test("a tool or a text after a real turn end: the row stays, the stop guard and its re-prompt too", async () => {
  await w.start()
  await w.emit("session.execution.started", { sessionID: OWN }, 1)
  w.set("hold", "ask-guard-stop")
  w.set("out", "ask-guard-stop", block("file the ask"))
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 2)
  await w.bell.nth("ask-guard-stop")
  await w.before()
  await w.text("msg_1", 0, "late")
  w.release("ask-guard-stop")
  await w.clock.drained()
  assert.deepEqual(w.prompts.map((p: any) => p.text), ["file the ask"])
  await w.before()
  await w.text("msg_1", 1, "later")
  await w.clock.drained()
  assert.equal(w.states().at(-1)![1], "working")
  assert.equal(w.states().filter((s) => s[1] === "working").length, 1) // the turn's own
})

test("the session is deleted before its stop guard is through: idle, no re-prompt", async () => {
  // Deferred by a form.
  w.set("out", "ask-guard-stop", block("file the ask"))
  await w.start()
  await w.emit("session.execution.started", { sessionID: OWN }, 1)
  await w.emit("form.created", mcpForm("frm_1"))
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 2)
  await w.emit("session.deleted", { sessionID: OWN }, 3)
  assert.deepEqual(await lastState(), ["session.deleted", "idle"])
  assert.equal(w.bell.of("ask-guard-stop").length, 0)
  assert.deepEqual(w.prompts, [])

  // Running.
  w.close()
  w = new World()
  await w.start()
  w.hold("ask-guard-stop")
  w.set("out", "ask-guard-stop", block("file the ask"))
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 1)
  await w.bell.nth("ask-guard-stop")
  const gone = w.gone()
  await w.emit("session.deleted", { sessionID: OWN }, 2)
  await gone
  assert.deepEqual(await lastState(), ["session.deleted", "idle"])
  assert.deepEqual(w.prompts, [])
})

test("a form after a stop guard that crashed: idle, the old turn is not judged again", async () => {
  w.set("code", "ask-guard-stop", "1")
  await w.start()
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 1)
  assert.deepEqual(await lastState(), ["session.execution.succeeded", "idle"])
  w.unset("code", "ask-guard-stop")
  w.set("out", "ask-guard-stop", block("file the ask"))
  await w.emit("form.created", mcpForm("frm_1"))
  await w.emit("form.cancelled", { id: "frm_1", sessionID: "global" })
  assert.deepEqual(await lastState(), ["session.execution.succeeded", "idle"])
  assert.equal(w.bell.of("ask-guard-stop").length, 1)
  assert.deepEqual(w.prompts, [])
})

test("a permission asked twice counts once", async () => {
  await w.start()
  await w.emit("session.execution.started", { sessionID: OWN }, 1)
  for (let i = 0; i < 2; i++) {
    await w.emit("permission.asked", { id: "per_1", sessionID: OWN })
    assert.deepEqual(await lastState(), ["permission.asked", "approval"])
  }
  assert.equal(w.states().filter((s) => s[1] === "approval").length, 1)
})

test("a subagent's form is the first event seen: its end is not the end of the parent's turn", async () => {
  await w.start()
  await w.child()
  await w.emit("form.created", form("frm_1", CHILD))
  await w.emit("form.replied", { id: "frm_1", sessionID: CHILD, answer: {} })
  await w.emit("session.execution.succeeded", { sessionID: CHILD }, 1)
  assert.deepEqual(await lastState(), ["form.replied", "working"])
})

test("the event stream ends or fails once: the plugin subscribes again", async () => {
  await w.start()
  await w.bell.nth("session-state")
  for (const [n, over] of ["", "connection reset", "", "", "", "", ""].entries()) { // more than it tries in a row
    await w.endStream(over)
    await w.clock.armed(1_000)
    assert.equal(w.subscriptions, n + 1)
    await w.clock.drained() // the advance is for the retry alone
    w.clock.advance(1_000)
    await w.emit("session.execution.started", { sessionID: OWN }, n)
    assert.equal(w.subscriptions, n + 2)
    assert.equal(w.open, 1)
  }
  assert.equal(w.lines("events.jsonl").length, 7) // each event once
  assert.deepEqual(w.lines("plugin.log"), [])
})

test("a new subscription that replays events: each is logged once, a gap stays a gap", async () => {
  await w.start()
  const emit = (...seqs: number[]) => Promise.all(seqs.map((n) => w.emit("session.execution.started", { sessionID: OWN }, n)))
  const logged = () => w.lines("events.jsonl").map((l) => JSON.parse(l).durable.seq)
  await emit(16, 17, 18)
  await w.endStream()
  await w.clock.armed(1_000)
  await w.clock.drained()
  w.clock.advance(1_000)
  await emit(17, 18, 21, 22)
  assert.deepEqual(logged(), [16, 17, 18, 21, 22])

  // An event whose write failed is not logged yet: its replay is.
  fs.renameSync(w.eventLog, `${w.eventLog}.old`)
  fs.mkdirSync(w.eventLog)
  await emit(23)
  fs.rmdirSync(w.eventLog)
  await emit(22, 23)
  assert.deepEqual(logged(), [23])
})

test("replayed events change no state: the old turn's end and the child's old start", async () => {
  await w.start()
  await w.bell.nth("session-state")
  await w.child()
  await w.emit("session.execution.started", { sessionID: OWN }, 10)
  await w.emit("session.execution.started", { sessionID: CHILD }, 1)
  await w.emit("session.execution.succeeded", { sessionID: CHILD }, 2) // below the parent's: each session counts for itself
  await w.endStream()
  await w.clock.armed(1_000)
  await w.clock.drained()
  w.clock.advance(1_000)
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 9)
  await w.emit("session.execution.started", { sessionID: CHILD }, 1)
  await w.clock.drained()
  assert.equal(w.bell.of("ask-guard-stop").length, 0)
  await w.emit("session.execution.succeeded", { sessionID: OWN }, 11)
  await w.bell.nth("ask-guard-stop")
})

test("the event stream keeps failing: five tries, one log line, no more", async () => {
  w.subscribeFails = true
  await w.start()
  for (let tries = 1; tries < 5; tries++) {
    await w.clock.armed(1_000)
    assert.equal(w.subscriptions, tries)
    assert.deepEqual(w.lines("plugin.log"), [])
    w.clock.advance(1_000)
  }
  await w.clock.drained()
  assert.equal(w.subscriptions, 5)
  assert.equal(w.lines("plugin.log").length, 1)
  assert.match(w.lines("plugin.log")[0], /event stream.*no stream/)
  w.clock.advance(60 * MINUTE)
  await w.clock.drained()
  assert.equal(w.subscriptions, 5)
  await w.before() // the guards still work
  await w.bell.nth("watchman-guard")
})

// loseStream makes every subscription fail until the plugin gives up.
async function loseStream() {
  w.subscribeFails = true
  await w.endStream()
  for (let i = w.subscriptions; i < 5; i++) {
    await w.clock.armed(1_000)
    w.clock.advance(1_000)
    while (w.subscriptions === i) await new Promise((r) => setImmediate(r))
  }
}
const LOST = ["event.stream.lost", "lost"]

test("stream lost while idle: the row is told once, after the stop guard", async () => {
  await w.start()
  await w.emit("session.execution.started", { sessionID: OWN })
  await w.emit("session.execution.succeeded", { sessionID: OWN })
  await w.bell.nth("ask-guard-stop")
  await loseStream()
  await w.bell.nth("session-state", 3)
  await w.clock.drained()
  w.clock.advance(60 * MINUTE)
  await w.clock.drained()
  assert.deepEqual(w.states(), [["hello", undefined], ["session.execution.started", "working"], LOST])
})

test("stream lost while working: neither a silent child nor a stopped guard says idle later", async () => {
  await w.start()
  await w.child()
  await w.emit("session.execution.started", { sessionID: OWN })
  await w.bell.nth("session-state", 2)
  await w.emit("session.execution.succeeded", { sessionID: OWN }) // the child still runs
  await w.bell.nth("session-state", 3)
  await loseStream()
  await w.bell.nth("session-state", 4) // before the clock moves: the jump would time out a hook still running
  await w.clock.drained()
  w.clock.advance(11 * MINUTE)
  await w.clock.drained()
  assert.deepEqual(w.states().at(-1), LOST)
  assert.equal(w.states().filter(([, s]) => s === "idle").length, 0)
  assert.equal(w.bell.of("ask-guard-stop").length, 0)
  assert.equal(w.clock.hooks, 4) // hello, working twice, the loss
})

test("stream lost while the stop guard runs: the guard is stopped, no re-prompt, the loss comes last", async () => {
  w.hold("ask-guard-stop")
  await w.start()
  await w.emit("session.execution.succeeded", { sessionID: OWN })
  await w.bell.nth("ask-guard-stop")
  await loseStream()
  await w.gone()
  await w.bell.nth("session-state", 2)
  await w.clock.drained()
  assert.deepEqual(w.states(), [["hello", undefined], LOST])
  assert.deepEqual(w.prompts, [])
})

test("stream lost with states not sent yet: only the one being sent goes out before the loss", async () => {
  await w.start()
  await w.bell.nth("session-state")
  await w.clock.drained()
  w.set("hold", "session-state")
  await w.emit("session.execution.started", { sessionID: OWN })
  await w.bell.nth("session-state", 2)
  await w.emit("session.execution.interrupted", { sessionID: OWN, reason: "user" }) // idle, waits for the hook under way
  await loseStream()
  w.release("session-state")
  await w.bell.nth("session-state", 3)
  await w.clock.drained()
  assert.deepEqual(w.states(), [["hello", undefined], ["session.execution.started", "working"], LOST])
})

test("the lost report fails: it is sent again until the row has it", async () => {
  await w.start()
  await w.bell.nth("session-state")
  await w.clock.drained()
  w.set("err", "session-state", "watchtower: session state not recorded: database is locked")
  await loseStream()
  await w.bell.nth("session-state", 2)
  await w.clock.armed(1_000) // exit 0 with a line on stderr is no success
  w.unset("err", "session-state")
  w.set("code", "session-state", "3")
  w.clock.advance(1_000)
  await w.bell.nth("session-state", 3)
  await w.clock.armed(2_000)
  w.unset("code", "session-state")
  w.clock.advance(2_000)
  await w.bell.nth("session-state", 4)
  await w.clock.drained()
  w.clock.advance(60 * MINUTE)
  await w.clock.drained()
  assert.deepEqual(w.states(), [["hello", undefined], LOST, LOST, LOST])
  assert.equal(w.lines("plugin.log").filter((l) => l.includes("not on the row yet")).length, 1)
})

test("dispose while the lost report waits to be sent again: no more reports", async () => {
  await w.start()
  await w.bell.nth("session-state")
  await w.clock.drained()
  w.set("code", "session-state", "3")
  await loseStream()
  await w.bell.nth("session-state", 2)
  await w.clock.armed(1_000)
  w.dispose()
  w.clock.advance(60 * MINUTE)
  await new Promise((r) => setImmediate(r))
  assert.equal(w.states().length, 2)
})

test("dispose between two tries: no new subscription", async () => {
  await w.start()
  await w.clock.settled()
  await w.endStream()
  await w.clock.armed(1_000)
  w.dispose()
  assert.equal([...w.clock.timers.values()].filter((t) => t.ms === 1_000).length, 0)
  w.clock.advance(1_000)
  await new Promise((r) => setImmediate(r))
  assert.equal(w.subscriptions, 1)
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
  await w.bell.nth("ask-guard-stop")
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
  await w.bell.nth("ask-guard-stop")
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

// The file on disk is one for every launch of a session; which conversation a
// run reports comes from its own environment, read when the plugin loads.
test("the conversation is the environment's, not the file's", async () => {
  await w.start(undefined, undefined, undefined, "ses_other")
  process.env.WATCHTOWER_SESSION_ID = "ses_later"
  assert.equal((await w.bell.nth("session-state")).input.session_id, "ses_other")
  assert.ok(!fs.readFileSync(join(w.root, "index.ts"), "utf8").includes("ses_other"))
})

test("no session id in the environment: nothing is ours, the tool guard still asks", async () => {
  await w.start(undefined, undefined, undefined, "")
  assert.equal((await w.bell.nth("session-state")).input.session_id, "")
  assert.match(w.lines("plugin.log").join(), /WATCHTOWER_SESSION_ID is not set/)
  await w.before()
  assert.equal((await w.bell.nth("watchman-guard")).input.payload.tool, "shell")
})

// Set by TestOpenCodePluginScript: the file renderPlugin made for a binary
// whose path holds quotes, a backslash, "$&" and a newline.
if (process.env.WATCHTOWER_RENDERED_PLUGIN) {
  test("the plugin rendered by Go starts the binary at an awkward path", async () => {
    fs.symlinkSync(w.binary, process.env.WATCHTOWER_RENDERED_BINARY!)
    const plugin = await w.start("", process.env.WATCHTOWER_RENDERED_PLUGIN, undefined, process.env.WATCHTOWER_RENDERED_SESSION)
    assert.equal(plugin.id, "watchtower")
    const c = await w.bell.nth("session-state")
    assert.equal(c.input.session_id, process.env.WATCHTOWER_RENDERED_SESSION)
  })
}
