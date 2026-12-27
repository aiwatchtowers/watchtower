import Foundation
import WatchtowerCore

/// What the view model's `rowToLaunch` decided: the row to launch, whether it resumes (nil: the
/// center decides), the start notice's sentence of a relaunch that resumes
/// nothing, and whether another launch took the row meanwhile: its start
/// notice is then that launch's, and stays.
struct LaunchPlan {
    let row: TerminalSession
    let resume: Bool? // swiftlint:disable:this discouraged_optional_boolean
    var startedFresh: String?
    var ownedElsewhere = false
}

/// The login shell did not answer, so its CODEX_HOME is unknown.
struct CodexHomeUnresolved: LocalizedError {
    var errorDescription: String? {
        "your login shell did not answer (it timed out or failed), so Codex's CODEX_HOME is unknown and "
            + "the saved session was kept; try again, or use Start fresh"
    }
}
