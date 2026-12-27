import Foundation

/// What the key screen shows for one `DatabaseKeyFailure` and the
/// workspace's recovery file (spec §8, §8.1: canonical text, default buttons
/// and layout). Pure: the view renders it, AppState runs its actions.
package struct DatabaseKeyScreenModel: Equatable, Sendable {
    /// A key screen button.
    package enum Action: Hashable, Sendable {
        /// Opens the Enter recovery phrase sheet; only for a missing key
        /// with a recovery file that matches the sidecar.
        case enterRecoveryPhrase
        /// Picks a recovery file and puts it in the workspace, then asks for
        /// its phrase; for a missing key, whatever file is there now.
        case chooseRecoveryFile
        /// Sets the database aside (`watchtower db start-fresh`), after the
        /// confirm; only when the key is lost.
        case startFresh
        /// Re-runs the open, so a copied-in recovery file or a returned key
        /// is picked up.
        case checkAgain
        /// Re-runs the open after a failure a later attempt can get past.
        case tryAgain
        /// Restores the plaintext copy an unfinished encryption left beside
        /// the database (`db encrypt --restore-plaintext`), after the
        /// confirm; only when the launch's check offered it (R13).
        case restoreUnencryptedCopy
        /// The app's Report a Problem….
        case reportProblem
        case quit

        package var title: String {
            switch self {
            case .enterRecoveryPhrase: DatabaseKeyCopy.enterRecoveryPhraseButton
            case .chooseRecoveryFile: DatabaseKeyCopy.chooseRecoveryFileButton
            case .startFresh: DatabaseKeyCopy.startFreshButton
            case .checkAgain: DatabaseKeyCopy.checkAgainButton
            case .tryAgain: DatabaseKeyCopy.tryAgainButton
            case .restoreUnencryptedCopy: DatabaseEncryptionCopy.restoreButton
            case .reportProblem: DatabaseKeyCopy.reportProblemButton
            case .quit: DatabaseKeyCopy.quitButton
            }
        }
    }

    /// The Start fresh confirm alert's text and its default button.
    package struct StartFreshConfirm: Equatable, Sendable {
        package enum Button: Equatable, Sendable { case startFresh, cancel }

        package let title = DatabaseKeyCopy.startFreshConfirmTitle
        package let message = DatabaseKeyCopy.startFreshConfirmMessage
        /// Destructive.
        package let confirmTitle = DatabaseKeyCopy.startFreshConfirmButton
        package let cancelTitle = DatabaseKeyCopy.cancelButton
        /// Cancel, so one Enter never sets the database aside.
        package let defaultButton = Button.cancel
    }

    package static let startFreshConfirm = StartFreshConfirm()

    /// Restore Unencrypted Copy…'s confirm (spec §6.5): Restore, and Cancel
    /// as the default.
    package struct RestoreConfirm: Equatable, Sendable {
        package enum Button: Equatable, Sendable { case restore, cancel }

        package let title = DatabaseEncryptionCopy.restoreConfirmTitle
        package let message = DatabaseEncryptionCopy.restoreConfirmMessage
        package let confirmTitle = DatabaseEncryptionCopy.restoreConfirmButton
        package let cancelTitle = DatabaseKeyCopy.cancelButton
        /// Cancel, so one Enter never restores.
        package let defaultButton = Button.cancel
    }

    package static let restoreConfirm = RestoreConfirm()

    /// The headline (for `.notThisBuild`, the spec §5.4 sentence in its place).
    package let title: String
    /// The explanation under the title; only the lost-key variant has one.
    package let body: String?
    /// Secondary text: the OSStatus of a Keychain error.
    package let secondary: String?
    /// The buttons, in their order on screen.
    package let actions: [Action]
    /// The button Return presses.
    package let defaultAction: Action

    /// `recovery` is the workspace's `dbkey.recovery` (read once per screen
    /// appearance and on Check Again). It shapes only the `.keyMissing`
    /// variant: a key that loads but does not open the file (`.wrongKey`,
    /// `.damaged`) is not helped by the phrase.
    package init(failure: DatabaseKeyFailure, recovery: RecoveryFileState = .absent) {
        switch failure {
        case .keyMissing:
            title = DatabaseKeyCopy.keyLostTitle
            secondary = nil
            switch recovery {
            case .ready:
                body = DatabaseKeyCopy.recoveryFileReadyBody
                actions = [.enterRecoveryPhrase, .chooseRecoveryFile, .startFresh, .quit]
                defaultAction = .enterRecoveryPhrase
            case .absent, .corrupt, .unreadable, .otherKey:
                body = Self.lostKeyBody(recovery)
                actions = [.chooseRecoveryFile, .startFresh, .checkAgain, .quit]
                defaultAction = .chooseRecoveryFile
            }
        case .wrongKey:
            // Check Again would only loop: nothing the owner copies in
            // makes this key open the file.
            title = DatabaseKeyCopy.keyLostTitle
            body = DatabaseKeyCopy.wrongKeyBody
            secondary = nil
            actions = [.startFresh, .reportProblem, .quit]
            defaultAction = .reportProblem
        case .damaged:
            // As for a wrong key: no phrase or copied-in file opens a
            // damaged file, so no Check Again.
            title = DatabaseKeyCopy.keyLostTitle
            body = DatabaseKeyCopy.damagedBody
            secondary = nil
            actions = [.startFresh, .reportProblem, .quit]
            defaultAction = .reportProblem
        case .notThisBuild:
            title = DatabaseKeyCopy.notThisBuildTitle
            body = nil
            secondary = nil
            actions = [.quit]
            defaultAction = .quit
        case .locked:
            title = DatabaseKeyCopy.lockedTitle
            body = nil
            secondary = nil
            actions = [.tryAgain, .quit]
            defaultAction = .tryAgain
        case .keychain(let status):
            title = DatabaseKeyCopy.unreadableTitle
            body = nil
            secondary = DatabaseKeyCopy.osStatusLine(status)
            actions = [.tryAgain, .reportProblem, .quit]
            defaultAction = .tryAgain
        case .sidecarCorrupt:
            title = DatabaseKeyCopy.unreadableTitle
            body = nil
            secondary = nil
            actions = [.tryAgain, .reportProblem, .quit]
            defaultAction = .tryAgain
        case .keyFileExposed:
            title = DatabaseKeyCopy.keyFileExposedTitle
            body = nil
            secondary = nil
            actions = [.tryAgain, .reportProblem, .quit]
            defaultAction = .tryAgain
        case .encryptionUnfinished(_, let restoreOffered):
            // R9: "couldn't read", no OSStatus line, never Start fresh; the
            // restore only when the check proved the key fails for good.
            title = DatabaseKeyCopy.unreadableTitle
            body = nil
            secondary = nil
            actions = restoreOffered
                ? [.tryAgain, .restoreUnencryptedCopy, .reportProblem, .quit]
                : [.tryAgain, .reportProblem, .quit]
            defaultAction = .tryAgain
        }
    }

    /// The lost-key body when the phrase cannot be entered.
    private static func lostKeyBody(_ recovery: RecoveryFileState) -> String {
        switch recovery {
        case .corrupt, .unreadable: DatabaseKeyCopy.recoveryFileDamagedBody
        case .otherKey: DatabaseKeyCopy.recoveryFileOtherDatabaseBody
        case .absent, .ready: DatabaseKeyCopy.noRecoveryFileBody
        }
    }
}

