import CryptoKit
import Foundation
import GRDB
import WatchtowerCore
import WatchtowerInterface

// What the Inbox setup talks to (spec 2026-12-30-inbox-setup-mac): the
// tower's read and save, the AI's draft, and the row of the unsaved words.
// The owner's words are never logged and never in a process's arguments.

/// The setup's state in the tower. A failure is a `TowerWriteError`: its
/// sentence is shown as is, its code (`.changed`) tells a stale revision.
protocol InboxSetupTower: Sendable {
    func get() async throws -> InboxSetupGetResponse
    func save(state: String, words: String, revision: Int64, rules: [InboxRule]) async throws
}

struct InboxSetupTowerLive: InboxSetupTower {
    let tower: any TowerSending
    /// `inbox.setup.get` beside the screen's reads.
    let read: @Sendable () async -> Result<InboxSetupGetResponse, TowerFailure>

    func get() async throws -> InboxSetupGetResponse {
        switch await read() {
        case .success(let response): return response
        case .failure(let failure): throw TowerWriteError(failure.sentence)
        }
    }

    func save(state: String, words: String, revision: Int64, rules: [InboxRule]) async throws {
        let content = SaveContent(state: state, words: words, revision: revision, rules: rules)
        let _: InboxSetupSaveResponse = try await tower.perform(.inboxSetupSave, key: content.key()) {
            InboxSetupSaveRequest(requestID: $0, state: state, words: words, revision: revision, rules: rules)
        }
    }

    /// What one save sends. The tower client keeps a request id per key until
    /// a final answer, so the key is a digest of all of it: the same save sent
    /// again is not made twice, and another list never gets the first one's
    /// answer.
    private struct SaveContent: Encodable {
        let state: String
        let words: String
        let revision: Int64
        let rules: [InboxRule]

        func key() throws -> String {
            let encoder = JSONEncoder()
            encoder.outputFormatting = .sortedKeys
            let digest = SHA256.hash(data: try encoder.encode(self))
            return "\(TowerCommand.inboxSetupSave.rawValue)|" + digest.map { String(format: "%02x", $0) }.joined()
        }
    }
}

extension InboxSetupTowerLive {
    init(client: TowerClient) {
        self.init(tower: client) { await client.readAsideResult(.inboxSetupGet, params: InboxSetupGetRequest()) }
    }
}

/// The rules the AI made of the words, and a line for each wish that did not
/// become one.
struct InboxSetupDraft: Decodable, Equatable, Sendable {
    var rules: [InboxRule]
    var wishes: [String]
}

/// A guess the owner marked: its kind and id, never a name.
struct InboxSetupMark: Codable, Hashable, Sendable {
    var kind: String
    var id: String
}

protocol InboxSetupDrafting: Sendable {
    /// One AI call. Cancelling the task ends the process group.
    func draft(words: String, important: [InboxSetupMark]) async throws -> InboxSetupDraft
}

/// Why there is no draft, as the screen shows it.
struct InboxSetupDraftError: LocalizedError, Equatable {
    let sentence: String

    init(_ sentence: String) {
        self.sentence = sentence
    }

    var errorDescription: String? { sentence }

    static let noAnswer = Self("No answer from the AI in 90 seconds")
    static let unreadable = Self("the AI's answer could not be read")
}

/// `watchtower inbox setup draft --json`, the words on its standard input.
/// The command gives up on its own after 90 seconds; one that hangs past
/// that is ended here.
struct InboxSetupDraftCLI: InboxSetupDrafting {
    static let limit: Duration = .seconds(100)
    /// How long the command has after SIGTERM before SIGKILL. A provider
    /// behind ACP runs in a process group of its own, out of reach of the
    /// app's signals: only the command ends it, which takes about 2.5 s for
    /// one deaf to signals. Killed sooner, the command would leave it running.
    static let terminationGrace: Duration = .seconds(10)

    var binaryPath: @Sendable () -> String? = { Constants.findCLIPath() }
    var environment: @Sendable () async -> [String: String] = { await Constants.resolvedEnvironmentAsync() }
    var clock: any Clock<Duration> = ContinuousClock()

    private struct Input: Encodable {
        let words: String
        let important: [InboxSetupMark]
    }

    private enum Outcome: Sendable {
        case ended(output: Data, CodeCLIProcess.Exit)
        case timedOut
    }

