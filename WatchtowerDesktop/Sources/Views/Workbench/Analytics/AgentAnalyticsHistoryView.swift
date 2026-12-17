import Charts
import SwiftUI
import WatchtowerCore

/// The Analytics pane's History screen (#3124, spec §6): spend by day, week
/// or month from `AgentAnalyticsHistoryCenter`, for every workbench (D19:
/// it opens there) or this one. Stacked cost by type with legend toggles,
/// cost per session, and a numbered marker on both charts for each tuning
/// change with its before/after effect.
struct AgentAnalyticsHistoryView: View {
    /// What the center has (`center.state`, `center.staleError`); passed
    /// apart from the center so a design shot draws a history without runs.
    let state: AgentAnalyticsHistoryCenter.State
    var staleError: String?
    /// Runs the history for the pickers; nil = a screen without runs.
    let center: AgentAnalyticsHistoryCenter?
    let workbench: Int64
    @Binding var agent: AgentAnalyticsCenter.Agent
    let onBack: () -> Void
    @State var by: AgentAnalyticsHistoryCenter.Bucket = .day
    /// All workbenches until picked (D19).
    @State var oneWorkbench = false

    static let emptyTitle = "No spend in this range yet"

    /// The CLI is older than `agents history`.
    static let needsUpdateCopy = EmptyStateCopy(
        icon: "arrow.down.circle",
        title: "Update Watchtower to see the history",
        landsHere: "The installed command line has no spend history yet; the next update brings it.",
        feature: nil,
        primaryAction: nil
    )

    static let failedCopy = EmptyStateCopy(
        icon: "exclamationmark.triangle",
        title: "Could not load the history",
        landsHere: "",
        feature: nil,
        primaryAction: nil
    )

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            HStack {
                Button(action: onBack) {
                    Label("Analytics", systemImage: "chevron.left")
                }
                .buttonStyle(.kitQuiet)
                .help("Back to the overview")
                Spacer()
            }
            .padding(.horizontal, Spacing.large)
            .padding(.vertical, Spacing.regular)
            Divider()
            ScrollView {
                VStack(alignment: .leading, spacing: Spacing.medium) {
                    header
                    content
                }
                .frame(maxWidth: 900, alignment: .leading)
                .padding(Spacing.large)
                .frame(maxWidth: .infinity)
            }
        }
        .onAppear { center?.show(scope: query.scope, by: query.by, agent: query.agent) }
        .onDisappear { center?.hide() }
        .onChange(of: query) { _, new in center?.show(scope: new.scope, by: new.by, agent: new.agent) }
    }

    private var query: AgentAnalyticsHistoryCenter.Query {
        AgentAnalyticsHistoryCenter.Query(scope: oneWorkbench ? .workbench(workbench) : .all, by: by, agent: agent)
    }

    private var loaded: AgentHistory? {
        if case let .loaded(history) = state { return history }
        return nil
    }

    private var header: some View {
        ViewThatFits(in: .horizontal) {
            HStack(spacing: Spacing.regular) {
                title
                Spacer(minLength: Spacing.regular)
                pickers
            }
            VStack(alignment: .leading, spacing: Spacing.regular) {
                title
                HStack(spacing: Spacing.regular) { pickers }
            }
        }
        .controlSize(.small)
    }

    private var title: some View {
        HStack(alignment: .firstTextBaseline, spacing: Spacing.regular) {
            Text("History").font(.title2.weight(.semibold)).accessibilityAddTraits(.isHeader)
            if let loaded {
                Text(Self.range(loaded)).font(.caption).foregroundStyle(.secondary)
            }
        }
    }

    @ViewBuilder private var pickers: some View {
        KitSegmentedPicker(title: "Workbenches", selection: $oneWorkbench, segments: [
            KitSegment(value: false, title: "All workbenches"),
            KitSegment(value: true, title: "This workbench")
        ])
        KitSegmentedPicker(
            title: "Agent", selection: $agent,
            segments: AgentAnalyticsCenter.Agent.allCases.map {
                KitSegment(value: $0, title: AgentAnalyticsFormat.agentTitle($0))
            }
        )
        KitSegmentedPicker(title: "Bucket", selection: $by, segments: [
            KitSegment(value: .day, title: "Day"),
            KitSegment(value: .week, title: "Week"),
            KitSegment(value: .month, title: "Month")
        ])
    }

    @ViewBuilder private var content: some View {
        switch state {
        case .loading:
            ProgressView("Loading history…")
                .controlSize(.small)
                .frame(maxWidth: .infinity)
                .padding(Spacing.wide)
        case .needsUpdate:
            FeatureEmptyState(copy: Self.needsUpdateCopy, readiness: nil, syncLine: nil, turnOnError: nil,
                              isTurningOn: false) { _ in }
                .frame(maxWidth: .infinity)
                .padding(Spacing.wide)
        case let .failed(error):
            FeatureEmptyState(copy: Self.failedCopy, readiness: nil, syncLine: nil, turnOnError: nil,
                              isTurningOn: false, onAction: { _ in }, extra: {
                Text(error).font(.caption).foregroundStyle(.secondary).multilineTextAlignment(.center)
                Button("Retry") { center?.retry() }.buttonStyle(.kitSecondary)
            })
            .frame(maxWidth: .infinity)
            .padding(Spacing.wide)
        case let .loaded(history):
            if let error = staleError {
                Label(error, systemImage: "exclamationmark.triangle").font(.caption).foregroundStyle(Tone.warning)
            } else if !Self.matches(history, query) {
                Text("Updating…").font(.caption).foregroundStyle(.secondary)
            }
            AgentAnalyticsHistoryContent(history: history, by: by(of: history), oneWorkbench: history.workbench != nil)
        }
    }

    /// The bucket the shown history was built with (the picker may already
    /// ask for another one).
    private func by(of history: AgentHistory) -> AgentAnalyticsHistoryCenter.Bucket {
        AgentAnalyticsHistoryCenter.Bucket(rawValue: history.by) ?? by
    }

    /// Whether the shown history answers the pickers as they are now.
    static func matches(_ history: AgentHistory, _ query: AgentAnalyticsHistoryCenter.Query) -> Bool {
        let workbench: Int64? = if case let .workbench(id) = query.scope { id } else { nil }
        return history.by == query.by.rawValue && history.workbench == workbench
            && history.agent == (query.agent.flag ?? "all")
    }
}

