@testable import ChatUI
import ChatWire
import Foundation

/// Builders of feeds and messages for the tests, and the shared fixtures read where they live.
enum ChatUIFixtures {
    /// The repository root, from …/WatchtowerChat/Tests/ChatUITests/<this file>.
    static let repoRoot = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent() // ChatUITests
        .deletingLastPathComponent() // Tests
        .deletingLastPathComponent() // WatchtowerChat
        .deletingLastPathComponent()

    static let chatUISources = repoRoot.appendingPathComponent("WatchtowerChat/Sources/ChatUI")

    static func goFixture(_ path: String) -> URL {
        repoRoot.appendingPathComponent("internal/\(path)")
    }

    static let date = Date(timeIntervalSince1970: 1_794_000_000)

    static func message(
        _ id: Int64,
        role: String = "assistant",
        text: String = "",
        status: String = "complete",
        errorCode: String? = nil,
        steps: [ChatFeed.Step] = [],
        parts: [ChatPart]? = nil
    ) -> ChatFeed.Message {
        ChatFeed.Message(id: id, role: role, text: text, status: status, errorCode: errorCode, createdAt: date,
                         steps: steps, parts: parts)
    }

    static func feed(
        id: Int64 = 7, messages: [ChatFeed.Message], lease: ChatFeed.Lease? = nil, actions: [ChatFeed.Action] = []
    ) -> ChatFeed {
        ChatFeed(
            conversation: ChatFeed.Conversation(id: id, title: "Plan", routing: ChatFeed.Routing(mode: "auto"),
                                                actualProvider: "claude", actualModel: "sonnet", lease: lease),
            messages: messages,
            actions: actions
        )
    }
}

/// A hand-driven clock for the reading places: work runs when a test advances time, never by itself.
@MainActor
final class ManualSchedule {
    private struct Job {
        let id: Int
        let due: TimeInterval
        let work: @MainActor () -> Void
    }

    private var now: TimeInterval = 0
    /// The same time, for code that also asks for the date.
    var date: Date { Date(timeIntervalSince1970: now) }
    private var nextID = 0
    private var jobs: [Job] = []

    var schedule: ChatPlaceSchedule {
        { [self] seconds, work in
            nextID += 1
            let id = nextID
            jobs.append(Job(id: id, due: now + seconds, work: work))
            return { [self] in jobs.removeAll { $0.id == id } }
        }
    }

    func advance(_ seconds: TimeInterval) {
        now += seconds
        while let job = jobs.filter({ $0.due <= now }).min(by: { $0.due < $1.due }) {
            jobs.removeAll { $0.id == job.id }
            job.work()
        }
    }
}
