import SwiftUI
import WatchtowerCore

/// The overview: header, tiles (with History…), the main thing (the first
/// hint), the Context block, where the money goes and the cache re-writes,
/// the Skills and Trouble blocks, what Watchtower itself costs, the other
/// hints, then the collapsed
/// Time section (where the time went, tasks, sessions, commands, models).
struct AgentAnalyticsOverviewView: View {
    let state: AgentAnalyticsPaneState
    @Binding var period: AgentAnalyticsCenter.Period
    /// The agent filter (#1517); a pane hosted without one shows All.
    var agent: Binding<AgentAnalyticsCenter.Agent> = .constant(.all)
    let actions: AgentAnalyticsActions
    /// The coach sections (nil: a pane hosted without the coach).
    var coach: CoachCenter?
    var workbench: Int64 = 0
    /// An ask link of a proposal: the ask's drawer.
    var openAsk: (Int64) -> Void = { _ in }
    /// A terminal session link of a proposal.
    var openTerminalSession: (Int64) -> Void = { _ in }
    /// A section id to scroll to (`CoachSectionsView.acceptedID`); cleared
    /// once scrolled.
    var scrollRequest: Binding<String?> = .constant(nil)

    static let statisticsID = "statistics"

    var body: some View {
        switch state {
        case .loading:
            ProgressView("Loading analytics…").controlSize(.small)
        case let .failed(error):
            VStack(spacing: Spacing.compact) {
                Label("Could not load analytics", systemImage: "exclamationmark.triangle").font(.headline)
                Text(error).foregroundStyle(.secondary)
                Button("Retry", action: actions.retry).buttonStyle(.kitSecondary)
            }
            .padding(24)
        case let .off(enabling, error):
            offView(enabling: enabling, error: error)
        case let .overview(overview, staleError):
            ScrollViewReader { proxy in
                ScrollView {
                    content(overview, staleError: staleError) {
                        withAnimation(Motion.panel) { proxy.scrollTo(Self.statisticsID, anchor: .top) }
                    }
                    .frame(maxWidth: 900, alignment: .leading)
                    .padding(Spacing.large)
                    .frame(maxWidth: .infinity)
                }
                .onAppear { scroll(proxy) }
                .onChange(of: scrollRequest.wrappedValue) { _, _ in scroll(proxy) }
            }
        }
    }

    private func scroll(_ proxy: ScrollViewProxy) {
        guard let id = scrollRequest.wrappedValue else { return }
        withAnimation(Motion.panel) { proxy.scrollTo(id, anchor: .top) }
        scrollRequest.wrappedValue = nil
    }

    private func offView(enabling: Bool, error: String?) -> some View {
        VStack(spacing: Spacing.cozy) {
            Image(systemName: "chart.bar.xaxis").font(.largeTitle).foregroundStyle(.secondary).accessibilityHidden(true)
            Text("Agent analytics is off").font(.headline)
            Text("Turn it on to see where this folder's agent sessions spend their time and money. "
                + "It reads the history of Claude Code sessions in this folder; no transcript text is kept.")
                .multilineTextAlignment(.center)
                .foregroundStyle(.secondary)
                .frame(maxWidth: 420)
            if enabling {
                ProgressView("Turning on…").controlSize(.small)
            } else {
                Button("Turn On", action: actions.turnOn).buttonStyle(.borderedProminent)
            }
            if let error {
                Text(error).font(.caption).foregroundStyle(.orange)
            }
        }
        .padding(24)
    }

    private func content(
        _ overview: AgentReportOverview, staleError: String?, scrollToStatistics: @escaping () -> Void
    ) -> some View {
        VStack(alignment: .leading, spacing: Spacing.page) {
            if let state = overview.importState, let line = AgentAnalyticsFormat.importLine(state) {
                if AgentAnalyticsFormat.isImportWarning(state) {
                    Label(line, systemImage: "exclamationmark.triangle")
                        .font(.caption)
                        .foregroundStyle(.orange)
                        .help("The history import waits for a one-time move of the analytics rows out of watchtower.db.")
                } else {
                    Label(line, systemImage: "arrow.down.circle")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                        .help("The daemon imports this folder's session history in the background; the numbers grow as it goes.")
                }
            }
            header(overview)
            if let staleError {
                HStack(alignment: .firstTextBaseline, spacing: Spacing.regular) {
                    Label(staleError, systemImage: "exclamationmark.triangle")
                        .font(.caption)
                        .foregroundStyle(Tone.warning)
                        .help("The last refresh failed; these numbers are from an earlier run.")
                    Button("Retry", action: actions.retry).buttonStyle(.kitSecondary).controlSize(.small)
                }
            }
            if let coach {
                CoachSectionsView(
                    coach: coach, workbench: workbench,
                    actions: CoachActions(openAsk: openAsk, openTerminalSession: openTerminalSession,
                                          scrollToStatistics: scrollToStatistics)
                )
                SectionHeader(title: "Statistics", systemImage: "chart.bar").id(Self.statisticsID)
            }
            tiles(overview)
            if let first = overview.hints.first {
                AgentAnalyticsMainThingCard(hint: first, actions: actions)
            }
            let unmeasured = AgentAnalyticsUnmeasuredShare.of(overview.sessions)
            AgentAnalyticsContextView(context: overview.context, unmeasured: unmeasured, actions: actions)
            let unpricedTokens = AgentAnalyticsSpendView.unpricedTokens(overview.totals)
            if let spend = overview.spend {
                AgentAnalyticsSpendView(spend: spend, totalCost: overview.totals.costUSD, unpricedTokens: unpricedTokens)
            }
            AgentAnalyticsSkillsView(skills: overview.skills, unmeasured: unmeasured)
            AgentAnalyticsTroubleView(trouble: overview.trouble, actions: actions)
            if let watchtower = overview.spend?.watchtower {
                AgentAnalyticsWatchtowerCostView(watchtower: watchtower, unpriced: unpricedTokens != nil)
            }
            if overview.hints.count > 1 {
                section("What else would save") {
                    AgentAnalyticsCappedHints(hints: Array(overview.hints.dropFirst()), actions: actions)
                }
                .padding(Spacing.medium)
                .card()
            }
            DisclosureGroup {
                time(overview).padding(.top, Spacing.regular)
            } label: {
                Text("Time")
                    .font(.subheadline.weight(.semibold))
                    .accessibilityAddTraits(.isHeader)
            }
        }
    }

