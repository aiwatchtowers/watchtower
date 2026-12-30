import Foundation
import WatchtowerInterface
import WatchtowerKit

/// One row of the Progress screen: its mark, its words, a second line when there is something to say, and what it opens.
struct WatchmanProgressRow: Equatable {
    let symbol: String
    let tone: PhoneTone
    let title: String
    var meta: String?
    var note: String?
    /// nil: a fact only, nothing opens.
    var route: WatchmanRoute?

    var spoken: String { [title, meta, note].compactMap { $0 }.joined(separator: ", ") }
}

/// The Progress screen's rows and the line under its goal (watchman-manager mockup, "iPhone, Progress screen"). The
/// words are `WatchmanGoalProgress`, the Mac's.
struct WatchmanProgressRows: Equatable {
    enum Top: Equatable {
        case plain(String)
        /// Only a criterion that needs a new text holds the goal.
        case held(String)
    }

    let top: Top
    let elsewhere: [WatchmanProgressRow]
    let tasks: [WatchmanProgressRow]
    /// "Done when · 1 of 3".
    let doneWhen: String
    let criteria: [WatchmanProgressRow]

    init(_ record: WatchmanSession, progress: WatchmanProgress, now: Date) {
        if let held = Self.heldLine(progress) {
            top = .held(held)
        } else if progress.tasks > 0 {
            let count = WatchmanPhoneText.tasksOf(merged: progress.merged, total: progress.tasks)
            top = .plain(record.since == nil ? count : "\(WatchmanPhoneText.stateWorking) · \(count)")
        } else {
            top = .plain(WatchmanGoalProgress.noTasks)
        }
        elsewhere = progress.elsewhere.map {
            WatchmanProgressRow(
                symbol: WatchmanShield.symbol, tone: .gray,
                title: WatchmanGoalProgress.elsewhere(target: $0.targetID, title: $0.title, tasks: $0.openLeaves))
        }
        tasks = progress.items.enumerated().map { Self.task($0.element, number: $0.offset + 1, now: now) }
        doneWhen = "\(WatchmanPhoneText.doneWhen) · \(progress.met) of \(progress.total)"
        criteria = (record.goal?.criteria ?? []).map { Self.criterion($0, in: progress) }
    }

    /// The line that a rewrite holds the goal, on this screen and on the session's panel.
    static func heldLine(_ progress: WatchmanProgress) -> String? {
        WatchmanGoalProgress.heldLine(
            held: progress.heldByRewrite, merged: progress.merged, tasks: progress.tasks,
            rewrites: progress.criteria.filter(\.uncheckable).count)
    }

    /// "7 · Start the export from the menu", numbered by its place in the list. A line that waits or failed goes
    /// before what the agent does: the row has one second line.
    private static func task(_ item: WatchmanProgress.Item, number: Int, now: Date) -> WatchmanProgressRow {
        let mark = WatchmanMark.symbol(item)
        let stage = WatchmanPhoneText.stage(item)
        return WatchmanProgressRow(
            symbol: mark.0, tone: mark.1, title: "\(number) · \(item.title)",
            meta: item.sessionID == 0 ? stage : "\(stage) · #\(item.sessionID)",
            note: note(item, now: now), route: .item(item.targetID))
    }

    /// Nothing on a merged task. A blocked one says only what holds it on the Mac, and the phone gets no such reason.
    private static func note(_ item: WatchmanProgress.Item, now: Date) -> String? {
        guard item.stage != .merged, !item.blocked else { return nil }
        let line = item.line.flatMap {
            WatchmanGoalProgress.lineNote(state: $0.state, reason: $0.reason, queuedAt: $0.queuedAt, at: now)
        }
        return line ?? WatchmanGoalProgress.runNote(doing: item.now, since: item.nowSince, longCall: item.longCall, at: now)
    }

    private static func criterion(_ criterion: WatchmanSession.Criterion, in progress: WatchmanProgress) -> WatchmanProgressRow {
        // Nil from a tower that sends no links.
        let links = progress.criteria.first { $0.id == criterion.id }
        let waits = (links?.waitsFor ?? []).compactMap { id in
            progress.items.firstIndex { $0.targetID == id }.map { (number: $0 + 1, title: progress.items[$0].title) }
        }
        let verdict: WatchmanGoalProgress.Verdict = switch criterion.verdict {
        case .met: .met
        case .notMet: .notMet
        default: .open
        }
        let line = WatchmanGoalProgress.criterion(
            verdict, why: criterion.why, tasks: links?.tasks ?? 0, merged: links?.merged ?? 0, waitsFor: waits,
            uncheckable: links?.uncheckable ?? false, judgedAfterMerge: links?.judgedAfterMerge ?? false)
        let needsRewrite = verdict == .open && links?.uncheckable == true
        return WatchmanProgressRow(
            symbol: needsRewrite ? "exclamationmark.circle" : WatchmanMark.symbol(criterion.verdict),
            tone: needsRewrite ? .waitingForYou : WatchmanMark.tone(criterion.verdict),
            title: criterion.text, meta: line.meta, note: line.note, route: .criterion(criterion.id))
    }
}
