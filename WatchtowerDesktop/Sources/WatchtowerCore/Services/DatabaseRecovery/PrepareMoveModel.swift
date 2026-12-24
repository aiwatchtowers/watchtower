import Foundation

/// The Prepare to move to a new Mac sheet (spec §5.8, §8.1): its states and
/// the moves between them. Pure: `DatabaseRecoveryCenter` runs the CLI and
/// holds the state, so a phrase on screen outlives the sheet's view.
package enum PrepareMoveModel {
    package enum State: Equatable, Sendable {
        /// No sheet.
        case closed
        /// The intro text, Cancel and Create (or Replace, with a recovery
        /// file present).
        case intro(replacing: Bool)
        /// `watchtower db key recovery create` runs: a spinner, no buttons,
        /// the sheet cannot be dismissed.
        case working
        /// The phrase, shown once, grouped; Done is the only way out.
        case phrase(String)
        /// The CLI's sentence, as is, and Close.
        case error(String)

        /// Prepare to move… opens the intro. A sheet already open keeps its
        /// state, so a phrase nobody acknowledged shows again.
        package mutating func open(replacing: Bool) {
            guard self == .closed else { return }
            self = .intro(replacing: replacing)
        }

        /// Create (or Replace): intro → working. False from any other state.
        package mutating func start() -> Bool {
            guard case .intro = self else { return false }
            self = .working
            return true
        }

        /// The CLI's answer: working → the phrase, or its sentence.
        package mutating func finish(_ result: Result<RecoveryCreateAnswer, RecoveryCLIError>) {
            guard self == .working else { return }
            switch result {
            case .success(let answer): self = .phrase(RecoveryPhrase.grouped(answer.phrase))
            case .failure(let error): self = .error(error.message)
            }
        }

        /// Cancel on the intro, Close on an error, or the sheet dismissed
        /// there. Working and the phrase stay: only Done leaves the phrase.
        package mutating func close() {
            switch self {
            case .intro, .error: self = .closed
            case .closed, .working, .phrase: break
            }
        }

        /// Done: the phrase goes.
        package mutating func acknowledge() {
            guard case .phrase = self else { return }
            self = .closed
        }

        /// Whether the sheet shows.
        package var isPresented: Bool { self != .closed }

        /// Escape and a click outside do nothing while the CLI runs or the
        /// phrase shows.
        package var isDismissable: Bool {
            switch self {
            case .closed, .intro, .error: true
            case .working, .phrase: false
            }
        }

        /// The intro's prominent button.
        package var createButton: String? {
            guard case .intro(let replacing) = self else { return nil }
            return replacing ? DatabaseKeyCopy.replacePhraseButton : DatabaseKeyCopy.createPhraseButton
        }

        /// The intro's third line, with a recovery file present.
        package var replacesLine: String? {
            guard case .intro(true) = self else { return nil }
            return DatabaseKeyCopy.prepareReplaces
        }
    }
}
