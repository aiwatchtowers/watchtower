import Foundation

/// How long ago, in Home's short form: "25 min" under an hour (never under
/// 1), "3 h" under a day, else "2 d". Each unit is floored.
package enum HomeAge {
    package static func short(from date: Date, now: Date) -> String {
        let seconds = max(0, now.timeIntervalSince(date))
        let minutes = Int(seconds / 60)
        if minutes < 60 { return "\(max(1, minutes)) min" }
        let hours = minutes / 60
        if hours < 24 { return "\(hours) h" }
        return "\(hours / 24) d"
    }
}
