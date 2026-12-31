import Foundation

/// The length of a tap → shown timing (session speed metrics, #4099): whole milliseconds, or nil when there is
/// nothing true to record.
enum ConfirmInterval {
    /// nil for a missing start or a negative interval; else whole milliseconds, rounded.
    static func ms(from: Date?, to: Date) -> Int? {
        ms(from: from?.timeIntervalSinceReferenceDate, to: to.timeIntervalSinceReferenceDate)
    }

    static func ms(from: TimeInterval?, to: TimeInterval) -> Int? {
        guard let from, to >= from else { return nil }
        return Int(exactly: ((to - from) * 1000).rounded())
    }
}
