import Foundation
import WatchtowerKit

/// The step after "Sent" under the owner's bubble (#2936, spec 2026-12-13 §3.2): a line the Mac submitted reads
/// "Agent took it" once the hook says the agent works since about the delivery. A queued line (sent while the agent
/// worked) and a typed one keep their caption: the hook cannot tell that the agent read them.
enum WorkchatLineProgress {
    static let taken = "Agent took it"
    /// How far the hook's `state_at` may lead the phone's sighting of the `applied` echo: the agent can start before
    /// the echo reaches the phone (the Mac's `echoLead`).
    static let lead: TimeInterval = 2

    /// "Agent took it", or nil for the delivery's own caption (`SessionInputDelivery.caption(for:)`). `stale`: the
    /// Mac is away or the screen shows a kept copy, so a Working state may be old news and claims nothing. The Mac's
    /// own delivery decides: a queued line stays queued even where the caption reads it as sent. A Working that is
    /// only background work (the state glyph in `WorkchatLiveLineModel.backgroundGlyphs`) is not the agent's turn.
    static func caption(delivery: SessionInputDelivery, deliveredAt: Date?, session: TerminalSessionState, stale: Bool) -> String? {
        guard !stale, delivery == .submitted, session.stateKind == .working,
              !WorkchatLiveLineModel.backgroundGlyphs.contains(session.stateGlyph),
              let deliveredAt, let stateAt = session.stateAt,
              stateAt >= deliveredAt.addingTimeInterval(-lead) else { return nil }
        return taken
    }
}
