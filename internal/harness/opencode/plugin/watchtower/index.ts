// Watchtower's per-session OpenCode plugin. Watchtower writes it into the
// session's config folder with BINARY and DIR below filled in; it runs
// inside the owner's OpenCode process and turns the session's events into
// `watchtower workbench hook --agent opencode <hook>` calls.
//
// Rules: nothing thrown here reaches OpenCode but the deliberate refusal of a
// tool call or of a fetch in an execute call; a hook that cannot start, hangs, fails or prints garbage decides
// nothing (the tool runs, the turn ends, the permission stays "ask"), as a
// Claude Code or Codex hook does; no buffer grows without a limit.
import { spawn, type ChildProcess } from "node:child_process"
import * as fs from "node:fs"
import { join } from "node:path"

const BINARY = "__WATCHTOWER_BINARY__"
const DIR = "__WATCHTOWER_DIR__"
// The conversation of this run comes from the run's own environment, never
// from this file: another launch of the session may write the file while this
// OpenCode runs, and must not change whose events it reports.
const SESSION_ID = process.env.WATCHTOWER_SESSION_ID ?? ""

const HOOK_MS = 5_000
const STOP_HOOK_MS = 30_000 // the board check and the ask guard's model call
const KILL_GRACE_MS = 2_000
const SUBSCRIBE_TRIES = 5
const SUBSCRIBE_RETRY_MS = 1_000
const LOST_RETRY_MAX_MS = 60_000
const CHILD_SILENCE_MS = 10 * 60_000
const EVENT_LOG_CAP = 64 * 1024 * 1024
const OUTPUT_CAP = 1024 * 1024
const TEXT_CAP = 64 * 1024 // the last assistant message, a hook's stderr
const LOG_LINES = 200
const GUARD_FAILURES = 3 // in a row, over GUARD_LOST_MS: the guard is lost
const GUARD_LOST_MS = 10_000 // an app update replaces the program in less
const TRUNCATED = '{"truncated":true}\n'

