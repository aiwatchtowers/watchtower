// Watchtower's per-session OpenCode plugin. Watchtower writes it into the
// session's config folder with the three constants below filled in; it runs
// inside the owner's OpenCode process and turns the session's events into
// `watchtower workbench hook --agent opencode <hook>` calls.
//
// Rules: nothing thrown here reaches OpenCode but the deliberate refusal of a
// tool call; a hook that cannot start, hangs, fails or prints garbage decides
// nothing (the tool runs, the turn ends, the permission stays "ask"), as a
// Claude Code or Codex hook does; no buffer grows without a limit.
import { spawn, type ChildProcess } from "node:child_process"
import * as fs from "node:fs"
import { join } from "node:path"

const BINARY = "__WATCHTOWER_BINARY__"
const SESSION_ID = "__WATCHTOWER_SESSION_ID__"
const DIR = "__WATCHTOWER_DIR__"

const HOOK_MS = 5_000
const STOP_HOOK_MS = 30_000 // the board check and the ask guard's model call
const KILL_GRACE_MS = 2_000
const CHILD_SILENCE_MS = 10 * 60_000
const EVENT_LOG_CAP = 64 * 1024 * 1024
const OUTPUT_CAP = 1024 * 1024
const TEXT_CAP = 64 * 1024 // the last assistant message, a hook's stderr
const LOG_LINES = 200
const TRUNCATED = '{"truncated":true}\n'

type Obj = Record<string, any>
type Result = { code: number; stdout: string; stderr: string }
type Job = { kind: "state" | "stop" | "wait"; run: () => Promise<void> }
type Child = { running: boolean; silent: boolean; timer?: any }
type Wait = { sessionID: string; over: boolean; proc?: Proc }
type Proc = { child: ChildProcess; closed: Promise<void> }

const text = (v: unknown): v is string => typeof v === "string" && v !== ""
const errorText = (e: any) => String(e?.message ?? e)

