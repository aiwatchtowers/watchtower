import SwiftUI
import WatchtowerCore

/// Home's Brief of the day chip colour. It lives in the app, not the kit,
/// because it reads WatchtowerCore's feed types and the kit stays model-free.
extension Tone {
    /// A meeting's chip.
    static func feedEvent(_ ref: FeedRef) -> Color {
        switch ref {
        case .event: .green
        }
    }
}
