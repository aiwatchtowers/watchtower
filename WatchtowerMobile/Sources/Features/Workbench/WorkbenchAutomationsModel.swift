import Foundation
import Observation
import WatchtowerKit
import WatchtowerSync

/// The fixed texts of running an automation from the phone (ask #692).
enum AutomationRunText {
    static let segment = "Automations"
    static let run = "Run"
    static let running = "Running"
    /// The tower answered the run (`received`, or `held` with no reason: past the hub's deadline, #2572, or ahead of a
    /// gap): it has the run, which is not proof it is running; its result comes later (#2583).
    static let receivedByTower = "Received by your tower"
    static let runFailed = "Your tower could not run the automation"
    /// The Mac allows runs from the phone with its start-sessions grant.
    static func notAllowed(_ host: TowerHost) -> String { host.notAllowed("run automations") }
    static let footer = "Only running is possible here. Edit, confirm or turn automations on and off on the tower; "
        + "their results land in the tower's Inbox."

    static func confirmTitle(_ name: String) -> String {
        "Run “\(name)” on the tower?"
    }
}

/// A workbench's Automations segment (ask #692): its recipes as the Mac
/// published them (`Workbench.automations`), the phone's run on its way and
/// the Mac's refusal of it. Only a runnable recipe has Run, and only when
/// the Mac lets this phone start sessions.
struct WorkbenchAutomationsModel: Equatable {
    struct Row: Equatable, Identifiable {
        enum Action: Equatable {
            /// Run (with a confirmation first when `asksFirst`).
            case run
            /// The phone's run is on its way ("Sending…"), or the tower answered it and runs it on ("Received by your
            /// tower"): a caption beside a spinner until its result.
            case sending(String)
            /// A run is in progress on the Mac.
            case running
            /// Nothing runs from the phone: why, from the Mac's state.
            case unavailable(String)
        }

        let automation: WorkbenchAutomation
        let meta: [MetaItem]
        let action: Action
        /// The Mac's refusal of this phone's run, with Dismiss.
        let failure: Failure?

        var id: Int64 { automation.id }
        var icon: FlatRowIcon {
            .symbol(automation.kind == .scheduled ? "clock" : "bolt", tone: action == .running ? .blue : .secondary)
        }
    }

    struct Failure: Equatable {
        let message: String
        let pending: PendingAction
    }

    let rows: [Row]
    /// Set when this phone may not run: the rows show no Run.
    let notAllowed: String?

    init(workbenchID: Int64, snapshot: WorkbenchReplicaSnapshot, grant: DeviceGrant?, inFlight: Set<String>, now: Date) {
        let allowed = StartGrant(grant).startSessionsAllowed
        let host = TowerHost(snapshot.heartbeat, device: grant?.deviceID)
        notAllowed = if allowed {
            nil
        } else if grant == nil, let problem = snapshot.grantProblem {
            problem.text(snapshot.heartbeat?.macName ?? "")
        } else {
            AutomationRunText.notAllowed(host)
        }
        let online = MacStatus(heartbeat: snapshot.heartbeat, now: now).isOnline
        rows = (snapshot.workbench(workbenchID)?.automations ?? []).map { automation in
            let entity = BoardWriter.automationRecordName(automation.id)
            let pending = snapshot.pending.filter { $0.action.kind == .automationRun && $0.entityRecordName == entity }
            // The run's overlay: before its echo the run is still on its way; after it the tower took the run and
            // only the slice is behind (#2576). A row the hub answered `held` or `received` is with the tower, which
            // may hold it past the hub's deadline or ahead of a gap until its own echo (#2572, #2583).
            let overlay = snapshot.runOverlay(automation.id)
            let inProgress = pending.filter { $0.state == .pending }
            let onTower = inProgress.contains(where: \.hubAnswered)
            let sending = inFlight.contains(BoardWriter.key(.automationRun, entity)) || inProgress.contains { !$0.hubAnswered }
                || (overlay != nil && overlay?.echo == nil && !onTower)
            let failed = pending.last { $0.state == .failed }
            let action: Row.Action
            if sending {
                action = .sending(online ? BoardWriteText.sending : BoardWriteText.waitingForMac)
            } else if onTower {
                action = .sending(AutomationRunText.receivedByTower)
            } else if overlay != nil {
                action = .running
            } else {
                action = Self.action(automation, allowed: allowed, host: host)
            }
            return Row(
                automation: automation,
                meta: Self.meta(automation, now: now),
                action: action,
                failure: failed.map { Failure(message: SessionStartText.failure($0, fallback: AutomationRunText.runFailed), pending: $0) }
            )
        }
    }

