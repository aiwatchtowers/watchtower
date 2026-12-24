import Foundation

/// Settings → System → Database (spec §8.1): its label lines and which of
/// its two buttons show, from the key's status (`DatabaseKeyStore.status`)
/// and the recovery file (`DatabaseRecoveryFile.inspect`).
package struct DatabaseSettingsModel: Equatable, Sendable {
    /// "Encrypted · the key stays on this Mac", or the dev / plaintext line,
    /// which also says Migration Assistant carries the folder as it is.
    package let statusLine: String
    /// The recovery phrase's line; `mac` only.
    package let recoveryLine: String?
    /// "Restored on this Mac on <date>" after an unlock; `mac` only.
    package let restoredLine: String?
    /// A `mac` key that does not load: the key screen's title for its
    /// failure, a third line (O16, m8).
    package let keyProblemLine: String?
    /// Prepare to move to a new Mac…: a `mac` key that loads on this Mac.
    package let showsPrepare: Bool
    /// Forget Recovery Phrase…: a `mac` key and a recovery file present
    /// (ready, damaged or another database's).
    package let showsForget: Bool
    /// Save Recovery File…: a `mac` key and a recovery file that matches it.
    package let showsSaveFile: Bool

    /// Dates in the system's medium date style ("Dec 14, 2026") in
    /// `locale` and `timeZone`.
    package init(
        status: DatabaseKeyStatus,
        recovery: RecoveryFileState,
        locale: Locale = .current,
        timeZone: TimeZone = .current
    ) {
        switch status.kind {
        case .dev:
            self.init(statusLine: DatabaseKeyCopy.statusDev)
        case .plaintext:
            self.init(statusLine: DatabaseKeyCopy.statusPlaintext)
        case .mac:
            let date = { (rfc3339: String) in Self.mediumDate(rfc3339, locale: locale, timeZone: timeZone) }
            let recoveryLine = switch recovery {
            case .absent: DatabaseKeyCopy.recoveryNotSetUp
            case .ready(let createdAt): DatabaseKeyCopy.recoverySetUp(on: date(createdAt))
            case .corrupt: DatabaseKeyCopy.recoveryDamaged
            case .unreadable: DatabaseKeyCopy.recoveryUnreadable
            case .otherKey: DatabaseKeyCopy.recoveryOtherDatabase
            }
            self.init(
                statusLine: DatabaseKeyCopy.statusMac,
                recoveryLine: recoveryLine,
                restoredLine: status.restoredAt.map { DatabaseKeyCopy.restoredOn(date($0)) },
                keyProblemLine: status.failure.map { DatabaseKeyScreenModel(failure: $0).title },
                showsPrepare: status.failure == nil,
                showsForget: recovery != .absent,
                showsSaveFile: { if case .ready = recovery { true } else { false } }()
            )
        }
    }

    private init(
        statusLine: String,
        recoveryLine: String? = nil,
        restoredLine: String? = nil,
        keyProblemLine: String? = nil,
        showsPrepare: Bool = false,
        showsForget: Bool = false,
        showsSaveFile: Bool = false
    ) {
        self.statusLine = statusLine
        self.recoveryLine = recoveryLine
        self.restoredLine = restoredLine
        self.keyProblemLine = keyProblemLine
        self.showsPrepare = showsPrepare
        self.showsForget = showsForget
        self.showsSaveFile = showsSaveFile
    }

    /// The Prepare sheet offers Replace when a recovery file is there.
    package var hasRecoveryFile: Bool { showsForget }

    /// An RFC 3339 time as a medium date; the text as is if it does not
    /// parse (the readers have checked it already).
    static func mediumDate(_ rfc3339: String, locale: Locale, timeZone: TimeZone) -> String {
        let parser = ISO8601DateFormatter()
        parser.formatOptions = [.withInternetDateTime]
        var parsed = parser.date(from: rfc3339)
        if parsed == nil {
            parser.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
            parsed = parser.date(from: rfc3339)
        }
        guard let parsed else { return rfc3339 }
        let formatter = DateFormatter()
        formatter.locale = locale
        formatter.timeZone = timeZone
        formatter.dateStyle = .medium
        formatter.timeStyle = .none
        return formatter.string(from: parsed)
    }
}