/// The screen under its pickers: tiles, the two charts and the tuning
/// table, or the empty state when the range has no spend at all.
struct AgentAnalyticsHistoryContent: View {
    typealias Kind = AgentAnalyticsHistoryView.Kind

    let history: AgentHistory
    let by: AgentAnalyticsHistoryCenter.Bucket
    let oneWorkbench: Bool
    /// The types the owner left on in the legend.
    @State private var shown = Set(Kind.allCases)

    var body: some View {
        let legend = AgentAnalyticsHistoryView.legend(history, oneWorkbench: oneWorkbench)
        let visible = shown.intersection(legend.filter(\.isEnabled).map(\.kind))
        VStack(alignment: .leading, spacing: Spacing.medium) {
            tiles(AgentAnalyticsHistoryView.tiles(history, shown: visible, by: by, oneWorkbench: oneWorkbench))
            if AgentAnalyticsHistoryView.isEmpty(history) {
                FeatureEmptyState(copy: Self.emptyCopy, readiness: nil, syncLine: nil, turnOnError: nil,
                                  isTurningOn: false) { _ in }
                    .controlSize(.small)
                    .padding(Spacing.medium)
                    .frame(maxWidth: .infinity)
                    .card()
            } else {
                costCard(legend: legend, visible: visible)
                perSessionCard
                tuningCard
            }
            Text("Kept for good: the daemon stores one row per day once the day is over, so the history outlives "
                + "the transcripts (deleted after 30 days) and the AI usage ledger (90 days). "
                + "Today is counted live until midnight.")
                .font(.caption)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
        }
    }

    static let emptyCopy = EmptyStateCopy(
        icon: "chart.bar.xaxis",
        title: AgentAnalyticsHistoryView.emptyTitle,
        landsHere: "Agent sessions and Watchtower's own AI spend show up here day by day.",
        feature: nil,
        primaryAction: nil
    )

    // MARK: - Tiles

