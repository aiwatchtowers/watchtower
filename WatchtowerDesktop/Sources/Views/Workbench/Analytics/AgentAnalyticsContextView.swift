import SwiftUI
import WatchtowerCore

/// "Context": what a session starts with (the baseline by part), what made
/// it grow (by source, Bash split into code reads and the rest), the biggest
/// sources, files read again and again, compactions, and the instruction
/// files' size on disk. A Tokens / Cost switch flips the baseline and growth
/// numbers between tokens and dollars.
struct AgentAnalyticsContextView: View {
    /// What the block's numbers count.
    enum Unit: Hashable {
        case tokens, cost
    }

    let context: AgentContextReport?
    var unmeasured: AgentAnalyticsUnmeasuredShare = .none
    let actions: AgentAnalyticsActions
    @State private var ownUnit: Unit
    /// A caller's unit in place of the block's own (tests drive the switch
    /// through it).
    private let unitBinding: Binding<Unit>?
    /// The Bash row starts open (design shots).
    private let expandSplit: Bool

    static let shownGrowth = 6

    init(
        context: AgentContextReport?,
        unmeasured: AgentAnalyticsUnmeasuredShare = .none,
        actions: AgentAnalyticsActions,
        unit: Unit = .tokens,
        unitBinding: Binding<Unit>? = nil,
        expandSplit: Bool = false
    ) {
        self.context = context
        self.unmeasured = unmeasured
        self.actions = actions
        _ownUnit = State(initialValue: unit)
        self.unitBinding = unitBinding
        self.expandSplit = expandSplit
    }

    private var selection: Binding<Unit> { unitBinding ?? $ownUnit }
    /// Tokens whenever the report has no price, even when Cost was picked
    /// on an earlier, priced period: the picker is hidden then and Cost
    /// would read "$0.00".
    private var unit: Unit { Self.hasCosts(context) ? selection.wrappedValue : .tokens }

    var body: some View {
        AgentAnalyticsBlock(title: "Context", lead: context?.lead, state: state, unmeasured: unmeasured) {
            if state == .measured, unmeasured != .all, Self.hasCosts(context) {
                KitSegmentedPicker(title: "Context unit", selection: selection, segments: [
                    KitSegment(value: Unit.tokens, title: "Tokens"), KitSegment(value: Unit.cost, title: "Cost")
                ])
                .controlSize(.small)
                .fixedSize()
            }
        } content: {
            if let context { measured(context) }
        } footer: {
            // Compactions and the files on disk show in any state.
            if let line = Self.compactionsLine(context?.compactions) {
                Text(line).font(.callout)
            }
            if let line = Self.diskLine(context?.disk) {
                Text(line).font(.caption).foregroundStyle(.secondary)
            }
        }
    }

    private var state: AgentAnalyticsBlockState {
        let found = [
            context?.baseline?.parts?.isEmpty, context?.growth?.isEmpty,
            context?.topSources?.isEmpty, context?.repeatedReads?.isEmpty
        ].contains(false)
        return .make(factsSessions: context?.factsSessions, hasFindings: found)
    }

    private func measured(_ context: AgentContextReport) -> some View {
        VStack(alignment: .leading, spacing: Spacing.medium) {
            if let baseline = context.baseline, let parts = baseline.parts, !parts.isEmpty {
                VStack(alignment: .leading, spacing: Spacing.regular) {
                    // In Cost mode the figure is the period's sum, not a
                    // price per session, so the header says so.
                    Text("\(unit == .cost ? "Baseline content cost this period" : "At session start") · "
                        + baselineTotal(baseline.tokens ?? 0, parts: parts))
                        .font(.caption).foregroundStyle(.secondary)
                    AgentBaselineBar(parts: AgentBaselinePart.fold(parts, unit: unit), unit: unit)
                }
            }
            if let growth = context.growth, !growth.isEmpty { growthRows(growth) }
            if let sources = context.topSources, !sources.isEmpty {
                DisclosureGroup("Top sources") {
                    LazyVStack(alignment: .leading, spacing: Spacing.tight) {
                        ForEach(Array(sources.enumerated()), id: \.offset) { _, row in
                            Text("\(AgentAnalyticsFormat.toolName(row.tool)) \(row.target) — "
                                + "\(AgentAnalyticsFormat.tokens(row.tokens)) tokens · "
                                + "\(row.calls) \(row.calls == 1 ? "call" : "calls") · "
                                + "\(row.sessions) \(row.sessions == 1 ? "session" : "sessions")")
                                .font(.callout.monospacedDigit())
                                .lineLimit(1)
                        }
                    }
                    .padding(.top, Spacing.small)
                }
                .font(.callout)
            }
            if let reads = context.repeatedReads, !reads.isEmpty {
                DisclosureGroup("Read again and again") {
                    LazyVStack(alignment: .leading, spacing: Spacing.tight) {
                        ForEach(Array(reads.enumerated()), id: \.offset) { _, row in
                            HStack(spacing: Spacing.compact) {
                                Text("\(row.target) — \(row.reads) reads, \(AgentAnalyticsFormat.tokens(row.tokens)) tokens")
                                    .lineLimit(1)
                                AgentSessionLink(uuid: row.sessionUUID, actions: actions)
                            }
                            .font(.callout.monospacedDigit())
                        }
                    }
                    .padding(.top, Spacing.small)
                }
                .font(.callout)
            }
        }
    }

