import Charts
import SwiftUI
import WatchtowerCore

/// Two cards side by side: "Where the money goes" (a donut of the period's
/// cost by category, adding up to the Cost tile) and "Cache written again"
/// (columns by cache-write reason). A period with no spend shows one empty
/// state instead (spec §6, D15, D18). A period whose calls all came from a
/// model with no price shows its tokens and "price unknown for this model",
/// never a free-looking $0.00 or the no-spend state.
struct AgentAnalyticsSpendView: View {
    let spend: AgentSpend
    /// The Cost tile's figure, drawn in the donut's middle.
    let totalCost: Double
    /// The period's tokens when its cost is $0 only because the model has
    /// no price (`unpricedTokens(_:)`); nil for a priced period.
    var unpricedTokens: Int64?

    static let priceUnknown = "Price unknown for this model"

    /// The period's tokens when it has tokens but a $0 cost and calls of a
    /// model without a price (`cost_estimated_calls`); nil otherwise.
    static func unpricedTokens(_ totals: AgentReportTotals) -> Int64? {
        let tokens = totals.tokens
        let sum = tokens.input + tokens.output + tokens.cacheRead + tokens.cacheWrite5m + tokens.cacheWrite1h
        guard AgentAnalyticsFormat.isUnpriced(cost: totals.costUSD, tokens: sum), totals.costEstimatedCalls > 0
        else { return nil }
        return sum
    }

    /// Whether the cache columns read in tokens: their writes cost $0 but
    /// carry tokens (`AgentAnalyticsFormat.isUnpriced`).
    static func cacheByTokens(_ columns: [Column]) -> Bool {
        AgentAnalyticsFormat.isUnpriced(cost: columns.reduce(0) { $0 + $1.usd },
                                        tokens: columns.reduce(0) { $0 + $1.tokens })
    }

    /// One sector of the donut.
    struct Slice: Equatable {
        let key: String
        let label: String
        let usd: Double
    }

    /// One cache-write column.
    struct Column: Equatable {
        let reason: String
        let label: String
        let writes: Int
        let tokens: Int64
        let usd: Double
    }

    /// The donut's order (the mockup's legend): Work, Output, Instructions,
    /// Tooling, then "Not measured" only when above zero (D15).
    static func slices(_ categories: AgentSpendCategories) -> [Slice] {
        var slices = [
            Slice(key: "work", label: "Work", usd: categories.work),
            Slice(key: "output", label: "Output", usd: categories.output),
            Slice(key: "instructions", label: "Instructions", usd: categories.instructions),
            Slice(key: "tooling", label: "Tooling", usd: categories.tooling)
        ]
        if categories.notMeasured > 0 {
            slices.append(Slice(key: "not_measured", label: "Not measured", usd: categories.notMeasured))
        }
        return slices
    }

    /// The reasons in the spec's rule order, with their labels.
    static let reasons: [(key: String, label: String)] = [
        ("session_start", "Session start"), ("subagent_start", "Subagent start"),
        ("after_compaction", "After compaction"), ("pause_1h", "Pause over 1 h"),
        ("pause_5m", "Pause over 5 min"), ("new_content", "New content"), ("prefix_changed", "Prefix changed")
    ]

    /// The reasons with a write, in the spec's order (an unknown reason from
    /// a newer CLI last, as sent); "Prefix changed" therefore only when
    /// above zero (D18).
    static func columns(_ rows: [AgentCacheWriteRow]) -> [Column] {
        let rank = Dictionary(uniqueKeysWithValues: reasons.enumerated().map { ($1.key, $0) })
        let label = Dictionary(uniqueKeysWithValues: reasons.map { ($0.key, $0.label) })
        let order = { (item: (offset: Int, element: AgentCacheWriteRow)) in
            (rank[item.element.reason] ?? reasons.count, item.offset)
        }
        return rows.enumerated()
            .filter { $0.element.writes > 0 }
            .sorted { order($0) < order($1) }
            .map { item in
                Column(reason: item.element.reason, label: label[item.element.reason] ?? item.element.reason,
                       writes: item.element.writes, tokens: item.element.tokens, usd: item.element.costUSD)
            }
    }

    /// A column's hover line: "9,820 writes · 1.2M tokens".
    static func tooltip(_ column: Column) -> String {
        "\(column.writes.formatted()) \(column.writes == 1 ? "write" : "writes") · "
            + "\(AgentAnalyticsFormat.tokens(column.tokens)) tokens"
    }

