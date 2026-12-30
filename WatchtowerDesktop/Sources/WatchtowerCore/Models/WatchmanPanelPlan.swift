import Foundation

/// Where a plan task stands for the side panel (spec 2026-12-25-watchman-fewer-handoffs, part 2), in the order of the
/// task bar's parts and its legend.
package enum WatchmanPanelStage: CaseIterable, Sendable {
    case merged, review, coding, needsYou, waiting, planned
}

/// The goal's tasks as the side panel lists them: in work, next and merged, each in plan order within its stage.
package struct WatchmanPanelPlan: Equatable, Sendable {
    package struct Row: Equatable, Identifiable, Sendable {
        /// The task's place in the plan, from 1: its detail says the same number. nil: the goal itself.
        package let number: Int?
        package let item: WatchmanProgress.Item
        package let stage: WatchmanPanelStage
        /// The row's second line: the question or step of a blocked task, of one that is not blocked what its
        /// agent runs or which line is stuck; nil draws none.
        package let note: String?

        package var id: Int64 { item.targetID }

        package init(number: Int?, item: WatchmanProgress.Item, stage: WatchmanPanelStage, note: String? = nil) {
            self.number = number
            self.item = item
            self.stage = stage
            self.note = note
        }
    }

    /// The stages of "In work", in its order: what stops the work first.
    package static let stagesInWork: [WatchmanPanelStage] = [.needsYou, .waiting, .coding, .review]

    /// Every stage has a count of tasks, 0 included; the goal itself is no task.
    package let counts: [WatchmanPanelStage: Int]
    package let inWork: [Row]
    package let next: [Row]
    package let merged: [Row]
    /// The groups of tasks the session works on under another target.
    package let elsewhere: [WatchmanProgress.Elsewhere]
    private let criteria: [WatchmanProgress.Criterion]
    private let heldByRewrite: Bool
    /// The line to the session on the goal itself, which has no row: what it waits for; nil: nothing is stuck.
    private let rootLineNote: String?

    package var total: Int { counts.values.reduce(0, +) }

    /// `goal`: the goal's own target, when it is held and has no tasks. `now`: the durations of the second lines.
    package init(
        tasks: [WatchmanProgress.Item],
        goal: WatchmanProgress.Item? = nil,
        now: Date = Date(),
        criteria: [WatchmanProgress.Criterion] = [],
        heldByRewrite: Bool = false,
        elsewhere: [WatchmanProgress.Elsewhere] = [],
        rootLine: WatchmanProgress.Line? = nil,
        calendar: Calendar = .current
    ) {
        self.criteria = criteria
        self.heldByRewrite = heldByRewrite
        self.elsewhere = elsewhere
        rootLineNote = rootLine.flatMap { WatchmanSessionCopy.lineNote($0, now: now) }
        let rows = tasks.enumerated().map { Self.row($0.element, number: $0.offset + 1, now: now, calendar: calendar) }
        let byStage = Dictionary(grouping: rows, by: \.stage)
        counts = Dictionary(uniqueKeysWithValues: WatchmanPanelStage.allCases.map { ($0, byStage[$0]?.count ?? 0) })
        let held = goal.map { [Self.row($0, number: nil, now: now, calendar: calendar)] } ?? []
        inWork = held + Self.stagesInWork.flatMap { byStage[$0] ?? [] }
        next = byStage[.planned] ?? []
        merged = byStage[.merged] ?? []
    }

    private static func row(_ item: WatchmanProgress.Item, number: Int?, now: Date, calendar: Calendar) -> Row {
        let stage = stage(item)
        let isHeld = stage == .needsYou || stage == .waiting
        let running = stage == .merged ? nil : WatchmanSessionCopy.taskNote(item, now: now, calendar: calendar)
        let note = isHeld ? item.block?.lines.first : running
        return Row(number: number, item: item, stage: stage, note: note)
    }

    /// Merged wins over blocked. A blocked task whose block is not known counts as the owner's (#1397).
    package static func stage(_ item: WatchmanProgress.Item) -> WatchmanPanelStage {
        if item.stage == .merged { return .merged }
        if item.blocked { return item.block?.needsOwner == false ? .waiting : .needsYou }
        return switch item.stage {
        case .review: .review
        case .code: .coding
        case .merged, .plan, nil: .planned
        }
    }
}

