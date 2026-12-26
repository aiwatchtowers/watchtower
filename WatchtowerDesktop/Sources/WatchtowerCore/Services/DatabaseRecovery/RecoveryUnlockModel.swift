import Foundation
import Observation

/// The Enter recovery phrase sheet over the key screen (spec §5.8, §8.1):
/// the phrase goes to `watchtower db key recovery unlock` on its stdin
/// (`RecoveryCLI`) and nowhere else. Swift never writes the key or a file.
///
/// The phrase is cleared on Done, on Cancel, on dismissal and when the sheet
/// closes for a re-read. A Swift `String` cannot be zeroed in place, so
/// "cleared" means this model drops its only reference.
@MainActor
@Observable
package final class RecoveryUnlockModel {
    package enum Phase: Equatable, Sendable {
        /// The field and Unlock; `errorLine` shows a refusal under it.
        case entry
        /// The CLI runs: a spinner, the field disabled, no buttons.
        case working
        /// Unlocked: Continue reopens the database.
        case done
    }

    /// Why the sheet asks its host to close it.
    package enum Close: Equatable, Sendable {
        /// Cancel.
        case cancelled
        /// The CLI found the recovery file missing, damaged or another
        /// database's: the key screen re-reads the file and shows the
        /// variant for the CLI's verdict (the `RecoveryFileState` here)
        /// when the file still reads as ready — Go answers `other_key` also
        /// for a file whose key id matches but whose key does not open
        /// `watchtower.db`, which the header alone cannot see.
        case reread(RecoveryFileState)
        /// The CLI answered `wrong_key`: this Mac's key loads but does not
        /// open the database, so no phrase helps. The host shows the key
        /// screen's `.wrongKey` variant.
        case wrongKey
        /// Continue after the unlock: the host reopens the database.
        case reopen
    }

    /// The codes after which the phrase cannot help: the sheet closes and
    /// the key screen shows the file's variant. Every other code stays in
    /// the sheet with its sentence.
    package static let rereadCodes: Set<RecoveryErrorCode> = [.recoveryCorrupt, .otherKey, .recoveryMissing]

    /// The file state a re-read code says the recovery file is in.
    package static func verdict(_ code: RecoveryErrorCode) -> RecoveryFileState? {
        switch code {
        case .recoveryCorrupt: .corrupt
        case .otherKey: .otherKey
        case .recoveryMissing: .absent
        default: nil
        }
    }

    package private(set) var phase = Phase.entry
    /// The field's text, grouped as it is typed (`RecoveryPhrase.grouped`).
    package private(set) var text = ""
    /// The CLI's sentence for the last refusal, under the field.
    package private(set) var errorLine: String?

    @ObservationIgnored private let cli: any RecoveryCLI
    @ObservationIgnored private let onClose: @MainActor (Close) -> Void

    package init(cli: any RecoveryCLI, onClose: @escaping @MainActor (Close) -> Void) {
        self.cli = cli
        self.onClose = onClose
    }

    /// Unlock is on only while the field holds a phrase.
    package var canUnlock: Bool {
        phase == .entry && RecoveryPhrase.normalize(text) != nil
    }

    /// The field's edit: kept grouped. Ignored while the CLI runs.
    package func edit(_ newText: String) {
        guard phase == .entry else { return }
        text = RecoveryPhrase.grouped(newText)
    }

    /// Runs the unlock with the normalized phrase. Success and "already
    /// unlocked" reach Done; `wrong_phrase`, `not_a_phrase` and every code
    /// outside `rereadCodes` and `wrong_key` keep the text and show the
    /// sentence; the re-read codes and `wrong_key` close the sheet.
    package func unlock() async {
        guard phase == .entry, let phrase = RecoveryPhrase.normalize(text) else { return }
        phase = .working
        errorLine = nil
        do {
            _ = try await cli.unlock(phrase: phrase)
            text = ""
            phase = .done
        } catch let RecoveryCLIError.answer(answer) where Self.rereadCodes.contains(answer.error) {
            text = ""
            phase = .entry
            onClose(.reread(Self.verdict(answer.error) ?? .corrupt))
        } catch let RecoveryCLIError.answer(answer) where answer.error == .wrongKey {
            text = ""
            phase = .entry
            onClose(.wrongKey)
        } catch let error as RecoveryCLIError {
            errorLine = error.message
            phase = .entry
        } catch {
            errorLine = error.localizedDescription
            phase = .entry
        }
    }

    /// Cancel: off while the CLI runs.
    package func cancel() {
        guard phase != .working else { return }
        clear()
        onClose(.cancelled)
    }

    /// Continue, on Done only.
    package func continueAfterUnlock() {
        guard phase == .done else { return }
        onClose(.reopen)
    }

    /// The sheet went away (Escape, the host closing it): the phrase goes.
    package func dismissed() {
        clear()
    }

    private func clear() {
        text = ""
        errorLine = nil
    }
}
