import Foundation
import WatchtowerInterface
import WatchtowerKit

/// The clock the durations of a Watchman record are counted to, on the Progress screen and in the With Watchman row.
enum WatchmanClock {
    /// The live clock while the Mac is reachable (`asOf` nil). While it is asleep, the later of its data's time
    /// (`MacReachability.asOf`) and `publishedAt`, when the hub published the record: the hub stamps its heartbeat
    /// every 15 min and publishes a record on its own, so the record can be the newer one. Never past the live clock.
    static func time(now: Date, asOf: Date?, publishedAt: Date?) -> Date {
        guard let asOf else { return now }
        return min(now, max(asOf, publishedAt ?? asOf))
    }
}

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

    /// Nil of a session with no goal and no task.
    let top: Top?
    let elsewhere: [WatchmanProgressRow]
    let tasks: [WatchmanProgressRow]
    /// "Done when · 1 of 3".
    let doneWhen: String
    let criteria: [WatchmanProgressRow]

    /// `asOf` and `publishedAt`: see `WatchmanClock`; no wait, call or stall grows past what the tower reported.
    init(
        _ record: WatchmanSession,
        progress: WatchmanProgress,
        now: Date,
        asOf: Date?,
        publishedAt: Date? = nil,
        calendar: Calendar = .current
    ) {
        let clock = WatchmanClock.time(now: now, asOf: asOf, publishedAt: publishedAt)
        if let held = Self.heldLine(progress) {
            top = .held(held)
        } else if progress.tasks > 0 {
            let count = WatchmanPhoneText.tasksOf(merged: progress.merged, total: progress.tasks)
            top = .plain(record.since == nil ? count : "\(WatchmanPhoneText.stateWorking) · \(count)")
        } else {
            top = record.goal == nil ? nil : .plain(WatchmanGoalProgress.noTasks)
        }
        elsewhere = progress.elsewhere.map {
            WatchmanProgressRow(
                symbol: WatchmanShield.symbol, tone: .gray,
                title: WatchmanGoalProgress.elsewhere(target: $0.targetID, title: $0.title, tasks: $0.openLeaves))
        }
        tasks = progress.items.enumerated().map {
            Self.task($0.element, number: $0.element.number ?? $0.offset + 1, now: clock, calendar: calendar)
        }
        doneWhen = WatchmanGoalProgress.doneWhen(met: progress.met, total: progress.total)
        criteria = (record.goal?.criteria ?? []).map { Self.criterion($0, in: progress) }
    }

    /// The line that a rewrite holds the goal, on this screen and on the session's panel.
    static func heldLine(_ progress: WatchmanProgress) -> String? {
        WatchmanGoalProgress.heldLine(
            held: progress.heldByRewrite, merged: progress.merged, tasks: progress.tasks,
            rewrites: progress.criteria.filter(\.uncheckable).count)
    }

    /// "7 · Start the export from the menu", numbered by its place in the whole plan (in the list, from a tower that
    /// sends no number).
    private static func task(_ item: WatchmanProgress.Item, number: Int, now: Date, calendar: Calendar) -> WatchmanProgressRow {
        let mark = WatchmanMark.symbol(item)
        let stage = WatchmanPhoneText.stage(item)
        return WatchmanProgressRow(
            symbol: mark.0, tone: mark.1, title: "\(number) · \(item.title)",
            meta: item.sessionID == 0 ? stage : "\(stage) · #\(item.sessionID)",
            note: note(item, now: now, calendar: calendar), route: .item(item.targetID))
    }

    /// Nothing on a merged task. A blocked one does not say what its agent runs.
    private static func note(_ item: WatchmanProgress.Item, now: Date, calendar: Calendar) -> String? {
        guard item.stage != .merged else { return nil }
        return WatchmanGoalProgress.taskNote(
            .init(
                doing: item.blocked ? "" : item.now, since: item.nowSince, longCall: item.longCall, stalled: item.stalled,
                stalledSince: item.stalledSince, restartedAt: item.restartedAt,
                line: item.line.map { .init(state: $0.state, reason: $0.reason, queuedAt: $0.queuedAt) }),
            at: now, calendar: calendar)
    }

    /// The tasks a criterion waits for. The tower's numbers also name a task that `items` leaves out, without a title;
    /// a tower that sends none leaves the places in the list.
    private static func waits(_ links: WatchmanProgress.Criterion, in progress: WatchmanProgress) -> [(number: Int, title: String)] {
        if let numbers = links.waitsForNumbers {
            return numbers.map { number in (number, progress.items.first { $0.number == number }?.title ?? "") }
        }
        return links.waitsFor.compactMap { id in
            progress.items.firstIndex { $0.targetID == id }.map { ($0 + 1, progress.items[$0].title) }
        }
    }

    private static func criterion(_ criterion: WatchmanSession.Criterion, in progress: WatchmanProgress) -> WatchmanProgressRow {
        // Nil from a tower that sends no links.
        let links = progress.criteria.first { $0.id == criterion.id }
        let verdict: WatchmanGoalProgress.Verdict = switch criterion.verdict {
        case .met: .met
        case .notMet: .notMet
        default: .open
        }
        let line = WatchmanGoalProgress.criterion(
            verdict, why: criterion.why, tasks: links?.tasks ?? 0, merged: links?.merged ?? 0,
            waitsFor: links.map { waits($0, in: progress) } ?? [],
            uncheckable: links?.uncheckable ?? false, judgedAfterMerge: links?.judgedAfterMerge ?? false)
        let needsRewrite = verdict == .open && links?.uncheckable == true
        return WatchmanProgressRow(
            symbol: needsRewrite ? "exclamationmark.circle" : WatchmanMark.symbol(criterion.verdict),
            tone: needsRewrite ? .waitingForYou : WatchmanMark.tone(criterion.verdict),
            title: criterion.text, meta: line.meta, note: line.note, route: .criterion(criterion.id))
    }
}