/// The widths of a bar's parts.
package enum WatchmanBarLayout {
    /// One width per count, in proportion, adding up to `total`. A count above 0 gets at least `minimum`, taken from
    /// the larger parts; when even the minimums do not fit, the parts are equal. A count of 0 gets 0.
    package static func widths(counts: [Int], total: CGFloat, minimum: CGFloat) -> [CGFloat] {
        var widths = [CGFloat](repeating: 0, count: counts.count)
        var open = counts.indices.filter { counts[$0] > 0 }
        guard !open.isEmpty, total > 0 else { return widths }
        guard minimum * CGFloat(open.count) <= total else {
            for index in open { widths[index] = total / CGFloat(open.count) }
            return widths
        }
        var left = total
        while true {
            let sum = CGFloat(open.reduce(0) { $0 + counts[$1] })
            let small = open.filter { left * CGFloat(counts[$0]) / sum < minimum }
            if small.isEmpty {
                for index in open { widths[index] = left * CGFloat(counts[index]) / sum }
                return widths
            }
            for index in small { widths[index] = minimum }
            left -= minimum * CGFloat(small.count)
            open.removeAll(where: small.contains)
            // Every part at its minimum fills the bar exactly (the guard above), rounding aside.
            if open.isEmpty { return widths }
        }
    }
}

/// Which of the panel's long lists are unfolded, for one goal: another goal starts folded from its first frame. The
/// panel starts afresh when its goal changes, so the first goal is folded again on the way back.
package struct WatchmanPanelFolds: Equatable, Sendable {
    package enum List: Sendable { case next, merged }

    private var goal: Int64?
    private var open: Set<List> = []

    package init() {}

    package func isOpen(_ list: List, goal: Int64) -> Bool { self.goal == goal && open.contains(list) }

    package mutating func toggle(_ list: List, goal: Int64) {
        if self.goal != goal { open = [] }
        self.goal = goal
        open.formSymmetricDifference([list])
    }
}

/// The goal's top line and what each criterion waits for (spec 2026-12-29-watchman-manager, part 5).
extension WatchmanPanelPlan {
    package struct Top: Equatable, Sendable {
        package let title: String
        /// The chip; nil: the title says it all.
        package let state: String?

        package init(title: String, state: String?) {
            self.title = title
            self.state = state
        }
    }

    /// A row of "Done when" beside its text.
    package struct CriterionLine: Equatable, Sendable {
        package enum Mark: Equatable, Sendable {
            case verdict(WatchmanGoalPanel.Verdict)
            /// Nothing can show it: its text has to change.
            case rewrite
        }

        package let mark: Mark
        package let meta: String
        package let note: String?

        package init(mark: Mark, meta: String, note: String?) {
            self.mark = mark
            self.meta = meta
            self.note = note
        }
    }

    package init(
        _ progress: WatchmanProgress,
        goal: WatchmanProgress.Item? = nil,
        now: Date = Date(),
        calendar: Calendar = .current
    ) {
        self.init(tasks: progress.items, goal: goal, now: now, criteria: progress.criteria,
                  heldByRewrite: progress.heldByRewrite, elsewhere: progress.elsewhere, rootLine: progress.rootLine,
                  calendar: calendar)
    }

