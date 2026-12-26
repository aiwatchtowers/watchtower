import Foundation

/// What the owner chose over one running answer: what that answer does not open by itself. Another answer starts with
/// none, whatever started it.
package struct ArtifactAnswerChoice: Equatable, Sendable {
    /// The answer the choice is about.
    package enum Answer: Equatable, Sendable {
        case reply(Int64)
        /// The turn runs and its reply is not there yet.
        case turn(String)
        /// The chat's messages are not read yet: whether an answer runs is not known.
        case unread
    }

    package private(set) var answer: Answer
    /// The artifacts the owner left.
    package private(set) var dismissed: Set<String> = []
    /// The owner opened an artifact: it stays, whatever the answer writes.
    package private(set) var keepsOpened = false

    package init(answer: Answer) {
        self.answer = answer
    }

    package var isEmpty: Bool { dismissed.isEmpty && !keepsOpened }

    /// The choice as the one about the answer that runs now (`turnID`: its turn); nil when it was about another one.
    package func about(_ running: Answer, turnID: String) -> Self? {
        let isSame = switch (answer, running) {
        case (.unread, _), (_, .unread): true
        case (.turn(let turn), .reply): turn == turnID
        default: answer == running
        }
        guard isSame else { return nil }
        var choice = self
        if running != .unread { choice.answer = running }
        return choice
    }

    package mutating func dismiss(_ keys: Set<String>) {
        dismissed.formUnion(keys)
    }

    /// The owner opened `key`. Opening the one being written follows the answer again.
    package mutating func open(_ key: String, isBeingWritten: Bool) {
        dismissed.remove(key)
        keepsOpened = !isBeingWritten
    }
}
