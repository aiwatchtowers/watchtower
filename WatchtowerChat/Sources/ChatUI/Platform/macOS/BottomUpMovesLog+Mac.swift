#if os(macOS)
import os

/// Where the report of a feed that keeps moving itself goes: counts and sizes, never a message's text.
enum BottomUpMovesLog {
    private static let logger = Logger(subsystem: "WatchtowerChat", category: "FeedMoves")

    static func write(_ line: String) {
        logger.notice("chat feed keeps moving: \(line, privacy: .public)")
    }
}
#endif