    /// What the confirmation's or the sheet's Run does (#2683): the automation may have changed on the tower while
    /// either was up. Unchanged, the run goes out. Gone, no longer runnable, its form now unreadable, or a form that
    /// now arrives empty (dropped, or clipped by the hub on a running row) is refused: a recipe that had a form
    /// never runs without its values. Otherwise (a form added or changed, `confirm` switched) Run takes the new
    /// route instead of sending stale values.
    enum Submit: Equatable {
        case send(WorkbenchAutomation)
        case reroute(WorkbenchAutomation)
        case refuse(String)
    }

    static func submit(presented: WorkbenchAutomation, current: WorkbenchAutomation?) -> Submit {
        // Gone from the workbench meanwhile: nothing to run.
        guard let current else { return .refuse(StartFormText.changed) }
        // A run that started meanwhile does not stop another (the hub coalesces or queues it).
        guard current.state == .runnable || current.state == .running else { return .refuse(StartFormText.changed) }
        // A form this build cannot read: say what helps, not just "changed".
        if current.inputsUnreadable { return .refuse(StartFormText.unreadable) }
        // A form that now arrives empty may be one the hub clipped from the record (a running row keeps its
        // state): never run a recipe that had a form without its values.
        if !presented.inputs.isEmpty, current.inputs.isEmpty { return .refuse(StartFormText.changed) }
        // `StartFormField` compares bytes, as Go does: an option swapped for its NFD twin is a change.
        let same = current.asksFirst == presented.asksFirst && current.inputs == presented.inputs
        return same ? .send(current) : .reroute(current)
    }

    /// The automation as the replica holds it now (a confirmation may have stayed open across a slice; a run's
    /// overlay compares the slice with the last run the phone showed at the send), or nil when it left.
    static func lookup(_ automation: WorkbenchAutomation, workbenchID: Int64, in snapshot: WorkbenchReplicaSnapshot) -> WorkbenchAutomation? {
        snapshot.workbench(workbenchID)?.automations?.first { $0.id == automation.id }
    }

    /// A runnable recipe whose start form this build cannot read never runs without it (#2683).
    private static func action(_ automation: WorkbenchAutomation, allowed: Bool, host: TowerHost) -> Row.Action {
        switch automation.state {
        case .running: .running
        case .runnable where automation.inputsUnreadable: .unavailable(StartFormText.unreadable)
        case .runnable: allowed ? .run : .unavailable("Not allowed")
        case .needsConfirmation: .unavailable("Confirm on the tower")
        case .disabled: .unavailable("Off")
        case .parseError: .unavailable("Can't be read")
        case .formOnMac: .unavailable(host.startFormOnTower)
        default: .unavailable("Open on the tower")
        }
    }

    /// "Button · asks first · Succeeded 2 hr ago".
    private static func meta(_ automation: WorkbenchAutomation, now: Date) -> [MetaItem] {
        var items: [MetaItem] = []
        switch automation.kind {
        case .button: items.append(MetaItem(text: "Button", tone: .secondary, role: .info))
        case .scheduled: items.append(MetaItem(text: "Scheduled", tone: .secondary, role: .info))
        default: items.append(MetaItem(text: "Manual", tone: .secondary, role: .info))
        }
        if automation.asksFirst { items.append(MetaItem(text: "asks first", tone: .secondary, role: .info)) }
        if let status = automation.lastRunStatus {
            var text = statusText(status)
            if let at = automation.lastRunAt { text += " " + ageFormatter.localizedString(for: at, relativeTo: now) }
            items.append(MetaItem(text: text, tone: statusTone(status), role: .status))
        }
        return items
    }