    /// Whether the baseline and growth are priced: some row costs more
    /// than $0. An older CLI sends no `cost_usd` and a model with no price
    /// sends 0; either way Cost would read "$0.00", so the switch is not
    /// offered and the block stays in Tokens.
    static func hasCosts(_ context: AgentContextReport?) -> Bool {
        (context?.growth ?? []).contains { ($0.costUSD ?? 0) > 0 }
            || (context?.baseline?.parts ?? []).contains { ($0.costUSD ?? 0) > 0 }
    }

    private func baselineTotal(_ tokens: Int64, parts: [AgentPartShare]) -> String {
        switch unit {
        case .tokens: AgentAnalyticsFormat.tokens(tokens)
        case .cost: AgentAnalyticsFormat.cost(parts.reduce(0) { $0 + ($1.costUSD ?? 0) })
        }
    }

    /// One growth row as drawn: the Bash row carries its split.
    struct GrowthLine: Equatable {
        /// The source (or, in a split, its kind): the row's identity.
        let id: String
        let name: String
        let amount: Double
        let value: String
        let share: String
        var split: [Self] = []
    }

    /// The growth rows in `unit`, largest first in that unit (money-first in
    /// Cost, ties by tokens); shares are of the whole growth (tokens or
    /// cost), the Bash split's too.
    static func growthLines(_ growth: [AgentGrowthRow], unit: Unit) -> [GrowthLine] {
        let totalCost = growth.reduce(0) { $0 + ($1.costUSD ?? 0) }
        let totalTokens = growth.reduce(Int64(0)) { $0 + $1.tokens }
        func line(_ id: String, _ name: String, tokens: Int64, cost: Double, tokenShare: Double) -> GrowthLine {
            switch unit {
            case .tokens:
                GrowthLine(id: id, name: name, amount: Double(tokens), value: AgentAnalyticsFormat.tokens(tokens),
                           share: AgentAnalyticsFormat.share(tokenShare))
            case .cost:
                GrowthLine(id: id, name: name, amount: cost, value: AgentAnalyticsFormat.cost(cost),
                           share: AgentAnalyticsFormat.share(totalCost > 0 ? cost / totalCost : 0))
            }
        }
        let ordered = growth.sorted { lhs, rhs in
            let (left, right) = (lhs.costUSD ?? 0, rhs.costUSD ?? 0)
            if unit == .cost, left != right { return left > right }
            return lhs.tokens > rhs.tokens
        }
        return ordered.map { row in
            var out = line(row.source, AgentAnalyticsFormat.label(growthSource: row.source), tokens: row.tokens,
                           cost: row.costUSD ?? 0, tokenShare: row.share)
            out.split = (row.split ?? []).map { part in
                line(part.kind, AgentAnalyticsFormat.label(bashSplit: part.kind), tokens: part.tokens,
                     cost: part.costUSD,
                     tokenShare: totalTokens > 0 ? Double(part.tokens) / Double(totalTokens) : 0)
            }
            return out
        }
    }

    /// An amount in `unit`: "45.6M" tokens or "$3.25".
    private func amountText(_ amount: Double) -> String {
        unit == .tokens ? AgentAnalyticsFormat.tokens(Int64(amount)) : AgentAnalyticsFormat.cost(amount)
    }