type Obj = Record<string, any>
type Result = { code: number; stdout: string; stderr: string }
type Job = { kind: "hello" | "state" | "prompt" | "stop" | "lost"; run: () => Promise<void> }
type Child = { running: boolean; silent: boolean; timer?: any }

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

    // Without it only the tool guard works: no event and no state is ours, so
    // Watchtower counts this plugin as one that did not report.
    if (!SESSION_ID) log("session", "WATCHTOWER_SESSION_ID is not set, the session's state is not reported")

    // ---- hook processes ----

    const procs = new Set<ChildProcess>()
    const ending = new WeakSet<ChildProcess>()
    function signal(child: ChildProcess, name: NodeJS.Signals) {
      if (!child.pid) return
      try {
        process.kill(-child.pid, name) // its own group: see detached
      } catch {
        try { child.kill(name) } catch {}
      }
    }
    // end asks a hook to finish and kills it when it does not. SIGTERM comes
    // first because the Go stop hook then kills its model call, which runs in
    // a process group of its own; SIGKILL alone would leave it running.
    function end(child: ChildProcess) {
      if (ending.has(child)) return
      ending.add(child)
      signal(child, "SIGTERM")
      const timer: any = setTimeout(() => signal(child, "SIGKILL"), KILL_GRACE_MS)
      timer?.unref?.()
      child.once("exit", () => {
        clearTimeout(timer)
        // A process forked while the signal went out can miss it: once the
        // leader is gone, take what is left of its group.
        signal(child, "SIGKILL")
      })
    }

    // run waits for one hook at most ms. Undefined: it did not run to its end.
    function run(hook: string, input: Obj, ms: number, cancel?: AbortSignal): Promise<Result | undefined> {
      if (stop.signal.aborted || cancel?.aborted) return Promise.resolve(undefined)
      return new Promise((resolve) => {
        const stdin = JSON.stringify(input)
        let child: ChildProcess | undefined
        let timer: any
        let done = false
        const finish = (r: Result | undefined, why?: string) => {
          if (done) return
          done = true
          clearTimeout(timer)
          cancel?.removeEventListener("abort", cancelled)
          if (why) log(why, `hook ${why}`)
          resolve(r)
        }
        const giveUp = (why?: string) => {
          finish(undefined, why)
          if (child) end(child)
        }
        const cancelled = () => giveUp()
        const notStarted = (e: unknown) => {
          if (!done) log("start", `hook ${hook} could not start: ${errorText(e)}`)
          finish(undefined)
        }
        try {
          child = spawn(BINARY, ["workbench", "hook", "--agent", "opencode", hook], { detached: true, stdio: ["pipe", "pipe", "pipe"] })
        } catch (e) {
          return notStarted(e)
        }
        const proc = child
        proc.on("error", (e) => {
          procs.delete(proc)
          notStarted(e)
        })
        // Out of descriptors, spawn returns a child without pipes and reports
        // the error later.
        if (!proc.stdin || !proc.stdout || !proc.stderr) {
          notStarted("no pipes (too many open files?)")
          return end(proc)
        }
        procs.add(proc)
        const out: Buffer[] = []
        const err: Buffer[] = []
        let outSize = 0
        let errSize = 0
        proc.stdout.on("data", (b: Buffer) => {
          outSize += b.length
          if (outSize <= OUTPUT_CAP) out.push(b)
          else giveUp(`${hook} printed too much output`)
        })
        proc.stderr.on("data", (b: Buffer) => {
          if (errSize < TEXT_CAP) err.push(b)
          errSize += b.length
        })
        proc.on("close", (code) => {
          procs.delete(proc)
          finish({ code: code ?? -1, stdout: Buffer.concat(out).toString("utf8"), stderr: Buffer.concat(err).toString("utf8") })
        })
        cancel?.addEventListener("abort", cancelled)
        timer = setTimeout(() => giveUp(`${hook} timed out after ${ms / 1000} s`), ms)
        timer?.unref?.()
        proc.stdin.on("error", () => {}) // it may exit without reading
        proc.stdin.end(stdin)
      })
    }

    // answer is the hook's JSON object, {} when it ran to its end without one,
    // undefined when it did not: not started, stopped, or a non-zero exit.
    // Exit code 2 is a refusal on stderr, as Claude Code reads it.
    async function answer(hook: string, input: Obj, ms: number, cancel?: AbortSignal): Promise<Obj | undefined> {
      const r = await run(hook, input, ms, cancel)
      if (!r) return undefined
      if (r.code === 2) return { refused: r.stderr.trim() || `Refused by Watchtower (${hook})` }
      if (r.code !== 0) {
        if (!stop.signal.aborted) log(`exit:${hook}`, `hook ${hook} exited ${r.code}: ${r.stderr}`)
        return undefined
      }
      // The Go hooks report a failure as a line on stderr and still exit 0.
      if (r.stderr.trim()) log(`stderr:${hook}`, `hook ${hook}: ${r.stderr}`)
      if (!r.stdout.trim()) return {}
      try {
        const v = JSON.parse(r.stdout)
        if (v && typeof v === "object") return v
      } catch {}
      log(`garbage:${hook}`, `hook ${hook} printed no JSON object`)
      return {}
    }

    // payload is OpenCode's own object; everything the plugin adds is beside it.
    // tool_guard: OpenCode took both hooks of the guard, the one before a tool
    // and the permission check, which alone sees a fetch. Without them nothing
    // checks this session's tool calls, and Watchtower must not think it does.
    let toolGuard = false
    const envelope = (event: string, payload: Obj, extra: Obj = {}): Obj =>
      ({ event, session_id: SESSION_ID, cwd, tool_guard: toolGuard, ...extra, payload })

    // ---- calls that must reach the row in order ----

    // Bounded: a state not sent yet gives way to the next one, and a new turn
    // drops the stop guard of the last.
    let jobs: Job[] = []
    let draining = false
    let lost = false // see streamLost
    function enqueue(job: Job) {
      if (lost) return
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

    const sendState = async (type: string, data: Obj, extra: Obj) => void (await answer("session-state", envelope(type, data, extra), HOOK_MS))
    const setState = (type: string, data: Obj, state: "working" | "approval" | "idle") => enqueue({ kind: "state", run: () => sendState(type, data, { state }) })

    // Every prompt of the user is reported whole: it is the only sign that a
    // first prompt the terminal typed was sent.
    const sendPrompt = (type: string, prompt: unknown) => {
      if (text(prompt)) enqueue({ kind: "prompt", run: () => sendState(type, {}, { prompt }) })
    }

    let retry: any // the one pause under way: the subscription's, then the lost report's
    const pause = (ms: number) => new Promise<void>((next) => {
      retry = setTimeout(next, ms)
      retry?.unref?.()
    })
    // streamLost: no event will come, so nothing here can tell idle from a
    // permission prompt. The row says so ("working, not watched"), which holds
    // Watchtower's lines, and no later state of this run replaces it: what the
    // timers and the last stop guard still think is a guess, and so is a state
    // still in the queue. One already being sent lands before the report.
    function streamLost(why: string) {
      log("subscribe", `the event stream is lost, the row's state is no longer updated: ${why}`)
      dropGuard()
      jobs = jobs.filter((j) => j.kind !== "state")
      if (SESSION_ID) enqueue({ kind: "lost", run: reportLost })
      lost = true
    }
    // Until this report lands the row may still say idle, so it is sent until
    // it does. A hook that recorded nothing says why on stderr and exits 0.
    async function reportLost() {
      for (let wait = SUBSCRIBE_RETRY_MS; !stop.signal.aborted; wait = Math.min(2 * wait, LOST_RETRY_MAX_MS)) {
        const r = await run("session-state", envelope("event.stream.lost", {}, { state: "lost" }), HOOK_MS)
        if (stop.signal.aborted || (r?.code === 0 && !r.stderr.trim())) return
        log("lost", `the lost event stream is not on the row yet, trying again: ${r?.stderr ?? "the hook did not run"}`)
        await pause(wait)
      }
    }

    // ---- permission requests and forms ----

    // The open ones, by id, with the session that asked. While there is
    // one the row shows it: no other state is sent, settle sends the next.
    const waits = new Map<string, string>()
    function openWait(request: string, asker: string, type: string, data: Obj) {
      waits.set(request, asker)
      dropGuard() // no re-prompt in front of an open request
      setState(type, data, "approval")
      if (ended) ended.guarded = false // the row leaves waiting: guard again after this
    }
    function closeWaits(sessionID: string): boolean {
      let closed = false
      for (const [request, asker] of [...waits]) if (asker === sessionID) closed = waits.delete(request)
      return closed
    }

    // An MCP server's form names no session but "global" (2.5.1
    // packages/core/src/mcp/index.ts): this session or any subagent may wait on
    // it, so the end of no turn closes it, only its own reply or cancel. One
    // process serves one terminal: the form is on this session's screen.
    const GLOBAL = "global"
    // doubtGlobal is for a reply that may have gone by unseen, and for the
    // session's own end. The plugin API lists forms by a real session only, so
    // nothing can tell whether the form is still open. From here on it counts as
    // the session's own, which the start or the end of its turn closes.
    function doubtGlobal() {
      for (const [request, asker] of waits) if (asker === GLOBAL) waits.set(request, SESSION_ID)
    }

    // ---- background children ----

    const children = new Map<string, Child>()
    const openTools = new Map<string, Map<string, string>>() // call id to tool, by session, any session
    const ours = (id: unknown) => id === SESSION_ID || (text(id) && children.has(id))
    const childRunning = () => [...children.values()].some((c) => c.running)

    function addChild(id: unknown, running: boolean) {
      if (!text(id) || id === SESSION_ID || children.has(id)) return
      children.set(id, { running, silent: false })
      watchSilence(id)
    }
    // watchSilence restarts the child's silence limit. A child in a tool call
    // or in front of a permission prompt or a form is not silent.
    function watchSilence(id: string) {
      const child = children.get(id)
      if (!child) return
      clearTimeout(child.timer)
      if (!child.running || openTools.get(id)?.size || [...waits.values()].includes(id)) return
      child.timer = setTimeout(() => {
        child.silent = true
        endChild(id)
        if (ended && !childRunning()) settle(ended.type, ended.data)
      }, CHILD_SILENCE_MS)
      child.timer?.unref?.()
    }
    function endChild(id: string) {
      const child = children.get(id)
      if (!child?.running) return
      child.running = false
      clearTimeout(child.timer)
    }
    function openTool(sessionID: string, id: string, tool: string) {
      const open = openTools.get(sessionID) ?? new Map()
      openTools.set(sessionID, open.set(id, tool))
      if (sessionID === SESSION_ID) sawTurn()
      watchSilence(sessionID)
    }
    function closeTool(sessionID: string, id: string) {
      const open = openTools.get(sessionID)
      if (open?.delete(id) && open.size === 0) openTools.delete(sessionID)
      watchSilence(sessionID)
    }

    // ---- the session's own turn ----

    // The turn that ended; undefined while one runs. guarded: its stop guard
    // was queued, or it needs none any more. judged: that guard answered, crashed
    // or timed out, so a form after it brings the row back to idle: no second
    // guard, whose re-prompt would wake an idle session about an old turn.
    let ended: { type: string; data: Obj; guarded: boolean; judged?: boolean } | undefined
    let turnSeen = false // a sign of a turn since this plugin was set up
    let guard: AbortController | undefined
    // Our last re-prompt, until a stop guard has passed or the
    // owner writes: the turns in between are its continuation, also the one a
    // background child's result starts.
    let reprompted: { text: string } | undefined
    let lastMessage: unknown
    let lastText = ""

    function dropGuard() {
      guard?.abort()
      jobs = jobs.filter((j) => j.kind !== "stop")
    }
    // sawTurn: a turn runs, though its start may have been missed. What a form
    // before the first turn took for an ended one is then wrong. A turn that
    // did end stays ended: a script of an execute call may outlive it, and its
    // tools fire the hook. Only a step proves a new turn (session.step.started).
    function sawTurn() {
      turnSeen = true
      if (ended?.type !== "form.created") return
      const { type, data } = ended
      ended = undefined
      settle(type, data)
    }
    function turnStarted(type: string, data: Obj) {
      turnSeen = true
      ended = undefined
      lastText = ""
      dropGuard()
      settle(type, data)
    }
    // settle brings the row to what is true now that something has ended.
    function settle(type: string, data: Obj) {
      if (waits.size > 0) return
      if (!ended || childRunning()) setState(type, data, "working")
      else if (!ended.guarded) finishTurn(ended)
    }
    // The Go stop handler itself writes the row's waiting state once the stop
    // passes. The plugin says idle only when no handler ran to its end, or
    // when the re-prompt after a block fails.
    function finishTurn(turn: NonNullable<typeof ended>) {
      const { type, data } = turn
      turn.guarded = true
      if (turn.judged || (type !== "session.execution.succeeded" && type !== "session.execution.failed")) {
        return setState(type, data, "idle") // judged, or the owner stopped it: nothing to continue
      }
      guard?.abort() // one at a time
      const cancel = (guard = new AbortController()).signal
      const input = envelope(type, data, { stop_hook_active: reprompted !== undefined, last_assistant_message: lastText })
      enqueue({
        kind: "stop",
        run: async () => {
          const a = await answer("ask-guard-stop", input, STOP_HOOK_MS, cancel)
          if (cancel.aborted || stop.signal.aborted) return
          turn.judged = true
          if (!a) return sendState(type, data, { state: "idle" })
          const reason = a.refused ?? (a.decision === "block" ? a.reason : undefined)
          if (text(reason)) return reprompt(reason, turn, cancel)
          reprompted = undefined
        },
      })
    }
    // Not awaited: the turn it starts sends its own state through the queue.
    // cancel: a new turn, a permission request or a form has come since.
    function reprompt(reason: string, turn: NonNullable<typeof ended>, cancel: AbortSignal) {
      const own = (reprompted = { text: reason })
      const failed = (e: unknown) => {
        if (reprompted === own) reprompted = undefined
        log(`reprompt:${reason}`, `turn ended unguarded: the re-prompt failed (${errorText(e)}); the guard said: ${reason}`)
        if (!cancel.aborted && !stop.signal.aborted) setState(turn.type, turn.data, "idle")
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
    // The last seq this process appended: a new subscription may replay events.
    let logSeq = -1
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
      if (logFull || ev.durable.seq <= logSeq) return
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
        logSeq = ev.durable.seq
      } catch (e) {
        logSize = -1
        log("event-log", `event log write failed: ${errorText(e)}`)
      }
    }

    // ---- events ----

    // The last durable seq handled, by session: a new subscription may replay
    // events. Apart from logSeq, so that a replay can still fill a failed write.
    const seen = new Map<string, number>()
    const words = (v: unknown) => (text(v) ? v.trim().split(/\s+/).join(" ") : undefined)

    // A form is OpenCode's own dialog: its question tool, a tool that wants a
    // key or a search provider, an MCP server's elicitation, another plugin.
    // Whatever its kind, it waits for the owner in this terminal, so each
    // counts like a permission request. A hook gets its ids only: the texts and
    // the answer can hold a secret. created and replied are in l1live C.
    // cancelled is in no capture: read from the 2.5.1 event schema
    // (packages/schema/src/form.ts, {id, sessionID}); the core publishes it
    // when the asking call is interrupted or its session deleted.
    function formData(type: string, data: any): any {
      if (!type.startsWith("form.")) return data
      const form = type === "form.created" ? data?.form : data
      return { id: form?.id, sessionID: form?.sessionID }
    }

    function onEvent(ev: any) {
      const type = ev?.type
      if (!text(type)) return
      const data = formData(type, ev.data)
      const id = data?.sessionID
      if (!text(id)) return
      const seq = ev.durable?.seq
      if (id === SESSION_ID && seq !== undefined) appendEvent(ev)
      if (ours(id) && seq !== undefined) {
        if (seq <= (seen.get(id) ?? -1)) return
        seen.set(id, seq)
      }

      const child = children.get(id)
      if (child && (type === "session.execution.started" || child.silent)) {
        child.running = true
        child.silent = false
      }

      switch (type) {
        case "session.created":
          if (ours(data.parentID)) addChild(id, true)
          break
        case "session.execution.started": {
          const lost = closeWaits(id) // its reply went by while the stream was down
          if (id === SESSION_ID) turnStarted(type, data)
          else if (lost) settle(type, data)
          break
        }
        case "session.inbox.enqueued":
          // The host may have changed the whitespace of our re-prompt.
          if (id === SESSION_ID && data.item?.type === "user" && words(data.item.payload?.text) !== words(reprompted?.text)) {
            reprompted = undefined
            sendPrompt(type, data.item.payload?.text)
          }
          break
        case "session.step.started":
        case "session.text.ended":
          if (id !== SESSION_ID) break
          // 2.5.1 publishes a step only while a turn runs, before the turn's end
          // (packages/core/src/session/execution.ts, runner/step.ts). One after
          // the end is of a new turn, whose start the stream lost.
          if (type === "session.step.started" && ended) turnStarted(type, data)
          else sawTurn()
          if (data.assistantMessageID !== lastMessage) lastText = ""
          lastMessage = data.assistantMessageID
          if (type === "session.text.ended" && text(data.text)) lastText = (lastText ? `${lastText}\n\n${data.text}` : data.text).slice(-TEXT_CAP)
          break
        case "session.tool.success":
        case "session.tool.failed":
          if (text(data.id)) closeTool(id, data.id)
          break
        case "permission.asked":
          if (!ours(id) || !text(data.id) || waits.has(data.id)) break
          openWait(data.id, id, type, data)
          if (ended) ended.judged = false // the asker went on after the guard passed: judge the end again
          break
        case "permission.replied":
          if (waits.delete(data.requestID)) settle(type, data)
          break
        case "form.created":
          if (!(ours(id) || id === GLOBAL) || !text(data.id) || waits.has(data.id)) break
          // A form may come before the first turn: idle after it, no "working"
          // that nothing would end.
          if (!children.has(id) && !turnSeen) ended ??= { type, data, guarded: false }
          openWait(data.id, id, type, data)
          break
        case "form.replied":
        case "form.cancelled":
          if (waits.delete(data.id)) settle(type, data)
          break
        // interrupted has {reason} (l1live B11). deleted is in no capture: read
        // from the 2.5.1 event schema ({}).
        case "session.execution.succeeded":
        case "session.execution.failed":
        case "session.execution.interrupted":
        case "session.deleted": {
          openTools.delete(id)
          if (id === SESSION_ID && type === "session.deleted") {
            doubtGlobal() // its screen is gone
            dropGuard() // and nobody is left to re-prompt
          }
          const waited = closeWaits(id)
          if (id === SESSION_ID) {
            ended = { type, data, guarded: false }
            settle(type, data)
          } else if (child) {
            endChild(id)
            if (waited || (ended && !childRunning())) settle(type, data)
          }
        }
      }
      watchSilence(id)
    }

    // A stream that ends is opened again; SUBSCRIBE_TRIES in a row without an
    // event end it for good (a stream that had events counts as the first). The tool and permission hooks go on without it.
    void (async () => {
      let why = ""
      for (let tries = 0; tries < SUBSCRIBE_TRIES; ) {
        if (tries > 0) await pause(SUBSCRIBE_RETRY_MS)
        tries++
        why = "it ended"
        try {
          for await (const ev of ctx.event.subscribe({ signal: stop.signal })) {
            tries = 1
            try { onEvent(ev) } catch (e) { log("event", `event skipped: ${errorText(e)}`) }
          }
        } catch (e) {
          why = errorText(e)
        }
        if (stop.signal.aborted) return
        doubtGlobal()
      }
      streamLost(why)
    })()

    // ---- hooks ----

    const toolPayload = (e: any): Obj => ({ tool: e.tool, sessionID: e.sessionID, agent: e.agent, messageID: e.messageID, id: e.id, codemode: e.codemode, input: e.input })

    // refused is the reason of a hook that refuses a call, if it does.
    function refused(a: Obj | undefined): string | undefined {
      if (a?.refused) return a.refused
      const o = a?.hookSpecificOutput
      if (o?.permissionDecision !== "deny") return undefined
      return text(o.permissionDecisionReason) ? o.permissionDecisionReason : "Refused by Watchtower"
    }
    // Every call of Watchman's guard goes through here, so its outcome is
    // known in one place: undefined when the hook did not run to its end.
    async function watchmanGuard(input: Obj): Promise<Obj | undefined> {
      const a = await answer("watchman-guard", input, HOOK_MS)
      if (!stop.signal.aborted) countGuard(a !== undefined)
      return a
    }
    // guard-lost tells the terminal's host that nothing checks the calls any
    // more: no hook can say it. This plugin alone writes the file. After a
    // start it may be there from before (session.move sets the plugin up
    // again), so the first good answer always takes it away.
    const guardLost = join(DIR, "guard-lost")
    let failures = 0
    let failingSince = 0
    let lostFile: boolean | undefined // undefined: not known
    function countGuard(answered: boolean) {
      try {
        if (answered) {
          failures = 0
          if (lostFile !== false) fs.rmSync(guardLost, { force: true })
          lostFile = false
          return
        }
        if (failures++ === 0) failingSince = performance.now()
        if (lostFile || failures < GUARD_FAILURES || performance.now() - failingSince < GUARD_LOST_MS) return
        fs.writeFileSync(guardLost, `${new Date().toISOString()}\n`, { mode: 0o600 })
        lostFile = true
      } catch (e) {
        log("guard-lost", `the guard's file could not be ${answered ? "removed" : "written"}: ${errorText(e)}`)
      }
    }

    // Every session of this process is guarded: the limits belong to the
    // terminal row, not to the conversation open in it.
    async function refusal(e: any): Promise<string | undefined> {
      const input = envelope("tool.execute.before", toolPayload(e))
      const answers = await Promise.all([watchmanGuard(input), answer("ask-guard-pre-tool-use", input, HOOK_MS)])
      return answers.map(refused).find((reason) => reason)
    }
    // A fetch in an execute call fires no hook before a tool, only this
    // question, with the id of the execute call. A plugin set up again during
    // that call (session.move) does not know the id; the question of the
    // webfetch tool, checked before it ran, has no method.
    function isFetch(e: any): boolean {
      if (e.action !== "webfetch") return false
      const tool = openTools.get(e.sessionID)?.get(e.source?.id)
      return tool === "execute" || (tool === undefined && typeof e.metadata?.method === "string")
    }
    async function fetchRefusal(e: any): Promise<string | undefined> {
      const { url, method } = e.metadata ?? {}
      const call = { tool: "execute.fetch", sessionID: e.sessionID, agent: e.agent, id: e.source?.id, input: { url, method } }
      return refused(await watchmanGuard(envelope("tool.execute.before", call)))
    }
    async function before(e: any) {
      let reason: string | undefined
      try {
        openTool(e.sessionID, e.id, e.tool)
        reason = await refusal(e)
        if (reason) closeTool(e.sessionID, e.id)
      } catch (err) {
        log("before", `tool guard failed: ${errorText(err)}`)
      }
      if (reason) throw new Error(reason) // the model reads this as the tool's error
    }
    // What a tool touched outside the session's folder is not reported (a
    // declared gap): this only tracks children and open calls.
    async function after(e: any) {
      try {
        closeTool(e.sessionID, e.id)
        const made = e.tool === "subagent" && ours(e.sessionID) ? e.result?.metadata : undefined
        if (made) addChild(made.sessionID, made.status === "running")
      } catch (err) {
        log("after", `after a tool: ${errorText(err)}`)
      }
    }
    // OpenCode reads the answer from the event itself: effect and message.
    async function evaluate(e: any) {
      let reason: string | undefined
      try {
        if (isFetch(e)) reason = await fetchRefusal(e) // whatever OpenCode's own answer is
      } catch (err) {
        log("fetch", `fetch guard failed: ${errorText(err)}`)
      }
      if (reason) throw new Error(reason) // the request is not sent, the script gets this error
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
    const held: string[] = []
    for (const [host, name, fn] of [["tool", "execute.before", before], ["tool", "execute.after", after], ["permission", "evaluate", evaluate]] as const) {
      try {
        await ctx[host].hook(name, fn)
        held.push(name)
      } catch (e) {
        log(`hook:${name}`, `OpenCode refused the ${name} hook: ${errorText(e)}`)
      }
    }

    // evaluate is part of the guard: only it sees the code's fetch calls.
    toolGuard = held.includes("execute.before") && held.includes("evaluate")
    enqueue({ kind: "hello", run: () => sendState("hello", {}, {}) })

    const dispose = () => {
      if (stop.signal.aborted) return
      process.removeListener("exit", dispose)
      stop.abort()
      jobs = []
      for (const child of children.values()) clearTimeout(child.timer)
      clearTimeout(retry)
      // On the process's own exit the timer in end never fires, and SIGTERM
      // alone is right: SIGKILL would orphan the stop hook's model call.
      for (const proc of procs) end(proc)
    }
    process.once("exit", dispose)
    return dispose
  },
}