    func draft(words: String, important: [InboxSetupMark]) async throws -> InboxSetupDraft {
        let input = try JSONEncoder().encode(Input(words: words, important: important))
        guard let binary = binaryPath() else { throw CodeCLIProcess.LaunchError.notFound }
        let environment = CLIOrigin.owner.environment(await environment())
        try Task.checkCancellation()
        let process = try CodeCLIProcess.launch(
            executable: binary, arguments: ["inbox", "setup", "draft", "--json"], environment: environment)
        process.send(input)
        process.closeInput()
        switch try await firstOutcome(of: process) {
        case .timedOut:
            throw InboxSetupDraftError.noAnswer
        case let .ended(output, exit):
            guard exit.succeeded else { throw InboxSetupDraftError(Self.failureLine(exit)) }
            guard let draft = try? JSONDecoder().decode(InboxSetupDraft.self, from: output) else {
                throw InboxSetupDraftError.unreadable
            }
            return draft
        }
    }

    /// The process's end or the limit, whichever is first. Neither the limit
    /// nor a cancel waits for the process to be gone: a descendant holding its
    /// pipes open cannot hold the screen.
    private func firstOutcome(of process: CodeCLIProcess) async throws -> Outcome {
        let (outcomes, continuation) = AsyncStream.makeStream(of: Outcome.self, bufferingPolicy: .bufferingOldest(1))
        Task {
            var output = Data()
            for await chunk in process.output { output += chunk }
            continuation.yield(.ended(output: output, await process.exitStatus))
        }
        let watchdog = Task { [clock] in
            do { try await clock.sleep(for: Self.limit) } catch { return }
            continuation.yield(.timedOut)
        }
        defer {
            watchdog.cancel()
            process.terminateGroup(grace: Self.terminationGrace)
        }
        let first = await withTaskCancellationHandler {
            await outcomes.first { _ in true }
        } onCancel: {
            process.terminateGroup(grace: Self.terminationGrace)
        }
        try Task.checkCancellation()
        guard let first else { throw CancellationError() }
        return first
    }

    /// The command's own line: the last one it wrote to standard error.
    private static func failureLine(_ exit: CodeCLIProcess.Exit) -> String {
        let last = exit.stderr.split(whereSeparator: \.isNewline)
            .map { $0.trimmingCharacters(in: .whitespaces) }
            .last { !$0.isEmpty }
        guard let last else { return exit.failureMessage(command: "inbox setup draft") }
        let prefix = "Error: "
        return last.hasPrefix(prefix) ? String(last.dropFirst(prefix.count)) : last
    }
}

/// The words and marks typed and not saved yet.
struct InboxSetupKept: Codable, Equatable, Sendable {
    var words: String
    var important: [InboxSetupMark]
    var notReally: [InboxSetupMark]
}

/// `damaged`: there is a row and its text is not an `InboxSetupKept`.
enum InboxSetupKeptRead: Equatable, Sendable {
    case none
    case kept(InboxSetupKept)
    case damaged
}

protocol InboxSetupWordsStore: Sendable {
    /// Throws when the row could not be read: that is not `none`.
    func read() async throws -> InboxSetupKeptRead
    /// nil removes the row.
    func write(_ kept: InboxSetupKept?) async throws
}

/// One row of `chat_queued_drafts`, under a key no chat has: a chat's is
/// `<kind>.<id>.<conversation>`, and none has the kind `inbox_setup`.
struct InboxSetupWordsTable: InboxSetupWordsStore {
    static let key = "inbox_setup.draft"

    let reader: any DatabaseReader
    let tower: any TowerSending

    func read() async throws -> InboxSetupKeptRead {
        guard let text = try await reader.read({ try QueuedDraftQueries.text($0, key: Self.key) }) else { return .none }
        guard let kept = try? JSONDecoder().decode(InboxSetupKept.self, from: Data(text.utf8)) else { return .damaged }
        return .kept(kept)
    }

    func write(_ kept: InboxSetupKept?) async throws {
        guard let kept else {
            let _: ChatDone = try await tower.perform(.chatDraftClear) {
                ChatDraftClearRequest(requestID: $0, surfaceKey: Self.key)
            }
            return
        }
        guard let text = String(bytes: try JSONEncoder().encode(kept), encoding: .utf8) else {
            throw CocoaError(.fileWriteInapplicableStringEncoding)
        }
        let _: ChatDone = try await tower.perform(.chatDraftSave) {
            ChatDraftSaveRequest(requestID: $0, surfaceKey: Self.key, text: text)
        }
    }
}