    /// `automation_runs.status` as the Mac's card names it
    /// (`AutomationCardPresentation.statusText`).
    static func statusText(_ status: String) -> String {
        switch status {
        case "succeeded": "Succeeded"
        case "failed": "Failed"
        case "budget_exceeded": "Budget exceeded"
        case "timed_out": "Timed out"
        case "cancelled": "Cancelled"
        case "expired": "Expired"
        default: status.replacingOccurrences(of: "_", with: " ").capitalized
        }
    }

    /// The Mac's badge colours, except over budget: orange is the phone's
    /// waiting-for-you tone only (`OrangeToneTests`), so it reads red here.
    private static func statusTone(_ status: String) -> PhoneTone {
        switch status {
        case "succeeded": .green
        case "failed", "timed_out", "expired", "budget_exceeded": .red
        default: .secondary
        }
    }

    private static let ageFormatter: RelativeDateTimeFormatter = {
        let formatter = RelativeDateTimeFormatter()
        formatter.unitsStyle = .short
        return formatter
    }()
}

/// What the Automations segment has up for a run (#2683): the confirmation, the start form sheet, the line under
/// the rows, and a re-route waiting for the sheet or dialog to finish closing. A Run on a changed automation
/// cannot present its new route while the old sheet is still dismissing (SwiftUI would drop it), so it waits for
/// `dismissed()`, which the sheet's `onDismiss` and the dialog's close call.
@MainActor
struct AutomationRunFlow {
    /// What to send.
    enum Send {
        /// Straight out (`confirmed`: after the dialog).
        case run(WorkbenchAutomation, confirmed: Bool)
        /// The sheet's Run: `confirmed` with its values.
        case sheet(WorkbenchAutomation, StartFormSheetModel)
    }

    var confirming: WorkbenchAutomation?
    var form: StartFormSheetModel?
    private(set) var formAutomation: WorkbenchAutomation?
    private(set) var pendingReroute: WorkbenchAutomation?
    /// The line under the rows: why nothing ran.
    var message: String?

    /// A row's Run. `notAllowed` is the hint shown when the tower does not let this phone run it.
    mutating func tap(_ automation: WorkbenchAutomation, notAllowed: String) -> Send? {
        message = nil
        switch StartFormRoute(automation) {
        case .send: return .run(automation, confirmed: false)
        case .confirm: confirming = automation
        case let .form(fields):
            formAutomation = automation
            form = StartFormSheetModel(name: automation.name, fields: fields)
        case .unreadable: message = StartFormText.unreadable
        case .notAllowed: message = notAllowed
        }
        return nil
    }

    /// The dialog's or the sheet's Run on `presented`, with the automation as the replica holds it now.
    mutating func submit(_ presented: WorkbenchAutomation, current: WorkbenchAutomation?, sheet: StartFormSheetModel?) -> Send? {
        switch WorkbenchAutomationsModel.submit(presented: presented, current: current) {
        case let .send(automation):
            message = nil
            return sheet.map { .sheet(automation, $0) } ?? .run(automation, confirmed: true)
        case let .reroute(changed):
            pendingReroute = changed
            message = StartFormText.changed
        case let .refuse(text):
            message = text
        }
        return nil
    }

    /// The sheet or dialog finished closing: a waiting re-route presents now. A re-route only ever opens a sheet
    /// (a form appeared or changed) or runs (the confirmation was switched off; a form that went is refused), so
    /// the new sheet says why it replaced the old one, and the line under the rows goes.
    mutating func dismissed(notAllowed: String) -> Send? {
        guard form == nil, confirming == nil, let changed = pendingReroute else { return nil }
        pendingReroute = nil
        let send = tap(changed, notAllowed: notAllowed)
        form?.notice = StartFormText.changed
        return send
    }