    package func top(_ criteria: [WatchmanGoalPanel.Criterion], isReached: Bool) -> Top {
        let state = Self.chip(isReached: isReached)
        guard total > 0 else { return Top(title: WatchmanSessionCopy.noTasks, state: state) }
        // `heldByRewrite` can stay set after a merged task went back to review: the panel's own count has to agree.
        let rewrites = criteria.count { needsRewrite($0) }
        if heldByRewrite, !isReached, merged.count == total, rewrites > 0 {
            return Top(title: WatchmanSessionCopy.heldByRewrite(rewrites), state: nil)
        }
        return Top(title: WatchmanSessionCopy.tasksCount(merged: merged.count, total: total), state: state)
    }

    package func line(of criterion: WatchmanGoalPanel.Criterion) -> CriterionLine {
        if needsRewrite(criterion) {
            return CriterionLine(mark: .rewrite, meta: WatchmanSessionCopy.rewriteMeta, note: WatchmanSessionCopy.rewriteNote)
        }
        let progress = criteria.first { $0.id == criterion.id }
        let why = WatchmanSessionCopy.firstLine(criterion.why)
        let mark = CriterionLine.Mark.verdict(criterion.verdict)
        let verdict = WatchmanSessionCopy.criterionMeta(criterion) + " ›"
        switch criterion.verdict {
        case .met: return CriterionLine(mark: mark, meta: verdict, note: nil)
        case .notMet: return CriterionLine(mark: mark, meta: verdict, note: why)
        case .open: break
        }
        guard let progress, progress.tasks > 0 else { return CriterionLine(mark: mark, meta: verdict, note: nil) }
        guard progress.merged >= progress.tasks else {
            return CriterionLine(mark: mark,
                                 meta: WatchmanSessionCopy.tasksCount(merged: progress.merged, total: progress.tasks) + " ›",
                                 note: WatchmanSessionCopy.waitsFor(progress.waitsFor.compactMap(task)))
        }
        let note = progress.judgedAfterMerge ? why.map(WatchmanSessionCopy.notShownYet) : WatchmanSessionCopy.beingChecked
        return CriterionLine(mark: mark, meta: WatchmanSessionCopy.allTasksMerged, note: note)
    }

    private func needsRewrite(_ criterion: WatchmanGoalPanel.Criterion) -> Bool {
        criterion.verdict == .open && criteria.contains { $0.id == criterion.id && $0.uncheckable }
    }

    /// The row of a task of the plan; nil: it is not in it.
    private func task(_ id: Int64) -> Row? {
        [inWork, next, merged].joined().first { $0.id == id && $0.number != nil }
    }
}

/// Every text of the goal's part of the panel but the goal's own: its top line with or without a plan, the legend and
/// the line under the bar.
extension WatchmanPanelPlan {
    /// The top line; with no plan yet, why: the read's error, or that it runs. A plan once read stays when a later
    /// read fails.
    package static func top(
        _ plan: WatchmanPanelPlan?,
        error: String?,
        criteria: [WatchmanGoalPanel.Criterion],
        isReached: Bool
    ) -> Top {
        if let plan { return plan.top(criteria, isReached: isReached) }
        return Top(title: error ?? WatchmanSessionCopy.progressLoading, state: chip(isReached: isReached))
    }

    /// The bar's stages with their counts under it, as the mockup draws them: for a goal in work whose bar has more
    /// parts than `partsWithoutLegend`. Its other bars (just moved, reached, a rewrite needed) have none.
    package func legend(isReached: Bool) -> [WatchmanPanelStage] {
        let stages = WatchmanPanelStage.allCases.filter { (counts[$0] ?? 0) > 0 }
        return isReached || stages.count <= Self.partsWithoutLegend ? [] : stages
    }

    private static let partsWithoutLegend = 3

    /// What is stuck of the line to the goal's own session; a reached goal has nothing left to say to it.
    package func rootNote(isReached: Bool) -> String? { isReached ? nil : rootLineNote }

    private static func chip(isReached: Bool) -> String {
        isReached ? WatchmanSessionCopy.reached : WatchmanSessionCopy.working
    }
}
