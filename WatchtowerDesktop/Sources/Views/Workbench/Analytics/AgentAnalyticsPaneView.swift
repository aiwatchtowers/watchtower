import SwiftUI
import WatchtowerCore

/// The Analytics pane (#298, spec 2026-10-16-agent-analytics-history Part
/// C): the workbench's agent report from `AgentAnalyticsCenter`, its
/// overview or one session's detail, and the tuning side panel (**Tune**:
/// the workbench's tuning session, spec 2026-11-28 §2.3) beside it. While
/// on screen the center keeps the overview fresh; the lifecycle hooks sit on a stable ZStack so moving
/// between the overview and a detail neither hides the center nor reruns
/// the overview.
struct AgentAnalyticsPaneView: View {
    /// The tuning panel's width: 460 until dragged, 360–720, remembered.
    static let tuningWidth = PanelSplitWidth(key: "analytics.tuningPanelWidth", range: 360...720, ideal: 460)

    @Bindable var vm: WorkbenchesViewModel
    let project: Workbench
    /// Whether an ask drawer fits beside the pane, as last measured.
    @State private var drawerFits = false
    @Environment(\.askDrawerRoom) private var drawerRoom

    var body: some View {
        // The tuning session's ask drawer opens here when neither its
        // terminal nor its Workchat pane is on screen to host it.
        OwnerAskDrawerHost(vm: vm, ask: tuningShown ? vm.tuningDrawerAsk(projectID: project.id) : nil,
                           standsAside: vm.drawsDrawerInSplit(projectID: project.id)) {
            PanelSplit(isPanelShown: tuningShown, width: Self.tuningWidth) {
                content
            } panel: {
                TuningPanelHost(vm: vm, projectID: project.id)
                    .panelBackground()
                    .onExitCommand(perform: closeTuning)
            }
        }
        // The room for the tuning session's drawer, so a new ask of it opens
        // by itself as beside a session pane (`openNewAsk`).
        .onGeometryChange(for: Bool.self, of: { [drawerRoom] in
            drawerRoom.fits(paneWidth: $0.size.width)
        }, action: { fits in
            drawerFits = fits
            vm.tuningPaneMeasured(projectID: project.id, fits: fits)
        })
        .onChange(of: vm.visibleTuningSessionID(projectID: project.id)) { _, _ in
            vm.tuningPaneMeasured(projectID: project.id, fits: drawerFits)
        }
    }

