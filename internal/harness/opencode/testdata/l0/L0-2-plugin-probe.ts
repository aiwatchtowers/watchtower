// L0 probe plugin: appends every event/hook to $PROBE_OUT as JSON lines.
// PROBE_THROW_TOOL=<tool> makes tool.execute.before throw for that tool.
// PROBE_IDLE_PROMPT=<text> calls ctx.session.prompt once on the first idle event.
import { appendFileSync } from "node:fs"
const out = process.env.PROBE_OUT || "/dev/null"
let seq = 0
const log = (kind: string, data: unknown) => {
  try { appendFileSync(out, JSON.stringify({ seq: seq++, t: Date.now(), kind, data }) + "\n") } catch (e) {}
}
export default {
  id: "l0probe",
  async setup(ctx: any) {
    log("setup", { keys: Object.keys(ctx), location: ctx.location })
    let prompted = false
    const ac = new AbortController()
    void (async () => {
      try {
        for await (const ev of ctx.event.subscribe({ signal: ac.signal })) {
          log("event", ev)
          const idle = /^session\.execution\.(succeeded|failed|cancelled)$/.test(String(ev?.type)) || /idle/.test(String(ev?.type))
          if (idle && !prompted && process.env.PROBE_IDLE_PROMPT) {
            prompted = true
            const sessionID = ev?.data?.sessionID ?? ev?.sessionID ?? ev?.properties?.sessionID
            try {
              const r = await ctx.session.prompt({ sessionID, text: process.env.PROBE_IDLE_PROMPT })
              log("idle-prompt-result", r)
            } catch (e: any) { log("idle-prompt-error", { message: String(e?.message ?? e), sessionID }) }
          }
        }
      } catch (e: any) { log("subscribe-error", String(e?.message ?? e)) }
    })()
    await ctx.tool.hook("execute.before", (event: any) => {
      log("tool.before", event)
      if (process.env.PROBE_THROW_TOOL && event.tool === process.env.PROBE_THROW_TOOL) throw new Error("probe refuses " + event.tool)
    })
    await ctx.tool.hook("execute.after", (event: any) => { log("tool.after", event) })
    try {
      await ctx.permission.hook("evaluate", (event: any) => { log("permission.evaluate", event) })
    } catch (e: any) { log("permission.hook-error", String(e?.message ?? e)) }
    return () => ac.abort()
  },
}
