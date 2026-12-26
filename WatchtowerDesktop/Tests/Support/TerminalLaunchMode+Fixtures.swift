import WatchtowerCore

/// The registry default agent's starts, as the tests spelled them before the
/// registry: Claude Code's new session and resume.
extension TerminalLaunch.Mode {
    package static func newClaude(uuid: String, prompt: String?) -> Self {
        .newAgent(.claude, sessionID: uuid, prompt: prompt)
    }

    package static func resumeClaude(uuid: String) -> Self {
        .resumeAgent(.claude, sessionID: uuid)
    }
}
