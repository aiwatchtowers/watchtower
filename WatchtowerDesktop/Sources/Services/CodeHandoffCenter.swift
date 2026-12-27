import AppKit
import Foundation
import GRDB
import Observation
import WatchtowerCore

/// A code question waiting in the hand-off sheet.
struct CodeHandoffRequest: Identifiable, Equatable {
    let id = UUID()
    let project: Workbench
    /// `HandoffText`: what the session receives.
    let text: String
}

/// Where the sheet sends a hand-off.
enum CodeHandoffTarget: Hashable {
    /// A running agent session (Claude Code or Codex) of the workbench.
    case session(Int64)
    /// A new session of this agent.
    case newSession(AgentKind)
}

/// One running session the sheet offers.
struct CodeHandoffSessionChoice: Identifiable, Equatable {
    let session: TerminalSession
    let state: SessionSwitcherPresentation.State
    /// A call that may be drawing its own dialog in the terminal (#3700).
    var terminalDialog = false

    var id: Int64 { session.id }
    /// A Return would answer the permission prompt it shows.
    var isWaitingForApproval: Bool { state.kind == .needsApproval || terminalDialog }
    /// A paste would go into the permission prompt it shows, or may show
    /// with nobody to tell (Watchtower lost the agent's events).
    var takesNoText: Bool { state.mayShowDialog || terminalDialog }
}

/// "Hand to Session" (⌥⌘↩, spec 2026-10-02 §9.5; board #399), on
/// `AppState`: a code question goes from the popover, the Questions tab or
/// Open Quickly to a workbench agent session (Claude Code or Codex) — "ask"
/// answers in place, "delegate" goes to the agent. A request opens the page's sheet; its Send is the
/// owner's confirmation. A running session gets the text pasted
/// (`TerminalCenter.submitPrompt`) and submitted only when it waits idle at
/// its prompt and its prompt holds nothing not sent, such as an ask's
/// answer left typed (ruling R52, board #380; else the owner presses
/// Return), a new one starts with it as
/// its first prompt; either way the session opens beside the editor in a
/// split (`Placement.beside(.files)`: a split keeps the editor and swaps
/// the other pane, as `keeping` does; a single pane splits instead of
/// switching away from the editor).
@MainActor
@Observable
final class CodeHandoffCenter {
    /// Per workbench: the hand-off the sheet shows.
    private(set) var requests: [Int64: CodeHandoffRequest] = [:]
    /// Per workbench: why the last Send did not go (shown in the sheet).
    private(set) var errors: [Int64: String] = [:]
    /// The last new session the sheet started, running after the sheet
    /// closed (tests await it).
    @ObservationIgnored private(set) var newSessionStart: Task<Void, Never>?
    @ObservationIgnored weak var workbenches: WorkbenchesViewModel?
    @ObservationIgnored weak var terminalCenter: TerminalCenter?
    @ObservationIgnored var dbPool: DatabasePool?
    @ObservationIgnored private let beep: @MainActor () -> Void
    @ObservationIgnored private let now: () -> Date

    init(beep: @escaping @MainActor () -> Void = { NSSound.beep() }, now: @escaping () -> Date = Date.init) {
        self.beep = beep
        self.now = now
    }

    // MARK: Requests

    /// The popover's or the Questions tab's conversation, from its stored
    /// messages (a reply still streaming is left out — `HandoffText`). No
    /// question yet, or a failed read, beeps.
    func handConversation(_ question: CodeQuestionRef) async {
        guard let dbPool else {
            beep()
            return
        }
        let messages: [ChatMessageRecord]
        do {
            messages = try await dbPool.read {
                try ChatMessageQueries.fetchByConversation($0, conversationID: question.conversationID)
            }
        } catch {
            NSLog("CodeHandoffCenter: reading conversation %lld: %@", question.conversationID, error.localizedDescription)
            beep()
            return
        }
        guard let text = HandoffText.conversation(origin: question.origin, messages: messages) else {
            beep()
            return
        }
        present(CodeHandoffRequest(project: question.project, text: text))
    }

    /// Open Quickly's ⌥⌘↩: the query, asked about `origin` (the open file).
    func handQuery(_ query: String, project: Workbench, origin: CodeQuestionOrigin) {
        guard let text = HandoffText.query(query, origin: origin) else {
            beep()
            return
        }
        present(CodeHandoffRequest(project: project, text: text))
    }

    func cancel(workbenchID: Int64) {
        requests[workbenchID] = nil
        errors[workbenchID] = nil
    }

    private func present(_ request: CodeHandoffRequest) {
        errors[request.project.id] = nil
        requests[request.project.id] = request
    }

    // MARK: The sheet

    private static let sessionGone = "That session is no longer running. Pick another or start a new one."

    /// The workbench's running agent sessions (Claude Code or Codex), in the panel's order.
    func choices(workbenchID: Int64) -> [CodeHandoffSessionChoice] {
        guard let vm = workbenches, let live = terminalCenter?.liveIDs else { return [] }
        return vm.orderedSessions(projectID: workbenchID)
            .filter { $0.kind.isAgent && live.contains($0.id) }
            .map {
                CodeHandoffSessionChoice(session: $0, state: vm.sessionControlState($0),
                                         terminalDialog: vm.agentStates?.statuses[$0.id]?.terminalDialog ?? false)
            }
    }

    /// The sheet's new-session entries, one per agent in a fixed order, each
    /// disabled when its CLI is known to be missing.
    func newSessionChoices(workbenchID: Int64) -> [AgentChoice] {
        AgentChoicePresentation.newSessionAgentChoices(policy: workbenches?.managedPolicy() ?? .none) {
            workbenches?.agentAvailable($0, projectID: workbenchID) ?? true
        }
    }