export default {
  id: "watchtower",
  async setup(ctx: any) {
    const stop = new AbortController()
    const cwd = ctx?.location?.directory

    // ---- plugin.log: one line per kind of failure ----

    const logged = new Set<string>()
    function log(key: string, message: string) {
      if (logged.has(key) || logged.size >= LOG_LINES) return
      logged.add(key)
      try {
        const line = `${new Date().toISOString()} ${SESSION_ID} ${message.replace(/\s+/g, " ").slice(0, 4000)}\n`
        fs.appendFileSync(join(DIR, "plugin.log"), line, { mode: 0o600 })
      } catch {} // nowhere left to say it
    }

    // ---- hook processes ----

    const procs = new Set<Proc>()
    const signalled = new WeakSet<ChildProcess>()
    function signal(child: ChildProcess, name: NodeJS.Signals) {
      if (!child.pid) return
      signalled.add(child)
      try {
        process.kill(-child.pid, name) // its own group: see detached
      } catch {
        try { child.kill(name) } catch {}
      }
    }
    // end asks a process to finish (permission-wait then closes its request)
    // and kills it when it does not.
    async function end(proc: Proc): Promise<void> {
      signal(proc.child, "SIGTERM")
      const timer: any = setTimeout(() => signal(proc.child, "SIGKILL"), KILL_GRACE_MS)
      timer?.unref?.()
      await proc.closed
      clearTimeout(timer)
    }

    function start(hook: string, input: Obj, onEnd: (r: Result | undefined, why?: string) => void): Proc | undefined {
      let child: ChildProcess
      try {
        child = spawn(BINARY, ["workbench", "hook", "--agent", "opencode", hook], { detached: true, stdio: ["pipe", "pipe", "pipe"] })
      } catch (e) {
        onEnd(undefined, `could not start: ${errorText(e)}`)
        return undefined
      }
      const out: Buffer[] = []
      const err: Buffer[] = []
      let outSize = 0
      let errSize = 0
      const closed = new Promise<void>((resolve) => {
        child.on("error", (e) => {
          procs.delete(proc)
          onEnd(undefined, `could not start: ${errorText(e)}`)
          resolve()
        })
        // A process forked while the signal went out can miss it: once the
        // leader is gone, take what is left of its group.
        child.on("exit", () => {
          if (signalled.has(child)) signal(child, "SIGKILL")
        })
        child.on("close", (code) => {
          procs.delete(proc)
          onEnd({ code: code ?? -1, stdout: Buffer.concat(out).toString("utf8"), stderr: Buffer.concat(err).toString("utf8") })
          resolve()
        })
      })
      child.stdout!.on("data", (b: Buffer) => {
        outSize += b.length
        if (outSize <= OUTPUT_CAP) return void out.push(b)
        signal(child, "SIGKILL")
        onEnd(undefined, `${hook} printed too much output`)
      })
      child.stderr!.on("data", (b: Buffer) => {
        if (errSize < TEXT_CAP) err.push(b)
        errSize += b.length
      })
      child.stdin!.on("error", () => {}) // it may exit without reading
      child.stdin!.end(JSON.stringify(input))
      const proc: Proc = { child, closed }
      procs.add(proc)
      return proc
    }

    // run waits for one hook at most ms. Undefined: it decided nothing.
    function run(hook: string, input: Obj, ms: number, cancel?: AbortSignal): Promise<Result | undefined> {
      if (stop.signal.aborted || cancel?.aborted) return Promise.resolve(undefined)
      return new Promise((resolve) => {
        let done = false
        let timer: any
        let proc: Proc | undefined
        const kill = () => proc && signal(proc.child, "SIGKILL")
        const cancelled = () => { kill(); finish(undefined) }
        const finish = (r: Result | undefined, why?: string) => {
          if (done) return
          done = true
          clearTimeout(timer)
          cancel?.removeEventListener("abort", cancelled)
          if (why) log(why.startsWith("could not start") ? "start" : why, `hook ${why}`)
          resolve(r)
        }
        proc = start(hook, input, finish)
        if (done) return
        cancel?.addEventListener("abort", cancelled)
        timer = setTimeout(() => { kill(); finish(undefined, `${hook} timed out after ${ms / 1000} s`) }, ms)
        timer?.unref?.()
      })
    }

    // answer is the hook's JSON object: undefined when it printed nothing or
    // failed. Exit code 2 is a refusal on stderr, as Claude Code reads it.
    async function answer(hook: string, input: Obj, ms: number, cancel?: AbortSignal): Promise<Obj | undefined> {
      const r = await run(hook, input, ms, cancel)
      if (!r) return undefined
      if (r.code === 2) return { refused: r.stderr.trim() || `Refused by Watchtower (${hook})` }
      if (r.code !== 0) {
        if (!cancel?.aborted && !stop.signal.aborted) log(`exit:${hook}`, `hook ${hook} exited ${r.code}: ${r.stderr}`)
        return undefined
      }
      if (!r.stdout.trim()) return undefined
      try {
        const v = JSON.parse(r.stdout)
        if (v && typeof v === "object") return v
      } catch {}
      log(`garbage:${hook}`, `hook ${hook} printed no JSON object`)
      return undefined
    }

    // payload is OpenCode's own object; everything the plugin adds is beside it.
    const envelope = (event: string, payload: Obj, extra: Obj = {}): Obj => ({ event, session_id: SESSION_ID, cwd, ...extra, payload })

    // ---- calls that must reach the row in order ----

    // Bounded: a state not sent yet gives way to the next one, and a new turn
    // drops the guards of the last.
    let jobs: Job[] = []
    let draining = false
    function enqueue(job: Job) {
      if (job.kind === "state" && jobs.at(-1)?.kind === "state") jobs.pop()
      jobs.push(job)
      if (!draining) void drain()
    }
    async function drain() {
      draining = true
      for (let job = jobs.shift(); job; job = jobs.shift()) {
        try { await job.run() } catch (e) { log("job", `hook call failed: ${errorText(e)}`) }
      }
      draining = false
    }

    // ---- permission waits ----

    // While one is open the row shows it, so no other state is sent.
    const waits = new Map<string, Wait>()
    let ending: Promise<unknown> = Promise.resolve()

    function sendState(type: string, data: Obj, state?: "working" | "idle") {
      if (waits.size > 0) return
      enqueue({
        kind: "state",
        run: async () => {
          await ending // a wait still closing its request must not write after us
          await answer("session-state", envelope(type, data, state ? { state } : {}), HOOK_MS)
        },
      })
    }

    // The hook blocks until the owner answers, so it runs beside the queue
    // and has no time limit. Its answer is not used: the owner answers in the
    // terminal.
    function openWait(data: Obj) {
      if (!text(data.id) || waits.has(data.id)) return
      const wait: Wait = { sessionID: data.sessionID, over: false }
      waits.set(data.id, wait)
      enqueue({
        kind: "wait",
        run: async () => {
          if (wait.over || stop.signal.aborted) return
          wait.proc = start("permission-wait", envelope("permission.asked", data), (r, why) => {
            if (why) log(why.startsWith("could not start") ? "start" : why, `hook ${why}`)
            else if (r?.code && !wait.over && !stop.signal.aborted) log("exit:permission-wait", `hook permission-wait exited ${r.code}: ${r.stderr}`)
          })
        },
      })
    }
    function closeWaits(match: (id: string, w: Wait) => boolean): boolean {
      let closed = false
      for (const [id, wait] of [...waits]) {
        if (!match(id, wait)) continue
        closed = true
        waits.delete(id)
        wait.over = true
        if (wait.proc) ending = Promise.all([ending, end(wait.proc)])
      }
      return closed
    }

    // ---- background children ----

    const children = new Map<string, Child>()
    const openTools = new Map<string, Set<string>>() // by session, any session
    const ours = (id: unknown) => id === SESSION_ID || (text(id) && children.has(id))
    const childRunning = () => [...children.values()].some((c) => c.running)

    function addChild(id: unknown, running: boolean) {
      if (!text(id) || id === SESSION_ID || children.has(id)) return
      children.set(id, { running, silent: false })
      watchSilence(id)
    }
    // watchSilence restarts the child's silence limit. A child in a tool call
    // or in front of a permission prompt is not silent.
    function watchSilence(id: string) {
      const child = children.get(id)
      if (!child) return
      clearTimeout(child.timer)
      if (!child.running || openTools.get(id)?.size || [...waits.values()].some((x) => x.sessionID === id)) return
      child.timer = setTimeout(() => {
        child.silent = true
        endChild(id)
      }, CHILD_SILENCE_MS)
      child.timer?.unref?.()
    }
    function endChild(id: string) {
      const child = children.get(id)
      if (!child?.running) return
      child.running = false
      clearTimeout(child.timer)
      if (idle && !childRunning()) finishTurn()
    }
    function openTool(sessionID: string, id: string) {
      const open = openTools.get(sessionID) ?? new Set()
      openTools.set(sessionID, open.add(id))
      watchSilence(sessionID)
    }
    function closeTool(sessionID: string, id: string) {
      const open = openTools.get(sessionID)
      if (open?.delete(id) && open.size === 0) openTools.delete(sessionID)
      watchSilence(sessionID)
    }

    // ---- the session's own turn ----

    let idle: { type: string; data: Obj; stopHookActive: boolean } | undefined // ended, guards not run yet
    let guards: AbortController | undefined
    let reprompted = false // the next turn is the one our re-prompt caused
    let lastText = ""

    function turnStarted(type: string, data: Obj) {
      idle = undefined
      lastText = ""
      guards?.abort()
      jobs = jobs.filter((j) => j.kind !== "stop")
      sendState(type, data, "working")
    }
    function turnEnded(type: string, data: Obj) {
      idle = { type, data, stopHookActive: reprompted }
      reprompted = false
      if (childRunning()) sendState(type, data, "working")
      else finishTurn()
    }
    function finishTurn() {
      if (!idle) return
      const { type, data, stopHookActive } = idle
      idle = undefined
      sendState(type, data, "idle")
      if (type === "session.execution.interrupted") return // the owner stopped it: nothing to continue
      const turn = (guards = new AbortController())
      const input = envelope(type, data, { stop_hook_active: stopHookActive, last_assistant_message: lastText })
      enqueue({
        kind: "stop",
        run: async () => {
          let reason: unknown
          for (const hook of ["ask-guard-stop", "check"]) {
            const a = await answer(hook, input, STOP_HOOK_MS, turn.signal)
            reason = a?.refused ?? (a?.decision === "block" ? a.reason : undefined)
            if (turn.signal.aborted || stop.signal.aborted) return
            if (text(reason)) return reprompt(reason)
          }
        },
      })
    }
    // Not awaited: the turn it starts sends its own state through the queue.
    function reprompt(reason: string) {
      reprompted = true
      const failed = (e: unknown) => {
        reprompted = false
        log(`reprompt:${reason}`, `turn ended unguarded: the re-prompt failed (${errorText(e)}); the guard said: ${reason}`)
      }
      try {
        Promise.resolve(ctx.session.prompt({ sessionID: SESSION_ID, text: reason })).catch(failed)
      } catch (e) {
        failed(e)
      }
    }

    // ---- events.jsonl: the session's durable events, append only ----

    const eventLog = join(DIR, "events.jsonl")
    let logSize = -1 // unknown: look at the file before the next append
    let logFull = false
    let logPrefix = ""
    function openEventLog() {
      let fd: number
      try {
        fd = fs.openSync(eventLog, "r")
      } catch (e: any) {
        if (e?.code !== "ENOENT") throw e
        logSize = 0
        logPrefix = ""
        return
      }
      try {
        const size = fs.fstatSync(fd).size
        const tail = Buffer.alloc(Math.min(size, TRUNCATED.length))
        fs.readSync(fd, tail, 0, tail.length, size - tail.length)
        logFull = tail.toString("utf8") === TRUNCATED
        logPrefix = size > 0 && tail.at(-1) !== 10 ? "\n" : "" // a half line of a killed host
        logSize = size
      } finally {
        fs.closeSync(fd)
      }
    }
    function appendEvent(ev: Obj) {
      if (logFull) return
      try {
        if (logSize < 0) openEventLog()
        if (logFull) return
        let line = `${logPrefix}${JSON.stringify(ev)}\n`
        const full = logSize + Buffer.byteLength(line) + TRUNCATED.length > EVENT_LOG_CAP
        if (full) line = logPrefix + TRUNCATED
        fs.appendFileSync(eventLog, line, { mode: 0o600 })
        logFull = full
        logSize += Buffer.byteLength(line)
        logPrefix = ""
      } catch (e) {
        logSize = -1
        log("event-log", `event log write failed: ${errorText(e)}`)
      }
    }

    // ---- events ----

    function onEvent(ev: any) {
      const type = ev?.type
      const data = ev?.data
      const id = data?.sessionID
      if (!text(type) || !text(id)) return
      if (id === SESSION_ID && ev.durable?.seq !== undefined) appendEvent(ev)

      const child = children.get(id)
      if (child && (type === "session.execution.started" || child.silent)) {
        child.running = true
        child.silent = false
      }

      switch (type) {
        case "session.created":
          if (ours(data.parentID)) addChild(id, true)
          break
        case "session.execution.started":
          if (id === SESSION_ID) turnStarted(type, data)
          break
        case "session.text.ended":
          if (id === SESSION_ID && text(data.text)) lastText = data.text.slice(-TEXT_CAP)
          break
        case "session.tool.success":
        case "session.tool.failed":
          if (text(data.id)) closeTool(id, data.id)
          break
        case "permission.asked":
          if (ours(id)) openWait(data)
          break
        case "permission.replied":
          if (closeWaits((request) => request === data.requestID)) sendState(type, data, "working")
          break
        // interrupted and deleted are not in the L0 captures: read from the
        // 2.5.1 event schemas ({reason}, {}).
        case "session.execution.succeeded":
        case "session.execution.failed":
        case "session.execution.interrupted":
        case "session.deleted": {
          openTools.delete(id)
          const waited = closeWaits((_, wait) => wait.sessionID === id)
          if (id === SESSION_ID) {
            if (type !== "session.deleted") turnEnded(type, data)
          } else if (child) {
            const parentWaits = idle !== undefined
            endChild(id)
            // finishTurn has already sent the row's new state.
            if (waited && !(parentWaits && !idle)) sendState(type, data, "working")
          }
        }
      }
      watchSilence(id)
    }

    void (async () => {
      try {
        for await (const ev of ctx.event.subscribe({ signal: stop.signal })) {
          try { onEvent(ev) } catch (e) { log("event", `event skipped: ${errorText(e)}`) }
        }
        if (!stop.signal.aborted) log("subscribe", "the event stream ended")
      } catch (e) {
        if (!stop.signal.aborted) log("subscribe", `the event stream failed: ${errorText(e)}`)
      }
      closeWaits(() => true) // no reply can be seen any more
    })()

    // ---- hooks ----

    const toolPayload = (e: any): Obj => ({ tool: e.tool, sessionID: e.sessionID, agent: e.agent, messageID: e.messageID, id: e.id, input: e.input })

    // Every session of this process is guarded: the limits belong to the
    // terminal row, not to the conversation open in it.
    async function refusal(e: any): Promise<string | undefined> {
      const input = envelope("tool.execute.before", toolPayload(e))
      const answers = await Promise.all(["watchman-guard", "ask-guard-pre-tool-use"].map((hook) => answer(hook, input, HOOK_MS)))
      for (const a of answers) {
        if (a?.refused) return a.refused
        const o = a?.hookSpecificOutput
        if (o?.permissionDecision === "deny") return text(o.permissionDecisionReason) ? o.permissionDecisionReason : "Refused by Watchtower"
      }
      return undefined
    }
    async function before(e: any) {
      let reason: string | undefined
      try {
        openTool(e.sessionID, e.id)
        reason = await refusal(e)
        if (reason) closeTool(e.sessionID, e.id)
      } catch (err) {
        log("before", `tool guard failed: ${errorText(err)}`)
      }
      if (reason) throw new Error(reason) // the model reads this as the tool's error
    }
    async function after(e: any) {
      try {
        closeTool(e.sessionID, e.id)
        const made = e.tool === "subagent" && ours(e.sessionID) ? e.result?.metadata : undefined
        if (made) addChild(made.sessionID, made.status === "running")
        await answer("outside-touch", envelope("tool.execute.after", toolPayload(e)), HOOK_MS)
      } catch (err) {
        log("after", `after a tool: ${errorText(err)}`)
      }
    }
    // OpenCode reads the answer from the event itself: effect and message.
    async function evaluate(e: any) {
      try {
        if (e.effect !== "ask" || !ours(e.sessionID)) return
        const { sessionID, agent, action, resources, source } = e
        const a = await answer("permission-evaluate", envelope("permission.evaluate", { sessionID, agent, action, resources, source }), HOOK_MS)
        const d = a?.hookSpecificOutput?.decision
        if (d?.behavior !== "allow" && d?.behavior !== "deny") return
        e.effect = d.behavior
        if (text(d.message)) e.message = d.message
      } catch (err) {
        log("evaluate", `permission check failed: ${errorText(err)}`)
      }
    }
    for (const [host, name, fn] of [["tool", "execute.before", before], ["tool", "execute.after", after], ["permission", "evaluate", evaluate]] as const) {
      try {
        await ctx[host].hook(name, fn)
      } catch (e) {
        log(`hook:${name}`, `OpenCode refused the ${name} hook: ${errorText(e)}`)
      }
    }

    sendState("hello", {})

    const dispose = () => {
      if (stop.signal.aborted) return
      process.removeListener("exit", dispose)
      stop.abort()
      jobs = []
      for (const child of children.values()) clearTimeout(child.timer)
      for (const proc of procs) void end(proc)
    }
    process.once("exit", dispose)
    return dispose
  },
}