    /// The collapsed Time section: where the time went, then the tasks,
    /// sessions, commands and models.
    private func time(_ overview: AgentReportOverview) -> some View {
        VStack(alignment: .leading, spacing: Spacing.page) {
            section("Where the time went") { AgentTimeBreakdownView(time: overview.time) }
            if overview.oldFormatSessions > 0 {
                Text("Older sessions — time not analysed: \(overview.oldFormatSessions)")
                    .font(.caption)
                    .foregroundStyle(.secondary)
            }
            if !overview.tasks.isEmpty {
                section("Tasks") {
                    AgentAnalyticsTopRows(rows: overview.tasks, shown: 10) { rows in
                        AgentAnalyticsTasksTable(tasks: rows, actions: actions)
                    }
                    if let more = overview.tasksMore, more > 0 {
                        Text("\(more) more \(more == 1 ? "task" : "tasks") not shown — they cost less")
                            .font(.caption)
                            .foregroundStyle(.secondary)
                    }
                }
            }
            section("Sessions") {
                if overview.sessions.isEmpty {
                    Text("No agent sessions in this period.").foregroundStyle(.secondary)
                } else {
                    AgentAnalyticsTopRows(rows: overview.sessions, shown: 5) { rows in
                        AgentAnalyticsSessionsTable(sessions: rows, actions: actions)
                    }
                }
            }
            if !overview.commands.isEmpty {
                section("Commands") { AgentAnalyticsCommandsTable(commands: overview.commands) }
            }
            section("Tokens & cost") { AgentAnalyticsModelsTable(models: overview.models, tokens: overview.totals.tokens) }
        }
    }

    private func header(_ overview: AgentReportOverview) -> some View {
        AgentAnalyticsHeaderView(
            overview: overview, period: $period, agent: agent, tuneOn: actions.tuneOn,
            showsAgentPicker: AgentAnalyticsFormat.showsAgentPicker(overview, filter: agent.wrappedValue),
            onTune: actions.tune
        )
    }

    private func tiles(_ overview: AgentReportOverview) -> some View {
        let totals = overview.totals
        return VStack(alignment: .leading, spacing: Spacing.compact) {
            HStack(alignment: .top, spacing: Spacing.wide) {
                tile("Cost", AgentAnalyticsFormat.cost(totals.costUSD))
                tile("Sessions", "\(totals.sessions)")
                tile("Active", AgentAnalyticsFormat.duration(totals.activeMS))
                tile("Cache hit", AgentAnalyticsFormat.cacheHit(totals.tokens))
                    .help("Input tokens read from the cache, of all input tokens")
                subagentsTile(overview.subagents)
                Spacer(minLength: 0)
                if let openHistory = actions.openHistory {
                    Button("History…", action: openHistory)
                        .buttonStyle(.kitSecondary)
                        .controlSize(.small)
                        .help("Weeks and months of this workbench's agent spend")
                }
            }
            if totals.costEstimatedCalls > 0 {
                Text("\(totals.costEstimatedCalls) \(totals.costEstimatedCalls == 1 ? "call" : "calls") with no price")
                    .font(.caption)
                    .foregroundStyle(.secondary)
            }
        }
        .padding(Spacing.medium)
        .frame(maxWidth: .infinity, alignment: .leading)
        .card()
    }

    private func subagentsTile(_ subagents: AgentSubagents) -> some View {
        VStack(alignment: .leading, spacing: Spacing.tight) {
            Text("Subagents").font(.caption).foregroundStyle(.secondary)
            if subagents.count >= 1 {
                HStack(alignment: .firstTextBaseline, spacing: Spacing.small) {
                    Text(String(format: "%.1f", subagents.avgParallel)).font(.title2.weight(.semibold).monospacedDigit())
                    Text("avg · peak \(subagents.peak)").font(.caption).foregroundStyle(.secondary)
                }
            } else {
                Text("none").font(.title2.weight(.semibold))
            }
        }
        .accessibilityElement(children: .combine)
        .help("Subagents running at once: the average and the peak")
    }

    private func tile(_ title: String, _ value: String) -> some View {
        VStack(alignment: .leading, spacing: Spacing.tight) {
            Text(title).font(.caption).foregroundStyle(.secondary)
            Text(value).font(.title2.weight(.semibold).monospacedDigit())
        }
        .accessibilityElement(children: .combine)
    }

    private func section(_ title: String, @ViewBuilder content: () -> some View) -> some View {
        AgentAnalyticsSection(title: title, content: content)
    }
}

/// A titled block of the pane.
struct AgentAnalyticsSection<Content: View>: View {
    let title: String
    let content: Content

    init(title: String, @ViewBuilder content: () -> Content) {
        self.title = title
        self.content = content()
    }

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            Text(title)
                .font(.subheadline.weight(.semibold))
                .accessibilityAddTraits(.isHeader)
            content
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }
}