    /// Nothing was spent in the period.
    static func isEmpty(_ spend: AgentSpend) -> Bool {
        slices(spend.categories).allSatisfy { $0.usd <= 0 } && columns(spend.cacheWrites).isEmpty
    }

    static let emptyCopy = EmptyStateCopy(
        icon: "chart.pie", title: "No spend in this period",
        landsHere: "Where the money goes shows once an agent session in this folder costs something.",
        feature: nil, primaryAction: nil
    )

    var body: some View {
        if unpricedTokens == nil, Self.isEmpty(spend) {
            FeatureEmptyState(copy: Self.emptyCopy, readiness: nil, syncLine: nil, turnOnError: nil,
                              isTurningOn: false) { _ in }
                .controlSize(.small)
                .padding(Spacing.medium)
                .frame(maxWidth: .infinity)
                .card()
        } else {
            // Side by side when the pane is wide enough, stacked otherwise,
            // so the 180 pt donut never clips.
            ViewThatFits(in: .horizontal) {
                HStack(alignment: .top, spacing: Spacing.cozy) {
                    moneyCard
                    cacheCard
                }
                VStack(alignment: .leading, spacing: Spacing.cozy) {
                    moneyCard
                    cacheCard
                }
            }
        }
    }

    private var moneyCard: some View {
        let slices = Self.slices(spend.categories)
        let sum = slices.reduce(0) { $0 + $1.usd }
        return VStack(alignment: .leading, spacing: Spacing.regular) {
            title("Where the money goes")
            if let tokens = unpricedTokens {
                AgentSpendDonut(slices: [], total: "\(AgentAnalyticsFormat.tokens(tokens)) tokens")
                Text(Self.priceUnknown)
                    .font(.caption).foregroundStyle(.secondary)
            } else {
                pricedSplit(slices, sum: sum)
                Text("Adds up to the Cost tile. Work = code, tool results, your turns.")
                    .font(.caption).foregroundStyle(.secondary)
            }
        }
        .padding(Spacing.medium)
        .frame(maxWidth: .infinity, alignment: .leading)
        .card()
    }

    private func pricedSplit(_ slices: [Slice], sum: Double) -> some View {
        HStack(spacing: Spacing.large) {
            AgentSpendDonut(slices: slices, total: AgentAnalyticsFormat.cost(totalCost))
            VStack(alignment: .leading, spacing: Spacing.compact) {
                ForEach(slices, id: \.key) { slice in
                    HStack(spacing: Spacing.compact) {
                        RoundedRectangle(cornerRadius: Radius.mark)
                            .fill(AgentAnalyticsPalette.color(forCategory: slice.key))
                            .frame(width: 10, height: 10)
                            .accessibilityHidden(true)
                        Text(slice.label).lineLimit(1)
                        Spacer(minLength: Spacing.regular)
                        Text("\(AgentAnalyticsFormat.cost(slice.usd)) · "
                            + AgentAnalyticsFormat.share(sum > 0 ? slice.usd / sum : 0))
                            .foregroundStyle(.secondary)
                            .monospacedDigit()
                    }
                    .accessibilityElement(children: .combine)
                }
            }
            .font(.callout)
        }
    }

    private var cacheCard: some View {
        let columns = Self.columns(spend.cacheWrites)
        // The cache rows themselves decide: a priced period can still have
        // its every cache write from a model with no price.
        let byTokens = Self.cacheByTokens(columns)
        return VStack(alignment: .leading, spacing: Spacing.regular) {
            title(byTokens || unpricedTokens != nil ? "Cache written again"
                : "Cache written again · \(AgentAnalyticsFormat.cost(columns.reduce(0) { $0 + $1.usd }))")
            if columns.isEmpty {
                Text("No cache writes in this period.").font(.callout).foregroundStyle(.secondary)
            } else {
                AgentCacheWriteColumns(columns: columns, byTokens: byTokens)
            }
        }
        .padding(Spacing.medium)
        .frame(maxWidth: .infinity, alignment: .leading)
        .card()
    }

    private func title(_ text: String) -> some View {
        Text(text).font(.subheadline.weight(.semibold)).accessibilityAddTraits(.isHeader)
    }
}

/// The cost donut: 180 pt, inner radius 0.62, the total in the middle.
struct AgentSpendDonut: View {
    let slices: [AgentAnalyticsSpendView.Slice]
    let total: String