    private func tiles(_ tiles: AgentAnalyticsHistoryView.Tiles) -> some View {
        HStack(alignment: .top, spacing: Spacing.medium) {
            tile("Agents", tiles.agents)
            tile("Watchtower's own AI", tiles.ownAI, note: tiles.ownAIShare)
            tile("Average per \(by.rawValue)", tiles.average)
            tile("Work share", tiles.workShare)
        }
    }

    private func tile(_ title: String, _ value: String, note: String? = nil) -> some View {
        VStack(alignment: .leading, spacing: Spacing.tight) {
            Text(title).font(.caption).foregroundStyle(.secondary)
            Text(value)
                .font(.title2.weight(.semibold).monospacedDigit())
                .lineLimit(1)
                .minimumScaleFactor(0.6)
            if let note {
                Text(note).font(.caption).foregroundStyle(.secondary)
            }
        }
        .padding(Spacing.medium)
        .frame(maxWidth: .infinity, alignment: .leading)
        .card()
        .accessibilityElement(children: .combine)
    }

    // MARK: - Cost by bucket

    private func costCard(legend: [AgentAnalyticsHistoryView.LegendItem], visible: Set<Kind>) -> some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            cardTitle("Cost by \(by.rawValue)")
            HStack(spacing: Spacing.compact) {
                ForEach(legend, id: \.kind) { item in legendButton(item, on: visible.contains(item.kind)) }
            }
            Text("Click a type to hide or show it.").font(.caption).foregroundStyle(.secondary)
            costChart(visible: visible)
        }
        .padding(Spacing.medium)
        .frame(maxWidth: .infinity, alignment: .leading)
        .card()
    }

    private func legendButton(_ item: AgentAnalyticsHistoryView.LegendItem, on: Bool) -> some View {
        Button {
            if shown.contains(item.kind) { shown.remove(item.kind) } else { shown.insert(item.kind) }
        } label: {
            HStack(spacing: Spacing.small) {
                RoundedRectangle(cornerRadius: Radius.mark)
                    .fill(on ? item.kind.color : Color.clear)
                    .overlay(RoundedRectangle(cornerRadius: Radius.mark).strokeBorder(item.kind.color))
                    .frame(width: 10, height: 10)
                    .accessibilityHidden(true)
                Text(item.kind.title).foregroundStyle(on ? .primary : .secondary)
            }
        }
        .buttonStyle(.kitQuiet)
        .controlSize(.small)
        .disabled(!item.isEnabled)
        .help(item.help ?? (on ? "Hide \(item.kind.title)" : "Show \(item.kind.title)"))
        .accessibilityValue(on ? "shown" : "hidden")
    }

    private func costChart(visible: Set<Kind>) -> some View {
        let rows = history.buckets.flatMap { bucket in
            Kind.allCases.filter(visible.contains).map { kind in
                (start: bucket.start, kind: kind, usd: kind.amount(bucket))
            }
        }
        let top = AgentAnalyticsHistoryView.yMax(history, shown: visible)
        return Chart {
            ForEach(Array(rows.enumerated()), id: \.offset) { _, row in
                BarMark(x: .value("Start", row.start), y: .value("Cost", row.usd))
                    .foregroundStyle(row.kind.color)
            }
            markers
        }
        .chartYScale(domain: 0...(top > 0 ? top * 1.1 : 1))
        .chartXScale(domain: history.buckets.map(\.start))
        .chartXAxis { xAxis }
        .chartYAxis {
            AxisMarks { value in
                AxisGridLine()
                AxisValueLabel { Text(AgentAnalyticsFormat.cost(value.as(Double.self) ?? 0)) }
            }
        }
        .frame(minHeight: 200, maxHeight: 200)
        .accessibilityElement(children: .ignore)
        .accessibilityLabel("Cost by \(by.rawValue), stacked by type")
    }

    // MARK: - Cost per session

    private var perSessionCard: some View {
        let points = AgentAnalyticsHistoryView.perSessionPoints(history)
        return VStack(alignment: .leading, spacing: Spacing.regular) {
            cardTitle("Cost per session")
            Text("Spend divided by sessions: shows whether the work itself got cheaper, not just whether there was less of it.")
                .font(.caption).foregroundStyle(.secondary)
            Chart {
                ForEach(points, id: \.start) { bucket in
                    LineMark(x: .value("Start", bucket.start), y: .value("Per session", bucket.costPerSession))
                    PointMark(x: .value("Start", bucket.start), y: .value("Per session", bucket.costPerSession))
                        .symbolSize(16)
                }
                markers
            }
            .chartXScale(domain: history.buckets.map(\.start))
            .chartXAxis { xAxis }
            .chartYAxis {
                AxisMarks { value in
                    AxisGridLine()
                    AxisValueLabel { Text(AgentAnalyticsFormat.cost(value.as(Double.self) ?? 0)) }
                }
            }
            .frame(minHeight: 140, maxHeight: 140)
            .accessibilityElement(children: .ignore)
            .accessibilityLabel("Cost per session by \(by.rawValue)")
        }
        .padding(Spacing.medium)
        .frame(maxWidth: .infinity, alignment: .leading)
        .card()
    }

    // MARK: - Shared chart parts

    /// A numbered rule at each tuning change's bucket.
    @ChartContentBuilder private var markers: some ChartContent {
        ForEach(Array(history.markers.enumerated()), id: \.offset) { index, marker in
            if let start = AgentAnalyticsHistoryView.bucketStart(of: marker, in: history) {
                RuleMark(x: .value("Start", start))
                    .foregroundStyle(.secondary)
                    .lineStyle(StrokeStyle(lineWidth: 1, dash: [3, 3]))
                    .annotation(position: .top, spacing: Spacing.tight) {
                        Text("\(index + 1)").font(.caption2.weight(.semibold)).foregroundStyle(.secondary)
                    }
            }
        }
    }

    private var xAxis: some AxisContent {
        let starts = history.buckets.map(\.start)
        let step = max(1, starts.count / 6)
        let shownStarts = Set(starts.enumerated().filter { $0.offset.isMultiple(of: step) }.map(\.element))
        // A categorical axis ignores `values:`, so every sixth-or-so label is
        // drawn and the rest stay blank (30 day labels overlap otherwise).
        return AxisMarks { value in
            if let start = value.as(String.self), shownStarts.contains(start) {
                AxisValueLabel { Text(AgentAnalyticsHistoryView.bucketLabel(start, by: by)) }
            }
        }
    }

    // MARK: - Tuning

    private var tuningCard: some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            cardTitle("Did the tuning help?")
            Text("Each change to CLAUDE.md, rules, skills or an accepted coach edit is a marker on both charts. "
                + "Cost per session in the 7 days before and after it:")
                .font(.caption).foregroundStyle(.secondary)
            if history.markers.isEmpty {
                Text("No changes in this range.").font(.callout).foregroundStyle(.secondary)
            } else {
                tuningTable
            }
            Text("A change with fewer than 5 sessions on either side says “too early to tell”.")
                .font(.caption).foregroundStyle(.secondary)
        }
        .padding(Spacing.medium)
        .frame(maxWidth: .infinity, alignment: .leading)
        .card()
    }

    private var tuningTable: some View {
        Grid(alignment: .leading, horizontalSpacing: Spacing.medium, verticalSpacing: Spacing.compact) {
            GridRow {
                ForEach(["", "When", "Change", "Before", "After", "Effect"], id: \.self) { head in
                    Text(head).font(.caption.weight(.semibold)).foregroundStyle(.secondary)
                }
            }
            Divider().gridCellUnsizedAxes(.horizontal)
            ForEach(Array(history.markers.enumerated()), id: \.offset) { index, marker in
                GridRow {
                    Text("\(index + 1)").foregroundStyle(.secondary)
                    Text(AgentAnalyticsHistoryView.markerDate(marker))
                    Text(marker.label).lineLimit(2)
                    Text(AgentAnalyticsHistoryView.side(marker.before)).monospacedDigit()
                    Text(AgentAnalyticsHistoryView.side(marker.after)).monospacedDigit()
                    Text(AgentAnalyticsHistoryView.effect(marker))
                        .foregroundStyle(AgentAnalyticsHistoryView.effectTone(marker))
                }
                .font(.callout)
            }
        }
    }

    private func cardTitle(_ text: String) -> some View {
        Text(text).font(.subheadline.weight(.semibold)).accessibilityAddTraits(.isHeader)
    }
}

