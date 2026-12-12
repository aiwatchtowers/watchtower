import Foundation
import WatchtowerKit
import WatchtowerSync

/// The session detail's actions menu (spec §6.5): Stop on a live session
/// under the same typing terms as Interrupt (the tower checks the typing
/// grant for both, #2577), with the phone's stop in place until the Mac
/// applies it, Finish on a
/// live session when this phone may type into sessions (PROJ-16), and
/// Interrupt (#517) only while the session shows Working with no permission
/// prompt pending (there the card offers Deny: an Esc never answers one).
/// Close Session… (phone session close spec §2) on any session, running or
/// not, under the same typing terms, with its feed row and the applied
/// outcome: closed pops the screen, kept shows what the cleanup kept.
struct SessionActionsModel: Equatable {
    /// The phone's stop (or interrupt) on its way, or the Mac's refusal of
    /// it.
    struct StopRow: Equatable, Identifiable {
        enum State: Equatable {
            case sending(String)
            case failed(String)
        }

        var id: String { pending.id }
        let state: State
        let pending: PendingAction

        var isSending: Bool {
            if case .sending = state { true } else { false }
        }

        /// "Stop", "Interrupt" or "Close".
        var title: String {
            switch pending.action.kind {
            case .sessionInterrupt: "Interrupt"
            case .sessionClose: "Close"
            default: "Stop"
            }
        }

        /// The feed line of a row on its way: "Close · Sending…"; nil for a failed row.
        var line: String? {
            if case .sending(let caption) = state { "\(title) · \(caption)" } else { nil }
        }
    }

    /// The confirmation before a close: a working agent is stopped first.
    struct CloseConfirmation: Equatable {
        let title: String
        let button: String
        let detail: String
        /// The live wording: the close stops a working agent first.
        let stopsAgent: Bool

        /// What a tap on this confirmation's button does with the session as it reads now (`current`; nil once it
        /// is gone): nil sends the close; a confirmation means the agent started working while this one was open,
        /// so that one is asked instead and nothing is sent.
        func confirm(against current: Self?) -> Self? {
            guard let current, current.stopsAgent, !stopsAgent else { return nil }
            return current
        }
    }

    /// The card of a close the tower answered `kept`: the session stays, and each item says why.
    struct KeptNotice: Equatable {
        struct Line: Equatable, Identifiable {
            /// The item's place in `kept[]`: two items may share a kind and a name.
            let id: Int
            /// "Worktree", "Branch"; nil for any other kind (a launch-services record, a kind this build does not
            /// know), whose line is the name and the reason only.
            let kind: String?
            let name: String
            /// "uncommitted changes", "not pushed".
            let reason: String

            var text: String { [kind, name].compactMap { $0 }.joined(separator: " ") + ": \(reason)" }

            /// The cleanup's kind in plain words; nil where there are none worth showing.
            static func kindWords(_ kind: String) -> String? {
                switch kind {
                case "worktree": "Worktree"
                case "branch": "Branch"
                default: nil
                }
            }
        }

        let lines: [Line]
        var title: String { SessionStartText.closeKeptTitle }
        var body: String { SessionStartText.closeKeptBody }

        init(_ result: SessionCloseResult) {
            lines = result.kept.enumerated().map { index, item in
                Line(id: index, kind: Line.kindWords(item.kind), name: item.name, reason: CleanupReasonText.words(item.reason))
            }
        }

        /// The card waits for the owner (commit, push or Clean Up on the Mac): the waiting-for-you tint and border.
        var toneUses: [ToneUse] { [ToneUse(element: "kept close card", tone: .waitingForYou, role: .waiting)] }
    }

    let canStop: Bool
    let stopRows: [StopRow]
    let canInterrupt: Bool
    let interruptRows: [StopRow]
    /// Finish asks the session to wrap up: only where the phone's lines go
    /// (`SessionInputModel.showsFinish`).
    let showsFinish: Bool
    /// Close Session… in the menu and the list's long press. Not part of `hasActions`: those name the
    /// actions on a running session.
    let canClose: Bool
    let closeRows: [StopRow]
    let closeConfirmation: CloseConfirmation
    /// The tower closed the session: its screen pops back to the workbench.
    let isClosed: Bool
    /// The tower kept the session and named what it kept; nil once dismissed.
    let keptNotice: KeptNotice?

