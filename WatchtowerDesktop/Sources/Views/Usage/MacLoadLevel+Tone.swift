import DesignKit
import SwiftUI
import WatchtowerCore

extension MacLoadLevel {
    /// The colour of a load's meter, wherever it is drawn.
    var color: Color {
        switch self {
        case .normal: Tone.success
        case .warning: Tone.warning
        case .critical: Tone.error
        }
    }
}