// MARK: - Presentation

extension AgentAnalyticsHistoryView {
    /// A spend type of the stacked chart: the four measured agent types,
    /// the unmeasured rest, and Watchtower's own AI.
    enum Kind: String, CaseIterable, Hashable {
        case work, instructions, tooling, output, notMeasured, ownAI

        var title: String {
            switch self {
            case .work: "Work"
            case .instructions: "Instructions"
            case .tooling: "Tooling"
            case .output: "Output"
            case .notMeasured: "Not measured"
            case .ownAI: "Watchtower's own AI"
            }
        }

        var color: Color {
            switch self {
            case .notMeasured: AgentAnalyticsPalette.color(forCategory: "not_measured")
            case .ownAI: AgentAnalyticsPalette.color(forCategory: "watchtower")
            default: AgentAnalyticsPalette.color(forCategory: rawValue)
            }
        }

        /// The bucket's dollars of this type.
        func amount(_ bucket: AgentHistoryBucket) -> Double {
            switch self {
            case .work: bucket.cost.work
            case .instructions: bucket.cost.instructions
            case .tooling: bucket.cost.tooling
            case .output: bucket.cost.output
            case .notMeasured: bucket.cost.notMeasured
            case .ownAI: bucket.ownAIUSD ?? 0
            }
        }