/// `watchtower db start-fresh --json`'s result: its last stdout line,
/// `{"ok":true,"set_aside":[…]}` or `{"ok":false,"error":"<code>","message":"…"}`
/// (cmd/db_start_fresh.go). The CLI exits 1 on a refusal, with the line.
package enum DatabaseStartFreshResult: Equatable, Sendable {
    /// The files were renamed aside; their new names.
    case setAside([String])
    /// A refusal or failure: the CLI's code and the sentence to show. With
    /// no result line at all the code is `failed`.
    case failed(code: String, message: String)

    private struct Line: Decodable {
        let ok: Bool
        let setAside: [String]?
        let error: String?
        let message: String?

        enum CodingKeys: String, CodingKey {
            case ok
            case setAside = "set_aside"
            case error, message
        }
    }

    package init(stdout: Data, exitCode: Int32, stderr: String = "") {
        let lastLine = (String(bytes: stdout, encoding: .utf8) ?? "")
            .split(whereSeparator: \.isNewline)
            .last { !$0.trimmingCharacters(in: .whitespaces).isEmpty }
        if let lastLine, let line = try? JSONDecoder().decode(Line.self, from: Data(lastLine.utf8)) {
            if line.ok {
                self = .setAside(line.setAside ?? [])
            } else {
                self = .failed(
                    code: line.error ?? "failed",
                    message: line.message ?? "Watchtower couldn't start fresh (exit code \(exitCode))."
                )
            }
            return
        }
        let detail = stderr.trimmingCharacters(in: .whitespacesAndNewlines)
        self = .failed(
            code: "failed",
            message: detail.isEmpty
                ? "Watchtower couldn't start fresh (exit code \(exitCode))."
                : "Watchtower couldn't start fresh: \(detail)"
        )
    }
}