    var body: some View {
        Group {
            if slices.isEmpty {
                // No dollar split (a model without a price): a plain ring.
                Circle().strokeBorder(.quaternary, lineWidth: 34)
            } else {
                Chart(slices, id: \.key) { slice in
                    SectorMark(angle: .value("Cost", slice.usd), innerRadius: .ratio(0.62), angularInset: 1)
                        .foregroundStyle(AgentAnalyticsPalette.color(forCategory: slice.key))
                }
                .chartLegend(.hidden)
            }
        }
        .frame(width: 180, height: 180)
        .overlay {
            Text(total).font(.title3.weight(.semibold).monospacedDigit())
        }
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(slices.isEmpty ? total
            : slices.map { "\($0.label) \(AgentAnalyticsFormat.cost($0.usd))" }.joined(separator: ", "))
    }
}

/// The cache-write columns by cost (by tokens for a model without a
/// price); the caption under them gives the hovered column's count of
/// writes and tokens.
struct AgentCacheWriteColumns: View {
    let columns: [AgentAnalyticsSpendView.Column]
    /// Plot and label tokens instead of dollars: the writes have no price.
    var byTokens = false
    @State private var hovered: String?

    static let hoverHint = "Hover a column for the count of writes."

    /// "Pause over 5 min" as two lines under its column, so neighbours
    /// never run into each other.
    static func axisLabel(_ label: String) -> String {
        guard let space = label.firstIndex(of: " ") else { return label }
        return label.replacingCharacters(in: space...space, with: "\n")
    }

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            chart
            Text(caption).font(.caption).foregroundStyle(.secondary).monospacedDigit()
        }
    }

    private func amount(_ column: AgentAnalyticsSpendView.Column) -> Double {
        byTokens ? Double(column.tokens) : column.usd
    }

    /// The column's own writes have no price (`AgentAnalyticsFormat.isUnpriced`).
    private static func isUnpriced(_ column: AgentAnalyticsSpendView.Column) -> Bool {
        AgentAnalyticsFormat.isUnpriced(cost: column.usd, tokens: column.tokens)
    }

    /// The figure over a column: its tokens or its cost; in a dollar chart a
    /// column with no price of its own says its tokens, never "$0.00".
    func label(_ column: AgentAnalyticsSpendView.Column) -> String {
        if byTokens { return AgentAnalyticsFormat.tokens(column.tokens) }
        if Self.isUnpriced(column) { return "\(AgentAnalyticsFormat.tokens(column.tokens)) tokens" }
        return AgentAnalyticsFormat.cost(column.usd)
    }

    private var caption: String {
        guard let column = columns.first(where: { $0.label == hovered }) else { return Self.hoverHint }
        return "\(column.label): \(AgentAnalyticsSpendView.tooltip(column))"
    }

    private var chart: some View {
        Chart(columns, id: \.reason) { column in
            BarMark(x: .value("Reason", column.label), y: .value(byTokens ? "Tokens" : "Cost", amount(column)))
                .foregroundStyle(AgentAnalyticsPalette.color(forCacheReason: column.reason))
                .cornerRadius(Radius.mark)
                .opacity(hovered == nil || hovered == column.label ? 1 : 0.6)
                .annotation(position: .top, spacing: Spacing.tight) {
                    Text(label(column))
                        .font(.caption2.monospacedDigit())
                        .foregroundStyle(.secondary)
                }
        }
        .chartYAxis(.hidden)
        .chartXAxis {
            AxisMarks { value in
                AxisValueLabel(centered: true, multiLabelAlignment: .center) {
                    Text(Self.axisLabel(value.as(String.self) ?? ""))
                        .multilineTextAlignment(.center)
                        .lineLimit(2)
                }
            }
        }
        .chartOverlay { proxy in
            GeometryReader { geometry in
                Rectangle()
                    .fill(.clear)
                    .contentShape(Rectangle())
                    .onContinuousHover { phase in
                        switch phase {
                        case let .active(point):
                            // The pointer is in the overlay's space; the chart
                            // reads x in its plot area's.
                            let origin = proxy.plotFrame.map { geometry[$0].origin.x } ?? 0
                            hovered = proxy.value(atX: point.x - origin, as: String.self)
                        case .ended:
                            hovered = nil
                        }
                    }
            }
        }
        .frame(minWidth: 320, minHeight: 150, maxHeight: 150)
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(accessibilitySummary)
    }

    /// "New content $1.50, 40 writes · 120.0k tokens"; no dollars by tokens
    /// or for a column with no price of its own.
    var accessibilitySummary: String {
        columns
            .map { column in
                let head = byTokens || Self.isUnpriced(column) ? column.label
                    : "\(column.label) \(AgentAnalyticsFormat.cost(column.usd))"
                return "\(head), " + AgentAnalyticsSpendView.tooltip(column)
            }
            .joined(separator: "; ")
    }
}
