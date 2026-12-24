import os
import WatchtowerCore

/// The agent browser's log, category `agent-browser`. Every line is public in the
/// unified log, so a line never carries a page's text, a cookie's name or value, or a
/// host the owner did not grant; numbers, error texts and fixed words only.
///
/// Each line also goes to `tap` when one is set: a test reads what was logged there,
/// as the unified log's archive is not open to every account (#3387).
struct BrowserLog: Sendable {
    private let logger: Logger

    init(category: String) {
        logger = Logger(subsystem: Constants.bundleID, category: category)
    }

    func error(_ line: String) {
        logger.error("\(line, privacy: .public)")
        Self.tapped(line)
    }

    func notice(_ line: String) {
        logger.notice("\(line, privacy: .public)")
        Self.tapped(line)
    }

    private static let tap = OSAllocatedUnfairLock<(@Sendable (String) -> Void)?>(initialState: nil)

    /// Sends each line to `receive` as well, until `stopTapping`.
    static func startTapping(_ receive: @escaping @Sendable (String) -> Void) {
        tap.withLock { $0 = receive }
    }

    static func stopTapping() {
        tap.withLock { $0 = nil }
    }

    private static func tapped(_ line: String) {
        tap.withLock { $0 }?(line)
    }
}
