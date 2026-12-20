import Foundation
import GRDB
import Observation
import WatchtowerCore

/// One of the owner's two switches for the agent browser (#3215): a workbench's, or
/// the one of the chats. The CLI writes it and the screen shows what the database
/// then has, never an edit of its own; the CLI and another window write it too, and
/// the last write stands.
@MainActor
@Observable
final class BrowserSwitchModel {
    enum Scope: Equatable {
        case workbench(Int64)
        case chats
    }

    let scope: Scope
    private let pool: DatabasePool
    private let runner: CLIRunnerProtocol?
    /// After a write: the host looks at once instead of at its next tick.
    private let written: @MainActor () async -> Void

    /// Nil until it was read.
    private(set) var isOn: Bool? // swiftlint:disable:this discouraged_optional_boolean
    private(set) var isWriting = false
    private(set) var error: String?
    /// The value the last write failed to give it: its error stays, also for an owner who
    /// was away meanwhile, until the switch has that value or is pressed again.
    @ObservationIgnored private var missed: Bool? // swiftlint:disable:this discouraged_optional_boolean

    /// A read that began before a write, or before a later read, says nothing.
    @ObservationIgnored private var sequence = 0

    init(
        scope: Scope,
        pool: DatabasePool,
        runner: CLIRunnerProtocol?,
        written: @escaping @MainActor () async -> Void = { await AgentBrowserHome.host?.recheck() }
    ) {
        self.scope = scope
        self.pool = pool
        self.runner = runner
        self.written = written
    }

    func load() async {
        guard !isWriting else { return }
        guard await read(), missed == nil || missed == isOn else { return }
        (error, missed) = (nil, nil)
    }

    /// Writes the switch, then reads it again: after a failure too, since the CLI may
    /// have written before it failed.
    func set(_ isOn: Bool) async {
        guard !isWriting else { return }
        guard let runner else {
            error = WorkbenchesViewModel.cliMissingMessage
            return
        }
        isWriting = true
        sequence += 1
        defer { isWriting = false }
        var failure: String?
        do {
            _ = try await runner.run(args: arguments(isOn))
        } catch {
            failure = "The switch was not saved: \(error.localizedDescription)"
        }
        let wasRead = await read()
        missed = failure == nil ? nil : isOn
        if let failure { error = failure } else if wasRead { error = nil }
        await written()
    }

    private func arguments(_ isOn: Bool) -> [String] {
        let verb = ["browser", isOn ? "enable" : "disable"]
        switch scope {
        case let .workbench(id): return verb + ["--workbench", String(id), "--json"]
        case .chats: return verb + ["--chats", "--json"]
        }
    }

    private struct Missing: LocalizedError {
        var errorDescription: String? { "the workbench is not there any more" }
    }

    /// False when it failed, or when a newer read or write has taken over.
    private func read() async -> Bool {
        sequence += 1
        let mine = sequence
        let scope = scope
        do {
            let value = try await pool.read { db in
                switch scope {
                case let .workbench(id):
                    return try Bool.fetchOne(db, sql: "SELECT agent_browser FROM projects WHERE id = ?", arguments: [id])
                case .chats:
                    // No row yet: the default, as the host and the CLI read it.
                    return try Bool.fetchOne(db, sql: "SELECT chats FROM agent_browser_settings WHERE id = 1") ?? true
                }
            }
            guard let value else { throw Missing() }
            guard mine == sequence else { return false }
            isOn = value
            return true
        } catch {
            guard mine == sequence else { return false }
            missed = nil
            self.error = "The switch could not be read: \(error.localizedDescription)"
            return false
        }
    }
}