    /// Right before the writer: the send with the automation as the replica holds it now, checked again as Run
    /// checked it (it may have changed or gone while the send waited); nil, with the line, when it no longer holds.
    mutating func revalidate(_ send: Send, current: WorkbenchAutomation?) -> Send? {
        let presented = switch send {
        case let .run(automation, _), let .sheet(automation, _): automation
        }
        switch WorkbenchAutomationsModel.submit(presented: presented, current: current) {
        case let .send(fresh):
            return switch send {
            case let .run(_, confirmed): .run(fresh, confirmed: confirmed)
            case let .sheet(_, sheet): .sheet(fresh, sheet)
            }
        case .reroute:
            message = StartFormText.changed
        case let .refuse(text):
            message = text
        }
        return nil
    }
}

/// One workbench's Automations run (`AutomationRunFlow`) and what sends it, kept in `AppNavigation.automationRuns`
/// rather than the segment's `@State` (iPhone Duo spec §7, A3): its start form and its confirmation are presented
/// from the tab's host (`TabSheet.startForm`, `AppNavigation.confirmingRun`), so a fold that builds the segment again
/// keeps the sheet or the dialog, and its Run and close still reach this run. All on the main actor.
@MainActor
@Observable
final class AutomationRunModel {
    var flow = AutomationRunFlow()
    let workbenchID: Int64
    @ObservationIgnored private let replica: WorkbenchReplicaModel
    @ObservationIgnored private let writer: BoardWriter
    @ObservationIgnored private let device: () -> String?
    /// Presents the start form on the tab the segment is on (`AppNavigation.present`).
    @ObservationIgnored var presentForm: (StartFormSheetModel) -> Void = { _ in }
    /// Has the tab's host present the confirmation (`AppNavigation.presentConfirmation`).
    @ObservationIgnored var presentConfirmation: () -> Void = {}

    init(workbenchID: Int64, replica: WorkbenchReplicaModel, writer: BoardWriter, device: @escaping () -> String?) {
        self.workbenchID = workbenchID
        self.replica = replica
        self.writer = writer
        self.device = device
    }

    var host: TowerHost { TowerHost(replica.snapshot.heartbeat, device: device()) }

    /// A row's Run.
    func tap(_ automation: WorkbenchAutomation) {
        send(flow.tap(automation, notAllowed: AutomationRunText.notAllowed(host)))
        presentOpen()
    }

    /// The confirmation's or the sheet's Run: sent only when the automation is still what was presented; a changed
    /// one takes its new route once the sheet or dialog has closed (#2683).
    func submit(_ presented: WorkbenchAutomation, sheet: StartFormSheetModel?) {
        let current = WorkbenchAutomationsModel.lookup(presented, workbenchID: workbenchID, in: replica.snapshot)
        send(flow.submit(presented, current: current, sheet: sheet))
        // The dialog may have closed before its button's action ran.
        if flow.confirming == nil, flow.form == nil { closed() }
    }

    /// The sheet or dialog finished closing: a waiting re-route presents now.
    func closed() {
        send(flow.dismissed(notAllowed: AutomationRunText.notAllowed(host)))
        presentOpen()
    }

    /// What the flow has up goes to the tab's host: the confirmation or the start form.
    private func presentOpen() {
        if flow.confirming != nil { presentConfirmation() }
        if let form = flow.form { presentForm(form) }
    }

    /// Sends the run with the automation as the replica holds it now, checked again right before the writer: one
    /// that changed or left the workbench meanwhile sends nothing and shows why.
    private func send(_ send: AutomationRunFlow.Send?) {
        guard let send else { return }
        Task {
            let presented = switch send {
            case let .run(automation, _), let .sheet(automation, _): automation
            }
            let current = WorkbenchAutomationsModel.lookup(presented, workbenchID: workbenchID, in: replica.snapshot)
            guard let fresh = flow.revalidate(send, current: current) else { return }
            do {
                switch fresh {
                case let .run(automation, confirmed):
                    try await writer.runAutomation(automation, workbenchID: workbenchID, confirmed: confirmed)
                case let .sheet(automation, sheet):
                    try await writer.runAutomation(automation, workbenchID: workbenchID, sheet: sheet)
                }
            } catch {
                flow.message = BoardWriteText.sendError(error)
            }
        }
    }

    func dismiss(_ failure: WorkbenchAutomationsModel.Failure) {
        do {
            try writer.dismissRun(failure)
        } catch {
            flow.message = error.localizedDescription
        }
    }
}