    var hasActions: Bool { canStop || showsFinish || canInterrupt }

    init(
        session: TerminalSessionState,
        snapshot: WorkbenchReplicaSnapshot,
        inFlight: Set<String>,
        now: Date,
        showsFinish: Bool = false,
        grant: DeviceGrant? = nil,
        typingRequested: Bool = false,
        closeResult: SessionCloseResult? = nil
    ) {
        self.showsFinish = showsFinish
        let entity = SessionStarter.sessionRecordName(session.id)
        let online = MacStatus(heartbeat: snapshot.heartbeat, now: now).isOnline
        let rows: (ActionKind, String, String) -> [StopRow] = { kind, sending, fallback in
            snapshot.pending
                .filter { $0.action.kind == kind && $0.entityRecordName == entity }
                .map { row in
                    switch row.state {
                    case .pending:
                        StopRow(state: .sending(online ? sending : BoardWriteText.waitingForMac), pending: row)
                    case .failed:
                        StopRow(state: .failed(SessionStartText.failure(row, fallback: fallback)), pending: row)
                    }
                }
        }
        stopRows = rows(.sessionStop, SessionStartText.stopping, SessionStartText.stopFailed)
        interruptRows = rows(.sessionInterrupt, BoardWriteText.sending, "Your tower could not interrupt the session")
        let stopping = inFlight.contains(SessionStarter.stopKey(session.id)) || stopRows.contains(where: \.isSending)
        // The tower's session_stop takes the typing grant, as an interrupt does.
        let mayType = typingRequested && grant?.typingAllowed == true
        canStop = session.live && mayType && !stopping
        let interrupting = inFlight.contains(SessionInputSender.interruptKey(session.id)) || interruptRows.contains(where: \.isSending)
        // Only a session whose Esc the Mac takes from the phone (not Codex, ask #523).
        canInterrupt = session.live && session.takesFromPhone.interrupt && session.stateKind == .working
            && mayType
            && snapshot.pendingPermission(for: session.id) == nil
            && !interrupting
        closeRows = Self.closeRows(sessionID: session.id, snapshot: snapshot, now: now)
        let closing = inFlight.contains(SessionStarter.closeKey(session.id)) || closeRows.contains(where: \.isSending)
        isClosed = closeResult?.outcome == .closed
        keptNotice = closeResult.flatMap { $0.outcome == .kept ? KeptNotice($0) : nil }
        canClose = mayType && !closing && !isClosed
        closeConfirmation = session.live
            ? CloseConfirmation(title: SessionStartText.closeConfirmLive, button: SessionStartText.closeStopButton,
                                detail: SessionStartText.closeDetail, stopsAgent: true)
            : CloseConfirmation(title: SessionStartText.closeConfirm, button: SessionStartText.closeButton,
                                detail: SessionStartText.closeDetail, stopsAgent: false)
    }

    /// The session's closes on their way or refused, oldest first. Read without the session too: after
    /// `outcome_unknown` the tower hides the record, and the screen still shows the refusal's sentence.
    static func closeRows(sessionID: Int64, snapshot: WorkbenchReplicaSnapshot, now: Date) -> [StopRow] {
        let entity = SessionStarter.sessionRecordName(sessionID)
        let online = MacStatus(heartbeat: snapshot.heartbeat, now: now).isOnline
        return snapshot.pending
            .filter { $0.action.kind == .sessionClose && $0.entityRecordName == entity }
            .map { row in
                switch row.state {
                case .pending:
                    // The hub has it once it answered: "Closing on your tower…", asleep or not.
                    let caption = row.hubAnswered ? SessionStartText.closeClosing
                        : online ? BoardWriteText.sending : SessionStartText.closeWaiting
                    return StopRow(state: .sending(caption), pending: row)
                case .failed:
                    return StopRow(state: .failed(SessionStartText.closeFailure(row)), pending: row)
                }
            }
    }
}