        static let agentKinds: [Self] = [.work, .instructions, .tooling, .output, .notMeasured]
    }

    struct LegendItem: Equatable {
        let kind: Kind
        let isEnabled: Bool
        let help: String?
    }

    struct Tiles: Equatable {
        let agents: String
        let ownAI: String
        /// "12% of all AI spend" under the own-AI figure.
        let ownAIShare: String?
        let average: String
        let workShare: String
    }

    /// The legend's toggles: "Not measured" only when the range has some;
    /// Watchtower's own AI is off for one workbench (D12: it is global).
    static func legend(_ history: AgentHistory, oneWorkbench: Bool) -> [LegendItem] {
        Kind.allCases.compactMap { kind in
            switch kind {
            case .notMeasured:
                let total = history.buckets.reduce(0) { $0 + $1.cost.notMeasured }
                return total > 0 ? LegendItem(kind: kind, isEnabled: true, help: nil) : nil
            case .ownAI:
                if oneWorkbench { return LegendItem(kind: kind, isEnabled: false, help: "only for all workbenches") }
                return LegendItem(kind: kind, isEnabled: history.totals.ownAIUSD != nil, help: nil)
            default:
                return LegendItem(kind: kind, isEnabled: true, help: nil)
            }
        }
    }

    /// The tallest stacked bar of the shown types; 0 when nothing shows.
    static func yMax(_ history: AgentHistory, shown: Set<Kind>) -> Double {
        history.buckets.map { bucket in shown.reduce(0) { $0 + $1.amount(bucket) } }.max() ?? 0
    }

    /// The tiles for the shown types. Hidden types count as zero; a range
    /// whose sessions all lack a price says so instead of "$0.00"
    /// (`AgentAnalyticsSpendView.priceUnknown`); no figure divides by zero.
    static func tiles(
        _ history: AgentHistory, shown: Set<Kind>, by: AgentAnalyticsHistoryCenter.Bucket, oneWorkbench: Bool = false
    ) -> Tiles {
        let agents = history.buckets.reduce(0) { sum, bucket in
            sum + Kind.agentKinds.filter(shown.contains).reduce(0) { $0 + $1.amount(bucket) }
        }
        let work = shown.contains(.work) ? history.buckets.reduce(0) { $0 + $1.cost.work } : 0
        let ownAvailable = !oneWorkbench && history.totals.ownAIUSD != nil && shown.contains(.ownAI)
        let own = ownAvailable ? history.buckets.reduce(0) { $0 + ($1.ownAIUSD ?? 0) } : nil
        let unpriced = isUnpriced(history)
        let count = Double(history.buckets.count)
        let average = unpriced ? "—" : money(count > 0 ? (agents + (own ?? 0)) / count : 0)
        let ownShare = own.flatMap { own in
            own > 0 && !unpriced ? "\(AgentAnalyticsFormat.share(own / (agents + own))) of all AI spend" : nil
        }
        return Tiles(
            agents: unpriced ? AgentAnalyticsSpendView.priceUnknown : money(agents),
            ownAI: own.map(money) ?? "—",
            ownAIShare: ownShare,
            average: average,
            workShare: unpriced ? "—" : AgentAnalyticsFormat.percent(work, of: agents)
        )
    }

