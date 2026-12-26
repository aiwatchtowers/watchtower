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
        /// The row's second line: the question or step of a blocked task; nil draws none.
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

    package var total: Int { counts.values.reduce(0, +) }

    /// `goal`: the goal's own target, when it is held and has no tasks.
    package init(tasks: [WatchmanProgress.Item], goal: WatchmanProgress.Item? = nil) {
        let rows = tasks.enumerated().map { Self.row($0.element, number: $0.offset + 1) }
        let byStage = Dictionary(grouping: rows, by: \.stage)
        counts = Dictionary(uniqueKeysWithValues: WatchmanPanelStage.allCases.map { ($0, byStage[$0]?.count ?? 0) })
        inWork = (goal.map { [Self.row($0, number: nil)] } ?? []) + Self.stagesInWork.flatMap { byStage[$0] ?? [] }
        next = byStage[.planned] ?? []
        merged = byStage[.merged] ?? []
    }

    private static func row(_ item: WatchmanProgress.Item, number: Int?) -> Row {
        let stage = stage(item)
        let isHeld = stage == .needsYou || stage == .waiting
        return Row(number: number, item: item, stage: stage, note: isHeld ? item.block?.lines.first : nil)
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
