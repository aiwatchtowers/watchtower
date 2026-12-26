import SwiftUI
import WatchtowerCore

// The pieces the Context, Skills and Trouble blocks share.

/// What a Context, Skills or Trouble block shows.
enum AgentAnalyticsBlockState: Equatable {
    /// No session of the period has the facts the block reads.
    case notMeasured
    /// Measured, and nothing to show.
    case nothingFound
    case measured

    static let notMeasuredLine = "Not measured yet for older sessions — they fill in after the next history scan."

    static func make(factsSessions: Int?, hasFindings: Bool) -> Self {
        guard (factsSessions ?? 0) > 0 else { return .notMeasured }
        return hasFindings ? .measured : .nothingFound
    }
}

/// How much of the period is sessions whose agent's transcript records no
/// baseline parts or skill listing (`AgentSessionCaps.analyticsContext`
/// false: Codex), so the Context and Skills blocks skip them and say so in
/// one caption (U4).
enum AgentAnalyticsUnmeasuredShare: Equatable {
    case none
    case some
    case all

    /// The caption, naming those agents from the capability rows.
    static var notMeasuredLine: String { AgentSessionCaps.contextNotMeasuredCaption() ?? "" }

    static func of(_ sessions: [AgentSessionRow], caps: (AgentKind) -> AgentSessionCaps = AgentSessionCaps.of) -> Self {
        let unmeasured = sessions.filter { row in row.agentKind.map { !caps($0).analyticsContext } ?? false }.count
        if unmeasured == 0 { return .none }
        return unmeasured == sessions.count ? .all : .some
    }
}

/// A titled v2 block as a soft card: its one-sentence lead and content once
/// measured, else one line saying why there is none; `footer` shows in every
/// state (facts that need no new sessions); `accessory` sits at the title's
/// trailing edge (the Context block's Tokens / Cost switch).
struct AgentAnalyticsBlock<Content: View, Footer: View, Accessory: View>: View {
    let title: String
    let lead: String?
    let state: AgentAnalyticsBlockState
    /// Sessions with no context breakdown in the period: with only them the caption replaces
    /// the state; beside measured ones it follows the content.
    let unmeasured: AgentAnalyticsUnmeasuredShare
    let accessory: Accessory
    let content: Content
    let footer: Footer

    init(
        title: String,
        lead: String? = nil,
        state: AgentAnalyticsBlockState,
        unmeasured: AgentAnalyticsUnmeasuredShare = .none,
        @ViewBuilder accessory: () -> Accessory,
        @ViewBuilder content: () -> Content,
        @ViewBuilder footer: () -> Footer
    ) {
        self.title = title
        self.lead = lead
        self.state = state
        self.unmeasured = unmeasured
        self.accessory = accessory()
        self.content = content()
        self.footer = footer()
    }

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            HStack(spacing: Spacing.regular) {
                Text(title)
                    .font(.subheadline.weight(.semibold))
                    .accessibilityAddTraits(.isHeader)
                Spacer(minLength: 0)
                accessory
            }
            if unmeasured != .all { stateContent }
            if unmeasured != .none {
                Text(AgentAnalyticsUnmeasuredShare.notMeasuredLine).font(.caption).foregroundStyle(.secondary)
            }
            footer
        }
        .padding(Spacing.medium)
        .frame(maxWidth: .infinity, alignment: .leading)
        .card()
    }

    @ViewBuilder private var stateContent: some View {
        switch state {
        case .notMeasured:
            Text(AgentAnalyticsBlockState.notMeasuredLine).font(.callout).foregroundStyle(.secondary)
        case .nothingFound:
            Text("Nothing to fix here").font(.callout).foregroundStyle(.secondary)
        case .measured:
            if let lead, !lead.isEmpty {
                Text(lead).font(.callout).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
            }
            content
        }
    }
}

extension AgentAnalyticsBlock where Accessory == EmptyView {
    init(
        title: String,
        lead: String? = nil,
        state: AgentAnalyticsBlockState,
        unmeasured: AgentAnalyticsUnmeasuredShare = .none,
        @ViewBuilder content: () -> Content,
        @ViewBuilder footer: () -> Footer
    ) {
        self.init(title: title, lead: lead, state: state, unmeasured: unmeasured, accessory: { EmptyView() },
                  content: content, footer: footer)
    }
}

extension AgentAnalyticsBlock where Footer == EmptyView, Accessory == EmptyView {
    init(
        title: String,
        lead: String? = nil,
        state: AgentAnalyticsBlockState,
        unmeasured: AgentAnalyticsUnmeasuredShare = .none,
        @ViewBuilder content: () -> Content
    ) {
        self.init(title: title, lead: lead, state: state, unmeasured: unmeasured, content: content) { EmptyView() }
    }
}

/// A session's short id as a link to its analytics.
struct AgentSessionLink: View {
    let uuid: String
    let actions: AgentAnalyticsActions

    var body: some View {
        Button(String(uuid.prefix(8))) { actions.openSession(uuid) }
            .buttonStyle(.link)
            .font(.callout.monospaced())
            .help("Show this session's analytics")
            .accessibilityLabel("Session \(uuid.prefix(8))")
    }
}

/// A baseline part ready to draw: name, key (for its colour), tokens, share
/// of the tokens, and cost (0 from an older CLI).
struct AgentBaselinePart: Equatable {
    let key: String
    let label: String
    let tokens: Int64
    let share: Double
    var costUSD: Double = 0

