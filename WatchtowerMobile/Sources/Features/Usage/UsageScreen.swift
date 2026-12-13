import SwiftUI
import WatchtowerKit

/// The Usage screen (iPhone usage mockup §3), pushed from the Apps tile and from the Inbox's usage line: a card per
/// provider plan with its limits, the tower's AI spend for today, 7 or 30 days, and where the numbers come from.
/// Read-only: pull-to-refresh fetches the relay's records and sends nothing to the Mac. Every word comes from the Kit's
/// `UsagePresentation`; the screen draws by the data and never by a provider's name.
struct UsageScreen: View {
    @Environment(AppEnvironment.self) private var env
    /// The spend period on screen: "today", "7d" or "30d".
    @State private var period: String

    init(period: String = "today") {
        _period = State(initialValue: period)
    }

    static let periods: [(id: String, title: String)] = [("today", "Today"), ("7d", "7 days"), ("30d", "30 days")]

    var body: some View {
        TimelineView(.periodic(from: .now, by: 30)) { context in
            content(env.usageReplica.snapshot, env.usageContext(now: context.date))
        }
        .navigationTitle("Usage")
        .navigationBarTitleDisplayMode(.inline)
        // The replica is live: a pull only gives the observation a turn; the phone never asks the Mac to refresh (D3).
        // A pull fetches what the relay holds; nothing goes to the Mac.
        .refreshable { await env.refresh(.pull) }
    }

    @ViewBuilder
    private func content(_ usage: UsageSnapshot?, _ context: UsageContext) -> some View {
        if let usage, !context.policyOff {
            List {
                plansSection(usage, context)
                spendSection(usage, context)
                Section {
                    EmptyView()
                } footer: {
                    Text("From \(TowerText.name(hubName)) · updated \(LastSeen.phrase(usage.generatedAt, now: context.now))")
                        .accessibilityIdentifier("usage.footer")
                }
            }
            .listStyle(.insetGrouped)
        } else {
            // No record yet, or the organization's policy: the tile's own words.
            ContentUnavailableView(UsagePresentation.tileSubtitle(nil, context).text, systemImage: "gauge.with.dots.needle.33percent")
        }
    }

    private var hubName: String {
        env.activeSession.hubName ?? env.workbenchReplica.snapshot.heartbeat?.macName ?? ""
    }

    // MARK: - Plan limits

    @ViewBuilder
    private func plansSection(_ usage: UsageSnapshot, _ context: UsageContext) -> some View {
        if let notice = UsagePresentation.plansNotice(usage) {
            Section("Plan limits") {
                Text(notice).font(TypeScale.meta).foregroundStyle(.secondary)
            }
        } else {
            ForEach(Array(usage.plans.enumerated()), id: \.offset) { index, plan in
                Section {
                    planCard(plan, UsagePresentation.providerCard(plan, context))
                } header: {
                    if index == 0 { Text("Plan limits") }
                }
            }
        }
    }

    @ViewBuilder
    private func planCard(_ plan: UsageSnapshot.Plan, _ card: UsageProviderCard) -> some View {
        HStack(alignment: .firstTextBaseline) {
            Text(card.title).font(TypeScale.rowEmphasis)
            Spacer(minLength: Spacing.regular)
            // With limits on screen the status is short ("as of 14:05") and stands where the plan's name does.
            if let right = card.rows.isEmpty ? card.planLine : card.statusLine ?? card.planLine {
                Text(right).font(TypeScale.meta).foregroundStyle(.secondary)
            }
        }
        if card.rows.isEmpty, let status = card.statusLine {
            Text(status).font(TypeScale.meta).foregroundStyle(.secondary)
        }
        // The card's rows are the plan's limits, in order: a provider that marks its telling windows as primary
        // draws the others smaller and dimmed (the mockup's "Week · Opus").
        let marksPrimary = plan.limits.contains(where: \.primary)
        ForEach(Array(card.rows.enumerated()), id: \.offset) { index, row in
            let secondary = marksPrimary && plan.limits.indices.contains(index) && !plan.limits[index].primary
            limitRow(row, secondary: secondary)
        }
        if let more = card.moreLine {
            Text(more).font(TypeScale.meta).foregroundStyle(.secondary)
        }
    }

    private func limitRow(_ row: UsageLimitRow, secondary: Bool) -> some View {
        VStack(alignment: .leading, spacing: Spacing.tight) {
            HStack {
                Text(row.label)
                Spacer(minLength: Spacing.regular)
                Text("\(row.percent)%").fontWeight(.semibold).monospacedDigit()
            }
            .font(secondary ? TypeScale.meta : TypeScale.rowTitle)
            ProgressView(value: Double(min(max(row.percent, 0), 100)), total: 100)
                .tint(Self.barTone(row.tone).color)
            if let reset = row.resetText {
                Text(reset).font(TypeScale.meta).foregroundStyle(.secondary)
            }
        }
        .opacity(secondary ? PhoneOpacity.dimmed : 1)
        .accessibilityElement(children: .combine)
    }

    /// A bar's colour: the accent while all is well (the mockup's blue), else the limit's tone.
    static func barTone(_ tone: UsageTone) -> PhoneTone {
        tone == .normal ? .accent : PhoneTone.usage(tone)
    }

    // MARK: - Spend

    @ViewBuilder
    private func spendSection(_ usage: UsageSnapshot, _ context: UsageContext) -> some View {
        Section("AI spend on this tower") {
            if let notice = UsagePresentation.spendNotice(usage) {
                Text(notice).font(TypeScale.meta).foregroundStyle(.secondary)
            } else {
                Picker("Period", selection: $period) {
                    ForEach(Self.periods, id: \.id) { Text($0.title).tag($0.id) }
                }
                .pickerStyle(.segmented)
                .accessibilityIdentifier("usage.period")
                if let card = UsagePresentation.spendCard(usage, period: period, context) {
                    VStack(alignment: .leading, spacing: Spacing.tight) {
                        Text(card.total)
                            .font(.title.weight(.semibold))
                            .monospacedDigit()
                            .accessibilityIdentifier("usage.total")
                        Text(card.meta).font(TypeScale.meta).foregroundStyle(.secondary)
                        if let since = card.countedSince {
                            Text(since).font(TypeScale.meta).foregroundStyle(.secondary)
                        }
                    }
                    ForEach(card.rows, id: \.label) { row in
                        LabeledContent(row.label, value: row.value)
                            .font(TypeScale.rowTitle)
                            .monospacedDigit()
                    }
                } else {
                    Text("—").font(TypeScale.meta).foregroundStyle(.secondary)
                }
            }
        }
    }
}