    /// The six largest growth sources as bar rows; the rest folded.
    private func growthRows(_ growth: [AgentGrowthRow]) -> some View {
        let lines = Self.growthLines(growth, unit: unit)
        let (shown, rest) = AgentAnalyticsFormat.fold(lines, keep: Self.shownGrowth)
        let largest = lines.map(\.amount).max() ?? 0
        let total = unit == .tokens
            ? Double(growth.reduce(0) { $0 + $1.tokens }) : growth.reduce(0) { $0 + ($1.costUSD ?? 0) }
        let restAmount = amountText(rest.reduce(0) { $0 + $1.amount })
        return VStack(alignment: .leading, spacing: Spacing.compact) {
            Text("Growth during sessions · \(amountText(total))")
                .font(.caption).foregroundStyle(.secondary)
            LazyVStack(alignment: .leading, spacing: Spacing.compact) {
                ForEach(shown, id: \.id) { line in
                    AgentGrowthLineView(line: line, largest: largest, initiallyOpen: expandSplit)
                }
            }
            if !rest.isEmpty {
                DisclosureGroup("\(rest.count) more \(rest.count == 1 ? "source" : "sources") · \(restAmount)") {
                    LazyVStack(alignment: .leading, spacing: Spacing.compact) {
                        ForEach(rest, id: \.id) { line in
                            AgentGrowthLineView(line: line, largest: largest, initiallyOpen: expandSplit)
                        }
                    }
                    .padding(.top, Spacing.small)
                }
                .font(.callout)
            }
        }
    }

    /// "Compactions: 2 in 1 session · median 800 → 100 tokens"; nil with none.
    static func compactionsLine(_ stats: AgentCompactionStats?) -> String? {
        guard let stats, stats.count >= 1 else { return nil }
        return "Compactions: \(stats.count) in \(stats.sessions) \(stats.sessions == 1 ? "session" : "sessions") · "
            + "median \(AgentAnalyticsFormat.tokens(stats.medianPreTokens)) → "
            + "\(AgentAnalyticsFormat.tokens(stats.medianPostTokens)) tokens"
    }

    /// "CLAUDE.md: 60 lines, 2 KB · rules 10 bytes"; nil when neither exists.
    static func diskLine(_ disk: AgentDiskSizes?) -> String? {
        guard let disk, disk.claudeMDBytes > 0 || disk.rulesBytes > 0 else { return nil }
        let bytes = { (count: Int64) in ByteCountFormatter.string(fromByteCount: count, countStyle: .file) }
        var parts: [String] = []
        if disk.claudeMDBytes > 0 { parts.append("CLAUDE.md: \(disk.claudeMDLines) lines, \(bytes(disk.claudeMDBytes))") }
        if disk.rulesBytes > 0 { parts.append("rules \(bytes(disk.rulesBytes))") }
        return parts.joined(separator: " · ")
    }
}

/// A growth row; one with a split (Bash) opens into its parts, their bars
/// on the same scale as every other row's.
struct AgentGrowthLineView: View {
    let line: AgentAnalyticsContextView.GrowthLine
    let largest: Double
    @State private var open: Bool

    init(line: AgentAnalyticsContextView.GrowthLine, largest: Double, initiallyOpen: Bool = false) {
        self.line = line
        self.largest = largest
        _open = State(initialValue: initiallyOpen)
    }

    var body: some View {
        if line.split.isEmpty {
            row(line, largest: largest)
        } else {
            DisclosureGroup(isExpanded: $open) {
                ForEach(line.split, id: \.id) { part in
                    row(part, largest: largest, nested: true).foregroundStyle(.secondary)
                }
            } label: {
                row(line, largest: largest, chevron: open ? .open : .closed)
            }
            .disclosureGroupStyle(AgentGrowthDisclosureStyle())
        }
    }

    private func row(
        _ line: AgentAnalyticsContextView.GrowthLine,
        largest: Double,
        chevron: AgentGrowthRowView.Chevron = .none,
        nested: Bool = false
    ) -> some View {
        AgentGrowthRowView(name: line.name, amount: line.amount, largest: largest, value: line.value,
                           share: line.share, chevron: chevron, nested: nested)
    }
}

/// The Bash row's disclosure without the system indent, so its bar lines
/// up with the rows around it; the row itself carries the chevron.
private struct AgentGrowthDisclosureStyle: DisclosureGroupStyle {
    func makeBody(configuration: Configuration) -> some View {
        VStack(alignment: .leading, spacing: Spacing.compact) {
            Button {
                withAnimation(.snappy) { configuration.isExpanded.toggle() }
            } label: {
                configuration.label.contentShape(Rectangle())
            }
            // The row itself is the control: a kit style's plate and padding
            // would push its bar out of line with the rows around it.
            .buttonStyle(.plain)
            .accessibilityHint(configuration.isExpanded ? "Hides the split" : "Shows the split")
            if configuration.isExpanded {
                configuration.content
            }
        }
    }
}
