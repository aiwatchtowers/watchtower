import Charts
import SwiftUI
import WatchtowerCore

/// "What Watchtower itself costs": this workbench's part (its tools in
/// sessions and the brief, hooks and skills) with its share of the
/// workbench's spend and that share over 8 weeks, then Watchtower's own AI
/// on a separate line. The own AI is global and never part of this
/// workbench's numbers (D12); the ledger it is read from keeps 89 days, so
/// its line says from when.
struct AgentAnalyticsWatchtowerCostView: View {
    let watchtower: AgentWatchtowerCost
    /// The workbench's period has tokens but no price
    /// (`AgentAnalyticsSpendView.unpricedTokens(_:)`): its part reads
    /// "Price unknown for this model", never "$0.00" and "0%".
    var unpriced = false

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            Text("What Watchtower itself costs").font(.subheadline.weight(.semibold)).accessibilityAddTraits(.isHeader)
            HStack(alignment: .center, spacing: Spacing.wide) {
                if unpriced {
                    Text(AgentAnalyticsSpendView.priceUnknown).font(.callout).foregroundStyle(.secondary)
                } else {
                    VStack(alignment: .leading, spacing: Spacing.tight) {
                        Text(AgentAnalyticsFormat.cost(watchtower.toolsUSD + watchtower.briefUSD))
                            .font(.title2.weight(.semibold).monospacedDigit())
                        Text("\(AgentAnalyticsFormat.share(watchtower.share)) of this workbench's spend")
                            .font(.caption).foregroundStyle(.secondary)
                    }
                    .accessibilityElement(children: .combine)
                }
                if !watchtower.weeklyShare.isEmpty {
                    VStack(alignment: .leading, spacing: Spacing.tight) {
                        AgentWatchtowerShareLine(weeks: watchtower.weeklyShare)
                        Text("Share over the last 8 weeks").font(.caption).foregroundStyle(.secondary)
                    }
                    .frame(maxWidth: .infinity)
                } else {
                    Spacer(minLength: 0)
                }
                if !unpriced {
                    Grid(alignment: .leading, horizontalSpacing: Spacing.regular, verticalSpacing: Spacing.small) {
                        part("Workbench tools in sessions", watchtower.toolsUSD)
                        part("Brief, hooks, skills", watchtower.briefUSD)
                    }
                    .font(.caption)
                }
            }
            Text(Self.ownAILine(watchtower.ownAI))
                .font(.caption)
                .foregroundStyle(.secondary)
                .help("Watchtower's own AI calls (digests, inbox, …) over every workbench; "
                    + "never added to this workbench's cost.")
        }
        .padding(Spacing.medium)
        .frame(maxWidth: .infinity, alignment: .leading)
        .card()
    }

    private func part(_ label: String, _ usd: Double) -> some View {
        GridRow {
            Text(label).foregroundStyle(.secondary)
            Text(AgentAnalyticsFormat.cost(usd)).monospacedDigit().gridColumnAlignment(.trailing)
        }
    }

    /// "All of Watchtower: $1.25 · 7% of all AI spend · since Oct 1": the
    /// share is of Watchtower's own plus every agent's (own / (own + agents));
    /// without `since` (an older CLI) the ledger's window instead.
    static func ownAILine(_ ownAI: AgentOwnAICost) -> String {
        "All of Watchtower: \(AgentAnalyticsFormat.cost(ownAI.usd)) · "
            + "\(AgentAnalyticsFormat.share(ownAI.share)) of all AI spend · "
            + (ownAI.since.flatMap(sinceLabel).map { "since \($0)" } ?? "over the last 89 days")
    }

    /// "Oct 1" from the report's local `YYYY-MM-DD`; nil when unreadable.
    static func sinceLabel(_ raw: String) -> String? {
        sinceParser.date(from: raw).map { sincePrinter.string(from: $0) }
    }

    private static let sinceParser = utcFormatter("yyyy-MM-dd")
    private static let sincePrinter = utcFormatter("MMM d")

    /// Both ends in UTC, so the date reads back as the day the report named.
    private static func utcFormatter(_ format: String) -> DateFormatter {
        let formatter = DateFormatter()
        formatter.locale = Locale(identifier: "en_US_POSIX")
        formatter.timeZone = TimeZone(identifier: "UTC")
        formatter.dateFormat = format
        return formatter
    }
}

/// The 8-week share as a thin line in Watchtower's colour, the last week
/// marked.
struct AgentWatchtowerShareLine: View {
    let weeks: [AgentWeekShare]

    var body: some View {
        Chart(Array(weeks.enumerated()), id: \.offset) { _, week in
            LineMark(x: .value("Week", week.week), y: .value("Share", week.share))
                .foregroundStyle(AgentAnalyticsPalette.color(forCategory: "watchtower"))
                .interpolationMethod(.monotone)
            if week.week == weeks.last?.week {
                PointMark(x: .value("Week", week.week), y: .value("Share", week.share))
                    .foregroundStyle(AgentAnalyticsPalette.color(forCategory: "watchtower"))
                    .annotation(position: .top, spacing: Spacing.tight) {
                        Text(AgentAnalyticsFormat.share(week.share)).font(.caption2.monospacedDigit())
                    }
            }
        }
        .chartXAxis(.hidden)
        .chartYAxis(.hidden)
        .frame(height: 54)
        .accessibilityElement(children: .ignore)
        .accessibilityLabel("Watchtower's share over the last 8 weeks: "
            + weeks.map { AgentAnalyticsFormat.share($0.share) }.joined(separator: ", "))
    }
}
