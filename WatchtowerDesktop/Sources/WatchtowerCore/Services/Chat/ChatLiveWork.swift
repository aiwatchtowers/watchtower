import ChatWire
import Foundation

/// The big chat's live line from its own feed, in the shape Workchat's line takes (spec 2026-12-19-chat-finish §6): the
/// running answer's steps and working helpers while it is written, then only how many helpers it used. Pure. The phone,
/// the embedded chats and a target's chat have no such line.
package enum ChatLiveWork {
    /// The answer the line speaks for: the newest message, unless the owner wrote after it.
    package static func reply(in messages: [ChatFeed.Message]) -> ChatFeed.Message? {
        guard let newest = messages.last(where: { $0.role != "system" }), newest.role == "assistant" else { return nil }
        return newest
    }

    /// The running answer's work, read at `now`; nil when no answer runs. With no reply yet it is busy with no step.
    package static func snapshot(messages: [ChatFeed.Message], running: Bool, now: Date) -> LiveWorkSnapshot? {
        snapshot(messages: messages, running: running, browser: nil, now: now)
    }

    /// The same, and while this answer's own browser step runs, `browser` puts the site before its action ("<site> ·
    /// <action>", spec §9). It changes the text of that one running step and nothing else; no new control.
    package static func snapshot(
        messages: [ChatFeed.Message],
        running: Bool,
        browser: ChatBrowserActivity?,
        now: Date
    ) -> LiveWorkSnapshot? {
        guard running else { return nil }
        guard let reply = reply(in: messages) else { return LiveWorkSnapshot(observedAt: now) }
        let steps = reply.steps.enumerated().map { index, step in
            // The feed carries no step times: an ended step only has to say that it ended.
            SessionLiveAction(id: String(index), tool: step.name, summary: step.summary.isEmpty ? step.name : step.summary,
                              startedAt: step.startedAt,
                              completedAt: step.outcome == .running ? nil : (step.endedAt ?? reply.createdAt))
        }
        let agents = reply.helpers.filter { $0.status == "running" }.sorted { ($0.startedAt, $0.id) < ($1.startedAt, $1.id) }
        var result = snapshot(steps: steps, startedAt: reply.createdAt, now: now, agents: agents.map(agent),
                              agentsMore: reply.helpersMore)
        // Only the reply's own newest open step may carry the site: a helper's step is not in `reply.steps`.
        if let browser, let index = openBrowserStep(in: reply), result.current?.id == String(index) {
            result.current?.summary = browser.text
        }
        return result
    }

    /// The action text of the answer's running browser step, as the line shows it now; nil when the line's current
    /// step is not one. Feeds `ChatBrowserActivity.make`.
    package static func browserAction(messages: [ChatFeed.Message], running: Bool) -> String? {
        guard running, let reply = reply(in: messages), let index = openBrowserStep(in: reply) else { return nil }
        let step = reply.steps[index]
        return WorkchatActivityPresenter.label(forTool: step.name, summary: step.summary.isEmpty ? step.name : step.summary)
    }

    /// The index of the newest open step when it is a browser step the owner is not asked about.
    private static func openBrowserStep(in reply: ChatFeed.Message) -> Int? {
        guard let index = reply.steps.lastIndex(where: { $0.outcome == .running }) else { return nil }
        let step = reply.steps[index]
        guard !step.isWaiting, ChatBrowserActivity.isBrowserStep(name: step.name, summary: step.summary, argsJSON: step.argsJSON)
        else { return nil }
        return index
    }

    /// One helper's own work for the line under its feed; nil once it ended.
    package static func snapshot(of page: ChatHelperPage, startedAt: Date?, now: Date) -> LiveWorkSnapshot? {
        guard page.status == "running" else { return nil }
        let steps = page.events.filter { $0.kind == "tool" }.map { event in
            SessionLiveAction(id: String(event.seq), tool: event.name, summary: event.summary.isEmpty ? event.name : event.summary,
                              startedAt: event.startedAt, completedAt: event.endedAt)
        }
        return snapshot(steps: steps, startedAt: startedAt, now: now, agents: [], agentsMore: 0)
    }

    private static func snapshot(
        steps: [SessionLiveAction],
        startedAt: Date?,
        now: Date,
        agents: [SessionLiveAgent],
        agentsMore: Int
    ) -> LiveWorkSnapshot {
        let open = steps.filter { $0.completedAt == nil }
        var current = open.last
        current?.more = max(0, open.count - 1)
        return LiveWorkSnapshot(observedAt: now, startedAt: startedAt, active: true, current: current, latest: steps.last,
                                agents: agents, agentsMore: agentsMore, steps: steps)
    }

    /// The newest answer's helpers that ended, in the order they started; none once the owner writes again.
    package static func finishedHelpers(_ messages: [ChatFeed.Message]) -> [ChatFeed.Helper] {
        reply(in: messages)?.helpers.filter { $0.status != "running" } ?? []
    }

    /// The finished part of the helpers list: "2 finished" and its rows, each with its outcome and how long it worked.
    package static func finished(_ helpers: [ChatFeed.Helper]) -> WorkchatLivePresentation.FinishedHelpers {
        .init(title: "\(helpers.count) finished", rows: helpers.map { helper in
            .init(ref: reference(helper), title: title(helper), subtitle: outcomeLine(helper), id: String(helper.id),
                  outcome: outcome(helper), time: WorkchatLivePresentation.elapsed(from: helper.endedAt.map { _ in helper.startedAt },
                                                                                   now: helper.endedAt ?? helper.startedAt))
        })
    }

    /// "Explore — last year's numbers"; the type alone without a description.
    package static func title(_ helper: ChatFeed.Helper) -> String {
        let type = helper.type.isEmpty ? "Helper" : helper.type
        return helper.description.isEmpty ? type : "\(type) — \(helper.description)"
    }

    /// The marker the list hands back on a click: its call id is the helper's id.
    package static func reference(_ helper: ChatFeed.Helper) -> SessionFeedSubagent {
        SessionFeedSubagent(toolUseID: String(helper.id), type: title(helper),
                            status: helper.status == "running" ? "running" : "finished")
    }

    package static func helperID(_ reference: SessionFeedSubagent) -> Int64? { Int64(reference.toolUseID) }

    /// Beside the title of an open helper: its time while it works, else how it ended.
    package static func status(_ helper: ChatFeed.Helper, now: Date) -> String {
        let time = WorkchatLivePresentation.elapsed(from: helper.startedAt, now: helper.endedAt ?? now) ?? ""
        switch helper.status {
        case "running": return time
        case "failed": return "Failed · \(time)"
        case "stopped": return "Stopped · \(time)"
        default: return "Done · \(time)"
        }
    }

    package static func failure(_ reason: String) -> String { reason.isEmpty ? "Failed" : "Failed: \(reason)" }

    private static func agent(_ helper: ChatFeed.Helper) -> SessionLiveAgent {
        let action = helper.action.isEmpty ? nil : SessionLiveAction(tool: "Agent", summary: helper.action)
        return SessionLiveAgent(ref: reference(helper), startedAt: helper.startedAt, action: action, canOpen: true)
    }

    private static func outcome(_ helper: ChatFeed.Helper) -> WorkchatLivePresentation.DoneRow.Outcome {
        switch helper.status {
        case "failed": .failed
        case "stopped": .stopped
        default: .done
        }
    }

    private static func outcomeLine(_ helper: ChatFeed.Helper) -> String {
        switch helper.status {
        case "failed": failure(helper.error)
        case "stopped": "Stopped"
        default: helper.steps == 1 ? "1 step" : "\(helper.steps) steps"
        }
    }
}
