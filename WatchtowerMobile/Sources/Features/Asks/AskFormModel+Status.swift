import Foundation
import WatchtowerKit
import WatchtowerSync

extension AskFormModel {
    // MARK: - The answer on its way

    static func status(
        _ ask: OwnerAsk, snapshot: WorkbenchReplicaSnapshot, now: Date, applied: AppliedAnswer?
    ) -> Status {
        // Live link R5: while the answer's overlay lives, the caption names the answer it sends.
        let overlay = snapshot.answerOverlay(ask.id)
        let sending = {
            let online = MacStatus(heartbeat: snapshot.heartbeat, now: now).isOnline
            return Status.sending(WorkbenchReplicaSnapshot.sendingCaption(
                online ? BoardWriteText.sending : BoardWriteText.waitingForMac, answer: overlay?.answerLabel))
        }
        guard let row = snapshot.answerRow(ask.id) else {
            // P25: the tower marks an answered ask whose line went unconfirmed; that replaces the echo's
            // caption ("Held until the session is free") and outlives a restart, which forgets the echo.
            if ask.lineUnknown == true { return .applied(AskDelivery.unknown.text) }
            // The agent read the answer (`delivered`): an echo's "may not have reached", "held" or "queued" is
            // over, and the ask's own status says so.
            if ask.status == .delivered, let delivery = applied?.delivery, Self.waitingDeliveries.contains(delivery) {
                return .none
            }
            if let applied { return .applied(applied.text) }
            // The echo removed the row and its delivery has not reached the answerer yet: still on its way.
            return overlay == nil ? .none : sending()
        }
        switch row.state {
        case .pending:
            return sending()
        case .failed:
            if row.reason == .askNotOpen {
                return .notOpen(AskText.notOpen(ask), rowID: row.id, successor: successor(of: ask.id, in: snapshot)?.id)
            }
            return .failed(row.hubMessage ?? AskText.genericFailure, rowID: row.id)
        }
    }

    /// The echoes that say the line has not reached the agent yet; a `delivered` ask outdates them.
    private static let waitingDeliveries: Set<AskDelivery> = [.unknown, .held, .queued, .typedReturnHeld]

    /// The newest round of a review chain after `askID` (`previous_ask_id`
    /// links), when it is open.
    static func successor(of askID: Int64, in snapshot: WorkbenchReplicaSnapshot) -> OwnerAsk? {
        var seen: Set<Int64> = [askID]
        var newest: OwnerAsk?
        var current = askID
        while let next = snapshot.asks.first(where: { $0.previousAskID == current }), seen.insert(next.id).inserted {
            newest = next
            current = next.id
        }
        return newest?.status == .open ? newest : nil
    }

    static func isPending(_ status: Status) -> Bool {
        if case .sending = status { return true }
        return false
    }

    static func isNotOpen(_ status: Status) -> Bool {
        if case .notOpen = status { return true }
        return false
    }
}
