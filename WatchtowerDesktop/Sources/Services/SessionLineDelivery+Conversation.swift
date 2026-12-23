import Foundation
import GRDB
import WatchtowerCore

extension SessionLineDelivery {
    /// The app's delivery: native lines read their conversation from `dbPool`.
    convenience init(terminalCenter: TerminalCenter?, conversationsFrom dbPool: DatabasePool) {
        self.init(terminalCenter: terminalCenter)
        conversation = Self.conversationReader(dbPool)
    }

    /// `conversation` read from the session's row: a native line goes only
    /// into the conversation the row holds now (Go `sessionstart.Port` reads
    /// `claude_session_id` the same way); a failed read pastes.
    static func conversationReader(_ dbPool: DatabasePool) -> (_ sessionID: Int64) async -> String? {
        { sessionID in
            do {
                return try await dbPool.read { try TerminalSessionQueries.fetch($0, id: sessionID) }?.claudeSessionID
            } catch {
                NSLog("SessionLineDelivery: session %lld: conversation read failed: %@", sessionID, error.localizedDescription)
                return nil
            }
        }
    }
}