    private var content: some View {
        let center = vm.agentAnalytics
        let sessionUUID = vm.analyticsSession[project.id]
        return ZStack {
            if let sessionUUID {
                AgentSessionAnalyticsView(
                    snapshot: center?.sessions[sessionUUID],
                    onBack: { vm.analyticsSession[project.id] = nil },
                    actions: actions
                )
                .task(id: sessionUUID) { center?.loadSession(workbench: project.id, uuid: sessionUUID) }
            } else if historyShown {
                AgentAnalyticsHistoryView(
                    state: center?.history.state ?? .loading,
                    staleError: center?.history.staleError,
                    center: center?.history,
                    workbench: project.id,
                    agent: agent
                ) { vm.analyticsHistory.remove(project.id) }
            } else {
                AgentAnalyticsOverviewView(
                    state: .make(overview: center?.overviews[project.id],
                                 enabling: center?.enabling.contains(project.id) ?? false),
                    period: period,
                    agent: agent,
                    actions: actions,
                    coach: vm.coach,
                    workbench: project.id,
                    openAsk: { id in Task { await vm.showAsk(id, projectID: project.id) } },
                    openTerminalSession: { id in Task { await vm.showSession(id: id) } },
                    scrollRequest: scrollRequest
                )
            }
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .onAppear {
            showOverview()
            // `tuningShown` already hides the panel; this also forgets it,
            // so turning analytics back on does not reopen it.
            if analyticsOff { closeTuning() }
        }
        .onDisappear {
            center?.hide(workbench: project.id)
            vm.coach?.hide(workbench: project.id)
        }
        .onChange(of: query) { _, _ in showOverview() }
        // History pauses the overview's runs (one CLI call per tick); the
        // overview reloads on return.
        .onChange(of: historyShown) { _, _ in showOverview() }
        .onChange(of: analyticsOn) { _, _ in syncCoach() }
        .onChange(of: analyticsOff) { _, off in
            if off { closeTuning() }
        }
    }

    /// The History screen covers the overview (a session detail wins).
    private var historyShown: Bool {
        vm.analyticsHistory.contains(project.id) && vm.analyticsSession[project.id] == nil
    }

    /// The overview and the coach run while the overview is what the pane
    /// shows; History pauses both.
    private func showOverview() {
        if historyShown {
            vm.agentAnalytics?.hide(workbench: project.id)
            vm.coach?.hide(workbench: project.id)
        } else {
            vm.agentAnalytics?.show(workbench: project.id, period: period.wrappedValue, agent: agent.wrappedValue)
            syncCoach()
        }
    }

    /// Analytics is on for the workbench (the coach reads only then).
    private var analyticsOn: Bool { vm.agentAnalytics?.overviews[project.id]?.value?.enabled == true }

    /// The report says analytics is off: the panel is not offered (§4.4).
    private var analyticsOff: Bool { vm.agentAnalytics?.overviews[project.id]?.value?.enabled == false }

    /// Only while the report says analytics is on: no session is shown for a
    /// workbench whose report has not answered.
    private var tuningShown: Bool { vm.tuningOpen.contains(project.id) && analyticsOn }

    private func closeTuning() { vm.tuningOpen.remove(project.id) }

    /// Tune: closes the panel, or opens it on the workbench's tuning session
    /// (started or resumed when needed). A press while that start runs is
    /// ignored: the panel stays open on it.
    private func toggleTuning() {
        guard !vm.startingTuning.contains(project.id) else { return }
        if vm.tuningOpen.contains(project.id) {
            closeTuning()
        } else {
            let id = project.id
            Task { await vm.tuneSession(projectID: id) }
        }
    }

    private func syncCoach() {
        if analyticsOn, !historyShown {
            vm.coach?.show(workbench: project.id, period: period.wrappedValue, agent: agent.wrappedValue)
        } else {
            vm.coach?.hide(workbench: project.id)
        }
    }

    private var scrollRequest: Binding<String?> {
        Binding(
            get: { vm.analyticsScroll[project.id] },
            set: { vm.analyticsScroll[project.id] = $0 }
        )
    }

    private var period: Binding<AgentAnalyticsCenter.Period> {
        Binding(
            get: { vm.analyticsPeriod[project.id] ?? .week },
            set: { vm.analyticsPeriod[project.id] = $0 }
        )
    }

    private var agent: Binding<AgentAnalyticsCenter.Agent> {
        Binding(
            get: { vm.analyticsAgent[project.id] ?? .all },
            set: { vm.analyticsAgent[project.id] = $0 == .all ? nil : $0 }
        )
    }

    private var query: AgentAnalyticsCenter.Query {
        AgentAnalyticsCenter.Query(period: period.wrappedValue, agent: agent.wrappedValue)
    }

    private var actions: AgentAnalyticsActions {
        let center = vm.agentAnalytics
        let id = project.id
        return AgentAnalyticsActions(
            turnOn: { Task { await center?.turnOn(workbench: id) } },
            openSession: { vm.analyticsSession[id] = $0 },
            openTarget: { vm.showTargetOnBoard($0, projectID: id) },
            openFile: { path in
                let root = vm.codeRoot(sessionID: nil, project: project)
                Task { await vm.openFile(path, root: root, preview: false) }
            },
            openAsks: { Task { await vm.showWaitingForYou(projectID: id) } },
            tune: toggleTuning,
            tuneOn: vm.tuningOpen.contains(id),
            retry: { center?.retry(workbench: id) },
            openHistory: { vm.analyticsHistory.insert(id) },
            asksWaiting: !vm.asks.stack(projectID: id).asks.isEmpty
        )
    }
}

/// What the pane's links do; the pane wires them to the page.
struct AgentAnalyticsActions {
    /// Turn On: `agents enable` for the workbench.
    let turnOn: () -> Void
    /// A session uuid: its detail inside the pane.
    let openSession: (String) -> Void
    /// A target id: the Board with that target's card open.
    let openTarget: (Int64) -> Void
    /// A path relative to the workbench folder: the file in the Files pane.
    let openFile: (String) -> Void
    /// The workbench's Waiting for you stack.
    let openAsks: () -> Void
    /// **Tune**: opens or closes the tuning side panel.
    let tune: () -> Void
    /// The tuning panel is open (Tune has the selected look).
    var tuneOn = false
    /// Retry on the report's error line: the overview runs once more.
    var retry: () -> Void = {}
    /// **History…** on the tiles row: the workbench's spend over weeks and
    /// months; nil hides the button.
    var openHistory: (() -> Void)?
    /// Whether an ask of the workbench waits now (Open Waiting for You is
    /// off without one).
    let asksWaiting: Bool
}

/// What the overview shows.
enum AgentAnalyticsPaneState: Equatable {
    /// The first run has not answered yet.
    case loading
    /// The first run failed: only its error line.
    case failed(String)
    /// Analytics is off for the workbench; `enabling` while Turn On runs,
    /// `error` when it (or the reload after it) failed.
    case off(enabling: Bool, error: String?)
    /// A report; `staleError` is the error line of the run after it.
    case overview(AgentReportOverview, staleError: String?)

    static func make(overview: SessionReportCenter.Snapshot<AgentReportOverview>?, enabling: Bool) -> Self {
        guard let value = overview?.value else {
            if enabling { return .off(enabling: true, error: nil) }
            return overview?.error.map(Self.failed) ?? .loading
        }
        if !value.enabled { return .off(enabling: enabling, error: enabling ? nil : overview?.error) }
        return .overview(value, staleError: overview?.error)
    }
}