    /// Keeps the `keep` largest parts in the block's unit (cost first,
    /// ties by tokens, in Cost mode, like the growth rows) and folds the
    /// rest into one "N more" row.
    static func fold(
        _ parts: [AgentPartShare],
        unit: AgentAnalyticsContextView.Unit = .tokens,
        keep: Int = 5
    ) -> [Self] {
        let sorted = parts.sorted { lhs, rhs in
            if unit == .cost, (lhs.costUSD ?? 0) != (rhs.costUSD ?? 0) {
                return (lhs.costUSD ?? 0) > (rhs.costUSD ?? 0)
            }
            return lhs.tokens > rhs.tokens
        }
        let (shown, rest) = AgentAnalyticsFormat.fold(sorted, keep: keep)
        var rows = shown.map {
            Self(key: $0.part, label: AgentAnalyticsFormat.label(part: $0.part), tokens: $0.tokens, share: $0.share,
                 costUSD: $0.costUSD ?? 0)
        }
        if !rest.isEmpty {
            rows.append(Self(
                key: "", label: "\(rest.count) more", tokens: rest.reduce(0) { $0 + $1.tokens },
                share: rest.reduce(0) { $0 + $1.share }, costUSD: rest.reduce(0) { $0 + ($1.costUSD ?? 0) }
            ))
        }
        return rows
    }
}

/// The session-start baseline: one stacked bar (by tokens) and a
/// two-column legend in the Context block's unit.
struct AgentBaselineBar: View {
    let parts: [AgentBaselinePart]
    var unit: AgentAnalyticsContextView.Unit = .tokens

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            GeometryReader { proxy in
                HStack(spacing: Stroke.hairline) {
                    ForEach(Array(parts.enumerated()), id: \.offset) { _, part in
                        Rectangle()
                            .fill(AgentAnalyticsPalette.color(forPart: part.key))
                            .frame(width: max(proxy.size.width * min(max(share(part), 0), 1) - Stroke.hairline, 0))
                    }
                    Spacer(minLength: 0)
                }
            }
            .frame(height: 10)
            .clipShape(RoundedRectangle(cornerRadius: Radius.mark))
            .accessibilityHidden(true)
            LazyVGrid(
                columns: [GridItem(.flexible(), spacing: Spacing.wide), GridItem(.flexible())],
                alignment: .leading, spacing: Spacing.small
            ) {
                ForEach(Array(parts.enumerated()), id: \.offset) { _, part in
                    HStack(spacing: Spacing.small) {
                        Circle()
                            .fill(AgentAnalyticsPalette.color(forPart: part.key))
                            .frame(width: 8, height: 8)
                            .accessibilityHidden(true)
                        Text(part.label).lineLimit(1)
                        Spacer(minLength: Spacing.regular)
                        Text(legendValue(part))
                            .foregroundStyle(.secondary)
                            .monospacedDigit()
                    }
                }
            }
            .font(.callout)
        }
    }

    /// "28.6k · 36%" in tokens, "$22.00 · 28%" in cost (its share of the
    /// baseline's cost).
    private func legendValue(_ part: AgentBaselinePart) -> String {
        switch unit {
        case .tokens:
            "\(AgentAnalyticsFormat.tokens(part.tokens)) · \(AgentAnalyticsFormat.share(share(part)))"
        case .cost:
            "\(AgentAnalyticsFormat.cost(part.costUSD)) · \(AgentAnalyticsFormat.share(share(part)))"
        }
    }

    /// A part's share in `unit`: the segment's width and the legend's
    /// percent alike (tokens: the report's share; cost: of the baseline's cost).
    func share(_ part: AgentBaselinePart) -> Double {
        switch unit {
        case .tokens:
            return part.share
        case .cost:
            let total = parts.reduce(0) { $0 + $1.costUSD }
            return total > 0 ? part.costUSD / total : 0
        }
    }
}

/// One growth source as a bar row: name, a soft accent bar scaled to the
/// largest source, its amount and share as the Context block's unit shows them.
struct AgentGrowthRowView: View {
    let name: String
    /// The bar's length against `largest`, in the same unit.
    let amount: Double
    let largest: Double
    let value: String
    let share: String
    /// A row with parts under it (Bash) draws a chevron, turned when open.
    enum Chevron { case none, closed, open }
    var chevron = Chevron.none
    /// A part under such a row: its name set in.
    var nested = false

    var body: some View {
        HStack(spacing: Spacing.cozy) {
            HStack(spacing: Spacing.small) {
                if chevron != .none {
                    Image(systemName: "chevron.right")
                        .font(.caption2.weight(.semibold))
                        .rotationEffect(.degrees(chevron == .open ? 90 : 0))
                        .accessibilityHidden(true)
                }
                Text(name).lineLimit(1)
            }
            .padding(.leading, nested ? Spacing.large : 0)
            .frame(width: 190, alignment: .leading)
            GeometryReader { proxy in
                let fraction = largest > 0 ? min(amount / largest, 1) : 0
                ZStack(alignment: .leading) {
                    Capsule().fill(Fill.hover)
                    Capsule().fill(Color.accentColor)
                        .frame(width: max(proxy.size.width * fraction, amount > 0 ? 3 : 0))
                        .opacity(0.8)
                }
            }
            .frame(height: 6)
            .accessibilityHidden(true)
            Text(value).foregroundStyle(.secondary).frame(width: 56, alignment: .trailing)
            Text(share).frame(width: 40, alignment: .trailing)
        }
        .font(.callout.monospacedDigit())
        .accessibilityElement(children: .combine)
    }
}