    /// The range had agent sessions yet none of their spend has a price:
    /// the CLI writes $0 for a model with no price. (The history carries no
    /// tokens, so a session counted at $0 stands for them.)
    static func isUnpriced(_ history: AgentHistory) -> Bool {
        let sessions = history.buckets.reduce(0) { $0 + $1.sessions }
        let cost = history.buckets.reduce(0) { sum, bucket in
            sum + Kind.agentKinds.reduce(0) { $0 + $1.amount(bucket) }
        }
        return sessions > 0 && cost <= 0
    }

    /// Nothing at all in the range: no spend, no sessions, no markers.
    static func isEmpty(_ history: AgentHistory) -> Bool {
        history.markers.isEmpty && history.buckets.allSatisfy { bucket in
            bucket.sessions == 0 && Kind.allCases.allSatisfy { $0.amount(bucket) == 0 }
        }
    }

    /// The cost-per-session line's points: buckets with sessions and a
    /// price; the rest leave a gap, never a $0 dip.
    static func perSessionPoints(_ history: AgentHistory) -> [AgentHistoryBucket] {
        history.buckets.filter { bucket in
            bucket.sessions > 0 && Kind.agentKinds.reduce(0) { $0 + $1.amount(bucket) } > 0
        }
    }

    /// "▼ 25% per session", "▲ 10% per session", or "too early to tell (3
    /// sessions after)" when either side has under 5 sessions.
    static func effect(_ marker: AgentHistoryMarker) -> String {
        guard let pct = marker.effectPct else {
            let after = marker.after.sessions < 5
            let count = after ? marker.after.sessions : marker.before.sessions
            return "too early to tell (\(count) \(count == 1 ? "session" : "sessions") \(after ? "after" : "before"))"
        }
        let rounded = Int(abs(pct).rounded())
        if rounded == 0 { return "no change per session" }
        return "\(pct < 0 ? "▼" : "▲") \(rounded)% per session"
    }

    static func effectTone(_ marker: AgentHistoryMarker) -> Color {
        guard let pct = marker.effectPct, Int(abs(pct).rounded()) > 0 else { return .secondary }
        return pct < 0 ? Tone.success : Tone.warning
    }

    /// One side's median cost per session; "—" with no sessions, and no
    /// "$0.00" for sessions with no price.
    static func side(_ side: AgentHistorySide) -> String {
        guard side.sessions > 0 else { return "—" }
        return side.medianCost > 0 ? AgentAnalyticsFormat.cost(side.medianCost) : AgentAnalyticsFormat.noPrice
    }

    /// The bucket a marker falls in: the last one starting on or before its
    /// local day (`at` carries the daemon's own offset).
    static func bucketStart(of marker: AgentHistoryMarker, in history: AgentHistory) -> String? {
        let day = String(marker.at.prefix(10))
        return history.buckets.last { $0.start <= day }?.start
    }

    /// "Dec 6" for a marker.
    static func markerDate(_ marker: AgentHistoryMarker) -> String {
        bucketLabel(String(marker.at.prefix(10)), by: .day)
    }

    /// "Nov 17 – Dec 16".
    static func range(_ history: AgentHistory) -> String {
        "\(bucketLabel(history.from, by: .day)) – \(bucketLabel(history.to, by: .day))"
    }

    /// An axis label: "Dec 1" for a day or a week, "Dec 26" (month and year)
    /// for a month.
    static func bucketLabel(_ start: String, by: AgentAnalyticsHistoryCenter.Bucket) -> String {
        guard let date = dayFormatter.date(from: start) else { return start }
        return by == .month
            ? date.formatted(.dateTime.month(.abbreviated).year(.twoDigits))
            : date.formatted(.dateTime.month(.abbreviated).day())
    }

    private static let dayFormatter: DateFormatter = {
        let formatter = DateFormatter()
        formatter.locale = Locale(identifier: "en_US_POSIX")
        formatter.dateFormat = "yyyy-MM-dd"
        return formatter
    }()

    /// A tile's dollars: "$0" for none, cents otherwise.
    private static func money(_ usd: Double) -> String {
        usd > 0 ? AgentAnalyticsFormat.cost(usd) : "$0"
    }
}
