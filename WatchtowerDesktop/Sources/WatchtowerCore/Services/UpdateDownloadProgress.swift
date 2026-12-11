import Foundation

/// The byte-level bookkeeping of the self-updater's download
/// (`UpdateService.downloadUpdate`): where the bar sits, when the UI is worth
/// a redraw, when the transfer counts as stalled, and the byte label the
/// Software Update window shows. Pure, so `UpdateDownloadProgressTests`
/// pins it without a network.
///
/// The download fills the bar's first `downloadShare`; extraction and the
/// install steps own the rest. An `expected` of zero or less means the
/// server sent no length (`NSURLSessionTransferSizeUnknown` is -1).
///
/// Time is a `SuspendingClock` instant: the Mac asleep does not count as a
/// stalled download. Callers pass the instants, so tests pick them.
package struct UpdateDownloadProgress: Sendable, Equatable {
    /// The share of the progress bar the download fills.
    package static let downloadShare = 0.8
    /// No new byte for this long and the download is stalled: cancelled and
    /// reported, never left on a bar that does not move. A slow transfer that
    /// still moves is never cancelled.
    package static let stallLimit: Duration = .seconds(60)
    /// Publish a new state only after the bar moved this much (1 %)…
    package static let publishStep = 0.01
    /// …or this long passed, so a slow link still sees its bytes tick.
    package static let publishInterval: Duration = .milliseconds(250)

    package private(set) var received: Int64 = 0
    package private(set) var expected: Int64 = -1
    /// When the last new byte arrived (the start, before the first one).
    package private(set) var lastActivity: SuspendingClock.Instant
    private var lastPublishedFraction: Double = 0
    private var lastPublishedAt: SuspendingClock.Instant?

    package init(start: SuspendingClock.Instant) {
        lastActivity = start
    }

    /// The bar's value for `received` of `expected` bytes, in
    /// `0...downloadShare`. An unknown or zero total gives 0; more bytes than
    /// announced clamp at `downloadShare`.
    package static func barFraction(received: Int64, expected: Int64) -> Double {
        guard expected > 0, received > 0 else { return 0 }
        return min(Double(received) / Double(expected), 1) * downloadShare
    }

    package var barFraction: Double { Self.barFraction(received: received, expected: expected) }

    /// The value a progress bar shows for a `.downloading` state: nil
    /// (indeterminate) while the download runs without a known size, the
    /// state's own progress otherwise (and once the download is done).
    package static func barValue(progress: Double, expected: Int64) -> Double? {
        expected <= 0 && progress < downloadShare ? nil : progress
    }

    /// Records a progress callback and says whether it is worth publishing:
    /// the first bytes, a 1 % move of the bar, `publishInterval` since the
    /// last publish, or the end of the transfer. Only a byte count that grew
    /// counts as activity for the stall watchdog.
    package mutating func record(received: Int64, expected: Int64, at now: SuspendingClock.Instant) -> Bool {
        if received > self.received { lastActivity = now }
        self.received = received
        self.expected = expected
        let fraction = barFraction
        let publish: Bool
        if let lastPublishedAt {
            publish = fraction - lastPublishedFraction >= Self.publishStep
                || lastPublishedAt.duration(to: now) >= Self.publishInterval
                || (expected > 0 && received >= expected)
        } else {
            publish = true
        }
        if publish {
            lastPublishedFraction = fraction
            lastPublishedAt = now
        }
        return publish
    }

    /// Whether no new byte arrived for `limit`.
    package func isStalled(at now: SuspendingClock.Instant, limit: Duration = stallLimit) -> Bool {
        lastActivity.duration(to: now) >= limit
    }

    /// "12.3 / 120.3 MB" (decimal units, as Finder counts): received of the
    /// total, both in the total's unit. Received only ("12.3 MB") when the
    /// total is unknown or proved wrong (more bytes than announced); nil
    /// before the first byte.
    package static func byteLabel(received: Int64, expected: Int64) -> String? {
        guard received > 0 else { return nil }
        guard expected > 0, received <= expected else {
            let unit = ByteUnit(for: received)
            return "\(unit.format(received)) \(unit.symbol)"
        }
        let unit = ByteUnit(for: expected)
        return "\(unit.format(received)) / \(unit.format(expected)) \(unit.symbol)"
    }

    private struct ByteUnit {
        let symbol: String
        let size: Double

        init(for bytes: Int64) {
            switch bytes {
            case ..<1_000_000: (symbol, size) = ("KB", 1_000)
            case ..<1_000_000_000: (symbol, size) = ("MB", 1_000_000)
            default: (symbol, size) = ("GB", 1_000_000_000)
            }
        }

        func format(_ bytes: Int64) -> String {
            String(format: "%.1f", Double(bytes) / size)
        }
    }
}
