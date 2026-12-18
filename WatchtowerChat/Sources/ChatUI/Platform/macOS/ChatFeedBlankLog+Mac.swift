#if os(macOS)
import os

/// Where `ChatFeedBlankProbe` writes (the unified log; `os` stays in the platform parts, D9).
enum ChatFeedBlankLog {
    private static let logger = Logger(subsystem: "WatchtowerChat", category: "FeedBlank")

    static func write(_ report: ChatFeedBlankProbe.Report) {
        if report.isNotice {
            let kind = report.isBlank ? "blank" : "unfollowed"
            logger.notice("chat feed \(kind, privacy: .public): \(report.line, privacy: .public)")
        } else {
            logger.info("chat feed ok: \(report.line, privacy: .public)")
        }
    }
}
#endif
