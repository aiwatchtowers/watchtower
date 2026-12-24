import Foundation
import WatchtowerCore

/// What a row says of a hosted run whose agent marks each run before it
/// starts (`caps.prepares_session`; Go's `workbench run-started`). Only the
/// mark says that the agent started, never the run's exit code.
enum SessionRunRecord: Equatable {
    /// The run is over and it marked itself: its end is the agent's own.
    case recorded
    /// The run is still going and has not marked itself.
    case pending
    /// The run is over without its mark: no agent ran.
    case missing
    /// This app's launch never reached the session host.
    case unreached
    /// Nothing to go by: another agent's run, a run the app did not launch
    /// on a row marked before, or a row that could not be read at its end.
    case unknown
}

/// The mark of one pane's current run: read before the launch, compared after.
struct SessionRunMarkCheck {
    /// The row's mark now; nil for an agent whose runs leave none.
    var read: (() throws -> String?)?
    /// The mark of the runs before this one; `.none` when the app does not
    /// know it: it did not ask for the run, or the row could not be read.
    private var before: String??
    /// This app launched the run; false for one it attached.
    private(set) var launched = false
    /// The answer about a run that is over, kept for the pane.
    private var ended: SessionRunRecord?

    /// A new run. `launching`: this app is about to launch it, so what the row
    /// holds now is the mark of a run before it.
    mutating func begin(launching: Bool) {
        ended = nil
        before = .none
        launched = launching
        if launching { readBefore() }
    }

    /// The same, right before the launch goes out: another client's run may
    /// have come and gone meanwhile. A failed read keeps the first answer.
    mutating func readBefore() {
        if let mark = look() { before = .some(mark) }
    }

    /// The launch was refused for a run of another client, attached instead.
    /// The mark read at the open stays: a later one is that run's.
    mutating func attachInstead() { launched = false }

    /// The run is over without its mark. Kept, never read: a view asks it.
    var endedUnmarked: Bool { ended == .missing }

    /// A row that cannot be read is asked again at the next look.
    var current: SessionRunRecord {
        if let ended { return ended }
        guard read != nil else { return .unknown }
        guard let mark = look() else { return .pending }
        return compared(mark, over: false)
    }

    /// The pane's run ended with `code`; `reached`: the host had it. A run
    /// writes its mark before its agent starts, so the row is read after both.
    /// With no answer from the row, the code of a run that could not mark
    /// itself is all there is. An attach that failed says nothing of its run,
    /// which may go on: no end is kept.
    mutating func end(code: Int32?, reached: Bool) -> SessionRunRecord {
        guard read != nil else { return .unknown }
        guard reached || launched else { return current }
        var record: SessionRunRecord
        if let mark = look() {
            record = compared(mark, over: true)
            // The mark read at the open may be the attached run's own.
            if record == .missing, !launched, mark != nil, code != GoSessionStartContract.runNotMarkedExit { record = .unknown }
        } else {
            record = code == GoSessionStartContract.runNotMarkedExit ? .missing : .unknown
        }
        // The answer to a launch was lost: only a new mark says that it ran.
        if !reached, record != .recorded { record = .unreached }
        ended = record
        return record
    }

    /// The row's mark now; `.none` when it could not be read.
    private func look() -> String?? {
        guard let read else { return .none }
        do {
            return .some(try read())
        } catch {
            NSLog("SessionRunMarkCheck: the row's run mark could not be read: %@", error.localizedDescription)
            return .none
        }
    }

    private func compared(_ mark: String?, over: Bool) -> SessionRunRecord {
        guard let mark else { return over ? .missing : .pending }
        guard let before else { return .unknown }
        guard mark == before else { return .recorded }
        return over ? .missing : .pending
    }
}