    /// The session Send comments would use when it can take the text, else
    /// a new session of the default agent.
    func defaultTarget(workbenchID: Int64) -> CodeHandoffTarget {
        let choices = choices(workbenchID: workbenchID)
        if let active = terminalCenter?.activeSession(projectID: workbenchID),
           let choice = choices.first(where: { $0.id == active.id }), !choice.takesNoText {
            return .session(active.id)
        }
        return .newSession(workbenches?.defaultAgent ?? .primary)
    }

    /// Why `target` cannot be sent to when the sheet lists no row for it: a
    /// default agent that is unknown, cannot start yet or is forbidden by
    /// policy, or a session that ended. The sheet shows it and keeps Send off
    /// until the owner picks a listed row; nil when the target has one.
    func unlistedRefusal(_ target: CodeHandoffTarget, workbenchID: Int64) -> String? {
        switch target {
        case let .session(id):
            return choices(workbenchID: workbenchID).contains { $0.id == id } ? nil : Self.sessionGone
        case let .newSession(agent):
            guard !newSessionChoices(workbenchID: workbenchID).contains(where: { $0.agent == agent }) else { return nil }
            return workbenches?.newSessionRefusal(agent: agent) ?? "\(agent.displayName) cannot start here. Pick another destination."
        }
    }

    /// The sheet's Send. True when the hand-off went (the sheet closes);
    /// false keeps the sheet with `errors` saying why.
    @discardableResult
    func send(to target: CodeHandoffTarget, workbenchID: Int64) async -> Bool {
        guard let request = requests[workbenchID], let vm = workbenches else { return false }
        switch target {
        case let .session(id):
            guard let session = await sessionTakingText(id, request: request, vm: vm) else { return false }
            // Return only into a session idle at its prompt, re-read (a
            // fresh poll of the stored states) after the pause, and only while the sheet's request still stands (a
            // Cancel during the pause stops it) — ruling R52.
            let canSubmit = { [weak self] in
                self?.requests[workbenchID]?.id == request.id && vm.isSessionAtPrompt(session)
            }
            guard let center = terminalCenter,
                  await center.deliver(request.text, sessionID: id,
                                       refresh: { await vm.agentStates?.poll() ?? false },
                                       submitIf: canSubmit) != .noSession else {
                errors[workbenchID] = Self.sessionGone
                return false
            }
            guard requests[workbenchID]?.id == request.id else { return false }
            finish(request)
            await vm.open(session, placement: .beside(.files))
        case let .newSession(agent):
            // A start refused before anything is written (an agent no
            // registry row has, spec P1; one the organization's policy
            // forbids, #608) keeps the sheet with the refusal, never closed
            // as sent. Else the sheet closes at once and the start (up to
            // Go's whole start wait) runs behind it: its later failures show
            // in the session's own pane, never behind a modal sheet.
            if let refusal = vm.newSessionRefusal(agent: agent) {
                errors[workbenchID] = refusal
                return false
            }
            // The switch ticket is taken now, as Send is pressed: a session
            // the owner picks after Send, before the start runs, stays on
            // screen (the last action wins).
            let ticket = vm.beginSwitch(projectID: request.project.id)
            finish(request)
            let title = TerminalSessionNaming.provisional(now: now())
            // The folder of the FILES root the question was asked in.
            let folder = vm.startFolder(.filesRoot(vm.activeCodeRoot(project: request.project)),
                                        bench: vm.benchFolders[request.project.id])
            newSessionStart = Task {
                await vm.startNewSession(project: request.project, title: title, prompt: request.text,
                                         placement: .beside(.files), ticket: ticket, agent: agent, folder: folder)
            }
        }
        return true
    }

    /// Session `id` when it may take the request's text now, else nil with
    /// `errors` saying why. The states are read here, not taken from the last
    /// poll: a permission prompt or lost events stored since then must refuse
    /// the paste, and a failed read vouches for neither. Nothing is awaited
    /// between these checks and the paste's start. The run must be the one
    /// Send was pressed for; a Cancel or a newer request during the read
    /// stops this one without an error.
    private func sessionTakingText(_ id: Int64, request: CodeHandoffRequest, vm: WorkbenchesViewModel) async -> TerminalSession? {
        let workbenchID = request.project.id
        guard let run = terminalCenter?.runs[id], choices(workbenchID: workbenchID).contains(where: { $0.id == id }) else {
            errors[workbenchID] = Self.sessionGone
            return nil
        }
        let fresh = await vm.agentStates?.poll() ?? false
        guard requests[workbenchID]?.id == request.id else { return nil }
        guard terminalCenter?.runs[id] == run,
              let choice = choices(workbenchID: workbenchID).first(where: { $0.id == id }) else {
            errors[workbenchID] = Self.sessionGone
            return nil
        }
        guard fresh else {
            errors[workbenchID] = "Watchtower could not read that session's state, so nothing was sent. Try again."
            return nil
        }
        guard !choice.isWaitingForApproval else {
            errors[workbenchID] = "That session is waiting for a permission answer. Answer it in the terminal first."
            return nil
        }
        guard !choice.takesNoText else {
            errors[workbenchID] = "Watchtower lost that agent's events, so a permission prompt may be open. "
                + "Start the session again, or pick another."
            return nil
        }
        return choice.session
    }

    /// A newer request (another ⌥⌘↩ meanwhile) stays.
    private func finish(_ request: CodeHandoffRequest) {
        let workbenchID = request.project.id
        guard requests[workbenchID]?.id == request.id else { return }
        requests[workbenchID] = nil
        errors[workbenchID] = nil
    }
}
